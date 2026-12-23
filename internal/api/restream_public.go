package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// restreamPathRe is exactly what auth.NewStreamPath generates ("s-" plus 12
// lowercase hex) or generated before (6). Anything else is answered 404
// before touching the DB.
var restreamPathRe = regexp.MustCompile(`^s-(?:[0-9a-f]{6}|[0-9a-f]{12})$`)

// writeRestreamNotFound is the single 404 for every failure of the public
// restream endpoint (bad path, unknown path, disabled, wrong key), so the
// response never tells whether a stream exists.
func writeRestreamNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
}

// --- POST /api/v1/public/restream/{path}/playback (public, no auth) ---

// handlePublicRestreamPlayback trades a stream's restream key (JSON body,
// so it never lands in an access log) for short-lived live-only WHEP
// credentials. The /embed/{path} page calls it. pubRestreamRL throttles
// each client bucket (60/min — one website may embed several streams).
// There is deliberately no per-path lockout (spec decision 7): the path is
// public in the iframe src, so a lockout would let anyone cut off a
// stream's viewers, while a 24-character random key cannot be guessed
// within the per-bucket limit anyway.
func (s *server) handlePublicRestreamPlayback(w http.ResponseWriter, r *http.Request) {
	if !s.pubRestreamRL.allow(clientIP(r)) {
		s.logRateLimited(r, "restream_playback")
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests, try again later")
		return
	}
	path, presented, ok := decodeRestreamRequest(w, r)
	if !ok {
		return
	}
	bucket := gateKey(clientIP(r))
	st, key, _, err := s.restreamLookup(r.Context(), bucket, path, presented)
	if err != nil {
		s.writeRestreamError(w, err)
		return
	}
	v, err := s.readRestreamVerdict(r.Context(), bucket, path)
	if err != nil {
		s.writeRestreamError(w, err)
		return
	}

	expiresAt := time.Now().Add(auth.PlaybackTTL).UTC()
	// Scope "live": it plays the stream but never unlocks the recordings
	// proxy (GET .../recordings/media requires "all"). The token is signed
	// with a secret derived from the current key, so disabling or rotating
	// the key invalidates every token signed under it at the next
	// connection attempt.
	token := auth.SignPlaybackToken(auth.RestreamPlaybackSecret(s.cfg.PlaybackSecret, key), path, auth.PlaybackScopeLive, expiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"name":           st.Name,
		"kind":           st.Kind,
		"online":         v.online,
		"stop_reason":    v.stopReason,
		"stop_reason_at": v.stopReasonAt,
		"whep_url":       s.whepURL(path),
		"username":       auth.EmbedUser,
		"password":       token,
		"expires_at":     expiresAt.Format(time.RFC3339),
	})
}

// errRestreamNotFound: unknown path, restream disabled, wrong key, or the
// stream deleted between the two reads; always the uniform 404.
var errRestreamNotFound = errors.New("restream not found")

