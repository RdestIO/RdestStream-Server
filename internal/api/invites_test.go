package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

type inviteResp struct {
	ID            string  `json:"id"`
	Note          string  `json:"note"`
	Status        string  `json:"status"`
	Token         string  `json:"token"`
	CreatedBy     string  `json:"created_by"`
	CreatedByName string  `json:"created_by_name"`
	CreatedAt     string  `json:"created_at"`
	ExpiresAt     string  `json:"expires_at"`
	UsedAt        *string `json:"used_at"`
	UsedBySub     string  `json:"used_by_sub"`
	Team          *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"team"`
}

func decodeInvite(t *testing.T, b []byte) inviteResp {
	t.Helper()
	var r inviteResp
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	return r
}

// TestInviteAdminLifecycle: create → list (token visible) → revoke → list
// (token hidden) → revoke again 409; audit entries for create and revoke.
func TestInviteAdminLifecycle(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	h, iss := newZitadelTestServer(t, fs)
	adm := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}})}

	before := time.Now()
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/invites", map[string]string{"note": "  Company X  "}, adm)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %q", rec.Code, rec.Body.String())
	}
	created := decodeInvite(t, rec.Body.Bytes())
	if created.Status != "pending" || created.Note != "Company X" || created.CreatedBy != admin1Sub ||
		created.CreatedByName != "First Admin" || created.Team != nil || created.UsedAt != nil {
		t.Fatalf("created = %+v", created)
	}
	if !inviteTokenRe.MatchString(created.Token) {
		t.Fatalf("token %q must be 43 base64url chars", created.Token)
	}
	exp, err := time.Parse(time.RFC3339, created.ExpiresAt)
	if err != nil || exp.Before(before.Add(24*time.Hour-time.Minute)) || exp.After(time.Now().Add(24*time.Hour+time.Minute)) {
		t.Fatalf("expires_at = %q (%v), want now+24h", created.ExpiresAt, err)
	}
	if e := fs.lastAudit(t); e.Action != "invite.create" || e.ActorSub != admin1Sub || e.Target != created.ID ||
		e.Details["note"] != "Company X" || e.Details["expires_at"] != created.ExpiresAt {
		t.Fatalf("audit = %+v", e)
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/invites", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %q", rec.Code, rec.Body.String())
	}
	var list struct {
		Invites []inviteResp `json:"invites"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Invites) != 1 || list.Invites[0].Token != created.Token {
		t.Fatalf("list = %+v err=%v", list, err)
	}

	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/invites/"+created.ID, nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke: %d %q", rec.Code, rec.Body.String())
	}
	if revoked := decodeInvite(t, rec.Body.Bytes()); revoked.Status != "revoked" || revoked.Token != "" {
		t.Fatalf("revoked = %+v (token must be hidden)", revoked)
	}
	if e := fs.lastAudit(t); e.Action != "invite.revoke" || e.Target != created.ID {
		t.Fatalf("audit = %+v", e)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/invites", nil, adm)
	// Reset before reuse: json.Unmarshal only overwrites keys present in the
	// new document, so a stale Invites[0].Token from the pending list above
	// would otherwise survive omitempty dropping "token" from this response.
	list.Invites = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if list.Invites[0].Status != "revoked" || list.Invites[0].Token != "" {
		t.Fatalf("list after revoke = %+v", list.Invites[0])
	}

	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/invites/"+created.ID, nil, adm)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "invite_not_pending") {
		t.Fatalf("second revoke: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/invites/99999999-9999-9999-9999-999999999999", nil, adm)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id: %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/invites/not-a-uuid", nil, adm)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("bad id: %d", rec.Code)
	}
	if n := len(fs.auditLog); n != 2 {
		t.Fatalf("failed revokes must not audit: %d entries", n)
	}
}

