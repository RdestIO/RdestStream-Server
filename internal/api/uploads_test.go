package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

const uploadsPath = "/api/v1/devices/me/uploads"

// uploadEnv is a server with an uploads dir: tok-a and tok-a2 are two devices
// of stream A, tok-b a device of stream B, tok-gone a device whose stream is
// deleted between the token lookup and the upload. Free space is plentiful.
type uploadEnv struct {
	fs  *fakeStore
	srv *server
	h   http.Handler
	dir string
}

func newUploadEnv(t *testing.T) uploadEnv {
	t.Helper()
	fs := teamsFixture()
	fs.devicesByHash = map[string]store.DeviceAuth{
		auth.HashToken("tok-a"):  {DeviceID: "dev-a", DeviceName: "Pixel 8", Stream: fs.streamByPath["s-aaa111"]},
		auth.HashToken("tok-a2"): {DeviceID: "dev-a2", DeviceName: "Pixel 9", Stream: fs.streamByPath["s-aaa111"]},
		auth.HashToken("tok-b"):  {DeviceID: "dev-b", DeviceName: "Galaxy S24", Stream: fs.streamByPath["s-bbb222"]},
		auth.HashToken("tok-gone"): {DeviceID: "dev-gone", DeviceName: "Pixel 7",
			Stream: store.Stream{ID: "44444444-4444-4444-4444-444444444444", Path: "s-gone"}},
	}
	cfg := testConfig()
	cfg.UploadsDir = t.TempDir()
	srv, h := newServer(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.uploadFree = func(string) int64 { return 1 << 40 }
	return uploadEnv{fs: fs, srv: srv, h: h, dir: cfg.UploadsDir}
}

// do sends a request with a raw body ("" = none) and, unless token is "",
// a device bearer token.
func (e uploadEnv) do(t *testing.T, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

// createUploadJSON is the default POST body, optionally changed.
func createUploadJSON(t *testing.T, change func(map[string]any)) string {
	t.Helper()
	m := map[string]any{
		"client_id":   "c1",
		"filename":    "RdestStream_20261207_100000.mp4",
		"size_bytes":  4096,
		"start":       "2026-12-07T10:00:00+01:00",
		"duration_ms": 600000,
	}
	if change != nil {
		change(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	return string(b)
}

func withClientID(id string) func(map[string]any) {
	return func(m map[string]any) { m["client_id"] = id }
}

// create POSTs an upload, requires 201 and returns its id.
func (e uploadEnv) create(t *testing.T, token string, change func(map[string]any)) string {
	t.Helper()
	rec := e.do(t, http.MethodPost, uploadsPath, token, createUploadJSON(t, change))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var b struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	return b.ID
}

func (e uploadEnv) partPath(id string) string {
	return filepath.Join(e.dir, streamA, id+".mp4.part")
}

// assertJSONBody requires the response body to be exactly the JSON object want
// (same keys, same values).
func assertJSONBody(t *testing.T, rec *httptest.ResponseRecorder, want map[string]any) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal want: %v", err)
	}
	var wantNorm map[string]any
	if err := json.Unmarshal(b, &wantNorm); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	if !reflect.DeepEqual(got, wantNorm) {
		t.Fatalf("body = %s, want %s", strings.TrimSpace(rec.Body.String()), b)
	}
}

func assertError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status || errCode(t, rec) != code {
		t.Fatalf("got %d %s, want %d %s", rec.Code, strings.TrimSpace(rec.Body.String()), status, code)
	}
}

func assertNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: stat err = %v, want not exist", path, err)
	}
}

func assertFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func TestUploadCreate(t *testing.T) {
	e := newUploadEnv(t)
	rec := e.do(t, http.MethodPost, uploadsPath, "tok-a", createUploadJSON(t, nil))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var b struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil || !uuidRe.MatchString(b.ID) {
		t.Fatalf("id in %s: %v", rec.Body.String(), err)
	}
	assertJSONBody(t, rec, map[string]any{
		"id": b.ID, "status": "uploading", "received_bytes": 0, "chunk_max_bytes": 8388608,
	})

	fi, err := os.Stat(e.partPath(b.ID))
	if err != nil {
		t.Fatalf("part file: %v", err)
	}
	if fi.Size() != 0 || fi.Mode().Perm() != 0o640 {
		t.Fatalf("part file size %d mode %v, want 0 and 0640", fi.Size(), fi.Mode().Perm())
	}
	if di, err := os.Stat(filepath.Join(e.dir, streamA)); err != nil || di.Mode().Perm() != 0o750 {
		t.Fatalf("stream dir: %v %v, want mode 0750", di, err)
	}

	u, ok := e.fs.upload(b.ID)
	if !ok {
		t.Fatal("row missing")
	}
	if u.StreamID != streamA || u.DeviceID == nil || *u.DeviceID != "dev-a" || u.DeviceName != "Pixel 8" ||
		u.ClientID != "c1" || u.Filename != "RdestStream_20261207_100000.mp4" || u.SizeBytes != 4096 ||
		u.DurationMs != 600000 || u.Status != store.UploadStatusUploading ||
		!u.StartTS.Equal(time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("row = %+v", u)
	}
}

func TestUploadCreateFileError(t *testing.T) {
	e := newUploadEnv(t)
	// A regular file where the stream directory belongs makes MkdirAll fail
	// (chmod would not: the tests may run as root).
	blocker := filepath.Join(e.dir, streamA)
	if err := os.WriteFile(blocker, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	assertError(t, e.do(t, http.MethodPost, uploadsPath, "tok-a", createUploadJSON(t, nil)), 500, "internal_error")
	if n := e.fs.uploadCount(); n != 0 {
		t.Fatalf("%d rows left after the file error", n)
	}

	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	id := e.create(t, "tok-a", nil)
	assertFile(t, e.partPath(id))
}

func TestUploadDirUnwritable(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&os.PathError{Op: "mkdir", Path: "/uploads/x", Err: syscall.EACCES}, true},
		{syscall.EPERM, true},
		{&os.PathError{Op: "open", Path: "/uploads/x/y.mp4.part", Err: syscall.EROFS}, true},
		{syscall.EROFS, true},
		{syscall.ENOTDIR, false},
		{&os.PathError{Op: "close", Path: "/uploads/x/y.mp4.part", Err: syscall.EIO}, false},
		{errors.New("other"), false},
	} {
		if got := uploadDirUnwritable(tc.err); got != tc.want {
			t.Errorf("uploadDirUnwritable(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

// TestUploadCreateFileFailure injects the failure, so it also runs as root.
// Each failure comes after the .part file exists and after the client has
// gone: the row and the file must still be removed.
func TestUploadCreateFileFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    syscall.Errno
		status int
		code   string
	}{
		{"read-only volume", syscall.EROFS, 507, "insufficient_storage"},
		{"permission denied", syscall.EACCES, 507, "insufficient_storage"},
		{"disk full", syscall.ENOSPC, 507, "insufficient_storage"},
		{"other error", syscall.EIO, 500, "internal_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newUploadEnv(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var part string
			e.srv.uploadCreateFile = func(path string) error {
				part = path
				if err := createUploadFile(path); err != nil {
					t.Errorf("create %s: %v", path, err)
				}
				cancel()
				return &os.PathError{Op: "close", Path: path, Err: tc.err}
			}
			req := httptest.NewRequest(http.MethodPost, uploadsPath, strings.NewReader(createUploadJSON(t, nil))).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer tok-a")
			rec := httptest.NewRecorder()
			e.h.ServeHTTP(rec, req)

			assertError(t, rec, tc.status, tc.code)
			if n := e.fs.uploadCount(); n != 0 {
				t.Fatalf("%d rows left after the file error", n)
			}
			if filepath.Dir(part) != filepath.Join(e.dir, streamA) || !strings.HasSuffix(part, ".mp4.part") {
				t.Fatalf("created %q, want a .mp4.part in %s", part, filepath.Join(e.dir, streamA))
			}
			assertNoFile(t, part)
		})
	}
}

