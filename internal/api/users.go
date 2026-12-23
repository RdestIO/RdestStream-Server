package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

var emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

// subRe validates the {sub} path param of every account lifecycle/role
// endpoint. Zitadel subs are numeric. This is not merely a format nicety:
// chi routes on r.URL.RawPath (falling back to Path) and hands back
// chi.URLParam(r, "sub") WITHOUT percent-decoding it — so an unvalidated sub
// lets a caller smuggle a percent-encoded string past both guards below
// (guardTarget's self-check and the GetUser/CountActiveAdmins last-admin
// lookup all compare/look up the raw, still-escaped string, which never
// equals — or is found under — the real decoded sub) while the Zitadel
// client still concatenates that raw string into the outbound request path,
// where the *Zitadel* server decodes it and acts on the real target. Only
// digits reach guardTarget or the Zitadel client; anything else answers 404
// before either.
var subRe = regexp.MustCompile(`^[0-9]{1,64}$`)

// validSub validates and returns the {sub} path param, writing 404
// user_not_found (same as an unknown user) when it is not a bare numeric
// Zitadel sub — see subRe.
func validSub(w http.ResponseWriter, r *http.Request) (string, bool) {
	sub := chi.URLParam(r, "sub")
	if !subRe.MatchString(sub) {
		writeError(w, http.StatusNotFound, "user_not_found", "no such user")
		return "", false
	}
	return sub, true
}

// zitadelWriteError maps client write errors onto API responses. Returns
// true when it wrote a response.
func (s *server) zitadelWriteError(w http.ResponseWriter, err error) bool {
	if err == nil {
		return false
	}
	var pe *zitadel.PolicyError
	var nle *zitadel.NotLockedError
	switch {
	case errors.Is(err, zitadel.ErrNotConfigured) || errors.Is(err, zitadel.ErrWriteForbidden) ||
		errors.Is(err, zitadel.ErrProjectNotConfigured):
		writeError(w, http.StatusServiceUnavailable, "zitadel_write_unavailable",
			"account operations unavailable: the service-user PAT lacks write access or ZITADEL_PROJECT_ID is unset (see docs/zitadel.md)")
	case errors.Is(err, zitadel.ErrEmailTaken):
		writeError(w, http.StatusConflict, "email_taken", "a user with this e-mail already exists")
	case errors.Is(err, zitadel.ErrUserNotFound):
		writeError(w, http.StatusNotFound, "user_not_found", "no such user in Zitadel")
	case errors.As(err, &pe):
		writeError(w, http.StatusBadRequest, "password_policy", pe.Msg)
	case errors.As(err, &nle):
		msg := "the account is not locked: it is deactivated"
		if nle.State == "initial" {
			msg = "the account is not locked: it has not completed its first sign-in"
		}
		writeError(w, http.StatusConflict, "user_not_locked", msg)
	default:
		s.log.Error("zitadel write", "err", err)
		writeError(w, http.StatusBadGateway, "zitadel_unavailable", "could not reach Zitadel; see server logs")
	}
	return true
}

// guardTarget enforces the self and last-admin rules for destructive ops.
func (s *server) guardTarget(w http.ResponseWriter, r *http.Request, sub string) bool {
	claims := claimsFrom(r.Context())
	if sub == claims.Subject {
		writeError(w, http.StatusBadRequest, "cannot_target_self", "you cannot perform this operation on your own account")
		return false
	}
	u, found, err := s.st.GetUser(r.Context(), sub)
	if err != nil {
		s.internalError(w, "get user", err)
		return false
	}
	if found && u.IsAdmin && u.State == "active" && !u.Blocked {
		n, err := s.st.CountActiveAdmins(r.Context())
		if err != nil {
			s.internalError(w, "count active admins", err)
			return false
		}
		if n <= 1 {
			writeError(w, http.StatusConflict, "last_admin", "cannot disable the last active admin")
			return false
		}
	}
	return true
}

