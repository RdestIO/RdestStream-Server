package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// newZitadelTestServer wires a real auth.Verifier against a fake issuer.
func newZitadelTestServer(t *testing.T, fs *fakeStore) (http.Handler, *authtest.Issuer) {
	t.Helper()
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = "" // audience check skipped in these tests
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	return New(cfg, fs, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil))), iss
}

// --- GET /api/v1/config ---

func TestPublicConfig(t *testing.T) {
	h := newTestServer(&fakeStore{})
	rec := doJSON(t, h, http.MethodGet, "/api/v1/config", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var resp struct {
		Issuer   string `json:"issuer"`
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Issuer != "https://auth.example.com" || resp.ClientID != "client-1" {
		t.Fatalf("config = %+v", resp)
	}
}

// The three older keys keep their order (alphabetical, as the former map
// encoded them) and string type; email_enabled and admin_token_enabled
// (ADMIN_TOKEN set, the panel's token form) are appended.
func TestPublicConfigReportsEmailEnabled(t *testing.T) {
	for _, on := range []bool{true, false} {
		cfg := testConfig()
		cfg.EmailEnabled = on
		h := New(cfg, &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		rec := doJSON(t, h, http.MethodGet, "/api/v1/config", nil, nil)
		want := `{"app_client_id":"","client_id":"client-1","issuer":"https://auth.example.com","email_enabled":` +
			strconv.FormatBool(on) + `,"admin_token_enabled":true}` + "\n"
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Fatalf("EmailEnabled=%v: %d %q, want %q", on, rec.Code, rec.Body.String(), want)
		}
	}
}

// admin_token_enabled says whether ADMIN_TOKEN is set, never its value.
func TestPublicConfigReportsAdminToken(t *testing.T) {
	for _, token := range []string{"", "test-admin-token"} {
		cfg := testConfig()
		cfg.AdminToken = token
		cfg.ZitadelIssuer = "https://auth.example.com" // an authentication source without the token
		h := New(cfg, &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		rec := doJSON(t, h, http.MethodGet, "/api/v1/config", nil, nil)
		var resp map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil {
			t.Fatalf("token set %v: %d %q", token != "", rec.Code, rec.Body.String())
		}
		if resp["admin_token_enabled"] != (token != "") {
			t.Fatalf("token set %v: admin_token_enabled = %v", token != "", resp["admin_token_enabled"])
		}
		if token != "" && strings.Contains(rec.Body.String(), token) {
			t.Fatalf("the config carries the token: %q", rec.Body.String())
		}
	}
}

// --- requireUser / requireAdmin tiers ---

func TestRequireUserTiers(t *testing.T) {
	h, iss := newZitadelTestServer(t, &fakeStore{})

	// No token → 401.
	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", rec.Code)
	}
	// Garbage token → 401.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/streams", nil,
		map[string]string{"Authorization": "Bearer not-a-jwt"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("garbage token: status = %d, want 401", rec.Code)
	}
	// Expired JWT → 401.
	expired := iss.Mint(t, authtest.TokenOpts{
		IssuedAt: time.Now().Add(-2 * time.Hour), Expires: time.Now().Add(-time.Hour)})
	rec = doJSON(t, h, http.MethodGet, "/api/v1/streams", nil,
		map[string]string{"Authorization": "Bearer " + expired})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired token: status = %d, want 401", rec.Code)
	}
	// Valid JWT without any role → 200 (any user may view).
	rec = doJSON(t, h, http.MethodGet, "/api/v1/streams", nil,
		map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{})})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid user token: status = %d, body %q", rec.Code, rec.Body.String())
	}
	// Static admin token satisfies requireUser too (admin implies user).
	rec = doJSON(t, h, http.MethodGet, "/api/v1/streams", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("static admin token: status = %d, want 200", rec.Code)
	}
}

func TestRequireAdminTiers(t *testing.T) {
	h, iss := newZitadelTestServer(t, &fakeStore{})

	// Valid JWT without the admin role → 403.
	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil,
		map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Roles: []string{"viewer"}})})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin JWT: status = %d, want 403", rec.Code)
	}
	// Valid JWT with the admin role → 200.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil,
		map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Roles: []string{"admin"}})})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin JWT: status = %d, body %q", rec.Code, rec.Body.String())
	}
	// Static admin token fallback → 200.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("static token: status = %d, want 200", rec.Code)
	}
	// Invalid JWT → 401.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil,
		map[string]string{"Authorization": "Bearer bogus"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bogus token: status = %d, want 401", rec.Code)
	}
}

// --- GET /api/v1/streams (viewer list) ---

