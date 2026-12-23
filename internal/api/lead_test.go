package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// leadFixture: team A with lead "lead-1" and member "member-1"; team B with
// member "member-2"; cached users for validation and the picker.
//
// u-new/u-new-other/u-new-legacy exist specifically to exercise the picker's
// invited_by scoping (GET /api/v1/users, TestLeadUserPicker): all three
// match the query "new" used there, but only u-new was invited by lead-1 —
// u-new-other was invited by a different lead, and u-new-legacy predates the
// feature (empty invited_by, the zero value). Only u-new must ever surface
// in lead-1's picker.
func leadFixture() *fakeStore {
	fs := teamsFixture()
	fs.users = map[string]store.User{
		"lead-1":       {Sub: "lead-1", DisplayName: "Lena Lead", Email: "lena@x", State: "active"},
		"member-1":     {Sub: "member-1", DisplayName: "Mark Member", Email: "mark@x", State: "active"},
		"u-new":        {Sub: "u-new", DisplayName: "New Person", Email: "new@x", State: "active", InvitedBy: "lead-1"},
		"u-new-other":  {Sub: "u-new-other", DisplayName: "New Person Other Lead", Email: "new-other@x", State: "active", InvitedBy: "lead-9"},
		"u-new-legacy": {Sub: "u-new-legacy", DisplayName: "New Person Before Feature", Email: "new-legacy@x", State: "active"},
		"u-gone":       {Sub: "u-gone", DisplayName: "Ghost", Email: "ghost@x", State: "deleted"},
	}
	fs.members[teamAID] = []store.TeamMemberDetail{
		{UserSub: "lead-1", Role: "lead", DisplayName: "Lena Lead", Email: "lena@x", State: "active"},
		{UserSub: "member-1", Role: "member", DisplayName: "Mark Member", Email: "mark@x", State: "active"},
	}
	return fs
}

