package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// --- GET /api/v1/streams/{id}/thumbnail (requireUser) ---
//
// Captures one frame of a live stream through the internal MediaMTX RTSP
// endpoint (ffmpeg, added to the runtime image) and returns it as JPEG.
// Frames are cached in memory per stream (~8 s TTL) and captures are
// singleflighted: concurrent requests for the same stream share one ffmpeg
// run. At most THUMBNAIL_MAX_CONCURRENT captures run at once across
// streams. Offline streams, failed captures and captures that find no free
// slot in time (unless an earlier frame of the stream is at hand) answer
// 404 thumbnail_unavailable; a failure is kept for thumbFailTTL, so further
// requests answer at once instead of waiting again.

const (
	thumbTTL         = 8 * time.Second
	thumbExecTimeout = 4 * time.Second
	// thumbSlotWait is how long a capture waits for a free slot.
	thumbSlotWait = 4 * time.Second
	// thumbStaleMax is the oldest frame served when no slot frees in time.
	thumbStaleMax = time.Minute
	// thumbFailTTL is how long a failed or slot-less capture is answered
	// from the cache.
	thumbFailTTL = 5 * time.Second
	// thumbWaitersPerSlot bounds the requests waiting for captures, per
	// slot; further requests answer errThumbBusy at once.
	thumbWaitersPerSlot = 32
	// thumbIdleMax: sweep drops the entry of a path nobody asked for
	// within this time.
	thumbIdleMax = 5 * time.Minute
	// internalTokenTTL is the lifetime of the playback token in the URL of
	// one ffmpeg or ffprobe run: MediaMTX checks it when the run connects,
	// which is right after the token is minted.
	internalTokenTTL = time.Minute
)

// errThumbBusy: every capture slot stayed busy for thumbSlotWait and the
// stream has no frame younger than thumbStaleMax, or too many requests are
// already waiting.
var errThumbBusy = errors.New("every thumbnail capture slot is busy")

// thumbCache caches the last captured JPEG per stream path. A capture runs
// in its own goroutine, at most one per path (thumbFlight); requests wait
// for it with their own context, so a client that leaves stops waiting at
// once and the capture still serves the others. slots bounds the captures
// running at once across paths, maxWaiting the requests waiting for them.
// sweep drops the entries of paths nobody asked for lately.
type thumbCache struct {
	mu         sync.Mutex
	entries    map[string]*thumbEntry
	waiting    int
	slots      chan struct{}
	slotWait   time.Duration
	failTTL    time.Duration
	maxWaiting int

	// capture is swappable for tests; defaults to captureFrame (ffmpeg).
	capture func(rtspURL string) ([]byte, error)
	// onFailure, when set, is called once per failed capture (errThumbBusy
	// included), not per request answered from it.
	onFailure func(path string, err error)
}

// thumbEntry is one path's state; guarded by thumbCache.mu.
type thumbEntry struct {
	data    []byte
	at      time.Time
	failErr error
	failAt  time.Time
	flight  *thumbFlight
	used    time.Time // last get
}

// thumbFlight is a running capture; done closes once data and err are set.
type thumbFlight struct {
	done chan struct{}
	data []byte
	err  error
}

func newThumbCache(maxConcurrent int) *thumbCache {
	n := max(maxConcurrent, 1)
	return &thumbCache{
		entries:    map[string]*thumbEntry{},
		slots:      make(chan struct{}, n),
		slotWait:   thumbSlotWait,
		failTTL:    thumbFailTTL,
		maxWaiting: n * thumbWaitersPerSlot,
		capture:    captureFrame,
	}
}

// get returns a JPEG frame of the path: from cache when fresh, the cached
// failure when one is younger than failTTL, otherwise the result of the
// path's capture, which it starts when none runs. source gives the URL to
// capture from; it is called only once a slot is held, so a token in it is
// minted right before ffmpeg connects. It returns ctx's error when ctx ends
// first, and errThumbBusy at once when maxWaiting requests already wait.
func (c *thumbCache) get(ctx context.Context, path string, source func() string) ([]byte, error) {
	c.mu.Lock()
	e, ok := c.entries[path]
	if !ok {
		e = &thumbEntry{}
		c.entries[path] = e
	}
	e.used = time.Now()
	if e.data != nil && time.Since(e.at) < thumbTTL {
		data := e.data
		c.mu.Unlock()
		return data, nil
	}
	if e.failErr != nil && time.Since(e.failAt) < c.failTTL {
		data, err := c.failed(e)
		c.mu.Unlock()
		return data, err
	}
	f := e.flight
	if f == nil {
		f = &thumbFlight{done: make(chan struct{})}
		e.flight = f
		go c.run(path, e, f, source)
	}
	if c.waiting >= c.maxWaiting {
		data, err := c.stale(e)
		c.mu.Unlock()
		return data, err
	}
	c.waiting++
	c.mu.Unlock()

	select {
	case <-f.done:
	case <-ctx.Done():
	}
	c.mu.Lock()
	c.waiting--
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.data, f.err
	default:
		return nil, ctx.Err()
	}
}

// failed answers from e's cached failure: errThumbBusy falls back to a
// recent frame like a fresh one does. Called with c.mu held.
func (c *thumbCache) failed(e *thumbEntry) ([]byte, error) {
	if errors.Is(e.failErr, errThumbBusy) {
		return c.stale(e)
	}
	return nil, e.failErr
}