func TestInviteAdminValidationAndAuth(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	h, iss := newZitadelTestServer(t, fs)
	adm := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}})}
	user := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: plainUsers})}

	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/invites", map[string]string{"note": strings.Repeat("x", 121)}, adm)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_note") {
		t.Fatalf("long note: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/invites", map[string]string{"note": strings.Repeat("ż", 120)}, adm)
	if rec.Code != http.StatusCreated {
		t.Fatalf("120 runes must pass: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/invites", nil, adm)
	if rec.Code != http.StatusCreated {
		t.Fatalf("empty body must pass (note optional): %d %q", rec.Code, rec.Body.String())
	}

	for _, c := range []struct {
		method, path string
	}{{http.MethodPost, "/api/v1/admin/invites"}, {http.MethodGet, "/api/v1/admin/invites"},
		{http.MethodDelete, "/api/v1/admin/invites/aaaaaaaa-0000-0000-0000-000000000001"}} {
		if rec := doJSON(t, h, c.method, c.path, nil, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s anon: %d", c.method, c.path, rec.Code)
		}
		if rec := doJSON(t, h, c.method, c.path, nil, user); rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s non-admin: %d", c.method, c.path, rec.Code)
		}
	}
}

// TestInviteListShowsTeamOrNull: a used invite carries {id, name} of its
// team; after the team is deleted the entry is still "used" with team null.
func TestInviteListShowsTeamOrNull(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	h, iss := newZitadelTestServer(t, fs)
	adm := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}})}
	ctx := context.Background()
	fs.CreateOrgInvite(ctx, strings.Repeat("a", 43), "", admin1Sub, time.Now().Add(time.Hour)) //nolint:errcheck
	_, team, err := fs.RedeemOrgInvite(ctx, strings.Repeat("a", 43), "Newman", "#ef4444",
		func(context.Context) (string, error) { return "9000000009", nil })
	if err != nil {
		t.Fatal(err)
	}

	var list struct {
		Invites []inviteResp `json:"invites"`
	}
	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/invites", nil, adm)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if e := list.Invites[0]; e.Status != "used" || e.Token != "" || e.UsedAt == nil || e.UsedBySub != "9000000009" ||
		e.Team == nil || e.Team.ID != team.ID || e.Team.Name != "Newman" {
		t.Fatalf("used entry = %+v", e)
	}

	fs.DeleteTeam(ctx, team.ID) //nolint:errcheck
	rec = doJSON(t, h, http.MethodGet, "/api/v1/admin/invites", nil, adm)
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if e := list.Invites[0]; e.Status != "used" || e.Team != nil {
		t.Fatalf("after team delete = %+v", e)
	}
}

const okToken = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" // 43 base64url chars

func registerBody() map[string]any {
	return map[string]any{
		"email": "lead@example.com", "display_name": "Anna Lead", "password": "Secret123!",
		"team_name": "Company X", "team_color": "#3b82f6",
	}
}

// pendingInvite seeds a pending invite issued by admin1 and returns its token.
func pendingInvite(t *testing.T, fs *fakeStore, token string) store.OrgInvite {
	t.Helper()
	inv, err := fs.CreateOrgInvite(context.Background(), token, "Company X", admin1Sub, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func TestPublicInviteDetail(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	h := newTestServer(fs)
	ctx := context.Background()

	pendingInvite(t, fs, okToken)
	rec := doJSON(t, h, http.MethodGet, "/api/v1/public/invites/"+okToken, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pending: %d %q", rec.Code, rec.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if _, ok := body["expires_at"]; !ok || len(body) != 1 {
		t.Fatalf("body must be exactly {expires_at}: %v", body)
	}

	expired := strings.Repeat("e", 43)
	fs.CreateOrgInvite(ctx, expired, "", admin1Sub, time.Now().Add(-time.Minute)) //nolint:errcheck
	rec = doJSON(t, h, http.MethodGet, "/api/v1/public/invites/"+expired, nil, nil)
	if rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), "invite_expired") {
		t.Fatalf("expired: %d %q", rec.Code, rec.Body.String())
	}

	revoked := pendingInvite(t, fs, strings.Repeat("r", 43))
	fs.RevokeOrgInvite(ctx, revoked.ID) //nolint:errcheck
	rec = doJSON(t, h, http.MethodGet, "/api/v1/public/invites/"+revoked.Token, nil, nil)
	if rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), "invite_revoked") {
		t.Fatalf("revoked: %d %q", rec.Code, rec.Body.String())
	}

	used := pendingInvite(t, fs, strings.Repeat("u", 43))
	fs.RedeemOrgInvite(ctx, used.Token, "T", "#ef4444", func(context.Context) (string, error) { return "s", nil }) //nolint:errcheck
	rec = doJSON(t, h, http.MethodGet, "/api/v1/public/invites/"+used.Token, nil, nil)
	if rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), "invite_used") {
		t.Fatalf("used: %d %q", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodGet, "/api/v1/public/invites/"+strings.Repeat("z", 43), nil, nil)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "invite_not_found") {
		t.Fatalf("unknown: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/public/invites/short", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("malformed: %d", rec.Code)
	}
}

