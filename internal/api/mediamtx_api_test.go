package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// MediaMTX's own HTTP servers ask the hook (authHTTPExclude: []): only the
// server's derived credential passes, without a database lookup; the
// stream credentials and playback tokens do not.
func TestHookAPIActionsNeedServerCredential(t *testing.T) {
	g := newGateStore(publisherFixture())
	s, h := newGateTestServer(t, g)
	apiPass := auth.MediaMTXAPIPassword(s.cfg.PlaybackSecret)
	token := auth.SignPlaybackToken(s.cfg.PlaybackSecret, "s-aaa111", auth.PlaybackScopeAll, time.Now().Add(time.Minute))
	for _, action := range []string{"api", "playback", "metrics", "pprof"} {
		for _, c := range []struct {
			name, user, pass string
			want             int
		}{
			{"server credential", auth.MediaMTXAPIUser, apiPass, http.StatusOK},
			{"no credential", "", "", http.StatusUnauthorized},
			{"wrong password", auth.MediaMTXAPIUser, apiPass + "x", http.StatusUnauthorized},
			{"empty password", auth.MediaMTXAPIUser, "", http.StatusUnauthorized},
			{"publish credential", "s-aaa111", "pubsecret", http.StatusUnauthorized},
			{"playback token", auth.PlaybackUser, token, http.StatusUnauthorized},
			{"restream key", auth.RestreamUser, testRestreamKey, http.StatusUnauthorized},
		} {
			if got := hookCall(h, action, "", c.user, c.pass, "172.18.0.9"); got != c.want {
				t.Errorf("%s with %s: status %d, want %d", action, c.name, got, c.want)
			}
		}
	}
	// The server credential is no stream credential either.
	if got := hookCall(h, "read", "s-aaa111", auth.MediaMTXAPIUser, apiPass, "172.18.0.9"); got != http.StatusUnauthorized {
		t.Errorf("read with the server credential: status %d, want 401", got)
	}
	if got := hookCall(h, "publish", "s-aaa111", auth.MediaMTXAPIUser, apiPass, "172.18.0.9"); got != http.StatusUnauthorized {
		t.Errorf("publish with the server credential: status %d, want 401", got)
	}
	if n := g.pathCalls.Load() + g.keyCalls.Load(); n != 1 {
		t.Errorf("database lookups = %d, want 1 (the publish attempt only)", n)
	}
}

// The panel's former static reader (READ_USER/READ_PASS) opens nothing.
func TestMediaMTXAuthRejectsFormerStaticReader(t *testing.T) {
	_, h := newGateTestServer(t, newGateStore(publisherFixture()))
	for _, proto := range []string{"rtsp", "webrtc"} {
		body := fmt.Sprintf(`{"user":"viewer","password":"viewer-secret","action":"read","path":"s-aaa111","protocol":%q}`, proto)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/mediamtx/auth", strings.NewReader(body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s read as viewer: status %d, want 401", proto, rec.Code)
		}
	}
}

