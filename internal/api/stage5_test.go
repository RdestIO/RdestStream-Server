package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
)

// newStage5Server is newZitadelTestServer with a configurable MediaMTX
// playback server URL (an httptest fake in these tests).
func newStage5Server(t *testing.T, fs *fakeStore, playbackURL string) (http.Handler, *authtest.Issuer) {
	t.Helper()
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = ""
	if playbackURL != "" {
		cfg.MediaMTXPlaybackURL = playbackURL
	}
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	return New(cfg, fs, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil))), iss
}

// --- PATCH /api/v1/admin/streams/{id} record_enabled ---

func TestPatchStreamRecordEnabled(t *testing.T) {
	fs := teamsFixture()
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	type patchResp struct {
		ID            string `json:"id"`
		RecordEnabled bool   `json:"record_enabled"`
		Team          *struct {
			ID string `json:"id"`
		} `json:"team"`
	}

	// Enable recording only: team assignment must be preserved in response.
	rec := doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamA,
		map[string]any{"record_enabled": true}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var pr patchResp
	if err := json.Unmarshal(rec.Body.Bytes(), &pr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !pr.RecordEnabled || pr.Team == nil || pr.Team.ID != teamAID {
		t.Fatalf("record-only patch = %+v (body %q)", pr, rec.Body.String())
	}

	// Team-only patch must not reset record_enabled.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamA,
		map[string]any{"team_id": teamBID}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	pr = patchResp{}
	if err := json.Unmarshal(rec.Body.Bytes(), &pr); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !pr.RecordEnabled || pr.Team == nil || pr.Team.ID != teamBID {
		t.Fatalf("team-only patch = %+v (body %q)", pr, rec.Body.String())
	}

	// Disable again.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamA,
		map[string]any{"record_enabled": false}, adm)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"record_enabled":true`) {
		t.Fatalf("disable: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Empty patch → 400.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamA,
		map[string]any{}, adm)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_request" {
		t.Fatalf("empty patch: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Unknown stream → 404.
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/44444444-4444-4444-4444-444444444444",
		map[string]any{"record_enabled": true}, adm)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("unknown stream: status=%d body=%q", rec.Code, rec.Body.String())
	}
}

// --- GET /api/v1/streams/{id}/recordings ---

func TestRecordingsList(t *testing.T) {
	// Fake MediaMTX playback server: /list for the known path returns two
	// unordered segments; anything else 404s (no recordings).
	playback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/list" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("path") != "s-aaa111" {
			// mediamtx 1.19.3 answers 400 for paths with no recordings dir.
			http.Error(w, "lstat /recordings/x: no such file or directory", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"start": "2026-07-23T08:00:00.123456+02:00", "duration": 61.5, "url": "ignored"},
			{"start": "2026-07-23T09:30:00Z", "duration": 12, "url": "ignored"}
		]`))
	}))
	defer playback.Close()

	fs := teamsFixture()
	h, iss := newStage5Server(t, fs, playback.URL)
	member := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})}

	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams/"+streamA+"/recordings", nil, member)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Recordings []struct {
			Start           string  `json:"start"`
			DurationSeconds float64 `json:"duration_seconds"`
		} `json:"recordings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Recordings) != 2 {
		t.Fatalf("recordings = %+v", resp.Recordings)
	}
	// Sorted newest first, timestamps normalized to UTC RFC 3339.
	if resp.Recordings[0].Start != "2026-07-23T09:30:00Z" || resp.Recordings[0].DurationSeconds != 12 {
		t.Fatalf("recordings[0] = %+v", resp.Recordings[0])
	}
	if resp.Recordings[1].Start != "2026-07-23T06:00:00.123456Z" || resp.Recordings[1].DurationSeconds != 61.5 {
		t.Fatalf("recordings[1] = %+v", resp.Recordings[1])
	}

	// Path without recordings (MediaMTX 404) → empty list, 200.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/streams/"+streamNT+"/recordings", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"recordings":[]`) {
		t.Fatalf("empty list: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Team visibility: member-1 must not list recordings of team B's stream,
	// nor of the unassigned stream.
	for _, id := range []string{streamB, streamNT} {
		rec = doJSON(t, h, http.MethodGet, "/api/v1/streams/"+id+"/recordings", nil, member)
		if rec.Code != http.StatusForbidden || errCode(t, rec) != "not_team_member" {
			t.Fatalf("stream %s: status=%d body=%q, want 403 not_team_member", id, rec.Code, rec.Body.String())
		}
	}

	// Unknown stream → 404; no auth → 401.
	rec = doJSON(t, h, http.MethodGet, "/api/v1/streams/44444444-4444-4444-4444-444444444444/recordings", nil, member)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown stream: status=%d", rec.Code)
	}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/streams/"+streamA+"/recordings", nil, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: status=%d", rec.Code)
	}
}

