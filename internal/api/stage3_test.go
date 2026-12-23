package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

const (
	teamAID  = "aaaaaaaa-0000-0000-0000-000000000001"
	teamBID  = "aaaaaaaa-0000-0000-0000-000000000002"
	streamA  = "11111111-1111-1111-1111-111111111111"
	streamB  = "22222222-2222-2222-2222-222222222222"
	streamNT = "33333333-3333-3333-3333-333333333333" // no team
)

func strPtr(s string) *string { return &s }

// teamsFixture: team A (member "member-1") owns streamA, team B owns streamB,
// streamNT is unassigned.
func teamsFixture() *fakeStore {
	sA := store.Stream{ID: streamA, Name: "Desk 1", Path: "s-aaa111", TeamID: strPtr(teamAID)}
	sB := store.Stream{ID: streamB, Name: "Desk 2", Path: "s-bbb222", TeamID: strPtr(teamBID)}
	sN := store.Stream{ID: streamNT, Name: "Storeroom", Path: "s-ccc333"}
	return &fakeStore{
		teams: []store.Team{
			{ID: teamAID, Name: "Team A"},
			{ID: teamBID, Name: "Team B"},
		},
		members: map[string][]store.TeamMemberDetail{
			teamAID: {{UserSub: "member-1", Role: "member"}},
			teamBID: {{UserSub: "member-2", Role: "member"}},
		},
		streams: []store.StreamWithDevice{
			{Stream: sA, Team: &store.TeamRef{ID: teamAID, Name: "Team A"}},
			{Stream: sB, Team: &store.TeamRef{ID: teamBID, Name: "Team B"}},
			{Stream: sN},
		},
		streamByPath: map[string]store.Stream{
			sA.Path: sA, sB.Path: sB, sN.Path: sN,
		},
	}
}

// --- GET /api/v1/me ---

