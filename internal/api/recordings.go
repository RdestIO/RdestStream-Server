package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// playbackClient talks to the MediaMTX playback server (:9996, internal to
// the compose network). Endpoints verified against mediamtx 1.19.3:
//
//	GET /list?path=<path>                       -> [{"start":RFC3339,"duration":seconds,"url":...}]
//	GET /get?path=&start=&duration=&format=mp4  -> media (Accept-Ranges: none,
//	                                               chunked: no Range support)
type playbackClient struct {
	base string
	// listHC bounds metadata requests; mediaHC has no overall timeout so
	// long media downloads are never cut off mid-stream.
	listHC  *http.Client
	mediaHC *http.Client
}

// newPlaybackClient returns a client of the playback server at base,
// sending apiPass as newMTXClient does.
func newPlaybackClient(base, apiPass string) *playbackClient {
	return &playbackClient{
		base:   strings.TrimSuffix(base, "/"),
		listHC: &http.Client{Timeout: 10 * time.Second, Transport: mtxCredential(nil, apiPass)},
		mediaHC: &http.Client{
			Transport: mtxCredential(&http.Transport{ResponseHeaderTimeout: 15 * time.Second}, apiPass),
		},
	}
}

// recordChangeRetention is the age past which logged record_enabled changes
// are pruned: the MediaMTX file retention, after which the pieces they
// separate are gone.
const recordChangeRetention = 720 * time.Hour

// recordingSegment is one entry of the playback server's /list response.
type recordingSegment struct {
	Start    string  `json:"start"`
	Duration float64 `json:"duration"`
}