// TestUploadCreateUnwritableDir checks a real read-only directory; it skips
// as root, where TestUploadCreateFileFailure covers the same answer.
func TestUploadCreateUnwritableDir(t *testing.T) {
	for _, tc := range []struct {
		name string
		dir  func(t *testing.T, e uploadEnv) string // the directory made read-only
	}{
		{"uploads dir", func(_ *testing.T, e uploadEnv) string { return e.dir }},
		{"stream dir", func(t *testing.T, e uploadEnv) string {
			d := filepath.Join(e.dir, streamA)
			if err := os.Mkdir(d, 0o750); err != nil {
				t.Fatal(err)
			}
			return d
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newUploadEnv(t)
			dir := tc.dir(t, e)
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o750) })
			probe := filepath.Join(dir, "probe")
			if err := os.WriteFile(probe, nil, 0o640); err == nil {
				_ = os.Remove(probe)
				t.Skip("chmod does not stop writes (running as root)")
			}

			assertError(t, e.do(t, http.MethodPost, uploadsPath, "tok-a", createUploadJSON(t, nil)), 507, "insufficient_storage")
			if n := e.fs.uploadCount(); n != 0 {
				t.Fatalf("%d rows left after the write error", n)
			}
		})
	}
}

func TestUploadCreateStreamGone(t *testing.T) {
	e := newUploadEnv(t)
	assertError(t, e.do(t, http.MethodPost, uploadsPath, "tok-gone", createUploadJSON(t, nil)), 401, "invalid_token")
	if n := e.fs.uploadCount(); n != 0 {
		t.Fatalf("%d rows created", n)
	}
}