// dirUnavailable answers 503 zitadel_write_unavailable when the Zitadel
// directory client is not configured (nil UsersDirectory, i.e. no
// ZITADEL_PAT). Returns true when it wrote a response.
func (s *server) dirUnavailable(w http.ResponseWriter) bool {
	if s.users != nil {
		return false
	}
	writeError(w, http.StatusServiceUnavailable, "zitadel_write_unavailable",
		"account operations unavailable: ZITADEL_PAT is not configured (see docs/zitadel.md)")
	return true
}

// requireEmail answers 503 email_unavailable when Zitadel sends no mail
// (EmailEnabled false: EMAIL_ENABLED=false, or SMTP_HOST unset). It guards
// the calls whose flow is an e-mail Zitadel sends: the invitation of a new
// account by an admin or a team lead. Without mail Zitadel accepts those
// calls and the mail is silently never sent. Organization invite links are
// not guarded: the server sends nothing, and the verification code Zitadel
// is asked to mail at registration is needed only when its login asks for
// it. Returns false when it wrote a response.
func (s *server) requireEmail(w http.ResponseWriter) bool {
	if s.cfg.EmailEnabled {
		return true
	}
	writeError(w, http.StatusServiceUnavailable, "email_unavailable", "e-mail is not configured on this server")
	return false
}

// --- POST /api/v1/admin/users ---

type createUserReq struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Mode        string `json:"mode"` // "invite" | "password"
	Password    string `json:"password"`
}

func (s *server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req createUserReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	// Invite mode depends on Zitadel's invite e-mail; the mode is known only
	// after decoding.
	if req.Mode == "invite" && !s.requireEmail(w) {
		return
	}
	req.Email = strings.TrimSpace(req.Email)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	if !emailRe.MatchString(req.Email) {
		writeError(w, http.StatusBadRequest, "invalid_email", "email must be a valid address")
		return
	}
	switch req.Mode {
	case "invite":
		if req.Password != "" {
			writeError(w, http.StatusBadRequest, "invalid_password", "password must be empty in invite mode")
			return
		}
	case "password":
		if len(req.Password) < 8 {
			writeError(w, http.StatusBadRequest, "invalid_password", "password is required and must be at least 8 characters")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "invalid_mode", `mode must be "invite" or "password"`)
		return
	}
	if s.dirUnavailable(w) {
		return
	}

	sub, sent, err := s.users.CreateHumanUser(r.Context(), req.Email, req.DisplayName, req.Password, req.Mode == "invite")
	if s.zitadelWriteError(w, err) {
		return
	}

	// Zitadel already created the account: a client disconnect from here on
	// must not cancel the bookkeeping below (context.WithoutCancel, same
	// pattern as (*server).audit) — otherwise the new account would exist in
	// Zitadel but never land in the local cache until the next background sync.
	ctx := context.WithoutCancel(r.Context())

	// Best-effort: land the new account in the cache right away so it shows
	// up immediately; the background sync will reconcile/correct it anyway.
	// InvitedBy records the creating admin, same as the lead-invite path.
	claims := claimsFrom(r.Context())
	if err := s.st.UpsertUsers(ctx, []store.User{{
		Sub: sub, Email: req.Email, DisplayName: req.DisplayName, Username: req.Email, State: "active",
		InvitedBy: claims.Subject,
	}}, false); err != nil {
		s.log.Error("upsert created user into cache", "err", err, "sub", sub)
	}
	s.userSync.Kick()

	action := "user.create"
	if req.Mode == "invite" {
		action = "user.invite"
		if !sent {
			s.log.Warn("invite e-mail not sent", "sub", sub)
		}
	}
	// NEVER include the password in the audit trail.
	s.audit(r, action, sub, map[string]any{"email": req.Email, "invite_sent": sent})

	writeJSON(w, http.StatusCreated, map[string]any{
		"sub": sub, "email": req.Email, "display_name": req.DisplayName, "invite_sent": sent,
	})
}

