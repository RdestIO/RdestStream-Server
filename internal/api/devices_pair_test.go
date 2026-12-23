package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/config"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// UnpairStreamDevice models the store's team-scoped unpair: the stream must
// be in teamID and deleteFound says whether a device is paired. It rotates
// the stream's password in streamByPath.
func (f *fakeStore) UnpairStreamDevice(_ context.Context, streamID, teamID, newPublishPass string) (string, string, bool, error) {
	f.recordCall("UnpairStreamDevice")
	f.streamsMu.Lock()
	defer f.streamsMu.Unlock()
	for path, st := range f.streamByPath {
		if st.ID != streamID {
			continue
		}
		if st.TeamID == nil || *st.TeamID != teamID || !f.deleteFound {
			return "", "", false, nil
		}
		st.PublishPass = newPublishPass
		f.streamByPath[path] = st
		f.deleteFound = false
		return path, "dddddddd-0000-0000-0000-00000000dev1", true, nil
	}
	return "", "", false, nil
}

// pairFrom posts a pairing request with the given peer address and
// X-Forwarded-For ("" = none).
func pairFrom(t *testing.T, h http.Handler, pin, remoteAddr, xff string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/pair", strings.NewReader(`{"pin":"`+pin+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// After pairFailMax failed redemptions within pairFailWindow one address
// key gets 429 without reaching the store; other addresses are unaffected.
func TestPairPerAddressFailureCap(t *testing.T) {
	fs := &fakeStore{redeemErr: store.ErrPinNotFound}
	s, h := newKickServer(t, testConfig(), fs, nil)
	s.rl = newRateLimiter(1000, time.Minute) // the request limit is not under test

	for i := 0; i < pairFailMax; i++ {
		if rec := pairFrom(t, h, "123456", "198.51.100.7:4000", ""); rec.Code != http.StatusNotFound {
			t.Fatalf("failure %d: status = %d, want 404", i+1, rec.Code)
		}
	}
	rec := pairFrom(t, h, "123456", "198.51.100.7:4000", "")
	if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
		t.Fatalf("after %d failures: status = %d body %q, want 429 rate_limited", pairFailMax, rec.Code, rec.Body.String())
	}
	if ra, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || ra < 1 || ra > int(pairFailWindow/time.Second) {
		t.Fatalf("Retry-After = %q, want 1..%d seconds", rec.Header().Get("Retry-After"), int(pairFailWindow/time.Second))
	}
	if len(fs.redeemedPins) != pairFailMax {
		t.Fatalf("store calls = %d, want %d (the capped request never reaches the store)", len(fs.redeemedPins), pairFailMax)
	}
	if rec := pairFrom(t, h, "123456", "198.51.100.8:4000", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("another address: status = %d, want 404", rec.Code)
	}
}

// An IPv6 client cannot escape the per-address cap by moving inside its /64.
func TestPairPerAddressFailureCapFoldsIPv6(t *testing.T) {
	fs := &fakeStore{redeemErr: store.ErrPinNotFound}
	s, h := newKickServer(t, testConfig(), fs, nil)
	s.rl = newRateLimiter(1000, time.Minute)
	for i := 0; i < pairFailMax; i++ {
		addr := "[2001:db8:1:2::" + strconv.FormatInt(int64(i+1), 16) + "]:4000"
		if rec := pairFrom(t, h, "123456", addr, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("failure %d from %s: status = %d, want 404", i+1, addr, rec.Code)
		}
	}
	if rec := pairFrom(t, h, "123456", "[2001:db8:1:2:ffff::1]:4000", ""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("same /64: status = %d, want 429", rec.Code)
	}
	if rec := pairFrom(t, h, "123456", "[2001:db8:1:3::1]:4000", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("next /64: status = %d, want 404", rec.Code)
	}
}

// A PIN past its attempt cap answers 410 pin_expired, which the app already
// shows as "ask for a new one".
func TestPairExhaustedPin(t *testing.T) {
	h := newTestServer(&fakeStore{redeemErr: store.ErrPinExhausted})
	rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "123456"}, nil)
	if rec.Code != http.StatusGone || errCode(t, rec) != "pin_expired" {
		t.Fatalf("status=%d body=%q, want 410 pin_expired", rec.Code, rec.Body.String())
	}
}

// The per-PIN guard is gone: the store's per-PIN attempt count replaces it,
// so repeated guesses of one value are not refused by the handler.
func TestPairNoHandlerPerPinGuard(t *testing.T) {
	fs := &fakeStore{redeemErr: store.ErrPinNotFound}
	s, h := newKickServer(t, testConfig(), fs, nil)
	s.rl = newRateLimiter(1000, time.Minute)
	for i := 0; i < 25; i++ {
		addr := "198.51.100." + strconv.Itoa(10+i) + ":4000"
		if rec := pairFrom(t, h, "123456", addr, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("attempt %d: status = %d, want 404 (the store decides)", i+1, rec.Code)
		}
	}
}

// --- trusted proxy and client address ---

// staticLookup resolves host names from a fixed table.
func staticLookup(table map[string][]string) func(context.Context, string) ([]netip.Addr, error) {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, a := range table[strings.TrimSuffix(host, ".")] {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}

// In the bundled stack TRUSTED_PROXIES names the Caddy service: the pairing
// limiter keys requests by the client address Caddy reports, and another
// container on the same network cannot set it.
func TestPairLimiterSeesClientBehindTrustedProxy(t *testing.T) {
	fs := &fakeStore{redeemErr: store.ErrPinNotFound}
	s, h := newKickServer(t, testConfig(), fs, nil)
	s.rl = newRateLimiter(1000, time.Minute)
	tp, err := newTrustedProxies("caddy", staticLookup(map[string][]string{"caddy": {"172.30.0.10"}}), s.log)
	if err != nil {
		t.Fatalf("newTrustedProxies: %v", err)
	}
	tp.refresh(context.Background())
	s.proxies = tp

	const caddy, mediamtx = "172.30.0.10:41000", "172.30.0.11:41000"
	for i := 0; i < pairFailMax; i++ {
		if rec := pairFrom(t, h, "123456", caddy, "203.0.113.50"); rec.Code != http.StatusNotFound {
			t.Fatalf("failure %d: status = %d, want 404", i+1, rec.Code)
		}
	}
	if rec := pairFrom(t, h, "123456", caddy, "203.0.113.50"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("client 203.0.113.50 after the cap: status = %d, want 429", rec.Code)
	}
	if rec := pairFrom(t, h, "123456", caddy, "203.0.113.51"); rec.Code != http.StatusNotFound {
		t.Fatalf("another client behind Caddy: status = %d, want 404 (own bucket)", rec.Code)
	}
	// Another private peer is not the proxy: its X-Forwarded-For is ignored
	// and it is keyed by its own address.
	for i := 0; i < pairFailMax; i++ {
		if rec := pairFrom(t, h, "123456", mediamtx, "203.0.113."+strconv.Itoa(60+i)); rec.Code != http.StatusNotFound {
			t.Fatalf("untrusted peer failure %d: status = %d, want 404", i+1, rec.Code)
		}
	}
	if rec := pairFrom(t, h, "123456", mediamtx, "203.0.113.99"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("untrusted peer with a fresh X-Forwarded-For: status = %d, want 429 (keyed by the peer)", rec.Code)
	}
}

// --- re-pairing: rotation and kick ---

// fakeKickMTX is a MediaMTX API whose path holds a publisher session with a
// creation time; kicks are recorded and drop the session.
type fakeKickMTX struct {
	mu      sync.Mutex
	path    string
	id      string
	created time.Time
	kicked  []string
}

func newFakeKickMTX(t *testing.T, path, id string, created time.Time) (*fakeKickMTX, *httptest.Server) {
	t.Helper()
	f := &fakeKickMTX{path: path, id: id, created: created}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v3/paths/get/"+f.path:
			if f.id == "" {
				_, _ = w.Write([]byte(`{"name":"` + f.path + `","ready":false,"source":null}`))
				return
			}
			_, _ = w.Write([]byte(`{"name":"` + f.path + `","ready":true,"source":{"type":"rtspSession","id":"` + f.id + `"}}`))
		case r.Method == http.MethodGet && f.id != "" && r.URL.Path == "/v3/rtspsessions/get/"+f.id:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": f.id, "created": f.created.Format(time.RFC3339Nano)})
		case r.Method == http.MethodPost && f.id != "" && r.URL.Path == "/v3/rtspsessions/kick/"+f.id:
			f.kicked = append(f.kicked, f.id)
			f.id = ""
		case r.URL.Path == "/v3/paths/list" || strings.HasSuffix(r.URL.Path, "/list"):
			_, _ = w.Write([]byte(`{"itemCount":0,"pageCount":1,"items":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeKickMTX) kicks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.kicked...)
}