func TestViewerStreams(t *testing.T) {
	seen := time.Date(2026, 7, 20, 10, 0, 0, 0, time.UTC)
	fs := &fakeStore{
		streams: []store.StreamWithDevice{
			{
				Stream: store.Stream{ID: "id1", Name: "Desk 1", Path: "s-online", PublishUser: "s-online", PublishPass: "secret1"},
				Device: &store.Device{ID: "d1", Name: "Pixel 8", LastSeenAt: &seen},
			},
			{
				Stream: store.Stream{ID: "id2", Name: "Desk 2", Path: "s-offline", PublishUser: "s-offline", PublishPass: "secret2"},
			},
		},
	}

	// Fake MediaMTX API: s-online ready, s-offline missing.
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v3/paths/list" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"itemCount":1,"pageCount":1,"items":[{"name":"s-online","ready":true}]}`))
	}))
	defer mtx.Close()

	cfg := testConfig()
	cfg.MediaMTXAPIURL = mtx.URL
	h := New(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Streams []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Path   string `json:"path"`
			Online bool   `json:"online"`
			Device *struct {
				Name       string  `json:"name"`
				LastSeenAt *string `json:"last_seen_at"`
			} `json:"device"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Streams) != 2 {
		t.Fatalf("streams = %d, want 2", len(resp.Streams))
	}
	if !resp.Streams[0].Online || resp.Streams[1].Online {
		t.Fatalf("online flags = %v/%v, want true/false", resp.Streams[0].Online, resp.Streams[1].Online)
	}
	if resp.Streams[0].Device == nil || resp.Streams[0].Device.Name != "Pixel 8" || resp.Streams[0].Device.LastSeenAt == nil {
		t.Fatalf("device = %+v", resp.Streams[0].Device)
	}
	if resp.Streams[1].Device != nil {
		t.Fatalf("stream without device must have device=null")
	}
	// Never leak publish credentials to viewers.
	for _, needle := range []string{"secret1", "secret2", "publish_password", "publish_username", "rtsp_url"} {
		if bodyContains(rec, needle) {
			t.Fatalf("viewer list leaks %q: %s", needle, rec.Body.String())
		}
	}
}

func TestViewerStreamsMediaMTXDown(t *testing.T) {
	fs := &fakeStore{
		streams: []store.StreamWithDevice{
			{Stream: store.Stream{ID: "id1", Name: "Desk 1", Path: "s-abc123"}},
		},
	}
	h := newTestServer(fs) // MediaMTX API URL unreachable in testConfig

	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("MediaMTX down must not fail the endpoint: status = %d", rec.Code)
	}
	if bodyContains(rec, `"online":true`) {
		t.Fatalf("all streams must be offline when MediaMTX is down: %s", rec.Body.String())
	}
}

func bodyContains(rec *httptest.ResponseRecorder, s string) bool {
	return strings.Contains(rec.Body.String(), s)
}

// --- POST /api/v1/streams/{id}/playback ---

func TestPlayback(t *testing.T) {
	fs := &fakeStore{
		streamByPath: map[string]store.Stream{
			"s-abc123": {ID: "11111111-1111-1111-1111-111111111111", Name: "Desk 1", Path: "s-abc123"},
		},
	}
	h := newTestServer(fs)

	rec := doJSON(t, h, http.MethodPost, "/api/v1/streams/11111111-1111-1111-1111-111111111111/playback", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		WHEPURL   string `json:"whep_url"`
		Username  string `json:"username"`
		Password  string `json:"password"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.WHEPURL != "http://localhost:8889/s-abc123/whep" {
		t.Fatalf("whep_url = %q", resp.WHEPURL)
	}
	if resp.Username != "web" {
		t.Fatalf("username = %q, want web", resp.Username)
	}
	if !auth.VerifyPlaybackToken("test-playback-secret", "s-abc123", auth.PlaybackScopeAll, resp.Password, time.Now()) {
		t.Fatalf("issued token does not verify: %q", resp.Password)
	}
	exp, err := time.Parse(time.RFC3339, resp.ExpiresAt)
	if err != nil {
		t.Fatalf("expires_at %q: %v", resp.ExpiresAt, err)
	}
	if d := time.Until(exp); d < 4*time.Minute || d > 6*time.Minute {
		t.Fatalf("expires_at %v not ~5 min away", exp)
	}

	// Unknown stream id → 404.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/streams/22222222-2222-2222-2222-222222222222/playback", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id: status = %d, want 404", rec.Code)
	}
	// No auth → 401.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/streams/11111111-1111-1111-1111-111111111111/playback", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: status = %d, want 401", rec.Code)
	}
}

// --- MediaMTX hook: read with playback tokens ---