// --- POST /api/v1/admin/users/{sub}/deactivate ---

func (s *server) handleDeactivateUser(w http.ResponseWriter, r *http.Request) {
	sub, ok := validSub(w, r)
	if !ok {
		return
	}
	if !s.guardTarget(w, r, sub) {
		return
	}
	if s.dirUnavailable(w) {
		return
	}
	if s.zitadelWriteError(w, s.users.DeactivateUser(r.Context(), sub)) {
		return
	}
	// Zitadel already deactivated the account at this point: the mirror
	// update and denylist refresh below are best-effort (logged on failure,
	// never turned into a 500) — the background sync and periodic denylist
	// refresh will catch up either way. They run on an uncancellable context
	// (context.WithoutCancel, same pattern as (*server).audit): a client
	// disconnect right after the Zitadel call must not skip setting
	// `blocked` — the denylist would then never recover, since nothing else
	// ever retries this write.
	ctx := context.WithoutCancel(r.Context())
	if _, err := s.st.SetUserState(ctx, sub, "inactive"); err != nil {
		s.log.Error("set user state", "err", err, "sub", sub)
	}
	if _, err := s.st.SetUserBlocked(ctx, sub, true); err != nil {
		s.log.Error("set user blocked", "err", err, "sub", sub)
	}
	if err := s.deny.Refresh(ctx); err != nil {
		s.log.Warn("denylist refresh failed", "err", err)
	}
	s.audit(r, "user.deactivate", sub, map[string]any{})
	w.WriteHeader(http.StatusNoContent)
}

// --- POST /api/v1/admin/users/{sub}/reactivate ---

// handleReactivateUser has no guardTarget: reactivating an account is always
// safe (it only restores access, never removes the last admin or self-locks
// the caller).
func (s *server) handleReactivateUser(w http.ResponseWriter, r *http.Request) {
	sub, ok := validSub(w, r)
	if !ok {
		return
	}
	if s.dirUnavailable(w) {
		return
	}
	if s.zitadelWriteError(w, s.users.ReactivateUser(r.Context(), sub)) {
		return
	}
	// Uncancellable context for the same reason as handleDeactivateUser.
	ctx := context.WithoutCancel(r.Context())
	if _, err := s.st.SetUserState(ctx, sub, "active"); err != nil {
		s.log.Error("set user state", "err", err, "sub", sub)
	}
	if _, err := s.st.SetUserBlocked(ctx, sub, false); err != nil {
		s.log.Error("set user blocked", "err", err, "sub", sub)
	}
	if err := s.deny.Refresh(ctx); err != nil {
		s.log.Warn("denylist refresh failed", "err", err)
	}
	s.audit(r, "user.reactivate", sub, map[string]any{})
	w.WriteHeader(http.StatusNoContent)
}

// --- POST /api/v1/admin/users/{sub}/unlock ---

// handleUnlockUser lifts Zitadel's lockout (too many wrong passwords or
// one-time codes). No guardTarget: it only restores the ability to sign in.
func (s *server) handleUnlockUser(w http.ResponseWriter, r *http.Request) {
	sub, ok := validSub(w, r)
	if !ok {
		return
	}
	if s.dirUnavailable(w) {
		return
	}
	if s.zitadelWriteError(w, s.users.UnlockUser(r.Context(), sub)) {
		return
	}
	// Uncancellable context for the same reason as handleDeactivateUser.
	ctx := context.WithoutCancel(r.Context())
	if _, err := s.st.SetUserUnlocked(ctx, sub); err != nil {
		s.log.Error("set user unlocked", "err", err, "sub", sub)
	}
	s.audit(r, "user.unlock", sub, map[string]any{})
	w.WriteHeader(http.StatusNoContent)
}

// --- DELETE /api/v1/admin/users/{sub} ---