func TestUploadCreateSameClientID(t *testing.T) {
	e := newUploadEnv(t)
	id1 := e.create(t, "tok-a", nil)
	e.fs.updateUpload(id1, func(u *store.Upload) { u.ReceivedBytes = 1000 })

	// Same client_id and size: the existing upload with its progress; the
	// other fields of the row are not changed.
	rec := e.do(t, http.MethodPost, uploadsPath, "tok-a", createUploadJSON(t, func(m map[string]any) {
		m["filename"] = "other.mp4"
		m["duration_ms"] = 1
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("same client_id: %d %s", rec.Code, rec.Body.String())
	}
	assertJSONBody(t, rec, map[string]any{
		"id": id1, "status": "uploading", "received_bytes": 1000, "chunk_max_bytes": 8388608,
	})
	if u, _ := e.fs.upload(id1); u.Filename != "RdestStream_20261207_100000.mp4" || u.DurationMs != 600000 {
		t.Fatalf("row changed: %+v", u)
	}

	// Another size: the old upload and its file are replaced.
	rec = e.do(t, http.MethodPost, uploadsPath, "tok-a", createUploadJSON(t, func(m map[string]any) { m["size_bytes"] = 8192 }))
	if rec.Code != http.StatusCreated {
		t.Fatalf("other size: %d %s", rec.Code, rec.Body.String())
	}
	var b struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil || b.ID == "" || b.ID == id1 {
		t.Fatalf("other size: id %q (old %q), err %v", b.ID, id1, err)
	}
	id2 := b.ID
	assertNoFile(t, e.partPath(id1))
	assertFile(t, e.partPath(id2))
	if _, ok := e.fs.upload(id1); ok {
		t.Fatal("replaced row still present")
	}

	// Complete: returned as is, whatever the size, with all bytes received.
	e.fs.updateUpload(id2, func(u *store.Upload) { u.Status = store.UploadStatusComplete })
	rec = e.do(t, http.MethodPost, uploadsPath, "tok-a", createUploadJSON(t, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
	assertJSONBody(t, rec, map[string]any{
		"id": id2, "status": "complete", "received_bytes": 8192, "chunk_max_bytes": 8388608,
	})
}

func TestUploadCreateValidation(t *testing.T) {
	e := newUploadEnv(t)
	set := func(k string, v any) string {
		return createUploadJSON(t, func(m map[string]any) { m[k] = v })
	}
	drop := func(k string) string {
		return createUploadJSON(t, func(m map[string]any) { delete(m, k) })
	}
	// json.Marshal would turn invalid UTF-8 into U+FFFD, so those bodies are
	// edited as bytes.
	replace := func(old, new string) string {
		return strings.Replace(createUploadJSON(t, nil), old, new, 1)
	}
	for _, tc := range []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"no client_id", drop("client_id"), 400, "invalid_client_id"},
		{"client_id 129 runes", set("client_id", strings.Repeat("ż", 129)), 400, "invalid_client_id"},
		{"client_id not a string", set("client_id", 5), 400, "invalid_json"},
		{"client_id with NUL", set("client_id", "c\x001"), 400, "invalid_client_id"},
		{"client_id invalid UTF-8", replace(`"c1"`, "\"c\xff1\""), 400, "invalid_client_id"},
		{"empty filename", set("filename", ""), 400, "invalid_filename"},
		{"filename 256 runes", set("filename", strings.Repeat("ł", 256)), 400, "invalid_filename"},
		{"filename not a string", set("filename", true), 400, "invalid_json"},
		{"filename with NUL", set("filename", "a\x00.mp4"), 400, "invalid_filename"},
		{"filename invalid UTF-8", replace(`"RdestStream_20261207_100000.mp4"`, "\"Rdest\xc3(.mp4\""), 400, "invalid_filename"},
		{"size 0", set("size_bytes", 0), 400, "invalid_size"},
		{"size negative", set("size_bytes", -1), 400, "invalid_size"},
		{"size over 2 GiB", set("size_bytes", int64(2147483649)), 413, "file_too_large"},
		{"start without zone", set("start", "2026-12-07T10:00:00"), 400, "invalid_start"},
		{"start not RFC 3339", set("start", "2026-12-07 10:00"), 400, "invalid_start"},
		{"no start", drop("start"), 400, "invalid_start"},
		{"negative duration", set("duration_ms", -1), 400, "invalid_duration"},
		{"fractional size", set("size_bytes", 1.5), 400, "invalid_json"},
		{"not json", "not json", 400, "invalid_json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertError(t, e.do(t, http.MethodPost, uploadsPath, "tok-a", tc.body), tc.status, tc.code)
			if n := e.fs.uploadCount(); n != 0 {
				t.Fatalf("%d rows created", n)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"size exactly 2 GiB", func(m map[string]any) { m["size_bytes"] = int64(2147483648) }},
		{"client_id 128 runes", func(m map[string]any) { m["client_id"] = strings.Repeat("ż", 128) }},
		{"filename 255 runes", func(m map[string]any) { m["filename"] = strings.Repeat("ł", 255) }},
		{"start in UTC with fraction", func(m map[string]any) { m["start"] = "2026-12-07T09:00:00.5Z" }},
		{"no duration", func(m map[string]any) { delete(m, "duration_ms") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.create(t, "tok-a", func(m map[string]any) {
				m["client_id"] = tc.name
				tc.change(m)
			})
		})
	}
}

func TestUploadCreateEvictsLongestIdle(t *testing.T) {
	e := newUploadEnv(t)
	now := time.Now()
	ids := map[string]string{}
	for _, c := range []struct {
		client string
		idle   time.Duration
	}{{"c1", 3 * time.Hour}, {"c2", time.Hour}, {"c3", 2 * time.Hour}} {
		id := e.create(t, "tok-a", withClientID(c.client))
		e.fs.updateUpload(id, func(u *store.Upload) { u.UpdatedAt = now.Add(-c.idle) })
		ids[c.client] = id
	}

	id4 := e.create(t, "tok-a", withClientID("c4"))

	if _, ok := e.fs.upload(ids["c1"]); ok {
		t.Fatal("c1 (longest idle) still present")
	}
	assertNoFile(t, e.partPath(ids["c1"]))
	for _, id := range []string{ids["c2"], ids["c3"], id4} {
		if _, ok := e.fs.upload(id); !ok {
			t.Fatalf("upload %s evicted", id)
		}
		assertFile(t, e.partPath(id))
	}
}

func TestUploadInsufficientStorage(t *testing.T) {
	e := newUploadEnv(t)
	var free int64
	var gotDir string
	e.srv.uploadFree = func(dir string) int64 {
		gotDir = dir
		return free
	}

	for _, f := range []int64{21474836480 - 1, 0} {
		free = f
		assertError(t, e.do(t, http.MethodPost, uploadsPath, "tok-a", createUploadJSON(t, nil)), 507, "insufficient_storage")
		if n := e.fs.uploadCount(); n != 0 {
			t.Fatalf("free %d: %d rows created", f, n)
		}
	}
	if gotDir != e.dir {
		t.Fatalf("free space asked for %q, want %q", gotDir, e.dir)
	}

	free = 21474836480
	e.create(t, "tok-a", nil)

	// Checked on every POST, also for an upload that already exists.
	free = 0
	assertError(t, e.do(t, http.MethodPost, uploadsPath, "tok-a", createUploadJSON(t, nil)), 507, "insufficient_storage")
}

func TestUploadGetAndDelete(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)

	rec := e.do(t, http.MethodGet, uploadsPath+"/"+id, "tok-a", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
	assertJSONBody(t, rec, map[string]any{"id": id, "status": "uploading", "received_bytes": 0, "size_bytes": 4096})

	// The id is case-insensitive, like a uuid.
	if rec := e.do(t, http.MethodGet, uploadsPath+"/"+strings.ToUpper(id), "tok-a", ""); rec.Code != http.StatusOK {
		t.Fatalf("get upper-case id: %d %s", rec.Code, rec.Body.String())
	}

	rec = e.do(t, http.MethodDelete, uploadsPath+"/"+id, "tok-a", "")
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("delete: %d %q", rec.Code, rec.Body.String())
	}
	assertNoFile(t, e.partPath(id))
	if _, ok := e.fs.upload(id); ok {
		t.Fatal("row still present after delete")
	}
	assertError(t, e.do(t, http.MethodGet, uploadsPath+"/"+id, "tok-a", ""), 404, "upload_not_found")
	assertError(t, e.do(t, http.MethodDelete, uploadsPath+"/"+id, "tok-a", ""), 404, "upload_not_found")

	// A complete upload is not the device's to delete.
	done := store.Upload{
		ID: "eeeeeeee-0000-0000-0000-0000000000ff", StreamID: streamA, ClientID: "done",
		Filename: "a.mp4", SizeBytes: 4096, ReceivedBytes: 4096, Status: store.UploadStatusComplete,
	}
	e.fs.putUpload(done)
	mp4 := filepath.Join(e.dir, streamA, done.ID+".mp4")
	if err := os.WriteFile(mp4, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	assertError(t, e.do(t, http.MethodDelete, uploadsPath+"/"+done.ID, "tok-a", ""), 409, "upload_complete")
	if _, ok := e.fs.upload(done.ID); !ok {
		t.Fatal("complete row deleted")
	}
	assertFile(t, mp4)
	rec = e.do(t, http.MethodGet, uploadsPath+"/"+done.ID, "tok-a", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get complete: %d %s", rec.Code, rec.Body.String())
	}
	assertJSONBody(t, rec, map[string]any{"id": done.ID, "status": "complete", "received_bytes": 4096, "size_bytes": 4096})
}

func TestUploadOwnership(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)

	assertError(t, e.do(t, http.MethodGet, uploadsPath+"/"+id, "tok-b", ""), 404, "upload_not_found")
	assertError(t, e.do(t, http.MethodDelete, uploadsPath+"/"+id, "tok-b", ""), 404, "upload_not_found")
	if _, ok := e.fs.upload(id); !ok {
		t.Fatal("another stream's device deleted the row")
	}
	assertFile(t, e.partPath(id))

	assertError(t, e.do(t, http.MethodGet, uploadsPath+"/not-a-uuid", "tok-a", ""), 404, "upload_not_found")
	assertError(t, e.do(t, http.MethodDelete, uploadsPath+"/not-a-uuid", "tok-a", ""), 404, "upload_not_found")

	for _, token := range []string{"", "nope"} {
		assertError(t, e.do(t, http.MethodPost, uploadsPath, token, createUploadJSON(t, nil)), 401, "invalid_token")
		assertError(t, e.do(t, http.MethodGet, uploadsPath+"/"+id, token, ""), 401, "invalid_token")
		assertError(t, e.do(t, http.MethodDelete, uploadsPath+"/"+id, token, ""), 401, "invalid_token")
	}
	if n := e.fs.uploadCount(); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
}

func TestUploadResumeAfterRepair(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)

	rec := e.do(t, http.MethodGet, uploadsPath+"/"+id, "tok-a2", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get from the new device: %d %s", rec.Code, rec.Body.String())
	}
	rec = e.do(t, http.MethodPost, uploadsPath, "tok-a2", createUploadJSON(t, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("post from the new device: %d %s", rec.Code, rec.Body.String())
	}
	assertJSONBody(t, rec, map[string]any{
		"id": id, "status": "uploading", "received_bytes": 0, "chunk_max_bytes": 8388608,
	})
	if u, _ := e.fs.upload(id); u.DeviceName != "Pixel 8" {
		t.Fatalf("device_name = %q, want the device that started the upload", u.DeviceName)
	}
}

func TestUploadRoutesAbsentWithoutDir(t *testing.T) {
	fs := teamsFixture()
	fs.devicesByHash = map[string]store.DeviceAuth{
		auth.HashToken("tok-a"): {DeviceID: "dev-a", DeviceName: "Pixel 8", Stream: fs.streamByPath["s-aaa111"]},
	}
	h := newTestServer(fs)
	e := uploadEnv{fs: fs, h: h}
	for _, rec := range []*httptest.ResponseRecorder{
		e.do(t, http.MethodPost, uploadsPath, "tok-a", createUploadJSON(t, nil)),
		e.do(t, http.MethodGet, uploadsPath+"/eeeeeeee-0000-0000-0000-000000000001", "tok-a", ""),
	} {
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("status = %d, want 404 or 405", rec.Code)
		}
	}
}

func TestKeyedMutex(t *testing.T) {
	k := newKeyedMutex()
	ctx := context.Background()
	entries := func() int {
		k.mu.Lock()
		defer k.mu.Unlock()
		return len(k.entries)
	}

	unlockA, err := k.lock(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		unlock func()
		err    error
	}
	second := make(chan result, 1)
	go func() {
		u, err := k.lock(ctx, "a")
		second <- result{u, err}
	}()
	select {
	case <-second:
		t.Fatal("second lock of a held key did not wait")
	case <-time.After(50 * time.Millisecond):
	}

	// Another key does not wait.
	bctx, bcancel := context.WithTimeout(ctx, time.Second)
	defer bcancel()
	unlockB, err := k.lock(bctx, "b")
	if err != nil {
		t.Fatalf("other key: %v", err)
	}
	unlockB()

	// A waiter gives up when its context ends.
	cctx, cancel := context.WithCancel(ctx)
	errc := make(chan error, 1)
	go func() {
		_, err := k.lock(cctx, "a")
		errc <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled waiter: err = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled waiter still blocked")
	}
	// An already cancelled context fails even on a free key.
	if _, err := k.lock(cctx, "c"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx on a free key: err = %v", err)
	}

	unlockA()
	select {
	case r := <-second:
		if r.err != nil {
			t.Fatalf("second lock: %v", r.err)
		}
		r.unlock()
		r.unlock() // a second call is a no-op
	case <-time.After(time.Second):
		t.Fatal("waiter not woken by unlock")
	}
	if n := entries(); n != 0 {
		t.Fatalf("%d entries left after unlock", n)
	}

	// Mutual exclusion under contention (meaningful with -race).
	var wg sync.WaitGroup
	counter := 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := k.lock(ctx, "n")
			if err != nil {
				t.Error(err)
				return
			}
			counter++
			unlock()
		}()
	}
	wg.Wait()
	if counter != 20 {
		t.Fatalf("counter = %d, want 20", counter)
	}
	if n := entries(); n != 0 {
		t.Fatalf("%d entries left after contention", n)
	}
}

