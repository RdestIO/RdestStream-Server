package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

const testDeviceA = "dddd0000-0000-0000-0000-00000000000a"

func deviceRecordingFixture() *fakeStore {
	fs := teamsFixture()
	fs.devicesByHash = map[string]store.DeviceAuth{
		auth.HashToken("tok-a"): {DeviceID: testDeviceA, DeviceName: "Pixel 8", Stream: fs.streamByPath["s-aaa111"]},
	}
	return fs
}

func TestMeRecordingToggle(t *testing.T) {
	fake := &fakeMTXConfigAPI{paths: map[string]bool{}}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	fs := deviceRecordingFixture()
	cfg := testConfig()
	cfg.MediaMTXAPIURL = srv.URL
	h := New(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	hdr := map[string]string{"Authorization": "Bearer tok-a"}

	rec := doJSON(t, h, http.MethodPut, "/api/v1/devices/me/recording", map[string]any{"enabled": true}, hdr)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"record_enabled\":true}\n" {
		t.Fatalf("enable: %d %q", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		fake.mu.Lock()
		enabled := fake.paths["s-aaa111"]
		fake.mu.Unlock()
		if enabled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("mediamtx path config not applied; paths=%v", fake.paths)
		}
		time.Sleep(20 * time.Millisecond)
	}
	e := fs.lastAudit(t)
	wantDetails := map[string]any{"enabled": true, "device_name": "Pixel 8"}
	if e.ActorSub != "device:"+testDeviceA || e.Action != "stream.record" || e.Target != streamA || !reflect.DeepEqual(e.Details, wantDetails) {
		t.Fatalf("audit = %+v", e)
	}

	rec = doJSON(t, h, http.MethodPut, "/api/v1/devices/me/recording", map[string]any{"enabled": false}, hdr)
	if rec.Code != http.StatusOK || rec.Body.String() != "{\"record_enabled\":false}\n" {
		t.Fatalf("disable: %d %q", rec.Code, rec.Body.String())
	}
	if e := fs.lastAudit(t); e.Details["enabled"] != false {
		t.Fatalf("audit after disable = %+v", e)
	}
}

func TestMeRecordingErrors(t *testing.T) {
	h := newTestServer(deviceRecordingFixture())
	put := func(body any, hdr map[string]string) *httptest.ResponseRecorder {
		return doJSON(t, h, http.MethodPut, "/api/v1/devices/me/recording", body, hdr)
	}
	good := map[string]string{"Authorization": "Bearer tok-a"}

	for name, hdr := range map[string]map[string]string{
		"no header":     nil,
		"unknown token": {"Authorization": "Bearer nope"},
	} {
		rec := put(map[string]any{"enabled": true}, hdr)
		if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_token" {
			t.Fatalf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
	}
	rec := put(map[string]any{}, good)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_request" {
		t.Fatalf("empty object: %d %q", rec.Code, rec.Body.String())
	}
	for name, body := range map[string]any{"string enabled": map[string]any{"enabled": "yes"}, "not json": "not json"} {
		rec := put(body, good)
		if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_json" {
			t.Fatalf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
	}
}

