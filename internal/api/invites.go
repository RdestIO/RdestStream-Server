package api

// Organization invites (docs/api.md "Organization invites"): an admin issues
// a single-use link (24 h); its holder registers an account with their own
// password and a brand-new team they lead. Admin handlers live under
// requireAdmin; the two public handlers take no auth and are rate limited.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

const (
	orgInviteTTL      = 24 * time.Hour
	orgInviteListMax  = 100
	inviteNoteMax     = 120
	inviteNameMax     = 80 // display_name and team_name
	invitePasswordMin = 8

	// inviteEmailTakenMax bounds the email_taken answers of one invite, so
	// its holder cannot test addresses for existing accounts beyond that.
	inviteEmailTakenMax = 5

	// inviteReleaseTimeout bounds giving an attempt slot back.
	inviteReleaseTimeout = 5 * time.Second
)

// inviteRedeemTimeout bounds the redeem (the Zitadel registration and the
// transaction around it); a variable so tests can shorten it.
var inviteRedeemTimeout = 15 * time.Second

// inviteTokenRe matches newInviteToken's output (32 bytes, base64url, no
// padding); anything else is answered 404 before touching the DB.
var inviteTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func newInviteToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

type inviteTeamRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// inviteBody is the admin-facing invite object. token is present only while
// the invite is pending (the link can still be copied); used_at/team are
// null until redeemed (team is null again once that team is deleted).
type inviteBody struct {
	ID            string         `json:"id"`
	Note          string         `json:"note"`
	Status        string         `json:"status"`
	Token         string         `json:"token,omitempty"`
	CreatedBy     string         `json:"created_by"`
	CreatedByName string         `json:"created_by_name"`
	CreatedAt     string         `json:"created_at"`
	ExpiresAt     string         `json:"expires_at"`
	UsedAt        *string        `json:"used_at"`
	UsedBySub     string         `json:"used_by_sub"`
	Team          *inviteTeamRef `json:"team"`
}

func toInviteBody(i store.OrgInvite) inviteBody {
	b := inviteBody{
		ID: i.ID, Note: i.Note, Status: i.Status,
		CreatedBy: i.CreatedBy, CreatedByName: i.CreatedByName,
		CreatedAt: i.CreatedAt.UTC().Format(time.RFC3339),
		ExpiresAt: i.ExpiresAt.UTC().Format(time.RFC3339),
		UsedBySub: i.UsedBySub,
	}
	if i.Status == "pending" {
		b.Token = i.Token
	}
	if i.UsedAt != nil {
		s := i.UsedAt.UTC().Format(time.RFC3339)
		b.UsedAt = &s
	}
	if i.TeamID != "" {
		b.Team = &inviteTeamRef{ID: i.TeamID, Name: i.TeamName}
	}
	return b
}

// writeInviteStatusError answers for a non-pending invite: 410 with the
// specific reason (the token itself is unguessable, so revealing the state
// to its holder is fine), 404 for anything unknown.
func writeInviteStatusError(w http.ResponseWriter, status string) {
	switch status {
	case "expired":
		writeError(w, http.StatusGone, "invite_expired", "this invite link has expired")
	case "used":
		writeError(w, http.StatusGone, "invite_used", "this invite link has already been used")
	case "revoked":
		writeError(w, http.StatusGone, "invite_revoked", "this invite link was revoked")
	default:
		writeError(w, http.StatusNotFound, "invite_not_found", "no such invite")
	}
}

// inviteErrStatus maps the store's invite sentinels back to a status name
// for writeInviteStatusError; ok=false for any other error.
func inviteErrStatus(err error) (string, bool) {
	switch {
	case errors.Is(err, store.ErrInviteNotFound):
		return "", true
	case errors.Is(err, store.ErrInviteExpired):
		return "expired", true
	case errors.Is(err, store.ErrInviteUsed):
		return "used", true
	case errors.Is(err, store.ErrInviteRevoked):
		return "revoked", true
	}
	return "", false
}

// --- POST /api/v1/admin/invites ---