// setSource makes id, created at created, the path's publisher.
func (f *fakeKickMTX) setSource(id string, created time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.id, f.created = id, created
}

// waitKicks polls until want kicks were recorded or the deadline passes.
func (f *fakeKickMTX) waitKicks(t *testing.T, want int, within time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		got := f.kicks()
		if len(got) >= want || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A publisher that authenticated before the pairing but becomes the path's
// source only after it is kicked too.
func TestRepairKicksStalePublisherBecomingSourceLater(t *testing.T) {
	const path = "s-aaa111"
	mtx, srv := newFakeKickMTX(t, path, "", time.Time{})
	fs := &fakeStore{redeemStream: store.Stream{ID: streamA, Path: path, PublishUser: path, PublishPass: "NEWPASS"}}
	cfg := testConfig()
	cfg.MediaMTXAPIURL = srv.URL
	_, h := newKickServer(t, cfg, fs, nil)

	before := time.Now()
	rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "483920"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pair: status = %d body %q", rec.Code, rec.Body.String())
	}
	time.Sleep(time.Second)
	mtx.setSource("late-sess", before.Add(-100*time.Millisecond))
	if got := mtx.waitKicks(t, 1, staleKickIdlePause+2*time.Second); len(got) != 1 || got[0] != "late-sess" {
		t.Fatalf("kicks = %v, want [late-sess]", got)
	}
}