// With MEDIAMTX_HOOK_SECRET set, the hook answers only MediaMTX, which
// presents the secret as Basic mediamtx:<secret> (userinfo in
// authHTTPAddress). Unset, the hook stays open to the compose network.
func TestHookSecret(t *testing.T) {
	const secret = "hook-secret-0123456789abcdefghijklmnop"
	call := func(h http.Handler, basic string) int {
		body := `{"user":"s-aaa111","password":"pubsecret","action":"publish","path":"s-aaa111","protocol":"rtsp","ip":"172.18.0.9"}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/mediamtx/auth", strings.NewReader(body))
		if basic != "" {
			req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(basic)))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}

	cfg := testConfig()
	cfg.MediaMTXHookSecret = secret
	_, h := newKickServer(t, cfg, newGateStore(publisherFixture()), nil)
	for _, c := range []struct {
		name, basic string
		want        int
	}{
		{"secret", "mediamtx:" + secret, http.StatusOK},
		{"none", "", http.StatusUnauthorized},
		{"wrong secret", "mediamtx:" + secret + "x", http.StatusUnauthorized},
		{"wrong user", "other:" + secret, http.StatusUnauthorized},
	} {
		if got := call(h, c.basic); got != c.want {
			t.Errorf("hook secret set, request with %s: status %d, want %d", c.name, got, c.want)
		}
	}

	_, open := newGateTestServer(t, newGateStore(publisherFixture()))
	if got := call(open, ""); got != http.StatusOK {
		t.Errorf("hook secret unset, request without it: status %d, want 200", got)
	}
}

// Refusals for a missing hook secret are logged at most once per caller
// address and minute, the warning and the access line both: any container
// on the compose network could otherwise fill the log.
func TestHookSecretRefusalLogIsSampled(t *testing.T) {
	cfg := testConfig()
	cfg.MediaMTXHookSecret = "hooksecret0123456789abcdefghijklmnop"
	var logs lockedLog
	s, h := newServer(cfg, newGateStore(publisherFixture()), nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { s.stopKicks(context.Background()) })
	call := func(remote string) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/mediamtx/auth", strings.NewReader(`{"action":"read","path":"s-aaa111"}`))
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("request without the secret: status %d, want 401", rec.Code)
		}
	}
	for range 5 {
		call("172.18.0.20:40000")
	}
	call("172.18.0.21:40000")
	out := logs.String()
	if n := strings.Count(out, "request without the hook secret refused"); n != 2 {
		t.Errorf("warnings = %d, want 2 (one per caller address):\n%s", n, out)
	}
	if n := strings.Count(out, "path=/api/v1/mediamtx/auth"); n != 2 {
		t.Errorf("access lines = %d, want 2 (one per caller address):\n%s", n, out)
	}
}

// Every request of the server to MediaMTX's control API and playback server
// carries the server's credential.
func TestMediaMTXClientsSendServerCredential(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]string{}
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		switch r.URL.Path {
		case "/v3/paths/list":
			_, _ = w.Write([]byte(`{"items":[]}`))
		case "/list":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer mtx.Close()

	cfg := testConfig()
	cfg.MediaMTXAPIURL = mtx.URL
	cfg.MediaMTXPlaybackURL = mtx.URL
	s, _ := newKickServer(t, cfg, newGateStore(publisherFixture()), nil)
	ctx := context.Background()
	_, _ = s.mtx.listPaths(ctx)
	_, _ = s.mtx.deleteRecordingSegment(ctx, "s-aaa111", time.Now())
	_, _ = s.playback.list(ctx, "s-aaa111")
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.playback.base+"/get", nil)
	if resp, err := s.playback.mediaHC.Do(req); err == nil {
		resp.Body.Close()
	}

	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(auth.MediaMTXAPIUser+":"+auth.MediaMTXAPIPassword(cfg.PlaybackSecret)))
	mu.Lock()
	defer mu.Unlock()
	for _, p := range []string{"/v3/paths/list", "/v3/recordings/deletesegment", "/list", "/get"} {
		if got, ok := seen[p]; !ok || got != want {
			t.Errorf("%s: Authorization %q (seen %v), want the server credential", p, got, ok)
		}
	}
}

// "mediamtx auth denied" is logged once per end client address (MediaMTX's
// "ip", folded like the limiters' buckets) and minute, with its access log
// line; further refusals of that address go unlogged. The anonymous first
// request every RTSP client makes before it sends its credentials is not
// logged at Warn, nor in the access log; an anonymous request over another
// protocol is.
func TestHookDenialLogIsSampled(t *testing.T) {
	var logs lockedLog
	s, h := newServer(testConfig(), newGateStore(publisherFixture()), nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { s.stopKicks(context.Background()) })
	call := func(body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/mediamtx/auth", strings.NewReader(body))
		req.RemoteAddr = "172.18.0.5:40000" // MediaMTX
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status %d, want 401", body, rec.Code)
		}
	}
	for range 5 {
		call(`{"user":"u","password":"wrong","ip":"203.0.113.5","action":"publish","path":"s-aaa111","protocol":"rtsp"}`)
	}
	call(`{"user":"u","password":"wrong","ip":"203.0.113.6","action":"publish","path":"s-aaa111","protocol":"rtsp"}`)
	for range 3 {
		call(`{"user":"","password":"","ip":"203.0.113.7","action":"read","path":"s-aaa111","protocol":"rtsp"}`)
		call(`{"user":"","password":"","ip":"203.0.113.7","action":"publish","path":"s-aaa111","protocol":"rtsp"}`)
	}
	call(`{"user":"","password":"","ip":"203.0.113.8","action":"read","path":"s-aaa111","protocol":"webrtc"}`)
	out := logs.String()
	if n := strings.Count(out, `msg="mediamtx auth denied"`); n != 3 {
		t.Errorf("warnings = %d, want 3 (203.0.113.5, .6 and the anonymous webrtc read):\n%s", n, out)
	}
	if strings.Contains(out, "203.0.113.7") {
		t.Errorf("an anonymous RTSP request was logged:\n%s", out)
	}
	if n := strings.Count(out, "path=/api/v1/mediamtx/auth"); n != 3 {
		t.Errorf("access lines = %d, want 3:\n%s", n, out)
	}
}