func TestPublicInviteRegisterHappyPath(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{createSub: "9000000009"}
	h := newWriteTestServer(fs, dir)
	inv := pendingInvite(t, fs, okToken)

	rec := doJSON(t, h, http.MethodPost, "/api/v1/public/invites/"+okToken+"/register", registerBody(), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Email, DisplayName, TeamID, TeamName string
	}
	var raw map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	resp.Email, resp.DisplayName, resp.TeamID, resp.TeamName = raw["email"], raw["display_name"], raw["team_id"], raw["team_name"]
	if resp.Email != "lead@example.com" || resp.DisplayName != "Anna Lead" || resp.TeamID == "" || resp.TeamName != "Company X" {
		t.Fatalf("resp = %+v", resp)
	}

	// Zitadel got the user's own password, no invite-mode call.
	if dir.registerCalls != 1 || dir.registerEmail != "lead@example.com" || dir.registerName != "Anna Lead" ||
		dir.registerPassword != "Secret123!" || dir.createCalls != 0 {
		t.Fatalf("dir = %+v", dir)
	}
	// Team with the chosen color; the new sub leads it, added_by = issuing admin.
	team, found, _ := fs.GetTeam(context.Background(), resp.TeamID)
	if !found || team.Color != "#3b82f6" {
		t.Fatalf("team = %+v found=%v", team, found)
	}
	role, found, _ := fs.GetTeamMemberRole(context.Background(), resp.TeamID, "9000000009")
	if !found || role != "lead" || fs.members[resp.TeamID][0].AddedBy != admin1Sub {
		t.Fatalf("membership role=%q found=%v members=%+v", role, found, fs.members[resp.TeamID])
	}
	// Cache row, invited_by = the issuing admin.
	if u := fs.user("9000000009"); u.Email != "lead@example.com" || u.DisplayName != "Anna Lead" ||
		u.Username != "lead@example.com" || u.State != "active" || u.InvitedBy != admin1Sub {
		t.Fatalf("cache row = %+v", u)
	}
	// Invite consumed.
	if got, _ := fs.GetOrgInviteByToken(context.Background(), okToken); got.Status != "used" || got.UsedBySub != "9000000009" || got.TeamID != resp.TeamID {
		t.Fatalf("invite = %+v", got)
	}
	// Audit: invite.redeem then team.create, actor = the new sub, no password anywhere.
	if len(fs.auditLog) != 2 {
		t.Fatalf("audit = %+v", fs.auditLog)
	}
	e1, e2 := fs.auditLog[0], fs.auditLog[1]
	if e1.Action != "invite.redeem" || e1.ActorSub != "9000000009" || e1.Target != inv.ID ||
		e1.Details["email"] != "lead@example.com" || e1.Details["team_id"] != resp.TeamID || e1.Details["team_name"] != "Company X" {
		t.Fatalf("audit[0] = %+v", e1)
	}
	if e2.Action != "team.create" || e2.ActorSub != "9000000009" || e2.Target != resp.TeamID ||
		e2.Details["name"] != "Company X" || e2.Details["invite_id"] != inv.ID {
		t.Fatalf("audit[1] = %+v", e2)
	}
	for _, e := range fs.auditLog {
		if _, ok := e.Details["password"]; ok {
			t.Fatalf("password leaked into audit: %+v", e)
		}
	}
}

