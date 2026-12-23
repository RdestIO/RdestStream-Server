package api

import (
	"context"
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

// teamRefBody is the `team` object attached to stream responses.
type teamRefBody struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"` // '#rrggbb' or '' (no color)
}

func teamRef(t *store.TeamRef) *teamRefBody {
	if t == nil {
		return nil
	}
	return &teamRefBody{ID: t.ID, Name: t.Name, Color: t.Color}
}

// teamBody is the full team object of the admin endpoints.
type teamBody struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Color     string `json:"color"` // '#rrggbb' or '' (no color)
	CreatedAt string `json:"created_at"`
}

func toTeamBody(t store.Team) teamBody {
	return teamBody{ID: t.ID, Name: t.Name, Color: t.Color, CreatedAt: t.CreatedAt.UTC().Format(time.RFC3339)}
}

// memberDetailBody is the enriched team-member shape shared by the admin team
// detail endpoint and the team-lead self-service endpoints.
type memberDetailBody struct {
	UserSub     string `json:"user_sub"`
	DisplayName string `json:"display_name,omitempty"`
	Email       string `json:"email,omitempty"`
	Role        string `json:"role"`
	AddedAt     string `json:"added_at"`
	AddedBy     string `json:"added_by,omitempty"`
	State       string `json:"state,omitempty"`
}

func toMemberDetailBody(m store.TeamMemberDetail) memberDetailBody {
	return memberDetailBody{
		UserSub: m.UserSub, DisplayName: m.DisplayName, Email: m.Email,
		Role: m.Role, AddedAt: m.AddedAt.UTC().Format(time.RFC3339), AddedBy: m.AddedBy, State: m.State,
	}
}

// --- GET /api/v1/me ---

func (s *server) handleMe(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	teams, err := s.st.ListTeamsForUser(r.Context(), claims.Subject)
	if err != nil {
		s.internalError(w, "list teams for user", err)
		return
	}
	out := make([]map[string]any, 0, len(teams))
	for _, t := range teams {
		out = append(out, map[string]any{"id": t.ID, "name": t.Name, "color": t.Color, "role": t.Role})
	}
	// What the caller's public view links go by: the users cache, not the
	// token (publicViewOwnerAdmin).
	linkAdmin, err := s.publicViewOwnerAdmin(r.Context(), claims.Subject)
	if err != nil {
		s.internalError(w, "public link admin", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sub":               claims.Subject,
		"is_admin":          claims.IsAdmin(),
		"public_link_admin": linkAdmin,
		"teams":             out,
	})
}

// --- GET /api/v1/admin/users ---

type userTeamBody struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
	Role  string `json:"role"`
}

type adminUserBody struct {
	Sub         string         `json:"sub"`
	Email       string         `json:"email"`
	DisplayName string         `json:"display_name"`
	Username    string         `json:"username"`
	State       string         `json:"state"`
	Locked      bool           `json:"locked"`
	IsAdmin     bool           `json:"is_admin"`
	Blocked     bool           `json:"blocked"`
	Teams       []userTeamBody `json:"teams"`
	SyncedAt    *string        `json:"synced_at"`
}

// handleAdminUsers serves the users page from the local cache (searchable,
// paginated) and opportunistically kicks a background directory refresh.
func (s *server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	q := store.UserQuery{
		Q:      strings.TrimSpace(r.URL.Query().Get("q")),
		State:  r.URL.Query().Get("state"),
		NoTeam: r.URL.Query().Get("no_team") == "true",
		Limit:  intQueryParam(r, "limit", 50),
		Offset: intQueryParam(r, "offset", 0),
	}
	switch q.State {
	case "", "active", "inactive", "deleted":
	default:
		writeError(w, http.StatusBadRequest, "invalid_state", "state must be active, inactive or deleted")
		return
	}
	q.Limit = max(1, min(q.Limit, 200))
	q.Offset = max(0, q.Offset)

	users, total, err := s.st.SearchUsers(r.Context(), q)
	if err != nil {
		s.internalError(w, "search users", err)
		return
	}
	s.userSync.KickIfStale(60 * time.Second)

	out := make([]adminUserBody, 0, len(users))
	for _, u := range users {
		b := adminUserBody{
			Sub: u.Sub, Email: u.Email, DisplayName: u.DisplayName, Username: u.Username,
			State: u.State, Locked: u.Locked, IsAdmin: u.IsAdmin, Blocked: u.Blocked, Teams: []userTeamBody{},
		}
		if u.SyncedAt != nil {
			ts := u.SyncedAt.UTC().Format(time.RFC3339)
			b.SyncedAt = &ts
		}
		for _, tr := range u.Teams {
			b.Teams = append(b.Teams, userTeamBody{ID: tr.ID, Name: tr.Name, Color: tr.Color, Role: tr.Role})
		}
		out = append(out, b)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"users":     out,
		"total":     total,
		"directory": s.userSync.statusBody(),
	})
}

