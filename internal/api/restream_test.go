package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// Restream test keys: 24 alphanumerics, the shape auth.NewRestreamKey makes.
const (
	testRestreamKey   = "AbCdEfGhIjKlMnOpQrStUvWx" // streamA (s-aaa111)
	testRestreamKeyNT = "ZyXwVuTsRqPoNmLkJiHgFeDc" // streamNT (s-ccc333)
)

// restreamFixture is teamsFixture with restream enabled on streamA
// and streamNT; streamB (s-bbb222) stays disabled.
func restreamFixture() *fakeStore {
	fs := teamsFixture()
	fs.restreamKeys = map[string]string{streamA: testRestreamKey, streamNT: testRestreamKeyNT}
	return fs
}

func TestMediaMTXAuthRestreamKey(t *testing.T) {
	h := newTestServer(restreamFixture())

	cases := []struct {
		name       string
		body       map[string]string
		wantStatus int
	}{
		{"rtsp read with key (VLC)", map[string]string{"action": "read", "path": "s-aaa111", "user": "restream", "password": testRestreamKey, "protocol": "rtsp"}, 200},
		{"whep read with key (basic auth)", map[string]string{"action": "read", "path": "s-aaa111", "user": "restream", "password": testRestreamKey, "protocol": "webrtc"}, 200},
		{"srt read with key", map[string]string{"action": "read", "path": "s-aaa111", "user": "restream", "password": testRestreamKey, "protocol": "srt"}, 200},
		{"rtmp read with key", map[string]string{"action": "read", "path": "s-aaa111", "user": "restream", "password": testRestreamKey, "protocol": "rtmp"}, 200},
		{"wrong key", map[string]string{"action": "read", "path": "s-aaa111", "user": "restream", "password": "AbCdEfGhIjKlMnOpQrStUvWy", "protocol": "rtsp"}, 401},
		{"key of another stream", map[string]string{"action": "read", "path": "s-ccc333", "user": "restream", "password": testRestreamKey, "protocol": "rtsp"}, 401},
		{"disabled stream, empty password", map[string]string{"action": "read", "path": "s-bbb222", "user": "restream", "password": "", "protocol": "rtsp"}, 401},
		{"disabled stream, some key", map[string]string{"action": "read", "path": "s-bbb222", "user": "restream", "password": testRestreamKey, "protocol": "rtsp"}, 401},
		{"unknown path", map[string]string{"action": "read", "path": "s-ffffff", "user": "restream", "password": testRestreamKey, "protocol": "rtsp"}, 401},
		{"web user with key", map[string]string{"action": "read", "path": "s-aaa111", "user": "web", "password": testRestreamKey, "protocol": "webrtc"}, 401},
		{"embed user with key", map[string]string{"action": "read", "path": "s-aaa111", "user": "embed", "password": testRestreamKey, "protocol": "webrtc"}, 401},
		{"static read user with key", map[string]string{"action": "read", "path": "s-aaa111", "user": "viewer", "password": testRestreamKey, "protocol": "rtsp"}, 401},
		{"empty user with key", map[string]string{"action": "read", "path": "s-aaa111", "user": "", "password": testRestreamKey, "protocol": "rtsp"}, 401},
		{"publish with restream key", map[string]string{"action": "publish", "path": "s-aaa111", "user": "restream", "password": testRestreamKey, "protocol": "rtsp"}, 401},
		{"former static viewer refused", map[string]string{"action": "read", "path": "s-aaa111", "user": "viewer", "password": "viewer-secret", "protocol": "rtsp"}, 401},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth", tc.body, nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantStatus == 200 && rec.Body.Len() != 0 {
				t.Fatalf("allow response must have empty body, got %q", rec.Body.String())
			}
		})
	}
}

