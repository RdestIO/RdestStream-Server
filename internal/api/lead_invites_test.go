package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

// leadInvitesFixture reuses leadFixture (team A: lead-1 lead + member-1
// member; team B: member-2 member) unchanged — the lead invite endpoint
// needs nothing extra beyond what leadFixture already wires (users cache,
// member roles).
func leadInvitesFixture() *fakeStore {
	return leadFixture()
}

// --- POST /api/v1/teams/{id}/invites ---

// TestLeadInviteAuthMatrix exercises the shared authorization fence
// (requireTeamLead) for the invite endpoint: lead of team A is admitted,
// nobody else is — not a plain member, not a stranger, not a JWT carrying
// the Zitadel "admin" project role, not the static ADMIN_TOKEN (leadership
// is per-team, not global) — and a lead of team A gets no pass on team B.
// Forbidden/not-found requests must never reach the directory.
func TestLeadInviteAuthMatrix(t *testing.T) {
	fs := leadInvitesFixture()
	dir := &fakeDir{createSub: "9000000001", createSent: true}
	h, iss := newWriteZitadelTestServer(t, fs, dir)
	tok := func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}
	adminJWT := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{
		Subject: "admin-jwt", Roles: []string{"admin"},
	})}
	staticAdmin := map[string]string{"Authorization": "Bearer test-admin-token"}

	url := "/api/v1/teams/" + teamAID + "/invites"
	body := map[string]any{"email": "new@example.com", "display_name": "New Person"}

	forbidden := map[string]map[string]string{
		"member":       tok("member-1"),
		"stranger":     tok("stranger"),
		"jwt-admin":    adminJWT,
		"static-admin": staticAdmin,
	}
	for name, hdr := range forbidden {
		rec := doJSON(t, h, http.MethodPost, url, body, hdr)
		if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
			t.Fatalf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
	}
	if dir.createCalls != 0 {
		t.Fatalf("forbidden requests must never reach the directory: %d calls", dir.createCalls)
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("forbidden requests must not audit: %+v", fs.auditLog)
	}

	// Lead of team A is not lead of team B.
	rec := doJSON(t, h, http.MethodPost, "/api/v1/teams/"+teamBID+"/invites", body, tok("lead-1"))
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
		t.Fatalf("cross-team: %d %q", rec.Code, rec.Body.String())
	}

	// Unknown team → 404 (before any lead check can leak a hint).
	rec = doJSON(t, h, http.MethodPost, "/api/v1/teams/99999999-9999-9999-9999-999999999999/invites", body, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "team_not_found" {
		t.Fatalf("unknown team: %d %q", rec.Code, rec.Body.String())
	}

	// Lead of team A, own team → 201.
	rec = doJSON(t, h, http.MethodPost, url, body, tok("lead-1"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("lead invite: %d %q", rec.Code, rec.Body.String())
	}
}

// TestLeadInviteNewUser covers the happy path end to end: the account lands
// in the users cache, the membership is recorded with the lead as
// added_by, both audit entries are written in order, and fakeDir confirms
// the lead invites strictly by e-mail (invite=true, no password).
func TestLeadInviteNewUser(t *testing.T) {
	fs := leadInvitesFixture()
	dir := &fakeDir{createSub: "9000000002", createSent: true}
	h, iss := newWriteZitadelTestServer(t, fs, dir)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/invites"

	rec := doJSON(t, h, http.MethodPost, url, map[string]any{"email": "new@example.com", "display_name": "New Person"}, lead)
	if rec.Code != http.StatusCreated {
		t.Fatalf("invite: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Sub         string `json:"sub"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
		InviteSent  bool   `json:"invite_sent"`
		MemberAdded bool   `json:"member_added"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Sub != "9000000002" || resp.Email != "new@example.com" || resp.DisplayName != "New Person" ||
		!resp.InviteSent || !resp.MemberAdded {
		t.Fatalf("resp = %+v", resp)
	}

	// The lead invites by e-mail only: invite mode, empty password.
	if !dir.createInvite || dir.createPassword != "" {
		t.Fatalf("fakeDir got invite=%v password=%q, want invite=true empty password", dir.createInvite, dir.createPassword)
	}
	if dir.createEmail != "new@example.com" || dir.createDisplayName != "New Person" {
		t.Fatalf("fakeDir got email=%q display_name=%q", dir.createEmail, dir.createDisplayName)
	}

	// Cache row landed immediately, invited_by = the inviting lead — this is
	// exactly what scopes lead-1's own picker (GET /api/v1/users) to this
	// new account (see TestLeadUserPicker).
	u := fs.user(resp.Sub)
	if u.Email != "new@example.com" || u.State != "active" || u.InvitedBy != "lead-1" {
		t.Fatalf("cache row = %+v", u)
	}

	// Membership recorded as member, added_by the inviting lead.
	role, found, _ := fs.GetTeamMemberRole(context.Background(), teamAID, resp.Sub)
	if !found || role != "member" {
		t.Fatalf("membership role = %q found=%v", role, found)
	}
	var addedBy string
	for _, m := range fs.members[teamAID] {
		if m.UserSub == resp.Sub {
			addedBy = m.AddedBy
		}
	}
	if addedBy != "lead-1" {
		t.Fatalf("added_by = %q, want lead-1", addedBy)
	}

	// Both audit entries, in order, actor = the inviting lead.
	if len(fs.auditLog) != 2 {
		t.Fatalf("audit entries = %d, want 2: %+v", len(fs.auditLog), fs.auditLog)
	}
	e1, e2 := fs.auditLog[0], fs.auditLog[1]
	if e1.Action != "user.invite" || e1.ActorSub != "lead-1" || e1.Target != resp.Sub {
		t.Fatalf("audit[0] = %+v", e1)
	}
	if e1.Details["email"] != "new@example.com" || e1.Details["invite_sent"] != true || e1.Details["team_id"] != teamAID {
		t.Fatalf("audit[0] details = %+v", e1.Details)
	}
	if e2.Action != "team.member.add" || e2.ActorSub != "lead-1" || e2.Target != resp.Sub {
		t.Fatalf("audit[1] = %+v", e2)
	}
	if e2.Details["team_id"] != teamAID || e2.Details["role"] != "member" {
		t.Fatalf("audit[1] details = %+v", e2.Details)
	}
}

// TestLeadInviteSendFailure covers a failed SMTP send: the account still
// exists, the response passes invite_sent=false through, and (like the
// admin invite handler) a warning is logged rather than failing the
// request.
func TestLeadInviteSendFailure(t *testing.T) {
	fs := leadInvitesFixture()
	dir := &fakeDir{createSub: "9000000003", createSent: false}
	h, iss := newWriteZitadelTestServer(t, fs, dir)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}

	rec := doJSON(t, h, http.MethodPost, "/api/v1/teams/"+teamAID+"/invites",
		map[string]any{"email": "y@example.com"}, lead)
	if rec.Code != http.StatusCreated {
		t.Fatalf("invite: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		InviteSent  bool `json:"invite_sent"`
		MemberAdded bool `json:"member_added"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.InviteSent {
		t.Fatalf("invite_sent = true, want false")
	}
	if !resp.MemberAdded {
		t.Fatalf("member_added = false, want true")
	}
}

// TestLeadInviteErrors covers validation and Zitadel error mapping, and
// confirms none of these failed-mutation paths write an audit entry.
func TestLeadInviteErrors(t *testing.T) {
	fs := leadInvitesFixture()
	dir := &fakeDir{createSub: "9000000004", createSent: true}
	h, iss := newWriteZitadelTestServer(t, fs, dir)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/invites"

	// Invalid email → 400, before the directory is ever called.
	rec := doJSON(t, h, http.MethodPost, url, map[string]any{"email": "not-an-email"}, lead)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_email" {
		t.Fatalf("invalid email: %d %q", rec.Code, rec.Body.String())
	}
	if dir.createCalls != 0 {
		t.Fatalf("invalid email must not reach the directory: %d calls", dir.createCalls)
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("invalid email must not audit: %+v", fs.auditLog)
	}

	dir.writeErr = zitadel.ErrEmailTaken
	rec = doJSON(t, h, http.MethodPost, url, map[string]any{"email": "dup@example.com"}, lead)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "email_taken" {
		t.Fatalf("email taken: %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("failed create must not audit: %+v", fs.auditLog)
	}

	dir.writeErr = zitadel.ErrWriteForbidden
	rec = doJSON(t, h, http.MethodPost, url, map[string]any{"email": "y@example.com"}, lead)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "zitadel_write_unavailable" {
		t.Fatalf("write forbidden: %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("write-forbidden must not audit: %+v", fs.auditLog)
	}
}

// TestLeadInviteDirNotConfigured covers the undirected (no ZITADEL_PAT)
// case: newZitadelTestServer wires a nil UsersDirectory.
func TestLeadInviteDirNotConfigured(t *testing.T) {
	fs := leadInvitesFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}

	rec := doJSON(t, h, http.MethodPost, "/api/v1/teams/"+teamAID+"/invites",
		map[string]any{"email": "z@example.com"}, lead)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "zitadel_write_unavailable" {
		t.Fatalf("dir nil: %d %q", rec.Code, rec.Body.String())
	}
}

// TestLeadInviteReturnsEmailUnavailableWhenSMTPIsOff: the team and lead
// guards keep their answers; the lead gets 503 before the body is read.
func TestLeadInviteReturnsEmailUnavailableWhenSMTPIsOff(t *testing.T) {
	fs := leadInvitesFixture()
	dir := &fakeDir{createSub: "9000000001", createSent: true}
	h, iss := newEmailOffTestServer(t, fs, dir)
	tok := func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}
	url := "/api/v1/teams/" + teamAID + "/invites"
	body := map[string]any{"email": "new@example.com", "display_name": "New Person"}
	membersBefore := len(fs.members[teamAID])

	if rec := doJSON(t, h, http.MethodPost, url, body, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d %q", rec.Code, rec.Body.String())
	}
	rec := doJSON(t, h, http.MethodPost, "/api/v1/teams/99999999-9999-9999-9999-999999999999/invites", body, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "team_not_found" {
		t.Fatalf("unknown team: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, url, body, tok("member-1"))
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_lead" {
		t.Fatalf("member: %d %q", rec.Code, rec.Body.String())
	}

	for name, b := range map[string]any{
		"valid":         body,
		"invalid email": map[string]any{"email": "bad"},
		"invalid json":  "not an object",
	} {
		t.Run(name, func(t *testing.T) {
			assertEmailUnavailable(t, doJSON(t, h, http.MethodPost, url, b, tok("lead-1")))
		})
	}

	if dir.createCalls != 0 {
		t.Fatalf("Zitadel was called %d times", dir.createCalls)
	}
	if u := fs.user("9000000001"); u.Sub != "" {
		t.Fatalf("users cache written: %+v", u)
	}
	if n := len(fs.members[teamAID]); n != membersBefore {
		t.Fatalf("members %d -> %d", membersBefore, n)
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("audited: %+v", fs.auditLog)
	}
}
