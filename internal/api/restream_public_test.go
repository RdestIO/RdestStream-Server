package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// postRestreamFrom POSTs a raw body to the public restream playback
// endpoint from the given client IP.
func postRestreamFrom(t *testing.T, h http.Handler, ip, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/public/restream/"+path+"/playback", strings.NewReader(body))
	req.RemoteAddr = ip + ":5555"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func keyBody(key string) string {
	b, _ := json.Marshal(map[string]string{"key": key})
	return string(b)
}

type restreamPlaybackResp struct {
	Name      string `json:"name"`
	Online    bool   `json:"online"`
	WHEPURL   string `json:"whep_url"`
	Username  string `json:"username"`
	Password  string `json:"password"`
	ExpiresAt string `json:"expires_at"`
}

func decodeRestreamPlayback(t *testing.T, rec *httptest.ResponseRecorder) restreamPlaybackResp {
	t.Helper()
	var pb restreamPlaybackResp
	if err := json.Unmarshal(rec.Body.Bytes(), &pb); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	return pb
}

func TestPublicRestreamPlayback(t *testing.T) {
	fs := restreamFixture()
	// Fake MediaMTX API: only s-aaa111 has a publisher.
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/paths/list" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"itemCount":1,"pageCount":1,"items":[{"name":"s-aaa111","ready":true}]}`))
	}))
	defer mtx.Close()
	cfg := testConfig()
	cfg.MediaMTXAPIURL = mtx.URL
	h := New(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	rec := postRestreamFrom(t, h, "203.0.113.1", "s-aaa111", keyBody(testRestreamKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("playback: %d %q", rec.Code, rec.Body.String())
	}
	pb := decodeRestreamPlayback(t, rec)
	if pb.Name != "Desk 1" || !pb.Online || pb.WHEPURL != "http://localhost:8889/s-aaa111/whep" || pb.Username != "embed" {
		t.Fatalf("playback body = %+v", pb)
	}
	exp, err := time.Parse(time.RFC3339, pb.ExpiresAt)
	if err != nil || time.Until(exp) < 4*time.Minute || time.Until(exp) > 5*time.Minute+time.Second {
		t.Fatalf("expires_at = %q (err %v), want ~5 min ahead", pb.ExpiresAt, err)
	}
	// The token is bound to the current key: signed with the secret derived
	// from it, never with the base secret.
	derived := auth.RestreamPlaybackSecret("test-playback-secret", testRestreamKey)
	if !auth.VerifyPlaybackToken(derived, "s-aaa111", auth.PlaybackScopeLive, pb.Password, time.Now()) {
		t.Fatal("token does not verify for live playback of s-aaa111 under the key-derived secret")
	}
	if auth.VerifyPlaybackToken(derived, "s-aaa111", auth.PlaybackScopeAll, pb.Password, time.Now()) {
		t.Fatal("restream token must be live-only, it verifies for scope all")
	}
	for _, scope := range []string{auth.PlaybackScopeLive, auth.PlaybackScopeAll} {
		if auth.VerifyPlaybackToken("test-playback-secret", "s-aaa111", scope, pb.Password, time.Now()) {
			t.Fatalf("restream token must not verify under the base secret (scope %s)", scope)
		}
	}

	// The token opens live playback through the MediaMTX hook...
	rec = doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth",
		map[string]string{"action": "read", "path": "s-aaa111", "user": pb.Username, "password": pb.Password, "protocol": "webrtc"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("token against mediamtx read: %d, want 200", rec.Code)
	}
	// ...but never the recordings proxy, and neither does the key itself.
	for name, token := range map[string]string{"playback token": pb.Password, "restream key": testRestreamKey} {
		rec = doJSON(t, h, http.MethodGet,
			"/api/v1/streams/"+streamA+"/recordings/media?start=2026-10-01T08:00:00Z&duration=60&token="+token, nil, nil)
		if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_token" {
			t.Fatalf("%s against recordings: %d %q, want 401 invalid_token", name, rec.Code, rec.Body.String())
		}
	}

	// Rotating the key invalidates the token at the next connection attempt.
	if _, ok, _ := fs.SetRestreamKey(context.Background(), streamA, "QwErTyUiOpAsDfGhJkLzXcVb"); !ok {
		t.Fatal("SetRestreamKey: stream not found")
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth",
		map[string]string{"action": "read", "path": "s-aaa111", "user": pb.Username, "password": pb.Password, "protocol": "webrtc"}, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("token after key rotation against mediamtx read: %d, want 401", rec.Code)
	}
	if _, ok, _ := fs.SetRestreamKey(context.Background(), streamA, testRestreamKey); !ok {
		t.Fatal("SetRestreamKey: stream not found")
	}

	// A stream with no publisher reports online=false.
	rec = postRestreamFrom(t, h, "203.0.113.1", "s-ccc333", keyBody(testRestreamKeyNT))
	if rec.Code != http.StatusOK {
		t.Fatalf("offline stream playback: %d %q", rec.Code, rec.Body.String())
	}
	if pb := decodeRestreamPlayback(t, rec); pb.Online || pb.Name != "Storeroom" {
		t.Fatalf("offline stream body = %+v", pb)
	}

	// Review Focus: a key pasted with surrounding whitespace still works.
	rec = postRestreamFrom(t, h, "203.0.113.1", "s-aaa111", keyBody(" "+testRestreamKey+"\n"))
	if rec.Code != http.StatusOK {
		t.Fatalf("whitespace-padded key: %d %q, want 200", rec.Code, rec.Body.String())
	}
}

