package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func countRecordChanges(t *testing.T, st *store.Store, streamID string) int {
	t.Helper()
	var n int
	q, args := `SELECT count(*) FROM stream_record_changes`, []any{}
	if streamID != "" {
		q, args = q+` WHERE stream_id = $1::uuid`, []any{streamID}
	}
	if err := st.PoolForTest().QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("count record changes: %v", err)
	}
	return n
}

func TestRecordChangesLogOnlyRealChanges(t *testing.T) {
	st, ctx := newTestStore(t), context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-rc0001") // record_enabled = false
	before := time.Now().Add(-time.Second)
	for _, v := range []bool{true, true, false, false, true} {
		if _, _, found, err := st.SetStreamRecordEnabled(ctx, s.ID, v); err != nil || !found {
			t.Fatalf("SetStreamRecordEnabled(%v): found=%v err=%v", v, found, err)
		}
	}
	after := time.Now()

	got, err := st.ListRecordChanges(ctx, s.ID, before)
	if err != nil {
		t.Fatalf("ListRecordChanges: %v", err)
	}
	// The server reads the whole log (zero since) on every recordings list
	// with a publisher or joining on.
	if all, err := st.ListRecordChanges(ctx, s.ID, time.Time{}); err != nil || len(all) != len(got) {
		t.Fatalf("ListRecordChanges(zero since) = %d rows, err %v; want %d", len(all), err, len(got))
	}
	want := []bool{true, false, true}
	if len(got) != len(want) {
		t.Fatalf("changes = %+v, want enabled sequence %v", got, want)
	}
	for i, c := range got {
		if c.Enabled != want[i] {
			t.Fatalf("change %d enabled = %v, want %v (all: %+v)", i, c.Enabled, want[i], got)
		}
		if c.At.Before(before) || c.At.After(after) {
			t.Fatalf("change %d at %v, want in [%v, %v]", i, c.At, before, after)
		}
		if i > 0 && c.At.Before(got[i-1].At) {
			t.Fatalf("change %d at %v before change %d at %v", i, c.At, i-1, got[i-1].At)
		}
	}

	total := countRecordChanges(t, st, "")
	if _, _, found, err := st.SetStreamRecordEnabled(ctx, "44444444-4444-4444-4444-444444444444", true); err != nil || found {
		t.Fatalf("SetStreamRecordEnabled on missing stream: found=%v err=%v, want false, nil", found, err)
	}
	if n := countRecordChanges(t, st, ""); n != total {
		t.Fatalf("rows after toggling a missing stream = %d, want %d", n, total)
	}

	if got, err := st.ListRecordChanges(ctx, s.ID, time.Now().Add(time.Hour)); err != nil || len(got) != 0 {
		t.Fatalf("ListRecordChanges since now+1h = %+v err=%v, want empty", got, err)
	}
}

func TestRecordChangesPruneAndCascade(t *testing.T) {
	st, ctx := newTestStore(t), context.Background()
	s1 := mustCreateStream(t, st, "Desk 1", "s-rc0001")
	s2 := mustCreateStream(t, st, "Desk 2", "s-rc0002")
	for _, s := range []store.Stream{s1, s2} {
		if _, _, found, err := st.SetStreamRecordEnabled(ctx, s.ID, true); err != nil || !found {
			t.Fatalf("SetStreamRecordEnabled(%s): found=%v err=%v", s.Path, found, err)
		}
	}

	if err := st.PruneRecordChanges(ctx, time.Now().Add(-time.Hour)); err != nil {
		t.Fatalf("PruneRecordChanges(now-1h): %v", err)
	}
	if n1, n2 := countRecordChanges(t, st, s1.ID), countRecordChanges(t, st, s2.ID); n1 != 1 || n2 != 1 {
		t.Fatalf("rows after prune(now-1h) = %d, %d; want 1, 1", n1, n2)
	}
	if err := st.PruneRecordChanges(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("PruneRecordChanges(now+1h): %v", err)
	}
	if n := countRecordChanges(t, st, ""); n != 0 {
		t.Fatalf("rows after prune(now+1h) = %d, want 0", n)
	}

	if _, _, found, err := st.SetStreamRecordEnabled(ctx, s1.ID, false); err != nil || !found {
		t.Fatalf("SetStreamRecordEnabled(off): found=%v err=%v", found, err)
	}
	if n := countRecordChanges(t, st, s1.ID); n != 1 {
		t.Fatalf("rows after a new change = %d, want 1", n)
	}
	if found, err := st.DeleteStream(ctx, s1.ID); err != nil || !found {
		t.Fatalf("DeleteStream: found=%v err=%v", found, err)
	}
	if n := countRecordChanges(t, st, s1.ID); n != 0 {
		t.Fatalf("rows of the deleted stream = %d, want 0", n)
	}
}

// The toggle does not wait for an insert that references the stream (the
// foreign-key check holds FOR KEY SHARE on the stream row until it commits).
func TestSetStreamRecordEnabledLetsReferencesIn(t *testing.T) {
	st, ctx := newTestStore(t), context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-rc0003")
	tx, err := st.PoolForTest().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT 1 FROM streams WHERE id = $1::uuid FOR KEY SHARE`, s.ID); err != nil {
		t.Fatal(err)
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, _, found, err := st.SetStreamRecordEnabled(tctx, s.ID, true); err != nil || !found {
		t.Fatalf("toggle beside a key-share lock: found=%v err=%v", found, err)
	}
}
