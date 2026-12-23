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

// sharesFixture extends teamsFixture (team A owns streamA / member "member-1",
// team B owns streamB / member "member-2", streamNT is unassigned) with a
// second member of team A — the sharing recipient in these tests — and a
// users-cache row for the owner so owner_name has something to surface.
func sharesFixture() *fakeStore {
	fs := teamsFixture()
	fs.members[teamAID] = append(fs.members[teamAID], store.TeamMemberDetail{UserSub: "member-1b", Role: "member"})
	fs.users = map[string]store.User{
		"member-1": {Sub: "member-1", DisplayName: "Member One", State: "active"},
		"admin-1":  {Sub: "admin-1", DisplayName: "Admin One", State: "active"},
	}
	return fs
}

type sharesRespBody struct {
	Teams []teamRefBody `json:"teams"`
}

func unmarshalShares(t *testing.T, body []byte) sharesRespBody {
	t.Helper()
	var resp sharesRespBody
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("unmarshal shares: %v", err)
	}
	return resp
}

// --- PUT/GET /api/v1/views/{id}/shares ---

func TestViewSharesOwnerFlow(t *testing.T) {
	fs := sharesFixture()
	h, iss := newZitadelTestServer(t, fs)
	owner := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})

	v := createView(t, h, owner, "Wall", []string{streamA})

	// Owner shares to their own team → 200 with the state after.
	rec := viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID}})
	if rec.Code != http.StatusOK {
		t.Fatalf("share own team: status = %d, body %q", rec.Code, rec.Body.String())
	}
	resp := unmarshalShares(t, rec.Body.Bytes())
	if len(resp.Teams) != 1 || resp.Teams[0].ID != teamAID || resp.Teams[0].Name != "Team A" {
		t.Fatalf("shares after share = %+v", resp.Teams)
	}

	// GET shares (owner) reflects the same state.
	rec = viewsRequest(t, h, owner, http.MethodGet, "/api/v1/views/"+v.ID+"/shares", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get shares: status = %d, body %q", rec.Code, rec.Body.String())
	}
	resp = unmarshalShares(t, rec.Body.Bytes())
	if len(resp.Teams) != 1 || resp.Teams[0].ID != teamAID {
		t.Fatalf("get shares = %+v", resp.Teams)
	}

	// Owner including a team they don't belong to → 403 not_team_member, and
	// the existing share set must survive untouched.
	rec = viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID, teamBID}})
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_member" {
		t.Fatalf("foreign team: status = %d, body %q", rec.Code, rec.Body.String())
	}
	rec = viewsRequest(t, h, owner, http.MethodGet, "/api/v1/views/"+v.ID+"/shares", nil)
	resp = unmarshalShares(t, rec.Body.Bytes())
	if len(resp.Teams) != 1 || resp.Teams[0].ID != teamAID {
		t.Fatalf("shares after failed attempt = %+v, want unchanged", resp.Teams)
	}

	// Malformed team id → 400 invalid_team_id.
	rec = viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{"not-a-uuid"}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_team_id" {
		t.Fatalf("invalid team id: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Well-formed but nonexistent team id, non-admin caller → 403
	// not_team_member (they are, trivially, not a member of a team that does
	// not exist either).
	rec = viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{"99999999-9999-9999-9999-999999999999"}})
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_member" {
		t.Fatalf("nonexistent team (member): status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Admin (static token) sharing their own view to any team → 200, no
	// membership restriction.
	av := createView(t, h, "test-admin-token", "Admin wall", []string{streamNT})
	rec = viewsRequest(t, h, "test-admin-token", http.MethodPut, "/api/v1/views/"+av.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID, teamBID}})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin share: status = %d, body %q", rec.Code, rec.Body.String())
	}
	resp = unmarshalShares(t, rec.Body.Bytes())
	if len(resp.Teams) != 2 {
		t.Fatalf("admin shares = %+v, want both teams", resp.Teams)
	}

	// Admin referencing a nonexistent team → 404 team_not_found (relies on
	// the store's FK check since admin skips the membership pre-check).
	rec = viewsRequest(t, h, "test-admin-token", http.MethodPut, "/api/v1/views/"+av.ID+"/shares",
		map[string]any{"team_ids": []string{"99999999-9999-9999-9999-999999999999"}})
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "team_not_found" {
		t.Fatalf("nonexistent team (admin): status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Non-owner PUT/GET shares → 404 view_not_found. Admin has no ownership
	// override here, matching PUT/DELETE /views/{id}.
	rec = viewsRequest(t, h, admin, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID}})
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("non-owner put shares: status = %d, body %q", rec.Code, rec.Body.String())
	}
	rec = viewsRequest(t, h, admin, http.MethodGet, "/api/v1/views/"+v.ID+"/shares", nil)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("non-owner get shares: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// A non-admin non-owner also gets 404, not 403, even when they *are* a
	// member of every referenced team: ownership is checked before
	// membership, so this can never leak a 403 that would confirm the id.
	nonOwnerMember := iss.Mint(t, authtest.TokenOpts{Subject: "member-1b"})
	rec = viewsRequest(t, h, nonOwnerMember, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID}})
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("non-owner member put shares: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Unshare-all: empty team_ids is valid.
	rec = viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{}})
	if rec.Code != http.StatusOK {
		t.Fatalf("unshare all: status = %d, body %q", rec.Code, rec.Body.String())
	}
	resp = unmarshalShares(t, rec.Body.Bytes())
	if len(resp.Teams) != 0 {
		t.Fatalf("shares after unshare-all = %+v, want empty", resp.Teams)
	}

	// The owner's own GET /views/{id} reports editable=true.
	rec = viewsRequest(t, h, owner, http.MethodGet, "/api/v1/views/"+v.ID, nil)
	var d struct {
		Editable bool `json:"editable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !d.Editable {
		t.Fatal("owner's own view must be editable=true")
	}
}

// --- GET /api/v1/views/{id} and /api/v1/views for a shared recipient ---

func TestViewSharesRecipientAccess(t *testing.T) {
	fs := sharesFixture()
	h, iss := newZitadelTestServer(t, fs)
	// The owner needs to see both streamA (team A) and streamB (team B) to
	// save them together in one view, so it's an admin here; ownership is
	// still subject-scoped exactly like any other view.
	owner := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})
	recipient := iss.Mint(t, authtest.TokenOpts{Subject: "member-1b"}) // in team A
	stranger := iss.Mint(t, authtest.TokenOpts{Subject: "member-2"})   // team B only

	v := createView(t, h, owner, "Wall", []string{streamA, streamB})

	rec := viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID}})
	if rec.Code != http.StatusOK {
		t.Fatalf("share: status = %d, body %q", rec.Code, rec.Body.String())
	}

	type detailStream struct {
		ID         string  `json:"id"`
		Path       *string `json:"path"`
		Accessible bool    `json:"accessible"`
	}
	type detail struct {
		ID        string         `json:"id"`
		Name      string         `json:"name"`
		Editable  bool           `json:"editable"`
		OwnerName string         `json:"owner_name"`
		Streams   []detailStream `json:"streams"`
	}

	// Recipient GET view → 200, editable=false, owner_name populated, and a
	// per-stream accessible mix: their own team's stream accessible with a
	// path, the foreign one not.
	rec = viewsRequest(t, h, recipient, http.MethodGet, "/api/v1/views/"+v.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("recipient get: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var d detail
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if d.Editable {
		t.Fatalf("recipient view must not be editable: %+v", d)
	}
	if d.OwnerName != "Admin One" {
		t.Fatalf("owner_name = %q, want %q", d.OwnerName, "Admin One")
	}
	if len(d.Streams) != 2 {
		t.Fatalf("streams = %+v", d.Streams)
	}
	for _, s := range d.Streams {
		switch s.ID {
		case streamA:
			if !s.Accessible || s.Path == nil || *s.Path != "s-aaa111" {
				t.Fatalf("streamA (own team) = %+v, want accessible with path", s)
			}
		case streamB:
			if s.Accessible || s.Path != nil {
				t.Fatalf("streamB (foreign team) = %+v, want inaccessible without path", s)
			}
		default:
			t.Fatalf("unexpected stream in detail: %+v", s)
		}
	}

	// A stranger — not a member of any team the view is shared to — gets 404,
	// same as an unrelated view.
	if rec := viewsRequest(t, h, stranger, http.MethodGet, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("stranger get: status = %d, want 404", rec.Code)
	}

	// Sharing grants read-only access only: PUT/DELETE by the recipient still
	// 404 (owner-scoped, unaffected by sharing).
	if rec := viewsRequest(t, h, recipient, http.MethodPut, "/api/v1/views/"+v.ID,
		map[string]any{"name": "hijacked"}); rec.Code != http.StatusNotFound {
		t.Fatalf("recipient put: status = %d, want 404", rec.Code)
	}
	if rec := viewsRequest(t, h, recipient, http.MethodDelete, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("recipient delete: status = %d, want 404", rec.Code)
	}

	// GET /views for the recipient lists the view under "shared", with
	// owner_name and only their own team among teams (not every team it's
	// shared to — there's only one here, but the field must be populated).
	rec = viewsRequest(t, h, recipient, http.MethodGet, "/api/v1/views", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("recipient list: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var list struct {
		Views  []viewRespBody   `json:"views"`
		Shared []sharedViewBody `json:"shared"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(list.Views) != 0 {
		t.Fatalf("recipient must not own the view: %+v", list.Views)
	}
	if len(list.Shared) != 1 || list.Shared[0].ID != v.ID || list.Shared[0].OwnerName != "Admin One" {
		t.Fatalf("shared list = %+v", list.Shared)
	}
	if len(list.Shared[0].Teams) != 1 || list.Shared[0].Teams[0].ID != teamAID {
		t.Fatalf("shared list teams = %+v, want only team A", list.Shared[0].Teams)
	}

	// Unshare removes access entirely.
	rec = viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{}})
	if rec.Code != http.StatusOK {
		t.Fatalf("unshare: status = %d, body %q", rec.Code, rec.Body.String())
	}
	if rec := viewsRequest(t, h, recipient, http.MethodGet, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("recipient get after unshare: status = %d, want 404", rec.Code)
	}
	rec = viewsRequest(t, h, recipient, http.MethodGet, "/api/v1/views", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(list.Shared) != 0 {
		t.Fatalf("shared list after unshare = %+v, want empty", list.Shared)
	}
}