func TestPublicRestreamUniformNotFound(t *testing.T) {
	fs := restreamFixture()
	h := newTestServer(fs)

	cases := map[string]struct{ path, key string }{
		"path outside the generator pattern": {"x", testRestreamKey},
		"uppercase path":                     {"S-AAA111", testRestreamKey},
		"unknown path":                       {"s-ffffff", testRestreamKey},
		"restream disabled":                  {"s-bbb222", testRestreamKey},
		"disabled, empty key":                {"s-bbb222", ""},
		"wrong key":                          {"s-aaa111", "AbCdEfGhIjKlMnOpQrStUvWy"},
		"key of another stream":              {"s-aaa111", testRestreamKeyNT},
		"empty key":                          {"s-aaa111", ""},
	}
	var first string
	for name, c := range cases {
		rec := postRestreamFrom(t, h, "203.0.113.7", c.path, keyBody(c.key))
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
			t.Fatalf("%s: %d %q, want 404 stream_not_found", name, rec.Code, rec.Body.String())
		}
		if first == "" {
			first = rec.Body.String()
		} else if rec.Body.String() != first {
			t.Fatalf("%s: body %q differs from %q — 404s must be indistinguishable", name, rec.Body.String(), first)
		}
	}

	rec := postRestreamFrom(t, h, "203.0.113.7", "s-aaa111", `{`)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_json" {
		t.Fatalf("bad json: %d %q, want 400 invalid_json", rec.Code, rec.Body.String())
	}
	// The path format is checked before the body: a malformed path is the
	// uniform 404 even when the body is not valid JSON.
	rec = postRestreamFrom(t, h, "203.0.113.7", "x", `{`)
	if rec.Code != http.StatusNotFound || rec.Body.String() != first {
		t.Fatalf("malformed path + bad json: %d %q, want the uniform 404", rec.Code, rec.Body.String())
	}
	// Review Focus: paths outside the generator pattern (incl. uppercase)
	// are rejected before the DB — the store never saw them.
	for _, p := range fs.restreamPathLookups {
		if p == "x" || p == "S-AAA111" {
			t.Fatalf("path %q reached the store; lookups = %v", p, fs.restreamPathLookups)
		}
	}
}

func TestPublicRestreamRateLimitPerIP(t *testing.T) {
	h := newTestServer(restreamFixture())
	// 60 requests from one IP (any outcome) exhaust the per-IP limit (60/min).
	for i := 1; i <= 60; i++ {
		rec := postRestreamFrom(t, h, "203.0.113.9", "x", keyBody(testRestreamKey))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("attempt %d: %d %q, want 404", i, rec.Code, rec.Body.String())
		}
	}
	rec := postRestreamFrom(t, h, "203.0.113.9", "s-aaa111", keyBody(testRestreamKey))
	if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
		t.Fatalf("61st request: %d %q, want 429 rate_limited", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q, want 60", rec.Header().Get("Retry-After"))
	}
	// Another IP is unaffected.
	rec = postRestreamFrom(t, h, "203.0.113.10", "s-aaa111", keyBody(testRestreamKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("other IP: %d %q, want 200", rec.Code, rec.Body.String())
	}
}

