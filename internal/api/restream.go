package api

// Restream: one read key per stream lets anyone holding
// it watch that stream live outside the panel (iframe embed, VLC, WHEP, SRT,
// RTMP). Admin endpoints live here; the team-lead parity endpoints
// (lead_streams.go) call the same *Core helpers once their own fence has
// passed, so bodies, codes and audit actions are identical. The public key
// exchange is in restream_public.go.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// restreamBody is the restream state of one stream. While disabled every
// field except enabled and path is empty. rtsps_url is also empty when the
// instance does not offer RTSPS (PUBLIC_RTSP_TLS), and srt_url / rtmp_url
// when it does not serve SRT / RTMP (PUBLIC_SRT_ENABLED, PUBLIC_RTMP_ENABLED),
// same as streamBody. The embed link and <iframe> code are built by the
// panel, not here.
type restreamBody struct {
	Enabled  bool   `json:"enabled"`
	Path     string `json:"path"`
	Username string `json:"username"`
	Key      string `json:"key"`
	RTSPURL  string `json:"rtsp_url"`
	RTSPSURL string `json:"rtsps_url"`
	WHEPURL  string `json:"whep_url"`
	SRTURL   string `json:"srt_url"`
	RTMPURL  string `json:"rtmp_url"`
}

// portOr returns port, or def when the config left it empty.
func portOr(port, def string) string {
	if port == "" {
		return def
	}
	return port
}

func (s *server) restreamBody(st store.Stream, key string) restreamBody {
	if key == "" {
		return restreamBody{Enabled: false, Path: st.Path}
	}
	host := s.cfg.PublicRTSPHost
	user := auth.RestreamUser
	rtspsURL := ""
	if s.cfg.PublicRTSPTLS {
		rtspsURL = fmt.Sprintf("rtsps://%s:%s@%s:%s/%s",
			user, key, host, portOr(s.cfg.PublicRTSPTLSPort, "8322"), st.Path)
	}
	// MediaMTX reads SRT credentials from the streamid ("read:" action) and
	// RTMP ones from the query string.
	srtURL := ""
	if s.cfg.PublicSRTEnabled {
		srtURL = fmt.Sprintf("srt://%s:%s?streamid=read:%s:%s:%s",
			host, portOr(s.cfg.PublicSRTPort, "8890"), st.Path, user, key)
	}
	rtmpURL := ""
	if s.cfg.PublicRTMPEnabled {
		rtmpURL = fmt.Sprintf("rtmp://%s:%s/%s?user=%s&pass=%s",
			host, portOr(s.cfg.PublicRTMPPort, "1935"), st.Path, user, key)
	}
	return restreamBody{
		Enabled:  true,
		Path:     st.Path,
		Username: user,
		Key:      key,
		RTSPURL: fmt.Sprintf("rtsp://%s:%s@%s:%s/%s",
			user, key, host, portOr(s.cfg.PublicRTSPPort, "8554"), st.Path),
		RTSPSURL: rtspsURL,
		// Same WHEP host the panel's playback tokens use.
		WHEPURL: s.whepURL(st.Path),
		SRTURL:  srtURL,
		RTMPURL: rtmpURL,
	}
}

// getRestreamCore writes the restream state of an already-authorized stream
// id. Reads are never audited.
func (s *server) getRestreamCore(w http.ResponseWriter, r *http.Request, streamID string) {
	st, key, found, err := s.st.GetRestreamKey(r.Context(), streamID)
	if err != nil {
		s.internalError(w, "get restream key", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	writeJSON(w, http.StatusOK, s.restreamBody(st, key))
}

// setRestreamCore applies PUT {"enabled": bool}. Enabling a disabled stream
// generates a fresh key; disabling clears it. Asking for the state the stream
// is already in changes nothing and writes no audit entry. A body that is not
// JSON, or whose "enabled" is missing, null or not a boolean, is 400
// invalid_json.
func (s *server) setRestreamCore(w http.ResponseWriter, r *http.Request, streamID string) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "invalid_json", `request body must be JSON {"enabled": true|false}`)
		return
	}
	st, key, found, err := s.st.GetRestreamKey(r.Context(), streamID)
	if err != nil {
		s.internalError(w, "get restream key", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	enable := *req.Enabled
	if enable == (key != "") {
		writeJSON(w, http.StatusOK, s.restreamBody(st, key))
		return
	}

	newKey, action := "", "stream.restream.disable"
	if enable {
		if newKey, err = auth.NewRestreamKey(); err != nil {
			s.internalError(w, "generate restream key", err)
			return
		}
		action = "stream.restream.enable"
	}
	s.applyRestreamKey(w, r, streamID, newKey, action)
}

// rotateRestreamCore replaces the key of an enabled stream; the old key
// stops working for new connections at once. 409 restream_disabled when the
// stream has no key to rotate.
func (s *server) rotateRestreamCore(w http.ResponseWriter, r *http.Request, streamID string) {
	_, key, found, err := s.st.GetRestreamKey(r.Context(), streamID)
	if err != nil {
		s.internalError(w, "get restream key", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	if key == "" {
		writeError(w, http.StatusConflict, "restream_disabled", "restream is disabled for this stream; enable it first")
		return
	}
	newKey, err := auth.NewRestreamKey()
	if err != nil {
		s.internalError(w, "generate restream key", err)
		return
	}
	s.applyRestreamKey(w, r, streamID, newKey, "stream.restream.rotate")
}

// applyRestreamKey stores newKey (empty disables), ends the sessions that
// read with the previous key or an embed token signed with it, audits action
// and writes the resulting restreamBody. The key itself never goes into the
// audit details.
func (s *server) applyRestreamKey(w http.ResponseWriter, r *http.Request, streamID, newKey, action string) {
	updated, found, err := s.st.SetRestreamKey(r.Context(), streamID, newKey)
	if err != nil {
		s.internalError(w, "set restream key", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}
	// The cutoff follows the write: a hook call that still read the old key
	// belongs to a session created before it. Nobody holds the new key yet
	// (this response carries it), so no session of it is older.
	s.kickRestreamReaders(updated.Path, time.Now())
	s.audit(r, action, streamID, map[string]any{})
	writeJSON(w, http.StatusOK, s.restreamBody(updated, newKey))
}

// streamIDParam reads the {id} route param; a non-UUID id is answered with
// 404 stream_not_found and ok=false.
func streamIDParam(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return "", false
	}
	return id, true
}

// --- GET /api/v1/admin/streams/{id}/restream ---

func (s *server) handleGetRestream(w http.ResponseWriter, r *http.Request) {
	if id, ok := streamIDParam(w, r); ok {
		s.getRestreamCore(w, r, id)
	}
}

// --- PUT /api/v1/admin/streams/{id}/restream ---

func (s *server) handleSetRestream(w http.ResponseWriter, r *http.Request) {
	if id, ok := streamIDParam(w, r); ok {
		s.setRestreamCore(w, r, id)
	}
}

// --- POST /api/v1/admin/streams/{id}/restream/rotate ---

func (s *server) handleRotateRestream(w http.ResponseWriter, r *http.Request) {
	if id, ok := streamIDParam(w, r); ok {
		s.rotateRestreamCore(w, r, id)
	}
}