func TestMeStateRecordEnabled(t *testing.T) {
	fs := &fakeStore{stateFound: true, stateRecordEnabled: true}
	h := newTestServer(fs)
	rec := doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil,
		map[string]string{"Authorization": "Bearer tok-a"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if string(body["record_enabled"]) != "true" || string(body["stop_requested_at"]) != "null" {
		t.Fatalf("body = %q", rec.Body.String())
	}
}

// TestMeRecordingTeamCap: LEAD_MAX_RECORDING_STREAMS_PER_TEAM applies to the
// device route too (a device's pairing does not record who created its
// PIN): switching on past the cap is 409 recording_limit_reached and stores
// nothing; switching off always works.
func TestMeRecordingTeamCap(t *testing.T) {
	fs := deviceRecordingFixture()
	other := store.Stream{ID: "eeee0000-0000-0000-0000-00000000000a", Name: "Desk 3", Path: "s-eee555", TeamID: strPtr(teamAID), RecordEnabled: true}
	fs.streams = append(fs.streams, store.StreamWithDevice{Stream: other, Team: &store.TeamRef{ID: teamAID, Name: "Team A"}})
	fs.streamByPath[other.Path] = other
	cfg := testConfig()
	cfg.LeadMaxRecordingStreamsPerTeam = 1
	_, h := newKickServer(t, cfg, fs, nil)
	hdr := map[string]string{"Authorization": "Bearer tok-a"}

	rec := doJSON(t, h, http.MethodPut, "/api/v1/devices/me/recording", map[string]any{"enabled": true}, hdr)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "recording_limit_reached" {
		t.Fatalf("enable past the cap: %d %q, want 409 recording_limit_reached", rec.Code, rec.Body.String())
	}
	if st, _, _ := fs.GetStreamByID(t.Context(), streamA); st.RecordEnabled {
		t.Fatal("a refused enable was stored")
	}
	if rec := doJSON(t, h, http.MethodPut, "/api/v1/devices/me/recording", map[string]any{"enabled": false}, hdr); rec.Code != http.StatusOK {
		t.Fatalf("disable: %d %q", rec.Code, rec.Body.String())
	}
}

// TestRecordingPausedShownToDeviceAndLead: while the free-space floor pauses
// recording, the device and the lead read record_enabled false through the
// fields they already read, and cannot switch recording on (409
// recording_paused, nothing stored); switching off is stored. Admin reads
// keep the stored flag (the admin stats carry recording_paused).
func TestRecordingPausedShownToDeviceAndLead(t *testing.T) {
	fs := deviceRecordingFixture()
	fs.users = map[string]store.User{"lead-1": {Sub: "lead-1", State: "active"}}
	fs.members[teamAID] = []store.TeamMemberDetail{{UserSub: "lead-1", Role: "lead", State: "active"}}
	if _, _, found, err := fs.SetStreamRecordEnabled(t.Context(), streamB, true); err != nil || !found {
		t.Fatalf("fixture: %v %v", found, err)
	}
	fs.stateFound, fs.stateRecordEnabled = true, true
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer, cfg.ZitadelClientID = iss.URL(), ""
	cfg.RecordingsDir = t.TempDir()
	cfg.RecordingsMinFreeMB = 1 << 30 // more than any test volume has free
	v, err := auth.NewVerifier(t.Context(), iss.URL(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	s, h := newKickServer(t, cfg, fs, v)
	s.reconcile.floor.check()
	if !s.reconcile.floor.paused() {
		t.Fatal("floor not paused")
	}
	dev := map[string]string{"Authorization": "Bearer tok-a"}
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}
	recordField := func(step string, rec *httptest.ResponseRecorder, path ...string) bool {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %q", step, rec.Code, rec.Body.String())
		}
		var m map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		for _, p := range path {
			m, _ = m[p].(map[string]any)
		}
		on, ok := m["record_enabled"].(bool)
		if !ok {
			t.Fatalf("%s: no record_enabled in %s", step, rec.Body.String())
		}
		return on
	}

	if recordField("device state", doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil, dev)) {
		t.Fatal("device state: record_enabled true while paused")
	}
	rec := doJSON(t, h, http.MethodPut, "/api/v1/devices/me/recording", map[string]any{"enabled": true}, dev)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "recording_paused" {
		t.Fatalf("device enable while paused: %d %q, want 409 recording_paused", rec.Code, rec.Body.String())
	}
	if st, _, _ := fs.GetStreamByID(t.Context(), streamA); st.RecordEnabled {
		t.Fatal("a refused device enable was stored")
	}
	stored, _, _, err := fs.SetStreamRecordEnabled(t.Context(), streamA, true)
	if err != nil {
		t.Fatal(err)
	}
	fs.touchStream, fs.touchFound = stored, true
	if recordField("device config", doJSON(t, h, http.MethodGet, "/api/v1/devices/me/config", nil, dev), "stream") {
		t.Fatal("device config: record_enabled true while paused")
	}
	if recordField("lead credentials", doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamAID+"/streams/"+streamA+"/credentials", nil, lead)) {
		t.Fatal("lead credentials: record_enabled true while paused")
	}
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/teams/"+teamAID+"/streams/"+streamA, map[string]any{"record_enabled": true}, lead)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "recording_paused" {
		t.Fatalf("lead enable while paused: %d %q, want 409 recording_paused", rec.Code, rec.Body.String())
	}
	if recordField("device disable", doJSON(t, h, http.MethodPut, "/api/v1/devices/me/recording", map[string]any{"enabled": false}, dev)) {
		t.Fatal("device disable answered true")
	}
	if st, _, _ := fs.GetStreamByID(t.Context(), streamA); st.RecordEnabled {
		t.Fatal("a disable while paused was not stored")
	}
	if !recordField("admin enable", doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamA, map[string]any{"record_enabled": true}, admin)) {
		t.Fatal("admin PATCH answers the stored flag, want true")
	}
}