// --- POST /api/v1/admin/users/sync ---

func (s *server) handleUsersSync(w http.ResponseWriter, r *http.Request) {
	counts, err := s.userSync.SyncOnce(r.Context())
	if err != nil {
		if errors.Is(err, zitadel.ErrNotConfigured) {
			writeError(w, http.StatusServiceUnavailable, "zitadel_pat_missing",
				"user directory unavailable: set ZITADEL_PAT to a Zitadel service-user PAT (see docs/zitadel.md)")
			return
		}
		s.log.Error("zitadel user sync", "err", err)
		writeError(w, http.StatusBadGateway, "zitadel_unavailable", "could not sync users from Zitadel; see server logs")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"synced":         counts.Synced,
		"marked_deleted": counts.MarkedDeleted,
		"last_sync_at":   s.userSync.statusBody()["last_sync_at"],
	})
}

// --- POST /api/v1/admin/teams ---

func (s *server) handleCreateTeam(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "invalid_name", "name must not be empty")
		return
	}
	if nameTooLong(req.Name) {
		writeError(w, http.StatusBadRequest, "invalid_name", nameTooLongMsg)
		return
	}
	team, err := s.st.CreateTeam(r.Context(), req.Name)
	if err != nil {
		if isConflict(err) {
			writeError(w, http.StatusConflict, "team_exists", "a team with this name already exists")
			return
		}
		s.internalError(w, "create team", err)
		return
	}
	s.audit(r, "team.create", team.ID, map[string]any{"name": req.Name})
	writeJSON(w, http.StatusCreated, toTeamBody(team))
}

// --- GET /api/v1/admin/teams ---

func (s *server) handleListTeams(w http.ResponseWriter, r *http.Request) {
	teams, err := s.st.ListTeams(r.Context())
	if err != nil {
		s.internalError(w, "list teams", err)
		return
	}
	type entry struct {
		teamBody
		MemberCount int `json:"member_count"`
		StreamCount int `json:"stream_count"`
	}
	out := make([]entry, 0, len(teams))
	for _, t := range teams {
		out = append(out, entry{teamBody: toTeamBody(t.Team), MemberCount: t.MemberCount, StreamCount: t.StreamCount})
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": out})
}

// --- GET /api/v1/admin/teams/{id} ---

func (s *server) handleGetTeam(w http.ResponseWriter, r *http.Request) {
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
	// Member identities are enriched from the local users cache (LEFT JOIN in
	// the store layer), not a live Zitadel call — a missing/unreachable
	// directory must never break this endpoint.
	members, err := s.st.ListTeamMembersDetailed(r.Context(), id)
	if err != nil {
		s.internalError(w, "list team members", err)
		return
	}
	streams, err := s.st.ListTeamStreams(r.Context(), id)
	if err != nil {
		s.internalError(w, "list team streams", err)
		return
	}

	mOut := make([]memberDetailBody, 0, len(members))
	for _, m := range members {
		mOut = append(mOut, toMemberDetailBody(m))
	}

	type streamRefBody struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Path string `json:"path"`
	}
	sOut := make([]streamRefBody, 0, len(streams))
	for _, st := range streams {
		sOut = append(sOut, streamRefBody{ID: st.ID, Name: st.Name, Path: st.Path})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"team":    toTeamBody(team),
		"members": mOut,
		"streams": sOut,
	})
}