// Re-pairing drops the session that published before the pairing: MediaMTX
// keeps an authenticated session until it is kicked.
func TestRepairKicksPublisherOpenedBefore(t *testing.T) {
	const path = "s-aaa111"
	mtx, srv := newFakeKickMTX(t, path, "old-sess", time.Now().Add(-time.Minute))
	fs := &fakeStore{redeemStream: store.Stream{ID: streamA, Path: path, PublishUser: path, PublishPass: "NEWPASS"}}
	cfg := testConfig()
	cfg.MediaMTXAPIURL = srv.URL
	_, h := newKickServer(t, cfg, fs, nil)

	rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "483920"}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pair: status = %d body %q", rec.Code, rec.Body.String())
	}
	if got := mtx.waitKicks(t, 1, 3*time.Second); len(got) != 1 || got[0] != "old-sess" {
		t.Fatalf("kicks = %v, want [old-sess]", got)
	}
}

// A session opened after the pairing is the new device's (it already holds
// the new password) and is never kicked.
func TestRepairKeepsPublisherOpenedAfter(t *testing.T) {
	const path = "s-aaa111"
	mtx, srv := newFakeKickMTX(t, path, "new-sess", time.Now().Add(time.Minute))
	fs := &fakeStore{redeemStream: store.Stream{ID: streamA, Path: path, PublishUser: path, PublishPass: "NEWPASS"}}
	cfg := testConfig()
	cfg.MediaMTXAPIURL = srv.URL
	_, h := newKickServer(t, cfg, fs, nil)

	if rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "483920"}, nil); rec.Code != http.StatusOK {
		t.Fatalf("pair: status = %d", rec.Code)
	}
	if got := mtx.waitKicks(t, 1, 500*time.Millisecond); len(got) != 0 {
		t.Fatalf("kicks = %v, want none", got)
	}
}

