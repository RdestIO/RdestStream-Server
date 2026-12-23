package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// mustPairDevice pairs a device with tokenHash to the stream via CreatePin +
// RedeemPin.
func mustPairDevice(t *testing.T, st *store.Store, streamID, pin, tokenHash string) {
	t.Helper()
	ctx := context.Background()
	ok, err := st.CreatePin(ctx, streamID, pin, time.Now().Add(10*time.Minute))
	if err != nil || !ok {
		t.Fatalf("CreatePin: ok=%v err=%v", ok, err)
	}
	if _, err := st.RedeemPin(ctx, pin, tokenHash, "Pixel"); err != nil {
		t.Fatalf("RedeemPin: %v", err)
	}
}

func mustStopState(t *testing.T, st *store.Store, path string) store.StopState {
	t.Helper()
	states, err := st.GetStopStates(context.Background(), []string{path})
	if err != nil {
		t.Fatalf("GetStopStates: %v", err)
	}
	s, ok := states[path]
	if !ok {
		t.Fatalf("GetStopStates: no entry for %q", path)
	}
	return s
}

func TestMarkPublishedClearsReason(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-stop111")

	if err := st.SetStopReason(ctx, s.ID, "device_stop"); err != nil {
		t.Fatalf("SetStopReason: %v", err)
	}
	if got := mustStopState(t, st, s.Path); got.Reason == nil || *got.Reason != "device_stop" || got.ReasonAt == nil {
		t.Fatalf("after SetStopReason: %+v", got)
	}

	if err := st.MarkPublished(ctx, s.Path); err != nil {
		t.Fatalf("MarkPublished: %v", err)
	}
	states, err := st.GetStopStates(ctx, []string{s.Path, "s-unknown"})
	if err != nil {
		t.Fatalf("GetStopStates: %v", err)
	}
	if len(states) != 1 {
		t.Fatalf("GetStopStates: %d entries, want 1 (unknown path skipped)", len(states))
	}
	got := states[s.Path]
	if got.Reason != nil || got.ReasonAt != nil || got.LastPublishAt == nil {
		t.Fatalf("after MarkPublished: %+v", got)
	}
}

// mustPublish runs MarkPublished and returns the stored last_publish_at.
func mustPublish(t *testing.T, st *store.Store, path string) time.Time {
	t.Helper()
	if err := st.MarkPublished(context.Background(), path); err != nil {
		t.Fatalf("MarkPublished: %v", err)
	}
	got := mustStopState(t, st, path)
	if got.LastPublishAt == nil {
		t.Fatal("LastPublishAt = nil after MarkPublished")
	}
	return *got.LastPublishAt
}

func TestRecordDeviceStopWritesReason(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-stop222")
	const h = "hash-stop-writes"
	mustPairDevice(t, st, s.ID, "222222", h)

	stoppedAt := mustPublish(t, st, s.Path).Add(3 * time.Second)
	_, found, err := st.RecordDeviceStop(ctx, h, "panel_stop", stoppedAt)
	if err != nil || !found {
		t.Fatalf("RecordDeviceStop: found=%v err=%v", found, err)
	}

	got := mustStopState(t, st, s.Path)
	if got.Reason == nil || *got.Reason != "panel_stop" {
		t.Fatalf("Reason = %v, want panel_stop", got.Reason)
	}
	if got.ReasonAt == nil {
		t.Fatalf("ReasonAt = nil")
	}
	if d := got.ReasonAt.Sub(stoppedAt); d > time.Second || d < -time.Second {
		t.Fatalf("ReasonAt = %v, want ≈ %v", *got.ReasonAt, stoppedAt)
	}
}

func TestRecordDeviceStopIgnoresReportBeforeLastPublish(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-stop333")
	const h = "hash-stop-stale"
	mustPairDevice(t, st, s.ID, "333333", h)

	if err := st.MarkPublished(ctx, s.Path); err != nil {
		t.Fatalf("MarkPublished: %v", err)
	}
	_, found, err := st.RecordDeviceStop(ctx, h, "device_stop", time.Now().Add(-10*time.Second))
	if err != nil || !found {
		t.Fatalf("RecordDeviceStop: found=%v err=%v, want found=true", found, err)
	}
	if got := mustStopState(t, st, s.Path); got.Reason != nil {
		t.Fatalf("Reason = %q, want nil (report older than last publish)", *got.Reason)
	}
}

// A stop less than 2 s after the last publish is taken for the session
// before it (the report's transit delay can push its stopped_at past a quick
// restart's publish); from 2 s on it is stored.
func TestRecordDeviceStopPublishMargin(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-stop666")
	const h = "hash-stop-margin"
	mustPairDevice(t, st, s.ID, "666666", h)

	cases := []struct {
		after  time.Duration
		stored bool
	}{
		{time.Second, false},
		{2 * time.Second, true},
		{3 * time.Second, true},
	}
	for _, c := range cases {
		stoppedAt := mustPublish(t, st, s.Path).Add(c.after)
		if _, found, err := st.RecordDeviceStop(ctx, h, "device_stop", stoppedAt); err != nil || !found {
			t.Fatalf("publish+%v: RecordDeviceStop found=%v err=%v", c.after, found, err)
		}
		got := mustStopState(t, st, s.Path)
		if stored := got.Reason != nil; stored != c.stored {
			t.Fatalf("publish+%v: reason stored = %v, want %v (%+v)", c.after, stored, c.stored, got)
		}
		if c.stored && (got.ReasonAt == nil || !got.ReasonAt.Equal(stoppedAt)) {
			t.Fatalf("publish+%v: ReasonAt = %v, want %v", c.after, got.ReasonAt, stoppedAt)
		}
	}
}

