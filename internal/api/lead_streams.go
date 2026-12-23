package api

// Team-lead self-service stream management (requireUser, not requireAdmin).
// Leads create, launch (PIN), stop, delete and toggle recording for streams
// of their own team — cross-team reassignment stays admin-only.
// Every handler here re-validates {id} as a team the caller leads (via
// requireTeamLead, same as lead.go) AND {sid} as a stream that belongs to
// that team, through the shared requireLeadOwnedStream guard below.

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// requireLeadOwnedStream validates {id} is a real team the caller leads and
// {sid} is a real stream assigned to that team. Returns the stream and true
// on success; on failure the error response has already been written:
// 404 team_not_found for an invalid/unknown team, 403 not_team_lead (via
// requireTeamLead) for an authenticated non-lead, and 404 stream_not_found
// for an invalid/unknown stream id OR one that belongs to a different team —
// deliberately identical either way, so a lead can never learn whether a
// given stream id belongs to another team.
func (s *server) requireLeadOwnedStream(w http.ResponseWriter, r *http.Request, teamID, sid string) (store.Stream, bool) {
	if !uuidRe.MatchString(teamID) {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return store.Stream{}, false
	}
	if _, found, err := s.st.GetTeam(r.Context(), teamID); err != nil {
		s.internalError(w, "get team", err)
		return store.Stream{}, false
	} else if !found {
		writeError(w, http.StatusNotFound, "team_not_found", "no such team")
		return store.Stream{}, false
	}
	if !s.requireTeamLead(w, r, teamID) {
		return store.Stream{}, false
	}
	if !uuidRe.MatchString(sid) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return store.Stream{}, false
	}
	st, found, err := s.st.GetStreamByID(r.Context(), sid)
	if err != nil {
		s.internalError(w, "get stream", err)
		return store.Stream{}, false
	}
	if !found || st.TeamID == nil || *st.TeamID != teamID {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return store.Stream{}, false
	}
	return st, true
}

// streamTeamBody is the streamBody + team ref shape shared by the team-lead
// create and record-toggle responses (same shape as the admin PATCH stream
// response).
type streamTeamBody struct {
	streamBody
	Team *teamRefBody `json:"team"`
}

// --- POST /api/v1/teams/{id}/streams ---

// handleLeadCreateStream mirrors the admin create-stream endpoint
// (validation + path/credential generation via the shared helpers in
// admin.go) but always creates the stream already assigned to {id}.
func (s *server) handleLeadCreateStream(w http.ResponseWriter, r *http.Request) {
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

	req, code, msg := decodeCreateStreamRequest(r)
	if code != "" {
		writeError(w, http.StatusBadRequest, code, msg)
		return
	}
	st, err := s.createStreamWithRetry(func(path, pass string) (store.Stream, error) {
		return s.st.CreateTeamStream(r.Context(), req.Name, path, path, pass, req.Kind, id, s.cfg.LeadMaxStreamsPerTeam)
	})
	if errors.Is(err, store.ErrLimit) {
		writeError(w, http.StatusConflict, "stream_limit_reached", "the team has reached its stream limit")
		return
	}
	if err != nil {
		s.internalError(w, "create team stream", err)
		return
	}
	s.audit(r, "stream.create", st.ID, map[string]any{"name": req.Name, "kind": req.Kind, "path": st.Path, "team_id": id})
	writeJSON(w, http.StatusCreated, streamTeamBody{
		streamBody: s.effectiveStreamBody(st),
		Team:       &teamRefBody{ID: team.ID, Name: team.Name, Color: team.Color},
	})
}

// --- GET /api/v1/teams/{id}/streams/{sid}/credentials ---

// handleLeadStreamCredentials is parity with the admin credentials endpoint
// (same streamBody shape, incl. publish credentials); reads are unaudited by
// convention.
func (s *server) handleLeadStreamCredentials(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	sid := chi.URLParam(r, "sid")
	st, ok := s.requireLeadOwnedStream(w, r, id, sid)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.effectiveStreamBody(st))
}

// --- POST /api/v1/teams/{id}/streams/{sid}/pins ---

// handleLeadCreatePin mirrors the admin create-pin endpoint (shared
// generation/TTL/retry via createPin in admin.go).
func (s *server) handleLeadCreatePin(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	sid := chi.URLParam(r, "sid")
	st, ok := s.requireLeadOwnedStream(w, r, id, sid)
	if !ok {
		return
	}
	pin, expiresAt, found, err := s.createPin(r.Context(), st.ID)
	if err != nil {
		s.internalError(w, "create pin", err)
		return
	}
	if !found {
		// The stream existed a moment ago (requireLeadOwnedStream just
		// confirmed it) but vanished before CreatePin ran — e.g. a concurrent
		// admin delete. 404 is still the right answer.
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	s.audit(r, "pin.create", st.ID, map[string]any{})
	writeJSON(w, http.StatusCreated, map[string]string{
		"pin":        pin,
		"expires_at": expiresAt.Format(time.RFC3339),
	})
}

// --- POST /api/v1/teams/{id}/streams/{sid}/stop ---

// handleLeadStopStream mirrors the admin stop-stream endpoint (shared
// mutation + response via stopStreamCore in admin.go).
func (s *server) handleLeadStopStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	sid := chi.URLParam(r, "sid")
	st, ok := s.requireLeadOwnedStream(w, r, id, sid)
	if !ok {
		return
	}
	s.stopStreamCore(w, r, st.ID)
}