func (s *server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	sub, ok := validSub(w, r)
	if !ok {
		return
	}
	if !s.guardTarget(w, r, sub) {
		return
	}
	if s.dirUnavailable(w) {
		return
	}
	email := ""
	cached, cachedFound, err := s.st.GetUser(r.Context(), sub)
	if err != nil {
		s.log.Error("get user before delete", "err", err, "sub", sub)
	} else if cachedFound {
		email = cached.Email
	}
	// Ghost tolerance: a user can already be gone from Zitadel while local
	// rows (cache row, memberships, views) still linger — either because our
	// cache already recorded the deletion (e.g. a previous delete call's
	// Zitadel leg succeeded but the process died before local cleanup ran) or
	// because the account was removed straight from the Zitadel console. In
	// both cases the account is gone upstream either way, so refusing the
	// local cleanup with a 404 would leave the remains permanently stuck —
	// only an unreachable/forbidden Zitadel (a real error) should still block
	// this endpoint.
	zitadelMissing := false
	if cachedFound && cached.State == "deleted" {
		// Already marked gone upstream by an earlier call — skip the Zitadel
		// call entirely and go straight to local cleanup.
		zitadelMissing = true
	} else if err := s.users.DeleteUser(r.Context(), sub); err != nil {
		if errors.Is(err, zitadel.ErrUserNotFound) {
			s.log.Warn("delete user: already gone from zitadel, proceeding with local cleanup", "sub", sub)
			zitadelMissing = true
		} else if s.zitadelWriteError(w, err) {
			return
		}
	}
	// Uncancellable context for the same reason as handleDeactivateUser —
	// here it also protects the membership/view cleanup, not just `blocked`.
	ctx := context.WithoutCancel(r.Context())
	if _, err := s.st.SetUserState(ctx, sub, "deleted"); err != nil {
		s.log.Error("set user state", "err", err, "sub", sub)
	}
	if _, err := s.st.SetUserBlocked(ctx, sub, true); err != nil {
		s.log.Error("set user blocked", "err", err, "sub", sub)
	}
	memberships, err := s.st.RemoveUserMemberships(ctx, sub)
	if err != nil {
		s.log.Error("remove user memberships", "err", err, "sub", sub)
	}
	views, err := s.st.DeleteViewsByOwner(ctx, sub)
	if err != nil {
		s.log.Error("delete views by owner", "err", err, "sub", sub)
	}
	if err := s.deny.Refresh(ctx); err != nil {
		s.log.Warn("denylist refresh failed", "err", err)
	}
	s.audit(r, "user.delete", sub, map[string]any{
		"email": email, "memberships_removed": memberships, "views_removed": views,
		"zitadel_missing": zitadelMissing,
	})
	w.WriteHeader(http.StatusNoContent)
}

// --- POST /api/v1/admin/users/{sub}/purge ---

