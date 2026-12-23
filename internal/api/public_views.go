package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// minPublicViewPasswordLen is the minimum length of a public view link's
// password.
const minPublicViewPasswordLen = 8

// maxPublicViewPasswordLen is bcrypt's hard input limit (72 bytes; longer
// inputs make bcrypt.GenerateFromPassword error out). Rejecting it as a
// normal 400 here, instead of letting it fall through to
// bcrypt.GenerateFromPassword and answering 500, is the only difference —
// the outcome (link not published) is the same either way.
const maxPublicViewPasswordLen = 72

// canPublishViews reports whether claims may publish/unpublish public view
// links: admins, or anyone leading at least one team. Publishing is
// deliberately not owner-only — an ordinary member who happens to own a
// saved view still cannot expose it publicly.
func (s *server) canPublishViews(ctx context.Context, claims auth.Claims) (bool, error) {
	if claims.IsAdmin() {
		return true, nil
	}
	return s.st.IsLeadOfAnyTeam(ctx, claims.Subject)
}

// --- PUT /api/v1/views/{id}/public (requireUser) ---

// handleSetViewPublic publishes (or rotates) a password-protected public
// link for the caller's own view. The caller must both own the view (owner
// check first, like every other /views/{id} endpoint — a non-owner always
// gets 404, never 403, so the id's existence is never leaked) and hold the
// admin-or-team-lead role.
func (s *server) handleSetViewPublic(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}
	if len(req.Password) < minPublicViewPasswordLen {
		writeError(w, http.StatusBadRequest, "invalid_password",
			fmt.Sprintf("password must be at least %d characters", minPublicViewPasswordLen))
		return
	}
	if len(req.Password) > maxPublicViewPasswordLen {
		writeError(w, http.StatusBadRequest, "invalid_password",
			fmt.Sprintf("password must be at most %d bytes", maxPublicViewPasswordLen))
		return
	}

	view, found, err := s.st.GetView(r.Context(), id, claims.Subject)
	if err != nil {
		s.internalError(w, "get view", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}

	canPublish, err := s.canPublishViews(r.Context(), claims)
	if err != nil {
		s.internalError(w, "check publisher role", err)
		return
	}
	if !canPublish {
		writeError(w, http.StatusForbidden, "not_publisher",
			"publishing links requires the admin or lead role")
		return
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		s.internalError(w, "hash public view password", err)
		return
	}
	slug, err := auth.NewPublicSlug()
	if err != nil {
		s.internalError(w, "generate public slug", err)
		return
	}
	found, err = s.st.SetViewPublicLink(r.Context(), id, claims.Subject, slug, string(hash), claims.Subject)
	if err != nil {
		s.internalError(w, "set view public link", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	s.audit(r, "view.publish", id, map[string]any{"name": view.Name})
	writeJSON(w, http.StatusOK, map[string]string{"slug": slug, "url": "/p/" + slug})
}

// --- GET /api/v1/views/{id}/public (requireUser) ---

// handleGetViewPublic is owner-only (like GET .../shares); no role gate,
// since reading whether a view happens to be published needs no special
// privilege beyond owning it.
func (s *server) handleGetViewPublic(w http.ResponseWriter, r *http.Request) {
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
	link, found, err := s.st.GetViewPublicLink(r.Context(), id)
	if err != nil {
		s.internalError(w, "get view public link", err)
		return
	}
	if !found {
		writeJSON(w, http.StatusOK, map[string]any{"published": false, "slug": "", "url": ""})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"published": true, "slug": link.Slug, "url": "/p/" + link.Slug})
}

// --- DELETE /api/v1/views/{id}/public (requireUser) ---

func (s *server) handleDeleteViewPublic(w http.ResponseWriter, r *http.Request) {
	claims := claimsFrom(r.Context())
	id := chi.URLParam(r, "id")
	if !uuidRe.MatchString(id) {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	view, found, err := s.st.GetView(r.Context(), id, claims.Subject)
	if err != nil {
		s.internalError(w, "get view", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}

	canPublish, err := s.canPublishViews(r.Context(), claims)
	if err != nil {
		s.internalError(w, "check publisher role", err)
		return
	}
	if !canPublish {
		writeError(w, http.StatusForbidden, "not_publisher",
			"publishing links requires the admin or lead role")
		return
	}

	found, err = s.st.DeleteViewPublicLink(r.Context(), id, claims.Subject)
	if err != nil {
		s.internalError(w, "delete view public link", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	s.audit(r, "view.unpublish", id, map[string]any{"name": view.Name})
	w.WriteHeader(http.StatusNoContent)
}

// --- POST /api/v1/public/views/{slug}/session (public, no auth) ---

// Failed passwords of a public view link: publicViewFailMax per (slug,
// client bucket) lock that client out of the link, and publicViewSlugFailMax
// per slug across all clients lock the link for everyone, each for
// publicViewFailTTL from the first counted failure. The slug circulates by
// design, so a per-slug cap alone lets anyone who saw the link lock its
// audience out; keyed per client, that takes publicViewSlugFailMax /
// publicViewFailMax = 25 client buckets. The per-slug ceiling bounds a
// distributed guesser at 500 guesses per 15 minutes against a password of
// at least 8 characters.
const (
	publicViewFailMax     = 20
	publicViewSlugFailMax = 500
	publicViewFailTTL     = 15 * time.Minute
)

// handlePublicViewSession checks a public view link's password and, on
// success, sets a session cookie scoped to that slug's public endpoints.
// Attempts are throttled per client bucket (pubViewRL); failed passwords
// are capped per (slug, client bucket) (pubViewGuard) and per slug
// (pubViewSlugGuard), see publicViewFailMax. A success clears only the
// caller's own (slug, client bucket) count: clearing the per-slug count
// would let any legitimate viewer refill a distributed guesser's budget.
func (s *server) handlePublicViewSession(w http.ResponseWriter, r *http.Request) {
	addr := clientIP(r)
	if !s.pubViewRL.allow(addr) {
		s.logRateLimited(r, "public_view")
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts, try again later")
		return
	}

	slug := chi.URLParam(r, "slug")
	clientKey := slug + "|" + ipKey(addr)
	if s.pubViewGuard.blocked(clientKey) || s.pubViewSlugGuard.blocked(slug) {
		s.logRateLimited(r, "public_view_password")
		// Both guards' window is publicViewFailTTL, unlike the per-client
		// request limit above (1 minute).
		w.Header().Set("Retry-After", retryAfterSeconds(publicViewFailTTL))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many attempts for this link, try again later")
		return
	}

	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be valid JSON")
		return
	}

	_, link, found, err := s.st.GetViewByPublicSlug(r.Context(), slug)
	if err != nil {
		s.internalError(w, "get view by public slug", err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(link.PasswordHash), []byte(req.Password)) != nil {
		// Only a wrong PASSWORD counts against the guards — an unknown slug
		// or malformed body never does, so probing for live slugs cannot
		// itself trip (or waste) another slug's failure budget.
		s.pubViewGuard.recordFail(clientKey)
		s.pubViewSlugGuard.recordFail(slug)
		writeError(w, http.StatusUnauthorized, "invalid_password", "wrong password")
		return
	}
	s.pubViewGuard.reset(clientKey)

	expiresAt := time.Now().Add(auth.PublicViewSessionTTL)
	token := s.pubViewSessions.Sign(slug, expiresAt)
	http.SetCookie(w, &http.Cookie{
		Name:     publicViewCookieName(slug),
		Value:    token,
		Path:     "/api/v1/public/views/" + slug,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(auth.PublicViewSessionTTL / time.Second),
	})
	w.WriteHeader(http.StatusNoContent)
}

// publicViewCookieName returns the session cookie name for a public view
// link's slug (pv_session_<slug>) — scoped per slug so publishing a new link
// on the same view (a fresh slug) can never be satisfied by a cookie issued
// for the old one.
func publicViewCookieName(slug string) string {
	return "pv_session_" + slug
}

// staticAdminSub is the subject of the static ADMIN_TOKEN identity, stored
// as the owner of the views it creates. auth.Verifier refuses JWTs with this
// subject, so such an owner can only be that identity. It has no users-cache
// row; the public-view owner checks below treat it as active while
// ADMIN_TOKEN is set.
const staticAdminSub = auth.StaticAdminSubject

// publicViewFromRequest resolves the view behind a public link's slug,
// enforcing its session cookie AND that the view's owner is still a live,
// active account. Writes the error response itself: 401 session_required
// when the cookie is missing or fails verification, 404 view_not_found when
// the slug does not (or no longer) resolve to a usable published view —
// covering a still cryptographically valid cookie for a link that has since
// been unpublished or rotated to a new slug, and (deliberately the SAME 404,
// not a distinct error) an owner who has since been deactivated, deleted, or
// blocked. Without this second check, disabling an account would not
// actually cut off anything they had published publicly — the link would
// keep serving live video to anonymous visitors regardless of the owner's
// account state. The break-glass static-admin identity has no cache row to
// check (it isn't a Zitadel account): it counts as active exactly while
// ADMIN_TOKEN is set.
func (s *server) publicViewFromRequest(w http.ResponseWriter, r *http.Request) (store.View, bool) {
	slug := chi.URLParam(r, "slug")
	cookie, err := r.Cookie(publicViewCookieName(slug))
	if err != nil || !s.pubViewSessions.Verify(slug, cookie.Value, time.Now()) {
		writeError(w, http.StatusUnauthorized, "session_required", "a valid public session is required")
		return store.View{}, false
	}
	view, _, found, err := s.st.GetViewByPublicSlug(r.Context(), slug)
	if err != nil {
		s.internalError(w, "get view by public slug", err)
		return store.View{}, false
	}
	if !found {
		writeError(w, http.StatusNotFound, "view_not_found", "no such view")
		return store.View{}, false
	}
	if view.OwnerSub == staticAdminSub {
		if s.cfg.AdminToken == "" {
			writeError(w, http.StatusNotFound, "view_not_found", "no such view")
			return store.View{}, false
		}
	} else {
		owner, ownerFound, err := s.st.GetUser(r.Context(), view.OwnerSub)
		if err != nil {
			s.internalError(w, "get view owner", err)
			return store.View{}, false
		}
		if !ownerFound || owner.Blocked || owner.State != "active" {
			writeError(w, http.StatusNotFound, "view_not_found", "no such view")
			return store.View{}, false
		}
	}
	return view, true
}

// publicViewOwnerAdmin resolves whether the view owner's cached user row
// carries the admin flag (false when the owner has no cache row). The
// static-admin break-glass identity has no cache row but IS an admin —
// its published views expose every stream, consistent with what it sees
// through the authenticated API itself.
func (s *server) publicViewOwnerAdmin(ctx context.Context, ownerSub string) (bool, error) {
	if ownerSub == staticAdminSub {
		return true, nil
	}
	owner, found, err := s.st.GetUser(ctx, ownerSub)
	if err != nil {
		return false, err
	}
	return found && owner.IsAdmin, nil
}

// publicStreamAccessible decides, against the view OWNER rather than the
// anonymous caller, whether a public link shows a stream: every stream for
// an admin owner, otherwise only streams of teams the owner leads. Plain
// membership lets the owner watch a stream, not publish it.
func (s *server) publicStreamAccessible(ctx context.Context, ownerSub string, ownerAdmin bool, teamID *string) (bool, error) {
	if ownerAdmin {
		return true, nil
	}
	if teamID == nil {
		return false, nil
	}
	role, found, err := s.st.GetTeamMemberRole(ctx, *teamID, ownerSub)
	return found && role == "lead", err
}

// --- GET /api/v1/public/views/{slug} (public, session-gated) ---

// handlePublicViewDetail returns the view's name and its streams, live-only
// (no recordings, no owner identity, no editable/team metadata) — the same
// per-stream shape as the authenticated GET /views/{id}, but accessibility
// is computed against the view owner's access instead of the (anonymous)
// caller's.
func (s *server) handlePublicViewDetail(w http.ResponseWriter, r *http.Request) {
	view, ok := s.publicViewFromRequest(w, r)
	if !ok {
		return
	}

	ownerAdmin, err := s.publicViewOwnerAdmin(r.Context(), view.OwnerSub)
	if err != nil {
		s.internalError(w, "get view owner", err)
		return
	}
	streams, err := s.st.ListViewStreams(r.Context(), view.ID)
	if err != nil {
		s.internalError(w, "list view streams", err)
		return
	}
	online, err := s.live.alivePaths(r.Context())
	mtxOK := err == nil
	if !mtxOK {
		s.log.Warn("mediamtx paths list failed; reporting all public view streams offline", "err", err)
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

	// An inaccessible entry carries only its id, an empty name (a key the
	// Android app requires) and constant status fields.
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
	}
	now := time.Now()
	out := make([]viewStreamBody, 0, len(streams))
	for _, vs := range streams {
		accessible, err := s.publicStreamAccessible(r.Context(), view.OwnerSub, ownerAdmin, vs.TeamID)
		if err != nil {
			s.internalError(w, "check team membership", err)
			return
		}
		e := viewStreamBody{ID: vs.ID, Accessible: accessible}
		if accessible {
			e.Name, e.Kind, e.Comment = vs.Name, &vs.Kind, &vs.Comment
			e.Path = vs.Path
			e.Online = online[vs.Path]
			e.StopReason, e.StopReasonAt = stopFields(e.Online, stops[vs.Path], mtxOK, now, timePtr(s.live.lastData(vs.Path)))
		}
		out = append(out, e)
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": view.Name, "streams": out})
}

// --- POST /api/v1/public/views/{slug}/streams/{sid}/playback (public, session-gated) ---

// handlePublicViewPlayback issues the same short-lived WHEP playback
// credentials as the authenticated handlePlayback, for a stream that must
// both belong to the view and be accessible per the owner's access rule
// (publicStreamAccessible) — otherwise 404 stream_not_found, matching the
// authenticated endpoint's convention of never distinguishing "does not
// exist" from "not visible to you".
func (s *server) handlePublicViewPlayback(w http.ResponseWriter, r *http.Request) {
	view, ok := s.publicViewFromRequest(w, r)
	if !ok {
		return
	}
	sid := chi.URLParam(r, "sid")
	if !uuidRe.MatchString(sid) {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}

	streams, err := s.st.ListViewStreams(r.Context(), view.ID)
	if err != nil {
		s.internalError(w, "list view streams", err)
		return
	}
	var target *store.ViewStream
	for i := range streams {
		if streams[i].ID == sid {
			target = &streams[i]
			break
		}
	}
	if target == nil {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}

	ownerAdmin, err := s.publicViewOwnerAdmin(r.Context(), view.OwnerSub)
	if err != nil {
		s.internalError(w, "get view owner", err)
		return
	}
	accessible, err := s.publicStreamAccessible(r.Context(), view.OwnerSub, ownerAdmin, target.TeamID)
	if err != nil {
		s.internalError(w, "check team membership", err)
		return
	}
	if !accessible {
		writeError(w, http.StatusNotFound, "stream_not_found", "no such stream")
		return
	}

	expiresAt := time.Now().Add(auth.PlaybackTTL).UTC()
	// Scoped "live": an anonymous public-view visitor's token must NOT also
	// unlock the recordings proxy (GET .../recordings/media requires scope
	// "all" — see recordings.go). There is no authenticated identity behind
	// this token to team-scope recordings access against, so it is
	// deliberately narrower than the authed handlePlayback's token.
	token := auth.SignPlaybackToken(s.cfg.PlaybackSecret, target.Path, auth.PlaybackScopeLive, expiresAt)
	writeJSON(w, http.StatusOK, map[string]string{
		"whep_url":   s.whepURL(target.Path),
		"username":   auth.PlaybackUser,
		"password":   token,
		"expires_at": expiresAt.Format(time.RFC3339),
	})
}
