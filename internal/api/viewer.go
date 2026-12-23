package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// publicConfig is the GET /api/v1/config body. The first three fields keep
// the alphabetical order the former map[string]string produced.
type publicConfig struct {
	AppClientID       string `json:"app_client_id"`
	ClientID          string `json:"client_id"`
	Issuer            string `json:"issuer"`
	EmailEnabled      bool   `json:"email_enabled"`
	AdminTokenEnabled bool   `json:"admin_token_enabled"`
}

// handlePublicConfig exposes the OIDC settings the SPA and the Android app
// need to log in, whether Zitadel sends mail, and whether the static
// ADMIN_TOKEN is set (the panel shows its token form only then). app_client_id
// is empty without an issuer: the server then verifies no JWT, so the app
// must not offer login.
func (s *server) handlePublicConfig(w http.ResponseWriter, _ *http.Request) {
	appClientID := ""
	if s.cfg.ZitadelIssuer != "" {
		appClientID = s.cfg.ZitadelAppClientID
	}
	writeJSON(w, http.StatusOK, publicConfig{
		AppClientID:       appClientID,
		ClientID:          s.cfg.ZitadelClientID,
		Issuer:            s.cfg.ZitadelIssuer,
		EmailEnabled:      s.cfg.EmailEnabled,
		AdminTokenEnabled: s.cfg.AdminToken != "",
	})
}