// --- stale share membership: an owner who left a sharing team must not get
// bricked out of managing that view's shares ---

func TestViewSharesStaleTeamMembership(t *testing.T) {
	fs := sharesFixture()
	h, iss := newZitadelTestServer(t, fs)
	owner := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})

	// Owner starts as a member of both teams so the initial share to both
	// is a genuine addition, not a pre-seeded stale entry.
	if err := fs.AddTeamMember(context.Background(), teamBID, "member-1", "member", "test-admin"); err != nil {
		t.Fatalf("AddTeamMember: %v", err)
	}

	v := createView(t, h, owner, "Wall", []string{streamA})
	rec := viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID, teamBID}})
	if rec.Code != http.StatusOK {
		t.Fatalf("initial share: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Owner leaves team B — team B is now a "stale" share from the owner's
	// point of view: still shared, but no longer a team they belong to.
	if err := fs.RemoveTeamMember(context.Background(), teamBID, "member-1"); err != nil {
		t.Fatalf("RemoveTeamMember: %v", err)
	}

	// (a) Resubmitting the SAME set — including the now-foreign team B —
	// must still succeed: keeping an existing share is always allowed, even
	// for a team the owner has since left. Before this fix, this 403'd with
	// no visible cause and permanently bricked the view's sharing.
	rec = viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID, teamBID}})
	if rec.Code != http.StatusOK {
		t.Fatalf("keep stale share: status = %d, body %q", rec.Code, rec.Body.String())
	}
	resp := unmarshalShares(t, rec.Body.Bytes())
	if len(resp.Teams) != 2 {
		t.Fatalf("shares after keeping stale = %+v, want both teams preserved", resp.Teams)
	}

	// (b) Dropping the stale share (submitting only team A) must also
	// succeed — removing a share never needs membership either.
	rec = viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID}})
	if rec.Code != http.StatusOK {
		t.Fatalf("drop stale share: status = %d, body %q", rec.Code, rec.Body.String())
	}
	resp = unmarshalShares(t, rec.Body.Bytes())
	if len(resp.Teams) != 1 || resp.Teams[0].ID != teamAID {
		t.Fatalf("shares after dropping stale = %+v, want only team A", resp.Teams)
	}

	// (c) Sanity: re-adding team B now is a genuine new addition (not a
	// keep, since it's no longer in the current set) and is correctly
	// rejected — the owner really did leave it and isn't grandfathered back
	// in.
	rec = viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID, teamBID}})
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_member" {
		t.Fatalf("re-add after leaving: status = %d, body %q", rec.Code, rec.Body.String())
	}
}

