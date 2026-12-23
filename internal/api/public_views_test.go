package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// retargetViewOwner mutates an already-created fixture view's owner_sub in
// place. Used to build cross-team views (created via an admin token, which
// can see every stream) that are then attributed to a non-admin owner for
// scenarios the owner themself could not have created directly (their own
// team visibility would reject a stream from a team they don't belong to).
func retargetViewOwner(fs *fakeStore, viewID, newOwner string) {
	for i := range fs.views {
		if fs.views[i].ID == viewID {
			fs.views[i].OwnerSub = newOwner
			return
		}
	}
}

type publicLinkBody struct {
	Slug string `json:"slug"`
	URL  string `json:"url"`
}

// --- PUT/GET/DELETE /api/v1/views/{id}/public ---

func TestViewPublicPublishMatrix(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	member1 := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"}) // team A, role "member"
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})     // team A, role "lead"
	member2 := iss.Mint(t, authtest.TokenOpts{Subject: "member-2"}) // team B, role "member"

	vMember := createView(t, h, member1, "Member view", []string{streamA})

	// Short password → 400, independent of ownership/role.
	rec := viewsRequest(t, h, member1, http.MethodPut, "/api/v1/views/"+vMember.ID+"/public",
		map[string]any{"password": "short"})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_password" {
		t.Fatalf("short password: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Plain member (owner, no lead/admin role) → 403 not_publisher.
	rec = viewsRequest(t, h, member1, http.MethodPut, "/api/v1/views/"+vMember.ID+"/public",
		map[string]any{"password": "longenough1"})
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_publisher" {
		t.Fatalf("member owner: status = %d, body %q", rec.Code, rec.Body.String())
	}
	if msg := errMessage(t, rec); msg != "publishing links requires the admin or lead role" {
		t.Fatalf("member owner: message %q", msg)
	}
	rec = viewsRequest(t, h, member1, http.MethodDelete, "/api/v1/views/"+vMember.ID+"/public", nil)
	if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_publisher" ||
		errMessage(t, rec) != "publishing links requires the admin or lead role" {
		t.Fatalf("member owner unpublish: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Team lead (owner) → 200, with slug + url.
	vLead := createView(t, h, lead1, "Lead view", []string{streamA})
	rec = viewsRequest(t, h, lead1, http.MethodPut, "/api/v1/views/"+vLead.ID+"/public",
		map[string]any{"password": "longenough1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("lead owner: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var link publicLinkBody
	if err := json.Unmarshal(rec.Body.Bytes(), &link); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(link.Slug) != 32 {
		t.Fatalf("slug length = %d, want 32", len(link.Slug))
	}
	if link.URL != "/p/"+link.Slug {
		t.Fatalf("url = %q, want /p/%s", link.URL, link.Slug)
	}
	e := fs.lastAudit(t)
	if e.Action != "view.publish" || e.Target != vLead.ID || e.Details["name"] != "Lead view" {
		t.Fatalf("audit entry = %+v", e)
	}

	// Admin (static token, owner) → 200, no lead role needed.
	vAdmin := createView(t, h, "test-admin-token", "Admin view", []string{streamNT})
	rec = viewsRequest(t, h, "test-admin-token", http.MethodPut, "/api/v1/views/"+vAdmin.ID+"/public",
		map[string]any{"password": "longenough1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin owner: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Lead, but NOT the owner → 404 (ownership is checked before the role
	// gate, so a non-owner never learns whether they'd otherwise qualify).
	vOther := createView(t, h, member2, "Other user's view", []string{streamB})
	rec = viewsRequest(t, h, lead1, http.MethodPut, "/api/v1/views/"+vOther.ID+"/public",
		map[string]any{"password": "longenough1"})
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("non-owner lead: status = %d, body %q", rec.Code, rec.Body.String())
	}
}

func TestViewPublicGetAndDelete(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	member2 := iss.Mint(t, authtest.TokenOpts{Subject: "member-2"})

	v := createView(t, h, lead1, "Lead view", []string{streamA})

	// Not published yet.
	rec := viewsRequest(t, h, lead1, http.MethodGet, "/api/v1/views/"+v.ID+"/public", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get before publish: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var status struct {
		Published bool   `json:"published"`
		Slug      string `json:"slug"`
		URL       string `json:"url"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if status.Published || status.Slug != "" || status.URL != "" {
		t.Fatalf("status before publish = %+v, want all zero", status)
	}

	// DELETE with no link yet → 404.
	rec = viewsRequest(t, h, lead1, http.MethodDelete, "/api/v1/views/"+v.ID+"/public", nil)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("delete before publish: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Publish, then GET reflects it.
	rec = viewsRequest(t, h, lead1, http.MethodPut, "/api/v1/views/"+v.ID+"/public",
		map[string]any{"password": "longenough1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("publish: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var link publicLinkBody
	_ = json.Unmarshal(rec.Body.Bytes(), &link)

	rec = viewsRequest(t, h, lead1, http.MethodGet, "/api/v1/views/"+v.ID+"/public", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !status.Published || status.Slug != link.Slug || status.URL != link.URL {
		t.Fatalf("status after publish = %+v, want slug/url matching %+v", status, link)
	}

	// Non-owner (even a stranger) → 404, never 403 (does not leak existence).
	rec = viewsRequest(t, h, member2, http.MethodDelete, "/api/v1/views/"+v.ID+"/public", nil)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("delete by non-owner: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Owner unpublishes → 204 + audit, then GET reports unpublished again.
	rec = viewsRequest(t, h, lead1, http.MethodDelete, "/api/v1/views/"+v.ID+"/public", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d, body %q", rec.Code, rec.Body.String())
	}
	e := fs.lastAudit(t)
	if e.Action != "view.unpublish" || e.Target != v.ID {
		t.Fatalf("audit entry = %+v", e)
	}
	rec = viewsRequest(t, h, lead1, http.MethodGet, "/api/v1/views/"+v.ID+"/public", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if status.Published {
		t.Fatalf("status after unpublish = %+v, want published=false", status)
	}
}

// --- POST /api/v1/public/views/{slug}/session ---

// publishView publishes a view (owner-scoped, called with an authenticated
// token) and returns its public slug.
func publishView(t *testing.T, h http.Handler, token, viewID, password string) string {
	t.Helper()
	rec := viewsRequest(t, h, token, http.MethodPut, "/api/v1/views/"+viewID+"/public",
		map[string]any{"password": password})
	if rec.Code != http.StatusOK {
		t.Fatalf("publish: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var link publicLinkBody
	if err := json.Unmarshal(rec.Body.Bytes(), &link); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return link.Slug
}

func publicSessionRequest(t *testing.T, h http.Handler, slug string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, h, http.MethodPost, "/api/v1/public/views/"+slug+"/session", body, nil)
}

func TestPublicViewSession(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	v := createView(t, h, lead1, "Lead view", []string{streamA})
	slug := publishView(t, h, lead1, v.ID, "correct-password")

	// Wrong password → 401.
	rec := publicSessionRequest(t, h, slug, map[string]any{"password": "wrong-password"})
	if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_password" {
		t.Fatalf("wrong password: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Unknown slug → 404.
	rec = publicSessionRequest(t, h, "no-such-slug", map[string]any{"password": "whatever"})
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("unknown slug: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Right password → 204 with a session cookie.
	rec = publicSessionRequest(t, h, slug, map[string]any{"password": "correct-password"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("right password: status = %d, body %q", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	var sessionCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == "pv_session_"+slug {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatalf("no pv_session_%s cookie in response, got %+v", slug, cookies)
	}
	if sessionCookie.Value == "" {
		t.Fatal("session cookie value is empty")
	}
	if !sessionCookie.HttpOnly || !sessionCookie.Secure || sessionCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("session cookie flags = %+v, want HttpOnly+Secure+SameSiteLax", sessionCookie)
	}
	if sessionCookie.Path != "/api/v1/public/views/"+slug {
		t.Fatalf("session cookie path = %q", sessionCookie.Path)
	}
	if sessionCookie.MaxAge != 12*60*60 {
		t.Fatalf("session cookie MaxAge = %d, want %d (12h)", sessionCookie.MaxAge, 12*60*60)
	}
}

func TestPublicViewSessionRateLimited(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	v := createView(t, h, lead1, "Lead view", []string{streamA})
	slug := publishView(t, h, lead1, v.ID, "correct-password")

	var last *httptest.ResponseRecorder
	for i := 0; i < 11; i++ { // limit is 10/min per IP; httptest uses a fixed RemoteAddr
		last = publicSessionRequest(t, h, slug, map[string]any{"password": "wrong"})
	}
	if last.Code != http.StatusTooManyRequests || errCode(t, last) != "rate_limited" {
		t.Fatalf("11th request: status=%d body=%q, want 429 rate_limited", last.Code, last.Body.String())
	}
}

// --- GET /api/v1/public/views/{slug} + POST .../streams/{sid}/playback ---

type publicStreamBody struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Kind       string  `json:"kind"`
	Comment    string  `json:"comment"`
	Path       *string `json:"path"`
	Online     bool    `json:"online"`
	Accessible bool    `json:"accessible"`
}

type publicViewDetailBody struct {
	Name    string             `json:"name"`
	Streams []publicStreamBody `json:"streams"`
}

func publicViewRequest(t *testing.T, h http.Handler, method, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPublicViewDetailAndPlayback(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})

	// Cross-team view (streamA in team A, streamB in team B) created via an
	// admin token — the only caller that can see both at once — then
	// attributed to lead-1, a non-admin lead of team A only. This is the
	// "owner-access mix" fixture: streamA must come back accessible (the
	// owner's own team), streamB must not (a team the owner does not belong
	// to), independent of who is actually viewing the public link.
	v := createView(t, h, admin, "Public", []string{streamA, streamB})
	retargetViewOwner(fs, v.ID, "lead-1")

	slug := publishView(t, h, lead1, v.ID, "correct-password")

	// No cookie → 401 session_required.
	rec := publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, nil)
	if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "session_required" {
		t.Fatalf("no cookie: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Obtain a session cookie.
	rec = publicSessionRequest(t, h, slug, map[string]any{"password": "correct-password"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("session: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "pv_session_"+slug {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie")
	}

	// With cookie → 200, name + owner-access-mix streams.
	rec = publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("with cookie: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var detail publicViewDetailBody
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if detail.Name != "Public" {
		t.Fatalf("name = %q, want %q", detail.Name, "Public")
	}
	if len(detail.Streams) != 2 {
		t.Fatalf("streams = %+v", detail.Streams)
	}
	for _, s := range detail.Streams {
		switch s.ID {
		case streamA:
			if !s.Accessible || s.Path == nil || *s.Path != "s-aaa111" {
				t.Fatalf("streamA (owner's own team) = %+v, want accessible with path", s)
			}
		case streamB:
			if s.Accessible || s.Path != nil {
				t.Fatalf("streamB (foreign team) = %+v, want inaccessible without path", s)
			}
		default:
			t.Fatalf("unexpected stream in public detail: %+v", s)
		}
	}

	// Playback: accessible stream → 200 with playback creds.
	rec = publicViewRequest(t, h, http.MethodPost, "/api/v1/public/views/"+slug+"/streams/"+streamA+"/playback", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("playback streamA: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var pb struct {
		WHEPURL  string `json:"whep_url"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pb); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if pb.Username != "web" || pb.Password == "" {
		t.Fatalf("playback creds = %+v", pb)
	}
	wantWHEP := "http://localhost:8889/s-aaa111/whep"
	if pb.WHEPURL != wantWHEP {
		t.Fatalf("whep_url = %q, want %q", pb.WHEPURL, wantWHEP)
	}

	// Playback: foreign (inaccessible) stream in the view → 404.
	rec = publicViewRequest(t, h, http.MethodPost, "/api/v1/public/views/"+slug+"/streams/"+streamB+"/playback", cookie)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("playback streamB: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Playback: stream not in the view at all → 404.
	rec = publicViewRequest(t, h, http.MethodPost, "/api/v1/public/views/"+slug+"/streams/"+streamNT+"/playback", cookie)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("playback absent stream: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Unpublish → subsequent GET 404s even with the still-valid old cookie.
	recDel := viewsRequest(t, h, lead1, http.MethodDelete, "/api/v1/views/"+v.ID+"/public", nil)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("unpublish: status = %d, body %q", recDel.Code, recDel.Body.String())
	}
	rec = publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("after unpublish: status = %d, body %q", rec.Code, rec.Body.String())
	}
}

// --- security fix: a public playback token must not reach the recordings
// proxy (CRITICAL 1) ---

// TestPublicPlaybackTokenCannotReachRecordings ties the two features
// together end to end: obtains a REAL token from the public playback
// endpoint (as an anonymous visitor would) and confirms it is rejected by
// the recordings proxy, but still accepted by the MediaMTX live-read hook —
// i.e. it is specifically scope-restricted, not just broken outright.
func TestPublicPlaybackTokenCannotReachRecordings(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	v := createView(t, h, lead1, "Lead view", []string{streamA})
	slug := publishView(t, h, lead1, v.ID, "correct-password")

	rec := publicSessionRequest(t, h, slug, map[string]any{"password": "correct-password"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("session: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "pv_session_"+slug {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie")
	}

	rec = publicViewRequest(t, h, http.MethodPost, "/api/v1/public/views/"+slug+"/streams/"+streamA+"/playback", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("public playback: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var pb struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &pb); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if pb.Password == "" {
		t.Fatal("empty public playback token")
	}

	// CRITICAL regression: this exact token, handed to an anonymous public
	// visitor, must not double as a way to pull streamA's recordings.
	rec = doJSON(t, h, http.MethodGet,
		"/api/v1/streams/"+streamA+"/recordings/media?start=2026-07-23T08:00:00Z&duration=60&token="+pb.Password,
		nil, nil)
	if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_token" {
		t.Fatalf("public token against recordings: status = %d, body %q, want 401 invalid_token", rec.Code, rec.Body.String())
	}

	// But it still works for live playback via the MediaMTX auth hook — the
	// whole point of a public link.
	rec = doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth",
		map[string]string{"action": "read", "path": "s-aaa111", "user": "web", "password": pb.Password, "protocol": "webrtc"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("public token against mediamtx read: status = %d, want 200", rec.Code)
	}
}

// --- security fix: a deactivated/deleted/blocked owner's public link stops
// working (IMPORTANT 2) ---

func TestPublicViewDeadOwnerBlocksAccess(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	v := createView(t, h, lead1, "Lead view", []string{streamA})
	slug := publishView(t, h, lead1, v.ID, "correct-password")

	rec := publicSessionRequest(t, h, slug, map[string]any{"password": "correct-password"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("session: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "pv_session_"+slug {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie")
	}

	// Sanity: works while the owner is active.
	if rec := publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie); rec.Code != http.StatusOK {
		t.Fatalf("before deactivation: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Block the owner (e.g. an admin deactivates their account).
	if _, err := fs.SetUserBlocked(context.Background(), "lead-1", true); err != nil {
		t.Fatalf("SetUserBlocked: %v", err)
	}
	rec = publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("blocked owner, detail: status = %d, body %q, want 404 view_not_found", rec.Code, rec.Body.String())
	}
	rec = publicViewRequest(t, h, http.MethodPost, "/api/v1/public/views/"+slug+"/streams/"+streamA+"/playback", cookie)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("blocked owner, playback: status = %d, body %q, want 404 view_not_found", rec.Code, rec.Body.String())
	}

	// Unblock but mark the account state non-active (deactivated) → still 404.
	if _, err := fs.SetUserBlocked(context.Background(), "lead-1", false); err != nil {
		t.Fatalf("SetUserBlocked unblock: %v", err)
	}
	if _, err := fs.SetUserState(context.Background(), "lead-1", "inactive"); err != nil {
		t.Fatalf("SetUserState: %v", err)
	}
	rec = publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("inactive owner, detail: status = %d, body %q, want 404 view_not_found", rec.Code, rec.Body.String())
	}
}

// --- public view link lockout: per client bucket, with a per-slug ceiling ---

// newZitadelTestServerS is newZitadelTestServer that also returns the server.
func newZitadelTestServerS(t *testing.T, fs *fakeStore) (*server, http.Handler, *authtest.Issuer) {
	t.Helper()
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = ""
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	s, h := newServer(cfg, fs, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return s, h, iss
}

// publicViewAttempt posts password to slug's session endpoint from ip.
func publicViewAttempt(h http.Handler, slug, password, ip string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/public/views/"+slug+"/session",
		strings.NewReader(`{"password":"`+password+`"}`))
	req.RemoteAddr = net.JoinHostPort(ip, "5555")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// One client that sends wrong passwords locks only itself (and its IPv6
// /64) out of the link; the audience elsewhere still opens it.
func TestPublicViewLockoutIsPerClientPrefix(t *testing.T) {
	fs := leadFixture()
	s, h, iss := newZitadelTestServerS(t, fs)
	s.pubViewRL = newRateLimiter(1000, time.Minute) // the request limit is not under test
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	v := createView(t, h, lead1, "Lead view", []string{streamA})
	slug := publishView(t, h, lead1, v.ID, "correct-password")

	for i := 1; i <= publicViewFailMax; i++ {
		ip := fmt.Sprintf("2001:db8:5:6::%x", i) // one /64
		if rec := publicViewAttempt(h, slug, "wrong", ip); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i, rec.Code)
		}
	}
	rec := publicViewAttempt(h, slug, "correct-password", "2001:db8:5:6::ffff")
	if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
		t.Fatalf("locked /64, right password: status = %d body %q, want 429 rate_limited", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") != "900" {
		t.Fatalf("Retry-After = %q, want 900", rec.Header().Get("Retry-After"))
	}
	for _, ip := range []string{"2001:db8:5:7::1", "203.0.113.20"} {
		if rec := publicViewAttempt(h, slug, "correct-password", ip); rec.Code != http.StatusNoContent {
			t.Fatalf("other client %s: status = %d body %q, want 204", ip, rec.Code, rec.Body.String())
		}
	}
}

// Wrong passwords from many clients reach the per-slug ceiling, which then
// refuses everyone, the right password included; a success clears only the
// caller's own count, never the ceiling's.
func TestPublicViewSlugCeilingCrossClient(t *testing.T) {
	fs := leadFixture()
	s, h, iss := newZitadelTestServerS(t, fs)
	const ceiling = 30 // publicViewSlugFailMax (500) scaled down: bcrypt per attempt
	s.pubViewSlugGuard = newPinGuard(ceiling, publicViewFailTTL)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	v := createView(t, h, lead1, "Lead view", []string{streamA})
	slug := publishView(t, h, lead1, v.ID, "correct-password")

	for i := 1; i < ceiling; i++ {
		if rec := publicViewAttempt(h, slug, "wrong", fmt.Sprintf("203.0.113.%d", i)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i, rec.Code)
		}
	}
	if rec := publicViewAttempt(h, slug, "correct-password", "203.0.113.1"); rec.Code != http.StatusNoContent {
		t.Fatalf("right password below the ceiling: status = %d, want 204", rec.Code)
	}
	if rec := publicViewAttempt(h, slug, "wrong", "198.51.100.1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("attempt %d: status = %d, want 401 (the success did not reset the ceiling)", ceiling, rec.Code)
	}
	for _, ip := range []string{"198.51.100.2", "203.0.113.1"} {
		rec := publicViewAttempt(h, slug, "correct-password", ip)
		if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
			t.Fatalf("after the ceiling, %s: status = %d body %q, want 429", ip, rec.Code, rec.Body.String())
		}
	}
}

// --- minor: bcrypt's 72-byte password limit is a clean 400, not a 500 ---

func TestViewPublicPasswordTooLong(t *testing.T) {
	fs := leadFixture()
	h, iss := newZitadelTestServer(t, fs)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	v := createView(t, h, lead1, "Lead view", []string{streamA})

	tooLong := strings.Repeat("a", 73)
	rec := viewsRequest(t, h, lead1, http.MethodPut, "/api/v1/views/"+v.ID+"/public",
		map[string]any{"password": tooLong})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_password" {
		t.Fatalf("73-byte password: status = %d, body %q, want 400 invalid_password", rec.Code, rec.Body.String())
	}

	exactly72 := strings.Repeat("a", 72)
	rec = viewsRequest(t, h, lead1, http.MethodPut, "/api/v1/views/"+v.ID+"/public",
		map[string]any{"password": exactly72})
	if rec.Code != http.StatusOK {
		t.Fatalf("72-byte password: status = %d, body %q, want 200", rec.Code, rec.Body.String())
	}
}

// --- security fix follow-up: static-admin-owned public links must keep
// working (the break-glass ADMIN_TOKEN identity has no users-cache row, so
// the dead-owner guard must not treat it as dead) ---

func TestPublicViewStaticAdminOwnerNoCacheRow(t *testing.T) {
	fs := leadFixture()
	h, _ := newZitadelTestServer(t, fs)

	v := createView(t, h, "test-admin-token", "Admin view", []string{streamNT})
	slug := publishView(t, h, "test-admin-token", v.ID, "correct-password")

	// Sanity check on the premise: static-admin genuinely has no cache row
	// in this fixture — that absence is exactly what previously tripped
	// the dead-owner guard.
	if _, found, _ := fs.GetUser(context.Background(), "static-admin"); found {
		t.Fatal("test fixture must not have a cache row for static-admin")
	}

	rec := publicSessionRequest(t, h, slug, map[string]any{"password": "correct-password"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("session: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "pv_session_"+slug {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie")
	}

	// Detail must be 200 (not the dead-owner 404), and streamNT (unassigned,
	// otherwise admin-only) must come back accessible: static-admin IS an
	// admin identity, so its published views expose everything it can see.
	rec = publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail: status = %d, body %q, want 200", rec.Code, rec.Body.String())
	}
	var detail publicViewDetailBody
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(detail.Streams) != 1 || !detail.Streams[0].Accessible ||
		detail.Streams[0].Path == nil || *detail.Streams[0].Path != "s-ccc333" {
		t.Fatalf("streams = %+v, want streamNT accessible with path s-ccc333", detail.Streams)
	}

	rec = publicViewRequest(t, h, http.MethodPost, "/api/v1/public/views/"+slug+"/streams/"+streamNT+"/playback", cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("playback: status = %d, body %q, want 200", rec.Code, rec.Body.String())
	}
}

// TestPublicViewCarriesNoVideoFields: the public view keeps its shape; the
// probed size and frame rate belong to the authenticated view read only, and
// a public read never asks for a probe.
func TestPublicViewCarriesNoVideoFields(t *testing.T) {
	srv, h, iss, calls := newLiveViewServer(t, leadFixture(), []string{"s-aaa111"},
		map[string]videoProbe{"s-aaa111": {Width: 1920, Height: 1080, Fps: 30}})
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	v := createView(t, h, lead1, "Public", []string{streamA})
	slug := publishView(t, h, lead1, v.ID, "correct-password")
	rec := publicSessionRequest(t, h, slug, map[string]any{"password": "correct-password"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("session: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "pv_session_"+slug {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing session cookie")
	}

	rec = publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("public view: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var body struct {
		Streams []map[string]json.RawMessage `json:"streams"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	if len(body.Streams) != 1 || string(body.Streams[0]["online"]) != "true" {
		t.Fatalf("public view = %s, want one live stream", rec.Body.String())
	}
	for _, k := range []string{"width", "height", "fps"} {
		if _, ok := body.Streams[0][k]; ok {
			t.Fatalf("public view entry has %q: %s", k, rec.Body.String())
		}
	}
	if probeRequested(srv.probes, "s-aaa111") {
		t.Fatal("the public view read asked for a probe")
	}
	if c := calls.snapshot(); len(c) != 0 {
		t.Fatalf("probes = %v, want none", c)
	}
}

// publicCookie opens a public session for slug and returns its cookie.
func publicCookie(t *testing.T, h http.Handler, slug, password string) *http.Cookie {
	t.Helper()
	rec := publicSessionRequest(t, h, slug, map[string]any{"password": password})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("session: status = %d, body %q", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "pv_session_"+slug {
			return c
		}
	}
	t.Fatal("missing session cookie")
	return nil
}

// withStreamMeta gives streamB a kind and a comment, so a test can see
// whether an inaccessible entry carries them.
func withStreamMeta(fs *fakeStore) {
	sB := fs.streamByPath["s-bbb222"]
	sB.Kind, sB.Comment = "external", "entrance camera"
	fs.streamByPath["s-bbb222"] = sB
	sA := fs.streamByPath["s-aaa111"]
	sA.Kind = "device"
	fs.streamByPath["s-aaa111"] = sA
}

// assertNoInaccessibleMetadata checks that every inaccessible entry of a
// view detail carries its id and nothing that describes the stream.
func assertNoInaccessibleMetadata(t *testing.T, body []byte, inaccessibleID string) {
	t.Helper()
	var resp struct {
		Streams []map[string]json.RawMessage `json:"streams"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("unmarshal %q: %v", body, err)
	}
	seen := false
	for _, e := range resp.Streams {
		var id string
		_ = json.Unmarshal(e["id"], &id)
		if id != inaccessibleID {
			continue
		}
		seen = true
		if string(e["accessible"]) != "false" {
			t.Fatalf("entry %s accessible = %s", id, e["accessible"])
		}
		// name stays as "": the Android app's ViewStreamEntry requires the key.
		if string(e["name"]) != `""` {
			t.Fatalf("entry %s name = %s, want \"\"", id, e["name"])
		}
		for _, k := range []string{"kind", "comment", "path"} {
			if v, ok := e[k]; ok {
				t.Fatalf("entry %s carries %q = %s", id, k, v)
			}
		}
		for _, k := range []string{"online", "stop_reason", "stop_reason_at", "width", "height", "fps"} {
			if v, ok := e[k]; ok && string(v) != "false" && string(v) != "null" {
				t.Fatalf("entry %s carries %q = %s", id, k, v)
			}
		}
	}
	if !seen {
		t.Fatalf("no entry %s in %s", inaccessibleID, body)
	}
}

// TestPublicViewHidesStreamsOfTeamsOwnerOnlyBelongsTo: a lead of team A who
// is a plain member of team B saves a view with both teams' streams and
// publishes it. Team B's stream is not public: B's leads did not publish it.
func TestPublicViewHidesStreamsOfTeamsOwnerOnlyBelongsTo(t *testing.T) {
	fs := leadFixture()
	fs.members[teamBID] = append(fs.members[teamBID], store.TeamMemberDetail{UserSub: "lead-1", Role: "member"})
	h, iss := newZitadelTestServer(t, fs)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})

	v := createView(t, h, lead1, "Both teams", []string{streamA, streamB})
	slug := publishView(t, h, lead1, v.ID, "correct-password")
	cookie := publicCookie(t, h, slug, "correct-password")

	rec := publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var detail publicViewDetailBody
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, s := range detail.Streams {
		switch s.ID {
		case streamA:
			if !s.Accessible || s.Path == nil {
				t.Fatalf("streamA (team the owner leads) = %+v, want accessible", s)
			}
		case streamB:
			if s.Accessible || s.Path != nil {
				t.Fatalf("streamB (team the owner only belongs to) = %+v, want inaccessible", s)
			}
		}
	}
	rec = publicViewRequest(t, h, http.MethodPost, "/api/v1/public/views/"+slug+"/streams/"+streamB+"/playback", cookie)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("playback streamB: status = %d, body %q", rec.Code, rec.Body.String())
	}
	// The owner still watches streamB in the authenticated view.
	rec = viewsRequest(t, h, lead1, http.MethodPost, "/api/v1/streams/"+streamB+"/playback", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("authenticated playback streamB: status = %d, body %q", rec.Code, rec.Body.String())
	}
}