// --- chunks and completion ---

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "mp4probe", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func chunkPath(id string, offset int64) string {
	return uploadsPath + "/" + id + "/chunk?offset=" + strconv.FormatInt(offset, 10)
}

// putChunk sends PUT …/chunk?offset=offset; contentLength -1 means unknown.
func putChunk(t *testing.T, h http.Handler, token, id string, offset int64, body io.Reader, contentLength int64) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, chunkPath(id, offset), body)
	req.ContentLength = contentLength
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// putBytes sends b as one chunk with its Content-Length.
func putBytes(t *testing.T, h http.Handler, token, id string, offset int64, b []byte) *httptest.ResponseRecorder {
	t.Helper()
	return putChunk(t, h, token, id, offset, bytes.NewReader(b), int64(len(b)))
}

func completeUpload(t *testing.T, h http.Handler, token, id, sha string) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(map[string]string{"sha256": sha})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, uploadsPath+"/"+id+"/complete", bytes.NewReader(b))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// createSized creates an upload of stream A with the given size.
func (e uploadEnv) createSized(t *testing.T, clientID string, size int) string {
	t.Helper()
	return e.create(t, "tok-a", func(m map[string]any) {
		m["client_id"] = clientID
		m["size_bytes"] = size
	})
}

func (e uploadEnv) mp4Path(id string) string {
	return filepath.Join(e.dir, streamA, id+".mp4")
}