// --- lead unpair ---

// unpairStore serializes the fake's unpair, which rewrites streamByPath,
// with the reconciler's background ListRecordingPaths, which reads it.
type unpairStore struct {
	*fakeStore
	mu sync.Mutex
}

func (u *unpairStore) ListRecordingPaths(ctx context.Context) ([]string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.fakeStore.ListRecordingPaths(ctx)
}

func (u *unpairStore) UnpairStreamDevice(ctx context.Context, streamID, teamID, newPublishPass string) (string, string, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.fakeStore.UnpairStreamDevice(ctx, streamID, teamID, newPublishPass)
}

func newLeadUnpairServer(t *testing.T, fs *fakeStore, mtxURL string) (http.Handler, func(sub string) map[string]string) {
	t.Helper()
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = ""
	cfg.MediaMTXAPIURL = mtxURL
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	_, h := newKickServer(t, cfg, &unpairStore{fakeStore: fs}, v)
	return h, func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}
}

func TestLeadUnpairRotatesAndKicks(t *testing.T) {
	fs := leadFixture()
	fs.deleteFound = true
	oldPass := fs.streamByPath["s-aaa111"].PublishPass
	mtx, srv := newFakeKickMTX(t, "s-aaa111", "phone-sess", time.Now().Add(-time.Minute))
	h, tok := newLeadUnpairServer(t, fs, srv.URL)

	rec := doJSON(t, h, http.MethodDelete, "/api/v1/teams/"+teamAID+"/streams/"+streamA+"/device", nil, tok("lead-1"))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("lead unpair: status = %d body %q, want 204", rec.Code, rec.Body.String())
	}
	got := fs.streamByPath["s-aaa111"].PublishPass
	if got == oldPass || len(got) != auth.PublishPasswordLen {
		t.Fatalf("publish pass %q, want a fresh %d-character value", got, auth.PublishPasswordLen)
	}
	if kicks := mtx.waitKicks(t, 1, 3*time.Second); len(kicks) != 1 || kicks[0] != "phone-sess" {
		t.Fatalf("kicks = %v, want [phone-sess]", kicks)
	}
	e := fs.lastAudit(t)
	if e.Action != "device.unpair" || e.ActorSub != "lead-1" || e.Target != "dddddddd-0000-0000-0000-00000000dev1" ||
		e.Details["path"] != "s-aaa111" || e.Details["team_id"] != teamAID {
		t.Fatalf("audit = %+v", e)
	}

	// Nothing paired any more.
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/teams/"+teamAID+"/streams/"+streamA+"/device", nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "device_not_found" {
		t.Fatalf("second unpair: status = %d body %q, want 404 device_not_found", rec.Code, rec.Body.String())
	}
}

func TestLeadUnpairOtherTeamOrMember(t *testing.T) {
	fs := leadFixture()
	fs.deleteFound = true
	fs.members[teamBID] = append(fs.members[teamBID], store.TeamMemberDetail{UserSub: "lead-1", Role: "member"})
	h, tok := newLeadUnpairServer(t, fs, "http://127.0.0.1:1")

	// streamB belongs to team B: through team A's URL it does not exist.
	rec := doJSON(t, h, http.MethodDelete, "/api/v1/teams/"+teamAID+"/streams/"+streamB+"/device", nil, tok("lead-1"))
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
		t.Fatalf("other team's stream: status = %d body %q, want 404 stream_not_found", rec.Code, rec.Body.String())
	}
	// lead-1 is only a member of team B.
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/teams/"+teamBID+"/streams/"+streamB+"/device", nil, tok("lead-1"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("member of team B: status = %d, want 403", rec.Code)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/v1/teams/"+teamAID+"/streams/"+streamA+"/device", nil, tok("member-1"))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("plain member: status = %d, want 403", rec.Code)
	}
	for _, c := range fs.callLog() {
		if c == "UnpairStreamDevice" {
			t.Fatal("a refused request reached UnpairStreamDevice")
		}
	}
}

