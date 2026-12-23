package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// --- GET /api/v1/streams/{id}/stats (requireUser) ---
//
// Live metrics of one stream, assembled from the MediaMTX control API
// (/v3/paths/get/{path}: readyTime, bytesReceived, readers, tracks), an
// in-memory bitrate tracker (rate from the bytesReceived delta between two
// calls) and a cached ffprobe of the internal RTSP endpoint (resolution,
// frame rate).

// mtxPath is the subset of MediaMTX's /v3/paths/get/{name} response we use.
type mtxPath struct {
	Name          string   `json:"name"`
	Ready         bool     `json:"ready"`
	ReadyTime     *string  `json:"readyTime"`
	Tracks        []string `json:"tracks"`
	BytesReceived int64    `json:"bytesReceived"`
	BytesSent     int64    `json:"bytesSent"`
	Source        struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"source"`
	Readers []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"readers"`
}

// getPath fetches one path's live state; found=false when MediaMTX does not
// know the path (no publisher ever connected since startup).
func (c *mtxClient) getPath(ctx context.Context, name string) (mtxPath, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/v3/paths/get/"+name, nil)
	if err != nil {
		return mtxPath{}, false, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return mtxPath{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return mtxPath{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return mtxPath{}, false, fmt.Errorf("mediamtx paths get: status %d", resp.StatusCode)
	}
	var p mtxPath
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		return mtxPath{}, false, err
	}
	return p, true, nil
}

// --- bitrate tracker ---

// bitrateTracker keeps the last (bytesReceived, timestamp) sample per path
// and derives kbit/s from the delta between two consecutive samples.
type bitrateTracker struct {
	mu   sync.Mutex
	last map[string]bitrateSample
	now  func() time.Time // swappable for tests
}

type bitrateSample struct {
	bytes int64
	at    time.Time
}

func newBitrateTracker() *bitrateTracker {
	return &bitrateTracker{last: map[string]bitrateSample{}, now: time.Now}
}

// sample stores the current counter and returns the rate since the previous
// sample in kbit/s. nil on the first call for a path, on a non-advancing
// clock and after a counter reset (publisher reconnected).
func (t *bitrateTracker) sample(path string, bytesReceived int64) *float64 {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	prev, ok := t.last[path]
	t.last[path] = bitrateSample{bytes: bytesReceived, at: now}
	if !ok {
		return nil
	}
	dt := now.Sub(prev.at).Seconds()
	if dt <= 0 {
		return nil
	}
	db := bytesReceived - prev.bytes
	if db < 0 {
		return nil // counter reset: publisher reconnected between samples
	}
	kbps := float64(db) * 8 / 1000 / dt
	return &kbps
}

// reset drops the stored sample of a path (stream went offline).
func (t *bitrateTracker) reset(path string) {
	t.mu.Lock()
	delete(t.last, path)
	t.mu.Unlock()
}

// --- ffprobe video cache ---

const (
	probeOKTTL   = 60 * time.Second
	probeFailTTL = 15 * time.Second
	probeTimeout = 4 * time.Second
	// probeMaxConcurrent bounds the ffprobe processes of the server; a probe
	// beyond it waits in the background for a slot.
	probeMaxConcurrent = 4
	// A frame rate outside [probeMinFps, probeMaxFps] is not taken: ffprobe
	// reports 0/0 or a time base (90000/1) when it cannot tell.
	probeMinFps = 1
	probeMaxFps = 120
)

// videoProbe is the probed first video track; zero fields are unknown.
type videoProbe struct {
	Width, Height int
	Fps           float64
}

// probeCache caches the probed video track per path. The per-entry probing
// flag singleflights the background probes, and slots bounds how many run
// at once across paths.
type probeCache struct {
	mu      sync.Mutex
	entries map[string]*probeEntry
	slots   chan struct{} // one per running probe

	probe func(rtspURL string) (videoProbe, error) // swappable for tests
	// session reports when the path's current publisher was first seen and
	// whether the path is live. An entry probed for another publisher counts
	// as absent; a probe holding its slot runs only for a live path. nil = no
	// session tie and no check.
	session func(path string) (start time.Time, live bool)
}

type probeEntry struct {
	mu      sync.Mutex
	v       videoProbe // zero = last probe failed / not probed yet
	at      time.Time
	session time.Time // publisher session the probe ran for
	probing bool      // a background refresh is in flight or waiting for a slot
}

func newProbeCache() *probeCache {
	return &probeCache{
		entries: map[string]*probeEntry{},
		slots:   make(chan struct{}, probeMaxConcurrent),
		probe:   probeVideo,
	}
}

// getAsync returns the cached video track of a path immediately and, when
// it is stale or was probed for an earlier publisher, starts one background
// refresh. It never blocks on ffprobe, so the fast-polling stats and view
// reads may call it. The value is zero until the first good probe of the
// current publisher, which lands within one probe cycle of the stream coming
// online (later when every slot is busy).
func (c *probeCache) getAsync(path string, source func() string) videoProbe {
	var current time.Time
	if c.session != nil {
		current, _ = c.session(path)
	}

	c.mu.Lock()
	e, ok := c.entries[path]
	if !ok {
		e = &probeEntry{}
		c.entries[path] = e
	}
	c.mu.Unlock()

	e.mu.Lock()
	defer e.mu.Unlock()

	known := !e.at.IsZero() && e.session.Equal(current)
	stale := !known
	if known {
		ttl := probeOKTTL
		if e.v == (videoProbe{}) {
			ttl = probeFailTTL
		}
		stale = time.Since(e.at) >= ttl
	}
	if stale && !e.probing {
		e.probing = true
		go func() {
			v, session, ran := c.run(path, source)
			e.mu.Lock()
			defer e.mu.Unlock()
			e.probing = false
			if ran {
				e.v, e.at, e.session = v, time.Now(), session
			}
		}()
	}
	if !known {
		return videoProbe{}
	}
	return e.v
}

// run probes the URL source gives once it holds a slot (a token in it is
// minted right before ffprobe connects). ran is false when path is no
// longer live by then; the entry is then left as it was, as for a read of an
// offline stream. A failed probe returns zero.
func (c *probeCache) run(path string, source func() string) (v videoProbe, session time.Time, ran bool) {
	c.slots <- struct{}{}
	defer func() { <-c.slots }()
	if c.session != nil {
		var live bool
		if session, live = c.session(path); !live {
			return videoProbe{}, time.Time{}, false
		}
	}
	v, err := c.probe(source())
	if err != nil {
		// Dropped. A log of err must redact the URL: ffprobe's error lines
		// usually start with it, and it carries a playback token.
		return videoProbe{}, session, true
	}
	return v, session, true
}

// probeVideo asks ffprobe for the first video track of an RTSP URL.
// Not tied to a request context: every later reader of the cache shares the
// result (same reasoning as captureFrame).
func probeVideo(rtspURL string) (videoProbe, error) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffprobe",
		"-v", "error",
		"-threads", "1",
		"-rtsp_transport", "tcp",
		"-select_streams", "v:0",
		"-show_entries", "stream=width,height,r_frame_rate,avg_frame_rate",
		"-of", "json",
		rtspURL,
	)
	cmd.Env = mediaToolEnv()
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return videoProbe{}, fmt.Errorf("ffprobe: %w (%s)", err, scrubURL(string(bytes.TrimSpace(stderr.Bytes())), rtspURL))
	}
	return parseVideoProbe(out.Bytes())
}

