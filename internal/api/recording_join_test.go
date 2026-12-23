package api

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/pmp4"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// wholeABC are three publisher sessions of stream A: A in two files
// (invPieceA, 6.016666 s), B and C of 2 s (2.016666 s), 1 s and 0.2 s apart.
func wholeABC() (a1, a2, b, c recmuxtest.Segment) {
	a1, a2 = invPieceA()
	bStart := a1.Start.Add(invALongest + time.Second).Truncate(time.Microsecond)
	cStart := bStart.Add(2*time.Second + 16666666*time.Nanosecond + 200*time.Millisecond).Truncate(time.Microsecond)
	b = recmuxtest.Segment{Start: bStart, Mtxi: invMtxi('B', 0, 0), Parts: 2, Audio: true}
	c = recmuxtest.Segment{Start: cStart, Mtxi: invMtxi('C', 0, 0), Parts: 2, Audio: true}
	return a1, a2, b, c
}

func (e *recJoinEnv) get(t *testing.T, url, rng string) *httptest.ResponseRecorder {
	t.Helper()
	var hdr map[string]string
	if rng != "" {
		hdr = map[string]string{"Range": rng}
	}
	return doJSON(t, e.h, http.MethodGet, url, nil, hdr)
}

// wholeURL is the whole-recording media URL of g, as the panel builds it.
func (e *recJoinEnv) wholeURL(g recGroup) string {
	return e.mediaURL(g.Start, g.Duration.Seconds(), true)
}

func onlyGroup(t *testing.T, groups []recGroup, pieces int) recGroup {
	t.Helper()
	if len(groups) != 1 || len(groups[0].Pieces) != pieces {
		t.Fatalf("groups %v, want one group of %d pieces", grpCounts(groups), pieces)
	}
	return groups[0]
}

// wantMP4 checks that body is an MP4 with exactly the samples of segs, in
// order, on both tracks.
func wantMP4(t *testing.T, body []byte, segs ...recmuxtest.Segment) {
	t.Helper()
	var p pmp4.Presentation
	if err := p.Unmarshal(bytes.NewReader(body)); err != nil {
		t.Fatalf("unmarshal MP4 (%d bytes): %v", len(body), err)
	}
	for _, tr := range p.Tracks {
		var want [][]byte
		for _, seg := range segs {
			n := seg.VideoSamples()
			if tr.ID == recmuxtest.AudioTrackID {
				n = seg.AudioSamples()
			}
			for i := range n {
				want = append(want, recmuxtest.SamplePayload(seg, tr.ID, i))
			}
		}
		if len(tr.Samples) != len(want) {
			t.Fatalf("track %d: %d samples, want %d", tr.ID, len(tr.Samples), len(want))
		}
		for i, sa := range tr.Samples {
			pl, err := sa.GetPayload()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(pl, want[i]) {
				t.Fatalf("track %d sample %d: payload mismatch", tr.ID, i)
			}
		}
	}
	if len(p.Tracks) != 2 {
		t.Fatalf("%d tracks, want 2", len(p.Tracks))
	}
}

func wantErrorCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status || errCode(t, rec) != code {
		t.Fatalf("status %d body %q, want %d %s", rec.Code, rec.Body.String(), status, code)
	}
}

func TestWholeRecordingMedia(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, c := wholeABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	e.addPiece(t, c)
	g := onlyGroup(t, e.groups(t), 3)

	full := e.get(t, e.wholeURL(g), "")
	if full.Code != http.StatusOK || full.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("status %d content type %q body %q", full.Code, full.Header().Get("Content-Type"), full.Body.String())
	}
	body := full.Body.Bytes()
	wantMP4(t, body, a1, a2, b, c)
	if n := e.proxied.Load(); n != 0 {
		t.Fatalf("MediaMTX /get requests = %d, want 0", n)
	}

	for _, seg := range []recmuxtest.Segment{a1, b, c} {
		off := bytes.Index(body, recmuxtest.SamplePayload(seg, recmuxtest.VideoTrackID, 0))
		if off < 100 {
			t.Fatalf("first video payload of %s at %d", seg.Start, off)
		}
		rec := e.get(t, e.wholeURL(g), fmt.Sprintf("bytes=%d-%d", off-100, off+99))
		if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), body[off-100:off+100]) {
			t.Fatalf("range around %s: status %d, %d bytes differ from the full body", seg.Start, rec.Code, rec.Body.Len())
		}
	}
}

func TestWholeRecordingSinglePieceMatchesLegacy(t *testing.T) {
	e := newRecJoinEnv(t)
	_, _, b, _ := wholeABC()
	e.addPiece(t, b)
	g := onlyGroup(t, e.groups(t), 1)

	whole := e.get(t, e.wholeURL(g), "")
	legacy := e.get(t, e.mediaURL(g.Start, g.Duration.Seconds(), false), "")
	if whole.Code != http.StatusOK || legacy.Code != http.StatusOK {
		t.Fatalf("status whole %d, legacy %d", whole.Code, legacy.Code)
	}
	if !bytes.Equal(whole.Body.Bytes(), legacy.Body.Bytes()) {
		t.Fatalf("whole=1 (%d bytes) differs from the legacy request (%d bytes)", whole.Body.Len(), legacy.Body.Len())
	}
	wantMP4(t, whole.Body.Bytes(), b)
}

func TestWholeRecordingStableWhileRecording(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, c := wholeABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	e.touch(t, b, time.Now()) // B is still being written
	g := onlyGroup(t, e.groups(t), 2)
	if !g.InProgress {
		t.Fatal("group not in progress")
	}
	url := e.wholeURL(g)
	first := e.get(t, url, "")
	if first.Code != http.StatusOK {
		t.Fatalf("status %d", first.Code)
	}
	body1 := first.Body.Bytes()
	wantMP4(t, body1, a1, a2, b)

	// The recorder appends a part to B, then the publisher reconnects: C.
	grown := b
	grown.Parts++
	recmuxtest.WriteSegment(t, e.dir, grown)
	e.touch(t, grown, time.Now())
	e.addPiece(t, c)
	e.touch(t, c, time.Now())

	if rec := e.get(t, url, "bytes=0-499"); rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), body1[:500]) {
		t.Fatalf("cached layout: status %d, first 500 bytes differ", rec.Code)
	}
	e.srv.recLayouts.invalidatePath("s-aaa111")
	if rec := e.get(t, url, ""); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), body1) {
		t.Fatalf("rebuilt layout: status %d, %d bytes, want the first %d bytes", rec.Code, rec.Body.Len(), len(body1))
	}

	g2 := onlyGroup(t, e.groups(t), 3)
	rec := e.get(t, e.wholeURL(g2), "")
	if rec.Code != http.StatusOK || rec.Body.Len() <= len(body1) {
		t.Fatalf("fresh URL: status %d, %d bytes, want more than %d", rec.Code, rec.Body.Len(), len(body1))
	}
	wantMP4(t, rec.Body.Bytes(), a1, a2, grown, c)
}