// received is the row's received_bytes.
func (e uploadEnv) received(t *testing.T, id string) int64 {
	t.Helper()
	u, ok := e.fs.upload(id)
	if !ok {
		t.Fatalf("upload %s: no row", id)
	}
	return u.ReceivedBytes
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

func assertChunkOK(t *testing.T, rec *httptest.ResponseRecorder, received int64) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("chunk: %d %s, want 200", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	assertJSONBody(t, rec, map[string]any{"received_bytes": received})
}

// assertOffsetMismatch requires 409 offset_mismatch carrying received_bytes.
func assertOffsetMismatch(t *testing.T, rec *httptest.ResponseRecorder, received int64) {
	t.Helper()
	var b struct {
		Error         string `json:"error"`
		Message       string `json:"message"`
		ReceivedBytes *int64 `json:"received_bytes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	if rec.Code != http.StatusConflict || b.Error != "offset_mismatch" || b.Message == "" ||
		b.ReceivedBytes == nil || *b.ReceivedBytes != received {
		t.Fatalf("got %d %s, want 409 offset_mismatch with received_bytes %d",
			rec.Code, strings.TrimSpace(rec.Body.String()), received)
	}
}

// onFirstRead runs fn once, before the first Read of r.
type onFirstRead struct {
	r    io.Reader
	fn   func()
	once sync.Once
}

func (o *onFirstRead) Read(p []byte) (int, error) {
	o.once.Do(o.fn)
	return o.r.Read(p)
}

// brokenBody cancels the request context and fails, as net/http does when
// the client's connection breaks in the middle of a body.
type brokenBody struct{ cancel context.CancelFunc }

func (b brokenBody) Read([]byte) (int, error) {
	b.cancel()
	return 0, errors.New("connection reset by peer")
}

func TestUploadFullFlow(t *testing.T) {
	e := newUploadEnv(t)
	e.srv.uploadLimits.ChunkMaxBytes = 4096
	fixture := readTestdata(t, "moov_end.mp4")
	id := e.createSized(t, "c1", len(fixture))

	for off := 0; off < len(fixture); off += 4096 {
		end := min(off+4096, len(fixture))
		assertChunkOK(t, putBytes(t, e.h, "tok-a", id, int64(off), fixture[off:end]), int64(end))
	}
	sum := sha256Hex(fixture)
	rec := completeUpload(t, e.h, "tok-a", id, strings.ToUpper(sum))
	if rec.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
	assertJSONBody(t, rec, map[string]any{"id": id, "status": "complete"})

	got, err := os.ReadFile(e.mp4Path(id))
	if err != nil || !bytes.Equal(got, fixture) {
		t.Fatalf("%s: %d bytes (err %v), want the fixture's %d", e.mp4Path(id), len(got), err, len(fixture))
	}
	assertNoFile(t, e.partPath(id))
	u, _ := e.fs.upload(id)
	if u.Status != store.UploadStatusComplete || u.SHA256 == nil || *u.SHA256 != sum ||
		u.DurationMs < 1900 || u.DurationMs > 2100 || u.CompletedAt == nil || u.ReceivedBytes != int64(len(fixture)) {
		t.Fatalf("row = %+v (sha %v)", u, u.SHA256)
	}
	rec = e.do(t, http.MethodGet, uploadsPath+"/"+id, "tok-a", "")
	assertJSONBody(t, rec, map[string]any{"id": id, "status": "complete", "received_bytes": len(fixture), "size_bytes": len(fixture)})
}

func TestUploadChunkBypassesGlobalBodyLimit(t *testing.T) {
	e := newUploadEnv(t)
	id := e.createSized(t, "c1", 2097153)
	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, bytes.Repeat([]byte{0xab}, 2097152)), 2097152)
	if n := fileSize(t, e.partPath(id)); n != 2097152 {
		t.Fatalf("part file has %d bytes", n)
	}

	// Other routes keep the 1 MiB cap: a padded complete body is cut off
	// (without the cap it would parse and answer 409).
	body := `{"sha256":"` + strings.Repeat("0", 64) + `"` + strings.Repeat(" ", 2<<20) + `}`
	assertError(t, e.do(t, http.MethodPost, uploadsPath+"/"+id+"/complete", "tok-a", body), 400, "invalid_json")
}

func TestIsUploadChunkRequest(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPut, "/api/v1/devices/me/uploads/abc/chunk", true},
		{http.MethodPost, "/api/v1/devices/me/uploads/abc/chunk", false},
		{http.MethodPut, "/api/v1/devices/me/uploads//chunk", false},
		{http.MethodPut, "/api/v1/devices/me/uploads/a/b/chunk", false},
		{http.MethodPut, "/api/v1/devices/me/uploads/abc/complete", false},
		{http.MethodPut, "/api/v1/devices/me/uploads/chunk", false},
		{http.MethodPut, "/api/v1/devices/me/uploads/abc/chunk/", false},
		{http.MethodPut, "/api/v1/devices/me/recording", false},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		if got := isUploadChunkRequest(r); got != tc.want {
			t.Errorf("%s %s = %v, want %v", tc.method, tc.path, got, tc.want)
		}
	}
}

func TestUploadChunkOffsetMismatch(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)

	assertOffsetMismatch(t, putBytes(t, e.h, "tok-a", id, 5, []byte("abc")), 0)
	for _, q := range []string{"", "?offset=", "?offset=-1", "?offset=x", "?offset=1.5"} {
		assertError(t, e.do(t, http.MethodPut, uploadsPath+"/"+id+"/chunk"+q, "tok-a", "abc"), 400, "invalid_offset")
	}
	if n := fileSize(t, e.partPath(id)); n != 0 || e.received(t, id) != 0 {
		t.Fatalf("file %d bytes, received %d; want nothing written", n, e.received(t, id))
	}
}

func TestUploadChunkTooLarge(t *testing.T) {
	e := newUploadEnv(t)
	e.srv.uploadLimits.ChunkMaxBytes = 16
	id := e.create(t, "tok-a", nil) // 4096 bytes
	body := bytes.Repeat([]byte("x"), 17)
	unchanged := func(id string) {
		t.Helper()
		if n := fileSize(t, e.partPath(id)); n != 0 || e.received(t, id) != 0 {
			t.Fatalf("file %d bytes, received %d; want nothing kept", n, e.received(t, id))
		}
	}

	// Announced length over the limit: refused before reading.
	assertError(t, putBytes(t, e.h, "tok-a", id, 0, body), 413, "chunk_too_large")
	unchanged(id)
	// Unknown length: refused once limit+1 bytes arrived, which are cut off.
	assertError(t, putChunk(t, e.h, "tok-a", id, 0, bytes.NewReader(body), -1), 413, "chunk_too_large")
	unchanged(id)
	assertChunkOK(t, putChunk(t, e.h, "tok-a", id, 0, bytes.NewReader(body[:16]), -1), 16)

	// The limit is also what is left of the file.
	small := e.createSized(t, "c2", 10)
	assertError(t, putBytes(t, e.h, "tok-a", small, 0, body[:11]), 413, "chunk_too_large")
	assertError(t, putChunk(t, e.h, "tok-a", small, 0, bytes.NewReader(body[:11]), -1), 413, "chunk_too_large")
	unchanged(small)
	assertChunkOK(t, putBytes(t, e.h, "tok-a", small, 0, body[:10]), 10)
	assertError(t, putBytes(t, e.h, "tok-a", small, 10, body[:1]), 413, "chunk_too_large")
	if n := fileSize(t, e.partPath(small)); n != 10 {
		t.Fatalf("file %d bytes, want 10", n)
	}
}

func TestUploadChunkResumeAfterBrokenBody(t *testing.T) {
	e := newUploadEnv(t)
	fixture := readTestdata(t, "moov_end.mp4")
	id := e.createSized(t, "c1", len(fixture))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := io.MultiReader(bytes.NewReader(fixture[:3000]), brokenBody{cancel})
	req := httptest.NewRequest(http.MethodPut, chunkPath(id, 0), body).WithContext(ctx)
	req.ContentLength = int64(len(fixture))
	req.Header.Set("Authorization", "Bearer tok-a")
	e.h.ServeHTTP(httptest.NewRecorder(), req)

	rec := e.do(t, http.MethodGet, uploadsPath+"/"+id, "tok-a", "")
	assertJSONBody(t, rec, map[string]any{"id": id, "status": "uploading", "received_bytes": 3000, "size_bytes": len(fixture)})
	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 3000, fixture[3000:]), int64(len(fixture)))
	if rec := completeUpload(t, e.h, "tok-a", id, sha256Hex(fixture)); rec.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
}

func TestUploadChunkConcurrentSameOffset(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)
	data := bytes.Repeat([]byte("a"), 1000)

	recs := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The first read waits, so the other request arrives while
			// this one is past its offset check.
			body := &onFirstRead{r: bytes.NewReader(data), fn: func() { time.Sleep(50 * time.Millisecond) }}
			recs[i] = putChunk(t, e.h, "tok-a", id, 0, body, int64(len(data)))
		}()
	}
	wg.Wait()

	if recs[0].Code != http.StatusOK {
		recs[0], recs[1] = recs[1], recs[0]
	}
	assertChunkOK(t, recs[0], 1000)
	assertOffsetMismatch(t, recs[1], 1000)
	if n := fileSize(t, e.partPath(id)); n != 1000 || e.received(t, id) != 1000 {
		t.Fatalf("file %d bytes, received %d; want 1000", n, e.received(t, id))
	}
}

func TestUploadChunkStalledRequestReleasesLock(t *testing.T) {
	e := newUploadEnv(t)
	e.srv.uploadLimits.Stall = 200 * time.Millisecond
	fixture := readTestdata(t, "moov_end.mp4")
	id := e.createSized(t, "c1", len(fixture))

	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() }) // before srv.Close, which waits for the handler
	head := fmt.Sprintf("PUT %s HTTP/1.1\r\nHost: test\r\nAuthorization: Bearer tok-a\r\nContent-Length: 4096\r\n\r\n", chunkPath(id, 0))
	if _, err := conn.Write(append([]byte(head), fixture[:1000]...)); err != nil {
		t.Fatal(err)
	}
	// Then silence, with the connection left open.

	deadline := time.Now().Add(2 * time.Second)
	for {
		var b uploadStatusBody
		rec := e.do(t, http.MethodGet, uploadsPath+"/"+id, "tok-a", "")
		if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
			t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
		}
		if b.ReceivedBytes == 1000 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("received_bytes = %d after 2 s, want 1000", b.ReceivedBytes)
		}
		time.Sleep(10 * time.Millisecond)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequest(http.MethodPut, srv.URL+chunkPath(id, 1000), bytes.NewReader(fixture[1000:]))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer tok-a")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("next chunk: %v", err)
	}
	defer resp.Body.Close()
	var b struct {
		ReceivedBytes int64 `json:"received_bytes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&b); err != nil || resp.StatusCode != http.StatusOK || b.ReceivedBytes != int64(len(fixture)) {
		t.Fatalf("next chunk: %d, received_bytes %d (err %v), want 200 and %d", resp.StatusCode, b.ReceivedBytes, err, len(fixture))
	}
}

func TestUploadChunkFileLongerThanReceived(t *testing.T) {
	e := newUploadEnv(t)
	fixture := readTestdata(t, "moov_end.mp4")
	id := e.createSized(t, "c1", len(fixture))
	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture[:1000]), 1000)

	// Bytes on disk the database never confirmed (crash before the update),
	// more of them than the next chunk overwrites.
	appendFile(t, e.partPath(id), bytes.Repeat([]byte{0xff}, 50))

	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 1000, fixture[1000:1020]), 1020)
	got, err := os.ReadFile(e.partPath(id))
	if err != nil || !bytes.Equal(got, fixture[:1020]) {
		t.Fatalf("part file: %d bytes (err %v), want the fixture's first 1020", len(got), err)
	}
}