// public_link_admin follows the users cache, as public view links do
// (publicViewOwnerAdmin): an admin role in the token without a cached admin
// row is not enough.
func TestMePublicLinkAdmin(t *testing.T) {
	fs := teamsFixture()
	h, iss := newZitadelTestServer(t, fs)
	get := func(token string) (isAdmin, linkAdmin bool) {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil,
			map[string]string{"Authorization": "Bearer " + token})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
		}
		var m struct {
			IsAdmin   bool  `json:"is_admin"`
			LinkAdmin *bool `json:"public_link_admin"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil || m.LinkAdmin == nil {
			t.Fatalf("body %q err %v, want public_link_admin", rec.Body.String(), err)
		}
		return m.IsAdmin, *m.LinkAdmin
	}
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})
	if isAdmin, link := get(admin); !isAdmin || link {
		t.Fatalf("admin without a cache row: is_admin %v public_link_admin %v, want true/false", isAdmin, link)
	}
	if err := fs.UpsertUsers(context.Background(), []store.User{{Sub: "admin-1", State: "active", IsAdmin: true}}, true); err != nil {
		t.Fatal(err)
	}
	if isAdmin, link := get(admin); !isAdmin || !link {
		t.Fatalf("admin with a cached admin row: is_admin %v public_link_admin %v, want true/true", isAdmin, link)
	}
	if _, link := get("test-admin-token"); !link {
		t.Fatal("static admin: public_link_admin false, want true")
	}
	if _, link := get(iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})); link {
		t.Fatal("member: public_link_admin true, want false")
	}
}

func TestMe(t *testing.T) {
	fs := teamsFixture()
	h, iss := newZitadelTestServer(t, fs)

	type meResp struct {
		Sub     string `json:"sub"`
		IsAdmin bool   `json:"is_admin"`
		Teams   []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Role string `json:"role"`
		} `json:"teams"`
	}
	get := func(token string) meResp {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil,
			map[string]string{"Authorization": "Bearer " + token})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
		}
		var m meResp
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return m
	}

	// Member of team A.
	m := get(iss.Mint(t, authtest.TokenOpts{Subject: "member-1"}))
	if m.Sub != "member-1" || m.IsAdmin || len(m.Teams) != 1 || m.Teams[0].ID != teamAID || m.Teams[0].Name != "Team A" ||
		m.Teams[0].Role != "member" {
		t.Fatalf("member /me = %+v", m)
	}

	// Stranger: no teams, teams must be [] (not null).
	m = get(iss.Mint(t, authtest.TokenOpts{Subject: "stranger"}))
	if m.Sub != "stranger" || m.IsAdmin || m.Teams == nil || len(m.Teams) != 0 {
		t.Fatalf("stranger /me = %+v", m)
	}

	// Static admin token: synthetic identity, is_admin, no teams.
	m = get("test-admin-token")
	if m.Sub != "static-admin" || !m.IsAdmin || m.Teams == nil || len(m.Teams) != 0 {
		t.Fatalf("static-admin /me = %+v", m)
	}

	// Zitadel admin role.
	m = get(iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}}))
	if !m.IsAdmin {
		t.Fatalf("admin /me = %+v", m)
	}

	// No token → 401.
	rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", rec.Code)
	}
}

func TestAddTeamMemberValidationAndBatch(t *testing.T) {
	fs := teamsFixture()
	fs.users = map[string]store.User{
		"u-ok":   {Sub: "u-ok", DisplayName: "Olive", State: "active"},
		"u-gone": {Sub: "u-gone", DisplayName: "Ghost", State: "deleted"},
	}
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}
	url := "/api/v1/admin/teams/" + teamAID + "/members"

	// Known active sub → 204; recorded with role and added_by.
	rec := doJSON(t, h, http.MethodPut, url, map[string]any{"user_sub": "u-ok", "role": "lead"}, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("add ok: %d %q", rec.Code, rec.Body.String())
	}
	ms, _ := fs.ListTeamMembersDetailed(context.Background(), teamAID)
	last := ms[len(ms)-1]
	if last.UserSub != "u-ok" || last.Role != "lead" || last.AddedBy != "static-admin" {
		t.Fatalf("member = %+v", last)
	}

	// Unknown sub → 404 unknown_user; deleted user → 404; force bypasses.
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"user_sub": "nobody"}, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "unknown_user" {
		t.Fatalf("unknown: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"user_sub": "u-gone"}, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "unknown_user" {
		t.Fatalf("deleted: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"user_sub": "nobody", "force": true}, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("force: %d %q", rec.Code, rec.Body.String())
	}

	// Invalid role → 400.
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{"user_sub": "u-ok", "role": "boss"}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_role" {
		t.Fatalf("bad role: %d %q", rec.Code, rec.Body.String())
	}

	// Batch: mixed result.
	rec = doJSON(t, h, http.MethodPut, url, map[string]any{
		"members": []map[string]any{{"user_sub": "u-ok"}, {"user_sub": "ghost"}},
	}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("batch: %d %q", rec.Code, rec.Body.String())
	}
	var out struct {
		Added  []string `json:"added"`
		Failed []struct {
			UserSub string `json:"user_sub"`
			Error   string `json:"error"`
		} `json:"failed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out.Added) != 1 || out.Added[0] != "u-ok" || len(out.Failed) != 1 || out.Failed[0].Error != "unknown_user" {
		t.Fatalf("batch out = %+v", out)
	}

	// Batch on a missing team → 404.
	rec = doJSON(t, h, http.MethodPut, "/api/v1/admin/teams/99999999-9999-9999-9999-999999999999/members",
		map[string]any{"members": []map[string]any{{"user_sub": "u-ok"}}}, adm)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing team: %d", rec.Code)
	}
}

func TestPatchTeamRename(t *testing.T) {
	fs := teamsFixture()
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+teamAID, map[string]string{"name": "Team A2"}, adm)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Team A2"`) {
		t.Fatalf("rename: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+teamAID, map[string]string{"name": "Team B"}, adm)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "team_exists" {
		t.Fatalf("dup: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+teamAID, map[string]string{"name": "  "}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_name" {
		t.Fatalf("empty: %d %q", rec.Code, rec.Body.String())
	}
	// name + color together.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/teams/"+teamAID,
		map[string]string{"name": "Team A3", "color": "#112233"}, adm)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"color":"#112233"`) {
		t.Fatalf("both: %d %q", rec.Code, rec.Body.String())
	}
}

func TestGetTeamMembersFromCache(t *testing.T) {
	fs := teamsFixture()
	fs.users = map[string]store.User{
		"member-1": {Sub: "member-1", DisplayName: "John Doe", Email: "john@example.com", State: "active"},
	}
	// Re-add member-1 so the fake picks up cache enrichment (fixture rows are static).
	fs.members[teamAID] = nil
	_ = fs.AddTeamMember(context.Background(), teamAID, "member-1", "member", "admin-x")

	h := newTestServer(fs)
	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/teams/"+teamAID, nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q", rec.Code, rec.Body.String())
	}
	var detail struct {
		Members []struct {
			UserSub     string `json:"user_sub"`
			DisplayName string `json:"display_name"`
			Email       string `json:"email"`
			Role        string `json:"role"`
			AddedAt     string `json:"added_at"`
			AddedBy     string `json:"added_by"`
			State       string `json:"state"`
		} `json:"members"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	m := detail.Members[0]
	if m.DisplayName != "John Doe" || m.Email != "john@example.com" || m.Role != "member" ||
		m.AddedBy != "admin-x" || m.AddedAt == "" || m.State != "active" {
		t.Fatalf("member = %+v", m)
	}
}