// There is deliberately no per-path lockout (spec decision 7): the path is
// public in every embedding page's iframe src, so wrong keys from anyone
// must never lock legitimate viewers out. Each wrong key is the uniform 404;
// the right key keeps working.
func TestPublicRestreamNoPathLockout(t *testing.T) {
	h := newTestServer(restreamFixture())
	for i := 1; i <= 25; i++ {
		rec := postRestreamFrom(t, h, fmt.Sprintf("203.0.113.%d", i), "s-aaa111", keyBody("wrong-key-attempt"))
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
			t.Fatalf("wrong key %d: %d %q, want 404 stream_not_found", i, rec.Code, rec.Body.String())
		}
	}
	rec := postRestreamFrom(t, h, "198.51.100.1", "s-aaa111", keyBody(testRestreamKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("correct key after 25 wrong ones: %d %q, want 200", rec.Code, rec.Body.String())
	}
}

// Review Focus: the stream is deleted while an embed page is open; the
// page's next token refresh must get the same 404 as any dead link.
func TestPublicRestreamStreamDeletedWhileEmbedOpen(t *testing.T) {
	fs := restreamFixture()
	h := newTestServer(fs)

	rec := postRestreamFrom(t, h, "203.0.113.30", "s-aaa111", keyBody(testRestreamKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("before delete: %d %q", rec.Code, rec.Body.String())
	}
	// Deleting the row drops the key with it (migration 0017).
	delete(fs.streamByPath, "s-aaa111")
	delete(fs.restreamKeys, streamA)

	rec = postRestreamFrom(t, h, "203.0.113.30", "s-aaa111", keyBody(testRestreamKey))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("after delete: %d %q, want 404 stream_not_found", rec.Code, rec.Body.String())
	}
}

func postRestreamStatusFrom(t *testing.T, h http.Handler, ip, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/public/restream/"+path+"/status", strings.NewReader(body))
	req.RemoteAddr = ip + ":5555"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRestreamStatus(t *testing.T) {
	h := newTestServer(restreamFixture())
	rec := postRestreamStatusFrom(t, h, "203.0.113.1", "s-aaa111", keyBody(testRestreamKey))
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d %q", rec.Code, rec.Body.String())
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"online", "stop_reason", "stop_reason_at"} {
		if _, ok := m[f]; !ok {
			t.Fatalf("missing %q in %q", f, rec.Body.String())
		}
	}
	for _, f := range []string{"whep_url", "password", "username", "expires_at"} {
		if _, ok := m[f]; ok {
			t.Fatalf("unexpected %q in %q", f, rec.Body.String())
		}
	}
	if m["online"] != false {
		t.Fatalf("online = %v, want false (MediaMTX unreachable)", m["online"])
	}
}

func TestRestreamStatusUniformNotFound(t *testing.T) {
	fs := restreamFixture()
	h := newTestServer(fs)
	cases := map[string]struct{ path, key string }{
		"path outside the generator pattern": {"x", testRestreamKey},
		"uppercase path":                     {"S-AAA111", testRestreamKey},
		"unknown path":                       {"s-ffffff", testRestreamKey},
		"restream disabled":                  {"s-bbb222", testRestreamKey},
		"disabled, empty key":                {"s-bbb222", ""},
		"wrong key":                          {"s-aaa111", "AbCdEfGhIjKlMnOpQrStUvWy"},
		"key of another stream":              {"s-aaa111", testRestreamKeyNT},
		"empty key":                          {"s-aaa111", ""},
	}
	for name, c := range cases {
		st := postRestreamStatusFrom(t, h, "203.0.113.7", c.path, keyBody(c.key))
		pb := postRestreamFrom(t, h, "203.0.113.7", c.path, keyBody(c.key))
		if st.Code != http.StatusNotFound || errCode(t, st) != "stream_not_found" {
			t.Fatalf("%s: %d %q, want 404 stream_not_found", name, st.Code, st.Body.String())
		}
		if st.Body.String() != pb.Body.String() {
			t.Fatalf("%s: status body %q differs from playback %q", name, st.Body.String(), pb.Body.String())
		}
	}
	rec := postRestreamStatusFrom(t, h, "203.0.113.7", "s-aaa111", `{`)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_json" {
		t.Fatalf("bad json: %d %q", rec.Code, rec.Body.String())
	}
}