// TestPublicInviteRegisterSurvivesClientDisconnect: a request whose context
// is already cancelled (client closed the tab / dropped the connection) must
// still redeem — the Zitadel call sees a live context and the invite ends
// used, so the account never lands without its team.
func TestPublicInviteRegisterSurvivesClientDisconnect(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{createSub: "9000000010"}
	h := newWriteTestServer(fs, dir)
	pendingInvite(t, fs, okToken)

	b, err := json.Marshal(registerBody())
	if err != nil {
		t.Fatal(err)
	}
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/public/invites/"+okToken+"/register", strings.NewReader(string(b)))
	req = req.WithContext(cancelledCtx)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("register: %d %q", rec.Code, rec.Body.String())
	}
	if dir.registerCalls != 1 || dir.registerCtxErr != nil {
		t.Fatalf("directory must see a live context: calls=%d ctxErr=%v", dir.registerCalls, dir.registerCtxErr)
	}
	if got, _ := fs.GetOrgInviteByToken(context.Background(), okToken); got.Status != "used" || got.UsedBySub != "9000000010" {
		t.Fatalf("invite = %+v", got)
	}
}

func TestPublicInviteRegisterValidation(t *testing.T) {
	cases := []struct {
		name, field string
		value       any
		code        string
	}{
		{"bad email", "email", "not-an-email", "invalid_email"},
		{"empty display name", "display_name", "   ", "invalid_display_name"},
		{"long display name", "display_name", strings.Repeat("a", 81), "invalid_display_name"},
		{"short password", "password", "1234567", "invalid_password"},
		{"empty team name", "team_name", "", "invalid_team_name"},
		{"long team name", "team_name", strings.Repeat("t", 81), "invalid_team_name"},
		{"missing color", "team_color", "", "invalid_team_color"},
		{"bad color", "team_color", "red", "invalid_team_color"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fs := &fakeStore{}
			seedAdmins(fs)
			dir := &fakeDir{createSub: "9000000009"}
			h := newWriteTestServer(fs, dir)
			pendingInvite(t, fs, okToken)
			body := registerBody()
			body[c.field] = c.value
			rec := doJSON(t, h, http.MethodPost, "/api/v1/public/invites/"+okToken+"/register", body, nil)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.code) {
				t.Fatalf("%d %q, want 400 %s", rec.Code, rec.Body.String(), c.code)
			}
			if dir.registerCalls != 0 || len(fs.teams) != 0 || len(fs.auditLog) != 0 {
				t.Fatalf("side effects: dir=%d teams=%d audit=%d", dir.registerCalls, len(fs.teams), len(fs.auditLog))
			}
		})
	}

	// Upper-case color is accepted and stored lower-case; 80-rune names pass.
	fs := &fakeStore{}
	seedAdmins(fs)
	h := newWriteTestServer(fs, &fakeDir{createSub: "9000000009"})
	pendingInvite(t, fs, okToken)
	body := registerBody()
	body["team_color"] = "#3B82F6"
	body["display_name"] = strings.Repeat("ż", 80)
	body["team_name"] = strings.Repeat("ó", 80)
	rec := doJSON(t, h, http.MethodPost, "/api/v1/public/invites/"+okToken+"/register", body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
	if fs.teams[0].Color != "#3b82f6" {
		t.Fatalf("color = %q, want lower-case", fs.teams[0].Color)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/public/invites/"+okToken+"/register", "not json", nil)
	if rec.Code != http.StatusBadRequest && rec.Code != http.StatusGone {
		t.Fatalf("non-object body: %d", rec.Code)
	}
}

func TestPublicInviteRegisterErrors(t *testing.T) {
	newServer := func(t *testing.T, dir *fakeDir) (*fakeStore, http.Handler) {
		fs := &fakeStore{}
		seedAdmins(fs)
		var h http.Handler
		if dir == nil {
			h = newTestServer(fs) // nil UsersDirectory
		} else {
			h = newWriteTestServer(fs, dir)
		}
		return fs, h
	}
	post := func(t *testing.T, h http.Handler, token string) *httptest.ResponseRecorder {
		return doJSON(t, h, http.MethodPost, "/api/v1/public/invites/"+token+"/register", registerBody(), nil)
	}
	assertClean := func(t *testing.T, fs *fakeStore, dir *fakeDir, token string) {
		t.Helper()
		if got, _ := fs.GetOrgInviteByToken(context.Background(), token); got.Status != "pending" {
			t.Fatalf("invite must stay pending: %q", got.Status)
		}
		if len(fs.teams) != 0 || len(fs.auditLog) != 0 {
			t.Fatalf("side effects: teams=%d audit=%d", len(fs.teams), len(fs.auditLog))
		}
		if dir != nil && dir.registerCalls != 0 {
			t.Fatalf("Zitadel must not be called")
		}
	}

	t.Run("team_name_taken", func(t *testing.T) {
		dir := &fakeDir{createSub: "1"}
		fs, h := newServer(t, dir)
		fs.CreateTeam(context.Background(), "Company X") //nolint:errcheck
		pendingInvite(t, fs, okToken)
		if rec := post(t, h, okToken); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "team_name_taken") {
			t.Fatalf("%d %q", rec.Code, rec.Body.String())
		}
		if got, _ := fs.GetOrgInviteByToken(context.Background(), okToken); got.Status != "pending" || dir.registerCalls != 0 || len(fs.auditLog) != 0 {
			t.Fatalf("invite=%q dir=%d audit=%d", got.Status, dir.registerCalls, len(fs.auditLog))
		}
	})
	t.Run("email_taken", func(t *testing.T) {
		dir := &fakeDir{registerErr: zitadel.ErrEmailTaken}
		fs, h := newServer(t, dir)
		pendingInvite(t, fs, okToken)
		if rec := post(t, h, okToken); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "email_taken") {
			t.Fatalf("%d %q", rec.Code, rec.Body.String())
		}
		if got, _ := fs.GetOrgInviteByToken(context.Background(), okToken); got.Status != "pending" || len(fs.teams) != 0 || len(fs.auditLog) != 0 {
			t.Fatalf("rollback expected: invite=%q teams=%d audit=%d", got.Status, len(fs.teams), len(fs.auditLog))
		}
	})
	t.Run("password_policy", func(t *testing.T) {
		dir := &fakeDir{registerErr: &zitadel.PolicyError{Msg: "Password is too weak"}}
		fs, h := newServer(t, dir)
		pendingInvite(t, fs, okToken)
		rec := post(t, h, okToken)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "password_policy") || !strings.Contains(rec.Body.String(), "too weak") {
			t.Fatalf("%d %q", rec.Code, rec.Body.String())
		}
		if len(fs.teams) != 0 {
			t.Fatal("team must be rolled back")
		}
	})
	t.Run("write_forbidden", func(t *testing.T) {
		dir := &fakeDir{registerErr: zitadel.ErrWriteForbidden}
		fs, h := newServer(t, dir)
		pendingInvite(t, fs, okToken)
		if rec := post(t, h, okToken); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "zitadel_write_unavailable") {
			t.Fatalf("%d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("zitadel_down", func(t *testing.T) {
		dir := &fakeDir{registerErr: errors.New("connection refused")}
		fs, h := newServer(t, dir)
		pendingInvite(t, fs, okToken)
		if rec := post(t, h, okToken); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "zitadel_unavailable") {
			t.Fatalf("%d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("dir_not_configured", func(t *testing.T) {
		fs, h := newServer(t, nil)
		pendingInvite(t, fs, okToken)
		if rec := post(t, h, okToken); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "zitadel_write_unavailable") {
			t.Fatalf("%d %q", rec.Code, rec.Body.String())
		}
		assertClean(t, fs, nil, okToken)
	})
	t.Run("expired", func(t *testing.T) {
		dir := &fakeDir{createSub: "1"}
		fs, h := newServer(t, dir)
		fs.CreateOrgInvite(context.Background(), okToken, "", admin1Sub, time.Now().Add(-time.Second)) //nolint:errcheck
		if rec := post(t, h, okToken); rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), "invite_expired") {
			t.Fatalf("%d %q", rec.Code, rec.Body.String())
		}
		if dir.registerCalls != 0 || len(fs.teams) != 0 {
			t.Fatal("no account/team for an expired invite")
		}
	})
	t.Run("unknown_and_malformed", func(t *testing.T) {
		fs, h := newServer(t, &fakeDir{createSub: "1"})
		if rec := post(t, h, strings.Repeat("z", 43)); rec.Code != http.StatusNotFound {
			t.Fatalf("unknown: %d", rec.Code)
		}
		if rec := post(t, h, "short"); rec.Code != http.StatusNotFound {
			t.Fatalf("malformed: %d", rec.Code)
		}
		_ = fs
	})
	t.Run("orphan_account", func(t *testing.T) {
		dir := &fakeDir{createSub: "9000000009"}
		fs, h := newServer(t, dir)
		fs.redeemInviteErr = errors.New("db gone")
		pendingInvite(t, fs, okToken)
		if rec := post(t, h, okToken); rec.Code != http.StatusInternalServerError {
			t.Fatalf("%d %q", rec.Code, rec.Body.String())
		}
		if dir.registerCalls != 1 || len(fs.auditLog) != 0 {
			t.Fatalf("dir=%d audit=%d", dir.registerCalls, len(fs.auditLog))
		}
	})
}