func TestWholeRecordingURLSurvivesInProgressFlip(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, _ := wholeABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	g := onlyGroup(t, e.groups(t), 2)
	if g.InProgress {
		t.Fatal("group in progress, want closed")
	}
	url := e.wholeURL(g)
	first := e.get(t, url, "")
	if first.Code != http.StatusOK {
		t.Fatalf("status %d", first.Code)
	}

	// B counts as in progress again (as when the source reconnects): its
	// listed length drops to its shortest track end.
	e.touch(t, b, time.Now())
	if g2 := onlyGroup(t, e.groups(t), 2); !g2.InProgress || g2.Duration >= g.Duration {
		t.Fatalf("group in progress %v duration %v, want in progress and shorter than %v", g2.InProgress, g2.Duration, g.Duration)
	}
	e.srv.recLayouts.invalidatePath("s-aaa111")
	rec := e.get(t, url, "")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), first.Body.Bytes()) {
		t.Fatalf("URL of the closed recording: status %d, %d bytes, want the first %d bytes", rec.Code, rec.Body.Len(), first.Body.Len())
	}
}

// RECORDING_JOIN_PARAMS: under same-codec (the default) pieces whose picture
// parameters differ join, at list and mux level; under identical they split.
func TestRecordingJoinParamsSetting(t *testing.T) {
	segs := func() (a1, a2, b, c recmuxtest.Segment) {
		a1, a2, b, c = wholeABC()
		b.SPS = recmuxtest.AltSPS // B has another picture size
		return a1, a2, b, c
	}
	for _, tc := range []struct {
		setting string
		groups  []int
	}{
		{"", []int{3}}, // unset in test configs: the default
		{"same-codec", []int{3}},
		{"identical", []int{1, 1, 1}}, // C differs from B, the head of its recording
	} {
		t.Run("setting "+tc.setting, func(t *testing.T) {
			e := newRecJoinEnv(t)
			e.srv.cfg.RecordingJoinParams = tc.setting
			a1, a2, b, c := segs()
			e.addPiece(t, a1, a2)
			e.addPiece(t, b)
			e.addPiece(t, c)
			groups := e.groups(t)
			if got := grpCounts(groups); !slices.Equal(got, tc.groups) {
				t.Fatalf("groups of %v pieces, want %v", got, tc.groups)
			}
			rec := e.get(t, e.wholeURL(groups[0]), "")
			if rec.Code != http.StatusOK {
				t.Fatalf("whole recording: status %d body %q", rec.Code, rec.Body.String())
			}
			if len(groups) == 1 {
				wantMP4(t, rec.Body.Bytes(), a1, a2, b, c)
			} else {
				wantMP4(t, rec.Body.Bytes(), a1, a2)
			}
		})
	}

	// The mux reads the same setting: a URL of the recording joined under
	// same-codec is refused once the setting is identical.
	e := newRecJoinEnv(t)
	a1, a2, b, c := segs()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	e.addPiece(t, c)
	g := onlyGroup(t, e.groups(t), 3)
	e.srv.cfg.RecordingJoinParams = "identical"
	wantErrorCode(t, e.get(t, e.wholeURL(g), ""), http.StatusNotFound, "recording_not_found")
}

// A part damaged in the middle of B's file: the list's header walk does not
// see it, so B joins; the first whole-recording build fails on it and the
// server remembers that for the file. The next list keeps B out of the join
// (it stands alone, unreadable) and the recordings around it play.
func TestWholeRecordingDamagedMiddleFile(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, _ := wholeABC()
	b.Parts = 4
	c := recmuxtest.Segment{Start: b.Start.Add(4*time.Second + 16666666*time.Nanosecond + 200*time.Millisecond).Truncate(time.Microsecond),
		Mtxi: invMtxi('C', 0, 0), Parts: 2, Audio: true}
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	e.addPiece(t, c)
	corruptTrackID(t, filepath.Join(e.dir, recmuxtest.FileName(b.Start)), 2)
	e.touch(t, b, time.Now().Add(-time.Hour))
	g := onlyGroup(t, e.groups(t), 3)

	wantErrorCode(t, e.get(t, e.wholeURL(g), ""), http.StatusInternalServerError, "internal_error")

	groups := e.groups(t)
	if got := grpCounts(groups); !slices.Equal(got, []int{1, 1, 1}) || groups[1].Pieces[0].Readable {
		t.Fatalf("groups of %v pieces (B readable %v), want A, B unreadable, C apart", got, len(groups) > 1 && groups[1].Pieces[0].Readable)
	}
	for i, want := range [][]recmuxtest.Segment{{a1, a2}, nil, {c}} {
		if want == nil {
			continue
		}
		rec := e.get(t, e.wholeURL(groups[i]), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("recording %d: status %d body %q", i, rec.Code, rec.Body.String())
		}
		wantMP4(t, rec.Body.Bytes(), want...)
	}
}