func TestRecordingsListPlaybackUnavailable(t *testing.T) {
	fs := teamsFixture()
	h := newTestServer(fs) // playback URL unreachable (127.0.0.1:1)
	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams/"+streamA+"/recordings", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusBadGateway || errCode(t, rec) != "playback_unavailable" {
		t.Fatalf("status=%d body=%q, want 502 playback_unavailable", rec.Code, rec.Body.String())
	}
}

// --- GET /api/v1/streams/{id}/recordings/media ---

func TestRecordingMediaProxy(t *testing.T) {
	const (
		start    = "2026-07-23T08:00:00.123456Z"
		body     = "\x00\x00\x00\x18ftypisom-fake-mp4-payload"
		rangeHdr = "bytes=0-1023"
	)
	var lastUpstream struct {
		mu    sync.Mutex
		query string
		rng   string
	}
	playback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/get" {
			http.NotFound(w, r)
			return
		}
		lastUpstream.mu.Lock()
		lastUpstream.query = r.URL.RawQuery
		lastUpstream.rng = r.Header.Get("Range")
		lastUpstream.mu.Unlock()
		if r.URL.Query().Get("start") == "2000-01-01T00:00:00Z" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", "bytes 0-1023/4096")
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer playback.Close()

	fs := teamsFixture()
	h, _ := newStage5Server(t, fs, playback.URL)

	token := auth.SignPlaybackToken("test-playback-secret", "s-aaa111", auth.PlaybackScopeAll, time.Now().Add(time.Minute))
	mediaURL := func(tok, st, dur string) string {
		return "/api/v1/streams/" + streamA + "/recordings/media?start=" + st + "&duration=" + dur + "&token=" + tok
	}

	// Plain fetch: 200, Content-Type passed through, body intact.
	rec := doJSON(t, h, http.MethodGet, mediaURL(token, start, "61.5"), nil, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != body {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "video/mp4" {
		t.Fatalf("Content-Type = %q", ct)
	}
	lastUpstream.mu.Lock()
	q := lastUpstream.query
	lastUpstream.mu.Unlock()
	for _, want := range []string{"path=s-aaa111", "duration=61.5", "format=mp4"} {
		if !strings.Contains(q, want) {
			t.Fatalf("upstream query %q missing %q", q, want)
		}
	}

	// Range request: header forwarded upstream, 206 + Content-Range back.
	rec = doJSON(t, h, http.MethodGet, mediaURL(token, start, "61.5"), nil,
		map[string]string{"Range": rangeHdr})
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("range: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if cr := rec.Header().Get("Content-Range"); cr != "bytes 0-1023/4096" {
		t.Fatalf("Content-Range = %q", cr)
	}
	lastUpstream.mu.Lock()
	rng := lastUpstream.rng
	lastUpstream.mu.Unlock()
	if rng != rangeHdr {
		t.Fatalf("upstream Range = %q, want %q", rng, rangeHdr)
	}

	// Bad tokens → 401 invalid_token. This includes a well-formed,
	// correctly-signed, unexpired token for the right path — but scoped
	// "live" (the kind issued to anonymous public-view visitors): the
	// recordings proxy requires scope "all" and must reject it (security
	// fix — a public link's playback token must not double as a way to pull
	// historical recordings).
	expired := auth.SignPlaybackToken("test-playback-secret", "s-aaa111", auth.PlaybackScopeAll, time.Now().Add(-time.Minute))
	otherPath := auth.SignPlaybackToken("test-playback-secret", "s-bbb222", auth.PlaybackScopeAll, time.Now().Add(time.Minute))
	liveScoped := auth.SignPlaybackToken("test-playback-secret", "s-aaa111", auth.PlaybackScopeLive, time.Now().Add(time.Minute))
	for name, tok := range map[string]string{
		"garbage": "garbage", "expired": expired, "other path": otherPath, "empty": "",
		"live-scoped (public link token)": liveScoped,
	} {
		rec = doJSON(t, h, http.MethodGet, mediaURL(tok, start, "61.5"), nil, nil)
		if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "invalid_token" {
			t.Fatalf("%s token: status=%d body=%q, want 401 invalid_token", name, rec.Code, rec.Body.String())
		}
	}

	// Invalid params → 400.
	rec = doJSON(t, h, http.MethodGet, mediaURL(token, "not-a-time", "61.5"), nil, nil)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_start" {
		t.Fatalf("bad start: status=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, mediaURL(token, start, "-5"), nil, nil)
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_duration" {
		t.Fatalf("bad duration: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Recording gone upstream → 404 recording_not_found.
	rec = doJSON(t, h, http.MethodGet, mediaURL(token, "2000-01-01T00:00:00Z", "61.5"), nil, nil)
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
		t.Fatalf("upstream 404: status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestRecordingMediaPlaybackUnavailable(t *testing.T) {
	fs := teamsFixture()
	h := newTestServer(fs) // playback URL unreachable
	token := auth.SignPlaybackToken("test-playback-secret", "s-aaa111", auth.PlaybackScopeAll, time.Now().Add(time.Minute))
	rec := doJSON(t, h, http.MethodGet,
		"/api/v1/streams/"+streamA+"/recordings/media?start=2026-07-23T08:00:00Z&duration=60&token="+token, nil, nil)
	if rec.Code != http.StatusBadGateway || errCode(t, rec) != "playback_unavailable" {
		t.Fatalf("status=%d body=%q, want 502 playback_unavailable", rec.Code, rec.Body.String())
	}
}

// --- Reconciler ---

// fakeMTXConfigAPI models the MediaMTX v3 config/paths API: an in-memory set
// of explicit path configs plus the static all_others, counting mutations.
type fakeMTXConfigAPI struct {
	mu        sync.Mutex
	paths     map[string]bool // name -> record flag
	mutations int
}

func (f *fakeMTXConfigAPI) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v3/config/paths/list":
			type item struct {
				Name   string `json:"name"`
				Record bool   `json:"record"`
			}
			items := []item{{Name: "all_others", Record: false}}
			for name, rec := range f.paths {
				items = append(items, item{Name: name, Record: rec})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"itemCount": len(items), "items": items})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v3/config/paths/add/"):
			name := strings.TrimPrefix(r.URL.Path, "/v3/config/paths/add/")
			if _, exists := f.paths[name]; exists || name == "all_others" {
				http.Error(w, "already exists", http.StatusBadRequest)
				return
			}
			var body struct {
				Record bool `json:"record"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.paths[name] = body.Record
			f.mutations++
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/v3/config/paths/patch/"):
			name := strings.TrimPrefix(r.URL.Path, "/v3/config/paths/patch/")
			if _, exists := f.paths[name]; !exists {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			var body struct {
				Record bool `json:"record"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.paths[name] = body.Record
			f.mutations++
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v3/config/paths/delete/"):
			name := strings.TrimPrefix(r.URL.Path, "/v3/config/paths/delete/")
			if _, exists := f.paths[name]; !exists {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			delete(f.paths, name)
			f.mutations++
		default:
			http.NotFound(w, r)
		}
	})
}

func TestReconcilerIdempotency(t *testing.T) {
	fake := &fakeMTXConfigAPI{paths: map[string]bool{
		"s-stale1": true,  // leftover: recording no longer enabled
		"s-aaa111": false, // exists but record flag drifted to false
	}}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	fs := teamsFixture()
	// Desired: streamA and streamB record-enabled.
	for _, id := range []string{streamA, streamB} {
		if _, _, found, err := fs.SetStreamRecordEnabled(context.Background(), id, true); err != nil || !found {
			t.Fatalf("fixture SetStreamRecordEnabled(%s): found=%v err=%v", id, found, err)
		}
	}

	rc := newReconciler(fs, newMTXClient(srv.URL, ""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := rc.reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	fake.mu.Lock()
	want := map[string]bool{"s-aaa111": true, "s-bbb222": true}
	if len(fake.paths) != len(want) {
		t.Fatalf("paths after reconcile = %v, want %v", fake.paths, want)
	}
	for name, rec := range want {
		if fake.paths[name] != rec {
			t.Fatalf("paths after reconcile = %v, want %v", fake.paths, want)
		}
	}
	mutationsAfterFirst := fake.mutations // stale delete + patch + add = 3
	if mutationsAfterFirst != 3 {
		t.Fatalf("mutations after first reconcile = %d, want 3", mutationsAfterFirst)
	}
	fake.mu.Unlock()

	// Second run: nothing to do, zero mutations.
	if err := rc.reconcile(context.Background()); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.mutations != mutationsAfterFirst {
		t.Fatalf("second reconcile mutated state: %d -> %d", mutationsAfterFirst, fake.mutations)
	}
}

func TestReconcilerKickOnPatch(t *testing.T) {
	fake := &fakeMTXConfigAPI{paths: map[string]bool{}}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	fs := teamsFixture()
	cfg := testConfig()
	cfg.MediaMTXAPIURL = srv.URL
	h := New(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	rec := doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+streamA,
		map[string]any{"record_enabled": true},
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}

	// The reconciler runs asynchronously; poll briefly.
	deadline := time.Now().Add(3 * time.Second)
	for {
		fake.mu.Lock()
		enabled := fake.paths["s-aaa111"]
		fake.mu.Unlock()
		if enabled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("mediamtx path config not applied after PATCH; paths=%v", fake.paths)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
