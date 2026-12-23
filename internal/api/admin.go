package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

const (
	pinTTL           = 10 * time.Minute
	genRetryAttempts = 5
)

// maxNameRunes caps user-chosen names: streams, views, teams and recording
// labels (the database enforces the same limit, migration 0037).
const maxNameRunes = 100

// nameTooLongMsg is the invalid_name message for a name over maxNameRunes.
const nameTooLongMsg = "name must be at most 100 characters"

// nameTooLong reports whether a trimmed name exceeds maxNameRunes.
func nameTooLong(name string) bool { return utf8.RuneCountInString(name) > maxNameRunes }

type createStreamRequest struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // "device" (default) or "external"
}

// decodeCreateStreamRequest parses and validates a create-stream body: shared
// by the admin create endpoint and the team-lead create endpoint
// (POST /teams/{id}/streams) so both apply identical name/kind rules. A
// non-empty code means validation failed; msg is ready for writeError.
func decodeCreateStreamRequest(r *http.Request) (req createStreamRequest, code, msg string) {
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		return req, "invalid_json", "request body must be valid JSON"
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		return req, "invalid_name", "name must not be empty"
	}
	if nameTooLong(req.Name) {
		return req, "invalid_name", nameTooLongMsg
	}
	if req.Kind == "" {
		req.Kind = "device"
	}
	if req.Kind != "device" && req.Kind != "external" {
		return req, "invalid_kind", `kind must be "device" or "external"`
	}
	return req, "", ""
}

// createStreamWithRetry generates a fresh (path, publish password) pair and
// calls create, retrying on a path collision (isConflict) up to
// genRetryAttempts times. Shared by the admin and team-lead create-stream
// handlers so both get identical collision-retry behavior.
func (s *server) createStreamWithRetry(create func(path, pass string) (store.Stream, error)) (store.Stream, error) {
	for attempt := 0; attempt < genRetryAttempts; attempt++ {
		path, err := auth.NewStreamPath()
		if err != nil {
			return store.Stream{}, err
		}
		pass, err := auth.NewPublishPassword()
		if err != nil {
			return store.Stream{}, err
		}
		st, err := create(path, pass)
		if err != nil {
			if isConflict(err) {
				continue
			}
			return store.Stream{}, err
		}
		return st, nil
	}
	return store.Stream{}, errors.New("path generation kept colliding")
}

func (s *server) handleCreateStream(w http.ResponseWriter, r *http.Request) {
	req, code, msg := decodeCreateStreamRequest(r)
	if code != "" {
		writeError(w, http.StatusBadRequest, code, msg)
		return
	}
	st, err := s.createStreamWithRetry(func(path, pass string) (store.Stream, error) {
		return s.st.CreateStream(r.Context(), req.Name, path, path, pass, req.Kind)
	})
	if err != nil {
		s.internalError(w, "create stream", err)
		return
	}
	s.audit(r, "stream.create", st.ID, map[string]any{"name": req.Name, "kind": req.Kind, "path": st.Path})
	writeJSON(w, http.StatusCreated, s.streamBody(st))
}

type deviceBody struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	LastSeenAt *string `json:"last_seen_at"`
}

// adminStreamListBody is the stream shape of the admin LIST endpoint. It
// deliberately omits publish credentials and the credential-bearing ingest
// URLs: the SPA polls this list every few seconds, so the secrets are fetched
// only on demand from GET /admin/streams/{id}/credentials.
type adminStreamListBody struct {
	ID            string       `json:"id"`
	Name          string       `json:"name"`
	Path          string       `json:"path"`
	Kind          string       `json:"kind"`
	Comment       string       `json:"comment"`
	RecordEnabled bool         `json:"record_enabled"`
	Device        *deviceBody  `json:"device"`
	Team          *teamRefBody `json:"team"`
}

