package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/config"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

// Numeric fixture subs (Zitadel subs are always numeric; validSub/subRe in
// users.go rejects anything else — see TestSubParamMustBeNumeric).
const (
	admin1Sub  = "1000000001"
	admin2Sub  = "1000000002"
	plainUsers = "2000000001"
	memberSub  = "3000000001"
)

// newWriteTestServer is newTestServer with a configurable UsersDirectory:
// newTestServer always passes nil, which cannot exercise the account
// lifecycle/role write endpoints (they answer 503 zitadel_write_unavailable
// without one).
func newWriteTestServer(fs *fakeStore, dir *fakeDir) http.Handler {
	return New(testConfig(), fs, nil, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// newWriteZitadelTestServer is newZitadelTestServer (stage2_test.go) with a
// configurable UsersDirectory instead of a hardcoded nil.
func newWriteZitadelTestServer(t *testing.T, fs *fakeStore, dir *fakeDir) (http.Handler, *authtest.Issuer) {
	t.Helper()
	return newWriteZitadelTestServerCfg(t, testConfig(), fs, dir)
}

// newEmailOffTestServer is newWriteZitadelTestServer on a server without
// SMTP_HOST (EmailEnabled false).
func newEmailOffTestServer(t *testing.T, fs *fakeStore, dir *fakeDir) (http.Handler, *authtest.Issuer) {
	t.Helper()
	cfg := testConfig()
	cfg.EmailEnabled = false
	return newWriteZitadelTestServerCfg(t, cfg, fs, dir)
}

// assertEmailUnavailable checks the answer every e-mail-dependent call gives
// while e-mail is off.
func assertEmailUnavailable(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if rec.Code != http.StatusServiceUnavailable || json.Unmarshal(rec.Body.Bytes(), &e) != nil ||
		e.Error != "email_unavailable" || e.Message != "e-mail is not configured on this server" {
		t.Fatalf("got %d %q, want 503 email_unavailable", rec.Code, rec.Body.String())
	}
}

func newWriteZitadelTestServerCfg(t *testing.T, cfg *config.Config, fs *fakeStore, dir *fakeDir) (http.Handler, *authtest.Issuer) {
	t.Helper()
	iss := authtest.NewIssuer(t)
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = "" // audience check skipped in these tests
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	return New(cfg, fs, v, dir, slog.New(slog.NewTextHandler(io.Discard, nil))), iss
}

func seedAdmins(fs *fakeStore) {
	fs.users = map[string]store.User{
		admin1Sub:  {Sub: admin1Sub, DisplayName: "First Admin", State: "active", IsAdmin: true},
		admin2Sub:  {Sub: admin2Sub, DisplayName: "Second Admin", State: "active", IsAdmin: true},
		plainUsers: {Sub: plainUsers, DisplayName: "User", State: "active"},
	}
}

func TestCreateUserInviteAndPassword(t *testing.T) {
	fs := &fakeStore{}
	dir := &fakeDir{createSub: "9999999999", createSent: true}
	h := newWriteTestServer(fs, dir)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users",
		map[string]string{"email": "new@example.com", "display_name": "New Person", "mode": "invite"}, adm)
	if rec.Code != http.StatusCreated {
		t.Fatalf("invite: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Sub        string `json:"sub"`
		InviteSent bool   `json:"invite_sent"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Sub != "9999999999" || !resp.InviteSent {
		t.Fatalf("resp = %+v", resp)
	}
	if u := fs.user("9999999999"); u.Email != "new@example.com" || u.State != "active" || u.InvitedBy != "static-admin" {
		t.Fatalf("cache = %+v", u) // created account lands in the cache immediately, invited_by = creator's sub
	}
	if e := fs.lastAudit(t); e.Action != "user.invite" || e.Target != "9999999999" || e.Details["password"] != nil {
		t.Fatalf("audit = %+v", e)
	}

	// Password mode: too-short password rejected before Zitadel.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users",
		map[string]string{"email": "x@example.com", "mode": "password", "password": "short"}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_password" {
		t.Fatalf("short pw: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users",
		map[string]string{"email": "x@example.com", "mode": "password", "password": "Looonger123!"}, adm)
	if rec.Code != http.StatusCreated || fs.lastAudit(t).Action != "user.create" {
		t.Fatalf("password mode: %d audit=%+v", rec.Code, fs.lastAudit(t))
	}

	// Validation + error mapping.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users", map[string]string{"email": "bad", "mode": "invite"}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_email" {
		t.Fatalf("bad email: %d %q", rec.Code, rec.Body.String())
	}
	dir.writeErr = zitadel.ErrEmailTaken
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users",
		map[string]string{"email": "dup@example.com", "mode": "invite"}, adm)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "email_taken" {
		t.Fatalf("dup: %d %q", rec.Code, rec.Body.String())
	}
	dir.writeErr = zitadel.ErrWriteForbidden
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users",
		map[string]string{"email": "y@example.com", "mode": "invite"}, adm)
	if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "zitadel_write_unavailable" {
		t.Fatalf("forbidden: %d %q", rec.Code, rec.Body.String())
	}
}

func TestAdminCreateInviteReturnsEmailUnavailableWhenSMTPIsOff(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{createSub: "9999999999", createSent: true}
	h, iss := newEmailOffTestServer(t, fs, dir)
	adm := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}})}
	user := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: plainUsers})}
	valid := map[string]string{"email": "new@example.com", "display_name": "New Person", "mode": "invite"}

	if rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users", valid, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d %q", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users", valid, user); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin: %d %q", rec.Code, rec.Body.String())
	}

	// The gate answers before any other validation of an invite-mode body.
	for name, body := range map[string]map[string]string{
		"valid":         valid,
		"invalid email": {"email": "bad", "mode": "invite"},
		"with password": {"email": "new@example.com", "mode": "invite", "password": "Looonger123!"},
	} {
		t.Run(name, func(t *testing.T) {
			assertEmailUnavailable(t, doJSON(t, h, http.MethodPost, "/api/v1/admin/users", body, adm))
		})
	}

	if dir.createCalls != 0 {
		t.Fatalf("Zitadel was called %d times", dir.createCalls)
	}
	if u := fs.user("9999999999"); u.Sub != "" {
		t.Fatalf("users cache written: %+v", u)
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("audited: %+v", fs.auditLog)
	}
}

// The gate needs the decoded mode, so a body that does not decode keeps its
// 400 invalid_json.
func TestAdminCreateMalformedJSONStaysInvalidJSONWhenSMTPIsOff(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{createSub: "9999999999"}
	h, iss := newEmailOffTestServer(t, fs, dir)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/users", strings.NewReader(`{"mode":"invite",`))
	req.Header.Set("Authorization", "Bearer "+iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_json" {
		t.Fatalf("malformed: %d %q", rec.Code, rec.Body.String())
	}
	if dir.createCalls != 0 {
		t.Fatalf("Zitadel was called %d times", dir.createCalls)
	}
}

func TestAdminCreateWithPasswordStillWorksWhenSMTPIsOff(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{createSub: "9999999999"}
	h, iss := newEmailOffTestServer(t, fs, dir)
	adm := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}})}

	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users",
		map[string]string{"email": "new@example.com", "mode": "password", "password": "Looonger123!"}, adm)
	if rec.Code != http.StatusCreated {
		t.Fatalf("password mode: %d %q", rec.Code, rec.Body.String())
	}
	if dir.createCalls != 1 || dir.createInvite || dir.createPassword != "Looonger123!" {
		t.Fatalf("CreateHumanUser calls=%d invite=%v", dir.createCalls, dir.createInvite)
	}
	if u := fs.user("9999999999"); u.Email != "new@example.com" {
		t.Fatalf("cache = %+v", u)
	}
	if e := fs.lastAudit(t); e.Action != "user.create" {
		t.Fatalf("audit = %+v", e)
	}

	// No mode is still invalid_mode: there is no default mode to gate.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users", map[string]string{"email": "x@example.com"}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_mode" {
		t.Fatalf("no mode: %d %q", rec.Code, rec.Body.String())
	}
}

func TestLifecycleGuardsAndDenylist(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{}
	h := newWriteTestServer(fs, dir)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	// Deactivate a user: Zitadel called, mirror updated, denylist immediate.
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+plainUsers+"/deactivate", nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("deactivate: %d %q", rec.Code, rec.Body.String())
	}
	if len(dir.deactivated) != 1 || dir.deactivated[0] != plainUsers {
		t.Fatalf("zitadel calls = %+v", dir.deactivated)
	}
	if u := fs.user(plainUsers); u.State != "inactive" || !u.Blocked {
		t.Fatalf("mirror = %+v", u)
	}
	if fs.lastAudit(t).Action != "user.deactivate" {
		t.Fatalf("audit = %+v", fs.lastAudit(t))
	}

	// Reactivate clears the flag.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+plainUsers+"/reactivate", nil, adm)
	if rec.Code != http.StatusNoContent || fs.user(plainUsers).Blocked || fs.user(plainUsers).State != "active" {
		t.Fatalf("reactivate: %d %+v", rec.Code, fs.user(plainUsers))
	}
	if fs.lastAudit(t).Action != "user.reactivate" {
		t.Fatalf("audit = %+v", fs.lastAudit(t))
	}
}

func TestAdminGrantRevokeAndLastAdmin(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{}
	h, iss := newWriteZitadelTestServer(t, fs, dir)
	admTok := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}})}

	// Grant.
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+plainUsers+"/admin", nil, admTok)
	if rec.Code != http.StatusNoContent || !fs.user(plainUsers).IsAdmin || fs.lastAudit(t).Action != "user.admin_grant" {
		t.Fatalf("grant: %d %+v %+v", rec.Code, fs.user(plainUsers), fs.lastAudit(t))
	}
	if len(dir.granted) != 1 || dir.granted[0] != plainUsers {
		t.Fatalf("granted = %v", dir.granted)
	}

	// Self-revoke forbidden.
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/users/"+admin1Sub+"/admin", nil, admTok)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "cannot_target_self" {
		t.Fatalf("self revoke: %d %q", rec.Code, rec.Body.String())
	}

	// Revoke down to the last admin → 409.
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/users/"+plainUsers+"/admin", nil, admTok)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke plainUsers: %d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/admin/users/"+admin2Sub+"/admin", nil, admTok)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoke admin2Sub: %d", rec.Code)
	}
	// admin1Sub is now the last active admin; deactivating him must be blocked
	// (even by static-admin) and self-revoke already blocked above.
	admStatic := map[string]string{"Authorization": "Bearer test-admin-token"}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+admin1Sub+"/deactivate", nil, admStatic)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "last_admin" {
		t.Fatalf("last admin: %d %q", rec.Code, rec.Body.String())
	}
}

func TestDeleteUserCleansUp(t *testing.T) {
	fs := teamsFixture()
	seedAdmins(fs)
	_ = fs.AddTeamMember(context.Background(), teamAID, plainUsers, "member", admin1Sub)
	dir := &fakeDir{}
	h := newWriteTestServer(fs, dir)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/users/"+plainUsers, nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %q", rec.Code, rec.Body.String())
	}
	u := fs.user(plainUsers)
	if u.State != "deleted" || !u.Blocked {
		t.Fatalf("mirror = %+v", u)
	}
	if ok, _ := fs.IsTeamMember(context.Background(), teamAID, plainUsers); ok {
		t.Fatal("membership not cleaned")
	}
	if len(dir.deleted) != 1 || fs.lastAudit(t).Action != "user.delete" {
		t.Fatalf("delete calls/audit = %v %+v", dir.deleted, fs.lastAudit(t))
	}
}

// TestDeleteGhostUserCachedAsDeleted covers the "already recorded as deleted"
// ghost: the local cache row already has State == "deleted" (e.g. a prior
// delete call's Zitadel leg succeeded but the process died before local
// cleanup finished), yet memberships/views still linger. handleDeleteUser
// must skip the Zitadel call entirely (nothing left to delete there) and
// still run the local cleanup so the remains are purgeable from the admin UI.
func TestDeleteGhostUserCachedAsDeleted(t *testing.T) {
	const ghostSub = "5000000001"
	fs := teamsFixture()
	seedAdmins(fs)
	fs.users[ghostSub] = store.User{Sub: ghostSub, DisplayName: "Ghost", Email: "ghost@x", State: "deleted"}
	if err := fs.AddTeamMember(context.Background(), teamAID, ghostSub, "member", admin1Sub); err != nil {
		t.Fatalf("seed membership: %v", err)
	}
	dir := &fakeDir{}
	h := newWriteTestServer(fs, dir)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/users/"+ghostSub, nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete ghost: %d %q", rec.Code, rec.Body.String())
	}
	if len(dir.deleted) != 0 {
		t.Fatalf("zitadel must not be called for an already-deleted cache row: %v", dir.deleted)
	}
	if ok, _ := fs.IsTeamMember(context.Background(), teamAID, ghostSub); ok {
		t.Fatal("membership not cleaned")
	}
	e := fs.lastAudit(t)
	if e.Action != "user.delete" || e.Target != ghostSub || e.Details["zitadel_missing"] != true {
		t.Fatalf("audit = %+v", e)
	}
}

// TestDeleteUserToleratesMissingZitadelUser covers the "true ghost" case: the
// local cache still has an active row, but Zitadel no longer knows the user
// (deleted straight from the console). The old behaviour 404'd here, which
// permanently stranded the local remains since guardTarget/GetUser found the
// row "fine" every time. It must instead log and proceed with local cleanup.
func TestDeleteUserToleratesMissingZitadelUser(t *testing.T) {
	fs := teamsFixture()
	seedAdmins(fs)
	_ = fs.AddTeamMember(context.Background(), teamAID, plainUsers, "member", admin1Sub)
	dir := &fakeDir{writeErr: zitadel.ErrUserNotFound}
	h := newWriteTestServer(fs, dir)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/users/"+plainUsers, nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %q, want 204 (tolerate missing zitadel user)", rec.Code, rec.Body.String())
	}
	u := fs.user(plainUsers)
	if u.State != "deleted" || !u.Blocked {
		t.Fatalf("mirror = %+v", u)
	}
	if ok, _ := fs.IsTeamMember(context.Background(), teamAID, plainUsers); ok {
		t.Fatal("membership not cleaned")
	}
	if len(dir.deleted) != 0 {
		t.Fatalf("fakeDir.DeleteUser returned an error, must not record a successful delete: %v", dir.deleted)
	}
	e := fs.lastAudit(t)
	if e.Action != "user.delete" || e.Target != plainUsers || e.Details["zitadel_missing"] != true {
		t.Fatalf("audit = %+v", e)
	}
}

// TestPurgeUser covers the tombstone-purge matrix: active user (409
// not_deleted, and — since PurgeUser's atomic `state = 'deleted'` predicate
// is the sole gate on cleanup/audit, not a separate GetUser check — no
// membership/view mutation and no audit entry at all), missing user (404),
// non-numeric sub (404, no mutation), a store-layer failure on the delete
// itself (500, no audit), and the success path on a deleted user with
// lingering memberships/views (204, cache row gone, cleanup counts audited,
// and — unlike DELETE .../users/{sub} — no Zitadel call at all, since the
// account is already gone upstream).
func TestPurgeUser(t *testing.T) {
	const deletedSub = "6000000001"
	const errSub = "6000000002"
	fs := teamsFixture()
	seedAdmins(fs)
	dir := &fakeDir{}
	h := newWriteTestServer(fs, dir)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	// Active user: refused, not a tombstone. Seed a membership + view first
	// so a bug that runs cleanup before/regardless of the actual delete (the
	// ordering this test guards against) would be caught here rather than
	// masked by there being nothing to clean up.
	if err := fs.AddTeamMember(context.Background(), teamAID, plainUsers, "member", admin1Sub); err != nil {
		t.Fatalf("seed membership: %v", err)
	}
	if _, err := fs.CreateView(context.Background(), plainUsers, "Active user's view", nil); err != nil {
		t.Fatalf("seed view: %v", err)
	}
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+plainUsers+"/purge", nil, adm)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "not_deleted" {
		t.Fatalf("purge active: %d %q", rec.Code, rec.Body.String())
	}
	if msg := errMessage(t, rec); msg != "only accounts in state 'deleted' can be removed from the list" {
		t.Fatalf("purge active: message %q", msg)
	}
	if u := fs.user(plainUsers); u.State != "active" {
		t.Fatalf("active user must be untouched: %+v", u)
	}
	if ok, _ := fs.IsTeamMember(context.Background(), teamAID, plainUsers); !ok {
		t.Fatal("membership of a refused purge must survive")
	}
	if views, _ := fs.ListViews(context.Background(), plainUsers); len(views) != 1 {
		t.Fatalf("views of a refused purge must survive: %+v", views)
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("refused purge must not audit anything: %+v", fs.auditLog)
	}

	// Missing user.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users/9999999999/purge", nil, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "user_not_found" {
		t.Fatalf("purge missing: %d %q", rec.Code, rec.Body.String())
	}

	// Non-numeric sub: 404, before any store mutation is possible.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users/not-a-sub/purge", nil, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "user_not_found" {
		t.Fatalf("purge non-numeric: %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("404 paths must not audit anything: %+v", fs.auditLog)
	}

	// Store-layer failure on the delete itself (e.g. a transient DB error):
	// 500, and — like the 409 case above — no cleanup/audit, since the
	// delete that would have made this real never happened.
	fs.users[errSub] = store.User{Sub: errSub, DisplayName: "Failure", Email: "failure@x", State: "deleted"}
	fs.purgeErr = errors.New("boom")
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+errSub+"/purge", nil, adm)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("purge store error: %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != 0 {
		t.Fatalf("a failed purge must not audit anything: %+v", fs.auditLog)
	}
	if _, found, _ := fs.GetUser(context.Background(), errSub); !found {
		t.Fatal("row must survive a failed purge (PurgeUser itself errored, never deleted it)")
	}
	fs.purgeErr = nil

	// Deleted user with a lingering membership and view: success path.
	fs.users[deletedSub] = store.User{
		Sub: deletedSub, DisplayName: "Ghost", Email: "ghost@x", Username: "ghost", State: "deleted",
	}
	if err := fs.AddTeamMember(context.Background(), teamAID, deletedSub, "member", admin1Sub); err != nil {
		t.Fatalf("seed membership: %v", err)
	}
	if _, err := fs.CreateView(context.Background(), deletedSub, "Ghost's view", nil); err != nil {
		t.Fatalf("seed view: %v", err)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+deletedSub+"/purge", nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("purge deleted: %d %q", rec.Code, rec.Body.String())
	}
	if _, found, _ := fs.GetUser(context.Background(), deletedSub); found {
		t.Fatal("cache row must be gone after purge")
	}
	if ok, _ := fs.IsTeamMember(context.Background(), teamAID, deletedSub); ok {
		t.Fatal("membership not cleaned")
	}
	if views, _ := fs.ListViews(context.Background(), deletedSub); len(views) != 0 {
		t.Fatalf("views not cleaned: %+v", views)
	}
	e := fs.lastAudit(t)
	if e.Action != "user.purge" || e.Target != deletedSub {
		t.Fatalf("audit = %+v", e)
	}
	if e.Details["email"] != "ghost@x" || e.Details["display_name"] != "Ghost" {
		t.Fatalf("audit identity = %+v", e.Details)
	}
	if e.Details["memberships_removed"] != int64(1) || e.Details["views_removed"] != int64(1) {
		t.Fatalf("audit counts = %+v", e.Details)
	}
	// Exactly one audit entry across the whole test: only the success path
	// above ever wrote one.
	if len(fs.auditLog) != 1 {
		t.Fatalf("audit log = %+v, want exactly 1 entry", fs.auditLog)
	}

	// No Zitadel interaction whatsoever, across the whole test.
	if len(dir.deactivated)+len(dir.reactivated)+len(dir.deleted)+len(dir.granted)+len(dir.revoked)+dir.createCalls != 0 {
		t.Fatalf("purge must never call Zitadel: dir = %+v", dir)
	}
}

func TestDenylistBlocksRequests(t *testing.T) {
	fs := teamsFixture()
	fs.users = map[string]store.User{memberSub: {Sub: memberSub, DisplayName: "Member", State: "active"}}
	dir := &fakeDir{}
	h, iss := newWriteZitadelTestServer(t, fs, dir)
	tok := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: memberSub})}
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	// Works before blocking.
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, tok); rec.Code != http.StatusOK {
		t.Fatalf("pre-block: %d", rec.Code)
	}
	// Deactivate through the API: sets blocked AND refreshes the denylist —
	// the very next request with a still-valid JWT must bounce.
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+memberSub+"/deactivate", nil, adm); rec.Code != http.StatusNoContent {
		t.Fatalf("deactivate: %d %q", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, tok); rec.Code != http.StatusUnauthorized || errCode(t, rec) != "account_blocked" {
		t.Fatalf("post-block: %d %q", rec.Code, rec.Body.String())
	}
	// Reactivation restores access immediately.
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+memberSub+"/reactivate", nil, adm); rec.Code != http.StatusNoContent {
		t.Fatalf("reactivate: %d", rec.Code)
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, tok); rec.Code != http.StatusOK {
		t.Fatalf("post-reactivate: %d", rec.Code)
	}
	// Static admin token is never denylisted.
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, adm); rec.Code != http.StatusOK {
		t.Fatalf("static admin blocked: %d", rec.Code)
	}
}

// TestSubParamMustBeNumeric guards against the percent-encoding bypass: chi
// routes on the RAW (still percent-encoded) path and chi.URLParam returns
// the {sub} segment undecoded, so without validation a caller could smuggle
// "../malicious" or an encoded form of a real sub (e.g. "%31%30" decodes to
// "10") past guardTarget's string-equality self-check and the GetUser
// last-admin lookup — both compare/look up the raw escaped string, which
// never matches the real decoded sub — while the Zitadel client still sends
// that raw string in the outbound request path, where Zitadel itself decodes
// it and acts on the real target. Every {sub} handler must reject anything
// that isn't a bare numeric sub, before guardTarget or Zitadel are ever
// reached.
func TestSubParamMustBeNumeric(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{}
	h := newWriteTestServer(fs, dir)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	paths := []string{
		// Path-traversal shape: chi's raw-path routing keeps "%2f" encoded
		// (never expanded into a literal "/"), so this lands in {sub} whole.
		"/api/v1/admin/users/%2e%2e%2fmalicious/deactivate",
		// Percent-encoded digits that decode to a real sub ("%31%30..." ->
		// "10..."), which — if ever decoded — would equal an existing user.
		"/api/v1/admin/users/%31%30%30000000000000001/deactivate",
	}
	for _, p := range paths {
		rec := doJSON(t, h, http.MethodPost, p, nil, adm)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "user_not_found" {
			t.Fatalf("%s: status=%d body=%q, want 404 user_not_found", p, rec.Code, rec.Body.String())
		}
	}
	if len(dir.deactivated) != 0 {
		t.Fatalf("zitadel must never be called for an unvalidated sub: %v", dir.deactivated)
	}
}

// TestDeactivateSurvivesCancelledRequestContext mirrors
// TestAuditSurvivesCancelledRequestContext (audit_test.go): a client that
// drops the connection right after Zitadel confirms the deactivation must
// not leave the local `blocked` flag unset — the denylist would then never
// recover, since nothing else ever retries this write. fakeStore.SetUserBlocked
// rejects an already-cancelled context, so this exercises the handler's use
// of context.WithoutCancel for its post-success store writes.
func TestDeactivateSurvivesCancelledRequestContext(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	dir := &fakeDir{}
	h := newWriteTestServer(fs, dir)

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/"+plainUsers+"/deactivate", nil)
	req.Header.Set("Authorization", "Bearer test-admin-token")
	req = req.WithContext(ctx)
	cancel() // client dropped the connection before the handler ever ran

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d %q", rec.Code, rec.Body.String())
	}
	if len(dir.deactivated) != 1 || dir.deactivated[0] != plainUsers {
		t.Fatalf("zitadel calls = %v", dir.deactivated)
	}
	if !fs.user(plainUsers).Blocked {
		t.Fatal("blocked flag must survive a cancelled request context (context.WithoutCancel missing?)")
	}
}

// --- S-12: the users cache decides admin and active per request ---

// TestRequireAdminRefusesRevokedFlag: an admin revoked through the panel
// loses every admin power on the next request, whatever the token says.
func TestRequireAdminRefusesRevokedFlag(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	fs.streams = teamsFixture().streams
	fs.teams = teamsFixture().teams
	dir := &fakeDir{}
	h, iss := newWriteZitadelTestServer(t, fs, dir)
	tok := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin2Sub, Roles: []string{"admin"}})}
	adm := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: admin1Sub, Roles: []string{"admin"}})}

	if rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/teams", nil, tok); rec.Code != http.StatusOK {
		t.Fatalf("before revoke: %d %q", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/users/"+admin2Sub+"/admin", nil, adm); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %q", rec.Code, rec.Body.String())
	}
	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/teams", nil, tok)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "forbidden" {
		t.Fatalf("admin route after revoke: %d %q, want 403 forbidden", rec.Code, rec.Body.String())
	}
	// Routes for any user see the revoked admin as a plain user.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/me", nil, tok)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"is_admin":false`) {
		t.Fatalf("/me after revoke: %d %q, want is_admin false", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/streams", nil, tok)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), streamA) {
		t.Fatalf("/streams after revoke: %d %q, want no team streams", rec.Code, rec.Body.String())
	}
}

// TestRequireAdminClaimDecidesWithoutKnownFlag: an is_admin=false nobody
// asserted (no cache row, or a row the panel created without a grants
// listing) leaves the token's role in force.
func TestRequireAdminClaimDecidesWithoutKnownFlag(t *testing.T) {
	fs := &fakeStore{}
	fs.users = map[string]store.User{
		admin1Sub: {Sub: admin1Sub, State: "active"}, // e.g. created through the panel, granted in Zitadel's console
	}
	h, iss := newWriteZitadelTestServer(t, fs, &fakeDir{})
	for _, sub := range []string{admin1Sub, admin2Sub /* no row */} {
		tok := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub, Roles: []string{"admin"}})}
		if rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/teams", nil, tok); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %q, want 200", sub, rec.Code, rec.Body.String())
		}
	}
}

