package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// viewsRequest is a small helper for authenticated /views calls.
func viewsRequest(t *testing.T, h http.Handler, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, h, method, path, body, map[string]string{"Authorization": "Bearer " + token})
}

type viewRespBody struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	StreamCount int    `json:"stream_count"`
	CreatedAt   string `json:"created_at"`
}

type viewDetailBody struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Streams []struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		Path       *string `json:"path"`
		Online     bool    `json:"online"`
		Accessible bool    `json:"accessible"`
	} `json:"streams"`
}

func createView(t *testing.T, h http.Handler, token, name string, streamIDs []string) viewRespBody {
	t.Helper()
	rec := viewsRequest(t, h, token, http.MethodPost, "/api/v1/views",
		map[string]any{"name": name, "stream_ids": streamIDs})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create view: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var v viewRespBody
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return v
}

// --- POST /api/v1/views validation ---

func TestCreateViewValidation(t *testing.T) {
	fs := teamsFixture()
	h, iss := newZitadelTestServer(t, fs)
	member := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})

	// Empty name.
	rec := viewsRequest(t, h, member, http.MethodPost, "/api/v1/views",
		map[string]any{"name": "  ", "stream_ids": []string{streamA}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_name" {
		t.Fatalf("empty name: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Zero streams.
	rec = viewsRequest(t, h, member, http.MethodPost, "/api/v1/views",
		map[string]any{"name": "Wall", "stream_ids": []string{}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_streams" {
		t.Fatalf("zero streams: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Too many streams (17 x the same visible id would also be duplicates;
	// build 17 distinct-looking ids to hit the count check first).
	many := make([]string, 17)
	for i := range many {
		many[i] = streamA
	}
	rec = viewsRequest(t, h, member, http.MethodPost, "/api/v1/views",
		map[string]any{"name": "Wall", "stream_ids": many})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_streams" {
		t.Fatalf("17 streams: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Duplicate ids.
	rec = viewsRequest(t, h, member, http.MethodPost, "/api/v1/views",
		map[string]any{"name": "Wall", "stream_ids": []string{streamA, streamA}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_streams" {
		t.Fatalf("duplicates: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Malformed uuid.
	rec = viewsRequest(t, h, member, http.MethodPost, "/api/v1/views",
		map[string]any{"name": "Wall", "stream_ids": []string{"not-a-uuid"}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_streams" {
		t.Fatalf("malformed id: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Other team's stream → stream_not_visible.
	rec = viewsRequest(t, h, member, http.MethodPost, "/api/v1/views",
		map[string]any{"name": "Wall", "stream_ids": []string{streamA, streamB}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "stream_not_visible" {
		t.Fatalf("foreign team: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Unassigned stream is admin-only → stream_not_visible for a member.
	rec = viewsRequest(t, h, member, http.MethodPost, "/api/v1/views",
		map[string]any{"name": "Wall", "stream_ids": []string{streamNT}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "stream_not_visible" {
		t.Fatalf("null-team: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Unknown stream → stream_not_visible.
	rec = viewsRequest(t, h, member, http.MethodPost, "/api/v1/views",
		map[string]any{"name": "Wall", "stream_ids": []string{"44444444-4444-4444-4444-444444444444"}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "stream_not_visible" {
		t.Fatalf("unknown stream: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Happy path: member can save own-team streams.
	v := createView(t, h, member, "My wall", []string{streamA})
	if v.Name != "My wall" || v.StreamCount != 1 || v.ID == "" {
		t.Fatalf("created view = %+v", v)
	}

	// Admin can mix teams and unassigned streams.
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})
	v = createView(t, h, admin, "Everything", []string{streamA, streamB, streamNT})
	if v.StreamCount != 3 {
		t.Fatalf("admin view = %+v", v)
	}

	// No token → 401.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/views", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: status = %d, want 401", rec.Code)
	}
}

// --- owner scoping ---

func TestViewsOwnerScoping(t *testing.T) {
	fs := teamsFixture()
	h, iss := newZitadelTestServer(t, fs)
	member1 := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})
	member2 := iss.Mint(t, authtest.TokenOpts{Subject: "member-2"})
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})

	v := createView(t, h, member1, "Wall m1", []string{streamA})

	// The owner sees the view in the list and can fetch it.
	rec := viewsRequest(t, h, member1, http.MethodGet, "/api/v1/views", nil)
	var list struct {
		Views []viewRespBody `json:"views"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(list.Views) != 1 || list.Views[0].ID != v.ID || list.Views[0].StreamCount != 1 {
		t.Fatalf("owner list = %+v", list.Views)
	}
	if rec := viewsRequest(t, h, member1, http.MethodGet, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("owner get: status = %d", rec.Code)
	}

	// Everyone else — including admins — gets 404, and empty lists.
	for name, token := range map[string]string{"member-2": member2, "admin": admin, "static-admin": "test-admin-token"} {
		if rec := viewsRequest(t, h, token, http.MethodGet, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusNotFound || errCode(t, rec) != "view_not_found" {
			t.Fatalf("%s get foreign view: status = %d, body %q", name, rec.Code, rec.Body.String())
		}
		if rec := viewsRequest(t, h, token, http.MethodPut, "/api/v1/views/"+v.ID,
			map[string]any{"name": "taken over"}); rec.Code != http.StatusNotFound {
			t.Fatalf("%s put foreign view: status = %d", name, rec.Code)
		}
		if rec := viewsRequest(t, h, token, http.MethodDelete, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("%s delete foreign view: status = %d", name, rec.Code)
		}
		rec := viewsRequest(t, h, token, http.MethodGet, "/api/v1/views", nil)
		var l struct {
			Views []viewRespBody `json:"views"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		for _, fv := range l.Views {
			if fv.ID == v.ID {
				t.Fatalf("%s list leaks foreign view", name)
			}
		}
	}

	// The view survived all those 404s.
	if rec := viewsRequest(t, h, member1, http.MethodGet, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("owner get after foreign attempts: status = %d", rec.Code)
	}
}

// --- GET /api/v1/views/{id} detail shape ---

func TestViewDetailAccessibility(t *testing.T) {
	fs := teamsFixture()
	h, iss := newZitadelTestServer(t, fs)
	member := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})

	v := createView(t, h, member, "Wall", []string{streamA})

	getDetail := func() viewDetailBody {
		t.Helper()
		rec := viewsRequest(t, h, member, http.MethodGet, "/api/v1/views/"+v.ID, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("detail: status = %d, body %q", rec.Code, rec.Body.String())
		}
		var d viewDetailBody
		if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return d
	}

	// While the member still sees the stream: accessible with a path.
	d := getDetail()
	if d.ID != v.ID || d.Name != "Wall" || len(d.Streams) != 1 {
		t.Fatalf("detail = %+v", d)
	}
	if !d.Streams[0].Accessible || d.Streams[0].Path == nil || *d.Streams[0].Path != "s-aaa111" {
		t.Fatalf("accessible stream = %+v", d.Streams[0])
	}

	// Reassign the stream to team B → the saved view keeps the entry but it
	// becomes accessible:false with no path.
	teamB := teamBID
	if _, _, _, err := fs.SetStreamTeam(t.Context(), streamA, &teamB); err != nil {
		t.Fatalf("SetStreamTeam: %v", err)
	}
	d = getDetail()
	if len(d.Streams) != 1 {
		t.Fatalf("detail after team change = %+v", d)
	}
	got := d.Streams[0]
	if got.Accessible || got.Path != nil || got.Online {
		t.Fatalf("lost-access stream = %+v, want accessible=false without path", got)
	}
	if got.ID != streamA || got.Name != "" {
		t.Fatalf("lost-access stream = %+v, want its id and an empty name", got)
	}
}

// --- ordering + PUT / DELETE lifecycle ---

func TestViewUpdateAndDelete(t *testing.T) {
	fs := teamsFixture()
	h, _ := newZitadelTestServer(t, fs)
	adm := "test-admin-token"

	// Order of stream_ids is preserved.
	v := createView(t, h, adm, "Wall", []string{streamB, streamA})
	rec := viewsRequest(t, h, adm, http.MethodGet, "/api/v1/views/"+v.ID, nil)
	var d viewDetailBody
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(d.Streams) != 2 || d.Streams[0].ID != streamB || d.Streams[1].ID != streamA {
		t.Fatalf("stream order = %+v", d.Streams)
	}

	// Rename only (stream set untouched).
	rec = viewsRequest(t, h, adm, http.MethodPut, "/api/v1/views/"+v.ID,
		map[string]any{"name": "New name"})
	if rec.Code != http.StatusOK {
		t.Fatalf("rename: status = %d, body %q", rec.Code, rec.Body.String())
	}
	var updated viewRespBody
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if updated.Name != "New name" || updated.StreamCount != 2 {
		t.Fatalf("renamed view = %+v", updated)
	}

	// Replace streams (validation applies).
	rec = viewsRequest(t, h, adm, http.MethodPut, "/api/v1/views/"+v.ID,
		map[string]any{"stream_ids": []string{streamNT}})
	if rec.Code != http.StatusOK {
		t.Fatalf("replace streams: status = %d, body %q", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if updated.StreamCount != 1 || updated.Name != "New name" {
		t.Fatalf("view after stream replace = %+v", updated)
	}
	rec = viewsRequest(t, h, adm, http.MethodPut, "/api/v1/views/"+v.ID,
		map[string]any{"stream_ids": []string{}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_streams" {
		t.Fatalf("empty replace: status = %d, body %q", rec.Code, rec.Body.String())
	}
	rec = viewsRequest(t, h, adm, http.MethodPut, "/api/v1/views/"+v.ID,
		map[string]any{"name": ""})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_name" {
		t.Fatalf("empty rename: status = %d, body %q", rec.Code, rec.Body.String())
	}

	// Delete, then 404.
	if rec := viewsRequest(t, h, adm, http.MethodDelete, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: status = %d", rec.Code)
	}
	if rec := viewsRequest(t, h, adm, http.MethodDelete, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("delete again: status = %d, want 404", rec.Code)
	}
	if rec := viewsRequest(t, h, adm, http.MethodGet, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get after delete: status = %d, want 404", rec.Code)
	}
}

// --- GET /api/v1/views/{id}: probed size and frame rate ---

const (
	streamOffA     = "44444444-4444-4444-4444-444444444444" // team A, never live
	viewVideoAll   = "cccccccc-0000-0000-0000-000000000001" // member-1: streamA, streamB, streamNT, streamOffA
	viewVideoOff   = "cccccccc-0000-0000-0000-000000000002" // member-1: streamOffA
	viewVideoTeamB = "cccccccc-0000-0000-0000-000000000003" // member-2: streamB
)

// probeCalls counts the server's ffprobe runs per stream path.
type probeCalls struct {
	mu    sync.Mutex
	calls map[string]int
}

func (p *probeCalls) snapshot() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.calls)
}

// probeRequested reports whether a probe of path was ever asked of the cache:
// getAsync creates the entry before it returns.
func probeRequested(c *probeCache, path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.entries[path]
	return ok
}

// viewVideoFixture is teamsFixture plus streamOffA and the viewVideo* views.
func viewVideoFixture() *fakeStore {
	fs := teamsFixture()
	off := store.Stream{ID: streamOffA, Name: "Desk 4", Path: "s-ddd444", TeamID: strPtr(teamAID)}
	fs.streams = append(fs.streams, store.StreamWithDevice{Stream: off, Team: &store.TeamRef{ID: teamAID, Name: "Team A"}})
	fs.streamByPath[off.Path] = off
	now := time.Now()
	fs.views = []store.View{
		{ID: viewVideoAll, OwnerSub: "member-1", Name: "All", CreatedAt: now},
		{ID: viewVideoOff, OwnerSub: "member-1", Name: "Offline", CreatedAt: now},
		{ID: viewVideoTeamB, OwnerSub: "member-2", Name: "Team B", CreatedAt: now},
	}
	fs.viewStreams = map[string][]string{
		viewVideoAll:   {streamA, streamB, streamNT, streamOffA},
		viewVideoOff:   {streamOffA},
		viewVideoTeamB: {streamB},
	}
	return fs
}

// newLiveViewServer is newZitadelTestServer against a fake MediaMTX whose
// paths list reports livePaths ready, with a counter that grows on every
// list so they stay live; nil livePaths leaves MediaMTX unreachable. The
// server's ffprobe is a counting fake answering answers[path].
func newLiveViewServer(t *testing.T, fs *fakeStore, livePaths []string, answers map[string]videoProbe) (*server, http.Handler, *authtest.Issuer, *probeCalls) {
	t.Helper()
	var mtx *fakeLiveMTX
	if livePaths != nil {
		mtx = newFakeLiveMTX(livePaths...)
	}
	return newLiveViewServerOn(t, fs, mtx, answers)
}

// fakeLiveMTX is a MediaMTX paths list of ready paths whose counter grows on
// every list, so they stay live, each under a settable publisher source id.
type fakeLiveMTX struct {
	mu      sync.Mutex
	paths   []string
	sources map[string]string // path -> publisher source id
	counter int64
}

func newFakeLiveMTX(paths ...string) *fakeLiveMTX {
	return &fakeLiveMTX{paths: paths, sources: map[string]string{}}
}

// setSource gives path a new publisher, as a reconnect does.
func (f *fakeLiveMTX) setSource(path, id string) {
	f.mu.Lock()
	f.sources[path] = id
	f.mu.Unlock()
}

func (f *fakeLiveMTX) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v3/paths/list" {
		http.NotFound(w, r)
		return
	}
	f.mu.Lock()
	f.counter += 1000
	items := make([]string, 0, len(f.paths))
	for _, p := range f.paths {
		items = append(items, fmt.Sprintf(`{"name":%q,"ready":true,"bytesReceived":%d,"source":{"type":"rtspSource","id":%q}}`,
			p, f.counter, f.sources[p]))
	}
	f.mu.Unlock()
	fmt.Fprintf(w, `{"itemCount":%d,"pageCount":1,"items":[%s]}`, len(items), strings.Join(items, ","))
}

// newLiveViewServerOn is newLiveViewServer against mtx; nil leaves MediaMTX
// unreachable.
func newLiveViewServerOn(t *testing.T, fs *fakeStore, mtx *fakeLiveMTX, answers map[string]videoProbe) (*server, http.Handler, *authtest.Issuer, *probeCalls) {
	t.Helper()
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = ""
	if mtx != nil {
		srv := httptest.NewServer(mtx)
		t.Cleanup(srv.Close)
		cfg.MediaMTXAPIURL = srv.URL
	}
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	srv, h := newServer(cfg, fs, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	pc := &probeCalls{calls: map[string]int{}}
	srv.probes.probe = func(rtspURL string) (videoProbe, error) {
		u, err := url.Parse(rtspURL)
		if err != nil {
			return videoProbe{}, err
		}
		path := strings.TrimPrefix(u.Path, "/")
		pc.mu.Lock()
		pc.calls[path]++
		pc.mu.Unlock()
		return answers[path], nil
	}
	return srv, h, iss, pc
}

// viewStreamsRaw reads GET /views/{id} and returns each stream entry's raw
// JSON and its keys, by stream id.
func viewStreamsRaw(t *testing.T, h http.Handler, token, viewID string) (map[string]string, map[string]map[string]json.RawMessage) {
	t.Helper()
	rec := viewsRequest(t, h, token, http.MethodGet, "/api/v1/views/"+viewID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("view %s: status = %d, body %q", viewID, rec.Code, rec.Body.String())
	}
	var body struct {
		Streams []json.RawMessage `json:"streams"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
	}
	raw := map[string]string{}
	fields := map[string]map[string]json.RawMessage{}
	for _, e := range body.Streams {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(e, &m); err != nil {
			t.Fatalf("unmarshal entry %s: %v", e, err)
		}
		var id string
		_ = json.Unmarshal(m["id"], &id)
		raw[id], fields[id] = string(e), m
	}
	return raw, fields
}

// videoJSON renders an entry's width, height and fps, "" for a missing key.
func videoJSON(m map[string]json.RawMessage) string {
	var parts []string
	for _, k := range []string{"width", "height", "fps"} {
		v, ok := m[k]
		if !ok {
			return ""
		}
		parts = append(parts, k+"="+string(v))
	}
	return strings.Join(parts, " ")
}

const videoNull = "width=null height=null fps=null"

func TestViewDetailVideoFieldsAreNullWhenNotLive(t *testing.T) {
	t.Run("offline stream", func(t *testing.T) {
		srv, h, iss, calls := newLiveViewServer(t, viewVideoFixture(), []string{"s-aaa111"},
			map[string]videoProbe{"s-ddd444": {Width: 1920, Height: 1080, Fps: 30}})
		member := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})

		raw, fields := viewStreamsRaw(t, h, member, viewVideoOff)
		const want = `{"id":"44444444-4444-4444-4444-444444444444","name":"Desk 4","kind":"","comment":"","path":"s-ddd444",` +
			`"online":false,"stop_reason":null,"stop_reason_at":null,"accessible":true,"width":null,"height":null,"fps":null}`
		if raw[streamOffA] != want {
			t.Fatalf("offline entry = %s\nwant            %s", raw[streamOffA], want)
		}
		if got := videoJSON(fields[streamOffA]); got != videoNull {
			t.Fatalf("offline entry video = %q", got)
		}
		if probeRequested(srv.probes, "s-ddd444") {
			t.Fatal("the view read asked for a probe of an offline stream")
		}
		if c := calls.snapshot(); len(c) != 0 {
			t.Fatalf("probes = %v, want none", c)
		}
	})

	t.Run("MediaMTX unreachable", func(t *testing.T) {
		srv, h, iss, calls := newLiveViewServer(t, viewVideoFixture(), nil, nil)
		member := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})

		_, fields := viewStreamsRaw(t, h, member, viewVideoAll)
		for id, m := range fields {
			if got := videoJSON(m); got != videoNull {
				t.Fatalf("%s video = %q, want %q", id, got, videoNull)
			}
		}
		for _, p := range []string{"s-aaa111", "s-bbb222", "s-ccc333", "s-ddd444"} {
			if probeRequested(srv.probes, p) {
				t.Fatalf("the view read asked for a probe of %s with liveness unknown", p)
			}
		}
		if c := calls.snapshot(); len(c) != 0 {
			t.Fatalf("probes = %v, want none", c)
		}
	})
}

// TestViewDetailVideoFieldsForLiveAccessibleStreams: a live stream the caller
// can see gets null on the read that starts the probe and the probed values
// on a later read; a live stream the caller cannot see gets null and no
// probe, also once a caller who can see it has filled the cache.
func TestViewDetailVideoFieldsForLiveAccessibleStreams(t *testing.T) {
	srv, h, iss, calls := newLiveViewServer(t, viewVideoFixture(), []string{"s-aaa111", "s-bbb222", "s-ccc333"},
		map[string]videoProbe{
			"s-aaa111": {Width: 1920, Height: 1080, Fps: 30},
			"s-bbb222": {Width: 1280, Height: 720, Fps: 60000.0 / 1001},
			"s-ccc333": {Width: 640, Height: 480, Fps: 25},
		})
	member1 := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})
	member2 := iss.Mint(t, authtest.TokenOpts{Subject: "member-2"})

	raw, fields := viewStreamsRaw(t, h, member1, viewVideoAll)
	if string(fields[streamA]["online"]) != "true" {
		t.Fatalf("streamA entry = %s, want online", raw[streamA])
	}
	for _, id := range []string{streamA, streamB, streamNT, streamOffA} {
		if got := videoJSON(fields[id]); got != videoNull {
			t.Fatalf("first read: %s video = %q, want %q", id, got, videoNull)
		}
	}
	const wantB = `{"id":"22222222-2222-2222-2222-222222222222","name":"",` +
		`"online":false,"stop_reason":null,"stop_reason_at":null,"accessible":false,"width":null,"height":null,"fps":null}`
	if raw[streamB] != wantB {
		t.Fatalf("inaccessible entry = %s\nwant                 %s", raw[streamB], wantB)
	}
	for _, p := range []string{"s-bbb222", "s-ccc333", "s-ddd444"} {
		if probeRequested(srv.probes, p) {
			t.Fatalf("member-1's read asked for a probe of %s", p)
		}
	}
	waitUntil(t, "probe of s-aaa111", func() bool { return probeSettled(srv.probes, "s-aaa111") })

	_, fields = viewStreamsRaw(t, h, member1, viewVideoAll)
	if got := videoJSON(fields[streamA]); got != "width=1920 height=1080 fps=30" {
		t.Fatalf("second read: streamA video = %q", got)
	}

	// member-2 sees streamB: its read probes it.
	_, fields = viewStreamsRaw(t, h, member2, viewVideoTeamB)
	if got := videoJSON(fields[streamB]); got != videoNull {
		t.Fatalf("member-2 first read: streamB video = %q", got)
	}
	waitUntil(t, "probe of s-bbb222", func() bool { return probeSettled(srv.probes, "s-bbb222") })
	_, fields = viewStreamsRaw(t, h, member2, viewVideoTeamB)
	if got := videoJSON(fields[streamB]); got != "width=1280 height=720 fps=59.94005994005994" {
		t.Fatalf("member-2 second read: streamB video = %q", got)
	}

	// The cached streamB values stay hidden from member-1.
	raw, _ = viewStreamsRaw(t, h, member1, viewVideoAll)
	if raw[streamB] != wantB {
		t.Fatalf("inaccessible entry with a cached probe = %s\nwant %s", raw[streamB], wantB)
	}
	if c := calls.snapshot(); !maps.Equal(c, map[string]int{"s-aaa111": 1, "s-bbb222": 1}) {
		t.Fatalf("probes = %v, want s-aaa111 and s-bbb222 once each", c)
	}
}

// TestViewDetailConcurrentReadsStartOneProbePerStream: concurrent view reads
// answer at once while the probes run, and together start one probe per live
// stream.
func TestViewDetailConcurrentReadsStartOneProbePerStream(t *testing.T) {
	live := []string{"s-aaa111", "s-bbb222", "s-ccc333"}
	srv, h, iss, calls := newLiveViewServer(t, viewVideoFixture(), live, map[string]videoProbe{
		"s-aaa111": {Width: 1920, Height: 1080, Fps: 30},
		"s-bbb222": {Width: 1280, Height: 720, Fps: 30},
		"s-ccc333": {Width: 640, Height: 480, Fps: 25},
	})
	counted := srv.probes.probe
	release := make(chan struct{})
	srv.probes.probe = func(rtspURL string) (videoProbe, error) {
		v, err := counted(rtspURL)
		<-release
		return v, err
	}
	// An admin sees every stream of the view: three live, streamOffA offline.
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "member-1", Roles: []string{"admin"}})

	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := viewsRequest(t, h, admin, http.MethodGet, "/api/v1/views/"+viewVideoAll, nil)
			var body struct {
				Streams []map[string]json.RawMessage `json:"streams"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); rec.Code != http.StatusOK || err != nil {
				t.Errorf("read: status = %d, body %q, err %v", rec.Code, rec.Body.String(), err)
				return
			}
			online := 0
			for _, e := range body.Streams {
				if string(e["online"]) == "true" {
					online++
				}
				if got := videoJSON(e); got != videoNull {
					t.Errorf("read while probing: %s video = %q, want %q", e["id"], got, videoNull)
				}
			}
			if online != len(live) {
				t.Errorf("read: %d live entries, want %d", online, len(live))
			}
		}()
	}
	wg.Wait() // every read answered with every probe still blocked
	close(release)
	for _, p := range live {
		waitUntil(t, "probe of "+p, func() bool { return probeSettled(srv.probes, p) })
	}
	if c := calls.snapshot(); !maps.Equal(c, map[string]int{"s-aaa111": 1, "s-bbb222": 1, "s-ccc333": 1}) {
		t.Fatalf("probes = %v, want each live stream once", c)
	}
	if probeRequested(srv.probes, "s-ddd444") {
		t.Fatal("a probe of the offline stream was asked for")
	}
	_, fields := viewStreamsRaw(t, h, admin, viewVideoAll)
	if got := videoJSON(fields[streamNT]); got != "width=640 height=480 fps=25" {
		t.Fatalf("after the probes: streamNT video = %q", got)
	}
}

// TestServerProbesCheckTheLivenessSnapshot: the server's probe cache asks the
// liveness snapshot before each run.
func TestServerProbesCheckTheLivenessSnapshot(t *testing.T) {
	srv, h, iss, _ := newLiveViewServer(t, viewVideoFixture(), []string{"s-aaa111"}, nil)
	if srv.probes.session == nil {
		t.Fatal("probe cache has no liveness check")
	}
	viewStreamsRaw(t, h, iss.Mint(t, authtest.TokenOpts{Subject: "member-1"}), viewVideoOff)
	if start, live := srv.probes.session("s-aaa111"); !live || start.IsZero() {
		t.Fatalf("live path s-aaa111: session = %v live=%v", start, live)
	}
	if _, live := srv.probes.session("s-ddd444"); live {
		t.Fatal("offline path s-ddd444 reported live")
	}
}

// TestViewDetailDropsAnEarlierPublishersProbe: after a publisher reconnects
// within the cache period, the view read and the stats drop the previous
// session's size and frame rate, request one probe, and then carry the new
// values.
func TestViewDetailDropsAnEarlierPublishersProbe(t *testing.T) {
	mtx := newFakeLiveMTX("s-aaa111")
	mtx.setSource("s-aaa111", "pub-1")
	srv, h, iss, calls := newLiveViewServerOn(t, viewVideoFixture(), mtx, nil)
	var mu sync.Mutex
	answer := videoProbe{Width: 756, Height: 378, Fps: 15}
	hold := make(chan struct{})
	close(hold) // not held until the reconnect
	counted := srv.probes.probe
	srv.probes.probe = func(rtspURL string) (videoProbe, error) {
		_, err := counted(rtspURL)
		mu.Lock()
		v, wait := answer, hold
		mu.Unlock()
		<-wait
		return v, err
	}
	member := iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})
	adminHdr := map[string]string{"Authorization": "Bearer test-admin-token"}
	statsA := func() string {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, "/api/v1/streams/stats", nil, adminHdr)
		var body struct {
			Stats map[string]map[string]json.RawMessage `json:"stats"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("stats: status = %d, body %q, err %v", rec.Code, rec.Body.String(), err)
		}
		a := body.Stats[streamA]
		return "resolution=" + string(a["resolution"]) + " fps=" + string(a["fps"])
	}

	viewStreamsRaw(t, h, member, viewVideoOff) // warms liveness
	start1, _ := srv.probes.session("s-aaa111")
	_, fields := viewStreamsRaw(t, h, member, viewVideoAll)
	if got := videoJSON(fields[streamA]); got != videoNull {
		t.Fatalf("first read: %q", got)
	}
	waitUntil(t, "first probe", func() bool { return probeSettled(srv.probes, "s-aaa111") })
	_, fields = viewStreamsRaw(t, h, member, viewVideoAll)
	if got := videoJSON(fields[streamA]); got != "width=756 height=378 fps=15" {
		t.Fatalf("second read: %q", got)
	}

	// The phone reconnects at another size, well within probeOKTTL.
	mu.Lock()
	answer, hold = videoProbe{Width: 1920, Height: 1080, Fps: 60}, make(chan struct{})
	release := hold
	mu.Unlock()
	mtx.setSource("s-aaa111", "pub-2")
	waitUntil(t, "liveness sees the new publisher", func() bool {
		start, live := srv.probes.session("s-aaa111")
		return live && start.After(start1)
	})

	_, fields = viewStreamsRaw(t, h, member, viewVideoAll)
	if got := videoJSON(fields[streamA]); got != videoNull {
		t.Fatalf("read after the reconnect: %q, want %q", got, videoNull)
	}
	if got := statsA(); got != "resolution=null fps=null" {
		t.Fatalf("stats after the reconnect: %s", got)
	}
	waitUntil(t, "probe of the new publisher", func() bool { return calls.snapshot()["s-aaa111"] == 2 })
	close(release)
	waitUntil(t, "new probe settled", func() bool { return probeSettled(srv.probes, "s-aaa111") })

	_, fields = viewStreamsRaw(t, h, member, viewVideoAll)
	if got := videoJSON(fields[streamA]); got != "width=1920 height=1080 fps=60" {
		t.Fatalf("read after the new probe: %q", got)
	}
	if got := statsA(); got != `resolution="1920x1080" fps=60` {
		t.Fatalf("stats after the new probe: %s", got)
	}
	if n := calls.snapshot()["s-aaa111"]; n != 2 {
		t.Fatalf("s-aaa111 probed %d times, want 2 (one per publisher)", n)
	}
}