func TestRestreamStatusOwnRateLimit(t *testing.T) {
	h := newTestServer(restreamFixture())
	for i := 1; i <= 60; i++ {
		postRestreamFrom(t, h, "203.0.113.9", "s-aaa111", keyBody(testRestreamKey))
	}
	if rec := postRestreamFrom(t, h, "203.0.113.9", "s-aaa111", keyBody(testRestreamKey)); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("playback 61st: %d, want 429", rec.Code)
	}
	for i := 1; i <= 600; i++ {
		rec := postRestreamStatusFrom(t, h, "203.0.113.9", "s-aaa111", keyBody(testRestreamKey))
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %d %q, want 200", i, rec.Code, rec.Body.String())
		}
	}
	rec := postRestreamStatusFrom(t, h, "203.0.113.9", "s-aaa111", keyBody(testRestreamKey))
	if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
		t.Fatalf("status 601st: %d %q, want 429 rate_limited", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
}

// The embed status poll has its own 600/min/IP limiter, so the global
// per-IP bucket neither counts nor blocks it; every other route, including
// a near miss of the status path, stays in the global bucket.
func TestRestreamStatusOutsideGlobalRateLimit(t *testing.T) {
	cfg := testConfig()
	cfg.RateLimitPerMin = 5
	h := New(cfg, restreamFixture(), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const ip = "203.0.113.20"
	status := func(i int) {
		t.Helper()
		if rec := postRestreamStatusFrom(t, h, ip, "s-aaa111", keyBody(testRestreamKey)); rec.Code != http.StatusOK {
			t.Fatalf("status #%d: %d %q, want 200", i, rec.Code, rec.Body.String())
		}
	}
	do := func(method, path string) int {
		req := httptest.NewRequest(method, path, strings.NewReader(keyBody(testRestreamKey)))
		req.RemoteAddr = ip + ":4444"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	for i := 1; i <= 20; i++ {
		status(i)
	}
	// The 20 polls left the global budget untouched.
	for i := 1; i <= 5; i++ {
		if code := do(http.MethodGet, "/api/v1/config"); code != http.StatusOK {
			t.Fatalf("config #%d after 20 status polls: %d, want 200", i, code)
		}
	}
	if code := do(http.MethodGet, "/api/v1/config"); code != http.StatusTooManyRequests {
		t.Fatalf("config #6: %d, want 429", code)
	}
	if code := do(http.MethodPost, "/api/v1/public/restream/s-aaa111/playback"); code != http.StatusTooManyRequests {
		t.Fatalf("playback over the global budget: %d, want 429", code)
	}
	for _, near := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/public/restream/s-aaa111/status"},
		{http.MethodPost, "/api/v1/public/restream/s-aaa111/x/status"},
		{http.MethodPost, "/api/v1/public/restream//status"},
		{http.MethodPost, "/api/v1/public/restream/status"},
	} {
		if code := do(near.method, near.path); code != http.StatusTooManyRequests {
			t.Fatalf("%s %s over the global budget: %d, want 429", near.method, near.path, code)
		}
	}
	for i := 21; i <= 25; i++ {
		status(i)
	}
}

// The embed picks its offline text by stream kind, so both public restream
// responses carry it.
func TestRestreamResponsesCarryKind(t *testing.T) {
	fs := restreamFixture()
	st := fs.streamByPath["s-aaa111"]
	st.Kind = "external"
	fs.streamByPath["s-aaa111"] = st
	h := newTestServer(fs)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"playback": postRestreamFrom(t, h, "203.0.113.21", "s-aaa111", keyBody(testRestreamKey)),
		"status":   postRestreamStatusFrom(t, h, "203.0.113.21", "s-aaa111", keyBody(testRestreamKey)),
	} {
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %q, want 200", name, rec.Code, rec.Body.String())
		}
		var m map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatalf("%s: unmarshal %q: %v", name, rec.Body.String(), err)
		}
		if m["kind"] != "external" {
			t.Fatalf("%s: kind = %v, want external (body %q)", name, m["kind"], rec.Body.String())
		}
	}
}