func TestUploadCompleteFileLongerThanReceived(t *testing.T) {
	e := newUploadEnv(t)
	fixture := readTestdata(t, "moov_end.mp4")
	id := e.createSized(t, "c1", len(fixture))
	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture), int64(len(fixture)))
	appendFile(t, e.partPath(id), bytes.Repeat([]byte{0xff}, 50))

	if rec := completeUpload(t, e.h, "tok-a", id, sha256Hex(fixture)); rec.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
	if got, err := os.ReadFile(e.mp4Path(id)); err != nil || !bytes.Equal(got, fixture) {
		t.Fatalf("mp4: %d bytes (err %v), want the fixture", len(got), err)
	}
}

func appendFile(t *testing.T, path string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestUploadChunkFileShorterThanReceived(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil) // 4096 bytes
	if err := os.WriteFile(e.partPath(id), bytes.Repeat([]byte("a"), 50), 0o640); err != nil {
		t.Fatal(err)
	}
	e.fs.updateUpload(id, func(u *store.Upload) { u.ReceivedBytes = 100 })

	assertOffsetMismatch(t, putBytes(t, e.h, "tok-a", id, 100, bytes.Repeat([]byte("b"), 100)), 50)
	if got := e.received(t, id); got != 50 {
		t.Fatalf("received_bytes = %d, want 50", got)
	}
	if n := fileSize(t, e.partPath(id)); n != 50 {
		t.Fatalf("file %d bytes, want 50", n)
	}

	// complete makes the same correction.
	e.fs.updateUpload(id, func(u *store.Upload) { u.ReceivedBytes = 4096 })
	assertOffsetMismatch(t, completeUpload(t, e.h, "tok-a", id, strings.Repeat("0", 64)), 50)
	if got := e.received(t, id); got != 50 {
		t.Fatalf("after complete: received_bytes = %d, want 50", got)
	}
}

func TestUploadChunkMissingPartFile(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)
	if err := os.Remove(e.partPath(id)); err != nil {
		t.Fatal(err)
	}
	assertError(t, putBytes(t, e.h, "tok-a", id, 0, []byte("abc")), 404, "upload_not_found")
	if _, ok := e.fs.upload(id); ok {
		t.Fatal("row without a file kept")
	}
	assertNoFile(t, e.partPath(id)) // never recreated

	// The same for complete.
	id2 := e.create(t, "tok-a", withClientID("c2"))
	if err := os.Remove(e.partPath(id2)); err != nil {
		t.Fatal(err)
	}
	assertError(t, completeUpload(t, e.h, "tok-a", id2, strings.Repeat("0", 64)), 404, "upload_not_found")
	if _, ok := e.fs.upload(id2); ok {
		t.Fatal("row without a file kept")
	}
	assertNoFile(t, e.partPath(id2))
	assertNoFile(t, e.mp4Path(id2))
}

// TestUploadChunkRowDeletedMidWrite: POST evicts rows and unlinks their files
// without the upload lock, here while a chunk is being received.
func TestUploadChunkRowDeletedMidWrite(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)
	body := &onFirstRead{r: bytes.NewReader(bytes.Repeat([]byte("a"), 1000)), fn: func() {
		if _, err := e.fs.DeleteUpload(context.Background(), streamA, id); err != nil {
			t.Error(err)
		}
		e.srv.removeUploadFiles(store.UploadRef{ID: id, StreamID: streamA})
	}}
	assertError(t, putChunk(t, e.h, "tok-a", id, 0, body, 1000), 404, "upload_not_found")
	assertNoFile(t, e.partPath(id))
}

func TestUploadChunkOnCompleteUpload(t *testing.T) {
	e := newUploadEnv(t)
	done := store.Upload{
		ID: "eeeeeeee-0000-0000-0000-0000000000ff", StreamID: streamA, ClientID: "done",
		Filename: "a.mp4", SizeBytes: 4096, ReceivedBytes: 4096, Status: store.UploadStatusComplete,
	}
	e.fs.putUpload(done)
	assertOffsetMismatch(t, putBytes(t, e.h, "tok-a", done.ID, 0, []byte("abc")), 4096)
	assertNoFile(t, e.partPath(done.ID))
}

func TestUploadChunkInsufficientStorage(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)
	e.srv.uploadFree = func(string) int64 { return 0 }
	assertError(t, putBytes(t, e.h, "tok-a", id, 0, bytes.Repeat([]byte("a"), 1000)), 507, "insufficient_storage")
	if n := fileSize(t, e.partPath(id)); n != 0 || e.received(t, id) != 0 {
		t.Fatalf("file %d bytes, received %d; want nothing written", n, e.received(t, id))
	}
}