// decodeRestreamRequest checks {path} and decodes the body's key for both
// public restream handlers. The path format is checked before the body, so
// a malformed path is always the uniform 404 whatever the body holds. Keys
// are alphanumeric, so surrounding whitespace (a key pasted with a trailing
// newline) is never part of one. ok=false: the 404 or 400 invalid_json is
// written.
func decodeRestreamRequest(w http.ResponseWriter, r *http.Request) (path, key string, ok bool) {
	path = chi.URLParam(r, "path")
	if !restreamPathRe.MatchString(path) {
		writeRestreamNotFound(w)
		return "", "", false
	}
	var req struct {
		Key string `json:"key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return "", "", false
	}
	return path, strings.TrimSpace(req.Key), true
}

// restreamLookup reads path's restream key and, when presented matches it,
// the stream, within one restreamDB slot taken for the client bucket. The
// comparison always runs (constant-time); an empty key (disabled) never
// matches. at is restreamStatus's clock inside the slot, right before the
// key read, so a wait for the slot does not age the answer. Errors:
// errRestreamNotFound, errGateBusy, or the store's.
func (s *server) restreamLookup(ctx context.Context, bucket, path, presented string) (st store.Stream, key string, at time.Time, err error) {
	err = s.restreamDB.do(ctx, bucket, func() error {
		at = s.restreamStatus.now()
		k, found, err := s.st.GetRestreamKeyByPath(ctx, path)
		if err != nil {
			return fmt.Errorf("get restream key by path: %w", err)
		}
		keyOK := constEq(presented, k)
		if !found || k == "" || !keyOK {
			return errRestreamNotFound
		}
		got, found, err := s.st.GetStreamByPath(ctx, path)
		if err != nil {
			return fmt.Errorf("get stream by path: %w", err)
		}
		if !found {
			return errRestreamNotFound
		}
		st, key = got, k
		return nil
	})
	return st, key, at, err
}

// restreamVerdict is a stream's online state and stop fields at one
// instant.
type restreamVerdict struct {
	online       bool
	stopReason   *string
	stopReasonAt *time.Time
}

// readRestreamVerdict reads path's online state from the shared liveness
// snapshot (refreshed in the background every second however many embedded
// players ask; MediaMTX unreachable → offline) outside any gate slot, then
// its stop state within a restreamDB slot and restreamDBTimeout.
func (s *server) readRestreamVerdict(ctx context.Context, bucket, path string) (restreamVerdict, error) {
	online := false
	alive, err := s.live.alivePaths(ctx)
	mtxOK := err == nil
	if !mtxOK {
		s.log.Warn("mediamtx paths list failed; reporting restream offline", "err", err)
	} else {
		online = alive[path]
	}
	ctx, cancel := context.WithTimeout(ctx, restreamDBTimeout)
	defer cancel()
	var stops map[string]store.StopState
	err = s.restreamDB.do(ctx, bucket, func() (err error) {
		stops, err = s.st.GetStopStates(ctx, []string{path})
		if err != nil {
			return fmt.Errorf("get stop states: %w", err)
		}
		return nil
	})
	if errors.Is(err, context.DeadlineExceeded) {
		s.log.Warn("public restream: stop state read exceeded its deadline", "path", path, "timeout", restreamDBTimeout.String(), "err", err)
	}
	if err != nil {
		return restreamVerdict{}, err
	}
	reason, at := stopFields(online, stops[path], mtxOK, time.Now(), timePtr(s.live.lastData(path)))
	return restreamVerdict{online: online, stopReason: reason, stopReasonAt: at}, nil
}

// writeRestreamError answers a failed public restream request: the uniform
// 404, 503 busy when no gate slot freed up, the stop state read ran past
// restreamDBTimeout (logged by readRestreamVerdict) or the client went
// away, 500 otherwise.
func (s *server) writeRestreamError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errRestreamNotFound):
		writeRestreamNotFound(w)
	case errors.Is(err, errGateBusy), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		writeBusy(w)
	default:
		s.internalError(w, "public restream", err)
	}
}

// --- POST /api/v1/public/restream/{path}/status (public, no auth) ---

// handlePublicRestreamStatus is the embed page's status poll, while offline
// and while live (server verdict, ~20/min per live embed): online, the stop
// reason and the stream kind (for its no_signal text), no credentials. It
// has its own, higher per-bucket limit (pubRestreamStatusRL, about 30 live
// embeds per bucket) so polling never eats the playback token budget, and
// answers from restreamCache.
func (s *server) handlePublicRestreamStatus(w http.ResponseWriter, r *http.Request) {
	if !s.pubRestreamStatusRL.allow(clientIP(r)) {
		s.logRateLimited(r, "restream_status")
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests, try again later")
		return
	}
	path, presented, ok := decodeRestreamRequest(w, r)
	if !ok {
		return
	}
	e, err := s.restreamStatusFacts(r.Context(), gateKey(clientIP(r)), path, presented)
	if err != nil {
		s.writeRestreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"kind":           e.kind,
		"online":         e.v.online,
		"stop_reason":    e.v.stopReason,
		"stop_reason_at": e.v.stopReasonAt,
	})
}

// restreamStatusTTL bounds the age of what a status answer is based on: no
// request is answered from a key read longer ago than that before it
// arrived, so a key rotated or disabled, a stream deleted or its state
// changed shows on the status poll up to that much later.
const restreamStatusTTL = time.Second

// restreamDBTimeout bounds the stop state read, slot wait included: a
// shared status fill is detached from the caller that started it.
var restreamDBTimeout = 5 * time.Second

// restreamStatusEntry is one status answer: the key it was read under, the
// stream's kind and its verdict, read from the instant at on.
type restreamStatusEntry struct {
	key  string
	kind string
	v    restreamVerdict
	at   time.Time
}

// restreamStatusFill is a verdict being read for a path under a key read
// from at on; callers with the same key wait for it instead of reading
// their own.
type restreamStatusFill struct {
	key  string
	at   time.Time
	done chan struct{}
	e    restreamStatusEntry
	err  error
}

func (f *restreamStatusFill) wait(ctx context.Context) (restreamStatusEntry, error) {
	select {
	case <-f.done:
		return f.e, f.err
	case <-ctx.Done():
		return restreamStatusEntry{}, ctx.Err()
	}
}

// restreamCache holds the last status answer per path for
// restreamStatusTTL, and the fills in progress. Only answers read under a
// matching key are kept, so it holds at most one entry per stream with
// restream on.
type restreamCache struct {
	mu      sync.Mutex
	now     func() time.Time
	entries map[string]restreamStatusEntry
	fills   map[string]*restreamStatusFill
	swept   time.Time
}

func newRestreamCache() *restreamCache {
	return &restreamCache{
		now:     time.Now,
		entries: map[string]restreamStatusEntry{},
		fills:   map[string]*restreamStatusFill{},
	}
}

// lookup returns path's entry or its fill in progress when its key was read
// less than restreamStatusTTL ago and presented matches it (constant-time).
func (c *restreamCache) lookup(path, presented string) (*restreamStatusEntry, *restreamStatusFill) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if e, ok := c.entries[path]; ok && now.Sub(e.at) < restreamStatusTTL && constEq(presented, e.key) {
		return &e, nil
	}
	if f := c.fills[path]; f != nil && now.Sub(f.at) < restreamStatusTTL && constEq(presented, f.key) {
		return nil, f
	}
	return nil, nil
}

// start registers a fill of path under key, read from at on, or returns the
// one in progress under the same key whose key read began less than
// restreamStatusTTL before at (filler=false): the caller has just read that
// key itself, and the fill's state read began after its own key read.
func (c *restreamCache) start(path, key string, at time.Time) (f *restreamStatusFill, filler bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f := c.fills[path]; f != nil && f.key == key && at.Sub(f.at) < restreamStatusTTL {
		return f, false
	}
	f = &restreamStatusFill{key: key, at: at, done: make(chan struct{})}
	c.fills[path] = f
	return f, true
}

// finish publishes f's outcome to its waiters and, on success, as path's
// entry unless a newer one is there; entries past restreamStatusTTL are
// dropped at most once a TTL.
func (c *restreamCache) finish(path string, f *restreamStatusFill, e restreamStatusEntry, err error) {
	c.mu.Lock()
	f.e, f.err = e, err
	if c.fills[path] == f {
		delete(c.fills, path)
	}
	if old, ok := c.entries[path]; err == nil && (!ok || !old.at.After(e.at)) {
		c.entries[path] = e
		if now := c.now(); now.Sub(c.swept) >= restreamStatusTTL {
			for p, old := range c.entries {
				if now.Sub(old.at) >= restreamStatusTTL {
					delete(c.entries, p)
				}
			}
			c.swept = now
		}
	}
	c.mu.Unlock()
	close(f.done)
}

// restreamStatusFacts is path's status for a caller presenting key
// presented. A fresh entry or a fill in progress read under the same key
// answers without the database. Otherwise the key is read and compared as
// on the playback route (one query for a wrong key or an unknown path, so
// the answer time tells nothing about which), and a matching caller reads
// the verdict for itself and every caller with the same key meanwhile.
func (s *server) restreamStatusFacts(ctx context.Context, bucket, path, presented string) (restreamStatusEntry, error) {
	c := s.restreamStatus
	if e, f := c.lookup(path, presented); e != nil {
		return *e, nil
	} else if f != nil {
		return f.wait(ctx)
	}
	st, key, at, err := s.restreamLookup(ctx, bucket, path, presented)
	if err != nil {
		return restreamStatusEntry{}, err
	}
	f, filler := c.start(path, key, at)
	if !filler {
		return f.wait(ctx)
	}
	// Deferred, so that a panic in the fill (recovered by the router) still
	// releases the waiters, with errRestreamFillFailed.
	var e restreamStatusEntry
	fillErr := errRestreamFillFailed
	defer func() { c.finish(path, f, e, fillErr) }()
	// No single caller going away may cancel a fill others wait for.
	v, err := s.readRestreamVerdict(context.WithoutCancel(ctx), bucket, path)
	e, fillErr = restreamStatusEntry{key: key, kind: st.Kind, v: v, at: at}, err
	return e, err
}

// errRestreamFillFailed is what the waiters of a status fill get when the
// fill panicked.
var errRestreamFillFailed = errors.New("restream status fill failed")