// parseVideoProbe reads the first stream of ffprobe's JSON output. A missing
// or non-positive width or height is an error. The size is the one before
// rotation metadata. Fps is avg_frame_rate when it lies in [probeMinFps,
// probeMaxFps], else r_frame_rate in that range, else 0 (r_frame_rate read
// 60/1 for a variable-rate libx264 test stream whose avg_frame_rate was 30/1).
func parseVideoProbe(out []byte) (videoProbe, error) {
	var body struct {
		Streams []struct {
			Width        int    `json:"width"`
			Height       int    `json:"height"`
			RFrameRate   string `json:"r_frame_rate"`
			AvgFrameRate string `json:"avg_frame_rate"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &body); err != nil {
		return videoProbe{}, fmt.Errorf("ffprobe: unexpected output %q: %w", out, err)
	}
	if len(body.Streams) == 0 || body.Streams[0].Width <= 0 || body.Streams[0].Height <= 0 {
		return videoProbe{}, fmt.Errorf("ffprobe: no video size in %q", out)
	}
	st := body.Streams[0]
	v := videoProbe{Width: st.Width, Height: st.Height}
	for _, rate := range []string{st.AvgFrameRate, st.RFrameRate} {
		if fps, ok := parseFrameRate(rate); ok && fps >= probeMinFps && fps <= probeMaxFps {
			v.Fps = fps
			break
		}
	}
	return v, nil
}

// parseFrameRate reads ffprobe's "N/D" rate; ok is false for anything else
// and for a denominator that is not positive.
func parseFrameRate(s string) (float64, bool) {
	n, d, found := strings.Cut(s, "/")
	if !found {
		return 0, false
	}
	num, err := strconv.Atoi(n)
	if err != nil {
		return 0, false
	}
	den, err := strconv.Atoi(d)
	if err != nil || den <= 0 {
		return 0, false
	}
	return float64(num) / float64(den), true
}

// --- handler ---

func (s *server) handleStreamStats(w http.ResponseWriter, r *http.Request) {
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

	// Online comes from the liveness snapshot alone; without one the answer
	// is unknown, not offline. The path object only supplies the details.
	alive, aerr := s.live.alivePaths(r.Context())
	if aerr != nil {
		s.log.Warn("mediamtx liveness sample failed; stats unavailable", "path", st.Path, "err", aerr)
		writeError(w, http.StatusServiceUnavailable, "mtx_unavailable", "stream liveness is unavailable")
		return
	}
	p, pathKnown, err := s.mtx.getPath(r.Context(), st.Path)
	if err != nil {
		s.log.Warn("mediamtx paths get failed; stats details unavailable", "path", st.Path, "err", err)
	}
	writeJSON(w, http.StatusOK, s.streamStatsBody(st.Path, p, err == nil && pathKnown && p.Ready, alive[st.Path]))
}

// statsBody is the per-stream live stats shape (GET /streams/{id}/stats and the
// batch GET /streams/stats).
type statsBody struct {
	Online        bool     `json:"online"`
	UptimeSeconds *int64   `json:"uptime_seconds"`
	BitrateKbps   *float64 `json:"bitrate_kbps"`
	Resolution    *string  `json:"resolution"`
	Viewers       *int     `json:"viewers"`
	Tracks        []string `json:"tracks"`
	Fps           *float64 `json:"fps"`
}

// streamStatsBody builds the live stats for a path. online is the liveness
// verdict; p supplies the details only when known (a ready path object was
// fetched). online=false resets the bitrate tracker and returns an offline
// body; online with unknown details leaves every detail null.
func (s *server) streamStatsBody(path string, p mtxPath, known, online bool) statsBody {
	if !online {
		s.bitrate.reset(path)
		return statsBody{Online: false}
	}
	if !known {
		return statsBody{Online: true}
	}
	body := statsBody{Online: true, Tracks: p.Tracks}
	if body.Tracks == nil {
		body.Tracks = []string{}
	}
	if p.ReadyTime != nil {
		if rt, err := time.Parse(time.RFC3339Nano, *p.ReadyTime); err == nil {
			up := int64(time.Since(rt).Seconds())
			if up < 0 {
				up = 0
			}
			body.UptimeSeconds = &up
		}
	}
	body.BitrateKbps = s.bitrate.sample(path, p.BytesReceived)
	viewers := len(p.Readers)
	body.Viewers = &viewers
	// Non-blocking: never run ffprobe inline (this feeds the 1 s batch poll).
	v := s.probes.getAsync(path, func() string { return s.internalRTSPURL(path) })
	if v.Width > 0 && v.Height > 0 {
		res := fmt.Sprintf("%dx%d", v.Width, v.Height)
		body.Resolution = &res
	}
	if v.Fps > 0 {
		body.Fps = &v.Fps
	}
	return body
}

// handleStreamsStats returns live stats for every stream visible to the caller
// in one response, so the streams list can poll fast without a request per
// card. Keyed by stream id.
func (s *server) handleStreamsStats(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	var (
		items []store.StreamWithDevice
		err   error
	)
	if claims.IsAdmin() {
		items, err = s.st.ListStreams(r.Context())
	} else {
		items, err = s.st.ListStreamsForUser(r.Context(), claims.Subject)
	}
	if err != nil {
		s.internalError(w, "list streams", err)
		return
	}

	// Online comes from the liveness snapshot alone; without one the answer
	// is unknown, not offline. The path list only supplies the details.
	alive, aerr := s.live.alivePaths(r.Context())
	if aerr != nil {
		s.log.Warn("mediamtx liveness sample failed; stats unavailable", "err", aerr)
		writeError(w, http.StatusServiceUnavailable, "mtx_unavailable", "stream liveness is unavailable")
		return
	}
	paths, perr := s.mtx.listPaths(r.Context())
	if perr != nil {
		s.log.Warn("mediamtx paths list failed; stats details unavailable", "err", perr)
		paths = map[string]mtxPath{}
	}

	out := make(map[string]statsBody, len(items))
	for _, it := range items {
		p, ok := paths[it.Path]
		out[it.ID] = s.streamStatsBody(it.Path, p, ok && p.Ready, alive[it.Path])
	}
	writeJSON(w, http.StatusOK, map[string]any{"stats": out})
}
