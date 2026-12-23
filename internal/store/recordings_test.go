package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func TestRecordingLabels(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	s1 := mustCreateStream(t, st, "Desk 1", "s-aaa111")
	s2 := mustCreateStream(t, st, "Desk 2", "s-bbb222")

	// Fractional-second timestamps must round-trip exactly (they are the
	// merge key against MediaMTX segment starts, microsecond precision).
	start := time.Date(2026, 7, 23, 6, 0, 0, 123456000, time.UTC)

	if err := st.SetRecordingLabels(ctx, s1.ID, []time.Time{start}, "Morning test"); err != nil {
		t.Fatalf("SetRecordingLabels: %v", err)
	}
	labels, err := st.ListRecordingLabels(ctx, s1.ID)
	if err != nil || len(labels) != 1 {
		t.Fatalf("ListRecordingLabels = %+v err=%v", labels, err)
	}
	if !labels[0].StartTS.Equal(start) || labels[0].Name != "Morning test" {
		t.Fatalf("label = %+v, want start %v name %q", labels[0], start, "Morning test")
	}

	// Upsert overwrites in place.
	if err := st.SetRecordingLabels(ctx, s1.ID, []time.Time{start}, "Night shift"); err != nil {
		t.Fatalf("SetRecordingLabels overwrite: %v", err)
	}
	if labels, _ = st.ListRecordingLabels(ctx, s1.ID); len(labels) != 1 || labels[0].Name != "Night shift" {
		t.Fatalf("labels after overwrite = %+v", labels)
	}

	// Labels are per stream.
	if labels, _ = st.ListRecordingLabels(ctx, s2.ID); len(labels) != 0 {
		t.Fatalf("labels of other stream = %+v", labels)
	}

	// Delete is idempotent.
	for i := 0; i < 2; i++ {
		if err := st.DeleteRecordingLabels(ctx, s1.ID, []time.Time{start}); err != nil {
			t.Fatalf("DeleteRecordingLabels #%d: %v", i+1, err)
		}
	}
	if labels, _ = st.ListRecordingLabels(ctx, s1.ID); len(labels) != 0 {
		t.Fatalf("labels after delete = %+v", labels)
	}
}

func TestRecordingLabelsPruneAndCascade(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	s1 := mustCreateStream(t, st, "Desk 1", "s-aaa111")
	s2 := mustCreateStream(t, st, "Desk 2", "s-bbb222")

	old := time.Now().Add(-40 * 24 * time.Hour).UTC()
	fresh := time.Now().Add(-time.Hour).UTC()
	if err := st.SetRecordingLabels(ctx, s1.ID, []time.Time{old}, "Old"); err != nil {
		t.Fatalf("SetRecordingLabels old: %v", err)
	}
	if err := st.SetRecordingLabels(ctx, s1.ID, []time.Time{fresh}, "Fresh"); err != nil {
		t.Fatalf("SetRecordingLabels fresh: %v", err)
	}
	if err := st.SetRecordingLabels(ctx, s2.ID, []time.Time{fresh}, "Other"); err != nil {
		t.Fatalf("SetRecordingLabels s2: %v", err)
	}

	// Prune drops only labels older than the cutoff, across streams.
	if err := st.PruneRecordingLabels(ctx, time.Now().Add(-31*24*time.Hour)); err != nil {
		t.Fatalf("PruneRecordingLabels: %v", err)
	}
	if labels, _ := st.ListRecordingLabels(ctx, s1.ID); len(labels) != 1 || labels[0].Name != "Fresh" {
		t.Fatalf("s1 labels after prune = %+v", labels)
	}
	if labels, _ := st.ListRecordingLabels(ctx, s2.ID); len(labels) != 1 {
		t.Fatalf("s2 labels after prune = %+v", labels)
	}

	// Deleting the stream cascades its labels.
	if found, err := st.DeleteStream(ctx, s1.ID); err != nil || !found {
		t.Fatalf("DeleteStream: found=%v err=%v", found, err)
	}
	if labels, _ := st.ListRecordingLabels(ctx, s1.ID); len(labels) != 0 {
		t.Fatalf("labels survived stream delete: %+v", labels)
	}

	// Unknown stream id → ErrStreamNotFound (FK violation surfaced).
	if err := st.SetRecordingLabels(ctx, "99999999-9999-9999-9999-999999999999", []time.Time{fresh}, "x"); !errors.Is(err, store.ErrStreamNotFound) {
		t.Fatalf("SetRecordingLabels on missing stream: err=%v, want ErrStreamNotFound", err)
	}
}

func TestRecordingLabelsMany(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s1 := mustCreateStream(t, st, "Desk 1", "s-aaa111")
	base := time.Date(2026, 12, 16, 9, 0, 0, 123456000, time.UTC)
	starts := []time.Time{base, base.Add(61*time.Second + 250*time.Microsecond), base.Add(2 * time.Minute)}

	names := func() map[int64]string {
		t.Helper()
		labels, err := st.ListRecordingLabels(ctx, s1.ID)
		if err != nil {
			t.Fatalf("ListRecordingLabels: %v", err)
		}
		out := map[int64]string{}
		for _, l := range labels {
			out[l.StartTS.UnixNano()] = l.Name
		}
		return out
	}
	for _, name := range []string{"Night shift", "Morning test"} {
		if err := st.SetRecordingLabels(ctx, s1.ID, starts, name); err != nil {
			t.Fatalf("SetRecordingLabels %q: %v", name, err)
		}
		got := names()
		if len(got) != 3 {
			t.Fatalf("after %q: %d rows %v, want 3", name, len(got), got)
		}
		for _, s := range starts {
			if got[s.UnixNano()] != name {
				t.Fatalf("after %q: row %v = %q", name, s, got[s.UnixNano()])
			}
		}
	}
	if err := st.DeleteRecordingLabels(ctx, s1.ID, starts); err != nil {
		t.Fatalf("DeleteRecordingLabels: %v", err)
	}
	if got := names(); len(got) != 0 {
		t.Fatalf("after delete: %v, want no rows", got)
	}
	if err := st.SetRecordingLabels(ctx, "99999999-9999-9999-9999-999999999999", starts, "x"); !errors.Is(err, store.ErrStreamNotFound) {
		t.Fatalf("SetRecordingLabels on missing stream: err=%v, want ErrStreamNotFound", err)
	}
}
