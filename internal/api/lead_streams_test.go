package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
)

// leadStreamsFixture reuses leadFixture (team A: lead-1 lead + member-1
// member, owns streamA; team B: member-2 member, owns streamB; streamNT
// unassigned) unchanged — the team-lead stream endpoints need nothing extra
// beyond what leadFixture already wires (users cache, member roles, streams).
func leadStreamsFixture() *fakeStore {
	return leadFixture()
}

// --- POST /api/v1/teams/{id}/streams ---

func TestLeadCreateStream(t *testing.T) {
	fs := leadStreamsFixture()
	h, iss := newZitadelTestServer(t, fs)
	tok := func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}
	url := "/api/v1/teams/" + teamAID + "/streams"

	rec := doJSON(t, h, http.MethodPost, url, map[string]any{"name": "Desk Lead", "kind": "device"}, tok("lead-1"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		ID              string `json:"id"`
		Name            string `json:"name"`
		Kind            string `json:"kind"`
		PublishUsername string `json:"publish_username"`
		PublishPassword string `json:"publish_password"`
		Team            struct {
			ID string `json:"id"`
		} `json:"team"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Name != "Desk Lead" || resp.Kind != "device" {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.PublishPassword == "" || resp.PublishUsername == "" {
		t.Fatalf("missing publish credentials: %+v", resp)
	}
	if resp.Team.ID != teamAID {
		t.Fatalf("team.id = %q, want %q", resp.Team.ID, teamAID)
	}

	// Audit: actor is the lead automatically, team_id recorded in details.
	e := fs.lastAudit(t)
	if e.Action != "stream.create" || e.ActorSub != "lead-1" || e.Target != resp.ID {
		t.Fatalf("audit = %+v", e)
	}
	if e.Details["name"] != "Desk Lead" || e.Details["kind"] != "device" || e.Details["team_id"] != teamAID {
		t.Fatalf("audit details = %+v", e.Details)
	}

	// The fake registered the new stream so a follow-up credentials lookup
	// (same handler family) finds it.
	rec = doJSON(t, h, http.MethodGet, url+"/"+resp.ID+"/credentials", nil, tok("lead-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("follow-up credentials: %d %q", rec.Code, rec.Body.String())
	}
	var cred struct {
		PublishPassword string `json:"publish_password"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cred); err != nil || cred.PublishPassword != resp.PublishPassword {
		t.Fatalf("credentials = %+v err %v, want password %q", cred, err, resp.PublishPassword)
	}

	// Validation: identical to the admin create endpoint.
	rec = doJSON(t, h, http.MethodPost, url, map[string]any{"name": ""}, tok("lead-1"))
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_name" {
		t.Fatalf("empty name: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, url, map[string]any{"name": "X", "kind": "bogus"}, tok("lead-1"))
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_kind" {
		t.Fatalf("bad kind: %d %q", rec.Code, rec.Body.String())
	}

	// Unknown team → 404 (before any auth/lead check can leak a hint).
	rec = doJSON(t, h, http.MethodPost, "/api/v1/teams/99999999-9999-9999-9999-999999999999/streams",
		map[string]any{"name": "X"}, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "team_not_found" {
		t.Fatalf("unknown team: %d %q", rec.Code, rec.Body.String())
	}
}

// TestLeadStreamAuthMatrix exercises the shared authorization fence
// (requireLeadOwnedStream / requireTeamLead) across create + stop, per the
// approved design: lead of team A OK, plain member/stranger 403, neither a
// JWT admin role nor the static ADMIN_TOKEN is exempt (leadership is
// per-team, not global), and a stream that belongs to a different team is
// indistinguishable from an unknown stream id.
func TestLeadStreamAuthMatrix(t *testing.T) {
	fs := leadStreamsFixture()
	fs.stopHasDevice = true
	h, iss := newZitadelTestServer(t, fs)
	tok := func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}
	adminJWT := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{
		Subject: "admin-jwt", Roles: []string{"admin"},
	})}
	staticAdmin := map[string]string{"Authorization": "Bearer test-admin-token"}

	createURL := "/api/v1/teams/" + teamAID + "/streams"
	stopURL := "/api/v1/teams/" + teamAID + "/streams/" + streamA + "/stop"

	forbidden := map[string]map[string]string{
		"member":       tok("member-1"),
		"stranger":     tok("stranger"),
		"jwt-admin":    adminJWT,
		"static-admin": staticAdmin,
	}
	for name, hdr := range forbidden {
		rec := doJSON(t, h, http.MethodPost, createURL, map[string]any{"name": "X"}, hdr)
		if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
			t.Fatalf("%s create: %d %q", name, rec.Code, rec.Body.String())
		}
		rec = doJSON(t, h, http.MethodPost, stopURL, nil, hdr)
		if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
			t.Fatalf("%s stop: %d %q", name, rec.Code, rec.Body.String())
		}
	}

	// Lead of team A is not lead of team B: team B's own stream via A's path
	// (cross-team) → 404 stream_not_found, never revealing it exists.
	rec := doJSON(t, h, http.MethodPost, "/api/v1/teams/"+teamAID+"/streams/"+streamB+"/stop", nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("cross-team stop: %d %q", rec.Code, rec.Body.String())
	}
	// Unknown sid → 404 stream_not_found.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/teams/"+teamAID+"/streams/99999999-9999-9999-9999-999999999999/stop", nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("unknown sid: %d %q", rec.Code, rec.Body.String())
	}

	// Lead of team A, own stream → OK.
	rec = doJSON(t, h, http.MethodPost, createURL, map[string]any{"name": "X"}, tok("lead-1"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("lead create: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, stopURL, nil, tok("lead-1"))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("lead stop: %d %q", rec.Code, rec.Body.String())
	}
}

// --- GET /api/v1/teams/{id}/streams/{sid}/credentials ---

func TestLeadStreamCredentials(t *testing.T) {
	fs := leadStreamsFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}

	rec := doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamAID+"/streams/"+streamA+"/credentials", nil, lead)
	if rec.Code != http.StatusOK {
		t.Fatalf("credentials: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		ID   string `json:"id"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.ID != streamA || resp.Path != "s-aaa111" {
		t.Fatalf("resp = %+v err %v", resp, err)
	}
	// No audit for reads.
	if len(fs.auditLog) != 0 {
		t.Fatalf("read must not be audited: %+v", fs.auditLog)
	}

	// Cross-team: streamB does not belong to team A → 404, same as unknown.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamAID+"/streams/"+streamB+"/credentials", nil, lead)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("cross-team: %d %q", rec.Code, rec.Body.String())
	}
	// Unassigned stream via a team path → 404 stream_not_found.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamAID+"/streams/"+streamNT+"/credentials", nil, lead)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("unassigned: %d %q", rec.Code, rec.Body.String())
	}
}