// --- admin unpair ---

// The admin's unpair watches the path like the lead's: a publisher that
// authenticated with the old password and becomes the source only after
// the unpair is kicked too.
func TestAdminUnpairKicksStalePublisherBecomingSourceLater(t *testing.T) {
	const path = "s-aaa111"
	mtx, srv := newFakeKickMTX(t, path, "", time.Time{})
	fs := &fakeStore{deleteFound: true, unpairPath: path}
	cfg := testConfig()
	cfg.MediaMTXAPIURL = srv.URL
	_, h := newKickServer(t, cfg, fs, nil)

	before := time.Now()
	rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/devices/"+streamA, nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("unpair: status = %d body %q", rec.Code, rec.Body.String())
	}
	time.Sleep(time.Second)
	mtx.setSource("late-sess", before.Add(-100*time.Millisecond))
	if got := mtx.waitKicks(t, 1, staleKickIdlePause+2*time.Second); len(got) != 1 || got[0] != "late-sess" {
		t.Fatalf("kicks = %v, want [late-sess]", got)
	}
}

// --- background kicks end with the server ---

// newKickServer is newServer whose background kicks (kickStalePublisher)
// end with the test.
func newKickServer(t *testing.T, cfg *config.Config, st Store, v TokenVerifier) (*server, http.Handler) {
	t.Helper()
	s, h := newServer(cfg, st, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { s.stopKicks(context.Background()) })
	return s, h
}

// A kick retrying against a failing MediaMTX API stops at stopKicks without
// the "may still be publishing" error, and none starts afterwards.
func TestStopKicksEndsRuns(t *testing.T) {
	var calls atomic.Int32
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v3/paths/get/") {
			calls.Add(1)
		}
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(mtx.Close)
	cfg := testConfig()
	cfg.MediaMTXAPIURL = mtx.URL
	var logs lockedLog
	s, _ := newServer(cfg, &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))

	s.kickStalePublisher("s-aaa111", time.Now())
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if calls.Load() < 2 {
		t.Fatalf("%d kick rounds before stop, want at least 2", calls.Load())
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	s.stopKicks(ctx)
	if ctx.Err() != nil {
		t.Fatalf("stopKicks did not return within %v", time.Since(start))
	}
	s.kickStalePublisher("s-bbb222", time.Now())
	n := calls.Load()
	time.Sleep(2 * staleKickPause)
	if got := calls.Load(); got != n {
		t.Fatalf("%d MediaMTX calls after stopKicks, want none", got-n)
	}
	if c := logs.count("may still be publishing"); c != 0 {
		t.Fatalf("stopKicks logged %d kick errors, want 0", c)
	}
}

// A kick cancelled by stopKicks in the middle of a MediaMTX call logs
// neither the retry warning nor the kick error.
func TestStopKicksMidCallLogsNothing(t *testing.T) {
	entered := make(chan struct{}, 1)
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	t.Cleanup(mtx.Close)
	cfg := testConfig()
	cfg.MediaMTXAPIURL = mtx.URL
	var logs lockedLog
	s, _ := newServer(cfg, &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))

	s.kickStalePublisher("s-aaa111", time.Now())
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the kick never reached MediaMTX")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s.stopKicks(ctx)
	if ctx.Err() != nil {
		t.Fatal("stopKicks did not return")
	}
	if c := logs.count("kick of the previous publisher failed"); c != 0 {
		t.Fatalf("stopKicks mid-call logged %d retry warnings, want 0:\n%s", c, logs.String())
	}
	if c := logs.count("may still be publishing"); c != 0 {
		t.Fatalf("stopKicks mid-call logged %d kick errors, want 0", c)
	}
}