func TestLeadTeamDetailAccess(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	tok := func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}

	// Lead sees the team + members with roles.
	rec := doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamAID, nil, tok("lead-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("lead: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Team    struct{ ID, Name string }
		Members []struct {
			UserSub string `json:"user_sub"`
			Role    string `json:"role"`
		} `json:"members"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Members) != 2 {
		t.Fatalf("resp = %+v err %v", resp, err)
	}

	// Plain member, stranger, and lead-of-nothing → 403 not_team_lead.
	for _, sub := range []string{"member-1", "stranger"} {
		rec = doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamAID, nil, tok(sub))
		if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
			t.Fatalf("%s: %d %q", sub, rec.Code, rec.Body.String())
		}
	}
	// Lead of team A is not lead of team B.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamBID, nil, tok("lead-1"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-team: %d", rec.Code)
	}
	// Unknown team → 404.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/teams/99999999-9999-9999-9999-999999999999", nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing team: %d", rec.Code)
	}
}

func TestLeadMemberMutations(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/members"

	// Add a cached active user; role forced to member even if body says lead.
	rec := doJSON(t, h, http.MethodPut, url, map[string]any{"user_sub": "u-new", "role": "lead"}, lead)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("add: %d %q", rec.Code, rec.Body.String())
	}
	role, found, _ := fs.GetTeamMemberRole(context.Background(), teamAID, "u-new")
	if !found || role != "member" {
		t.Fatalf("added role = %q/%v", role, found)
	}
	e := fs.lastAudit(t)
	if e.Action != "team.member.add" || e.ActorSub != "lead-1" || e.Target != "u-new" {
		t.Fatalf("audit = %+v", e)
	}

	// Unknown/deleted sub → 404; no force escape hatch for leads.
	for _, body := range []map[string]any{{"user_sub": "nobody"}, {"user_sub": "u-gone"}, {"user_sub": "nobody", "force": true}} {
		rec = doJSON(t, h, http.MethodPut, url, body, lead)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "unknown_user" {
			t.Fatalf("%v: %d %q", body, rec.Code, rec.Body.String())
		}
	}

	// Remove a member: ok + audited. Removing a lead: 403. Non-member: 204 no audit.
	rec = doJSON(t, h, http.MethodDelete, url+"/member-1", nil, lead)
	if rec.Code != http.StatusNoContent || fs.lastAudit(t).Action != "team.member.remove" {
		t.Fatalf("remove: %d audit=%+v", rec.Code, fs.lastAudit(t))
	}
	rec = doJSON(t, h, http.MethodDelete, url+"/lead-1", nil, lead)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "cannot_remove_lead" {
		t.Fatalf("remove lead: %d %q", rec.Code, rec.Body.String())
	}
	before := len(fs.auditLog)
	rec = doJSON(t, h, http.MethodDelete, url+"/ghost-9", nil, lead)
	if rec.Code != http.StatusNoContent || len(fs.auditLog) != before {
		t.Fatalf("ghost remove: %d audit+%d", rec.Code, len(fs.auditLog)-before)
	}

	// Non-lead cannot mutate.
	member := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})}
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"user_sub": "u-new"}, member)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member add: %d", rec.Code)
	}
}

// TestLeadUserPicker also covers the invited_by scoping the picker gained:
// of the three users matching q=new (see leadFixture), only u-new was
// invited by lead-1 — the other two (invited by a different lead, and a
// legacy empty invited_by) must never surface here, even though they match the
// search term and are otherwise indistinguishable (active, right name).
func TestLeadUserPicker(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	tok := func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}

	rec := doJSON(t, h, http.MethodGet, "/api/v1/users?q=new", nil, tok("lead-1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("picker: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Users []map[string]any `json:"users"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Users) != 1 {
		t.Fatalf("resp = %+v err %v, want exactly u-new (invited_by scoping)", resp, err)
	}
	u := resp.Users[0]
	if u["sub"] != "u-new" || u["display_name"] != "New Person" || u["email"] != "new@x" {
		t.Fatalf("user = %+v", u)
	}
	for _, forbidden := range []string{"is_admin", "blocked", "teams", "state", "synced_at", "username", "invited_by"} {
		if _, ok := u[forbidden]; ok {
			t.Fatalf("field %s leaked to lead picker", forbidden)
		}
	}
	// Deleted users never listed.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/users?q=ghost", nil, tok("lead-1"))
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Users) != 0 {
		t.Fatalf("deleted leaked: %+v", resp.Users)
	}
	// Each of the two scoped-out users individually: invisible even under a
	// query that matches only them (not just outnumbered in a shared query).
	for _, q := range []string{"other", "before"} {
		rec = doJSON(t, h, http.MethodGet, "/api/v1/users?q="+q, nil, tok("lead-1"))
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		if rec.Code != http.StatusOK || len(resp.Users) != 0 {
			t.Fatalf("q=%s: %d %+v, want 0 results (not invited by lead-1)", q, rec.Code, resp.Users)
		}
	}
	// Non-lead → 403.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/users?q=x", nil, tok("member-1"))
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
		t.Fatalf("member picker: %d %q", rec.Code, rec.Body.String())
	}
}

// TestLeadEndpointsRejectAdmins guards the ruling that the global admin role
// is NOT exempt on lead self-service routes: authorization is purely
// per-team ("is this sub recorded as lead of THIS team"), so neither a JWT
// carrying the Zitadel "admin" project role nor the static ADMIN_TOKEN gets
// a pass here unless that subject is also a recorded lead.
func TestLeadEndpointsRejectAdmins(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)

	// (a) JWT admin: role "admin", subject is not a lead of any team.
	adminJWT := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{
		Subject: "admin-jwt", Roles: []string{"admin"},
	})}
	// (b) static ADMIN_TOKEN — maps to subject "static-admin", also not a lead.
	staticAdmin := map[string]string{"Authorization": "Bearer test-admin-token"}

	for name, hdr := range map[string]map[string]string{"jwt-admin": adminJWT, "static-admin": staticAdmin} {
		rec := doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamAID, nil, hdr)
		if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
			t.Fatalf("%s GET team: %d %q", name, rec.Code, rec.Body.String())
		}
		rec = doJSON(t, h, http.MethodPut, "/api/v1/teams/"+teamAID+"/members",
			map[string]any{"user_sub": "u-new"}, hdr)
		if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
			t.Fatalf("%s PUT members: %d %q", name, rec.Code, rec.Body.String())
		}
	}
}