func TestRecordDeviceStopUnknownToken(t *testing.T) {
	st := newTestStore(t)
	_, found, err := st.RecordDeviceStop(context.Background(), "hash-unknown", "device_stop", time.Now())
	if err != nil || found {
		t.Fatalf("RecordDeviceStop: found=%v err=%v, want found=false err=nil", found, err)
	}
}

// RecordDeviceStop returns the path and team of the device's stream, also
// when the report is skipped for the publish margin.
func TestRecordDeviceStopRef(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-ref333")
	const h = "hash-stop-ref"
	mustPairDevice(t, st, s.ID, "888999", h)

	ref, found, err := st.RecordDeviceStop(ctx, h, "device_stop", mustPublish(t, st, s.Path).Add(3*time.Second))
	if err != nil || !found {
		t.Fatalf("RecordDeviceStop: found=%v err=%v", found, err)
	}
	if ref.StreamPath != "s-ref333" || ref.TeamID != nil {
		t.Fatalf("without a team: %+v, want StreamPath s-ref333 and TeamID nil", ref)
	}

	team := mustSetTeam(t, st, s.ID, "Team A")
	ref, found, err = st.RecordDeviceStop(ctx, h, "device_stop", mustPublish(t, st, s.Path).Add(3*time.Second))
	if err != nil || !found {
		t.Fatalf("RecordDeviceStop: found=%v err=%v", found, err)
	}
	if ref.StreamPath != "s-ref333" || ref.TeamID == nil || *ref.TeamID != team.ID {
		t.Fatalf("with a team: StreamPath=%q TeamID=%v, want s-ref333 and %s", ref.StreamPath, ref.TeamID, team.ID)
	}

	// Inside the publish margin: not stored, same answer.
	ref, found, err = st.RecordDeviceStop(ctx, h, "panel_stop", mustPublish(t, st, s.Path).Add(time.Second))
	if err != nil || !found {
		t.Fatalf("skipped report: found=%v err=%v", found, err)
	}
	if ref.StreamPath != "s-ref333" || ref.TeamID == nil || *ref.TeamID != team.ID {
		t.Fatalf("skipped report: StreamPath=%q TeamID=%v, want s-ref333 and %s", ref.StreamPath, ref.TeamID, team.ID)
	}
	if got := mustStopState(t, st, s.Path); got.Reason != nil {
		t.Fatalf("skipped report stored reason %q", *got.Reason)
	}

	ref, found, err = st.RecordDeviceStop(ctx, "hash-unknown", "device_stop", time.Now())
	if err != nil || found || ref != (store.DeviceRef{}) {
		t.Fatalf("unknown token: ref=%+v found=%v err=%v, want zero ref, found=false, no error", ref, found, err)
	}
}

func TestUnpairDeviceWritesUnpaired(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-stop444")
	mustPairDevice(t, st, s.ID, "444444", "hash-stop-unpair")

	streams, err := st.ListStreams(ctx)
	if err != nil || len(streams) != 1 || streams[0].Device == nil {
		t.Fatalf("ListStreams = %+v err=%v", streams, err)
	}
	if _, found, err := st.UnpairDevice(ctx, streams[0].Device.ID, "pw-new"); err != nil || !found {
		t.Fatalf("UnpairDevice: found=%v err=%v", found, err)
	}

	got := mustStopState(t, st, s.Path)
	if got.Reason == nil || *got.Reason != "unpaired" || got.ReasonAt == nil {
		t.Fatalf("after UnpairDevice: %+v", got)
	}
}

func TestStopReasonCheckConstraint(t *testing.T) {
	st := newTestStore(t)
	s := mustCreateStream(t, st, "Desk 1", "s-stop555")
	if err := st.SetStopReason(context.Background(), s.ID, "no_signal"); err == nil {
		t.Fatalf("SetStopReason(no_signal): err = nil, want CHECK violation")
	}
}

func TestClearStopReasonIf(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-stop777")

	if err := st.SetStopReason(ctx, s.ID, "device_stop"); err != nil {
		t.Fatalf("SetStopReason: %v", err)
	}
	if err := st.ClearStopReasonIf(ctx, s.ID, "unpaired"); err != nil {
		t.Fatalf("ClearStopReasonIf(unpaired) on device_stop: %v", err)
	}
	if got := mustStopState(t, st, s.Path); got.Reason == nil || *got.Reason != "device_stop" || got.ReasonAt == nil {
		t.Fatalf("other reason: %+v, want device_stop kept", got)
	}

	if err := st.SetStopReason(ctx, s.ID, "unpaired"); err != nil {
		t.Fatalf("SetStopReason: %v", err)
	}
	if err := st.ClearStopReasonIf(ctx, s.ID, "unpaired"); err != nil {
		t.Fatalf("ClearStopReasonIf(unpaired): %v", err)
	}
	if got := mustStopState(t, st, s.Path); got.Reason != nil || got.ReasonAt != nil {
		t.Fatalf("matching reason: %+v, want both cleared", got)
	}

	if err := st.ClearStopReasonIf(ctx, "00000000-0000-0000-0000-000000000000", "unpaired"); err != nil {
		t.Fatalf("unknown stream: %v", err)
	}
}
