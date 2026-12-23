package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

const (
	appRecComplete  = "eeeeeeee-1111-1111-1111-000000000001"
	appRecUploading = "eeeeeeee-1111-1111-1111-000000000002"
	appRecStranger  = "eeeeeeee-1111-1111-1111-000000000003" // complete, stream B
)

// appRecEnv is a server with a fake MediaMTX playback listing (two segments of
// stream A), an uploads dir and, in stream A, one complete upload (file in
// place), one unfinished upload; stream B has a complete upload of its own.
type appRecEnv struct {
	fs      *fakeStore
	srv     *server
	h       http.Handler
	dir     string
	fixture []byte
	admin   map[string]string
	member  map[string]string
}

func newAppRecEnv(t *testing.T) appRecEnv {
	t.Helper()
	playback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/list" || r.URL.Query().Get("path") != "s-aaa111" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"start": "2026-07-23T09:30:00Z", "duration": 12, "url": "ignored"},
			{"start": "2026-07-23T08:00:00.123456+02:00", "duration": 61.5, "url": "ignored"}
		]`))
	}))
	t.Cleanup(playback.Close)

	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = ""
	cfg.MediaMTXPlaybackURL = playback.URL
	cfg.UploadsDir = t.TempDir()
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	fs := teamsFixture()
	srv, h := newServer(cfg, fs, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	fixture := readTestdata(t, "moov_end.mp4")
	put := func(u store.Upload, withFile bool) {
		fs.putUpload(u)
		if !withFile {
			return
		}
		p := srv.uploadPath(u)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, fixture, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	done := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	put(store.Upload{ID: appRecComplete, StreamID: streamA, DeviceName: "Pixel 8", ClientID: "c1",
		Filename: "RdestStream_20261207_090000.mp4", SizeBytes: 1234, ReceivedBytes: 1234,
		StartTS: time.Date(2026, 7, 23, 8, 0, 0, 0, time.UTC), DurationMs: 600000,
		Status: store.UploadStatusComplete, CompletedAt: &done}, true)
	put(store.Upload{ID: appRecUploading, StreamID: streamA, DeviceName: "Pixel 8", ClientID: "c2",
		Filename: "unfinished.mp4", SizeBytes: 9999, StartTS: time.Date(2026, 7, 23, 7, 0, 0, 0, time.UTC),
		Status: store.UploadStatusUploading}, true)
	put(store.Upload{ID: appRecStranger, StreamID: streamB, DeviceName: "Galaxy", ClientID: "c3",
		Filename: "other.mp4", SizeBytes: 1, StartTS: time.Date(2026, 7, 23, 10, 0, 0, 0, time.UTC),
		DurationMs: 1000, Status: store.UploadStatusComplete, CompletedAt: &done}, true)

	return appRecEnv{
		fs: fs, srv: srv, h: h, dir: cfg.UploadsDir, fixture: fixture,
		admin:  map[string]string{"Authorization": "Bearer test-admin-token"},
		member: map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})},
	}
}

func (e appRecEnv) mediaURL(stream, uid, token string) string {
	return "/api/v1/streams/" + stream + "/uploads/" + uid + "/media?token=" + token
}

func (e appRecEnv) token(path, scope string) string {
	return auth.SignPlaybackToken(e.srv.cfg.PlaybackSecret, path, scope, time.Now().Add(time.Hour))
}

func (e appRecEnv) get(t *testing.T, url string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, e.h, http.MethodGet, url, nil, hdr)
}

type appRecItem struct {
	Source          string  `json:"source"`
	ID              string  `json:"id"`
	DeviceName      string  `json:"device_name"`
	Start           string  `json:"start"`
	DurationSeconds float64 `json:"duration_seconds"`
	Name            *string `json:"name"`
	SizeBytes       *int64  `json:"size_bytes"`
}

func (e appRecEnv) list(t *testing.T, hdr map[string]string) (items []appRecItem, raw []map[string]any) {
	t.Helper()
	rec := e.get(t, "/api/v1/streams/"+streamA+"/recordings", hdr)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	var typed struct {
		Recordings []appRecItem `json:"recordings"`
	}
	var untyped struct {
		Recordings []map[string]any `json:"recordings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &typed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &untyped); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return typed.Recordings, untyped.Recordings
}