// --- I2: the public restream routes' database gate ---

// hungMTX is a MediaMTX API that never answers.
func hungMTX(t *testing.T) string {
	t.Helper()
	hung := make(chan struct{})
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-hung:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(mtx.Close)
	t.Cleanup(func() { close(hung) })
	return mtx.URL
}

// A hung MediaMTX API holds no database slot: more concurrent embed
// requests than there are slots, playback and status, all answer 200
// offline, none 503.
func TestRestreamHungMediaMTXNoBusy(t *testing.T) {
	for _, route := range []string{"playback", "status"} {
		t.Run(route, func(t *testing.T) {
			cfg := testConfig()
			cfg.MediaMTXAPIURL = hungMTX(t)
			s, h := newKickServer(t, cfg, newGateStore(restreamFixture()), nil)
			n := 3*cap(s.restreamDB.slots) + 1
			type answer struct {
				code   int
				online bool
			}
			answers := make(chan answer, n)
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() {
					req := httptest.NewRequest(http.MethodPost, "/api/v1/public/restream/s-aaa111/"+route, strings.NewReader(keyBody(testRestreamKey)))
					req.RemoteAddr = fmt.Sprintf("203.0.113.%d:5555", i+1)
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, req)
					var body struct {
						Online bool `json:"online"`
					}
					_ = json.Unmarshal(rec.Body.Bytes(), &body)
					answers <- answer{rec.Code, body.Online}
				})
			}
			wg.Wait()
			close(answers)
			for a := range answers {
				if a.code != http.StatusOK || a.online {
					t.Fatalf("%s while MediaMTX hangs: status %d online %v, want 200 offline", route, a.code, a.online)
				}
			}
		})
	}
}

// A request over its bucket's limit is answered 429 at once, even while the
// bucket's earlier requests hold every slot they may take.
func TestRestreamOverLimitAnsweredWithoutSlot(t *testing.T) {
	g := newGateStore(restreamFixture(), "s-bbb222")
	s, h := newGateTestServer(t, g)
	s.pubRestreamStatusRL = newRateLimiter(2, time.Minute)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { close(g.release) })
	for range 2 {
		wg.Go(func() { postRestreamStatusFrom(t, h, "203.0.113.9", "s-bbb222", keyBody("k")) })
	}
	waitHeld(t, g, 1)
	start := time.Now()
	rec := postRestreamStatusFrom(t, h, "203.0.113.9", "s-bbb222", keyBody("k"))
	if rec.Code != http.StatusTooManyRequests || time.Since(start) > time.Second {
		t.Fatalf("over-limit poll: %d after %v, want 429 at once", rec.Code, time.Since(start))
	}
}

// One client bucket flooding the restream routes with lookups that hang
// holds at most half of the gate's slots; another client is served at once.
func TestRestreamOneBucketCannotHoldAllSlots(t *testing.T) {
	g := newGateStore(restreamFixture(), "s-bbb222")
	s, h := newGateTestServer(t, g)
	n, per := cap(s.restreamDB.slots), s.restreamDB.perKey
	if n < 2 {
		t.Fatalf("restreamDB has %d slots on a default pool, want at least 2", n)
	}
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { close(g.release) })
	for range 4 * n {
		wg.Go(func() { postRestreamStatusFrom(t, h, "203.0.113.9", "s-bbb222", keyBody("k")) })
	}
	waitHeld(t, g, int32(per))
	time.Sleep(50 * time.Millisecond)
	if held := g.inside.Load(); held != int32(per) {
		t.Fatalf("one bucket holds %d lookups, want %d of %d", held, per, n)
	}
	start := time.Now()
	rec := postRestreamStatusFrom(t, h, "198.51.100.44", "s-ccc333", keyBody(testRestreamKeyNT))
	if rec.Code != http.StatusOK || time.Since(start) > time.Second {
		t.Fatalf("poll from another client during the flood: %d after %v, want 200 at once", rec.Code, time.Since(start))
	}
}

