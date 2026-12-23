package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

var uploadStart = time.Date(2026, 12, 7, 10, 0, 0, 0, time.FixedZone("CET", 3600))

func newUpload(streamID, client string, size int64) store.NewUpload {
	return store.NewUpload{
		StreamID:   streamID,
		DeviceName: "Pixel",
		ClientID:   client,
		Filename:   client + ".mp4",
		SizeBytes:  size,
		StartTS:    uploadStart,
		DurationMs: 1000,
	}
}

func mustCreateUpload(t *testing.T, st *store.Store, in store.NewUpload) store.Upload {
	t.Helper()
	u, _, _, err := st.CreateUpload(context.Background(), in, 3)
	if err != nil {
		t.Fatalf("CreateUpload(%s): %v", in.ClientID, err)
	}
	return u
}

func mustDeviceID(t *testing.T, st *store.Store, tokenHash string) string {
	t.Helper()
	a, ok, err := st.TouchDeviceAuth(context.Background(), tokenHash)
	if err != nil || !ok {
		t.Fatalf("TouchDeviceAuth: ok=%v err=%v", ok, err)
	}
	return a.DeviceID
}

func refIDs(refs []store.UploadRef) []string {
	ids := make([]string, len(refs))
	for i, r := range refs {
		ids[i] = r.ID
	}
	return ids
}

func TestCreateUploadAndGet(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up1", "up1")
	other := mustCreateStream(t, st, "up2", "up2")
	mustPairDevice(t, st, s.ID, "111111", "hash-up1")
	devID := mustDeviceID(t, st, "hash-up1")

	in := newUpload(s.ID, "c1", 100)
	in.DeviceID = devID
	u, created, evicted, err := st.CreateUpload(ctx, in, 3)
	if err != nil {
		t.Fatalf("CreateUpload: %v", err)
	}
	if !created || len(evicted) != 0 {
		t.Fatalf("created=%v evicted=%v", created, evicted)
	}
	if u.Status != store.UploadStatusUploading || u.ReceivedBytes != 0 || u.DeviceName != "Pixel" ||
		u.DeviceID == nil || *u.DeviceID != devID || !u.StartTS.Equal(uploadStart) || u.StreamID != s.ID {
		t.Fatalf("upload = %+v", u)
	}

	got, found, err := st.GetUpload(ctx, s.ID, u.ID)
	if err != nil || !found || got.ID != u.ID {
		t.Fatalf("GetUpload: %+v found=%v err=%v", got, found, err)
	}
	if _, found, err := st.GetUpload(ctx, other.ID, u.ID); err != nil || found {
		t.Fatalf("GetUpload other stream: found=%v err=%v", found, err)
	}
}

func TestCreateUploadMissingStream(t *testing.T) {
	st := newTestStore(t)
	_, _, _, err := st.CreateUpload(context.Background(), newUpload("99999999-9999-4999-8999-999999999999", "c1", 100), 3)
	if err != store.ErrStreamNotFound {
		t.Fatalf("err = %v, want ErrStreamNotFound", err)
	}
}

func TestCreateUploadSameClientID(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up3", "up3")

	first, created, _, err := st.CreateUpload(ctx, newUpload(s.ID, "c1", 100), 3)
	if err != nil || !created {
		t.Fatalf("first: created=%v err=%v", created, err)
	}
	again, created, evicted, err := st.CreateUpload(ctx, newUpload(s.ID, "c1", 100), 3)
	if err != nil || created || again.ID != first.ID || len(evicted) != 0 {
		t.Fatalf("same size: %+v created=%v evicted=%v err=%v", again, created, evicted, err)
	}

	changed, created, evicted, err := st.CreateUpload(ctx, newUpload(s.ID, "c1", 200), 3)
	if err != nil || !created || changed.ID == first.ID {
		t.Fatalf("other size: %+v created=%v err=%v", changed, created, err)
	}
	if ids := refIDs(evicted); len(ids) != 1 || ids[0] != first.ID {
		t.Fatalf("evicted = %v, want [%s]", ids, first.ID)
	}

	if ok, err := st.CompleteUpload(ctx, changed.ID, strings.Repeat("a", 64), 1); err != nil || !ok {
		t.Fatalf("CompleteUpload: ok=%v err=%v", ok, err)
	}
	done, created, evicted, err := st.CreateUpload(ctx, newUpload(s.ID, "c1", 300), 3)
	if err != nil || created || done.ID != changed.ID || done.Status != store.UploadStatusComplete || len(evicted) != 0 {
		t.Fatalf("complete: %+v created=%v evicted=%v err=%v", done, created, evicted, err)
	}
}