// TestUploadChunkDiskFull points the .part file at /dev/full, where every
// write fails with ENOSPC.
func TestUploadChunkDiskFull(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full")
	}
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)
	if err := os.Remove(e.partPath(id)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/full", e.partPath(id)); err != nil {
		t.Fatal(err)
	}
	assertError(t, putBytes(t, e.h, "tok-a", id, 0, bytes.Repeat([]byte("a"), 1000)), 507, "insufficient_storage")
	if got := e.received(t, id); got != 0 {
		t.Fatalf("received_bytes = %d after a failed write, want 0", got)
	}
}

func TestUploadCompleteChecksumMismatch(t *testing.T) {
	e := newUploadEnv(t)
	fixture := readTestdata(t, "moov_end.mp4")
	id := e.createSized(t, "c1", len(fixture))
	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture), int64(len(fixture)))

	assertError(t, completeUpload(t, e.h, "tok-a", id, strings.Repeat("0", 64)), 422, "checksum_mismatch")
	if _, ok := e.fs.upload(id); ok {
		t.Fatal("row kept after checksum_mismatch")
	}
	assertNoFile(t, e.partPath(id))
	assertNoFile(t, e.mp4Path(id))

	if id2 := e.createSized(t, "c1", len(fixture)); id2 == id {
		t.Fatalf("POST after checksum_mismatch returned the deleted id %s", id)
	}
}

func TestUploadCompleteInvalidMedia(t *testing.T) {
	random := make([]byte, 4096)
	_, _ = rand.Read(random)
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"random bytes", random},
		{"audio only", readTestdata(t, "audio_only.mp4")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newUploadEnv(t)
			id := e.createSized(t, "c1", len(tc.data))
			assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, tc.data), int64(len(tc.data)))
			assertError(t, completeUpload(t, e.h, "tok-a", id, sha256Hex(tc.data)), 422, "invalid_media")
			if _, ok := e.fs.upload(id); ok {
				t.Fatal("row kept after invalid_media")
			}
			assertNoFile(t, e.partPath(id))
			assertNoFile(t, e.mp4Path(id))
		})
	}
}

func TestUploadCompleteIncomplete(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil) // 4096 bytes
	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, bytes.Repeat([]byte("a"), 1000)), 1000)
	assertOffsetMismatch(t, completeUpload(t, e.h, "tok-a", id, strings.Repeat("0", 64)), 1000)
	if u, _ := e.fs.upload(id); u.Status != store.UploadStatusUploading || u.ReceivedBytes != 1000 {
		t.Fatalf("row = %+v", u)
	}
	assertFile(t, e.partPath(id))
}

func TestUploadCompleteIdempotent(t *testing.T) {
	e := newUploadEnv(t)
	fixture := readTestdata(t, "moov_end.mp4")
	id := e.createSized(t, "c1", len(fixture))
	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture), int64(len(fixture)))
	sum := sha256Hex(fixture)
	if rec := completeUpload(t, e.h, "tok-a", id, sum); rec.Code != http.StatusOK {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}

	rec := completeUpload(t, e.h, "tok-a", id, strings.ToUpper(sum))
	if rec.Code != http.StatusOK {
		t.Fatalf("repeated complete: %d %s", rec.Code, rec.Body.String())
	}
	assertJSONBody(t, rec, map[string]any{"id": id, "status": "complete"})

	assertError(t, completeUpload(t, e.h, "tok-a", id, strings.Repeat("0", 64)), 422, "checksum_mismatch")
	if u, ok := e.fs.upload(id); !ok || u.Status != store.UploadStatusComplete {
		t.Fatalf("row after a mismatching repeat: %+v (found %v)", u, ok)
	}
	assertFile(t, e.mp4Path(id))

	// A complete row without a stored sum matches nothing.
	e.fs.updateUpload(id, func(u *store.Upload) { u.SHA256 = nil })
	assertError(t, completeUpload(t, e.h, "tok-a", id, sum), 422, "checksum_mismatch")
	assertFile(t, e.mp4Path(id))
}

// TestUploadCompleteClientGone: the client leaves once the handler holds the
// lock (e.g. during hashing); the outcome must still be stored.
func TestUploadCompleteClientGone(t *testing.T) {
	fixture := readTestdata(t, "moov_end.mp4")
	for _, tc := range []struct {
		name string
		sha  string
	}{
		{"valid", sha256Hex(fixture)},
		{"checksum mismatch", strings.Repeat("0", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newUploadEnv(t)
			id := e.createSized(t, "c1", len(fixture))
			assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture), int64(len(fixture)))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.fs.getUploadHook = cancel
			req := httptest.NewRequest(http.MethodPost, uploadsPath+"/"+id+"/complete",
				strings.NewReader(`{"sha256":"`+tc.sha+`"}`)).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer tok-a")
			e.h.ServeHTTP(httptest.NewRecorder(), req)
			e.fs.getUploadHook = nil

			if tc.sha == sha256Hex(fixture) {
				if u, _ := e.fs.upload(id); u.Status != store.UploadStatusComplete {
					t.Fatalf("row = %+v, want complete", u)
				}
				assertFile(t, e.mp4Path(id))
				if rec := completeUpload(t, e.h, "tok-a", id, tc.sha); rec.Code != http.StatusOK {
					t.Fatalf("retried complete: %d %s", rec.Code, rec.Body.String())
				}
				return
			}
			if _, ok := e.fs.upload(id); ok {
				t.Fatal("row kept after checksum_mismatch")
			}
			assertNoFile(t, e.partPath(id))
		})
	}
}

func TestUploadCompleteInvalidSHA(t *testing.T) {
	e := newUploadEnv(t)
	fixture := readTestdata(t, "moov_end.mp4")
	id := e.createSized(t, "c1", len(fixture))
	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture), int64(len(fixture)))
	sum := sha256Hex(fixture)

	for _, sha := range []string{"xyz", sum[:63], sum + "0", "g" + sum[1:], "", " " + sum[1:]} {
		assertError(t, completeUpload(t, e.h, "tok-a", id, sha), 400, "invalid_sha256")
	}
	for _, body := range []string{"not json", `{"sha256":5}`} {
		assertError(t, e.do(t, http.MethodPost, uploadsPath+"/"+id+"/complete", "tok-a", body), 400, "invalid_json")
	}
	if u, _ := e.fs.upload(id); u.Status != store.UploadStatusUploading {
		t.Fatalf("row = %+v", u)
	}
	assertFile(t, e.partPath(id))

	rec := completeUpload(t, e.h, "tok-a", id, strings.ToUpper(sum))
	if rec.Code != http.StatusOK {
		t.Fatalf("upper-case sha256: %d %s", rec.Code, rec.Body.String())
	}
}