// corruptTrackID sets the track ID of the n-th tfhd box (0-based) of a file
// to 99, a track the init does not have: that part no longer parses.
func corruptTrackID(t *testing.T, path string, n int) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := -1
	for i, from := 0, 0; i <= n; i++ {
		k := bytes.Index(b[from:], []byte("tfhd"))
		if k < 0 {
			t.Fatalf("no tfhd #%d", n)
		}
		at, from = from+k, from+k+4
	}
	binary.BigEndian.PutUint32(b[at+8:], 99) // type, version+flags, then track_ID
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWholeRecordingErrors(t *testing.T) {
	setup := func(t *testing.T) (*recJoinEnv, recGroup, [4]recmuxtest.Segment) {
		e := newRecJoinEnv(t)
		a1, a2, b, c := wholeABC()
		e.addPiece(t, a1, a2)
		e.addPiece(t, b)
		e.addPiece(t, c)
		return e, onlyGroup(t, e.groups(t), 3), [4]recmuxtest.Segment{a1, a2, b, c}
	}
	remove := func(t *testing.T, e *recJoinEnv, seg recmuxtest.Segment) {
		t.Helper()
		if err := os.Remove(filepath.Join(e.dir, recmuxtest.FileName(seg.Start))); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("unknown start", func(t *testing.T) {
		e, g, _ := setup(t)
		wantErrorCode(t, e.get(t, e.mediaURL(g.Start.Add(time.Microsecond), g.Duration.Seconds(), true), ""),
			http.StatusNotFound, "recording_not_found")
	})

	t.Run("duration past the recording", func(t *testing.T) {
		e, g, _ := setup(t)
		wantErrorCode(t, e.get(t, e.mediaURL(g.Start, g.Duration.Seconds()+2, true), ""),
			http.StatusNotFound, "recording_not_found")
	})

	t.Run("piece removed", func(t *testing.T) {
		e, g, segs := setup(t)
		remove(t, e, segs[2])
		wantErrorCode(t, e.get(t, e.wholeURL(g), ""), http.StatusNotFound, "recording_not_found")
	})

	t.Run("only the first piece left", func(t *testing.T) {
		e, g, segs := setup(t)
		remove(t, e, segs[2])
		remove(t, e, segs[3])
		wantErrorCode(t, e.get(t, e.wholeURL(g), ""), http.StatusNotFound, "recording_not_found")
		if n := e.proxied.Load(); n != 0 {
			t.Fatalf("MediaMTX /get requests = %d, want 0", n)
		}
	})

	t.Run("list unreachable", func(t *testing.T) {
		e, g, _ := setup(t)
		e.mu.Lock()
		e.listFail = true
		e.mu.Unlock()
		wantErrorCode(t, e.get(t, e.wholeURL(g), ""), http.StatusBadGateway, "playback_unavailable")
	})

	t.Run("single piece with a garbage file", func(t *testing.T) {
		e := newRecJoinEnv(t)
		_, _, b, _ := wholeABC()
		p := filepath.Join(e.dir, recmuxtest.FileName(b.Start))
		if err := os.WriteFile(p, []byte("not an mp4"), 0o644); err != nil {
			t.Fatal(err)
		}
		e.mu.Lock()
		e.list = append(e.list, recJoinListEntry{Start: b.Start, Duration: 2, File: p})
		e.mu.Unlock()
		g := onlyGroup(t, e.groups(t), 1)
		rec := e.get(t, e.wholeURL(g), "")
		if rec.Code != http.StatusOK || rec.Body.String() != "from-mediamtx" || e.proxied.Load() != 1 {
			t.Fatalf("status %d body %q proxied %d, want the MediaMTX answer", rec.Code, rec.Body.String(), e.proxied.Load())
		}
	})

	t.Run("no recordings directory", func(t *testing.T) {
		e := newRecJoinEnv(t)
		_, _, b, _ := wholeABC()
		e.mu.Lock()
		e.list = append(e.list, recJoinListEntry{Start: b.Start, Duration: 2})
		e.mu.Unlock()
		e.srv.cfg.RecordingsDir = filepath.Join(t.TempDir(), "absent")
		g := onlyGroup(t, e.groups(t), 1)
		rec := e.get(t, e.wholeURL(g), "")
		if rec.Code != http.StatusOK || rec.Body.String() != "from-mediamtx" || e.proxied.Load() != 1 {
			t.Fatalf("status %d body %q proxied %d, want the MediaMTX answer", rec.Code, rec.Body.String(), e.proxied.Load())
		}
	})
}

func TestRecordingMediaRejectsBadDuration(t *testing.T) {
	e := newRecJoinEnv(t)
	_, _, b, _ := wholeABC()
	e.addPiece(t, b)
	for _, d := range []string{"NaN", "Inf", "-Inf", "+Inf", "1e300", "9.3e9", "1e-12", "0", "-1"} {
		for _, whole := range []string{"", "&whole=1"} {
			url := "/api/v1/streams/" + streamA + "/recordings/media?start=" + startKey(b.Start) +
				"&duration=" + d + "&token=" + e.token + whole
			wantErrorCode(t, e.get(t, url, ""), http.StatusBadRequest, "invalid_duration")
		}
	}
	if n := e.proxied.Load(); n != 0 {
		t.Fatalf("MediaMTX /get requests = %d, want 0", n)
	}
}

func TestRecordingMediaErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		err    error
		pieces int
		status int
		code   string
		proxy  bool
	}{
		{errNoSuchRecording, 0, http.StatusNotFound, "recording_not_found", false},
		{errNoSuchRecording, 1, http.StatusNotFound, "recording_not_found", false},
		{recmux.ErrNotFound, 3, http.StatusNotFound, "recording_not_found", false},
		{fs.ErrNotExist, 3, http.StatusNotFound, "recording_not_found", false},
		{&recmux.MismatchError{}, 3, http.StatusConflict, "recording_changed", false},
		{errors.New("x"), 3, http.StatusInternalServerError, "internal_error", false},
		{recmux.ErrTooLarge, 1, http.StatusInternalServerError, "internal_error", false},
		{recmux.ErrTooLarge, 3, http.StatusInternalServerError, "internal_error", false},
		{errPlaybackUnavailable, 0, http.StatusBadGateway, "playback_unavailable", false},
		{recmux.ErrNotFound, 1, 0, "", true},
		{&recmux.MismatchError{}, 1, 0, "", true},
		{errors.New("x"), 1, 0, "", true},
	} {
		status, code, proxy := recordingMediaError(tc.err, tc.pieces)
		if proxy != tc.proxy || !tc.proxy && (status != tc.status || code != tc.code) {
			t.Errorf("recordingMediaError(%v, %d) = %d %q proxy=%v, want %d %q proxy=%v",
				tc.err, tc.pieces, status, code, proxy, tc.status, tc.code, tc.proxy)
		}
	}
}

// --- List and names (Task 6) ---

// joinBLongest and joinBShortest are the lengths of a 2-part session (B and C
// of wholeABC): video end 181500 ticks; video next DTS 180000 ticks (audio
// ends later, at 96256/48000 s).
const (
	joinBLongest  = 2*time.Second + 16666666*time.Nanosecond
	joinBShortest = 2 * time.Second
)

