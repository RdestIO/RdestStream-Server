package api

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// uploadUIDParam returns the {uid} URL parameter, lowercased so that it keys
// the upload lock like the stored id. A non-UUID uid gets the same 404 as an
// unknown recording (the store casts ids to uuid).
func uploadUIDParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	uid := chi.URLParam(r, "uid")
	if !uuidRe.MatchString(uid) {
		writeError(w, http.StatusNotFound, "recording_not_found", "no such recording")
		return "", false
	}
	return strings.ToLower(uid), true
}

// streamFromParam loads the stream of the {id} URL parameter, answering
// 404 stream_not_found itself.
func (s *server) streamFromParam(w http.ResponseWriter, r *http.Request) (store.Stream, bool) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return store.Stream{}, false
	}
	st, found, err := s.st.GetStreamByID(r.Context(), id)
	if err != nil {
		s.internalError(w, "get stream", err)
		return store.Stream{}, false
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return store.Stream{}, false
	}
	return st, true
}

// --- GET /api/v1/streams/{id}/uploads/{uid}/media (token-authenticated) ---

// handleUploadMedia serves a complete app upload with Range support. Like
// handleRecordingMedia it takes a scope "all" playback token in the query:
// the HTML5 <video> element cannot send an Authorization header.
func (s *server) handleUploadMedia(w http.ResponseWriter, r *http.Request) {
	st, ok := s.streamFromParam(w, r)
	if !ok {
		return
	}
	if !auth.VerifyPlaybackToken(s.cfg.PlaybackSecret, st.Path, auth.PlaybackScopeAll, r.URL.Query().Get("token"), time.Now()) {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing, invalid or expired playback token")
		return
	}
	uid, ok := uploadUIDParam(w, r)
	if !ok {
		return
	}
	u, found, err := s.st.GetUpload(r.Context(), st.ID, uid)
	if err != nil {
		s.internalError(w, "get upload", err)
		return
	}
	if !found || u.Status != store.UploadStatusComplete {
		writeError(w, http.StatusNotFound, "recording_not_found", "no such recording")
		return
	}

	// A complete whose store write failed after committing leaves the file at
	// .part; repair it under the upload lock before deciding it is missing.
	path := s.uploadPath(u)
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if !s.healUploadFileLocked(w, r, st.ID, uid) {
			return
		}
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			writeError(w, http.StatusNotFound, "recording_not_found", "no such recording")
			return
		}
		s.internalError(w, "open upload file", err)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "video/mp4")
	http.ServeContent(w, r, "", time.Time{}, f)
}

// healUploadFileLocked runs healCompleteUploadFile for the upload under its
// lock, on a row read again under the lock. It returns false when the client
// went away or an error was answered.
func (s *server) healUploadFileLocked(w http.ResponseWriter, r *http.Request, streamID, uid string) bool {
	unlock, err := s.uploadLocks.lock(r.Context(), uid)
	if err != nil {
		return false // client went away; nothing to write
	}
	defer unlock()
	u, found, err := s.st.GetUpload(r.Context(), streamID, uid)
	if err != nil {
		s.internalError(w, "get upload", err)
		return false
	}
	if !found || u.Status != store.UploadStatusComplete {
		writeError(w, http.StatusNotFound, "recording_not_found", "no such recording")
		return false
	}
	s.healCompleteUploadFile(u)
	return true
}

// --- PUT /api/v1/admin/streams/{id}/uploads/{uid}/label (requireAdmin) ---

// handleSetUploadLabel names an app upload. An empty or whitespace-only name
// clears the label.
func (s *server) handleSetUploadLabel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	st, ok := s.streamFromParam(w, r)
	if !ok {
		return
	}
	uid, ok := uploadUIDParam(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(req.Name)
	if nameTooLong(name) {
		writeError(w, http.StatusBadRequest, "invalid_name", nameTooLongMsg)
		return
	}
	found, err := s.st.SetUploadName(r.Context(), st.ID, uid, name)
	if err != nil {
		s.internalError(w, "set upload name", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "recording_not_found", "no such recording")
		return
	}
	s.audit(r, "recording.label", st.ID, map[string]any{"source": "app", "upload_id": uid, "name": name})
	w.WriteHeader(http.StatusNoContent)
}

// --- DELETE /api/v1/admin/streams/{id}/uploads/{uid} (requireAdmin) ---

// handleDeleteUpload deletes an app upload in any status: the row first, then
// its files, under the upload lock so no chunk or complete is mid-write.
func (s *server) handleDeleteUpload(w http.ResponseWriter, r *http.Request) {
	st, ok := s.streamFromParam(w, r)
	if !ok {
		return
	}
	uid, ok := uploadUIDParam(w, r)
	if !ok {
		return
	}
	unlock, err := s.uploadLocks.lock(r.Context(), uid)
	if err != nil {
		return // client went away; nothing to write
	}
	defer unlock()

	u, found, err := s.st.GetUpload(r.Context(), st.ID, uid)
	if err != nil {
		s.internalError(w, "get upload", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "recording_not_found", "no such recording")
		return
	}
	deleted, err := s.st.DeleteUpload(r.Context(), st.ID, u.ID)
	if err != nil {
		s.internalError(w, "delete upload", err)
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "recording_not_found", "no such recording")
		return
	}
	s.removeUploadFiles(store.UploadRef{ID: u.ID, StreamID: u.StreamID})
	s.audit(r, "recording.delete", st.ID, map[string]any{"source": "app", "upload_id": u.ID, "filename": u.Filename})
	w.WriteHeader(http.StatusNoContent)
}