func (s *server) handleListStreams(w http.ResponseWriter, r *http.Request) {
	items, err := s.st.ListStreams(r.Context())
	if err != nil {
		s.internalError(w, "list streams", err)
		return
	}

	out := make([]adminStreamListBody, 0, len(items))
	for _, it := range items {
		e := adminStreamListBody{
			ID:            it.ID,
			Name:          it.Name,
			Path:          it.Path,
			Kind:          it.Kind,
			Comment:       it.Comment,
			RecordEnabled: it.RecordEnabled,
			Team:          teamRef(it.Team),
		}
		if it.Device != nil {
			d := &deviceBody{ID: it.Device.ID, Name: it.Device.Name}
			if it.Device.LastSeenAt != nil {
				ts := it.Device.LastSeenAt.UTC().Format(time.RFC3339)
				d.LastSeenAt = &ts
			}
			e.Device = d
		}
		out = append(out, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{"streams": out})
}

// handleStreamCredentials returns the publish credentials + ingest URLs for a
// single stream. Split out of the list endpoint so the secrets are sent only
// when an admin explicitly opens the source-config / PIN dialog.
func (s *server) handleStreamCredentials(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	st, found, err := s.st.GetStreamByID(r.Context(), id)
	if err != nil {
		s.internalError(w, "get stream", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	writeJSON(w, http.StatusOK, s.streamBody(st))
}

func (s *server) handleDeleteStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	st, found, err := s.st.GetStreamByID(r.Context(), id)
	if err != nil {
		s.internalError(w, "get stream", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	found, err = s.st.DeleteStream(r.Context(), id)
	if err != nil {
		s.internalError(w, "delete stream", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	// Drop a possible MediaMTX recording path config of the deleted stream.
	s.reconcile.Kick()
	s.sessionDeleted(st.Path)
	s.audit(r, "stream.delete", id, map[string]any{"name": st.Name, "path": st.Path})
	w.WriteHeader(http.StatusNoContent)
}

// createPin generates a fresh PIN and calls store.CreatePin, retrying on a
// collision (isConflict) up to genRetryAttempts times. Shared by the admin
// and team-lead create-pin handlers (POST .../pins) so both get identical
// generation/TTL/retry behavior.
func (s *server) createPin(ctx context.Context, streamID string) (pin string, expiresAt time.Time, found bool, err error) {
	expiresAt = time.Now().Add(pinTTL).UTC()
	for attempt := 0; attempt < genRetryAttempts; attempt++ {
		p, genErr := auth.NewPIN()
		if genErr != nil {
			return "", time.Time{}, false, genErr
		}
		ok, createErr := s.st.CreatePin(ctx, streamID, p, expiresAt)
		if createErr != nil {
			if isConflict(createErr) {
				continue
			}
			return "", time.Time{}, false, createErr
		}
		if !ok {
			return "", expiresAt, false, nil
		}
		return p, expiresAt, true, nil
	}
	return "", time.Time{}, false, errors.New("pin generation kept colliding")
}

func (s *server) handleCreatePin(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	pin, expiresAt, found, err := s.createPin(r.Context(), id)
	if err != nil {
		s.internalError(w, "create pin", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	s.audit(r, "pin.create", id, map[string]any{})
	writeJSON(w, http.StatusCreated, map[string]string{
		"pin":        pin,
		"expires_at": expiresAt.Format(time.RFC3339),
	})
}

// stopStreamCore performs the actual remote-stop mutation and writes the
// response, given a stream id already confirmed to exist (and, for the
// team-lead endpoint, already confirmed to belong to the caller's team).
// Shared by the admin and team-lead stop-stream handlers. The phone picks up
// the stop marker on its next GET /devices/me/state poll and gracefully ends
// its session (MediaProjection off, capture stops). No MediaMTX kick: the
// media ends when the phone stops publishing, so there is no flicker/reconnect
// fight. 409 when the stream has no paired device to stop.
func (s *server) stopStreamCore(w http.ResponseWriter, r *http.Request, id string) {
	hasDevice, err := s.st.SetDeviceStopRequested(r.Context(), id)
	if err != nil {
		s.internalError(w, "set device stop requested", err)
		return
	}
	if !hasDevice {
		writeError(w, http.StatusConflict, "no_device", "stream has no paired device to stop")
		return
	}
	s.audit(r, "stream.stop", id, map[string]any{})
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleStopStream(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	if _, found, err := s.st.GetStreamByID(r.Context(), id); err != nil {
		s.internalError(w, "get stream", err)
		return
	} else if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	s.stopStreamCore(w, r, id)
}

func (s *server) handleDeleteDevice(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "device_not_found", "no such device")
		return
	}
	// Revoking the device token alone leaves the phone able to keep publishing
	// (publish credentials are per-stream, not per-device), so also rotate the
	// stream's publish password and drop every publisher session opened with
	// the old one, as the lead's unpair does.
	newPass, err := auth.NewPublishPassword()
	if err != nil {
		s.internalError(w, "generate publish password", err)
		return
	}
	path, found, err := s.st.UnpairDevice(r.Context(), id, newPass)
	if err != nil {
		s.internalError(w, "unpair device", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "device_not_found", "no such device")
		return
	}
	s.kickStalePublisher(path, time.Now())
	s.sessionEnded(path, "unpaired")
	s.audit(r, "device.unpair", id, map[string]any{"path": path})
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) internalError(w http.ResponseWriter, what string, err error) {
	s.log.Error(what, "err", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
}