func TestMediaMTXAuthReadPlaybackToken(t *testing.T) {
	h := newTestServer(&fakeStore{})
	secret := "test-playback-secret"

	valid := auth.SignPlaybackToken(secret, "s-abc123", auth.PlaybackScopeAll, time.Now().Add(5*time.Minute))
	// A "live"-scoped token — the kind issued to anonymous public-view
	// visitors — must also be accepted for live playback: it is the whole
	// point of a public link. Only the recordings proxy (stage5_test.go)
	// draws the line at "live" vs "all".
	liveScoped := auth.SignPlaybackToken(secret, "s-abc123", auth.PlaybackScopeLive, time.Now().Add(5*time.Minute))
	expired := auth.SignPlaybackToken(secret, "s-abc123", auth.PlaybackScopeAll, time.Now().Add(-time.Minute))
	wrongSecret := auth.SignPlaybackToken("other", "s-abc123", auth.PlaybackScopeAll, time.Now().Add(5*time.Minute))

	cases := []struct {
		name       string
		body       map[string]string
		wantStatus int
	}{
		{"web valid all-scope token (webrtc/whep)", map[string]string{"action": "read", "path": "s-abc123", "user": "web", "password": valid, "protocol": "webrtc"}, 200},
		{"web valid all-scope token (rtsp)", map[string]string{"action": "read", "path": "s-abc123", "user": "web", "password": valid, "protocol": "rtsp"}, 200},
		{"web valid live-scope token (public link)", map[string]string{"action": "read", "path": "s-abc123", "user": "web", "password": liveScoped, "protocol": "webrtc"}, 200},
		{"web expired token", map[string]string{"action": "read", "path": "s-abc123", "user": "web", "password": expired, "protocol": "webrtc"}, 401},
		{"web token for other path", map[string]string{"action": "read", "path": "s-other", "user": "web", "password": valid, "protocol": "webrtc"}, 401},
		{"web wrong secret", map[string]string{"action": "read", "path": "s-abc123", "user": "web", "password": wrongSecret, "protocol": "webrtc"}, 401},
		{"wrong user with valid token", map[string]string{"action": "read", "path": "s-abc123", "user": "notweb", "password": valid, "protocol": "webrtc"}, 401},
		{"token not valid for publish", map[string]string{"action": "publish", "path": "s-abc123", "user": "web", "password": valid, "protocol": "rtsp"}, 401},
		{"former static viewer refused", map[string]string{"action": "read", "path": "s-abc123", "user": "viewer", "password": "viewer-secret", "protocol": "webrtc"}, 401},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth", tc.body, nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
		})
	}
}

func TestPublicConfigAppClientID(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	get := func(t *testing.T, h http.Handler) map[string]any {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, "/api/v1/config", nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var resp map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return resp
	}

	t.Run("set", func(t *testing.T) {
		cfg := testConfig()
		cfg.ZitadelAppClientID = "app-1"
		resp := get(t, New(cfg, &fakeStore{}, nil, nil, logger))
		want := map[string]any{
			"issuer":              "https://auth.example.com",
			"client_id":           "client-1",
			"app_client_id":       "app-1",
			"email_enabled":       true,
			"admin_token_enabled": true,
		}
		if len(resp) != len(want) {
			t.Fatalf("config = %v, want %v", resp, want)
		}
		for k, v := range want {
			if resp[k] != v {
				t.Fatalf("config = %v, want %v", resp, want)
			}
		}
	})
	t.Run("unset", func(t *testing.T) {
		resp := get(t, New(testConfig(), &fakeStore{}, nil, nil, logger))
		v, ok := resp["app_client_id"]
		if !ok {
			t.Fatalf("config = %v, want key app_client_id", resp)
		}
		if v != "" {
			t.Fatalf("app_client_id = %#v, want \"\"", v)
		}
	})
	t.Run("no issuer", func(t *testing.T) {
		cfg := testConfig()
		cfg.ZitadelAppClientID = "app-1"
		cfg.ZitadelIssuer = ""
		resp := get(t, New(cfg, &fakeStore{}, nil, nil, logger))
		if v, ok := resp["app_client_id"]; !ok || v != "" {
			t.Fatalf("app_client_id = %#v (present %v), want \"\"", v, ok)
		}
	})
}

func TestBearerIDTokenRejected(t *testing.T) {
	h, iss := newZitadelTestServer(t, &fakeStore{})
	cases := []struct {
		name string
		kind authtest.Kind
		want int
	}{
		{"ID token", authtest.IDToken, http.StatusUnauthorized},
		{"access token", authtest.AccessToken, http.StatusOK},
		{"neither kind", authtest.Bare, http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil,
				map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Kind: tc.kind})})
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if tc.want == http.StatusUnauthorized && errCode(t, rec) != "invalid_token" {
				t.Fatalf("error = %q, want invalid_token", errCode(t, rec))
			}
		})
	}
}