// --- PATCH /api/v1/teams/{id}/streams/{sid} ---

// handleLeadPatchStream toggles recording — the only field a team lead may
// change here (team (re)assignment stays admin-only, via
// PATCH /admin/streams/{id}; deletion is DELETE .../teams/{id}/streams/{sid}
// below).
func (s *server) handleLeadPatchStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	sid := chi.URLParam(r, "sid")
	st, ok := s.requireLeadOwnedStream(w, r, id, sid)
	if !ok {
		return
	}
	var req struct {
		RecordEnabled *bool `json:"record_enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if req.RecordEnabled == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "record_enabled is required")
		return
	}
	if *req.RecordEnabled && s.refuseRecordingPaused(w) {
		return
	}
	updated, team, found, err := s.st.SetStreamRecordEnabledCapped(r.Context(), st.ID, *req.RecordEnabled, s.cfg.LeadMaxRecordingStreamsPerTeam)
	if errors.Is(err, store.ErrLimit) {
		writeError(w, http.StatusConflict, "recording_limit_reached", "the team has reached its limit of recording streams")
		return
	}
	if err != nil {
		s.internalError(w, "set stream record_enabled", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	// Apply to MediaMTX asynchronously, same as the admin PATCH endpoint.
	s.reconcile.Kick()
	s.audit(r, "stream.record", st.ID, map[string]any{"enabled": *req.RecordEnabled})
	writeJSON(w, http.StatusOK, streamTeamBody{streamBody: s.effectiveStreamBody(updated), Team: teamRef(team)})
}

// --- DELETE /api/v1/teams/{id}/streams/{sid} ---

// handleLeadDeleteStream mirrors the admin delete-stream endpoint
// (handleDeleteStream in admin.go) once the shared requireLeadOwnedStream
// guard confirms {sid} belongs to a team {id} the caller leads: same
// cascade (pins/devices/recording labels), same MediaMTX reconcile kick,
// same stream session end, same audit shape.
func (s *server) handleLeadDeleteStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	sid := chi.URLParam(r, "sid")
	st, ok := s.requireLeadOwnedStream(w, r, id, sid)
	if !ok {
		return
	}
	found, err := s.st.DeleteStream(r.Context(), st.ID)
	if err != nil {
		s.internalError(w, "delete stream", err)
		return
	}
	if !found {
		// requireLeadOwnedStream just confirmed the stream existed — a
		// concurrent delete (e.g. by an admin) between then and now is the
		// only way this happens. Still 404, same as the admin endpoint.
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	// Drop a possible MediaMTX recording path config of the deleted stream.
	s.reconcile.Kick()
	s.sessionDeleted(st.Path)
	s.audit(r, "stream.delete", st.ID, map[string]any{"name": st.Name, "path": st.Path})
	w.WriteHeader(http.StatusNoContent)
}

// --- GET/PUT /api/v1/teams/{id}/streams/{sid}/restream ---
// --- POST /api/v1/teams/{id}/streams/{sid}/restream/rotate ---

// handleLeadGetRestream, handleLeadSetRestream and handleLeadRotateRestream
// are parity with the admin restream endpoints (restream.go): the
// shared requireLeadOwnedStream fence runs first, then the same core the
// admin handler uses, so bodies, error codes and audit actions match (the
// audit actor is the lead).
func (s *server) handleLeadGetRestream(w http.ResponseWriter, r *http.Request) {
	st, ok := s.requireLeadOwnedStream(w, r, chi.URLParam(r, "id"), chi.URLParam(r, "sid"))
	if !ok {
		return
	}
	s.getRestreamCore(w, r, st.ID)
}

func (s *server) handleLeadSetRestream(w http.ResponseWriter, r *http.Request) {
	st, ok := s.requireLeadOwnedStream(w, r, chi.URLParam(r, "id"), chi.URLParam(r, "sid"))
	if !ok {
		return
	}
	s.setRestreamCore(w, r, st.ID)
}

func (s *server) handleLeadRotateRestream(w http.ResponseWriter, r *http.Request) {
	st, ok := s.requireLeadOwnedStream(w, r, chi.URLParam(r, "id"), chi.URLParam(r, "sid"))
	if !ok {
		return
	}
	s.rotateRestreamCore(w, r, st.ID)
}