// stale returns e's frame when it is younger than thumbStaleMax, else
// errThumbBusy. Called with c.mu held.
func (c *thumbCache) stale(e *thumbEntry) ([]byte, error) {
	if e.data != nil && time.Since(e.at) < thumbStaleMax {
		return e.data, nil
	}
	return nil, errThumbBusy
}

// run is one capture of path: it waits up to slotWait for a slot, captures,
// records the outcome in e and releases f's waiters. It takes at most
// slotWait plus thumbExecTimeout and depends on no request.
func (c *thumbCache) run(path string, e *thumbEntry, f *thumbFlight, source func() string) {
	var data []byte
	var err error
	wait := time.NewTimer(c.slotWait)
	select {
	case c.slots <- struct{}{}:
		wait.Stop()
		data, err = c.capture(source())
		<-c.slots
	case <-wait.C:
		err = errThumbBusy
	}

	c.mu.Lock()
	if err == nil {
		e.data, e.at = data, time.Now()
		e.failErr = nil
		f.data = data
	} else {
		e.failErr, e.failAt = err, time.Now()
		f.data, f.err = c.failed(e)
	}
	e.flight = nil
	c.mu.Unlock()
	close(f.done)
	if err != nil && c.onFailure != nil {
		c.onFailure(path, err)
	}
}

// sweep drops the entries of paths not asked for since thumbIdleMax before
// now, except those whose capture runs.
func (c *thumbCache) sweep(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for path, e := range c.entries {
		if e.flight == nil && now.Sub(e.used) >= thumbIdleMax {
			delete(c.entries, path)
		}
	}
}

// mediaToolEnv is the whole environment of ffmpeg and ffprobe, which decode
// media a publisher controls: PATH, and the TLS trust settings an rtsps://
// MEDIAMTX_RTSP_URL with a private CA needs. No server secret.
func mediaToolEnv() []string {
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	for _, k := range []string{"SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// captureFrame grabs a single downscaled JPEG frame from an RTSP URL.
// Deliberately not tied to a request context: every request for the path
// shares the result, so one client disconnecting must not cancel the
// capture for the others.
func captureFrame(rtspURL string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), thumbExecTimeout)
	defer cancel()
	// One decoding and one filter thread: a run takes about half the memory
	// and a third of the threads of the default, which grows with the CPU
	// count (docs/self-hosting.md, THUMBNAIL_MAX_CONCURRENT).
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-threads", "1", "-filter_threads", "1",
		"-rtsp_transport", "tcp",
		"-i", rtspURL,
		"-frames:v", "1",
		"-vf", "scale=480:-2",
		"-q:v", "7",
		"-f", "mjpeg", "pipe:1",
	)
	cmd.Env = mediaToolEnv()
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %w (%s)", err, scrubURL(string(bytes.TrimSpace(stderr.Bytes())), rtspURL))
	}
	if out.Len() == 0 {
		return nil, errors.New("ffmpeg produced no frame")
	}
	return out.Bytes(), nil
}

// scrubURL removes the password of rawURL from msg: rawURL itself becomes
// its redacted form, then any other occurrence of the password, raw or
// path-escaped, becomes "xxxxx". ffmpeg quotes its input URL in errors.
func scrubURL(msg, rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return strings.ReplaceAll(msg, rawURL, "xxxxx")
	}
	msg = strings.ReplaceAll(msg, rawURL, u.Redacted())
	if pass, ok := u.User.Password(); ok && pass != "" {
		msg = strings.ReplaceAll(msg, pass, "xxxxx")
		msg = strings.ReplaceAll(msg, url.PathEscape(pass), "xxxxx")
	}
	return msg
}

// internalRTSPURL composes the ffmpeg/ffprobe source URL for a path: user
// auth.PlaybackUser and a live playback token for that path alone, valid
// for internalTokenTTL. Call it right before the run.
func (s *server) internalRTSPURL(path string) string {
	base, err := url.Parse(s.cfg.MediaMTXRTSPURL)
	if err != nil || base.Host == "" {
		// Misconfigured MEDIAMTX_RTSP_URL; fall back to the compose default.
		base = &url.URL{Scheme: "rtsp", Host: "mediamtx:8554"}
	}
	u := url.URL{
		Scheme: base.Scheme,
		User: url.UserPassword(auth.PlaybackUser,
			auth.SignPlaybackToken(s.cfg.PlaybackSecret, path, auth.PlaybackScopeLive, time.Now().Add(internalTokenTTL))),
		Host: base.Host,
		Path: "/" + path,
	}
	return u.String()
}

func (s *server) handleStreamThumbnail(w http.ResponseWriter, r *http.Request) {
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

	// Cheap gate before spawning ffmpeg: the shared liveness sample must
	// report the path as alive. Errors degrade to "offline".
	online, err := s.live.alivePaths(r.Context())
	if err != nil {
		s.log.Warn("mediamtx paths list failed for thumbnail", "err", err)
	}
	if !online[st.Path] {
		writeError(w, http.StatusNotFound, "thumbnail_unavailable", "stream is offline")
		return
	}

	data, err := s.thumbs.get(r.Context(), st.Path, func() string { return s.internalRTSPURL(st.Path) })
	if r.Context().Err() != nil {
		return // the client left; the capture goes on for the others
	}
	if errors.Is(err, errThumbBusy) {
		writeError(w, http.StatusNotFound, "thumbnail_unavailable", "too many thumbnails are being captured; try again shortly")
		return
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "thumbnail_unavailable", "could not capture a frame from the stream")
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}