func TestRecordingsListMergesAppUploads(t *testing.T) {
	e := newAppRecEnv(t)
	for name, hdr := range map[string]map[string]string{"admin": e.admin, "member": e.member} {
		t.Run(name, func(t *testing.T) {
			items, raw := e.list(t, hdr)
			if len(items) != 3 {
				t.Fatalf("items = %+v", items)
			}
			wantStarts := []string{"2026-07-23T09:30:00Z", "2026-07-23T08:00:00Z", "2026-07-23T06:00:00.123456Z"}
			wantSources := []string{"server", "app", "server"}
			for i := range items {
				if items[i].Start != wantStarts[i] || items[i].Source != wantSources[i] {
					t.Fatalf("items[%d] = %+v, want %s %s", i, items[i], wantSources[i], wantStarts[i])
				}
			}
			app := items[1]
			if app.ID != appRecComplete || app.DeviceName != "Pixel 8" || app.DurationSeconds != 600 ||
				app.SizeBytes == nil || *app.SizeBytes != 1234 || app.Name != nil {
				t.Fatalf("app item = %+v", app)
			}
			for _, i := range []int{0, 2} {
				for _, k := range []string{"id", "device_name"} {
					if _, has := raw[i][k]; has {
						t.Fatalf("server item %d has key %q: %v", i, k, raw[i])
					}
				}
			}
			if _, has := raw[1]["device_name"]; !has {
				t.Fatalf("app item lacks device_name: %v", raw[1])
			}
		})
	}
}

func TestRecordingsListAppUploadWithoutDeviceName(t *testing.T) {
	e := newAppRecEnv(t)
	e.fs.updateUpload(appRecComplete, func(u *store.Upload) { u.DeviceName = "" })
	_, raw := e.list(t, e.admin)
	if v, has := raw[1]["device_name"]; !has || v != "" {
		t.Fatalf("device_name = %v (present %v), want empty string", v, has)
	}
}

func TestUploadMediaServesRange(t *testing.T) {
	e := newAppRecEnv(t)
	tok := e.token("s-aaa111", auth.PlaybackScopeAll)

	rec := e.get(t, e.mediaURL(streamA, appRecComplete, tok), map[string]string{"Range": "bytes=100-199"})
	if rec.Code != http.StatusPartialContent || rec.Header().Get("Content-Type") != "video/mp4" ||
		rec.Header().Get("Content-Range") != "bytes 100-199/"+strconv.Itoa(len(e.fixture)) ||
		!bytes.Equal(rec.Body.Bytes(), e.fixture[100:200]) {
		t.Fatalf("range: %d %v len=%d", rec.Code, rec.Header(), rec.Body.Len())
	}

	rec = e.get(t, e.mediaURL(streamA, appRecComplete, tok), nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Accept-Ranges") != "bytes" ||
		rec.Header().Get("Content-Type") != "video/mp4" || !bytes.Equal(rec.Body.Bytes(), e.fixture) {
		t.Fatalf("full: %d %v len=%d", rec.Code, rec.Header(), rec.Body.Len())
	}

	for name, url := range map[string]string{
		"live token": e.mediaURL(streamA, appRecComplete, e.token("s-aaa111", auth.PlaybackScopeLive)),
		"other path": e.mediaURL(streamA, appRecComplete, e.token("s-bbb222", auth.PlaybackScopeAll)),
		"no token":   e.mediaURL(streamA, appRecComplete, ""),
		"garbage":    e.mediaURL(streamA, appRecComplete, "garbage"),
	} {
		rec := e.get(t, url, nil)
		if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_token" {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}

	for name, uid := range map[string]string{
		"uploading":    appRecUploading,
		"random":       "eeeeeeee-2222-2222-2222-000000000009",
		"not a uuid":   "not-a-uuid",
		"other stream": appRecStranger,
	} {
		rec := e.get(t, e.mediaURL(streamA, uid, tok), nil)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}

	for name, sid := range map[string]string{
		"unknown stream": "44444444-4444-4444-4444-444444444444",
		"not a uuid":     "nope",
	} {
		rec := e.get(t, e.mediaURL(sid, appRecComplete, tok), nil)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}

	// Missing file of a complete row.
	if err := os.Remove(e.srv.uploadPath(store.Upload{ID: appRecComplete, StreamID: streamA, Status: store.UploadStatusComplete})); err != nil {
		t.Fatal(err)
	}
	rec = e.get(t, e.mediaURL(streamA, appRecComplete, tok), nil)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
		t.Fatalf("missing file: %d %s", rec.Code, rec.Body.String())
	}
}

// TestUploadMediaHealsPartFile: a complete row whose file is still .part (its
// complete committed, then failed) is renamed and served.
func TestUploadMediaHealsPartFile(t *testing.T) {
	e := newAppRecEnv(t)
	final := e.srv.uploadFileBase(streamA, appRecComplete)
	if err := os.Rename(final, final+".part"); err != nil {
		t.Fatal(err)
	}
	rec := e.get(t, e.mediaURL(streamA, appRecComplete, e.token("s-aaa111", auth.PlaybackScopeAll)), nil)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), e.fixture) {
		t.Fatalf("media: %d len=%d", rec.Code, rec.Body.Len())
	}
	assertNoFile(t, final+".part")
	if _, err := os.Stat(final); err != nil {
		t.Fatalf("healed file: %v", err)
	}
}