// recentABC is wholeABC moved to a few hours ago by whole hours, inside the
// label and switch-off retention the list prunes by.
func recentABC() (a1, a2, b, c recmuxtest.Segment) {
	a1, a2, b, c = wholeABC()
	d := time.Now().Add(-3 * time.Hour).Truncate(time.Hour).Sub(invBase.Truncate(time.Hour))
	for _, s := range []*recmuxtest.Segment{&a1, &a2, &b, &c} {
		s.Start = s.Start.Add(d)
	}
	return a1, a2, b, c
}

// joinItem is one entry of GET …/recordings.
type joinItem struct {
	Source          string  `json:"source"`
	Start           string  `json:"start"`
	DurationSeconds float64 `json:"duration_seconds"`
	Name            *string `json:"name"`
	SizeBytes       *int64  `json:"size_bytes"`
	PieceCount      int     `json:"piece_count"`
	End             string  `json:"end"`
	InProgress      bool    `json:"in_progress"`
}

var joinAdmin = map[string]string{"Authorization": "Bearer test-admin-token"}

// items returns GET …/recordings of stream A, typed and as raw objects.
func (e *recJoinEnv) items(t *testing.T) ([]joinItem, []map[string]any) {
	t.Helper()
	rec := doJSON(t, e.h, http.MethodGet, "/api/v1/streams/"+streamA+"/recordings", nil, joinAdmin)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status %d body %q", rec.Code, rec.Body.String())
	}
	var typed struct {
		Recordings []joinItem `json:"recordings"`
	}
	var raw struct {
		Recordings []map[string]any `json:"recordings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &typed); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	return typed.Recordings, raw.Recordings
}

// putLabel names the recording at start through the admin API.
func (e *recJoinEnv) putLabel(t *testing.T, start time.Time, name string) {
	t.Helper()
	rec := doJSON(t, e.h, http.MethodPut, labelURL+streamA+"/recordings/label",
		map[string]any{"start": startKey(start), "name": name}, joinAdmin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PUT label %q at %s: status %d body %q", name, startKey(start), rec.Code, rec.Body.String())
	}
}

// labelRows returns stream A's label rows by start.
func (e *recJoinEnv) labelRows() map[string]string {
	out := map[string]string{}
	for ns, name := range e.fs.recLabels[streamA] {
		out[startKey(time.Unix(0, ns))] = name
	}
	return out
}

// segFileSize is the size of seg's file in the env's directory.
func (e *recJoinEnv) segFileSize(t *testing.T, seg recmuxtest.Segment) int64 {
	t.Helper()
	return invSize(t, filepath.Join(e.dir, recmuxtest.FileName(seg.Start)))
}

func TestRecordingsListJoined(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, c := recentABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	e.addPiece(t, c)
	e.fs.recordChanges = map[string][]store.RecordChange{streamA: {{At: c.Start.Add(-100 * time.Millisecond), Enabled: false}}}
	done := time.Now()
	e.fs.putUpload(store.Upload{ID: "u-join-1", StreamID: streamA, DeviceName: "Pixel 8", ClientID: "c1",
		Filename: "f.mp4", SizeBytes: 77, ReceivedBytes: 77, StartTS: b.Start.Add(time.Second), DurationMs: 1000,
		Status: store.UploadStatusComplete, CompletedAt: &done})

	items, raw := e.items(t)
	var server []joinItem
	var serverRaw []map[string]any
	for i, it := range items {
		if it.Source == "server" {
			server = append(server, it)
			serverRaw = append(serverRaw, raw[i])
			continue
		}
		for _, k := range []string{"piece_count", "end", "in_progress"} {
			if _, has := raw[i][k]; has {
				t.Fatalf("app item has key %q: %v", k, raw[i])
			}
		}
	}
	if len(server) != 2 || len(items) != 3 {
		t.Fatalf("items %+v, want C, the upload, A", items)
	}
	for i, it := range serverRaw {
		for _, k := range []string{"piece_count", "end", "in_progress"} {
			if _, has := it[k]; !has {
				t.Fatalf("server item %d lacks %q: %v", i, k, it)
			}
		}
	}
	gotC, gotA := server[0], server[1]
	if gotC.Start != startKey(c.Start) || gotC.PieceCount != 1 || gotC.DurationSeconds != joinBLongest.Seconds() ||
		gotC.End != startKey(c.Start.Add(joinBLongest)) || gotC.InProgress {
		t.Fatalf("C = %+v", gotC)
	}
	size := e.segFileSize(t, a1) + e.segFileSize(t, a2) + e.segFileSize(t, b)
	if gotA.Start != startKey(a1.Start) || gotA.PieceCount != 2 ||
		gotA.DurationSeconds != (invALongest+joinBLongest).Seconds() ||
		gotA.End != b.Start.Add(joinBLongest).UTC().Format(time.RFC3339Nano) ||
		gotA.SizeBytes == nil || *gotA.SizeBytes != size || gotA.InProgress {
		t.Fatalf("A = %+v (size %v), want 2 pieces, %v s, end %s, %d bytes",
			gotA, gotA.SizeBytes, (invALongest + joinBLongest).Seconds(), startKey(b.Start.Add(joinBLongest)), size)
	}
}

func TestRecordingsListInProgress(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, _ := recentABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	e.touch(t, b, time.Now())

	items, _ := e.items(t)
	if len(items) != 1 {
		t.Fatalf("items %+v, want one", items)
	}
	if it := items[0]; !it.InProgress || it.PieceCount != 2 || it.DurationSeconds != (invALongest+joinBShortest).Seconds() {
		t.Fatalf("item %+v, want in progress, 2 pieces, %v s", it, (invALongest + joinBShortest).Seconds())
	}
}

// RECORDING_JOIN_MAX_GAP=0: no joining; pieces without video stay hidden,
// durations come from the files, sizes are file sums.
func TestRecordingsListGroupingOff(t *testing.T) {
	e := newRecJoinEnv(t)
	e.srv.cfg.RecordingJoinMaxGap = 0
	a1, a2, b, c := recentABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	noVideo := recmuxtest.Segment{Start: b.Start.Add(2100 * time.Millisecond), Mtxi: invMtxi('N', 0, 0), Parts: 1, Audio: true, NoVideoSamples: true}
	e.addPiece(t, noVideo)
	e.addPiece(t, c)

	items, _ := e.items(t)
	if len(items) != 3 {
		t.Fatalf("items %+v, want one per piece with video", items)
	}
	for i, want := range []struct {
		seg  recmuxtest.Segment
		dur  time.Duration
		size int64
	}{
		{c, joinBLongest, e.segFileSize(t, c)},
		{b, joinBLongest, e.segFileSize(t, b)},
		{a1, invALongest, e.segFileSize(t, a1) + e.segFileSize(t, a2)}, // /list says 5.5 s
	} {
		it := items[i]
		if it.Start != startKey(want.seg.Start) || it.PieceCount != 1 || it.DurationSeconds != want.dur.Seconds() ||
			it.SizeBytes == nil || *it.SizeBytes != want.size {
			t.Fatalf("item %d = %+v (size %v), want start %s, 1 piece, %v s, %d bytes", i, it, it.SizeBytes, startKey(want.seg.Start), want.dur.Seconds(), want.size)
		}
	}
}

// A source that reconnects: its new publisher session is ready but has not
// written a file yet. The recording of the session before stays closed.
func TestRecordingsListReconnectKeepsRecordingClosed(t *testing.T) {
	e := newRecJoinEnv(t, recordOn(t))
	a1, a2, b, _ := recentABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b) // written an hour ago
	e.publish(t, time.Now())

	items, _ := e.items(t)
	if len(items) != 1 || items[0].InProgress || items[0].DurationSeconds != (invALongest+joinBLongest).Seconds() {
		t.Fatalf("items %+v, want one closed recording of %v s", items, (invALongest + joinBLongest).Seconds())
	}
	if rec := e.del(t, a1.Start); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE: status %d body %q", rec.Code, rec.Body.String())
	}
}

// MediaMTX deletes a session's files one by one as they expire; the name
// stays with the files that are left.
// Recording switched off and on while the publisher stays connected: its
// session started before the closed recording's files were written, but
// the new recorder starts at the switch-on. The closed recording stays
// closed until the new piece's first file appears.
func TestRecordingsListRecordToggledWithinSession(t *testing.T) {
	e := newRecJoinEnv(t, recordOn(t))
	a1, a2, b, _ := recentABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)                           // last written an hour ago
	e.publish(t, time.Now().Add(-2*time.Hour)) // the session that wrote A and B
	now := time.Now()
	e.fs.recordChanges[streamA] = append(e.fs.recordChanges[streamA],
		store.RecordChange{At: now.Add(-50 * time.Minute), Enabled: false},
		store.RecordChange{At: now.Add(-30 * time.Second), Enabled: true})

	items, _ := e.items(t)
	if len(items) != 1 || items[0].InProgress {
		t.Fatalf("items %+v, want one closed recording", items)
	}
	if rec := e.del(t, a1.Start); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE: status %d body %q", rec.Code, rec.Body.String())
	}
}

func TestRecordingLabelSurvivesHeadFileExpiry(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, _, _ := recentABC()
	e.addPiece(t, a1, a2)
	e.putLabel(t, a1.Start, "Night shift")

	if err := os.Remove(filepath.Join(e.dir, recmuxtest.FileName(a1.Start))); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock() // MediaMTX now lists the session from its second file
	e.list = append(e.list, recJoinListEntry{Start: a2.Start, Duration: 3, File: filepath.Join(e.dir, recmuxtest.FileName(a2.Start))})
	e.mu.Unlock()
	items, _ := e.items(t)
	if len(items) != 1 || items[0].Start != startKey(a2.Start) || items[0].Name == nil || *items[0].Name != "Night shift" {
		t.Fatalf("items %+v, want the recording from a2, named", items)
	}
}

func TestRecordingLabelsAcrossPieces(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, c := recentABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	e.addPiece(t, c)
	A, B, C := startKey(a1.Start), startKey(b.Start), startKey(c.Start)
	listName := func() *string {
		t.Helper()
		items, _ := e.items(t)
		if len(items) != 1 || items[0].PieceCount != 3 {
			t.Fatalf("items %+v, want one recording of 3 pieces", items)
		}
		return items[0].Name
	}

	e.putLabel(t, a1.Start, "Night shift")
	if rows := e.labelRows(); len(rows) != 4 || rows[A] != "Night shift" || rows[startKey(a2.Start)] != "Night shift" ||
		rows[B] != "Night shift" || rows[C] != "Night shift" {
		t.Fatalf("rows %v, want the name under every file: a1, a2, B and C", rows)
	}
	if n := listName(); n == nil || *n != "Night shift" {
		t.Fatalf("listed name %v", n)
	}
	audit := e.fs.lastAudit(t)
	if audit.Action != "recording.label" || audit.Details["start"] != A || audit.Details["name"] != "Night shift" ||
		audit.Details["pieces"] != 3 {
		t.Fatalf("audit %s %v, want recording.label {start %s, name, pieces 3}", audit.Action, audit.Details, A)
	}

	e.fs.recLabels[streamA] = map[int64]string{b.Start.UnixNano(): "Old"}
	if n := listName(); n == nil || *n != "Old" {
		t.Fatalf("name only under B: listed %v, want Old", n)
	}
	e.fs.recLabels[streamA] = map[int64]string{a1.Start.UnixNano(): "New", b.Start.UnixNano(): "Old"}
	if n := listName(); n == nil || *n != "New" {
		t.Fatalf("names under A and B: listed %v, want New", n)
	}

	e.fs.recLabels[streamA][c.Start.UnixNano()] = "Other"
	e.putLabel(t, a1.Start, "")
	if rows := e.labelRows(); len(rows) != 0 {
		t.Fatalf("rows after clearing: %v, want none", rows)
	}
	if n := listName(); n != nil {
		t.Fatalf("listed name after clearing: %q", *n)
	}

	e.putLabel(t, b.Start, "Middle")
	if rows := e.labelRows(); len(rows) != 1 || rows[B] != "Middle" {
		t.Fatalf("rows after naming B's start: %v, want only B", rows)
	}
	if audit := e.fs.lastAudit(t); audit.Details["pieces"] != 1 {
		t.Fatalf("audit %v, want pieces 1", audit.Details)
	}
}

// --- Delete (Task 7) ---

// wantDeletes checks the deletesegment calls so far, by segment start.
func wantDeletes(t *testing.T, e *recJoinEnv, segs ...recmuxtest.Segment) {
	t.Helper()
	got, want := e.deleted(), make([]string, len(segs))
	for i, seg := range segs {
		want[i] = startKey(seg.Start)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("deletesegment calls %v, want %v", got, want)
	}
}

// fileExists reports whether seg's file is still in the env's directory.
func (e *recJoinEnv) fileExists(seg recmuxtest.Segment) bool {
	_, err := os.Stat(filepath.Join(e.dir, recmuxtest.FileName(seg.Start)))
	return err == nil
}

// offBefore logs a recording switch-off of stream A just before seg.
func (e *recJoinEnv) offBefore(seg recmuxtest.Segment) {
	e.fs.recordChanges = map[string][]store.RecordChange{streamA: {{At: seg.Start.Add(-100 * time.Millisecond), Enabled: false}}}
}

func TestDeleteWholeRecording(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, c := recentABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	e.addPiece(t, c)
	e.offBefore(c)
	e.fs.recLabels = map[string]map[int64]string{streamA: {
		a1.Start.UnixNano(): "New", a2.Start.UnixNano(): "New", b.Start.UnixNano(): "New", c.Start.UnixNano(): "Other"}}

	if rec := e.del(t, a1.Start); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE: status %d body %q", rec.Code, rec.Body.String())
	}
	wantDeletes(t, e, b, a2, a1)
	if !e.fileExists(c) {
		t.Fatal("C's file was removed")
	}
	if rows := e.labelRows(); len(rows) != 1 || rows[startKey(c.Start)] != "Other" {
		t.Fatalf("label rows %v, want only C's", rows)
	}
	audit := e.fs.lastAudit(t)
	if audit.Action != "recording.delete" || audit.Details["start"] != startKey(a1.Start) ||
		audit.Details["path"] != "s-aaa111" || audit.Details["pieces"] != 2 || audit.Details["complete"] != true {
		t.Fatalf("audit %s %v, want recording.delete {start %s, path s-aaa111, pieces 2, complete true}",
			audit.Action, audit.Details, startKey(a1.Start))
	}
	if items, _ := e.items(t); len(items) != 1 || items[0].Start != startKey(c.Start) {
		t.Fatalf("list after delete %+v, want only C", items)
	}
}

func TestDeleteRecordingPartialFailure(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, _ := recentABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	e.fs.recLabels = map[string]map[int64]string{streamA: {a1.Start.UnixNano(): "New", b.Start.UnixNano(): "New"}}
	e.mu.Lock()
	e.deleteStatus[startKey(a2.Start)] = http.StatusInternalServerError
	e.mu.Unlock()

	wantErrorCode(t, e.del(t, a1.Start), http.StatusBadGateway, "recording_delete_incomplete")
	wantDeletes(t, e, b, a2)
	if !e.fileExists(a1) || !e.fileExists(a2) || e.fileExists(b) {
		t.Fatalf("files a1 %v a2 %v b %v, want a1 and a2 left", e.fileExists(a1), e.fileExists(a2), e.fileExists(b))
	}
	if rows := e.labelRows(); len(rows) != 1 || rows[startKey(a1.Start)] != "New" {
		t.Fatalf("label rows %v, want only A's", rows)
	}
	if audit := e.fs.lastAudit(t); audit.Action != "recording.delete" || audit.Details["pieces"] != 2 || audit.Details["complete"] != false {
		t.Fatalf("audit %s %v, want recording.delete {pieces 2, complete false}", audit.Action, audit.Details)
	}
	items, _ := e.items(t)
	if len(items) != 1 || items[0].Start != startKey(a1.Start) || items[0].PieceCount != 1 ||
		items[0].Name == nil || *items[0].Name != "New" {
		t.Fatalf("list after a partial delete %+v, want A alone, 1 piece, named", items)
	}
}

func TestDeleteRecordingTransportError(t *testing.T) {
	setup := func(t *testing.T, seg func(a1, a2, b recmuxtest.Segment) recmuxtest.Segment, vanishes bool) (*recJoinEnv, [3]recmuxtest.Segment) {
		e := newRecJoinEnv(t)
		a1, a2, b, _ := recentABC()
		e.addPiece(t, a1, a2)
		e.addPiece(t, b)
		key := startKey(seg(a1, a2, b).Start)
		e.mu.Lock()
		e.deleteAborts[key] = true
		e.deleteVanishes[key] = vanishes
		e.mu.Unlock()
		return e, [3]recmuxtest.Segment{a1, a2, b}
	}
	second := func(_, a2, _ recmuxtest.Segment) recmuxtest.Segment { return a2 }
	first := func(_, _, b recmuxtest.Segment) recmuxtest.Segment { return b }

	t.Run("file left after others went", func(t *testing.T) {
		e, segs := setup(t, second, false)
		wantErrorCode(t, e.del(t, segs[0].Start), http.StatusBadGateway, "recording_delete_incomplete")
		wantDeletes(t, e, segs[2], segs[1])
		if audit := e.fs.lastAudit(t); audit.Action != "recording.delete" || audit.Details["complete"] != false {
			t.Fatalf("audit %s %v, want recording.delete complete false", audit.Action, audit.Details)
		}
	})

	t.Run("file gone although the answer was lost", func(t *testing.T) {
		e, segs := setup(t, second, true)
		if rec := e.del(t, segs[0].Start); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE: status %d body %q", rec.Code, rec.Body.String())
		}
		wantDeletes(t, e, segs[2], segs[1], segs[0])
		if audit := e.fs.lastAudit(t); audit.Details["complete"] != true {
			t.Fatalf("audit %v, want complete true", audit.Details)
		}
	})

	t.Run("nothing deleted", func(t *testing.T) {
		e, segs := setup(t, first, false)
		wantErrorCode(t, e.del(t, segs[0].Start), http.StatusBadGateway, "playback_unavailable")
		wantDeletes(t, e, segs[2])
		if n := len(e.fs.auditLog); n != 0 {
			t.Fatalf("audit entries %v, want none", e.fs.auditLog)
		}
		if items, _ := e.items(t); len(items) != 1 || items[0].PieceCount != 2 {
			t.Fatalf("list %+v, want the recording unchanged", items)
		}
	})
}

// A file of the session that cannot be read: the delete still removes the
// session's files after it.
func TestDeleteRecordingPastUnreadableFile(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, _, _, _ := recentABC()
	f2Start := a1.Start.Add(2 * time.Second)
	f3 := recmuxtest.Segment{Start: a1.Start.Add(4 * time.Second), Mtxi: invMtxi('X', 3, 4*time.Second), Parts: 2, Audio: true}
	e.addPiece(t, a1, f3)
	invGarbage(t, e.dir, f2Start)

	if rec := e.del(t, a1.Start); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE: status %d body %q", rec.Code, rec.Body.String())
	}
	if got, want := e.deleted(), []string{startKey(f3.Start), startKey(f2Start), startKey(a1.Start)}; !slices.Equal(got, want) {
		t.Fatalf("deletesegment calls %v, want %v", got, want)
	}
	if left, err := os.ReadDir(e.dir); err != nil || len(left) != 0 {
		t.Fatalf("files left %v (err %v), want none", left, err)
	}
}

// What decides the answer is what is left on disk after the deletes.
func TestDeleteRecordingChecksWhatRemains(t *testing.T) {
	t.Run("MediaMTX answers 200 but the file stays", func(t *testing.T) {
		e := newRecJoinEnv(t)
		a1, a2, b, _ := recentABC()
		e.addPiece(t, a1, a2)
		e.addPiece(t, b)
		e.fs.recLabels = map[string]map[int64]string{streamA: {a1.Start.UnixNano(): "New", b.Start.UnixNano(): "New"}}
		e.mu.Lock()
		e.deleteStatus[startKey(a2.Start)] = http.StatusOK // forced: the file stays
		e.mu.Unlock()

		wantErrorCode(t, e.del(t, a1.Start), http.StatusBadGateway, "recording_delete_incomplete")
		wantDeletes(t, e, b, a2, a1)
		if !e.fileExists(a2) {
			t.Fatal("a2 gone, want it left")
		}
		if rows := e.labelRows(); len(rows) != 1 || rows[startKey(a1.Start)] != "New" {
			t.Fatalf("label rows %v, want A's kept, B's gone", rows)
		}
		if audit := e.fs.lastAudit(t); audit.Action != "recording.delete" || audit.Details["complete"] != false {
			t.Fatalf("audit %s %v, want recording.delete complete false", audit.Action, audit.Details)
		}
	})

	t.Run("a file of the session no piece holds", func(t *testing.T) {
		e := newRecJoinEnv(t)
		a1, _, b, _ := recentABC()
		e.addPiece(t, a1)
		e.addPiece(t, b)
		// Named inside A's /list span, but its numbering does not continue
		// a1, so the inventory leaves it out of A.
		stray := recmuxtest.Segment{Start: a1.Start.Add(3 * time.Second), Mtxi: invMtxi('X', 5, 0), Parts: 1, Audio: true}
		recmuxtest.WriteSegment(t, e.dir, stray)
		e.touch(t, stray, time.Now().Add(-2*time.Hour))
		e.mu.Lock()
		e.list[0].Duration = 4 // A's /list entry spans the stray file
		e.mu.Unlock()

		wantErrorCode(t, e.del(t, a1.Start), http.StatusBadGateway, "recording_delete_incomplete")
		wantDeletes(t, e, b, a1)
		if audit := e.fs.lastAudit(t); audit.Details["complete"] != false {
			t.Fatalf("audit %v, want complete false", audit.Details)
		}
	})
}

func TestDeleteRecordingMissing(t *testing.T) {
	t.Run("unknown start", func(t *testing.T) {
		e := newRecJoinEnv(t)
		a1, a2, _, _ := recentABC()
		e.addPiece(t, a1, a2)
		wantErrorCode(t, e.del(t, a2.Start), http.StatusNotFound, "recording_not_found")
		wantErrorCode(t, e.del(t, a1.Start.Add(time.Microsecond)), http.StatusNotFound, "recording_not_found")
		wantDeletes(t, e)
	})

	t.Run("file gone despite an error status", func(t *testing.T) {
		e := newRecJoinEnv(t)
		a1, a2, b, _ := recentABC()
		e.addPiece(t, a1, a2)
		e.addPiece(t, b)
		e.mu.Lock()
		e.deleteStatus[startKey(b.Start)] = http.StatusBadRequest
		e.deleteVanishes[startKey(b.Start)] = true
		e.mu.Unlock()
		if rec := e.del(t, a1.Start); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE: status %d body %q", rec.Code, rec.Body.String())
		}
		wantDeletes(t, e, b, a2, a1)
		if audit := e.fs.lastAudit(t); audit.Details["complete"] != true {
			t.Fatalf("audit %v, want complete true", audit.Details)
		}
	})
}

func TestDeleteRecordingWithoutFiles(t *testing.T) {
	setup := func(t *testing.T) (*recJoinEnv, time.Time) {
		e := newRecJoinEnv(t)
		_, _, b, _ := recentABC()
		e.mu.Lock()
		e.list = append(e.list, recJoinListEntry{Start: b.Start, Duration: 2})
		e.mu.Unlock()
		e.srv.cfg.RecordingsDir = filepath.Join(t.TempDir(), "absent")
		return e, b.Start
	}

	t.Run("deleted", func(t *testing.T) {
		e, start := setup(t)
		if rec := e.del(t, start); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE: status %d body %q", rec.Code, rec.Body.String())
		}
		if got := e.deleted(); len(got) != 1 || got[0] != startKey(start) {
			t.Fatalf("deletesegment calls %v, want [%s]", got, startKey(start))
		}
		if audit := e.fs.lastAudit(t); audit.Details["pieces"] != 1 || audit.Details["complete"] != true {
			t.Fatalf("audit %v, want pieces 1, complete true", audit.Details)
		}
	})

	// MediaMTX deletes one file per call: of a session of several files the
	// next one is then listed as an entry of its own.
	t.Run("session of several files", func(t *testing.T) {
		e, start := setup(t)
		e.mu.Lock()
		e.list[0].Duration = 7200
		e.deleteReveals[startKey(start)] = recJoinListEntry{Start: start.Add(time.Hour), Duration: 3600}
		e.mu.Unlock()
		wantErrorCode(t, e.del(t, start), http.StatusBadGateway, "recording_delete_incomplete")
		if audit := e.fs.lastAudit(t); audit.Details["complete"] != false {
			t.Fatalf("audit %v, want complete false", audit.Details)
		}
	})

	// What MediaMTX 1.22.1 answers for a file that is gone.
	t.Run("MediaMTX 400", func(t *testing.T) {
		e, start := setup(t)
		e.mu.Lock()
		e.deleteStatus[startKey(start)] = http.StatusBadRequest
		e.mu.Unlock()
		wantErrorCode(t, e.del(t, start), http.StatusBadGateway, "playback_unavailable")
		if n := len(e.fs.auditLog); n != 0 {
			t.Fatalf("audit entries %v, want none", e.fs.auditLog)
		}
	})

	t.Run("MediaMTX 404", func(t *testing.T) {
		e, start := setup(t)
		e.mu.Lock()
		e.deleteStatus[startKey(start)] = http.StatusNotFound
		e.mu.Unlock()
		wantErrorCode(t, e.del(t, start), http.StatusNotFound, "recording_not_found")
	})
}

func TestDeleteRecordingInProgress(t *testing.T) {
	t.Run("newest file written now", func(t *testing.T) {
		e := newRecJoinEnv(t)
		a1, a2, b, _ := recentABC()
		e.addPiece(t, a1, a2)
		e.addPiece(t, b)
		e.touch(t, b, time.Now())
		wantErrorCode(t, e.del(t, a1.Start), http.StatusConflict, "recording_in_progress")
		wantDeletes(t, e)
	})

	// Recording on and MediaMTX's paths unknown (the liveness snapshot is
	// stale): the newest recording may be being written.
	t.Run("publisher unknown", func(t *testing.T) {
		e := newRecJoinEnv(t, recordOn(t)) // the fake answers /v3/paths/list with 404
		a1, a2, b, _ := recentABC()
		e.addPiece(t, a1, a2)
		e.addPiece(t, b)
		if items, _ := e.items(t); len(items) != 1 || items[0].InProgress {
			t.Fatalf("list %+v, want one closed recording (the list does not guess)", items)
		}
		wantErrorCode(t, e.del(t, a1.Start), http.StatusConflict, "recording_in_progress")
		wantDeletes(t, e)
	})

	t.Run("stalled publisher", func(t *testing.T) {
		e := newRecJoinEnv(t, recordOn(t))
		a1, a2, b, _ := recentABC()
		e.addPiece(t, a1, a2)
		e.addPiece(t, b)                           // files unchanged for an hour
		e.publish(t, time.Now().Add(-2*time.Hour)) // by the session that wrote B
		wantErrorCode(t, e.del(t, a1.Start), http.StatusConflict, "recording_in_progress")
		wantDeletes(t, e)
	})
}

// The MediaMTX host clock stepped back: the session being written is named
// before the closed ones. Its recording is in progress all the same.
func TestDeleteRecordingClockSteppedBack(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before time.Duration // name of the written session before A's
		groups int
	}{
		{"far before", 30 * time.Minute, 2},
		{"within the gap", time.Minute, 2}, // would join A, but a piece being written ends its recording
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRecJoinEnv(t)
			a1, a2, b, _ := recentABC()
			e.addPiece(t, a1, a2)
			e.addPiece(t, b)
			p := recmuxtest.Segment{Start: a1.Start.Add(-tc.before), Mtxi: invMtxi('P', 0, 0), Parts: 2, Audio: true}
			e.addPiece(t, p)
			e.touch(t, p, time.Now())

			items, _ := e.items(t)
			if len(items) != tc.groups || items[1].Start != startKey(p.Start) || !items[1].InProgress || items[0].InProgress {
				t.Fatalf("items %+v, want [A+B closed, P in progress]", items)
			}
			wantErrorCode(t, e.del(t, p.Start), http.StatusConflict, "recording_in_progress")
			wantDeletes(t, e)
			if rec := e.del(t, a1.Start); rec.Code != http.StatusNoContent {
				t.Fatalf("DELETE A: status %d body %q", rec.Code, rec.Body.String())
			}
			wantDeletes(t, e, b, a2, a1)
		})
	}
}

// The admin confirms a delete from a list loaded before another session
// joined the recording: nothing is deleted.
func TestDeleteRecordingChangedSinceList(t *testing.T) {
	e := newRecJoinEnv(t)
	a1, a2, b, c := recentABC()
	e.addPiece(t, a1, a2)
	e.addPiece(t, b)
	items, _ := e.items(t)
	if len(items) != 1 || items[0].PieceCount != 2 {
		t.Fatalf("list %+v, want one recording of 2 pieces", items)
	}
	seen := items[0].End

	e.addPiece(t, c) // the source came back and left again; C joins, closed
	wantErrorCode(t, e.delSeen(t, a1.Start, seen), http.StatusConflict, "recording_changed")
	wantDeletes(t, e)
	for _, seg := range []recmuxtest.Segment{a1, a2, b, c} {
		if !e.fileExists(seg) {
			t.Fatalf("%s removed", startKey(seg.Start))
		}
	}

	wantErrorCode(t, e.delSeen(t, a1.Start, "yesterday"), http.StatusBadRequest, "invalid_end")
	wantDeletes(t, e)

	items, _ = e.items(t)
	if len(items) != 1 || items[0].PieceCount != 3 {
		t.Fatalf("list %+v, want one recording of 3 pieces", items)
	}
	if rec := e.delSeen(t, a1.Start, items[0].End); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE with the current end: status %d body %q", rec.Code, rec.Body.String())
	}
	wantDeletes(t, e, c, b, a2, a1)
}

func TestDeleteRecordingRacesReconnect(t *testing.T) {
	closedAB := func(t *testing.T) (*recJoinEnv, [4]recmuxtest.Segment) {
		e := newRecJoinEnv(t)
		a1, a2, b, c := recentABC()
		e.addPiece(t, a1, a2)
		e.addPiece(t, b)
		if items, _ := e.items(t); len(items) != 1 || items[0].PieceCount != 2 || items[0].InProgress {
			t.Fatalf("list before the reconnect %+v, want one closed recording of 2 pieces", items)
		}
		return e, [4]recmuxtest.Segment{a1, a2, b, c}
	}

	t.Run("joinable piece appears", func(t *testing.T) {
		e, segs := closedAB(t)
		e.addPiece(t, segs[3])
		e.touch(t, segs[3], time.Now())
		wantErrorCode(t, e.del(t, segs[0].Start), http.StatusConflict, "recording_in_progress")
		wantDeletes(t, e)
	})

	t.Run("piece without a video sample yet", func(t *testing.T) {
		e, segs := closedAB(t)
		c := segs[3]
		c.Parts = 0
		e.addPiece(t, c)
		e.touch(t, c, time.Now())
		wantErrorCode(t, e.del(t, segs[0].Start), http.StatusConflict, "recording_in_progress")
		wantDeletes(t, e)
	})

	t.Run("next recording untouched", func(t *testing.T) {
		e, segs := closedAB(t)
		d := segs[3]
		e.addPiece(t, d)
		e.offBefore(d)
		if rec := e.del(t, segs[0].Start); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE: status %d body %q", rec.Code, rec.Body.String())
		}
		wantDeletes(t, e, segs[2], segs[1], segs[0])
		if !e.fileExists(d) {
			t.Fatal("D's file was removed")
		}
	})
}