func TestPublicInviteRegisterRateLimit(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	h := newWriteTestServer(fs, &fakeDir{createSub: "1"})
	// Unknown token: every attempt is a cheap 404, but each still counts.
	for i := 0; i < 5; i++ {
		if rec := doJSON(t, h, http.MethodPost, "/api/v1/public/invites/"+strings.Repeat("z", 43)+"/register", registerBody(), nil); rec.Code != http.StatusNotFound {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	rec := doJSON(t, h, http.MethodPost, "/api/v1/public/invites/"+strings.Repeat("z", 43)+"/register", registerBody(), nil)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "60" {
		t.Fatalf("6th: %d retry-after=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	// GET is not throttled by pubInviteRL.
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/public/invites/"+strings.Repeat("z", 43), nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("GET after limit: %d", rec.Code)
	}
}

// Organization invite links send no e-mail of their own: without SMTP an
// admin creates one as with it.
func TestCreateOrgInviteWorksWhenSMTPIsOff(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	h, iss := newEmailOffTestServer(t, fs, &fakeDir{})
	adm := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}})}
	user := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: plainUsers})}

	if rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/invites", nil, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d %q", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/invites", nil, user); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin: %d %q", rec.Code, rec.Body.String())
	}
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/invites", map[string]string{"note": "Company X"}, adm)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %q, want 201", rec.Code, rec.Body.String())
	}
	if inv := decodeInvite(t, rec.Body.Bytes()); inv.Status != "pending" || len(inv.Token) != 43 {
		t.Fatalf("created invite = %+v, want pending with a token", inv)
	}
	if e := fs.lastAudit(t); e.Action != "invite.create" {
		t.Fatalf("audit = %+v", e)
	}
}

