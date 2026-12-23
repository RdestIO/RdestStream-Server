package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// writeAged writes a file and sets its mtime.
func writeAged(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestSweepUploadsExpires(t *testing.T) {
	e := newUploadEnv(t)
	now := time.Now().UTC()
	const (
		oldDone  = "aaaaaaaa-0000-0000-0000-000000000001"
		newDone  = "aaaaaaaa-0000-0000-0000-000000000002"
		oldIdle  = "aaaaaaaa-0000-0000-0000-000000000003"
		freshIdl = "aaaaaaaa-0000-0000-0000-000000000004"
	)
	done := func(id string, age time.Duration) store.Upload {
		at := now.Add(-age)
		return store.Upload{ID: id, StreamID: streamA, Status: store.UploadStatusComplete, CompletedAt: &at, UpdatedAt: at}
	}
	idle := func(id string, age time.Duration) store.Upload {
		return store.Upload{ID: id, StreamID: streamA, Status: store.UploadStatusUploading, UpdatedAt: now.Add(-age)}
	}
	day := 24 * time.Hour
	e.fs.putUpload(done(oldDone, 31*day))
	e.fs.putUpload(done(newDone, 29*day))
	e.fs.putUpload(idle(oldIdle, 8*day))
	e.fs.putUpload(idle(freshIdl, 6*day))
	dir := filepath.Join(e.dir, streamA)
	for _, f := range []string{oldDone + ".mp4", newDone + ".mp4", oldIdle + ".mp4.part", freshIdl + ".mp4.part"} {
		writeAged(t, filepath.Join(dir, f), now) // fresh files: only the rows decide
	}

	e.srv.sweepUploads(t.Context(), now)

	for _, id := range []string{oldDone, oldIdle} {
		if _, ok := e.fs.upload(id); ok {
			t.Errorf("row %s survived", id)
		}
	}
	for _, id := range []string{newDone, freshIdl} {
		if _, ok := e.fs.upload(id); !ok {
			t.Errorf("row %s deleted", id)
		}
	}
	for f, want := range map[string]bool{
		oldDone + ".mp4": false, oldIdle + ".mp4.part": false,
		newDone + ".mp4": true, freshIdl + ".mp4.part": true,
	} {
		if exists(filepath.Join(dir, f)) != want {
			t.Errorf("file %s exists = %v, want %v", f, !want, want)
		}
	}
}

func TestSweepUploadsOrphans(t *testing.T) {
	e := newUploadEnv(t)
	now := time.Now().UTC()
	const (
		unknown = "bbbbbbbb-0000-0000-0000-000000000001"
		fresh   = "bbbbbbbb-0000-0000-0000-000000000002"
		known   = "bbbbbbbb-0000-0000-0000-000000000003"
		goneUp  = "bbbbbbbb-0000-0000-0000-000000000004"
		goneStr = "99999999-9999-9999-9999-999999999999"
	)
	e.fs.putUpload(store.Upload{ID: known, StreamID: streamA, Status: store.UploadStatusUploading, UpdatedAt: now})
	old := now.Add(-2 * time.Hour)
	sa := filepath.Join(e.dir, streamA)
	writeAged(t, filepath.Join(sa, unknown+".mp4"), old)
	writeAged(t, filepath.Join(sa, fresh+".mp4"), now.Add(-10*time.Minute))
	writeAged(t, filepath.Join(sa, known+".mp4.part"), old)
	writeAged(t, filepath.Join(sa, "notes.txt"), old)
	if err := os.Mkdir(filepath.Join(e.dir, "lost+found"), 0o750); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(e.dir, goneStr)
	writeAged(t, filepath.Join(gone, goneUp+".mp4"), old)

	e.srv.sweepUploads(t.Context(), now)

	for p, want := range map[string]bool{
		filepath.Join(sa, unknown+".mp4"):    false,
		filepath.Join(sa, fresh+".mp4"):      true,
		filepath.Join(sa, known+".mp4.part"): true,
		filepath.Join(sa, "notes.txt"):       true,
		filepath.Join(e.dir, "lost+found"):   true,
		filepath.Join(gone, goneUp+".mp4"):   false,
		gone:                                 true, // removing the file refreshed the directory mtime
	} {
		if exists(p) != want {
			t.Errorf("%s exists = %v, want %v", p, !want, want)
		}
	}

	if err := os.Chtimes(gone, old, old); err != nil {
		t.Fatal(err)
	}
	e.srv.sweepUploads(t.Context(), now)
	if exists(gone) {
		t.Error("empty old stream directory survived the second pass")
	}
	if !exists(sa) || !exists(filepath.Join(e.dir, "lost+found")) {
		t.Error("non-empty or foreign directory removed")
	}
}

func TestAdminStatsUploadsBytes(t *testing.T) {
	e := newUploadEnv(t)
	e.fs.uploadsTotal = 12345
	rec := e.do(t, http.MethodGet, "/api/v1/admin/stats", "test-admin-token", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var resp struct {
		Disk struct {
			UploadsBytes int64 `json:"uploads_bytes"`
		} `json:"disk"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Disk.UploadsBytes != 12345 {
		t.Fatalf("uploads_bytes = %d, want 12345", resp.Disk.UploadsBytes)
	}
}