// TestSharedViewHidesInaccessibleMetadata: a share recipient sees nothing
// about a stream outside their teams but its id.
func TestSharedViewHidesInaccessibleMetadata(t *testing.T) {
	fs := sharesFixture()
	withStreamMeta(fs)
	h, iss := newZitadelTestServer(t, fs)
	owner := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})
	recipient := iss.Mint(t, authtest.TokenOpts{Subject: "member-1b"})

	v := createView(t, h, owner, "Wall", []string{streamA, streamB})
	if rec := viewsRequest(t, h, owner, http.MethodPut, "/api/v1/views/"+v.ID+"/shares",
		map[string]any{"team_ids": []string{teamAID}}); rec.Code != http.StatusOK {
		t.Fatalf("share: status = %d, body %q", rec.Code, rec.Body.String())
	}
	rec := viewsRequest(t, h, recipient, http.MethodGet, "/api/v1/views/"+v.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("recipient get: status = %d, body %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Desk 2") || strings.Contains(rec.Body.String(), "entrance camera") {
		t.Fatalf("inaccessible stream described: %s", rec.Body.String())
	}
	assertNoInaccessibleMetadata(t, rec.Body.Bytes(), streamB)
	if !strings.Contains(rec.Body.String(), `"name":"Desk 1"`) {
		t.Fatalf("accessible stream lost its name: %s", rec.Body.String())
	}
}