// --- GET /api/v1/streams visibility ---

func TestViewerStreamsVisibility(t *testing.T) {
	fs := teamsFixture()
	h, iss := newZitadelTestServer(t, fs)

	type listResp struct {
		Streams []struct {
			ID   string `json:"id"`
			Team *struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"team"`
		} `json:"streams"`
	}
	list := func(token string) listResp {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, "/api/v1/streams", nil,
			map[string]string{"Authorization": "Bearer " + token})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
		}
		var l listResp
		if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return l
	}

	// Admin sees all three, with team fields (null for the unassigned one).
	l := list(iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}}))
	if len(l.Streams) != 3 {
		t.Fatalf("admin sees %d streams, want 3", len(l.Streams))
	}
	if l.Streams[0].Team == nil || l.Streams[0].Team.Name != "Team A" {
		t.Fatalf("stream A team = %+v", l.Streams[0].Team)
	}
	if l.Streams[2].Team != nil {
		t.Fatalf("unassigned stream must have team=null, got %+v", l.Streams[2].Team)
	}

	// Member of team A sees only stream A.
	l = list(iss.Mint(t, authtest.TokenOpts{Subject: "member-1"}))
	if len(l.Streams) != 1 || l.Streams[0].ID != streamA {
		t.Fatalf("member-1 list = %+v", l.Streams)
	}

	// Stranger sees nothing (and no null-team streams leak).
	l = list(iss.Mint(t, authtest.TokenOpts{Subject: "stranger"}))
	if len(l.Streams) != 0 {
		t.Fatalf("stranger list = %+v", l.Streams)
	}

	// Static admin token behaves as admin.
	l = list("test-admin-token")
	if len(l.Streams) != 3 {
		t.Fatalf("static admin sees %d streams, want 3", len(l.Streams))
	}
}

// --- POST /api/v1/streams/{id}/playback visibility ---

func TestPlaybackVisibility(t *testing.T) {
	fs := teamsFixture()
	h, iss := newZitadelTestServer(t, fs)

	play := func(token, id string) *httptest.ResponseRecorder {
		return doJSON(t, h, http.MethodPost, "/api/v1/streams/"+id+"/playback", nil,
			map[string]string{"Authorization": "Bearer " + token})
	}

	member := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})

	// Member can play own-team stream.
	if rec := play(member, streamA); rec.Code != http.StatusOK {
		t.Fatalf("member own team: status = %d, body %q", rec.Code, rec.Body.String())
	}
	// Member cannot play another team's stream.
	if rec := play(member, streamB); rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_member" {
		t.Fatalf("member other team: status = %d, body %q, want 403 not_team_member", rec.Code, rec.Body.String())
	}
	// Member cannot play an unassigned stream.
	if rec := play(member, streamNT); rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_member" {
		t.Fatalf("member null-team: status = %d, body %q, want 403 not_team_member", rec.Code, rec.Body.String())
	}
	// Unknown id stays 404 (also for non-members).
	if rec := play(member, "44444444-4444-4444-4444-444444444444"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id: status = %d, want 404", rec.Code)
	}
	// Admin can play everything, including unassigned streams.
	for _, id := range []string{streamA, streamB, streamNT} {
		if rec := play(admin, id); rec.Code != http.StatusOK {
			t.Fatalf("admin stream %s: status = %d, body %q", id, rec.Code, rec.Body.String())
		}
	}
	// Static admin token too.
	if rec := play("test-admin-token", streamNT); rec.Code != http.StatusOK {
		t.Fatalf("static admin: status = %d", rec.Code)
	}
}

// --- admin teams CRUD + members ---

func TestAdminTeams(t *testing.T) {
	fs := &fakeStore{users: map[string]store.User{
		"user-42": {Sub: "user-42", DisplayName: "User Fourty-Two", State: "active"},
	}}
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	// Create.
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/teams", map[string]string{"name": "Team A"}, adm)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var team struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &team); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if team.Name != "Team A" || team.ID == "" {
		t.Fatalf("team = %+v", team)
	}

	// Duplicate name → 409.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/teams", map[string]string{"name": "Team A"}, adm)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "team_exists" {
		t.Fatalf("duplicate: status = %d, body %q", rec.Code, rec.Body.String())
	}
	// Empty name → 400.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/teams", map[string]string{"name": "  "}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_name" {
		t.Fatalf("empty name: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Add members (idempotent).
	for i := 0; i < 2; i++ {
		rec = doJSON(t, h, http.MethodPut, "/api/v1/admin/teams/"+team.ID+"/members",
			map[string]string{"user_sub": "user-42"}, adm)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("add member (try %d): status = %d, body %q", i, rec.Code, rec.Body.String())
		}
	}
	// Empty sub → 400.
	rec = doJSON(t, h, http.MethodPut, "/api/v1/admin/teams/"+team.ID+"/members",
		map[string]string{"user_sub": ""}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_user_sub" {
		t.Fatalf("empty sub: status = %d, body %q", rec.Code, rec.Body.String())
	}
	// Unknown team → 404.
	rec = doJSON(t, h, http.MethodPut, "/api/v1/admin/teams/99999999-9999-9999-9999-999999999999/members",
		map[string]string{"user_sub": "user-42"}, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "team_not_found" {
		t.Fatalf("unknown team: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// List: one team, one member.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/teams", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status = %d", rec.Code)
	}
	var list struct {
		Teams []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			MemberCount int    `json:"member_count"`
			StreamCount int    `json:"stream_count"`
		} `json:"teams"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(list.Teams) != 1 || list.Teams[0].MemberCount != 1 || list.Teams[0].StreamCount != 0 {
		t.Fatalf("teams list = %+v", list.Teams)
	}

	// Detail: member present, streams empty.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/teams/"+team.ID, nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var detail struct {
		Team    struct{ ID, Name string }
		Members []struct {
			UserSub string `json:"user_sub"`
		} `json:"members"`
		Streams []any `json:"streams"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(detail.Members) != 1 || detail.Members[0].UserSub != "user-42" || len(detail.Streams) != 0 {
		t.Fatalf("detail = %+v", detail)
	}

	// Remove member (idempotent) and delete team.
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/teams/"+team.ID+"/members/user-42", nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("remove member: status = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/teams/"+team.ID+"/members/user-42", nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("remove member again: status = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/teams/"+team.ID, nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete team: status = %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/teams/"+team.ID, nil, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "team_not_found" {
		t.Fatalf("delete missing team: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Admin-only: a plain user must not reach teams endpoints.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/teams", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: status = %d, want 401", rec.Code)
	}
}

// --- PATCH /api/v1/admin/streams/{id} ---

func TestPatchStreamTeam(t *testing.T) {
	fs := teamsFixture()
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	// Assign the unassigned stream to team A.
	rec := doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamNT,
		map[string]any{"team_id": teamAID}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("assign: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		ID   string `json:"id"`
		Team *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"team"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.ID != streamNT || resp.Team == nil || resp.Team.ID != teamAID || resp.Team.Name != "Team A" {
		t.Fatalf("assign resp = %+v", resp)
	}

	// Unassign with team_id: null.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamNT,
		map[string]any{"team_id": nil}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("unassign: status = %d, body %q", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Team != nil {
		t.Fatalf("unassign resp team = %+v, want null", resp.Team)
	}

	// Unknown team → 404 team_not_found.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamNT,
		map[string]any{"team_id": "99999999-9999-9999-9999-999999999999"}, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "team_not_found" {
		t.Fatalf("unknown team: status = %d, body %q", rec.Code, rec.Body.String())
	}
	// Malformed team id → 400.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamNT,
		map[string]any{"team_id": "not-a-uuid"}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_team_id" {
		t.Fatalf("bad team id: status = %d, body %q", rec.Code, rec.Body.String())
	}
	// Unknown stream → 404 stream_not_found.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/44444444-4444-4444-4444-444444444444",
		map[string]any{"team_id": teamAID}, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("unknown stream: status = %d, body %q", rec.Code, rec.Body.String())
	}
}

// --- GET /api/v1/admin/streams team field ---

func TestAdminListStreamsTeamField(t *testing.T) {
	fs := teamsFixture()
	h := newTestServer(fs)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var resp struct {
		Streams []struct {
			ID   string `json:"id"`
			Team *struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"team"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Streams) != 3 {
		t.Fatalf("streams = %d, want 3", len(resp.Streams))
	}
	if resp.Streams[0].Team == nil || resp.Streams[0].Team.Name != "Team A" {
		t.Fatalf("stream[0].team = %+v", resp.Streams[0].Team)
	}
	if resp.Streams[2].Team != nil {
		t.Fatalf("stream[2].team = %+v, want null", resp.Streams[2].Team)
	}
}

// --- GET /api/v1/admin/users ---

func TestAdminUsersFromCache(t *testing.T) {
	fs := teamsFixture()
	fs.users = map[string]store.User{
		"member-1": {Sub: "member-1", DisplayName: "Anna Norris", Email: "anna@x", Username: "anna", State: "active", IsAdmin: true},
		"member-2": {Sub: "member-2", DisplayName: "John Kirby", Email: "john@x", Username: "john", State: "deleted"},
	}
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/users", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Users []struct {
			Sub     string `json:"sub"`
			State   string `json:"state"`
			IsAdmin bool   `json:"is_admin"`
			Teams   []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Role string `json:"role"`
			} `json:"teams"`
		} `json:"users"`
		Total     int `json:"total"`
		Directory struct {
			Configured bool `json:"configured"`
			Degraded   bool `json:"degraded"`
		} `json:"directory"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Total != 2 || len(resp.Users) != 2 || resp.Directory.Configured {
		t.Fatalf("resp = %+v", resp)
	}
	// Ordered by display name: Anna first, with her team + role and admin flag.
	if resp.Users[0].Sub != "member-1" || !resp.Users[0].IsAdmin ||
		len(resp.Users[0].Teams) != 1 || resp.Users[0].Teams[0].ID != teamAID || resp.Users[0].Teams[0].Role != "member" {
		t.Fatalf("user[0] = %+v", resp.Users[0])
	}

	// Filters: q, state, no_team, pagination.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/users?q=anna", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("q filter: status = %d body %q", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Users) != 1 || resp.Users[0].Sub != "member-1" {
		t.Fatalf("q filter = %+v err %v", resp.Users, err)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/users?state=deleted", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("state filter: status = %d body %q", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Users) != 1 || resp.Users[0].Sub != "member-2" {
		t.Fatalf("state filter = %+v err %v", resp.Users, err)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/users?limit=1&offset=1", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("page: status = %d body %q", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Users) != 1 || resp.Total != 2 {
		t.Fatalf("page = %+v err %v", resp, err)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/users?state=weird", nil, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_state" {
		t.Fatalf("bad state: %d %q", rec.Code, rec.Body.String())
	}

	// requireAdmin still applies.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/users", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", rec.Code)
	}
}

func TestAdminUsersSyncEndpoint(t *testing.T) {
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	// Not configured → 503.
	h := newTestServer(&fakeStore{})
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/sync", nil, adm)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "zitadel_pat_missing" {
		t.Fatalf("unconfigured: %d %q", rec.Code, rec.Body.String())
	}

	// Fake Zitadel answering both list-users and grant-search.
	zit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v2/users":
			_, _ = w.Write([]byte(`{"result":[{"userId":"u-1","username":"jdoe","state":"USER_STATE_ACTIVE",
				"human":{"profile":{"displayName":"John Doe"},"email":{"email":"john@example.com"}}}]}`))
		case "/management/v1/users/grants/_search":
			_, _ = w.Write([]byte(`{"result":[{"userId":"u-1","roleKeys":["admin"]}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer zit.Close()

	fs := &fakeStore{}
	h = New(testConfig(), fs, nil, zitadel.New(zit.URL, "test-pat", "proj-1"),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users/sync", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("sync: %d %q", rec.Code, rec.Body.String())
	}
	var out struct {
		Synced        int     `json:"synced"`
		MarkedDeleted int64   `json:"marked_deleted"`
		LastSyncAt    *string `json:"last_sync_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Synced != 1 {
		t.Fatalf("out = %+v err %v", out, err)
	}
	// marked_deleted is legitimately 0 here (nothing to mark absent on a
	// first sync); last_sync_at must be a non-null timestamp string.
	if out.MarkedDeleted != 0 {
		t.Fatalf("marked_deleted = %d, want 0", out.MarkedDeleted)
	}
	if out.LastSyncAt == nil || *out.LastSyncAt == "" {
		t.Fatalf("last_sync_at = %v, want a non-null timestamp", out.LastSyncAt)
	}
	// fs.users is also written by the background userSyncer loop started in
	// New() (dir is non-nil here), so reads must go through the locked
	// accessor rather than indexing fs.users directly.
	if u := fs.user("u-1"); u.DisplayName != "John Doe" || !u.IsAdmin || u.State != "active" {
		t.Fatalf("cached user = %+v", u)
	}

	// After sync, the users endpoint serves the cache with directory.configured=true.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/users", nil, adm)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":true`) {
		t.Fatalf("users after sync: %d %q", rec.Code, rec.Body.String())
	}
}