// TestRequireAdminStaticTokenStillAdmin: ADMIN_TOKEN has no cache row and
// keeps admin, also with a row of the same sub present.
func TestRequireAdminStaticTokenStillAdmin(t *testing.T) {
	fs := &fakeStore{}
	fs.users = map[string]store.User{
		"static-admin": {Sub: "static-admin", State: "inactive", AdminKnown: true},
	}
	h := newWriteTestServer(fs, &fakeDir{})
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/teams", nil, adm); rec.Code != http.StatusOK {
		t.Fatalf("admin route: %d %q", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, adm); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"is_admin":true`) {
		t.Fatalf("/me: %d %q", rec.Code, rec.Body.String())
	}
}

// TestPurgedAccountTokenRefused: delete → purge → the account's still-valid
// token is refused, after the denylist reloads, on a restarted server over
// the same database, and after a sync pass whose listing still shows the
// account. A sub never seen still signs in.
func TestPurgedAccountTokenRefused(t *testing.T) {
	const goneSub = "7000000001"
	fs := teamsFixture()
	seedAdmins(fs)
	fs.users[goneSub] = store.User{Sub: goneSub, DisplayName: "Leaving", State: "active", IsAdmin: true, AdminKnown: true}
	dir := &fakeDir{admins: []string{admin1Sub, admin2Sub, goneSub}}
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer, cfg.ZitadelClientID = iss.URL(), ""
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	s, h := newServer(cfg, fs, v, dir, syncLogger())
	t.Cleanup(func() { s.stopKicks(context.Background()) })
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}
	old := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: goneSub, Roles: []string{"admin"}})}

	if rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/users/"+goneSub, nil, adm); rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %q", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+goneSub+"/purge", nil, adm); rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		t.Fatalf("purge: %d %q", rec.Code, rec.Body.String())
	}
	if err := s.deny.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	refused := func(step string, h http.Handler) {
		t.Helper()
		for _, path := range []string{"/api/v1/me", "/api/v1/admin/teams"} {
			if rec := doJSON(t, h, http.MethodGet, path, nil, old); rec.Code != http.StatusUnauthorized || errCode(t, rec) != "account_blocked" {
				t.Fatalf("%s: %s %d %q, want 401 account_blocked", step, path, rec.Code, rec.Body.String())
			}
		}
	}
	refused("after purge and denylist reload", h)

	s2, h2 := newServer(cfg, fs, v, dir, syncLogger())
	t.Cleanup(func() { s2.stopKicks(context.Background()) })
	refused("restarted server", h2)

	dir.users = []zitadel.User{{Sub: admin1Sub, State: "active"}, {Sub: admin2Sub, State: "active"}, {Sub: plainUsers, State: "active"}, {Sub: goneSub, State: "active"}}
	if _, err := s.userSync.SyncOnce(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if _, found, _ := fs.GetUser(context.Background(), goneSub); found {
		t.Fatal("a stale listing re-inserted the purged account")
	}
	refused("after a stale listing", h)

	fresh := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "7000000002"})}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, fresh); rec.Code != http.StatusOK {
		t.Fatalf("never-seen sub: %d %q, want 200", rec.Code, rec.Body.String())
	}
}

// TestJWTWithStaticAdminSubjectRefused: a signed JWT whose subject is the
// ADMIN_TOKEN identity's is neither that identity nor exempt from the users
// cache; it is refused outright.
func TestJWTWithStaticAdminSubjectRefused(t *testing.T) {
	fs := &fakeStore{}
	h, iss := newWriteZitadelTestServer(t, fs, &fakeDir{})
	tok := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: auth.StaticAdminSubject, Roles: []string{"admin"}})}
	for _, path := range []string{"/api/v1/me", "/api/v1/admin/teams"} {
		rec := doJSON(t, h, http.MethodGet, path, nil, tok)
		if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_token" {
			t.Fatalf("%s: %d %q, want 401 invalid_token", path, rec.Code, rec.Body.String())
		}
	}
	// Claims carrying the subject but not the StaticAdmin flag (any path
	// that could produce them) still go through the cache.
	fs.users = map[string]store.User{auth.StaticAdminSubject: {Sub: auth.StaticAdminSubject, State: "deleted"}}
	s, _ := newKickServer(t, testConfig(), fs, staticClaims{auth.Claims{Subject: auth.StaticAdminSubject, Roles: map[string]bool{auth.AdminRole: true}}})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/me", nil)
	req.Header.Set("Authorization", "Bearer some-jwt")
	if _, ok := s.resolveAccess(rec, req); ok || rec.Code != http.StatusUnauthorized {
		t.Fatalf("claims with the static subject but no flag: ok=%v code=%d, want refused", ok, rec.Code)
	}
}

// staticClaims is a TokenVerifier that accepts any token as c.
type staticClaims struct{ c auth.Claims }

func (v staticClaims) Verify(context.Context, string) (auth.Claims, error) { return v.c, nil }

// TestRequireUserRefusesInactiveState: an account deactivated or deleted in
// Zitadel (state mirrored by the directory sync) is refused at once, also
// without the panel's blocked flag.
func TestRequireUserRefusesInactiveState(t *testing.T) {
	for _, state := range []string{"inactive", "deleted"} {
		fs := &fakeStore{}
		fs.users = map[string]store.User{memberSub: {Sub: memberSub, State: state}}
		h, iss := newWriteZitadelTestServer(t, fs, &fakeDir{})
		tok := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: memberSub, Roles: []string{"admin"}})}
		for _, path := range []string{"/api/v1/me", "/api/v1/admin/teams"} {
			rec := doJSON(t, h, http.MethodGet, path, nil, tok)
			if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "account_blocked" {
				t.Fatalf("%s %s: %d %q, want 401 account_blocked", state, path, rec.Code, rec.Body.String())
			}
		}
	}
}

// A user Zitadel locked is listed as locked; the admin's unlock calls
// Zitadel, clears the mirror and is audited. A lockout blocks no API access.
func TestAdminUnlockUser(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	u := fs.user(plainUsers)
	u.Locked = true
	fs.users[plainUsers] = u
	dir := &fakeDir{}
	h := newWriteTestServer(fs, dir)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/users?q="+plainUsers, nil, adm)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"locked":true`) {
		t.Fatalf("list: %d %s; want the user locked", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+plainUsers+"/unlock", nil, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("unlock: %d %q", rec.Code, rec.Body.String())
	}
	if len(dir.unlocked) != 1 || dir.unlocked[0] != plainUsers {
		t.Fatalf("zitadel unlock calls = %v", dir.unlocked)
	}
	if fs.user(plainUsers).Locked {
		t.Fatal("mirror still locked")
	}
	if e := fs.lastAudit(t); e.Action != "user.unlock" || e.Target != plainUsers {
		t.Fatalf("audit = %+v", e)
	}

	dir.writeErr = zitadel.ErrNotConfigured
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+plainUsers+"/unlock", nil, adm); rec.Code == http.StatusNoContent {
		t.Fatalf("unlock with the directory failing: %d, want an error", rec.Code)
	}
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/not%20a%20sub/unlock", nil, adm); rec.Code != http.StatusBadRequest && rec.Code != http.StatusNotFound {
		t.Fatalf("unlock of an invalid sub: %d", rec.Code)
	}
}