// --- POST /api/v1/teams/{id}/streams/{sid}/pins ---

func TestLeadCreatePin(t *testing.T) {
	fs := leadStreamsFixture()
	fs.createPinFound = true
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/streams/" + streamA + "/pins"

	rec := doJSON(t, h, http.MethodPost, url, nil, lead)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create pin: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		PIN       string `json:"pin"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.PIN) != 6 || resp.ExpiresAt == "" {
		t.Fatalf("resp = %+v err %v", resp, err)
	}
	e := fs.lastAudit(t)
	if e.Action != "pin.create" || e.Target != streamA || e.ActorSub != "lead-1" {
		t.Fatalf("audit = %+v", e)
	}

	// Non-lead member → 403.
	member := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})}
	rec = doJSON(t, h, http.MethodPost, url, nil, member)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
		t.Fatalf("member: %d %q", rec.Code, rec.Body.String())
	}
}

// --- POST /api/v1/teams/{id}/streams/{sid}/stop ---

func TestLeadStopStream(t *testing.T) {
	fs := leadStreamsFixture()
	fs.stopHasDevice = true
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/streams/" + streamA + "/stop"

	rec := doJSON(t, h, http.MethodPost, url, nil, lead)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("stop: %d %q", rec.Code, rec.Body.String())
	}
	if fs.stopRequestedForID != streamA {
		t.Fatalf("SetDeviceStopRequested got %q, want %q", fs.stopRequestedForID, streamA)
	}
	e := fs.lastAudit(t)
	if e.Action != "stream.stop" || e.Target != streamA || e.ActorSub != "lead-1" {
		t.Fatalf("audit = %+v", e)
	}

	// No paired device → 409 no_device, and no new audit entry.
	fs.stopHasDevice = false
	before := len(fs.auditLog)
	rec = doJSON(t, h, http.MethodPost, url, nil, lead)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "no_device" {
		t.Fatalf("no device: %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != before {
		t.Fatalf("409 must not audit: log grew from %d to %d", before, len(fs.auditLog))
	}
}

// --- PATCH /api/v1/teams/{id}/streams/{sid} ---

func TestLeadPatchStreamRecord(t *testing.T) {
	fs := leadStreamsFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/streams/" + streamA

	rec := doJSON(t, h, http.MethodPatch, url, map[string]any{"record_enabled": true}, lead)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		RecordEnabled bool `json:"record_enabled"`
		Team          struct {
			ID string `json:"id"`
		} `json:"team"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.RecordEnabled || resp.Team.ID != teamAID {
		t.Fatalf("resp = %+v err %v", resp, err)
	}
	got, found, err := fs.GetStreamByID(context.Background(), streamA)
	if err != nil || !found || !got.RecordEnabled {
		t.Fatalf("stream after patch = %+v found=%v err=%v", got, found, err)
	}
	e := fs.lastAudit(t)
	if e.Action != "stream.record" || e.Target != streamA || e.Details["enabled"] != true {
		t.Fatalf("audit = %+v", e)
	}

	// Missing field → 400 invalid_request.
	rec = doJSON(t, h, http.MethodPatch, url, map[string]any{}, lead)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_request" {
		t.Fatalf("missing field: %d %q", rec.Code, rec.Body.String())
	}

	// Non-lead member → 403; cross-team stream → 404.
	member := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})}
	rec = doJSON(t, h, http.MethodPatch, url, map[string]any{"record_enabled": false}, member)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
		t.Fatalf("member: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/teams/"+teamAID+"/streams/"+streamB,
		map[string]any{"record_enabled": true}, lead)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("cross-team: %d %q", rec.Code, rec.Body.String())
	}
}