func TestCreateUploadEvictsLongestIdle(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up4", "up4")

	a := mustCreateUpload(t, st, newUpload(s.ID, "A", 100))
	b := mustCreateUpload(t, st, newUpload(s.ID, "B", 100))
	c := mustCreateUpload(t, st, newUpload(s.ID, "C", 100))
	if ok, err := st.SetUploadReceived(ctx, a.ID, 1); err != nil || !ok {
		t.Fatalf("SetUploadReceived: ok=%v err=%v", ok, err)
	}

	d, created, evicted, err := st.CreateUpload(ctx, newUpload(s.ID, "D", 100), 3)
	if err != nil || !created || d.ID == "" {
		t.Fatalf("D: created=%v err=%v", created, err)
	}
	if ids := refIDs(evicted); len(ids) != 1 || ids[0] != b.ID || evicted[0].StreamID != s.ID {
		t.Fatalf("evicted = %+v, want [%s]", evicted, b.ID)
	}
	if _, found, _ := st.GetUpload(ctx, s.ID, b.ID); found {
		t.Fatal("B still exists")
	}
	for _, u := range []store.Upload{a, c} {
		if _, found, _ := st.GetUpload(ctx, s.ID, u.ID); !found {
			t.Fatalf("%s was evicted", u.ClientID)
		}
	}
}

func TestCreateUploadIgnoresCompleteInLimit(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up5", "up5")
	for _, c := range []string{"A", "B", "C"} {
		u := mustCreateUpload(t, st, newUpload(s.ID, c, 100))
		if ok, err := st.CompleteUpload(ctx, u.ID, strings.Repeat("b", 64), 5); err != nil || !ok {
			t.Fatalf("CompleteUpload: ok=%v err=%v", ok, err)
		}
	}
	_, created, evicted, err := st.CreateUpload(ctx, newUpload(s.ID, "D", 100), 3)
	if err != nil || !created || len(evicted) != 0 {
		t.Fatalf("created=%v evicted=%v err=%v", created, evicted, err)
	}
}

func TestUploadProgressAndComplete(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up6", "up6")
	u := mustCreateUpload(t, st, newUpload(s.ID, "c1", 100))

	if ok, err := st.SetUploadReceived(ctx, u.ID, 10); err != nil || !ok {
		t.Fatalf("SetUploadReceived: ok=%v err=%v", ok, err)
	}
	got, _, _ := st.GetUpload(ctx, s.ID, u.ID)
	if got.ReceivedBytes != 10 {
		t.Fatalf("received = %d", got.ReceivedBytes)
	}
	if _, err := st.SetUploadReceived(ctx, u.ID, 101); err == nil {
		t.Fatal("SetUploadReceived beyond size: want CHECK error")
	}

	if ok, err := st.CompleteUpload(ctx, u.ID, strings.Repeat("a", 64), 2000); err != nil || !ok {
		t.Fatalf("CompleteUpload: ok=%v err=%v", ok, err)
	}
	got, _, _ = st.GetUpload(ctx, s.ID, u.ID)
	if got.Status != store.UploadStatusComplete || got.CompletedAt == nil || got.DurationMs != 2000 ||
		got.SHA256 == nil || *got.SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("completed = %+v", got)
	}
	if ok, err := st.CompleteUpload(ctx, u.ID, strings.Repeat("a", 64), 2000); err != nil || ok {
		t.Fatalf("second CompleteUpload: ok=%v err=%v", ok, err)
	}
	if ok, err := st.SetUploadReceived(ctx, u.ID, 20); err != nil || ok {
		t.Fatalf("SetUploadReceived on complete: ok=%v err=%v", ok, err)
	}
}

func TestListStreamUploadsAndName(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up7", "up7")
	other := mustCreateStream(t, st, "up8", "up8")

	oldIn := newUpload(s.ID, "old", 100)
	oldIn.StartTS = uploadStart.Add(-time.Hour)
	oldU := mustCreateUpload(t, st, oldIn)
	newU := mustCreateUpload(t, st, newUpload(s.ID, "new", 100))
	pending := mustCreateUpload(t, st, newUpload(s.ID, "pending", 100))
	for _, u := range []store.Upload{oldU, newU} {
		if ok, err := st.CompleteUpload(ctx, u.ID, strings.Repeat("c", 64), 1); err != nil || !ok {
			t.Fatalf("CompleteUpload: ok=%v err=%v", ok, err)
		}
	}

	list, err := st.ListStreamUploads(ctx, s.ID)
	if err != nil {
		t.Fatalf("ListStreamUploads: %v", err)
	}
	if len(list) != 2 || list[0].ID != newU.ID || list[1].ID != oldU.ID {
		t.Fatalf("list = %+v (pending %s must be absent)", list, pending.ID)
	}

	if ok, err := st.SetUploadName(ctx, s.ID, newU.ID, "Morning"); err != nil || !ok {
		t.Fatalf("SetUploadName: ok=%v err=%v", ok, err)
	}
	got, _, _ := st.GetUpload(ctx, s.ID, newU.ID)
	if got.Name == nil || *got.Name != "Morning" {
		t.Fatalf("name = %v", got.Name)
	}
	if ok, err := st.SetUploadName(ctx, s.ID, newU.ID, ""); err != nil || !ok {
		t.Fatalf("SetUploadName empty: ok=%v err=%v", ok, err)
	}
	got, _, _ = st.GetUpload(ctx, s.ID, newU.ID)
	if got.Name != nil {
		t.Fatalf("name = %v, want nil", *got.Name)
	}
	if ok, err := st.SetUploadName(ctx, other.ID, newU.ID, "x"); err != nil || ok {
		t.Fatalf("SetUploadName wrong stream: ok=%v err=%v", ok, err)
	}
}