// list returns the recorded segments of a path, newest first. A path with no
// recordings yields an empty slice (MediaMTX answers 404 for it).
func (c *playbackClient) list(ctx context.Context, path string) ([]recordingSegment, error) {
	u := c.base + "/list?path=" + url.QueryEscape(path)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.listHC.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	// A path that was never recorded has no directory yet; mediamtx 1.19.3
	// answers 400 ("lstat ...: no such file or directory") — some versions
	// use 404. Both mean "no recordings".
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusBadRequest {
		return []recordingSegment{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mediamtx playback list: status %d", resp.StatusCode)
	}
	var segs []recordingSegment
	if err := json.NewDecoder(resp.Body).Decode(&segs); err != nil {
		return nil, err
	}
	return segs, nil
}

// checkStreamVisibleToCaller applies the team-visibility rule shared by live
// playback and recordings: admins see everything, other users only streams
// of their teams (unassigned streams are admin-only). Writes the error
// response itself and returns false when access is denied (or on error).
func (s *server) checkStreamVisibleToCaller(w http.ResponseWriter, r *http.Request, st store.Stream) bool {
	claims := claimsFrom(r.Context())
	if claims.IsAdmin() {
		return true
	}
	member := false
	if st.TeamID != nil {
		var err error
		member, err = s.st.IsTeamMember(r.Context(), *st.TeamID, claims.Subject)
		if err != nil {
			s.internalError(w, "check team membership", err)
			return false
		}
	}
	if !member {
		writeError(w, http.StatusForbidden, "not_team_member", "stream is not assigned to any of your teams")
		return false
	}
	return true
}

// --- GET /api/v1/streams/{id}/recordings (requireUser) ---

func (s *server) handleListRecordings(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	st, found, err := s.st.GetStreamByID(r.Context(), id)
	if err != nil {
		s.internalError(w, "get stream", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	if !s.checkStreamVisibleToCaller(w, r, st) {
		return
	}

	groups, err := s.serverRecordings(r.Context(), st)
	if err != nil {
		if r.Context().Err() != nil {
			return // the client has gone
		}
		if errors.Is(err, errPlaybackUnavailable) {
			s.log.Error("mediamtx playback list failed", "path", st.Path, "err", err)
			writeError(w, http.StatusBadGateway, "playback_unavailable",
				"the recording server is unreachable; try again later")
			return
		}
		s.internalError(w, "list recordings", err)
		return
	}

	// Opportunistic cleanup: labels older than 31 days point at segments the
	// 30-day MediaMTX retention has deleted anyway. Best-effort, cheap.
	if err := s.st.PruneRecordingLabels(r.Context(), time.Now().Add(-31*24*time.Hour)); err != nil {
		s.log.Warn("prune recording labels failed", "err", err)
	}
	if err := s.st.PruneRecordChanges(r.Context(), time.Now().Add(-recordChangeRetention)); err != nil {
		s.log.Warn("prune record changes failed", "err", err)
	}

	// Admin-set labels, stored under the start of every piece of a
	// recording; a recording shows the label of its earliest labelled piece.
	labels, err := s.st.ListRecordingLabels(r.Context(), st.ID)
	if err != nil {
		s.internalError(w, "list recording labels", err)
		return
	}
	nameByStart := make(map[int64]string, len(labels))
	for _, l := range labels {
		nameByStart[l.StartTS.UnixNano()] = l.Name
	}

	type recordingBody struct {
		Source          string  `json:"source"` // "server" (MediaMTX) or "app" (uploaded)
		ID              string  `json:"id,omitempty"`
		DeviceName      *string `json:"device_name,omitempty"`
		Start           string  `json:"start"`
		DurationSeconds float64 `json:"duration_seconds"`
		Name            *string `json:"name"`
		SizeBytes       *int64  `json:"size_bytes"`
		// Server recordings only.
		PieceCount *int    `json:"piece_count,omitempty"`
		End        *string `json:"end,omitempty"`
		InProgress *bool   `json:"in_progress,omitempty"`

		ts time.Time `json:"-"`
	}
	out := make([]recordingBody, 0, len(groups))
	for _, g := range groups {
		pieces, end, inProgress := len(g.Pieces), g.End.UTC().Format(time.RFC3339Nano), g.InProgress
		b := recordingBody{
			Source:          "server",
			Start:           g.Start.UTC().Format(time.RFC3339Nano),
			DurationSeconds: g.Duration.Seconds(),
			SizeBytes:       g.Size,
			PieceCount:      &pieces,
			End:             &end,
			InProgress:      &inProgress,
			ts:              g.Start,
		}
		for _, p := range g.Pieces {
			if name, ok := nameByStart[p.Start.UnixNano()]; ok {
				b.Name = &name
				break
			}
		}
		out = append(out, b)
	}
	uploads, err := s.st.ListStreamUploads(r.Context(), st.ID)
	if err != nil {
		s.internalError(w, "list stream uploads", err)
		return
	}
	for _, u := range uploads {
		deviceName, size := u.DeviceName, u.SizeBytes
		out = append(out, recordingBody{
			Source:          "app",
			ID:              u.ID,
			DeviceName:      &deviceName,
			Start:           u.StartTS.UTC().Format(time.RFC3339Nano),
			DurationSeconds: float64(u.DurationMs) / 1000,
			Name:            u.Name,
			SizeBytes:       &size,
			ts:              u.StartTS,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ts.After(out[j].ts) }) // newest first
	writeJSON(w, http.StatusOK, map[string]any{"recordings": out})
}

// --- PUT /api/v1/admin/streams/{id}/recordings/label (requireAdmin) ---

// handleSetRecordingLabel names the recording starting at start (from the
// recordings list): the name is stored under the start of every piece. An
// empty (or whitespace-only) name deletes it from every piece — the
// recording falls back to its default display. When the pieces are unknown
// (/list unreachable, or start is not the start of a recording), only start
// itself is named. Renaming is admin-only; viewers see the labels.
func (s *server) handleSetRecordingLabel(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	var req struct {
		Start string `json:"start"`
		Name  string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	start, err := time.Parse(time.RFC3339Nano, req.Start)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_start", "start must be an RFC 3339 timestamp")
		return
	}
	name := strings.TrimSpace(req.Name)
	if nameTooLong(name) {
		writeError(w, http.StatusBadRequest, "invalid_name", nameTooLongMsg)
		return
	}
	st, found, err := s.st.GetStreamByID(r.Context(), id)
	if err != nil {
		s.internalError(w, "get stream", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}

	starts, pieces := s.recordingLabelStarts(r.Context(), st, start)
	if name == "" {
		err = s.st.DeleteRecordingLabels(r.Context(), id, starts)
	} else {
		err = s.st.SetRecordingLabels(r.Context(), id, starts, name)
	}
	if err != nil {
		if errors.Is(err, store.ErrStreamNotFound) { // deleted concurrently
			writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
			return
		}
		s.internalError(w, "set recording label", err)
		return
	}
	s.audit(r, "recording.label", id, map[string]any{"start": req.Start, "name": name, "pieces": pieces})
	w.WriteHeader(http.StatusNoContent)
}

// recordingLabelStarts returns the starts under which the name of the
// recording starting at start is kept, and its number of pieces: the start
// of every file of every piece (MediaMTX deletes expired files one by one, so
// a piece's start moves to its next file), and the start of a piece without
// files. Just start, as one piece, when no recording starts there or the
// recordings cannot be listed.
func (s *server) recordingLabelStarts(ctx context.Context, st store.Stream, start time.Time) ([]time.Time, int) {
	groups, err := s.serverRecordings(ctx, st)
	if err != nil {
		s.log.Warn("recording pieces unknown, using the start alone", "path", st.Path, "err", err)
		return []time.Time{start}, 1
	}
	for _, g := range groups {
		if g.Start.Equal(start) {
			return pieceLabelStarts(g.Pieces), len(g.Pieces)
		}
	}
	return []time.Time{start}, 1
}

// pieceLabelStarts returns the start of every piece and of each of its files,
// each once.
func pieceLabelStarts(pieces []recPiece) []time.Time {
	var starts []time.Time
	seen := map[int64]bool{}
	add := func(t time.Time) {
		if !seen[t.UnixNano()] {
			seen[t.UnixNano()] = true
			starts = append(starts, t)
		}
	}
	for _, p := range pieces {
		add(p.Start)
		for _, f := range p.Files {
			add(f.Start)
		}
	}
	return starts
}

// --- DELETE /api/v1/admin/streams/{id}/recordings?start=... (requireAdmin) ---

// deleteRecordingSegment removes the segment file named after start via the
// MediaMTX control API and returns the MediaMTX status code: 200 = deleted;
// MediaMTX 1.22.1 answers 400 for a file that is not there.
func (c *mtxClient) deleteRecordingSegment(ctx context.Context, path string, start time.Time) (int, error) {
	u := c.base + "/v3/recordings/deletesegment?path=" + url.QueryEscape(path) +
		"&start=" + url.QueryEscape(start.Format(time.RFC3339Nano))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, u, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body) //nolint:errcheck
	return resp.StatusCode, nil
}

// handleDeleteRecording permanently deletes the recording starting at start
// (from the recordings list): every file of every piece, newest first, and
// the labels of the pieces left without a file. A recording still being
// written cannot be deleted, nor one whose end differs from end, the end the
// list showed (a session joined since). A failure after some files went answers
// recording_delete_incomplete; the pieces left stay listed.
func (s *server) handleDeleteRecording(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	start, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("start"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_start", "start must be an RFC 3339 timestamp")
		return
	}
	// end: the recording's end as the list showed it. Optional, so that a
	// panel loaded before it existed keeps working.
	var seenEnd *time.Time
	if v := r.URL.Query().Get("end"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_end", "end must be an RFC 3339 timestamp")
			return
		}
		seenEnd = &t
	}
	st, found, err := s.st.GetStreamByID(r.Context(), id)
	if err != nil {
		s.internalError(w, "get stream", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}

	groups, err := s.serverRecordingsForDelete(r.Context(), st)
	if err != nil {
		if r.Context().Err() != nil {
			return // the client has gone; nothing was deleted
		}
		if errors.Is(err, errPlaybackUnavailable) {
			s.log.Error("mediamtx playback list failed", "path", st.Path, "err", err)
			writeError(w, http.StatusBadGateway, "playback_unavailable",
				"the recording server is unreachable; try again later")
			return
		}
		s.internalError(w, "list recordings", err)
		return
	}
	i := slices.IndexFunc(groups, func(g recGroup) bool { return g.Start.Equal(start) })
	if i < 0 {
		writeError(w, http.StatusNotFound, "recording_not_found", "no recording starts at this time")
		return
	}
	g := groups[i]
	if g.InProgress {
		writeError(w, http.StatusConflict, "recording_in_progress", "the recording is still being written")
		return
	}
	if seenEnd != nil && !g.End.Equal(*seenEnd) {
		writeError(w, http.StatusConflict, "recording_changed", "the recording changed since the list was loaded")
		return
	}

	// Once files go, the rest of the work must not stop with the client.
	ctx := context.WithoutCancel(r.Context())
	if p := g.Pieces[0]; len(g.Pieces) == 1 && len(p.Files) == 0 {
		s.deleteRecordingPiece(ctx, w, r, st, start, p)
		return
	}

	left := make([]int, len(g.Pieces)) // files left per piece
	for k, p := range g.Pieces {
		left[k] = len(p.Files)
	}
	deleted, stopped := 0, false
	for k := len(g.Pieces) - 1; k >= 0 && !stopped; k-- {
		for j := len(g.Pieces[k].Files) - 1; j >= 0; j-- {
			if !s.deleteRecordingFile(ctx, st.Path, g.Pieces[k].Files[j]) {
				stopped = true
				break
			}
			deleted++
			left[k]--
		}
	}
	if deleted == 0 {
		writeError(w, http.StatusBadGateway, "playback_unavailable", "the recording server did not delete the recording")
		return
	}

	s.recLayouts.invalidatePath(st.Path)
	// What the answer, the audit and the labels report is what is left on
	// disk in the pieces' spans: a file MediaMTX reported deleted, or one no
	// piece held (left out of the inventory), may still be there.
	if onDisk, err := recFilesLeft(s.recordingsDirFor(st.Path), g.Pieces); err != nil {
		s.log.Warn("recordings dir not re-read after a delete", "path", st.Path, "err", err)
	} else {
		left = onDisk
	}
	remaining := 0
	var gone []recPiece
	for k, p := range g.Pieces {
		remaining += left[k]
		if left[k] == 0 {
			gone = append(gone, p)
		}
	}
	stopped = stopped || remaining > 0
	if len(gone) > 0 {
		// Best-effort: the files are already gone.
		if err := s.st.DeleteRecordingLabels(ctx, id, pieceLabelStarts(gone)); err != nil {
			s.log.Warn("delete recording labels failed", "err", err)
		}
	}
	s.audit(r, "recording.delete", id, map[string]any{
		"start": start.Format(time.RFC3339Nano), "path": st.Path, "pieces": len(g.Pieces), "complete": !stopped,
	})
	if stopped {
		writeError(w, http.StatusBadGateway, "recording_delete_incomplete", "some files of the recording were not deleted")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// recFilesLeft counts, per piece, the segment files of dir named in the
// piece's span.
func recFilesLeft(dir string, pieces []recPiece) ([]int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	left := make([]int, len(pieces))
	for _, e := range entries {
		start, ok := recmux.ParseFilename(e.Name())
		if !ok || e.IsDir() {
			continue
		}
		for k := range pieces {
			if pieces[k].inSpan(start) {
				left[k]++
				break
			}
		}
	}
	return left, nil
}

// deleteRecordingFile deletes one segment file of a recording through
// MediaMTX and reports whether it is gone: deleted, or no longer on disk
// whatever MediaMTX answered.
func (s *server) deleteRecordingFile(ctx context.Context, path string, f recmux.FileInfo) bool {
	code, err := s.mtx.deleteRecordingSegment(ctx, path, f.Start)
	if err == nil && code >= 200 && code < 300 {
		return true
	}
	if _, serr := os.Stat(f.Path); errors.Is(serr, fs.ErrNotExist) {
		return true
	}
	s.log.Error("mediamtx delete segment failed", "path", path, "file", f.Path, "status", code, "err", err)
	return false
}

// deleteRecordingPiece deletes a recording of one piece whose files are not
// visible to the server (no recordings directory, or no file of that name)
// with one MediaMTX call at the piece's start. That call deletes one file:
// when /list then shows an entry in the piece's span (the session's next
// file), the delete is incomplete.
func (s *server) deleteRecordingPiece(ctx context.Context, w http.ResponseWriter, r *http.Request, st store.Stream, start time.Time, p recPiece) {
	code, err := s.mtx.deleteRecordingSegment(ctx, st.Path, p.Start)
	if err != nil {
		s.log.Error("mediamtx delete segment failed", "path", st.Path, "err", err)
		writeError(w, http.StatusBadGateway, "playback_unavailable",
			"the recording server is unreachable; try again later")
		return
	}
	switch {
	case code == http.StatusNotFound:
		writeError(w, http.StatusNotFound, "recording_not_found", "no such recording segment")
		return
	case code < 200 || code >= 300:
		s.log.Error("mediamtx delete segment unexpected status", "path", st.Path, "status", code)
		writeError(w, http.StatusBadGateway, "playback_unavailable", "unexpected recording server response")
		return
	}
	s.recLayouts.invalidatePath(st.Path)

	complete := true
	if segs, err := s.playback.list(ctx, st.Path); err != nil {
		s.log.Warn("recordings not re-listed after a delete", "path", st.Path, "err", err)
	} else {
		for _, seg := range segs {
			if ts, err := time.Parse(time.RFC3339Nano, seg.Start); err == nil && p.inSpan(ts) {
				complete = false
				break
			}
		}
	}
	if complete {
		// Best-effort: drop the piece's label; the segment is already gone.
		if err := s.st.DeleteRecordingLabels(ctx, st.ID, []time.Time{p.Start}); err != nil {
			s.log.Warn("delete recording label failed", "err", err)
		}
	}
	s.audit(r, "recording.delete", st.ID, map[string]any{
		"start": start.Format(time.RFC3339Nano), "path": st.Path, "pieces": 1, "complete": complete,
	})
	if !complete {
		writeError(w, http.StatusBadGateway, "recording_delete_incomplete", "some files of the recording were not deleted")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- GET /api/v1/streams/{id}/recordings/media (token-authenticated) ---

// handleRecordingMedia streams a recorded segment through the server. There
// is no Authorization header (the HTML5 <video> element cannot send one):
// access is granted by a valid playback token for the stream's path, issued
// by POST /streams/{id}/playback (which enforces team visibility). The MP4 is
// assembled from the recordings volume (recmux) so Range requests work;
// when that fails the MediaMTX playback server is proxied instead. whole=1
// asks for the whole recording starting at start (serveWholeRecording).
func (s *server) handleRecordingMedia(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	st, found, err := s.st.GetStreamByID(r.Context(), id)
	if err != nil {
		s.internalError(w, "get stream", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}

	q := r.URL.Query()
	// Required scope "all": only tokens issued by the authenticated
	// POST /streams/{id}/playback (team-visibility checked) may pull
	// recordings. A "live"-scoped token — the only kind handed to anonymous
	// public-view visitors — does not satisfy this and is rejected here,
	// even though it is otherwise a validly-signed, unexpired token.
	if !auth.VerifyPlaybackToken(s.cfg.PlaybackSecret, st.Path, auth.PlaybackScopeAll, q.Get("token"), time.Now()) {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing, invalid or expired playback token")
		return
	}
	start := q.Get("start")
	startTS, err := time.Parse(time.RFC3339Nano, start)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_start", "start must be an RFC 3339 timestamp")
		return
	}
	// NaN, ±Inf and values past time.Duration's range parse as floats; a
	// value under a nanosecond converts to 0.
	duration, err := strconv.ParseFloat(q.Get("duration"), 64)
	dur := time.Duration(0)
	if err == nil && duration > 0 && duration < float64(math.MaxInt64)/float64(time.Second) {
		dur = time.Duration(duration * float64(time.Second))
	}
	if dur <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_duration", "duration must be a positive number of seconds")
		return
	}

	// Nothing is recorded after now: such a range is refused without a
	// lookup or a build.
	if now := time.Now(); startTS.After(now) || startTS.Add(dur).After(now.Add(recFutureSlack)) {
		writeError(w, http.StatusNotFound, "recording_not_found", "no recording with this start and duration")
		return
	}

	if q.Get("whole") == "1" {
		s.serveWholeRecording(w, r, st, startTS, dur, start, duration)
		return
	}
	key := recLayoutKey(st.Path, startTS, dur)
	asked := key
	group := key
	if !s.recLayouts.has(key) {
		// A failure is answered for recFailTTL under the key asked for as
		// well as under the key it was cut to, without asking /list again.
		if ferr := s.recLayouts.failedErr(key); ferr != nil {
			s.recordingMediaFailed(w, r, st, ferr, 1, start, duration)
			return
		}
		// Cut the duration at the end of the publisher session holding
		// start, so a longer one builds nothing beyond it and shares this
		// layout; builds over the files of one session run one at a time.
		segs, err := s.playback.list(r.Context(), st.Path)
		if err != nil {
			s.recordingMediaFailed(w, r, st, fmt.Errorf("%w: %w", errPlaybackUnavailable, err), 1, start, duration)
			return
		}
		sessStart, sessEnd, ok := sessionAt(segs, startTS)
		if !ok {
			// Not recorded per MediaMTX: no build; MediaMTX answers.
			s.recLayouts.fail(asked, recmux.ErrNotFound)
			s.recordingMediaFailed(w, r, st, recmux.ErrNotFound, 1, start, duration)
			return
		}
		if startTS.Add(dur).After(sessEnd) {
			dur = sessEnd.Sub(startTS)
			duration = dur.Seconds()
			key = recLayoutKey(st.Path, startTS, dur)
		}
		group = recLayoutGroupWhole(st.Path, sessStart)
	}
	dir := s.recordingsDirFor(st.Path)
	err = s.serveRecordingLayout(w, r, key, group, func() (*recmux.Layout, error) {
		return recmux.BuildContext(r.Context(), dir, startTS, dur)
	})
	if err != nil {
		if ferr := s.recLayouts.failedErr(key); ferr != nil && key != asked {
			s.recLayouts.fail(asked, ferr)
		}
		s.recordingMediaFailed(w, r, st, err, 1, start, duration)
	}
}

// recFutureSlack is how far past the server's clock a requested range may
// end: the media timestamps of a recording in progress may run slightly
// ahead of the wall clock.
const recFutureSlack = time.Minute

// sessionAt returns the bounds of the MediaMTX list entry (one publisher
// session) that holds t; ok is false when none does.
func sessionAt(segs []recordingSegment, t time.Time) (start, end time.Time, ok bool) {
	for _, sg := range segs {
		s, err := time.Parse(time.RFC3339Nano, sg.Start)
		if err != nil || !(sg.Duration > 0 && sg.Duration < float64(math.MaxInt64)/float64(time.Second)) {
			continue
		}
		e := s.Add(time.Duration(sg.Duration * float64(time.Second)))
		if !t.Before(s) && t.Before(e) {
			return s, e, true
		}
	}
	return time.Time{}, time.Time{}, false
}

// errNoSuchRecording: no recording of the stream starts at the requested
// start, or it is shorter than the requested duration even with every piece
// complete (pieces deleted or expired).
var errNoSuchRecording = errors.New("no such recording")

// recBuildError is a failed layout build of a whole recording, with the
// number of pieces of the recording: requests waiting on the same build get
// the error without having seen the recording.
type recBuildError struct {
	pieces int
	err    error
}

func (e *recBuildError) Error() string { return e.err.Error() }
func (e *recBuildError) Unwrap() error { return e.err }

// recordingMediaError maps a failed media request to its response: proxy
// means the MediaMTX playback server answers instead, which it can only for
// a recording of one piece. pieces is the number of pieces of the recording
// (1 without whole=1; 0 when unknown). MediaMTX muxes with the same pmp4 and
// would wrap an MP4 above 4 GiB as well, so ErrTooLarge is never proxied.
func recordingMediaError(err error, pieces int) (status int, code string, proxy bool) {
	var mismatch *recmux.MismatchError
	switch {
	case errors.Is(err, errNoSuchRecording):
		return http.StatusNotFound, "recording_not_found", false
	case errors.Is(err, errPlaybackUnavailable):
		return http.StatusBadGateway, "playback_unavailable", false
	case errors.Is(err, recmux.ErrTooLarge):
		return http.StatusInternalServerError, "internal_error", false
	case pieces == 1:
		return 0, "", true
	case errors.Is(err, recmux.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return http.StatusNotFound, "recording_not_found", false
	case errors.As(err, &mismatch):
		return http.StatusConflict, "recording_changed", false
	default:
		return http.StatusInternalServerError, "internal_error", false
	}
}

// serveRecordingLayout serves the layout cached under key, building it with
// build when absent, with full Range support. On an error nothing is written
// and the caller answers; headers go out only after the files opened, so a
// failure never yields part of a file.
func (s *server) serveRecordingLayout(w http.ResponseWriter, r *http.Request, key, group string, build func() (*recmux.Layout, error)) error {
	var rd *recmux.Reader
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var l *recmux.Layout
		if l, err = s.recLayouts.getFor(r.Context(), gateKey(clientIP(r)), key, group, build); err != nil {
			break
		}
		if rd, err = l.Open(); err == nil {
			break
		}
		s.recLayouts.invalidate(key, l) // files changed under the cached layout
	}
	if err != nil {
		return err
	}
	defer rd.Close()
	w.Header().Set("Content-Type", "video/mp4")
	http.ServeContent(w, r, "", time.Time{}, rd)
	return nil
}

// serveWholeRecording serves the recording starting at start, all its pieces
// joined into one MP4, cut at dur: the length the list reported, which
// freezes the content of a recording still in progress. The recording is
// looked up only when its layout is not cached.
func (s *server) serveWholeRecording(w http.ResponseWriter, r *http.Request, st store.Stream, start time.Time, dur time.Duration, startParam string, duration float64) {
	build := func() (*recmux.Layout, error) {
		groups, err := s.serverRecordings(r.Context(), st)
		if err != nil {
			return nil, err
		}
		// The length with every piece complete: a URL made while the last
		// piece was closed stays valid while that piece counts as in progress
		// again (a reconnecting source), since dur still cuts the content.
		i := slices.IndexFunc(groups, func(g recGroup) bool { return g.Start.Equal(start) })
		if i < 0 || groups[i].Longest+time.Millisecond < dur {
			return nil, errNoSuchRecording
		}
		g := groups[i]
		var l *recmux.Layout
		if len(g.Pieces) == 1 && !g.Pieces[0].Readable {
			// No files of its own (or not readable): today's lookup by time,
			// which also joins legacy files without mtxi.
			l, err = recmux.BuildContext(r.Context(), s.recordingsDirFor(st.Path), start, dur)
		} else {
			pieces := make([]recmux.Piece, len(g.Pieces))
			for k, p := range g.Pieces {
				for _, f := range p.Files {
					pieces[k].Files = append(pieces[k].Files, f.Path)
				}
			}
			l, err = recmux.BuildPiecesContext(r.Context(), pieces, dur, s.recJoin().Policy)
			// A build stopped by its request says nothing about the file.
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				s.recFiles.noteBuildError(err)
			}
		}
		if err != nil {
			return nil, &recBuildError{pieces: len(g.Pieces), err: err}
		}
		return l, nil
	}

	err := s.serveRecordingLayout(w, r, recLayoutKeyWhole(st.Path, start, dur), recLayoutGroupWhole(st.Path, start), build)
	if err != nil {
		pieces := 0
		var be *recBuildError
		if errors.As(err, &be) {
			pieces = be.pieces
		}
		s.recordingMediaFailed(w, r, st, err, pieces, startParam, duration)
	}
}

// recordingMediaFailed answers a media request whose MP4 could not be served
// from the recordings volume (see recordingMediaError).
func (s *server) recordingMediaFailed(w http.ResponseWriter, r *http.Request, st store.Stream, err error, pieces int, start string, duration float64) {
	if r.Context().Err() != nil {
		return // client went away; nothing to write
	}
	status, code, proxy := recordingMediaError(err, pieces)
	switch {
	case proxy:
		if !errors.Is(err, context.Canceled) && !errors.Is(err, recmux.ErrNotFound) && !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("recording mux failed, proxying MediaMTX", "path", st.Path, "err", err)
		}
		s.proxyRecordingMedia(w, r, st, start, duration)
	case status == http.StatusNotFound:
		writeError(w, status, code, "no recording with this start and duration")
	case status == http.StatusConflict:
		s.log.Warn("recording files changed", "path", st.Path, "err", err)
		writeError(w, status, code, "the recording's files no longer match the list")
	case status == http.StatusBadGateway:
		s.log.Error("mediamtx playback list failed", "path", st.Path, "err", err)
		writeError(w, status, code, "the recording server is unreachable; try again later")
	default:
		s.internalError(w, "recording mux", err)
	}
}

// proxyRecordingMedia streams the segment from the MediaMTX playback server.
func (s *server) proxyRecordingMedia(w http.ResponseWriter, r *http.Request, st store.Stream, start string, duration float64) {
	u := s.playback.base + "/get?path=" + url.QueryEscape(st.Path) +
		"&start=" + url.QueryEscape(start) +
		"&duration=" + url.QueryEscape(strconv.FormatFloat(duration, 'f', -1, 64)) +
		"&format=mp4"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
	if err != nil {
		s.internalError(w, "build playback request", err)
		return
	}
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := s.playback.mediaHC.Do(req)
	if err != nil {
		s.log.Error("mediamtx playback get failed", "path", st.Path, "err", err)
		writeError(w, http.StatusBadGateway, "playback_unavailable",
			"the recording server is unreachable; try again later")
		return
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
		for _, h := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
			if v := resp.Header.Get(h); v != "" {
				w.Header().Set(h, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		if _, err := io.Copy(w, resp.Body); err != nil {
			// Client went away or MediaMTX dropped mid-stream; headers are
			// already sent, so just log.
			s.log.Warn("recording media copy interrupted", "path", st.Path, "err", err)
		}
	case http.StatusNotFound:
		writeError(w, http.StatusNotFound, "recording_not_found", "no recording at this start time")
	default:
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		s.log.Error("mediamtx playback get unexpected status",
			"path", st.Path, "status", resp.StatusCode, "body", string(msg))
		writeError(w, http.StatusBadGateway, "playback_unavailable",
			"the recording server returned an unexpected response")
	}
}