// --- DELETE /api/v1/teams/{id}/streams/{sid} ---

// TestLeadDeleteStream mirrors TestLeadStreamAuthMatrix for the delete
// endpoint: same guard order (requireLeadOwnedStream), same 403/404
// semantics, plus the admin-parity mutation itself (204, audited as
// stream.delete with {name, path}, actor the lead). The reconciler-kick
// side effect (s.reconcile.Kick(), same as admin's handleDeleteStream) is
// exercised for the PATCH record-toggle case only (TestReconcilerKickOnPatch,
// stage5_test.go) — fakeStore.DeleteStream is a scripted bool
// (f.deleteFound) that never actually removes the stream from
// f.streams/f.streamByPath, so ListRecordingPaths would see no change and a
// poll-based assertion here would prove nothing beyond what
// TestReconcilerKickOnPatch already covers for the Kick mechanism itself.
func TestLeadDeleteStream(t *testing.T) {
	fs := leadStreamsFixture()
	h, iss := newZitadelTestServer(t, fs)
	tok := func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}
	adminJWT := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{
		Subject: "admin-jwt", Roles: []string{"admin"},
	})}
	staticAdmin := map[string]string{"Authorization": "Bearer test-admin-token"}

	deleteURL := "/api/v1/teams/" + teamAID + "/streams/" + streamA

	// Non-leads (incl. both admin shapes) → 403, leadership is per-team.
	forbidden := map[string]map[string]string{
		"member":       tok("member-1"),
		"stranger":     tok("stranger"),
		"jwt-admin":    adminJWT,
		"static-admin": staticAdmin,
	}
	for name, hdr := range forbidden {
		rec := doJSON(t, h, http.MethodDelete, deleteURL, nil, hdr)
		if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
			t.Fatalf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("forbidden requests must not audit: %+v", fs.auditLog)
	}

	// Cross-team: streamB via team A's path → 404, identical to unknown.
	rec := doJSON(t, h, http.MethodDelete, "/api/v1/teams/"+teamAID+"/streams/"+streamB, nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("cross-team: %d %q", rec.Code, rec.Body.String())
	}
	// Unknown sid → 404.
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/teams/"+teamAID+"/streams/99999999-9999-9999-9999-999999999999", nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("unknown sid: %d %q", rec.Code, rec.Body.String())
	}
	// Unknown team → 404 (before any lead check can leak a hint).
	rec = doJSON(t, h, http.MethodDelete,
		"/api/v1/teams/99999999-9999-9999-9999-999999999999/streams/"+streamA, nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "team_not_found" {
		t.Fatalf("unknown team: %d %q", rec.Code, rec.Body.String())
	}

	// Lead of team A, own stream → 204, audited like the admin endpoint.
	fs.deleteFound = true
	rec = doJSON(t, h, http.MethodDelete, deleteURL, nil, tok("lead-1"))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("lead delete: %d %q", rec.Code, rec.Body.String())
	}
	e := fs.lastAudit(t)
	if e.Action != "stream.delete" || e.ActorSub != "lead-1" || e.Target != streamA {
		t.Fatalf("audit = %+v", e)
	}
	if e.Details["name"] != "Desk 1" || e.Details["path"] != "s-aaa111" {
		t.Fatalf("audit details = %+v", e.Details)
	}

	// Store-layer "not found" (e.g. concurrent admin delete between the
	// ownership check and this call) → 404, same as the admin endpoint.
	fs.deleteFound = false
	before := len(fs.auditLog)
	rec = doJSON(t, h, http.MethodDelete, deleteURL, nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("delete race: %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != before {
		t.Fatalf("404 must not audit: log grew from %d to %d", before, len(fs.auditLog))
	}
}