// handleViewerStreams lists streams for viewers: no publish credentials,
// online state from path liveness and the stop reason of offline streams
// (MediaMTX errors degrade to online=false with no stop reason).
// Admins see all streams; other users only streams assigned to one of their
// teams (unassigned streams are admin-only).
func (s *server) handleViewerStreams(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	var (
		items []store.StreamWithDevice
		err   error
	)
	if claims.IsAdmin() {
		items, err = s.st.ListStreams(r.Context())
	} else {
		items, err = s.st.ListStreamsForUser(r.Context(), claims.Subject)
	}
	if err != nil {
		s.internalError(w, "list streams", err)
		return
	}

	online, err := s.live.alivePaths(r.Context())
	mtxOK := err == nil
	if !mtxOK {
		s.log.Warn("mediamtx paths list failed; reporting all streams offline", "err", err)
		online = map[string]bool{}
	}
	paths := make([]string, 0, len(items))
	for _, it := range items {
		paths = append(paths, it.Path)
	}
	stops, err := s.st.GetStopStates(r.Context(), paths)
	if err != nil {
		s.internalError(w, "get stop states", err)
		return
	}

	type viewerDevice struct {
		Name       string  `json:"name"`
		LastSeenAt *string `json:"last_seen_at"`
	}
	type viewerStream struct {
		ID           string        `json:"id"`
		Name         string        `json:"name"`
		Path         string        `json:"path"`
		Kind         string        `json:"kind"`
		Comment      string        `json:"comment"`
		Online       bool          `json:"online"`
		StopReason   *string       `json:"stop_reason"`
		StopReasonAt *time.Time    `json:"stop_reason_at"`
		Device       *viewerDevice `json:"device"`
		Team         *teamRefBody  `json:"team"`
	}

	now := time.Now()
	out := make([]viewerStream, 0, len(items))
	for _, it := range items {
		e := viewerStream{ID: it.ID, Name: it.Name, Path: it.Path, Kind: it.Kind, Comment: it.Comment, Online: online[it.Path], Team: teamRef(it.Team)}
		e.StopReason, e.StopReasonAt = stopFields(e.Online, stops[it.Path], mtxOK, now, timePtr(s.live.lastData(it.Path)))
		if it.Device != nil {
			d := &viewerDevice{Name: it.Device.Name}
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

// handlePlayback issues short-lived (5 min) playback credentials for WHEP.
func (s *server) handlePlayback(w http.ResponseWriter, r *http.Request) {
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

	// Team visibility: non-admins may only start playback of streams that
	// belong to one of their teams. Unassigned streams are admin-only.
	if !s.checkStreamVisibleToCaller(w, r, st) {
		return
	}

	expiresAt := time.Now().Add(auth.PlaybackTTL).UTC()
	// Scoped "all": an authenticated viewer's token also unlocks the
	// recordings proxy (team visibility was already checked above).
	token := auth.SignPlaybackToken(s.cfg.PlaybackSecret, st.Path, auth.PlaybackScopeAll, expiresAt)
	writeJSON(w, http.StatusOK, map[string]string{
		"whep_url":   s.whepURL(st.Path),
		"username":   auth.PlaybackUser,
		"password":   token,
		"expires_at": expiresAt.Format(time.RFC3339),
	})
}

// mtxClient is a minimal MediaMTX control-API client.
type mtxClient struct {
	base string
	hc   *http.Client
}

// newMTXClient returns a client of the control API at base. A non-empty
// apiPass is sent with every request as auth.MediaMTXAPIUser's password
// (mtxCredential).
func newMTXClient(base, apiPass string) *mtxClient {
	return &mtxClient{
		base: strings.TrimSuffix(base, "/"),
		hc:   &http.Client{Timeout: 3 * time.Second, Transport: mtxCredential(nil, apiPass)},
	}
}

// mtxCredentialTransport sets HTTP Basic auth.MediaMTXAPIUser:pass on every
// request. MediaMTX hands it to the auth hook (action "api" or
// "playback"), which accepts nothing else for those actions.
type mtxCredentialTransport struct {
	next http.RoundTripper
	pass string
}

func (t *mtxCredentialTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.SetBasicAuth(auth.MediaMTXAPIUser, t.pass)
	return t.next.RoundTrip(r)
}

// mtxCredential wraps next (nil = http.DefaultTransport) with the server's
// MediaMTX credential; with pass empty it returns next unchanged.
func mtxCredential(next http.RoundTripper, pass string) http.RoundTripper {
	if pass == "" {
		return next
	}
	if next == nil {
		next = http.DefaultTransport
	}
	return &mtxCredentialTransport{next: next, pass: pass}
}

// listPaths returns full path objects keyed by name in one MediaMTX call:
// the liveness sample and the batch and admin stats read every path at once
// instead of one request per path.
func (c *mtxClient) listPaths(ctx context.Context) (map[string]mtxPath, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/v3/paths/list?itemsPerPage=500", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mediamtx api status %d", resp.StatusCode)
	}
	var body struct {
		Items []mtxPath `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	out := make(map[string]mtxPath, len(body.Items))
	for _, it := range body.Items {
		out[it.Name] = it
	}
	return out, nil
}

// sessionBytes returns bytesReceived per session/connection id from one
// MediaMTX session collection (e.g. "webrtcsessions"); liveness reads a
// publisher's activity from it. Reader sessions (WHEP viewers) share the
// list, so it is read across every page: a publisher missing from the map
// falls back to its path's byte counter, which freezes on a static screen.
func (c *mtxClient) sessionBytes(ctx context.Context, collection string) (map[string]int64, error) {
	out := map[string]int64{}
	for page := 0; ; page++ {
		pageCount, err := c.sessionBytesPage(ctx, collection, page, out)
		if err != nil {
			return nil, err
		}
		if page+1 >= pageCount {
			return out, nil
		}
	}
}

// sessionBytesPage adds one page of a session list to out and returns the
// list's pageCount.
func (c *mtxClient) sessionBytesPage(ctx context.Context, collection string, page int, out map[string]int64) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/v3/%s/list?itemsPerPage=500&page=%d", c.base, collection, page), nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("mediamtx api %s page %d status %d", collection, page, resp.StatusCode)
	}
	var body struct {
		PageCount int `json:"pageCount"`
		Items     []struct {
			ID            string `json:"id"`
			BytesReceived int64  `json:"bytesReceived"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, err
	}
	for _, it := range body.Items {
		out[it.ID] = it.BytesReceived
	}
	return body.PageCount, nil
}