// Status answers are reused for restreamStatusTTL per path and key: polls
// with the right key within it make no store call; a wrong key costs the
// one key lookup an unknown path costs; a new key works at once, and the
// old one is refused a TTL later at the latest.
func TestRestreamStatusCache(t *testing.T) {
	fs := restreamFixture()
	g := newGateStore(fs)
	s, h := newGateTestServer(t, g)
	now := time.Now()
	s.restreamStatus.now = func() time.Time { return now }

	for i := range 20 {
		if rec := postRestreamStatusFrom(t, h, fmt.Sprintf("203.0.113.%d", i+1), "s-aaa111", keyBody(testRestreamKey)); rec.Code != http.StatusOK {
			t.Fatalf("poll %d: %d %q", i, rec.Code, rec.Body.String())
		}
	}
	if k, st := g.keyCalls.Load(), g.stopCalls.Load(); k != 1 || st != 1 {
		t.Fatalf("20 polls within the TTL: %d key lookups, %d stop state reads, want 1 and 1", k, st)
	}

	for _, c := range []struct{ path, key string }{{"s-aaa111", "wrong-key"}, {"s-dddddd", testRestreamKey}} {
		before := g.keyCalls.Load()
		if rec := postRestreamStatusFrom(t, h, "203.0.113.50", c.path, keyBody(c.key)); rec.Code != http.StatusNotFound {
			t.Fatalf("%s with %s: %d, want 404", c.path, c.key, rec.Code)
		}
		if d := g.keyCalls.Load() - before; d != 1 {
			t.Fatalf("%s with %s: %d key lookups, want 1", c.path, c.key, d)
		}
	}

	const newKey = "QwErTyUiOpAsDfGhJkLzXcVb"
	fs.restreamKeys[streamA] = newKey
	if rec := postRestreamStatusFrom(t, h, "203.0.113.60", "s-aaa111", keyBody(newKey)); rec.Code != http.StatusOK {
		t.Fatalf("new key at once: %d, want 200", rec.Code)
	}
	now = now.Add(restreamStatusTTL - time.Millisecond)
	if rec := postRestreamStatusFrom(t, h, "203.0.113.61", "s-aaa111", keyBody(newKey)); rec.Code != http.StatusOK {
		t.Fatalf("new key within the TTL: %d, want 200", rec.Code)
	}
	now = now.Add(restreamStatusTTL)
	if rec := postRestreamStatusFrom(t, h, "203.0.113.62", "s-aaa111", keyBody(testRestreamKey)); rec.Code != http.StatusNotFound {
		t.Fatalf("old key after the TTL: %d, want 404", rec.Code)
	}
}

// Concurrent polls with the right key while a status is being read wait for
// it instead of reading their own.
func TestRestreamStatusCoalesces(t *testing.T) {
	g := newGateStore(restreamFixture())
	g.stopBlock, g.stopEntered = make(chan struct{}), make(chan struct{}, 1)
	_, h := newGateTestServer(t, g)

	const n = 10
	codes := make(chan int, n)
	var wg sync.WaitGroup
	wg.Go(func() {
		codes <- postRestreamStatusFrom(t, h, "203.0.113.1", "s-aaa111", keyBody(testRestreamKey)).Code
	})
	<-g.stopEntered
	for i := 1; i < n; i++ {
		wg.Go(func() {
			codes <- postRestreamStatusFrom(t, h, fmt.Sprintf("203.0.113.%d", i+1), "s-aaa111", keyBody(testRestreamKey)).Code
		})
	}
	time.Sleep(100 * time.Millisecond)
	close(g.stopBlock)
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != http.StatusOK {
			t.Fatalf("coalesced poll: %d, want 200", c)
		}
	}
	if k, st := g.keyCalls.Load(), g.stopCalls.Load(); k != 1 || st != 1 {
		t.Fatalf("%d concurrent polls: %d key lookups, %d stop state reads, want 1 and 1", n, k, st)
	}
}