// handlePurgeUser removes a deleted-user tombstone row from the local users
// cache. This is NOT an account deletion — the account is already gone
// (Zitadel side already handled by DELETE .../users/{sub}, or the row was
// already a ghost) — it just clears the cache row plus any remaining
// memberships/views so the tombstone stops cluttering the users list. No
// Zitadel calls are made at all: there is nothing left upstream to touch.
// PurgeUser records the sub in revoked_subjects in the same statement, so a
// token issued before the deletion stays refused (resolveAccess, the
// denylist) for store.RevokedSubjectHold.
func (s *server) handlePurgeUser(w http.ResponseWriter, r *http.Request) {
	sub, ok := validSub(w, r)
	if !ok {
		return
	}

	// PurgeUser's atomic `DELETE ... WHERE state = 'deleted'` predicate is
	// the single source of truth for whether this row is actually a
	// purgeable tombstone — unlike a GetUser-then-act sequence, it cannot
	// race a concurrent directory sync that flips the row back to 'active'
	// between a separate check and a separate delete (UpsertUsers resurrects
	// a 'deleted' row the moment the account reappears in a Zitadel
	// listing). Nothing below — cleanup or audit — runs unless this call
	// actually removed a 'deleted' row.
	purged, found, err := s.st.PurgeUser(r.Context(), sub)
	if err != nil {
		s.internalError(w, "purge user", err)
		return
	}
	if !found {
		// Disambiguate why the atomic delete matched nothing: the sub is
		// still around but isn't (or no longer is) a tombstone, vs. it never
		// existed / already got purged by someone else. Either way, no
		// cleanup and no audit — the delete itself is what would have made
		// this operation real, and it didn't happen.
		_, cachedFound, err := s.st.GetUser(r.Context(), sub)
		if err != nil {
			s.internalError(w, "get user after failed purge", err)
			return
		}
		if !cachedFound {
			writeError(w, http.StatusNotFound, "user_not_found", "no such user")
			return
		}
		writeError(w, http.StatusConflict, "not_deleted", "only accounts in state 'deleted' can be removed from the list")
		return
	}

	// The row is already gone at this point (PurgeUser succeeded), so this
	// cleanup runs on an uncancellable context — same pattern as
	// handleDeleteUser: a client disconnect right here must not skip it.
	// A crash between PurgeUser and this cleanup is a narrow, accepted
	// window: any orphaned team_members/views rows left behind just surface
	// as unknown entries in the team/views UI, which an
	// admin can still remove there — nothing security-sensitive lingers,
	// since the account itself no longer exists in Zitadel either way.
	ctx := context.WithoutCancel(r.Context())
	memberships, err := s.st.RemoveUserMemberships(ctx, sub)
	if err != nil {
		s.log.Error("remove user memberships", "err", err, "sub", sub)
	}
	views, err := s.st.DeleteViewsByOwner(ctx, sub)
	if err != nil {
		s.log.Error("delete views by owner", "err", err, "sub", sub)
	}
	// No deny.Refresh here: the denylist keeps the sub (ListBlockedSubs
	// includes revoked_subjects), and resolveAccess refuses a caller without
	// a row whose sub is revoked, whatever the denylist holds.
	s.audit(r, "user.purge", sub, map[string]any{
		"email": purged.Email, "display_name": purged.DisplayName,
		"memberships_removed": memberships, "views_removed": views,
	})
	w.WriteHeader(http.StatusNoContent)
}

// --- POST /api/v1/admin/users/{sub}/admin ---

func (s *server) handleGrantAdmin(w http.ResponseWriter, r *http.Request) {
	sub, ok := validSub(w, r)
	if !ok {
		return
	}
	if s.dirUnavailable(w) {
		return
	}
	if s.zitadelWriteError(w, s.users.GrantAdmin(r.Context(), sub)) {
		return
	}
	// Uncancellable context for the same reason as handleDeactivateUser.
	ctx := context.WithoutCancel(r.Context())
	if _, err := s.st.SetUserAdminFlag(ctx, sub, true); err != nil {
		s.log.Error("set user admin flag", "err", err, "sub", sub)
	}
	s.audit(r, "user.admin_grant", sub, map[string]any{})
	w.WriteHeader(http.StatusNoContent)
}

// --- DELETE /api/v1/admin/users/{sub}/admin ---

func (s *server) handleRevokeAdmin(w http.ResponseWriter, r *http.Request) {
	sub, ok := validSub(w, r)
	if !ok {
		return
	}
	if !s.guardTarget(w, r, sub) {
		return
	}
	if s.dirUnavailable(w) {
		return
	}
	if s.zitadelWriteError(w, s.users.RevokeAdmin(r.Context(), sub)) {
		return
	}
	// Uncancellable context for the same reason as handleDeactivateUser.
	ctx := context.WithoutCancel(r.Context())
	if _, err := s.st.SetUserAdminFlag(ctx, sub, false); err != nil {
		s.log.Error("set user admin flag", "err", err, "sub", sub)
	}
	s.audit(r, "user.admin_revoke", sub, map[string]any{})
	w.WriteHeader(http.StatusNoContent)
}