// An embed-page token is signed with a secret derived from the stream's
// current restream key, so disabling or rotating the key invalidates it at
// the next connection attempt.
func TestMediaMTXAuthRestreamKeyBoundToken(t *testing.T) {
	fs := restreamFixture()
	h := newTestServer(fs)
	secret := "test-playback-secret"
	exp := time.Now().Add(5 * time.Minute)
	const path = "s-aaa111"

	embedTok := auth.SignPlaybackToken(auth.RestreamPlaybackSecret(secret, testRestreamKey), path, auth.PlaybackScopeLive, exp)
	baseTok := auth.SignPlaybackToken(secret, path, auth.PlaybackScopeLive, exp)

	check := func(t *testing.T, name, action, password string, want int) {
		t.Helper()
		user := "embed"
		if password == baseTok {
			user = "web"
		}
		body := map[string]string{"action": action, "path": path, "user": user, "password": password, "protocol": "webrtc"}
		rec := doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth", body, nil)
		if rec.Code != want {
			t.Fatalf("%s: status = %d, want %d", name, rec.Code, want)
		}
	}

	check(t, "embed token, current key", "read", embedTok, 200)
	check(t, "embed token on publish", "publish", embedTok, 401)
	check(t, "base-secret token", "read", baseTok, 200)

	const rotated = "QwErTyUiOpAsDfGhJkLzXcVb"
	if _, ok, _ := fs.SetRestreamKey(context.Background(), streamA, rotated); !ok {
		t.Fatal("SetRestreamKey: stream not found")
	}
	check(t, "embed token after rotation", "read", embedTok, 401)
	rotatedTok := auth.SignPlaybackToken(auth.RestreamPlaybackSecret(secret, rotated), path, auth.PlaybackScopeLive, exp)
	check(t, "embed token for rotated key", "read", rotatedTok, 200)

	if _, ok, _ := fs.SetRestreamKey(context.Background(), streamA, ""); !ok {
		t.Fatal("SetRestreamKey: stream not found")
	}
	check(t, "rotated-key token after disable", "read", rotatedTok, 401)
	emptyKeyTok := auth.SignPlaybackToken(auth.RestreamPlaybackSecret(secret, ""), path, auth.PlaybackScopeLive, exp)
	check(t, "token derived from empty key", "read", emptyKeyTok, 401)
	check(t, "base-secret token after disable", "read", baseTok, 200)
}

// restreamResp mirrors restreamBody for decoding in tests.
type restreamResp struct {
	Enabled  bool   `json:"enabled"`
	Path     string `json:"path"`
	Username string `json:"username"`
	Key      string `json:"key"`
	RTSPURL  string `json:"rtsp_url"`
	RTSPSURL string `json:"rtsps_url"`
	WHEPURL  string `json:"whep_url"`
	SRTURL   string `json:"srt_url"`
	RTMPURL  string `json:"rtmp_url"`
}

var restreamKeyRe = regexp.MustCompile(`^[A-Za-z0-9]{24}$`)

func decodeRestream(t *testing.T, rec *httptest.ResponseRecorder) restreamResp {
	t.Helper()
	var r restreamResp
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatalf("unmarshal restream body %q: %v", rec.Body.String(), err)
	}
	return r
}

// wantRestream is the full enabled body for streamA under testConfig
// (PUBLIC_RTSP_TLS off; RTMP/SRT ports unset, so the 1935/8890 defaults).
func wantRestream(key string) restreamResp {
	return restreamResp{
		Enabled:  true,
		Path:     "s-aaa111",
		Username: "restream",
		Key:      key,
		RTSPURL:  "rtsp://restream:" + key + "@stream.example.com:8554/s-aaa111",
		RTSPSURL: "",
		WHEPURL:  "http://localhost:8889/s-aaa111/whep",
		SRTURL:   "srt://stream.example.com:8890?streamid=read:s-aaa111:restream:" + key,
		RTMPURL:  "rtmp://stream.example.com:1935/s-aaa111?user=restream&pass=" + key,
	}
}