// --- PATCH /api/v1/admin/teams/{id} ---

var teamColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// handlePatchTeam updates team display settings: `name` and/or `color`
// ('#rrggbb', or "" to clear). The color becomes the background of team
// chips/badges across the panel.
func (s *server) handlePatchTeam(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return
	}
	var req struct {
		Name  *string `json:"name"`
		Color *string `json:"color"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if req.Name == nil && req.Color == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "no known field present")
		return
	}
	var team store.Team
	var found bool
	var err error
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			writeError(w, http.StatusBadRequest, "invalid_name", "name must not be empty")
			return
		}
		if nameTooLong(name) {
			writeError(w, http.StatusBadRequest, "invalid_name", nameTooLongMsg)
			return
		}
		team, found, err = s.st.RenameTeam(r.Context(), id, name)
		if err != nil {
			if isConflict(err) {
				writeError(w, http.StatusConflict, "team_exists", "a team with this name already exists")
				return
			}
			s.internalError(w, "rename team", err)
			return
		}
		if !found {
			writeError(w, http.StatusNotFound, "team_not_found", "no such team")
			return
		}
		s.audit(r, "team.rename", id, map[string]any{"name": name})
	}
	if req.Color != nil {
		color := strings.ToLower(strings.TrimSpace(*req.Color))
		if color != "" && !teamColorRe.MatchString(color) {
			writeError(w, http.StatusBadRequest, "invalid_color", `color must be '#rrggbb' or empty`)
			return
		}
		team, found, err = s.st.SetTeamColor(r.Context(), id, color)
		if err != nil {
			s.internalError(w, "set team color", err)
			return
		}
		if !found {
			writeError(w, http.StatusNotFound, "team_not_found", "no such team")
			return
		}
		s.audit(r, "team.recolor", id, map[string]any{"color": color})
	}
	writeJSON(w, http.StatusOK, toTeamBody(team))
}

// --- DELETE /api/v1/admin/teams/{id} ---

func (s *server) handleDeleteTeam(w http.ResponseWriter, r *http.Request) {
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
	found, err = s.st.DeleteTeam(r.Context(), id)
	if err != nil {
		s.internalError(w, "delete team", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return
	}
	s.audit(r, "team.delete", id, map[string]any{"name": team.Name})
	w.WriteHeader(http.StatusNoContent)
}

// validateMemberCandidate checks a single {sub, role} candidate before adding
// it to a team. "" means OK to add. err is non-nil only alongside the
// "internal_error" code, carrying the real GetUser failure so callers can log
// it instead of it being swallowed. force skips the cache lookup entirely
// (the admin batch/single add escape hatch). Team leads have their own,
// narrower check in handleLeadAddMember.
func (s *server) validateMemberCandidate(ctx context.Context, sub, role string, force bool) (string, error) {
	if sub == "" {
		return "invalid_user_sub", nil
	}
	if role != "member" && role != "lead" {
		return "invalid_role", nil
	}
	if force {
		return "", nil
	}
	u, found, err := s.st.GetUser(ctx, sub)
	if err != nil {
		return "internal_error", err
	}
	if !found || u.State == "deleted" {
		return "unknown_user", nil
	}
	return "", nil
}

// --- PUT /api/v1/admin/teams/{id}/members ---

func (s *server) handleAddTeamMember(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return
	}
	var req struct {
		UserSub string `json:"user_sub"`
		Role    string `json:"role"`
		Force   bool   `json:"force"`
		Members []struct {
			UserSub string `json:"user_sub"`
			Role    string `json:"role"`
		} `json:"members"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	claims := claimsFrom(r.Context())

	// memberAddError validates one candidate; "" means OK to add. err is
	// non-nil only alongside the "internal_error" code, carrying the real
	// GetUser failure so callers can log it instead of it being swallowed.
	memberAddError := func(sub, role string) (string, error) {
		return s.validateMemberCandidate(r.Context(), sub, role, req.Force)
	}
	normRole := func(role string) string {
		if role == "" {
			return "member"
		}
		return role
	}

	if len(req.Members) > 0 { // batch mode
		if _, found, err := s.st.GetTeam(r.Context(), id); err != nil {
			s.internalError(w, "get team", err)
			return
		} else if !found {
			writeError(w, http.StatusNotFound, "team_not_found", "no such team")
			return
		}
		added := []string{}
		type failItem struct {
			UserSub string `json:"user_sub"`
			Error   string `json:"error"`
		}
		failed := []failItem{}
		for _, m := range req.Members {
			sub := strings.TrimSpace(m.UserSub)
			role := normRole(m.Role)
			if code, err := memberAddError(sub, role); code != "" {
				if code == "internal_error" {
					s.log.Error("validate team member", "err", err, "team_id", id, "user_sub", sub)
				}
				failed = append(failed, failItem{UserSub: sub, Error: code})
				continue
			}
			if err := s.st.AddTeamMember(r.Context(), id, sub, role, claims.Subject); err != nil {
				s.log.Error("add team member", "err", err, "team_id", id, "user_sub", sub)
				failed = append(failed, failItem{UserSub: sub, Error: "internal_error"})
				continue
			}
			added = append(added, sub)
			d := map[string]any{"team_id": id, "role": role}
			if req.Force {
				d["force"] = true
			}
			s.audit(r, "team.member.add", sub, d)
		}
		writeJSON(w, http.StatusOK, map[string]any{"added": added, "failed": failed})
		return
	}

	// single mode (backward compatible: 204 on success)
	sub := strings.TrimSpace(req.UserSub)
	role := normRole(req.Role)
	code, verr := memberAddError(sub, role)
	switch code {
	case "":
	case "invalid_user_sub":
		writeError(w, http.StatusBadRequest, "invalid_user_sub", "user_sub must not be empty")
		return
	case "invalid_role":
		writeError(w, http.StatusBadRequest, "invalid_role", "role must be 'member' or 'lead'")
		return
	case "unknown_user":
		writeError(w, http.StatusNotFound, "unknown_user",
			"user not found in the directory cache; pass force=true to add anyway")
		return
	default:
		s.internalError(w, "validate member", verr)
		return
	}
	if err := s.st.AddTeamMember(r.Context(), id, sub, role, claims.Subject); err != nil {
		if errors.Is(err, store.ErrTeamNotFound) {
			writeError(w, http.StatusNotFound, "team_not_found", "no such team")
			return
		}
		s.internalError(w, "add team member", err)
		return
	}
	d := map[string]any{"team_id": id, "role": role}
	if req.Force {
		d["force"] = true
	}
	s.audit(r, "team.member.add", sub, d)
	w.WriteHeader(http.StatusNoContent)
}