// claimValues returns every string and number in the payload of the JWT raw.
func claimValues(t *testing.T, raw string) []string {
	t.Helper()
	payload, err := base64.RawURLEncoding.DecodeString(strings.Split(raw, ".")[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var claims any
	if err := dec.Decode(&claims); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, e := range v {
				walk(e)
			}
		case []any:
			for _, e := range v {
				walk(e)
			}
		case string:
			out = append(out, v)
		case json.Number:
			out = append(out, v.String())
		}
	}
	walk(claims)
	return out
}

// With the panel, app and project audiences configured as in production, an
// ID token of either client is refused on user, viewer, playback and admin
// routes; the log line names the reason, and neither it nor the response
// carries the token or a claim value.
func TestBearerTokenKindPerClient(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = "panel-1"
	cfg.ZitadelProjectID = "project-1"
	cfg.ZitadelAppClientID = "app-1"
	v, err := auth.NewVerifier(context.Background(), cfg.ZitadelIssuer, cfg.ZitadelClientID, cfg.ZitadelProjectID, cfg.ZitadelAppClientID)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	const streamID = "11111111-1111-1111-1111-111111111111"
	fs := &fakeStore{streamByPath: map[string]store.Stream{
		"s-abc123": {ID: streamID, Name: "Desk 1", Path: "s-abc123"},
	}}
	logs := &recordHandler{}
	h := New(cfg, fs, v, nil, slog.New(logs))

	routes := []struct{ method, path string }{
		{http.MethodGet, "/api/v1/me"},
		{http.MethodGet, "/api/v1/streams"},
		{http.MethodPost, "/api/v1/streams/" + streamID + "/playback"},
		{http.MethodGet, "/api/v1/admin/streams"},
	}
	tokens := []struct {
		name   string
		opts   authtest.TokenOpts
		reason string // "" = accepted
	}{
		{"panel access token", authtest.TokenOpts{Audience: []string{"panel-1"}, ClientID: "panel-1"}, ""},
		{"app access token", authtest.TokenOpts{Audience: []string{"app-1"}, ClientID: "app-1"}, ""},
		{"panel ID token", authtest.TokenOpts{Kind: authtest.IDToken, Audience: []string{"panel-1"}}, "at_hash present"},
		{"app ID token", authtest.TokenOpts{Kind: authtest.IDToken, Audience: []string{"app-1"}}, "at_hash present"},
		{"neither kind", authtest.TokenOpts{Kind: authtest.Bare, Audience: []string{"app-1"}}, "jti missing"},
	}
	for _, tok := range tokens {
		tok.opts.Subject = "user-7f3a"
		// Admin routes answer 200 when the token is accepted.
		tok.opts.Roles, tok.opts.RolesProject = []string{"admin"}, "project-1"
		raw := iss.Mint(t, tok.opts)
		for _, rt := range routes {
			t.Run(tok.name+" "+rt.method+" "+rt.path, func(t *testing.T) {
				logs.take()
				rec := doJSON(t, h, rt.method, rt.path, nil, map[string]string{"Authorization": "Bearer " + raw})
				if tok.reason == "" {
					if rec.Code != http.StatusOK {
						t.Fatalf("status = %d, body %s, want 200", rec.Code, rec.Body)
					}
					return
				}
				if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_token" {
					t.Fatalf("status = %d, body %s, want 401 invalid_token", rec.Code, rec.Body)
				}
				var rejected []string
				checked := []string{rec.Body.String()}
				for _, l := range logs.take() {
					if strings.HasPrefix(l, "WARN jwt rejected") {
						rejected = append(rejected, l)
					}
					if strings.HasPrefix(l, "WARN jwt rejected") || strings.HasPrefix(l, "INFO http ") {
						checked = append(checked, l)
					}
				}
				want := "WARN jwt rejected err=token is not an access token: " + tok.reason + " remote=192.0.2.1"
				if len(rejected) != 1 || rejected[0] != want {
					t.Fatalf("log = %q, want [%q]", rejected, want)
				}
				for _, text := range checked {
					if strings.Contains(text, raw) {
						t.Fatalf("%q carries the token", text)
					}
					for _, value := range claimValues(t, raw) {
						if value != "" && strings.Contains(text, value) {
							t.Fatalf("%q carries the claim value %q", text, value)
						}
					}
				}
			})
		}
	}
}

// Without ZITADEL_ISSUER there is no verifier: every JWT is refused and the
// static ADMIN_TOKEN still works.
func TestBearerWithoutIssuer(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = ""
	h := New(cfg, &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, tc := range []struct {
		name  string
		token string
		want  int
	}{
		{"access token", iss.Mint(t, authtest.TokenOpts{}), http.StatusUnauthorized},
		{"ID token", iss.Mint(t, authtest.TokenOpts{Kind: authtest.IDToken}), http.StatusUnauthorized},
		{"static admin token", "test-admin-token", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, map[string]string{"Authorization": "Bearer " + tc.token})
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}
