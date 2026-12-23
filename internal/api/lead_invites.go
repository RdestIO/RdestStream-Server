package api

// Team-lead new-user invites (requireUser, not requireAdmin). Unlike the
// admin create-user endpoint (users.go), leads have exactly one mode: an
// e-mail invite straight into their own team — no password mode, no mode
// field at all. Guards follow the same order as every other lead endpoint
// in lead.go/lead_streams.go: {id} shape → team exists → caller leads it.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// --- POST /api/v1/teams/{id}/invites ---

// handleLeadInviteUser creates a brand-new Zitadel account (invite mode
// only — see CreateHumanUser's `invite` argument, always true here) and
// adds it to {id} as a plain member in one request. The Zitadel account
// creation is the point of no return: once it succeeds, a failure to link
// the new user to the team (e.g. the team was deleted concurrently) must
// not be reported as a failed request — the account exists either way —
// so the response instead carries member_added=false for the caller to
// notice and retry the add separately.
func (s *server) handleLeadInviteUser(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return
	}
	if _, found, err := s.st.GetTeam(r.Context(), id); err != nil {
		s.internalError(w, "get team", err)
		return
	} else if !found {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return
	}
	if !s.requireTeamLead(w, r, id) {
		return
	}
	// After the guards above, so a non-lead still gets 403/404.
	if !s.requireEmail(w) {
		return
	}

	var req struct {
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	email := strings.TrimSpace(req.Email)
	displayName := strings.TrimSpace(req.DisplayName)
	if !emailRe.MatchString(email) {
		writeError(w, http.StatusBadRequest, "invalid_email", "email must be a valid address")
		return
	}
	if s.dirUnavailable(w) {
		return
	}
	// Every attempt that reaches the directory counts, a refused e-mail
	// (email_taken) included: that also bounds probing for accounts.
	claims := claimsFrom(r.Context())
	if s.leadInviteRL != nil && !s.leadInviteRL.allow(leadInviteKey(claims.Subject)) {
		s.logRateLimited(r, "lead_invite")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many invitations, try again later")
		return
	}

	// Leads invite by e-mail only: no password field, no mode choice.
	sub, sent, err := s.users.CreateHumanUser(r.Context(), email, displayName, "", true)
	if s.zitadelWriteError(w, err) {
		return
	}

	// Zitadel already created the account: a client disconnect from here on
	// must not cancel the bookkeeping below (context.WithoutCancel, same
	// pattern as (*server).audit and handleCreateUser).
	ctx := context.WithoutCancel(r.Context())

	// Best-effort: land the new account in the cache right away, same as the
	// admin create-user endpoint; the background sync reconciles it either
	// way. InvitedBy records the inviting lead — this is exactly what scopes
	// their user picker (GET /api/v1/users) to accounts they created.
	if err := s.st.UpsertUsers(ctx, []store.User{{
		Sub: sub, Email: email, DisplayName: displayName, Username: email, State: "active",
		InvitedBy: claims.Subject,
	}}, false); err != nil {
		s.log.Error("upsert invited user into cache", "err", err, "sub", sub)
	}
	s.userSync.Kick()

	memberAdded := true
	if err := s.st.AddTeamMember(ctx, id, sub, "member", claims.Subject); err != nil {
		memberAdded = false
		if errors.Is(err, store.ErrTeamNotFound) {
			// The team existed a moment ago (requireTeamLead just confirmed
			// it) but vanished before this write ran — e.g. a concurrent
			// admin delete. The account still exists regardless: log and
			// report it via member_added, never fail the request outright.
			s.log.Warn("lead invite: team deleted concurrently, account created without membership",
				"sub", sub, "team_id", id)
		} else {
			s.log.Error("add team member for invited user", "err", err, "sub", sub, "team_id", id)
		}
	}

	if !sent {
		s.log.Warn("invite e-mail not sent", "sub", sub)
	}
	// NEVER include the password in the audit trail (there isn't one here,
	// but keep the same shape as user.invite from handleCreateUser).
	s.audit(r, "user.invite", sub, map[string]any{"email": email, "invite_sent": sent, "team_id": id})
	if memberAdded {
		s.audit(r, "team.member.add", sub, map[string]any{"team_id": id, "role": "member"})
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"sub": sub, "email": email, "display_name": displayName,
		"invite_sent": sent, "member_added": memberAdded,
	})
}

// newLeadInviteLimiter is the per-lead invitation limit: perDay attempts in
// any 24 hours, in memory. 0 is no limit (nil).
func newLeadInviteLimiter(perDay int) *rateLimiter {
	if perDay <= 0 {
		return nil
	}
	return newRateLimiter(perDay, 24*time.Hour)
}

// leadInviteKey is the lead's bucket in the invitation limiter; the prefix
// keeps a subject from ever parsing as a client address (ipKey).
func leadInviteKey(sub string) string { return "lead:" + sub }
