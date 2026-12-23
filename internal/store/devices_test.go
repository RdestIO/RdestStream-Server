package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// TestDeviceEndpointsReturnRecordEnabled guards that the queries backing the
// device endpoints (pair + GET /devices/me/config) carry record_enabled.
func TestDeviceEndpointsReturnRecordEnabled(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	s := mustCreateStream(t, st, "Desk 1", "s-rec111")
	if _, _, found, err := st.SetStreamRecordEnabled(ctx, s.ID, true); err != nil || !found {
		t.Fatalf("SetStreamRecordEnabled: found=%v err=%v", found, err)
	}
	ok, err := st.CreatePin(ctx, s.ID, "123456", time.Now().Add(10*time.Minute))
	if err != nil || !ok {
		t.Fatalf("CreatePin: ok=%v err=%v", ok, err)
	}

	const tokenHash = "hash-record-enabled"
	got, err := st.RedeemPin(ctx, "123456", tokenHash, "Pixel")
	if err != nil {
		t.Fatalf("RedeemPin: %v", err)
	}
	if !got.RecordEnabled {
		t.Fatalf("RedeemPin: RecordEnabled = false, want true")
	}

	got, found, err := st.TouchDeviceByTokenHash(ctx, tokenHash)
	if err != nil || !found {
		t.Fatalf("TouchDeviceByTokenHash: found=%v err=%v", found, err)
	}
	if !got.RecordEnabled {
		t.Fatalf("TouchDeviceByTokenHash: RecordEnabled = false, want true")
	}
}

func TestTouchDeviceAuth(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-auth111")
	mustPairDevice(t, st, s.ID, "111222", "hash-auth")

	got, found, err := st.TouchDeviceAuth(ctx, "hash-auth")
	if err != nil || !found {
		t.Fatalf("TouchDeviceAuth: found=%v err=%v", found, err)
	}
	if got.DeviceID == "" || got.DeviceName != "Pixel" || got.Stream.ID != s.ID || got.Stream.Path != "s-auth111" {
		t.Fatalf("TouchDeviceAuth = %+v", got)
	}

	_, found, err = st.TouchDeviceAuth(ctx, "hash-unknown")
	if err != nil || found {
		t.Fatalf("unknown token: found=%v err=%v, want found=false and no error", found, err)
	}
}

func TestTouchDeviceStateRecordEnabled(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-state111")
	mustPairDevice(t, st, s.ID, "333444", "hash-state")
	if _, _, found, err := st.SetStreamRecordEnabled(ctx, s.ID, true); err != nil || !found {
		t.Fatalf("SetStreamRecordEnabled: found=%v err=%v", found, err)
	}

	got, found, err := st.TouchDeviceState(ctx, "hash-state")
	if err != nil || !found {
		t.Fatalf("TouchDeviceState: found=%v err=%v", found, err)
	}
	if !got.RecordEnabled || got.StopRequestedAt != nil {
		t.Fatalf("TouchDeviceState = %+v, want RecordEnabled and no stop request", got)
	}

	if ok, err := st.SetDeviceStopRequested(ctx, s.ID); err != nil || !ok {
		t.Fatalf("SetDeviceStopRequested: ok=%v err=%v", ok, err)
	}
	got, _, err = st.TouchDeviceState(ctx, "hash-state")
	if err != nil || got.StopRequestedAt == nil {
		t.Fatalf("after stop request: %+v err=%v", got, err)
	}
}

// mustSetTeam creates a team and assigns the stream to it.
func mustSetTeam(t *testing.T, st *store.Store, streamID, teamName string) store.Team {
	t.Helper()
	ctx := context.Background()
	team, err := st.CreateTeam(ctx, teamName)
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	if _, _, found, err := st.SetStreamTeam(ctx, streamID, &team.ID); err != nil || !found {
		t.Fatalf("SetStreamTeam: found=%v err=%v", found, err)
	}
	return team
}