func TestAdminRestreamLifecycle(t *testing.T) {
	fs := teamsFixture() // streamA starts disabled
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}
	url := "/api/v1/admin/streams/" + streamA + "/restream"

	// Disabled: only enabled + path carry values.
	rec := doJSON(t, h, http.MethodGet, url, nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("get disabled: %d %q", rec.Code, rec.Body.String())
	}
	if got := decodeRestream(t, rec); got != (restreamResp{Enabled: false, Path: "s-aaa111"}) {
		t.Fatalf("disabled body = %+v", got)
	}

	// Enable generates a 24-char alphanumeric key and audits.
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"enabled": true}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %q", rec.Code, rec.Body.String())
	}
	on := decodeRestream(t, rec)
	if !restreamKeyRe.MatchString(on.Key) {
		t.Fatalf("enable key = %q, want 24 alphanumerics", on.Key)
	}
	if on != wantRestream(on.Key) {
		t.Fatalf("enabled body = %+v, want %+v", on, wantRestream(on.Key))
	}
	if fs.restreamKeys[streamA] != on.Key {
		t.Fatalf("stored key = %q, want %q", fs.restreamKeys[streamA], on.Key)
	}
	e := fs.lastAudit(t)
	if e.Action != "stream.restream.enable" || e.Target != streamA || e.ActorSub != "static-admin" || len(e.Details) != 0 {
		t.Fatalf("enable audit = %+v", e)
	}
	audits := len(fs.auditLog)

	// Enabling again: same key, no audit.
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"enabled": true}, adm)
	if rec.Code != http.StatusOK || decodeRestream(t, rec).Key != on.Key {
		t.Fatalf("re-enable: %d %q", rec.Code, rec.Body.String())
	}
	// GET returns the same key; reads are never audited.
	rec = doJSON(t, h, http.MethodGet, url, nil, adm)
	if rec.Code != http.StatusOK || decodeRestream(t, rec) != wantRestream(on.Key) {
		t.Fatalf("get enabled: %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != audits {
		t.Fatalf("idempotent enable / GET audited: %d new entries", len(fs.auditLog)-audits)
	}

	// Rotate: a new key, audited.
	rec = doJSON(t, h, http.MethodPost, url+"/rotate", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate: %d %q", rec.Code, rec.Body.String())
	}
	rot := decodeRestream(t, rec)
	if rot.Key == on.Key || !restreamKeyRe.MatchString(rot.Key) || rot != wantRestream(rot.Key) {
		t.Fatalf("rotated body = %+v (old key %q)", rot, on.Key)
	}
	if fs.restreamKeys[streamA] != rot.Key {
		t.Fatalf("stored key after rotate = %q", fs.restreamKeys[streamA])
	}
	if e := fs.lastAudit(t); e.Action != "stream.restream.rotate" || e.Target != streamA || len(e.Details) != 0 {
		t.Fatalf("rotate audit = %+v", e)
	}

	// Disable clears the key, audited.
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"enabled": false}, adm)
	if rec.Code != http.StatusOK || decodeRestream(t, rec) != (restreamResp{Enabled: false, Path: "s-aaa111"}) {
		t.Fatalf("disable: %d %q", rec.Code, rec.Body.String())
	}
	if fs.restreamKeys[streamA] != "" {
		t.Fatalf("stored key after disable = %q, want empty", fs.restreamKeys[streamA])
	}
	if e := fs.lastAudit(t); e.Action != "stream.restream.disable" || e.Target != streamA || len(e.Details) != 0 {
		t.Fatalf("disable audit = %+v", e)
	}
	audits = len(fs.auditLog)

	// Disabling again: no audit.
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"enabled": false}, adm)
	if rec.Code != http.StatusOK || decodeRestream(t, rec).Enabled {
		t.Fatalf("re-disable: %d %q", rec.Code, rec.Body.String())
	}
	// Rotate while disabled → 409, no audit.
	rec = doJSON(t, h, http.MethodPost, url+"/rotate", nil, adm)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "restream_disabled" {
		t.Fatalf("rotate disabled: %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != audits {
		t.Fatalf("idempotent disable / 409 audited: %d new entries", len(fs.auditLog)-audits)
	}
}

func TestAdminRestreamRTSPS(t *testing.T) {
	cfg := testConfig()
	cfg.PublicRTSPTLS = true
	h := New(cfg, restreamFixture(), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/streams/"+streamA+"/restream", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("get: %d %q", rec.Code, rec.Body.String())
	}
	got := decodeRestream(t, rec)
	if want := "rtsps://restream:" + testRestreamKey + "@stream.example.com:8322/s-aaa111"; got.RTSPSURL != want {
		t.Fatalf("rtsps_url = %q, want %q", got.RTSPSURL, want)
	}
}

