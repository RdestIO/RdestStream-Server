package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// maxViewStreams caps how many streams a single view may contain.
const maxViewStreams = 16

// viewBody is the view object of list/create/update responses.
type viewBody struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	StreamCount int    `json:"stream_count"`
	CreatedAt   string `json:"created_at"`
}

func toViewBody(v store.View, streamCount int) viewBody {
	return viewBody{
		ID:          v.ID,
		Name:        v.Name,
		StreamCount: streamCount,
		CreatedAt:   v.CreatedAt.UTC().Format(time.RFC3339),
	}
}

// validateViewStreams checks the stream_ids payload of create/update: count
// 1..16, well-formed unique uuids (invalid_streams), and per-caller team
// visibility for every stream (stream_not_visible names the offending id).
// It writes the error response itself and reports whether validation passed.
func (s *server) validateViewStreams(w http.ResponseWriter, r *http.Request, claims auth.Claims, streamIDs []string) bool {
	if len(streamIDs) < 1 || len(streamIDs) > maxViewStreams {
		writeError(w, http.StatusBadRequest, "invalid_streams",
			fmt.Sprintf("a view must contain between 1 and %d streams", maxViewStreams))
		return false
	}
	seen := make(map[string]bool, len(streamIDs))
	for _, id := range streamIDs {
		if !uuidRe.MatchString(id) {
			writeError(w, http.StatusBadRequest, "invalid_streams",
				fmt.Sprintf("stream id %q is not a valid uuid", id))
			return false
		}
		if seen[id] {
			writeError(w, http.StatusBadRequest, "invalid_streams",
				fmt.Sprintf("duplicate stream id %s", id))
			return false
		}
		seen[id] = true
	}
	for _, id := range streamIDs {
		st, found, err := s.st.GetStreamByID(r.Context(), id)
		if err != nil {
			s.internalError(w, "get stream", err)
			return false
		}
		visible := found
		if found && !claims.IsAdmin() {
			visible = false
			if st.TeamID != nil {
				member, err := s.st.IsTeamMember(r.Context(), *st.TeamID, claims.Subject)
				if err != nil {
					s.internalError(w, "check team membership", err)
					return false
				}
				visible = member
			}
		}
		if !visible {
			writeError(w, http.StatusBadRequest, "stream_not_visible",
				fmt.Sprintf("stream %s does not exist or is not visible to you", id))
			return false
		}
	}
	return true
}

// sharedViewBody is one entry of the "shared" list of GET /views: a view
// owned by someone else and shared to one of the caller's teams.
type sharedViewBody struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	StreamCount int           `json:"stream_count"`
	CreatedAt   string        `json:"created_at"`
	OwnerName   string        `json:"owner_name"`
	Teams       []teamRefBody `json:"teams"`
}

func toTeamRefBodies(teams []store.TeamRef) []teamRefBody {
	out := make([]teamRefBody, 0, len(teams))
	for _, t := range teams {
		out = append(out, teamRefBody{ID: t.ID, Name: t.Name, Color: t.Color})
	}
	return out
}

func toSharedViewBody(v store.SharedViewSummary) sharedViewBody {
	return sharedViewBody{
		ID:          v.ID,
		Name:        v.Name,
		StreamCount: v.StreamCount,
		CreatedAt:   v.CreatedAt.UTC().Format(time.RFC3339),
		OwnerName:   v.OwnerName,
		Teams:       toTeamRefBodies(v.Teams),
	}
}

// --- GET /api/v1/views ---

func (s *server) handleListViews(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	views, err := s.st.ListViews(r.Context(), claims.Subject)
	if err != nil {
		s.internalError(w, "list views", err)
		return
	}
	out := make([]viewBody, 0, len(views))
	for _, v := range views {
		out = append(out, toViewBody(v.View, v.StreamCount))
	}

	shared, err := s.st.ListSharedViews(r.Context(), claims.Subject)
	if err != nil {
		s.internalError(w, "list shared views", err)
		return
	}
	sharedOut := make([]sharedViewBody, 0, len(shared))
	for _, v := range shared {
		sharedOut = append(sharedOut, toSharedViewBody(v))
	}

	writeJSON(w, http.StatusOK, map[string]any{"views": out, "shared": sharedOut})
}

// --- POST /api/v1/views ---