// An answer's age counts from the key read it rests on, not from the end of
// its fill: an entry expires a TTL after its key was read, and a caller does
// not join a fill whose key was read a TTL or more before its own, so no
// answer rests on a state read that started that long before the request.
func TestRestreamStatusAgeFromKeyRead(t *testing.T) {
	setup := func(t *testing.T) (*gateStore, http.Handler, func(time.Duration), func()) {
		g := newGateStore(restreamFixture())
		g.stopBlock, g.stopEntered = make(chan struct{}), make(chan struct{}, 2)
		release := sync.OnceFunc(func() { close(g.stopBlock) })
		s, h := newGateTestServer(t, g)
		t.Cleanup(release)
		var nowNs atomic.Int64
		t0 := time.Now()
		nowNs.Store(t0.UnixNano())
		s.restreamStatus.now = func() time.Time { return time.Unix(0, nowNs.Load()) }
		return g, h, func(d time.Duration) { nowNs.Store(t0.Add(d).UnixNano()) }, release
	}
	poll := func(t *testing.T, h http.Handler, i int) int {
		return postRestreamStatusFrom(t, h, fmt.Sprintf("203.0.113.%d", i), "s-aaa111", keyBody(testRestreamKey)).Code
	}

	t.Run("entry", func(t *testing.T) {
		g, h, clock, release := setup(t)
		done := make(chan int, 1)
		go func() { done <- poll(t, h, 1) }()
		<-g.stopEntered
		clock(restreamStatusTTL)
		release()
		if c := <-done; c != http.StatusOK {
			t.Fatalf("first poll: %d, want 200", c)
		}
		before := g.keyCalls.Load()
		if c := poll(t, h, 2); c != http.StatusOK {
			t.Fatalf("poll after the fill: %d, want 200", c)
		}
		if d := g.keyCalls.Load() - before; d != 1 {
			t.Fatalf("poll a TTL after the entry's key read, its fill just ended: %d key lookups, want 1", d)
		}
	})

	t.Run("fill", func(t *testing.T) {
		g, h, clock, release := setup(t)
		codes := make(chan int, 2)
		var wg sync.WaitGroup
		wg.Go(func() { codes <- poll(t, h, 1) })
		<-g.stopEntered
		clock(restreamStatusTTL)
		wg.Go(func() { codes <- poll(t, h, 2) })
		select {
		case <-g.stopEntered:
		case <-time.After(2 * time.Second):
			t.Fatalf("poll a TTL after the fill's key read: %d key lookups, %d stop state reads, want 2 and 2 (its own)", g.keyCalls.Load(), g.stopCalls.Load())
		}
		release()
		wg.Wait()
		close(codes)
		for c := range codes {
			if c != http.StatusOK {
				t.Fatalf("poll: %d, want 200", c)
			}
		}
		before := g.keyCalls.Load()
		if c := poll(t, h, 3); c != http.StatusOK {
			t.Fatalf("poll after both fills: %d, want 200", c)
		}
		if d := g.keyCalls.Load() - before; d != 0 {
			t.Fatalf("poll at the newer key read's instant: %d key lookups, want 0", d)
		}
	})
}

// smallGateStore is a gateStore whose pool maximum gives every gate one slot.
type smallGateStore struct{ *gateStore }

func (smallGateStore) MaxConns() int32 { return 5 }

// A wait for the restream slot does not age a status answer: its age counts
// from the key read inside the slot, so a poll that waited about a TTL for
// the slot still leaves an entry the next poll is answered from.
func TestRestreamStatusAgeFromInsideSlot(t *testing.T) {
	g := newGateStore(restreamFixture(), "s-bbb222")
	s, h := newGateTestServer(t, smallGateStore{g})
	if cap(s.restreamDB.slots) != 1 {
		t.Fatalf("restream gate %d slots, want 1", cap(s.restreamDB.slots))
	}
	var nowNs atomic.Int64
	t0 := time.Now()
	nowNs.Store(t0.UnixNano())
	s.restreamStatus.now = func() time.Time { return time.Unix(0, nowNs.Load()) }

	var wg sync.WaitGroup
	wg.Go(func() { postRestreamStatusFrom(t, h, "203.0.113.1", "s-bbb222", keyBody("k")) })
	waitHeld(t, g, 1)
	codes := make(chan int, 1)
	wg.Go(func() {
		codes <- postRestreamStatusFrom(t, h, "203.0.113.2", "s-aaa111", keyBody(testRestreamKey)).Code
	})
	time.Sleep(100 * time.Millisecond) // the second poll waits for the slot
	nowNs.Store(t0.Add(restreamStatusTTL).UnixNano())
	close(g.release)
	wg.Wait()
	if c := <-codes; c != http.StatusOK {
		t.Fatalf("poll that waited for the slot: %d, want 200", c)
	}
	before := g.keyCalls.Load()
	if c := postRestreamStatusFrom(t, h, "203.0.113.3", "s-aaa111", keyBody(testRestreamKey)).Code; c != http.StatusOK {
		t.Fatalf("next poll: %d, want 200", c)
	}
	if d := g.keyCalls.Load() - before; d != 0 {
		t.Fatalf("poll at the instant of the previous key read: %d key lookups, want 0 (answered from the entry)", d)
	}
}