func TestTouchDeviceStateRef(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-ref111")
	mustPairDevice(t, st, s.ID, "555666", "hash-ref")

	got, found, err := st.TouchDeviceState(ctx, "hash-ref")
	if err != nil || !found {
		t.Fatalf("TouchDeviceState: found=%v err=%v", found, err)
	}
	if got.StreamPath != "s-ref111" || got.TeamID != nil {
		t.Fatalf("without a team: StreamPath=%q TeamID=%v, want s-ref111 and nil", got.StreamPath, got.TeamID)
	}

	team := mustSetTeam(t, st, s.ID, "Team A")
	got, _, err = st.TouchDeviceState(ctx, "hash-ref")
	if err != nil {
		t.Fatalf("TouchDeviceState: %v", err)
	}
	if got.StreamPath != "s-ref111" || got.TeamID == nil || *got.TeamID != team.ID {
		t.Fatalf("with a team: StreamPath=%q TeamID=%v, want s-ref111 and %s", got.StreamPath, got.TeamID, team.ID)
	}
}

// UnpairStreamDevice is the lead's unpair: scoped to the stream's team inside
// its own transaction, with the same credential effect as UnpairDevice.
func TestUnpairStreamDevice(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-lun111")
	team := mustSetTeam(t, st, s.ID, "Team A")
	other, err := st.CreateTeam(ctx, "Team B")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	mustPairDevice(t, st, s.ID, "121212", "hash-lun")
	paired, _, _ := st.GetStreamByPath(ctx, s.Path)

	if _, _, found, err := st.UnpairStreamDevice(ctx, s.ID, other.ID, "new-pass-other-team-1234"); err != nil || found {
		t.Fatalf("other team: found=%v err=%v, want not found", found, err)
	}
	if _, found, _ := st.TouchDeviceByTokenHash(ctx, "hash-lun"); !found {
		t.Fatal("an unpair scoped to another team removed the device")
	}
	if got, _, _ := st.GetStreamByPath(ctx, s.Path); got.PublishPass != paired.PublishPass {
		t.Fatal("an unpair scoped to another team rotated the publish password")
	}

	path, deviceID, found, err := st.UnpairStreamDevice(ctx, s.ID, team.ID, "new-pass-own-team-123456")
	if err != nil || !found || path != s.Path || deviceID == "" {
		t.Fatalf("own team: path=%q deviceID=%q found=%v err=%v", path, deviceID, found, err)
	}
	if _, found, _ := st.TouchDeviceByTokenHash(ctx, "hash-lun"); found {
		t.Fatal("device token still resolves after unpair")
	}
	got, _, _ := st.GetStreamByPath(ctx, s.Path)
	if got.PublishPass != "new-pass-own-team-123456" {
		t.Fatalf("publish pass = %q, want the rotated one", got.PublishPass)
	}
	if ss := mustStopState(t, st, s.Path); ss.Reason == nil || *ss.Reason != "unpaired" {
		t.Fatalf("stop reason = %v, want unpaired", ss.Reason)
	}

	if _, _, found, err := st.UnpairStreamDevice(ctx, s.ID, team.ID, "another-pass-12345678901"); err != nil || found {
		t.Fatalf("no device left: found=%v err=%v, want not found", found, err)
	}
	if got, _, _ := st.GetStreamByPath(ctx, s.Path); got.PublishPass != "new-pass-own-team-123456" {
		t.Fatal("unpair of a stream without a device rotated the password")
	}
}

func TestTouchDeviceByTokenHashTeam(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-ref222")
	mustPairDevice(t, st, s.ID, "777888", "hash-ref-team")

	got, found, err := st.TouchDeviceByTokenHash(ctx, "hash-ref-team")
	if err != nil || !found {
		t.Fatalf("TouchDeviceByTokenHash: found=%v err=%v", found, err)
	}
	if got.TeamID != nil {
		t.Fatalf("without a team: TeamID = %v, want nil", *got.TeamID)
	}

	team := mustSetTeam(t, st, s.ID, "Team A")
	got, _, err = st.TouchDeviceByTokenHash(ctx, "hash-ref-team")
	if err != nil {
		t.Fatalf("TouchDeviceByTokenHash: %v", err)
	}
	if got.TeamID == nil || *got.TeamID != team.ID {
		t.Fatalf("with a team: TeamID = %v, want %s", got.TeamID, team.ID)
	}
}