func (s *server) handleCreateView(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	var req struct {
		Name      string   `json:"name"`
		StreamIDs []string `json:"stream_ids"`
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
	if !s.validateViewStreams(w, r, claims, req.StreamIDs) {
		return
	}
	view, err := s.st.CreateView(r.Context(), claims.Subject, req.Name, req.StreamIDs)
	if err != nil {
		if errors.Is(err, store.ErrStreamNotFound) {
			// A stream was deleted between validation and insert.
			writeError(w, http.StatusBadRequest, "stream_not_visible",
				"a requested stream does not exist anymore")
			return
		}
		s.internalError(w, "create view", err)
		return
	}
	writeJSON(w, http.StatusCreated, toViewBody(view, len(req.StreamIDs)))
}

// --- GET /api/v1/views/{id} ---

// videoFields returns a view stream entry's width, height and fps: nil for
// each unknown field, and all three nil for a stream that is not online or
// not accessible to the caller.
func videoFields(online, accessible bool, v videoProbe) (width, height *int, fps *float64) {
	if !online || !accessible {
		return nil, nil, nil
	}
	if v.Width > 0 {
		width = &v.Width
	}
	if v.Height > 0 {
		height = &v.Height
	}
	if v.Fps > 0 {
		fps = &v.Fps
	}
	return width, height, fps
}

func (s *server) handleGetView(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	// Access: either the owner (GetView), or a shared recipient — a member of
	// a team the view was shared to (GetViewShared). editable is true only
	// for the owner; a recipient gets read-only access.
	view, editable, err := s.st.GetView(r.Context(), id, claims.Subject)
	if err != nil {
		s.internalError(w, "get view", err)
		return
	}
	found := editable
	if !found {
		view, found, err = s.st.GetViewShared(r.Context(), id, claims.Subject)
		if err != nil {
			s.internalError(w, "get shared view", err)
			return
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	ownerName := ""
	if owner, found, err := s.st.GetUser(r.Context(), view.OwnerSub); err != nil {
		s.internalError(w, "get view owner", err)
		return
	} else if found {
		ownerName = owner.DisplayName
	}
	streams, err := s.st.ListViewStreams(r.Context(), id)
	if err != nil {
		s.internalError(w, "list view streams", err)
		return
	}

	online, err := s.live.alivePaths(r.Context())
	mtxOK := err == nil
	if !mtxOK {
		s.log.Warn("mediamtx paths list failed; reporting all view streams offline", "err", err)
		online = map[string]bool{}
	}
	paths := make([]string, 0, len(streams))
	for _, vs := range streams {
		paths = append(paths, vs.Path)
	}
	stops, err := s.st.GetStopStates(r.Context(), paths)
	if err != nil {
		s.internalError(w, "get stop states", err)
		return
	}

	// accessible reflects the caller's *current* team visibility: streams
	// whose team changed since the view was saved come back with
	// accessible=false, an empty name (a key the Android app requires), no
	// kind, comment or path, and constant status fields. Deleted streams
	// cascade out of the view.
	type viewStreamBody struct {
		ID           string     `json:"id"`
		Name         string     `json:"name"`
		Kind         *string    `json:"kind,omitempty"`
		Comment      *string    `json:"comment,omitempty"`
		Path         string     `json:"path,omitempty"`
		Online       bool       `json:"online"`
		StopReason   *string    `json:"stop_reason"`
		StopReasonAt *time.Time `json:"stop_reason_at"`
		Accessible   bool       `json:"accessible"`
		Width        *int       `json:"width"`
		Height       *int       `json:"height"`
		Fps          *float64   `json:"fps"`
	}
	now := time.Now()
	out := make([]viewStreamBody, 0, len(streams))
	for _, vs := range streams {
		accessible := true
		if !claims.IsAdmin() {
			accessible = false
			if vs.TeamID != nil {
				member, err := s.st.IsTeamMember(r.Context(), *vs.TeamID, claims.Subject)
				if err != nil {
					s.internalError(w, "check team membership", err)
					return
				}
				accessible = member
			}
		}
		e := viewStreamBody{ID: vs.ID, Accessible: accessible}
		if accessible {
			e.Name, e.Kind, e.Comment = vs.Name, &vs.Kind, &vs.Comment
			e.Path = vs.Path
			e.Online = online[vs.Path]
			e.StopReason, e.StopReasonAt = stopFields(e.Online, stops[vs.Path], mtxOK, now, timePtr(s.live.lastData(vs.Path)))
		}
		// Probe only what the caller may see live: the panel polls this read,
		// and a probe of a dead path would repeat every probeFailTTL.
		var v videoProbe
		if accessible && e.Online {
			v = s.probes.getAsync(vs.Path, func() string { return s.internalRTSPURL(vs.Path) })
		}
		e.Width, e.Height, e.Fps = videoFields(e.Online, accessible, v)
		out = append(out, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":         view.ID,
		"name":       view.Name,
		"editable":   editable,
		"owner_name": ownerName,
		"streams":    out,
	})
}

// --- GET /api/v1/views/{id}/shares ---

// handleGetViewShares is owner-only: someone else's view (recipient or
// stranger) answers 404 view_not_found, same as the other /views/{id}
// endpoints — a recipient checks their access via GET /views/{id} instead.
func (s *server) handleGetViewShares(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	_, found, err := s.st.GetView(r.Context(), id, claims.Subject)
	if err != nil {
		s.internalError(w, "get view", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	teams, err := s.st.ListViewTeams(r.Context(), id)
	if err != nil {
		s.internalError(w, "list view teams", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": toTeamRefBodies(teams)})
}

// --- PUT /api/v1/views/{id}/shares ---

// handleSetViewShares replaces the set of teams a view is shared with
// (empty team_ids unshares from everyone). The caller must own the view —
// checked up front here (404 view_not_found), same convention as
// update/delete. A non-admin caller may only ADD teams they themselves
// belong to (403 not_team_member); keeping or dropping an already-shared
// team is always allowed, even one the caller has since left — otherwise an
// owner who left a team the view was shared to could never touch this
// view's sharing again (any save would 403 on the stale team). An admin may
// add any existing team. No audit call: this is an end-user action on the
// caller's own view, not an admin mutation.
func (s *server) handleSetViewShares(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	var req struct {
		TeamIDs []string `json:"team_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	for _, tid := range req.TeamIDs {
		if !uuidRe.MatchString(tid) {
			writeError(w, http.StatusBadRequest, "invalid_team_id",
				fmt.Sprintf("team id %q is not a valid uuid", tid))
			return
		}
	}

	// Ownership is checked up front (not just inside SetViewTeams) so the
	// "newly added" computation below can run first: it needs the current
	// share set, which only makes sense to fetch once we know the caller
	// may see it. This also means a non-owner always 404s here regardless
	// of which teams they reference, never 403.
	_, found, err := s.st.GetView(r.Context(), id, claims.Subject)
	if err != nil {
		s.internalError(w, "get view", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}

	if !claims.IsAdmin() {
		current, err := s.st.ListViewTeams(r.Context(), id)
		if err != nil {
			s.internalError(w, "list view teams", err)
			return
		}
		currentIDs := make(map[string]bool, len(current))
		for _, t := range current {
			currentIDs[t.ID] = true
		}
		for _, tid := range req.TeamIDs {
			if currentIDs[tid] {
				continue // keeping (or dropping, if omitted) an existing share never needs membership
			}
			member, err := s.st.IsTeamMember(r.Context(), tid, claims.Subject)
			if err != nil {
				s.internalError(w, "check team membership", err)
				return
			}
			if !member {
				writeError(w, http.StatusForbidden, "not_team_member",
					fmt.Sprintf("you are not a member of team %s", tid))
				return
			}
		}
	}

	found, err = s.st.SetViewTeams(r.Context(), id, claims.Subject, req.TeamIDs, claims.Subject)
	if err != nil {
		if errors.Is(err, store.ErrTeamNotFound) {
			writeError(w, http.StatusNotFound, "team_not_found", "no such team")
			return
		}
		s.internalError(w, "set view teams", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	teams, err := s.st.ListViewTeams(r.Context(), id)
	if err != nil {
		s.internalError(w, "list view teams", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"teams": toTeamRefBodies(teams)})
}

// --- PUT /api/v1/views/{id} ---

func (s *server) handleUpdateView(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	var req struct {
		Name      *string  `json:"name"`
		StreamIDs []string `json:"stream_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" {
			writeError(w, http.StatusBadRequest, "invalid_name", "name must not be empty")
			return
		}
		if nameTooLong(trimmed) {
			writeError(w, http.StatusBadRequest, "invalid_name", nameTooLongMsg)
			return
		}
		req.Name = &trimmed
	}
	if req.StreamIDs != nil && !s.validateViewStreams(w, r, claims, req.StreamIDs) {
		return
	}
	found, err := s.st.UpdateView(r.Context(), id, claims.Subject, req.Name, req.StreamIDs)
	if err != nil {
		if errors.Is(err, store.ErrStreamNotFound) {
			writeError(w, http.StatusBadRequest, "stream_not_visible",
				"a requested stream does not exist anymore")
			return
		}
		s.internalError(w, "update view", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	view, found, err := s.st.GetView(r.Context(), id, claims.Subject)
	if err != nil || !found {
		if err == nil {
			err = errors.New("view vanished after update")
		}
		s.internalError(w, "get view after update", err)
		return
	}
	streams, err := s.st.ListViewStreams(r.Context(), id)
	if err != nil {
		s.internalError(w, "list view streams", err)
		return
	}
	writeJSON(w, http.StatusOK, toViewBody(view, len(streams)))
}

// --- DELETE /api/v1/views/{id} ---

func (s *server) handleDeleteView(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	found, err := s.st.DeleteView(r.Context(), id, claims.Subject)
	if err != nil {
		s.internalError(w, "delete view", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