// TestPublicViewDetailHidesInaccessibleMetadata: an anonymous visitor sees
// nothing about a stream the link does not show but its id.
func TestPublicViewDetailHidesInaccessibleMetadata(t *testing.T) {
	fs := leadFixture()
	withStreamMeta(fs)
	h, iss := newZitadelTestServer(t, fs)
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})

	v := createView(t, h, admin, "Public", []string{streamA, streamB})
	retargetViewOwner(fs, v.ID, "lead-1")
	slug := publishView(t, h, lead1, v.ID, "correct-password")
	cookie := publicCookie(t, h, slug, "correct-password")

	rec := publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("detail: status = %d, body %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Desk 2") || strings.Contains(rec.Body.String(), "entrance camera") {
		t.Fatalf("inaccessible stream described: %s", rec.Body.String())
	}
	assertNoInaccessibleMetadata(t, rec.Body.Bytes(), streamB)
	if !strings.Contains(rec.Body.String(), `"name":"Desk 1"`) || !strings.Contains(rec.Body.String(), `"kind":"device"`) {
		t.Fatalf("accessible stream lost its fields: %s", rec.Body.String())
	}
}

// TestStaticAdminViewGoneWithoutAdminToken: a view published as static-admin
// stops resolving once ADMIN_TOKEN is unset.
func TestStaticAdminViewGoneWithoutAdminToken(t *testing.T) {
	fs := leadFixture()
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = ""
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	_, h := newServer(cfg, fs, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	view := createView(t, h, "test-admin-token", "Admin view", []string{streamNT})
	slug := publishView(t, h, "test-admin-token", view.ID, "correct-password")
	cookie := publicCookie(t, h, slug, "correct-password")
	if rec := publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie); rec.Code != http.StatusOK {
		t.Fatalf("with ADMIN_TOKEN: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Same database, restarted without ADMIN_TOKEN.
	cfg2 := *cfg
	cfg2.AdminToken = ""
	_, h2 := newServer(&cfg2, fs, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := publicViewRequest(t, h2, http.MethodGet, "/api/v1/public/views/"+slug, cookie)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("detail without ADMIN_TOKEN: status = %d, body %q, want 404 view_not_found", rec.Code, rec.Body.String())
	}
	rec = publicViewRequest(t, h2, http.MethodPost, "/api/v1/public/views/"+slug+"/streams/"+streamNT+"/playback", cookie)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
		t.Fatalf("playback without ADMIN_TOKEN: status = %d, body %q, want 404 view_not_found", rec.Code, rec.Body.String())
	}
}