// --- DELETE /api/v1/admin/teams/{id}/members/{sub} ---

func (s *server) handleRemoveTeamMember(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return
	}
	_, found, err := s.st.GetTeam(r.Context(), id)
	if err != nil {
		s.internalError(w, "get team", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return
	}
	sub := chi.URLParam(r, "sub")
	if err := s.st.RemoveTeamMember(r.Context(), id, sub); err != nil {
		s.internalError(w, "remove team member", err)
		return
	}
	s.audit(r, "team.member.remove", sub, map[string]any{"team_id": id})
	w.WriteHeader(http.StatusNoContent)
}

// --- PATCH /api/v1/admin/teams/{id}/members/{sub} ---

// handlePatchTeamMemberRole promotes/demotes a team member's role. {sub} is
// NOT restricted to subRe's numeric-only pattern (see users.go's comment on
// that guard): this sub only ever keys a team_members row, it is never
// forwarded to a Zitadel URL, and a force-added non-numeric sub must stay
// addressable here.
func (s *server) handlePatchTeamMemberRole(w http.ResponseWriter, r *http.Request) {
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
	sub := chi.URLParam(r, "sub")

	var req struct {
		Role string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if req.Role != "member" && req.Role != "lead" {
		writeError(w, http.StatusBadRequest, "invalid_role", "role must be 'member' or 'lead'")
		return
	}

	found, err := s.st.SetTeamMemberRole(r.Context(), id, sub, req.Role)
	if err != nil {
		s.internalError(w, "set team member role", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "member_not_found", "no such team member")
		return
	}
	s.audit(r, "team.member.role", sub, map[string]any{"team_id": id, "role": req.Role})

	// Enrich the response from the users cache, same as the admin team detail
	// endpoint. The row must exist (SetTeamMemberRole just confirmed it), but
	// fall back to a minimal body instead of a 500 if it vanished in the
	// interim (concurrent removal).
	members, err := s.st.ListTeamMembersDetailed(r.Context(), id)
	if err != nil {
		s.internalError(w, "list team members", err)
		return
	}
	body := memberDetailBody{UserSub: sub, Role: req.Role}
	for _, m := range members {
		if m.UserSub == sub {
			body = toMemberDetailBody(m)
			break
		}
	}
	writeJSON(w, http.StatusOK, body)
}

// --- PATCH /api/v1/admin/streams/{id} ---

// handlePatchStream updates the fields present in the request body:
// team_id (uuid or null to unassign) and/or record_enabled (bool). Absent
// fields stay unchanged. A record_enabled change is pushed to MediaMTX
// through the reconciler.
func (s *server) handlePatchStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	var req struct {
		TeamID        json.RawMessage `json:"team_id"` // absent = unchanged, null = unassign
		RecordEnabled *bool           `json:"record_enabled"`
		Comment       *string         `json:"comment"` // absent = unchanged
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	teamSet := len(req.TeamID) > 0
	var teamID *string
	if teamSet && string(req.TeamID) != "null" {
		var v string
		if err := json.Unmarshal(req.TeamID, &v); err != nil || !uuidRe.MatchString(v) {
			writeError(w, http.StatusBadRequest, "invalid_team_id", "team_id must be a UUID or null")
			return
		}
		teamID = &v
	}
	if req.Comment != nil {
		trimmed := strings.TrimSpace(*req.Comment)
		if utf8.RuneCountInString(trimmed) > 200 {
			writeError(w, http.StatusBadRequest, "invalid_comment", "comment must be at most 200 characters")
			return
		}
		req.Comment = &trimmed
	}
	if !teamSet && req.RecordEnabled == nil && req.Comment == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "provide team_id, record_enabled and/or comment")
		return
	}

	var (
		st    store.Stream
		team  *store.TeamRef
		found bool
		err   error
	)
	if teamSet {
		st, team, found, err = s.st.SetStreamTeam(r.Context(), id, teamID)
		if err != nil {
			if errors.Is(err, store.ErrTeamNotFound) {
				writeError(w, http.StatusNotFound, "team_not_found", "no such team")
				return
			}
			s.internalError(w, "set stream team", err)
			return
		}
		if !found {
			writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
			return
		}
		if teamID != nil {
			s.audit(r, "stream.assign", id, map[string]any{"team_id": *teamID})
		} else {
			s.audit(r, "stream.unassign", id, map[string]any{})
		}
	}
	if req.RecordEnabled != nil {
		st, team, found, err = s.st.SetStreamRecordEnabled(r.Context(), id, *req.RecordEnabled)
		if err != nil {
			s.internalError(w, "set stream record_enabled", err)
			return
		}
		if !found {
			writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
			return
		}
		// Apply to MediaMTX asynchronously (retried on failure; a startup
		// reconcile also covers MediaMTX restarts).
		s.reconcile.Kick()
		s.audit(r, "stream.record", id, map[string]any{"enabled": *req.RecordEnabled})
	}
	if req.Comment != nil {
		st, team, found, err = s.st.SetStreamComment(r.Context(), id, *req.Comment)
		if err != nil {
			s.internalError(w, "set stream comment", err)
			return
		}
		if !found {
			writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
			return
		}
	}

	writeJSON(w, http.StatusOK, struct {
		streamBody
		Team *teamRefBody `json:"team"`
	}{streamBody: s.streamBody(st), Team: teamRef(team)})
}