func (s *server) handleCreateInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Note string `json:"note"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
			return
		}
	}
	note := strings.TrimSpace(req.Note)
	if utf8.RuneCountInString(note) > inviteNoteMax {
		writeError(w, http.StatusBadRequest, "invalid_note", "note must be at most 120 characters")
		return
	}
	token, err := newInviteToken()
	if err != nil {
		s.internalError(w, "generate invite token", err)
		return
	}
	inv, err := s.st.CreateOrgInvite(r.Context(), token, note, claimsFrom(r.Context()).Subject, time.Now().Add(orgInviteTTL))
	if err != nil {
		s.internalError(w, "create org invite", err)
		return
	}
	body := toInviteBody(inv)
	s.audit(r, "invite.create", inv.ID, map[string]any{"note": note, "expires_at": body.ExpiresAt})
	writeJSON(w, http.StatusCreated, body)
}

// --- GET /api/v1/admin/invites ---

func (s *server) handleListInvites(w http.ResponseWriter, r *http.Request) {
	invites, err := s.st.ListOrgInvites(r.Context(), orgInviteListMax)
	if err != nil {
		s.internalError(w, "list org invites", err)
		return
	}
	out := make([]inviteBody, 0, len(invites))
	for _, i := range invites {
		out = append(out, toInviteBody(i))
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": out})
}

// --- DELETE /api/v1/admin/invites/{id} ---

func (s *server) handleRevokeInvite(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "invite_not_found", "no such invite")
		return
	}
	inv, err := s.st.RevokeOrgInvite(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrInviteNotFound):
			writeError(w, http.StatusNotFound, "invite_not_found", "no such invite")
		case errors.Is(err, store.ErrInviteUsed), errors.Is(err, store.ErrInviteRevoked), errors.Is(err, store.ErrInviteExpired):
			writeError(w, http.StatusConflict, "invite_not_pending", "only pending invites can be revoked")
		default:
			s.internalError(w, "revoke org invite", err)
		}
		return
	}
	s.audit(r, "invite.revoke", inv.ID, map[string]any{})
	writeJSON(w, http.StatusOK, toInviteBody(inv))
}

// loadPendingInvite resolves {token} to a pending invite, answering 404 for
// a malformed/unknown token and 410 for an expired/used/revoked one. ok=false
// means the response has already been written.
func (s *server) loadPendingInvite(w http.ResponseWriter, r *http.Request, token string) (store.OrgInvite, bool) {
	if !inviteTokenRe.MatchString(token) {
		writeInviteStatusError(w, "")
		return store.OrgInvite{}, false
	}
	inv, err := s.st.GetOrgInviteByToken(r.Context(), token)
	if err != nil {
		if errors.Is(err, store.ErrInviteNotFound) {
			writeInviteStatusError(w, "")
			return store.OrgInvite{}, false
		}
		s.internalError(w, "get org invite", err)
		return store.OrgInvite{}, false
	}
	if inv.Status != "pending" {
		writeInviteStatusError(w, inv.Status)
		return store.OrgInvite{}, false
	}
	return inv, true
}

// --- GET /api/v1/public/invites/{token} (public, no auth) ---

// handlePublicInviteDetail tells the registration page whether the link is
// still usable. Only expires_at is exposed — the admin's note is internal.
func (s *server) handlePublicInviteDetail(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.loadPendingInvite(w, r, chi.URLParam(r, "token"))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"expires_at": inv.ExpiresAt.UTC().Format(time.RFC3339)})
}

// --- POST /api/v1/public/invites/{token}/register (public, no auth) ---

type inviteRegisterReq struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
	TeamName    string `json:"team_name"`
	TeamColor   string `json:"team_color"`
}

// handlePublicInviteRegister redeems the invite: validates the form, then
// lets the store run the atomic redeem with Zitadel account creation as the
// in-transaction callback (see store.RedeemOrgInvite for the ordering and
// rollback guarantees). Audit/caching happen only after the commit.
func (s *server) handlePublicInviteRegister(w http.ResponseWriter, r *http.Request) {
	if !s.pubInviteRL.allow(clientIP(r)) {
		s.logRateLimited(r, "public_invite")
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
		return
	}
	token := chi.URLParam(r, "token")
	if !inviteTokenRe.MatchString(token) {
		writeInviteStatusError(w, "")
		return
	}
	var req inviteRegisterReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}

	// Cheap pre-check so a dead link answers before any validation noise;
	// RedeemOrgInvite re-checks under a row lock.
	inv, ok := s.loadPendingInvite(w, r, token)
	if !ok {
		return
	}

	email := strings.TrimSpace(req.Email)
	displayName := strings.TrimSpace(req.DisplayName)
	teamName := strings.TrimSpace(req.TeamName)
	color := strings.ToLower(strings.TrimSpace(req.TeamColor))
	switch {
	case !emailRe.MatchString(email):
		writeError(w, http.StatusBadRequest, "invalid_email", "email must be a valid address")
		return
	case displayName == "" || utf8.RuneCountInString(displayName) > inviteNameMax:
		writeError(w, http.StatusBadRequest, "invalid_display_name", "display_name must be 1-80 characters")
		return
	case len(req.Password) < invitePasswordMin:
		writeError(w, http.StatusBadRequest, "invalid_password", "password must be at least 8 characters")
		return
	case teamName == "" || utf8.RuneCountInString(teamName) > inviteNameMax:
		writeError(w, http.StatusBadRequest, "invalid_team_name", "team_name must be 1-80 characters")
		return
	case !teamColorRe.MatchString(color):
		writeError(w, http.StatusBadRequest, "invalid_team_color", "team_color must be '#rrggbb'")
		return
	}
	if s.dirUnavailable(w) {
		return
	}

	inviteID := inv.ID // RedeemOrgInvite returns a zero OrgInvite on error
	// One slot per attempt, kept only when Zitadel answers email_taken: at
	// most inviteEmailTakenMax such answers per invite, whatever the number
	// of client addresses or parallel requests.
	reserved, err := s.st.ReserveInviteAttempt(r.Context(), inviteID, inviteEmailTakenMax)
	if err != nil {
		s.internalError(w, "reserve invite attempt", err)
		return
	}
	if !reserved {
		writeError(w, http.StatusTooManyRequests, "email_attempts_exhausted",
			"this invite has had too many attempts with e-mail addresses that already have an account")
		return
	}

	// The Zitadel account creation inside the redeem is the point of no
	// return: once Zitadel may have created the account, the team and the
	// membership must land too. So the client's connection must not decide
	// the outcome — a closed tab or dropped phone link would otherwise cancel
	// the in-flight call (account created, tx rolled back, 409 email_taken
	// on every retry) or the commit (orphan account). Detach from the
	// request's cancellation but stay bounded.
	redeemCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), inviteRedeemTimeout)
	defer cancel()
	inv, team, err := s.st.RedeemOrgInvite(redeemCtx, token, teamName, color,
		func(ctx context.Context) (string, error) {
			return s.users.RegisterHumanUser(ctx, email, displayName, req.Password)
		})
	if err != nil && !(errors.Is(err, store.ErrRegister) && errors.Is(err, zitadel.ErrEmailTaken)) {
		// Its own context: redeemCtx may be the one that ran out.
		releaseCtx, cancelRelease := context.WithTimeout(context.WithoutCancel(r.Context()), inviteReleaseTimeout)
		if rerr := s.st.ReleaseInviteAttempt(releaseCtx, inviteID); rerr != nil {
			s.log.Warn("invite: attempt slot not released", "invite", inviteID, "err", rerr)
		}
		cancelRelease()
	}
	if err != nil {
		var oe *store.OrphanAccountError
		switch {
		case errors.As(err, &oe):
			// The Zitadel account exists but has no team/membership: loud log
			// with the sub so an operator can attach it by hand.
			s.log.Error("orphan zitadel account: invite redeem failed after account creation",
				"sub", oe.Sub, "email", email, "invite", inviteID, "err", err)
			s.internalError(w, "redeem org invite", err)
		case errors.Is(err, store.ErrConflict):
			writeError(w, http.StatusConflict, "team_name_taken", "a team with this name already exists")
		case errors.Is(err, store.ErrRegister):
			s.zitadelWriteError(w, err) // 409 email_taken / 400 password_policy / 503 / 502
		default:
			if status, ok := inviteErrStatus(err); ok {
				writeInviteStatusError(w, status) // lost a race with revoke/use/expiry
				return
			}
			s.internalError(w, "redeem org invite", err)
		}
		return
	}

	// Committed. Nothing below may be cancelled by a client disconnect.
	ctx := context.WithoutCancel(r.Context())
	sub := inv.UsedBySub
	if err := s.st.UpsertUsers(ctx, []store.User{{
		Sub: sub, Email: email, DisplayName: displayName, Username: email, State: "active", InvitedBy: inv.CreatedBy,
	}}, false); err != nil {
		s.log.Warn("invite: users cache upsert failed (sync will reconcile)", "sub", sub, "err", err)
	}
	s.userSync.Kick()
	s.auditAs(ctx, sub, "invite.redeem", inv.ID, map[string]any{"email": email, "team_id": team.ID, "team_name": team.Name})
	s.auditAs(ctx, sub, "team.create", team.ID, map[string]any{"name": team.Name, "invite_id": inv.ID})
	writeJSON(w, http.StatusCreated, map[string]string{
		"email": email, "display_name": displayName, "team_id": team.ID, "team_name": team.Name,
	})
}