func TestDeleteUpload(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up9", "up9")
	other := mustCreateStream(t, st, "up10", "up10")
	u := mustCreateUpload(t, st, newUpload(s.ID, "c1", 100))

	if ok, err := st.DeleteUpload(ctx, other.ID, u.ID); err != nil || ok {
		t.Fatalf("DeleteUpload wrong stream: ok=%v err=%v", ok, err)
	}
	if ok, err := st.DeleteUpload(ctx, s.ID, u.ID); err != nil || !ok {
		t.Fatalf("DeleteUpload: ok=%v err=%v", ok, err)
	}
	if ok, err := st.DeleteUpload(ctx, s.ID, u.ID); err != nil || ok {
		t.Fatalf("second DeleteUpload: ok=%v err=%v", ok, err)
	}
}

func TestDeleteExpiredUploads(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up11", "up11")
	done := mustCreateUpload(t, st, newUpload(s.ID, "done", 100))
	idle := mustCreateUpload(t, st, newUpload(s.ID, "idle", 100))
	if ok, err := st.CompleteUpload(ctx, done.ID, strings.Repeat("d", 64), 1); err != nil || !ok {
		t.Fatalf("CompleteUpload: ok=%v err=%v", ok, err)
	}
	now := time.Now()

	refs, err := st.DeleteExpiredUploads(ctx, now.Add(time.Hour), now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("DeleteExpiredUploads: %v", err)
	}
	if len(refs) != 1 || refs[0].ID != done.ID || refs[0].StreamID != s.ID {
		t.Fatalf("refs = %+v, want only complete %s", refs, done.ID)
	}

	refs, err = st.DeleteExpiredUploads(ctx, now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("DeleteExpiredUploads: %v", err)
	}
	if len(refs) != 1 || refs[0].ID != idle.ID {
		t.Fatalf("refs = %+v, want only uploading %s", refs, idle.ID)
	}
}

func TestUploadsCascadeAndDeviceSetNull(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up12", "up12")
	mustPairDevice(t, st, s.ID, "222222", "hash-a")
	in := newUpload(s.ID, "c1", 100)
	in.DeviceID = mustDeviceID(t, st, "hash-a")
	u := mustCreateUpload(t, st, in)

	mustPairDevice(t, st, s.ID, "333333", "hash-b")
	got, found, err := st.GetUpload(ctx, s.ID, u.ID)
	if err != nil || !found {
		t.Fatalf("GetUpload: found=%v err=%v", found, err)
	}
	if got.DeviceID != nil || got.DeviceName != "Pixel" {
		t.Fatalf("after re-pair: device_id=%v device_name=%q", got.DeviceID, got.DeviceName)
	}

	if ok, err := st.DeleteStream(ctx, s.ID); err != nil || !ok {
		t.Fatalf("DeleteStream: ok=%v err=%v", ok, err)
	}
	if _, found, err := st.GetUpload(ctx, s.ID, u.ID); err != nil || found {
		t.Fatalf("after DeleteStream: found=%v err=%v", found, err)
	}
}

func TestExistingUploadIDsAndTotalBytes(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "up13", "up13")

	if n, err := st.UploadsTotalBytes(ctx); err != nil || n != 0 {
		t.Fatalf("empty total = %d err=%v", n, err)
	}
	a := mustCreateUpload(t, st, newUpload(s.ID, "A", 100))
	b := mustCreateUpload(t, st, newUpload(s.ID, "B", 100))
	for u, n := range map[string]int64{a.ID: 30, b.ID: 12} {
		if ok, err := st.SetUploadReceived(ctx, u, n); err != nil || !ok {
			t.Fatalf("SetUploadReceived: ok=%v err=%v", ok, err)
		}
	}

	missing := "99999999-9999-4999-8999-999999999999"
	ids, err := st.ExistingUploadIDs(ctx, []string{a.ID, missing})
	if err != nil {
		t.Fatalf("ExistingUploadIDs: %v", err)
	}
	if len(ids) != 1 || !ids[a.ID] || ids[missing] {
		t.Fatalf("ids = %v", ids)
	}
	if n, err := st.UploadsTotalBytes(ctx); err != nil || n != 42 {
		t.Fatalf("total = %d err=%v, want 42", n, err)
	}
}
