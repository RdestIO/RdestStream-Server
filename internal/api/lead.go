package api

// Team-lead self-service endpoints (requireUser, not requireAdmin).
// Leadership is per-team — every handler here re-checks the caller's role in
// the specific {id} team via requireTeamLead, rather than relying on any
// route-level or global role gate. Admins are NOT leads by default: an admin
// who is not recorded as a lead of a team gets 403 here, same as any other
// authenticated user.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// requireTeamLead loads the caller's role in the team and admits only leads.
// Returns false after writing the error response.
func (s *server) requireTeamLead(w http.ResponseWriter, r *http.Request, teamID string) bool {
	claims := claimsFrom(r.Context())
	role, found, err := s.st.GetTeamMemberRole(r.Context(), teamID, claims.Subject)
	if err != nil {
		s.internalError(w, "get team member role", err)
		return false
	}
	if !found || role != "lead" {
		writeError(w, http.StatusForbidden, "not_team_lead", "only this team's lead can do that")
		return false
	}
	return true
}

// --- GET /api/v1/teams/{id} ---

func (s *server) handleLeadTeamDetail(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return
	}
	team, found, err := s.st.GetTeam(r.Context(), id)
	if err != nil {
		s.internalError(w, "get team", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return
	}
	if !s.requireTeamLead(w, r, id) {
		return
	}

	members, err := s.st.ListTeamMembersDetailed(r.Context(), id)
	if err != nil {
		s.internalError(w, "list team members", err)
		return
	}
	mOut := make([]memberDetailBody, 0, len(members))
	for _, m := range members {
		// added_by is often an admin's sub, which a lead could then add to
		// the team and so read the admin's e-mail.
		b := toMemberDetailBody(m)
		b.AddedBy = ""
		mOut = append(mOut, b)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"team":    toTeamBody(team),
		"members": mOut,
	})
}

// --- PUT /api/v1/teams/{id}/members ---

// handleLeadAddMember mirrors the admin single-add path (handleAddTeamMember)
// but with no batch mode and no force escape hatch: the role in the request
// body is ignored entirely — new members always land as 'member' — and any
// candidate the caller did not invite (the picker's scope), or that is
// deleted or unknown to the users cache, is the same 404.
func (s *server) handleLeadAddMember(w http.ResponseWriter, r *http.Request) {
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

	var req struct {
		UserSub string `json:"user_sub"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	sub := strings.TrimSpace(req.UserSub)
	if sub == "" {
		writeError(w, http.StatusBadRequest, "invalid_user_sub", "user_sub must not be empty")
		return
	}
	claims := claimsFrom(r.Context())
	u, found, err := s.st.GetUser(r.Context(), sub)
	if err != nil {
		s.internalError(w, "validate member", err)
		return
	}
	if !found || u.State == "deleted" || u.InvitedBy != claims.Subject {
		writeError(w, http.StatusNotFound, "unknown_user", "user not found in the directory cache")
		return
	}

	if err := s.st.AddTeamMember(r.Context(), id, sub, "member", claims.Subject); err != nil {
		if errors.Is(err, store.ErrTeamNotFound) {
			writeError(w, http.StatusNotFound, "team_not_found", "no such team")
			return
		}
		s.internalError(w, "add team member", err)
		return
	}
	s.audit(r, "team.member.add", sub, map[string]any{"team_id": id, "role": "member"})
	w.WriteHeader(http.StatusNoContent)
}

// --- DELETE /api/v1/teams/{id}/members/{sub} ---

// handleLeadRemoveMember: GetTeamMemberRole is required anyway for the
// cannot_remove_lead guard, so it also doubles as the "is this a member at
// all" check — a non-member target is a no-op 204 (idempotent, like the admin
// endpoint) and is deliberately NOT audited, since nothing was mutated.
func (s *server) handleLeadRemoveMember(w http.ResponseWriter, r *http.Request) {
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

	sub := chi.URLParam(r, "sub")
	role, found, err := s.st.GetTeamMemberRole(r.Context(), id, sub)
	if err != nil {
		s.internalError(w, "get team member role", err)
		return
	}
	if !found {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if role == "lead" {
		writeError(w, http.StatusForbidden, "cannot_remove_lead", "team leads cannot be removed here")
		return
	}
	if err := s.st.RemoveTeamMember(r.Context(), id, sub); err != nil {
		s.internalError(w, "remove team member", err)
		return
	}
	s.audit(r, "team.member.remove", sub, map[string]any{"team_id": id})
	w.WriteHeader(http.StatusNoContent)
}

// --- GET /api/v1/users (team-lead picker) ---

// pickerUserBody is deliberately minimal: no state/is_admin/blocked/teams/
// username/synced_at — only what a lead needs to pick someone for their team.
type pickerUserBody struct {
	Sub         string `json:"sub"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
}

// handleLeadUsersSearch gates on IsLeadOfAnyTeam (not on membership/leadership
// of any particular team, since this is a global picker used before knowing
// which team a lead is adding to — a lead of team A may still add someone to
// team A only, but the picker itself is not team-scoped).
//
// Scoped to InvitedBy = the caller: a lead sees only accounts they personally
// created through the panel (admin create/invite or their own team invite) —
// never the whole directory. Legacy/synced-only accounts (empty invited_by)
// and accounts invited by a different lead never appear here.
func (s *server) handleLeadUsersSearch(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	isLead, err := s.st.IsLeadOfAnyTeam(r.Context(), claims.Subject)
	if err != nil {
		s.internalError(w, "check team lead", err)
		return
	}
	if !isLead {
		writeError(w, http.StatusForbidden, "not_team_lead", "only team leads can search users")
		return
	}

	limit := max(1, min(intQueryParam(r, "limit", 20), 50))
	users, _, err := s.st.SearchUsers(r.Context(), store.UserQuery{
		Q:         strings.TrimSpace(r.URL.Query().Get("q")),
		State:     "active",
		InvitedBy: claims.Subject,
		Limit:     limit,
	})
	if err != nil {
		s.internalError(w, "search users", err)
		return
	}
	out := make([]pickerUserBody, 0, len(users))
	for _, u := range users {
		out = append(out, pickerUserBody{Sub: u.Sub, DisplayName: u.DisplayName, Email: u.Email})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}