func TestAdminUploadLabel(t *testing.T) {
	e := newAppRecEnv(t)
	url := "/api/v1/admin/streams/" + streamA + "/uploads/" + appRecComplete + "/label"

	rec := doJSON(t, e.h, http.MethodPut, url, map[string]any{"name": "Morning"}, e.admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("set: %d %s", rec.Code, rec.Body.String())
	}
	items, _ := e.list(t, e.admin)
	if items[1].Name == nil || *items[1].Name != "Morning" {
		t.Fatalf("name = %v", items[1].Name)
	}
	a := e.fs.lastAudit(t)
	if a.Action != "recording.label" || a.Target != streamA ||
		a.Details["source"] != "app" || a.Details["upload_id"] != appRecComplete || a.Details["name"] != "Morning" {
		t.Fatalf("audit = %+v", a)
	}

	rec = doJSON(t, e.h, http.MethodPut, url, map[string]any{"name": "  "}, e.admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body.String())
	}
	if items, _ = e.list(t, e.admin); items[1].Name != nil {
		t.Fatalf("name = %v, want null", *items[1].Name)
	}

	rec = doJSON(t, e.h, http.MethodPut, url, map[string]any{"name": "x"}, e.member)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member: %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, e.h, http.MethodPut, "/api/v1/admin/streams/"+streamA+"/uploads/eeeeeeee-2222-2222-2222-000000000009/label",
		map[string]any{"name": "x"}, e.admin)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
		t.Fatalf("unknown uid: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, e.h, http.MethodPut, "/api/v1/admin/streams/"+streamA+"/uploads/"+appRecStranger+"/label",
		map[string]any{"name": "x"}, e.admin)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
		t.Fatalf("other stream's uid: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, e.h, http.MethodPut, "/api/v1/admin/streams/"+streamA+"/uploads/not-a-uuid/label",
		map[string]any{"name": "x"}, e.admin)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
		t.Fatalf("non-uuid uid: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, e.h, http.MethodPut, "/api/v1/admin/streams/44444444-4444-4444-4444-444444444444/uploads/"+appRecComplete+"/label",
		map[string]any{"name": "x"}, e.admin)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("unknown stream: %d %s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodPut, url, bytes.NewReader([]byte("{")))
	req.Header.Set("Authorization", "Bearer test-admin-token")
	bad := httptest.NewRecorder()
	e.h.ServeHTTP(bad, req)
	if bad.Code != http.StatusBadRequest || errCode(t, bad) != "invalid_json" {
		t.Fatalf("bad json: %d %s", bad.Code, bad.Body.String())
	}
}

func TestAdminUploadDelete(t *testing.T) {
	e := newAppRecEnv(t)
	url := "/api/v1/admin/streams/" + streamA + "/uploads/" + appRecComplete

	rec := doJSON(t, e.h, http.MethodDelete, url, nil, e.member)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member: %d", rec.Code)
	}
	rec = doJSON(t, e.h, http.MethodDelete, url, nil, e.admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := e.fs.upload(appRecComplete); ok {
		t.Fatal("row still there")
	}
	assertNoFile(t, e.srv.uploadFileBase(streamA, appRecComplete))
	a := e.fs.lastAudit(t)
	if a.Action != "recording.delete" || a.Target != streamA || a.Details["source"] != "app" ||
		a.Details["upload_id"] != appRecComplete || a.Details["filename"] != "RdestStream_20261207_090000.mp4" {
		t.Fatalf("audit = %+v", a)
	}
	rec = doJSON(t, e.h, http.MethodDelete, url, nil, e.admin)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
		t.Fatalf("second delete: %d %s", rec.Code, rec.Body.String())
	}

	// An unfinished upload goes too, with its .part file; another stream's is untouched.
	rec = doJSON(t, e.h, http.MethodDelete, "/api/v1/admin/streams/"+streamA+"/uploads/"+appRecUploading, nil, e.admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete unfinished: %d %s", rec.Code, rec.Body.String())
	}
	assertNoFile(t, e.srv.uploadFileBase(streamA, appRecUploading)+".part")
	rec = doJSON(t, e.h, http.MethodDelete, "/api/v1/admin/streams/"+streamA+"/uploads/"+appRecStranger, nil, e.admin)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
		t.Fatalf("other stream's upload: %d %s", rec.Code, rec.Body.String())
	}
	if _, ok := e.fs.upload(appRecStranger); !ok {
		t.Fatal("other stream's row deleted")
	}
	rec = doJSON(t, e.h, http.MethodDelete, "/api/v1/admin/streams/44444444-4444-4444-4444-444444444444/uploads/"+appRecComplete, nil, e.admin)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("unknown stream: %d %s", rec.Code, rec.Body.String())
	}
}