// A status fill that panics releases the polls waiting for it.
func TestRestreamStatusFillPanicReleasesWaiters(t *testing.T) {
	g := newGateStore(restreamFixture())
	g.stopBlock, g.stopEntered = make(chan struct{}), make(chan struct{}, 1)
	g.stopPanic = true
	_, h := newGateTestServer(t, g)

	codes := make(chan int, 3)
	go func() {
		codes <- postRestreamStatusFrom(t, h, "203.0.113.1", "s-aaa111", keyBody(testRestreamKey)).Code
	}()
	<-g.stopEntered
	for i := 2; i <= 3; i++ {
		go func() {
			codes <- postRestreamStatusFrom(t, h, fmt.Sprintf("203.0.113.%d", i), "s-aaa111", keyBody(testRestreamKey)).Code
		}()
	}
	time.Sleep(100 * time.Millisecond) // the two polls wait for the fill
	close(g.stopBlock)
	for range 3 {
		select {
		case c := <-codes:
			if c != http.StatusInternalServerError {
				t.Fatalf("poll of a panicked fill: %d, want 500", c)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("a poll waiting for a panicked fill never returned")
		}
	}
	if st := g.stopCalls.Load(); st != 1 {
		t.Fatalf("%d stop state reads, want 1 (the waiters joined the fill)", st)
	}
}

// A stop state read past restreamDBTimeout answers 503 busy on both public
// restream routes and is logged with its cause.
func TestRestreamDBTimeoutLogged(t *testing.T) {
	old := restreamDBTimeout
	restreamDBTimeout = 50 * time.Millisecond
	t.Cleanup(func() { restreamDBTimeout = old })
	g := newGateStore(restreamFixture())
	g.stopHang = true
	var logs lockedLog
	s, h := newServer(testConfig(), g, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { s.stopKicks(context.Background()) })

	for _, route := range []string{"playback", "status"} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/public/restream/s-aaa111/"+route, strings.NewReader(keyBody(testRestreamKey)))
		req.RemoteAddr = "203.0.113.7:5555"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "busy" {
			t.Fatalf("%s with a hung stop state read: %d %q, want 503 busy", route, rec.Code, rec.Body.String())
		}
	}
	if c := logs.count("stop state read exceeded its deadline"); c != 2 {
		t.Fatalf("%d deadline warnings for two timed-out reads, want 2:\n%s", c, logs.String())
	}
	if logs.count("context deadline exceeded") == 0 {
		t.Fatalf("warning without its cause:\n%s", logs.String())
	}
}

// Paths of streams created before S-28 (6 hex digits) and after (12) both
// pass the format check; anything else is refused before the database.
func TestRestreamPathFormat(t *testing.T) {
	for p, want := range map[string]bool{
		"s-a1b2c3":        true,
		"s-a1b2c3d4e5f6":  true,
		"s-a1b2c":         false,
		"s-a1b2c3d":       false,
		"s-a1b2c3d4e5f":   false,
		"s-a1b2c3d4e5f6a": false,
		"s-A1B2C3":        false,
		"x-a1b2c3":        false,
	} {
		if got := restreamPathRe.MatchString(p); got != want {
			t.Errorf("restreamPathRe(%q) = %v, want %v", p, got, want)
		}
	}
}