// TestAdminUsersSyncZitadelUnavailable covers the 502 zitadel_unavailable
// mapping: a directory that answers but fails (as opposed to "not
// configured") must not be reported as 503 zitadel_pat_missing.
func TestAdminUsersSyncZitadelUnavailable(t *testing.T) {
	zit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer zit.Close()

	fs := &fakeStore{}
	h := New(testConfig(), fs, nil, zitadel.New(zit.URL, "test-pat", "proj-1"),
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/sync", nil, adm)
	if rec.Code != http.StatusBadGateway || errCode(t, rec) != "zitadel_unavailable" {
		t.Fatalf("status = %d body %q, want 502 zitadel_unavailable", rec.Code, rec.Body.String())
	}
}

// TestAdminUsersNoTeamFilter covers no_team=true: only users with zero team
// memberships must be returned.
func TestAdminUsersNoTeamFilter(t *testing.T) {
	fs := teamsFixture() // team A has member "member-1"
	fs.users = map[string]store.User{
		"member-1": {Sub: "member-1", DisplayName: "Anna", State: "active"},
		"solo-1":   {Sub: "solo-1", DisplayName: "Solo", State: "active"},
	}
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/users?no_team=true", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Users []struct {
			Sub string `json:"sub"`
		} `json:"users"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Users) != 1 || resp.Users[0].Sub != "solo-1" {
		t.Fatalf("no_team filter = %+v, want only solo-1", resp.Users)
	}
}

// TestAdminUsersLimitClamping covers the handler's limit clamping: an
// out-of-range limit must not be rejected (400) — it is clamped to
// [1, 200] instead. Explicit limit=0 is distinct from an absent limit (which
// defaults to 50): it is floored to 1, since a zero-size page is meaningless.
func TestAdminUsersLimitClamping(t *testing.T) {
	fs := &fakeStore{users: map[string]store.User{
		"u-1": {Sub: "u-1", DisplayName: "A", State: "active"},
		"u-2": {Sub: "u-2", DisplayName: "B", State: "active"},
		"u-3": {Sub: "u-3", DisplayName: "C", State: "active"},
	}}
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	type page struct {
		Users []json.RawMessage `json:"users"`
		Total int               `json:"total"`
	}

	// limit=999 clamps down to the 200 cap — well above the 3 seeded users,
	// so the request must succeed (not 400) and return all of them.
	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/users?limit=999", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("limit=999: status = %d, want 200", rec.Code)
	}
	var p page
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(p.Users) != 3 || p.Total != 3 {
		t.Fatalf("limit=999 = %d users (total %d), want 3", len(p.Users), p.Total)
	}

	// limit=0 clamps up to the floor of 1.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/users?limit=0", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("limit=0: status = %d, want 200", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(p.Users) != 1 || p.Total != 3 {
		t.Fatalf("limit=0 = %d users (total %d), want 1 user (total 3)", len(p.Users), p.Total)
	}
}
