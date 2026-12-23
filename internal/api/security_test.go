package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func TestAppInfoAndDownload(t *testing.T) {
	dir := t.TempDir()
	apk := dir + "/app.apk"
	if err := os.WriteFile(apk, []byte("PK\x03\x04dummy-apk-bytes"), 0o644); err != nil {
		t.Fatalf("write apk: %v", err)
	}
	cfg := testConfig()
	cfg.APKPath = apk
	cfg.AppVersion = "1.2.3"
	h := New(cfg, &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Info: available with the version.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/app", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("app info code = %d", rec.Code)
	}
	if !bodyContains(rec, `"available":true`) || !bodyContains(rec, `"version":"1.2.3"`) {
		t.Fatalf("app info = %s", rec.Body.String())
	}
	// The in-app updater contract: a versionCode (0 here, the dummy APK has no
	// manifest) and the sha256 of the served bytes.
	var info struct {
		Available   bool   `json:"available"`
		VersionCode int    `json:"version_code"`
		SizeBytes   int64  `json:"size_bytes"`
		SHA256      string `json:"sha256"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("app info json: %v", err)
	}
	if info.VersionCode != 0 {
		t.Fatalf("version_code = %d, want 0 for an APK without a manifest", info.VersionCode)
	}
	if want := sha256.Sum256([]byte("PK\x03\x04dummy-apk-bytes")); info.SHA256 != hex.EncodeToString(want[:]) {
		t.Fatalf("sha256 = %q, want %q", info.SHA256, hex.EncodeToString(want[:]))
	}
	if info.SizeBytes != int64(len("PK\x03\x04dummy-apk-bytes")) {
		t.Fatalf("size_bytes = %d", info.SizeBytes)
	}

	// Download: serves the bytes as an attachment.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/app/download", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("download code = %d", rec.Code)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="rdeststream-1.2.3.apk"` {
		t.Fatalf("content-disposition = %q", cd)
	}
	if !bodyContains(rec, "dummy-apk-bytes") {
		t.Fatal("download did not return the apk bytes")
	}

	// When no APK is configured, info reports unavailable and download 404s.
	h2 := newTestServer(&fakeStore{})
	rec = httptest.NewRecorder()
	h2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/app", nil))
	if !bodyContains(rec, `"available":false`) {
		t.Fatalf("app info without apk = %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h2.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/app/download", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("download without apk code = %d, want 404", rec.Code)
	}
}

func TestStreamsStatsBatchReturnsEntryPerStream(t *testing.T) {
	fs := &fakeStore{
		streams: []store.StreamWithDevice{
			{Stream: store.Stream{ID: "id1", Name: "A", Path: "s-aaa"}},
			{Stream: store.Stream{ID: "id2", Name: "B", Path: "s-bbb"}},
		},
	}
	// MediaMTX knows neither path: both entries are present and offline.
	_, mtx := newFakeLivenessMTX(t, `{"itemCount":0,"pageCount":1,"items":[]}`,
		`{"itemCount":0,"pageCount":1,"items":[]}`)
	cfg := testConfig()
	cfg.MediaMTXAPIURL = mtx.URL
	h := New(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams/stats", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("batch stats status = %d, body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Stats map[string]struct {
			Online bool `json:"online"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// One entry per visible stream, offline when MediaMTX does not know it.
	if len(resp.Stats) != 2 || resp.Stats["id1"].Online || resp.Stats["id2"].Online {
		t.Fatalf("stats = %+v", resp.Stats)
	}
}

func TestGlobalRateLimitReturns429(t *testing.T) {
	cfg := testConfig()
	cfg.RateLimitPerMin = 2
	h := New(cfg, &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	call := func() int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
		req.RemoteAddr = "203.0.113.9:4444"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if call() != http.StatusOK || call() != http.StatusOK {
		t.Fatal("first two requests should pass")
	}
	if code := call(); code != http.StatusTooManyRequests {
		t.Fatalf("third request code = %d, want 429", code)
	}

	// A different IP has its own budget.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
	req.RemoteAddr = "203.0.113.10:4444"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("other IP code = %d, want 200", rec.Code)
	}

	// The health check is exempt even when the caller is throttled.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/healthz", nil)
	req.RemoteAddr = "203.0.113.9:4444"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz code = %d, want 200 (exempt)", rec.Code)
	}
}

func TestAdminListStreamsOmitsCredentials(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	st := store.Stream{ID: id, Name: "Desk 1", Path: "s-abc123", PublishUser: "s-abc123", PublishPass: "topsecret24charspassword"}
	fs := &fakeStore{
		streams:      []store.StreamWithDevice{{Stream: st}},
		streamByPath: map[string]store.Stream{st.Path: st},
	}
	h := newTestServer(fs)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d", rec.Code)
	}
	for _, needle := range []string{"topsecret24charspassword", "publish_password", "rtsp_url", "whip_url"} {
		if bodyContains(rec, needle) {
			t.Fatalf("admin list leaks %q: %s", needle, rec.Body.String())
		}
	}

	// The dedicated credentials endpoint DOES return the secret.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/streams/"+id+"/credentials", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("credentials status = %d, body %q", rec.Code, rec.Body.String())
	}
	if !bodyContains(rec, "topsecret24charspassword") {
		t.Fatalf("credentials endpoint should return the publish password: %s", rec.Body.String())
	}
}

func TestPinGuardBlocksAfterMaxFails(t *testing.T) {
	g := newPinGuard(3, time.Minute)
	const pin = "123456"
	for i := 0; i < 3; i++ {
		if g.blocked(pin) {
			t.Fatalf("blocked too early at attempt %d", i)
		}
		g.recordFail(pin)
	}
	if !g.blocked(pin) {
		t.Fatal("pin should be blocked after 3 fails")
	}
	if g.blocked("654321") {
		t.Fatal("an unrelated pin must not be blocked")
	}
}

func TestPinGuardExpires(t *testing.T) {
	g := newPinGuard(1, time.Minute)
	const pin = "000000"
	g.recordFail(pin)
	if !g.blocked(pin) {
		t.Fatal("should be blocked")
	}
	// Force the first-seen timestamp into the past so the TTL has elapsed.
	g.mu.Lock()
	g.firstAt[pin] = time.Now().Add(-2 * time.Minute)
	g.mu.Unlock()
	if g.blocked(pin) {
		t.Fatal("counter should have expired and unblocked the pin")
	}
}