func TestUploadChunkCompleteOwnership(t *testing.T) {
	e := newUploadEnv(t)
	id := e.create(t, "tok-a", nil)
	zeros := strings.Repeat("0", 64)

	assertError(t, putBytes(t, e.h, "tok-b", id, 0, []byte("abc")), 404, "upload_not_found")
	assertError(t, completeUpload(t, e.h, "tok-b", id, zeros), 404, "upload_not_found")
	assertError(t, putBytes(t, e.h, "tok-a", "not-a-uuid", 0, []byte("abc")), 404, "upload_not_found")
	assertError(t, completeUpload(t, e.h, "tok-a", "not-a-uuid", zeros), 404, "upload_not_found")
	for _, token := range []string{"", "nope"} {
		assertError(t, putBytes(t, e.h, token, id, 0, []byte("abc")), 401, "invalid_token")
		assertError(t, completeUpload(t, e.h, token, id, zeros), 401, "invalid_token")
	}
	if u, ok := e.fs.upload(id); !ok || u.Status != store.UploadStatusUploading || u.ReceivedBytes != 0 {
		t.Fatalf("row = %+v (found %v)", u, ok)
	}
	if n := fileSize(t, e.partPath(id)); n != 0 {
		t.Fatalf("file %d bytes, want 0", n)
	}
}

// TestUploadFileErrors covers file failures that are neither a full nor an
// unwritable volume: 500, nothing confirmed, the upload kept.
func TestUploadFileErrors(t *testing.T) {
	t.Run("open fails", func(t *testing.T) {
		e := newUploadEnv(t)
		id := e.create(t, "tok-a", nil)
		// A directory where the .part file belongs: O_RDWR gives EISDIR.
		if err := os.Remove(e.partPath(id)); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(e.partPath(id), 0o750); err != nil {
			t.Fatal(err)
		}
		assertError(t, putBytes(t, e.h, "tok-a", id, 0, []byte("abc")), 500, "internal_error")
		assertError(t, completeUpload(t, e.h, "tok-a", id, strings.Repeat("0", 64)), 500, "internal_error")
		if u, ok := e.fs.upload(id); !ok || u.Status != store.UploadStatusUploading || u.ReceivedBytes != 0 {
			t.Fatalf("row = %+v (found %v)", u, ok)
		}
	})
	t.Run("fsync fails", func(t *testing.T) {
		if _, err := os.Stat("/dev/null"); err != nil {
			t.Skip("no /dev/null")
		}
		e := newUploadEnv(t)
		id := e.create(t, "tok-a", nil)
		// Writes to /dev/null succeed; fsync fails with EINVAL.
		if err := os.Remove(e.partPath(id)); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/dev/null", e.partPath(id)); err != nil {
			t.Fatal(err)
		}
		assertError(t, putBytes(t, e.h, "tok-a", id, 0, bytes.Repeat([]byte("a"), 1000)), 500, "internal_error")
		if got := e.received(t, id); got != 0 {
			t.Fatalf("received_bytes = %d after a failed fsync, want 0", got)
		}
	})
}

// TestUploadCompleteRowVanished: the row is deleted (POST eviction, cleanup)
// or the store fails between the checks and CompleteUpload.
func TestUploadCompleteRowVanished(t *testing.T) {
	fixture := readTestdata(t, "moov_end.mp4")
	sum := sha256Hex(fixture)

	t.Run("row deleted", func(t *testing.T) {
		e := newUploadEnv(t)
		id := e.createSized(t, "c1", len(fixture))
		assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture), int64(len(fixture)))
		e.fs.completeUploadHook = func() error {
			_, err := e.fs.DeleteUpload(context.Background(), streamA, id)
			return err
		}
		assertError(t, completeUpload(t, e.h, "tok-a", id, sum), 404, "upload_not_found")
		assertNoFile(t, e.partPath(id))
		assertNoFile(t, e.mp4Path(id))
	})
	t.Run("store error", func(t *testing.T) {
		e := newUploadEnv(t)
		id := e.createSized(t, "c1", len(fixture))
		assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture), int64(len(fixture)))
		e.fs.completeUploadHook = func() error { return errors.New("connection refused") }
		assertError(t, completeUpload(t, e.h, "tok-a", id, sum), 500, "internal_error")
		if u, _ := e.fs.upload(id); u.Status != store.UploadStatusUploading {
			t.Fatalf("row = %+v", u)
		}
		assertFile(t, e.partPath(id))
		assertNoFile(t, e.mp4Path(id))
	})
}

// TestUploadCompleteEvictedBeforePublish: a POST of the same stream evicts
// the upload (row and .part, without the upload lock) after complete has
// checked the file and before it renames it.
func TestUploadCompleteEvictedBeforePublish(t *testing.T) {
	e := newUploadEnv(t)
	e.srv.uploadLimits.MaxUnfinished = 1
	fixture := readTestdata(t, "moov_end.mp4")
	id := e.createSized(t, "c1", len(fixture))
	assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture), int64(len(fixture)))

	var other string
	e.srv.uploadPublishFile = func(part, final string) error {
		other = e.create(t, "tok-a", withClientID("c2"))
		assertNoFile(t, part)
		return os.Rename(part, final)
	}
	assertError(t, completeUpload(t, e.h, "tok-a", id, sha256Hex(fixture)), 404, "upload_not_found")
	if _, ok := e.fs.upload(id); ok {
		t.Fatal("evicted row is back")
	}
	assertNoFile(t, e.partPath(id))
	assertNoFile(t, e.mp4Path(id))
	assertFile(t, e.partPath(other))
}

// TestUploadCompleteHealsFinishedRow: a row stored as complete whose file is
// still .part (the store committed, but answered an error and the file was
// renamed back) is repaired by the next complete.
func TestUploadCompleteHealsFinishedRow(t *testing.T) {
	fixture := readTestdata(t, "moov_end.mp4")
	sum := sha256Hex(fixture)
	for _, tc := range []struct {
		name   string
		sha    string
		status int
	}{
		{"same sum", sum, http.StatusOK},
		{"other sum", strings.Repeat("0", 64), http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newUploadEnv(t)
			id := e.createSized(t, "c1", len(fixture))
			assertChunkOK(t, putBytes(t, e.h, "tok-a", id, 0, fixture), int64(len(fixture)))
			e.fs.updateUpload(id, func(u *store.Upload) {
				u.Status = store.UploadStatusComplete
				u.SHA256 = &sum
			})

			rec := completeUpload(t, e.h, "tok-a", id, tc.sha)
			if rec.Code != tc.status {
				t.Fatalf("complete: %d %s, want %d", rec.Code, rec.Body.String(), tc.status)
			}
			if got, err := os.ReadFile(e.mp4Path(id)); err != nil || !bytes.Equal(got, fixture) {
				t.Fatalf("mp4: %d bytes (err %v), want the fixture", len(got), err)
			}
			assertNoFile(t, e.partPath(id))
			if u, ok := e.fs.upload(id); !ok || u.Status != store.UploadStatusComplete {
				t.Fatalf("row = %+v (found %v)", u, ok)
			}
		})
	}
}