func TestAdminSetMemberRole(t *testing.T) {
	fs := leadFixture()
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}
	url := "/api/v1/admin/teams/" + teamAID + "/members/member-1"

	rec := doJSON(t, h, http.MethodPatch, url, map[string]string{"role": "lead"}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("promote: %d %q", rec.Code, rec.Body.String())
	}
	var mb struct {
		UserSub string `json:"user_sub"`
		Role    string `json:"role"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &mb); err != nil || mb.Role != "lead" || mb.UserSub != "member-1" {
		t.Fatalf("body = %+v err %v", mb, err)
	}
	e := fs.lastAudit(t)
	if e.Action != "team.member.role" || e.Target != "member-1" || e.Details["role"] != "lead" {
		t.Fatalf("audit = %+v", e)
	}

	rec = doJSON(t, h, http.MethodPatch, url, map[string]string{"role": "boss"}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_role" {
		t.Fatalf("bad role: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+teamAID+"/members/ghost", map[string]string{"role": "lead"}, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "member_not_found" {
		t.Fatalf("ghost: %d %q", rec.Code, rec.Body.String())
	}
}

// TestLeadAddMemberRejectsUserNotInvitedByCaller: a lead adds only users they
// invited, the same scope as the picker. A sub read elsewhere (another
// lead's invitee, a legacy account, an admin's sub from added_by) is the
// same 404 as an unknown one.
func TestLeadAddMemberRejectsUserNotInvitedByCaller(t *testing.T) {
	fs := leadFixture()
	fs.users["admin-1"] = store.User{Sub: "admin-1", DisplayName: "Ada Admin", Email: "ada@x", State: "active", IsAdmin: true}
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/members"

	for _, sub := range []string{"u-new-other", "u-new-legacy", "admin-1", "member-1"} {
		rec := doJSON(t, h, http.MethodPut, url, map[string]any{"user_sub": sub}, lead)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "unknown_user" {
			t.Fatalf("%s: %d %q, want 404 unknown_user", sub, rec.Code, rec.Body.String())
		}
		if role, found, _ := fs.GetTeamMemberRole(context.Background(), teamAID, sub); sub != "member-1" && found {
			t.Fatalf("%s added as %q", sub, role)
		}
	}
	if rec := doJSON(t, h, http.MethodPut, url, map[string]any{"user_sub": "u-new"}, lead); rec.Code != http.StatusNoContent {
		t.Fatalf("own invitee: %d %q", rec.Code, rec.Body.String())
	}
}

// TestLeadTeamDetailHidesAddedBy: added_by names whoever added a member,
// often an admin; a lead's view of the team carries no subs but the
// members' own.
func TestLeadTeamDetailHidesAddedBy(t *testing.T) {
	fs := leadFixture()
	fs.members[teamAID][0].AddedBy = "admin-1"
	fs.members[teamAID][1].AddedBy = "lead-1"
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}

	rec := doJSON(t, h, http.MethodGet, "/api/v1/teams/"+teamAID, nil, lead)
	if rec.Code != http.StatusOK {
		t.Fatalf("lead detail: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Members []map[string]any `json:"members"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Members) != 2 {
		t.Fatalf("resp = %+v err %v", resp, err)
	}
	for _, m := range resp.Members {
		if _, ok := m["added_by"]; ok {
			t.Fatalf("added_by sent to a lead: %+v", m)
		}
	}
	// The admin's team detail keeps it.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/teams/"+teamAID, nil, map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"added_by":"admin-1"`) {
		t.Fatalf("admin detail: %d %q", rec.Code, rec.Body.String())
	}
}