// An account Zitadel refuses to unlock because it is deactivated or has no
// first sign-in is answered 409 user_not_locked, not as an unreachable
// Zitadel; nothing is audited and the mirror is left to the sync.
func TestAdminUnlockUserNotLocked(t *testing.T) {
	for _, tc := range []struct{ state, msg string }{
		{"inactive", "deactivated"},
		{"initial", "first sign-in"},
	} {
		fs := &fakeStore{}
		seedAdmins(fs)
		u := fs.user(plainUsers)
		u.Locked = true
		fs.users[plainUsers] = u
		dir := &fakeDir{writeErr: &zitadel.NotLockedError{State: tc.state}}
		h := newWriteTestServer(fs, dir)
		audits := len(fs.auditLog)
		rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/"+plainUsers+"/unlock", nil,
			map[string]string{"Authorization": "Bearer test-admin-token"})
		if rec.Code != http.StatusConflict || errCode(t, rec) != "user_not_locked" || !strings.Contains(rec.Body.String(), tc.msg) {
			t.Fatalf("%s: unlock = %d %q, want 409 user_not_locked naming %q", tc.state, rec.Code, rec.Body.String(), tc.msg)
		}
		if n := len(fs.auditLog); n != audits {
			t.Fatalf("%s: %d audit entries written, want none", tc.state, n-audits)
		}
		if !fs.user(plainUsers).Locked {
			t.Fatalf("%s: mirror cleared", tc.state)
		}
	}
}