// getRestreamWithIngest is the admin GET of streamA's enabled restream body
// on an instance with the given PUBLIC_RTMP_ENABLED / PUBLIC_SRT_ENABLED.
func getRestreamWithIngest(t *testing.T, rtmp, srt bool) restreamResp {
	t.Helper()
	cfg := testConfig()
	cfg.PublicRTMPEnabled = rtmp
	cfg.PublicSRTEnabled = srt
	h := New(cfg, restreamFixture(), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/streams/"+streamA+"/restream", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("get: %d %q", rec.Code, rec.Body.String())
	}
	return decodeRestream(t, rec)
}

func TestRestreamBodyRTMPAndSRTURLsAreEmptyWhenDisabled(t *testing.T) {
	got := getRestreamWithIngest(t, false, false)
	if got.RTMPURL != "" || got.SRTURL != "" {
		t.Fatalf("rtmp_url = %q, srt_url = %q; want both empty", got.RTMPURL, got.SRTURL)
	}
}

func TestRestreamBodyRTMPURLPresentWhenEnabled(t *testing.T) {
	got := getRestreamWithIngest(t, true, false)
	if want := wantRestream(testRestreamKey).RTMPURL; got.RTMPURL != want {
		t.Fatalf("rtmp_url = %q, want %q", got.RTMPURL, want)
	}
	if got.SRTURL != "" {
		t.Fatalf("srt_url = %q with SRT disabled, want empty", got.SRTURL)
	}
}

func TestRestreamBodySRTURLPresentWhenEnabled(t *testing.T) {
	got := getRestreamWithIngest(t, false, true)
	if want := wantRestream(testRestreamKey).SRTURL; got.SRTURL != want {
		t.Fatalf("srt_url = %q, want %q", got.SRTURL, want)
	}
	if got.RTMPURL != "" {
		t.Fatalf("rtmp_url = %q with RTMP disabled, want empty", got.RTMPURL)
	}
}

func TestRestreamBodyRTSPURLIsAlwaysPresent(t *testing.T) {
	want := wantRestream(testRestreamKey).RTSPURL
	for _, flags := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		if got := getRestreamWithIngest(t, flags[0], flags[1]); got.RTSPURL != want {
			t.Fatalf("rtmp=%v srt=%v: rtsp_url = %q, want %q", flags[0], flags[1], got.RTSPURL, want)
		}
	}
}

func TestAdminRestreamErrors(t *testing.T) {
	fs := restreamFixture()
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}
	const unknown = "99999999-9999-9999-9999-999999999999"

	for _, c := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/admin/streams/" + unknown + "/restream", nil},
		{http.MethodPut, "/api/v1/admin/streams/" + unknown + "/restream", map[string]any{"enabled": true}},
		{http.MethodPost, "/api/v1/admin/streams/" + unknown + "/restream/rotate", nil},
		{http.MethodGet, "/api/v1/admin/streams/not-a-uuid/restream", nil},
	} {
		rec := doJSON(t, h, c.method, c.path, c.body, adm)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
			t.Fatalf("%s %s: %d %q, want 404 stream_not_found", c.method, c.path, rec.Code, rec.Body.String())
		}
	}

	// Review Focus: malformed / non-boolean / missing "enabled" → 400
	// invalid_json; the key stays, nothing is audited.
	url := "/api/v1/admin/streams/" + streamA + "/restream"
	for name, raw := range map[string]string{
		"not json":        `{`,
		"string enabled":  `{"enabled":"yes"}`,
		"number enabled":  `{"enabled":1}`,
		"null enabled":    `{"enabled":null}`,
		"missing enabled": `{}`,
	} {
		req := httptest.NewRequest(http.MethodPut, url, strings.NewReader(raw))
		req.Header.Set("Authorization", "Bearer test-admin-token")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_json" {
			t.Fatalf("%s: %d %q, want 400 invalid_json", name, rec.Code, rec.Body.String())
		}
	}
	if fs.restreamKeys[streamA] != testRestreamKey {
		t.Fatalf("key changed by a rejected PUT: %q", fs.restreamKeys[streamA])
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("rejected requests audited: %+v", fs.auditLog)
	}
}