// TestListAndRevokeOrgInvitesWorkWhenSMTPIsOff: invites issued before SMTP
// was removed can still be listed and revoked.
func TestListAndRevokeOrgInvitesWorkWhenSMTPIsOff(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	h, iss := newEmailOffTestServer(t, fs, &fakeDir{})
	adm := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}})}
	inv := pendingInvite(t, fs, okToken)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/invites", nil, adm)
	var list struct {
		Invites []inviteResp `json:"invites"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Invites) != 1 {
		t.Fatalf("list: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/invites/"+inv.ID, nil, adm)
	if rec.Code != http.StatusOK || decodeInvite(t, rec.Body.Bytes()).Status != "revoked" {
		t.Fatalf("revoke: %d %q", rec.Code, rec.Body.String())
	}
}

// Opening the link and registering through it work without SMTP: the
// server sends no e-mail, and the code Zitadel is asked to mail is needed
// only when the login asks for it (EMAIL_VERIFICATION, which compose.yaml
// sets only with SMTP_HOST).
func TestPublicInviteWorksWhenSMTPIsOff(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{createSub: "9000000009"}
	h, _ := newEmailOffTestServer(t, fs, dir)
	pendingInvite(t, fs, okToken)

	rec := doJSON(t, h, http.MethodGet, "/api/v1/public/invites/"+okToken, nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "expires_at") {
		t.Fatalf("detail: %d %q, want 200", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/public/invites/"+strings.Repeat("z", 43), nil, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown token: %d, want 404", rec.Code)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/public/invites/"+okToken+"/register", registerBody(), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register: %d %q, want 201", rec.Code, rec.Body.String())
	}
	if dir.registerCalls != 1 {
		t.Fatalf("Zitadel register calls = %d, want 1", dir.registerCalls)
	}
	if inv, err := fs.GetOrgInviteByToken(context.Background(), okToken); err != nil || inv.Status != "used" || inv.UsedBySub != "9000000009" {
		t.Fatalf("invite = %+v err=%v, want used by the new account", inv, err)
	}
	if len(fs.teams) != 1 {
		t.Fatalf("teams = %+v, want the new one", fs.teams)
	}
}
