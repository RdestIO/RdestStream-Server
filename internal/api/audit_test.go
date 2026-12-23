package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func seedAudit(f *fakeStore, n int, action string) {
	for i := 0; i < n; i++ {
		_ = f.AppendAudit(context.Background(), "admin-1", action, "t-1", map[string]any{"i": i})
	}
}

func TestAdminAuditEndpoint(t *testing.T) {
	fs := &fakeStore{}
	seedAudit(fs, 3, "team.create")
	seedAudit(fs, 2, "stream.delete")
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/audit?limit=2", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Entries []struct {
			ID       int64          `json:"id"`
			At       string         `json:"at"`
			ActorSub string         `json:"actor_sub"`
			Action   string         `json:"action"`
			Target   string         `json:"target"`
			Details  map[string]any `json:"details"`
		} `json:"entries"`
		NextBefore *int64 `json:"next_before"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Entries) != 2 || resp.Entries[0].Action != "stream.delete" || resp.NextBefore == nil {
		t.Fatalf("page1 = %+v", resp)
	}
	if resp.Entries[0].At == "" || resp.Entries[0].Details == nil {
		t.Fatalf("entry shape = %+v", resp.Entries[0])
	}

	// Cursor walks the whole log; the last page has next_before null.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/audit?limit=10&before=3", nil, adm)
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Entries) != 2 || resp.NextBefore != nil {
		t.Fatalf("page2 = %+v err %v", resp, err)
	}

	// Filters pass through.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/audit?action=team", nil, adm)
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Entries) != 3 {
		t.Fatalf("action filter = %+v err %v", resp, err)
	}
	from := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/audit?from="+from, nil, adm)
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Entries) != 0 {
		t.Fatalf("from filter = %+v err %v", resp, err)
	}

	// Bad params.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/audit?from=yesterday", nil, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_time" {
		t.Fatalf("bad from: %d %q", rec.Code, rec.Body.String())
	}

	// requireAdmin.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/audit", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", rec.Code)
	}
}

func TestMutationsWriteAudit(t *testing.T) {
	fs := teamsFixture()
	fs.users = map[string]store.User{"u-ok": {Sub: "u-ok", DisplayName: "Olive", State: "active"}}
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	// team.create
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/teams", map[string]string{"name": "Team C"}, adm)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create team: %d", rec.Code)
	}
	e := fs.lastAudit(t)
	if e.Action != "team.create" || e.ActorSub != "static-admin" || e.Details["name"] != "Team C" || e.Target == "" {
		t.Fatalf("team.create audit = %+v", e)
	}

	// team.rename + team.recolor
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+teamAID, map[string]string{"name": "Team A2"}, adm)
	if rec.Code != http.StatusOK || fs.lastAudit(t).Action != "team.rename" {
		t.Fatalf("rename audit = %+v (%d)", fs.lastAudit(t), rec.Code)
	}
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+teamAID, map[string]string{"color": "#112233"}, adm)
	if rec.Code != http.StatusOK || fs.lastAudit(t).Action != "team.recolor" || fs.lastAudit(t).Details["color"] != "#112233" {
		t.Fatalf("recolor audit = %+v", fs.lastAudit(t))
	}

	// member add (single) + batch + remove
	rec = doJSON(t, h, http.MethodPut, "/api/v1/admin/teams/"+teamAID+"/members", map[string]any{"user_sub": "u-ok", "role": "lead"}, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("add member: %d", rec.Code)
	}
	e = fs.lastAudit(t)
	if e.Action != "team.member.add" || e.Target != "u-ok" || e.Details["role"] != "lead" || e.Details["team_id"] != teamAID {
		t.Fatalf("member.add audit = %+v", e)
	}
	before := len(fs.auditLog)
	rec = doJSON(t, h, http.MethodPut, "/api/v1/admin/teams/"+teamBID+"/members",
		map[string]any{"members": []map[string]any{{"user_sub": "u-ok"}, {"user_sub": "ghost"}}}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch: %d", rec.Code)
	}
	if len(fs.auditLog) != before+1 { // only the added one, not the failed one
		t.Fatalf("batch audit entries = %d, want %d", len(fs.auditLog), before+1)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/teams/"+teamAID+"/members/u-ok", nil, adm)
	if rec.Code != http.StatusNoContent || fs.lastAudit(t).Action != "team.member.remove" {
		t.Fatalf("member.remove audit = %+v", fs.lastAudit(t))
	}

	// stream.assign / unassign / record / delete / stop
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamNT, map[string]any{"team_id": teamAID}, adm)
	if rec.Code != http.StatusOK || fs.lastAudit(t).Action != "stream.assign" {
		t.Fatalf("assign audit = %+v", fs.lastAudit(t))
	}
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamNT, map[string]any{"team_id": nil}, adm)
	if rec.Code != http.StatusOK || fs.lastAudit(t).Action != "stream.unassign" {
		t.Fatalf("unassign audit = %+v", fs.lastAudit(t))
	}
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamNT, map[string]any{"record_enabled": true}, adm)
	if rec.Code != http.StatusOK || fs.lastAudit(t).Action != "stream.record" || fs.lastAudit(t).Details["enabled"] != true {
		t.Fatalf("record audit = %+v", fs.lastAudit(t))
	}
	fs.stopHasDevice = true
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/streams/"+streamA+"/stop", nil, adm)
	if rec.Code != http.StatusNoContent || fs.lastAudit(t).Action != "stream.stop" {
		t.Fatalf("stop audit = %+v", fs.lastAudit(t))
	}
	fs.deleteFound = true
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/streams/"+streamA, nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete stream: %d", rec.Code)
	}
	e = fs.lastAudit(t)
	if e.Action != "stream.delete" || e.Details["name"] != "Desk 1" {
		t.Fatalf("stream.delete audit = %+v", e)
	}

	// Failed mutation writes NO audit entry.
	before = len(fs.auditLog)
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+teamAID, map[string]string{"name": ""}, adm)
	if rec.Code != http.StatusBadRequest || len(fs.auditLog) != before {
		t.Fatalf("failed mutation audited: %d entries (status %d)", len(fs.auditLog)-before, rec.Code)
	}
}

// TestAuditSurvivesCancelledRequestContext ensures the audit write is not
// tied to the request context's lifetime: a client that cancels the request
// (e.g. by dropping the connection) right after the mutation commits must
// not be able to evade the audit log. fakeStore.AppendAudit rejects an
// already-cancelled context, so this exercises the server's use of
// context.WithoutCancel in (*server).audit — without it, the mutation would
// still succeed but the audit append would silently fail.
func TestAuditSurvivesCancelledRequestContext(t *testing.T) {
	fs := &fakeStore{}
	h := newTestServer(fs)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/teams", strings.NewReader(`{"name":"Team X"}`))
	req.Header.Set("Authorization", "Bearer test-admin-token")
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(ctx)
	cancel() // client dropped the connection before the handler ever ran

	before := len(fs.auditLog)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code < 200 || rec.Code >= 300 {
		t.Fatalf("mutation status = %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != before+1 {
		t.Fatalf("audit entries = %d, want %d (audit append must survive a cancelled request context)", len(fs.auditLog), before+1)
	}
}
