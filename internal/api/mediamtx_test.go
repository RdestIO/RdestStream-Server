package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// gateStore counts the path and restream key lookups, holds those for the
// paths in block until release is closed (counting the callers held in
// inside), and, with markBlock set, holds MarkPublished until it is closed.
type gateStore struct {
	*fakeStore
	block       map[string]bool
	release     chan struct{}
	inside      atomic.Int32
	pathCalls   atomic.Int32
	keyCalls    atomic.Int32
	stopCalls   atomic.Int32
	stopBlock   chan struct{}
	stopEntered chan struct{}
	stopPanic   bool // GetStopStates panics (after stopBlock)
	stopHang    bool // GetStopStates waits for its context to end
	markBlock   chan struct{}
	markEntered chan struct{}
}

func newGateStore(fs *fakeStore, block ...string) *gateStore {
	g := &gateStore{fakeStore: fs, block: map[string]bool{}, release: make(chan struct{})}
	for _, p := range block {
		g.block[p] = true
	}
	return g
}

func (g *gateStore) hold(path string) {
	if g.block[path] {
		g.inside.Add(1)
		defer g.inside.Add(-1)
		<-g.release
	}
}

func (g *gateStore) GetStreamByPath(ctx context.Context, path string) (store.Stream, bool, error) {
	g.pathCalls.Add(1)
	g.hold(path)
	return g.fakeStore.GetStreamByPath(ctx, path)
}

// GetRestreamKeyByPath reads the fixture's maps without the fake's call log
// (an unsynchronized append), so concurrent callers do not race.
func (g *gateStore) GetRestreamKeyByPath(_ context.Context, path string) (string, bool, error) {
	g.keyCalls.Add(1)
	g.hold(path)
	st, ok := g.streamByPath[path]
	if !ok {
		return "", false, nil
	}
	return g.restreamKeys[st.ID], true, nil
}

func (g *gateStore) GetStopStates(ctx context.Context, paths []string) (map[string]store.StopState, error) {
	g.stopCalls.Add(1)
	if g.stopBlock != nil {
		g.stopEntered <- struct{}{}
		<-g.stopBlock
	}
	if g.stopPanic {
		panic("stop states")
	}
	if g.stopHang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return g.fakeStore.GetStopStates(ctx, paths)
}

func (g *gateStore) MarkPublished(ctx context.Context, path string) error {
	if g.markBlock != nil {
		g.markEntered <- struct{}{}
		<-g.markBlock
	}
	return nil
}

// waitHeld waits until n lookups are held.
func waitHeld(t *testing.T, g *gateStore, n int32) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for g.inside.Load() < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d lookups held, want %d", g.inside.Load(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// publisherFixture is restreamFixture with publish credentials on s-aaa111.
func publisherFixture() *fakeStore {
	fs := restreamFixture()
	st := fs.streamByPath["s-aaa111"]
	st.PublishUser, st.PublishPass = "s-aaa111", "pubsecret"
	fs.streamByPath["s-aaa111"] = st
	return fs
}

// hookCall posts one MediaMTX auth request and returns the status.
func hookCall(h http.Handler, action, path, user, pass, ip string) int {
	body := fmt.Sprintf(`{"user":%q,"password":%q,"action":%q,"path":%q,"protocol":"rtsp","ip":%q}`, user, pass, action, path, ip)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mediamtx/auth", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func newGateTestServer(t *testing.T, st Store) (*server, http.Handler) {
	t.Helper()
	return newKickServer(t, testConfig(), st, nil)
}

// RTSP clients' first request carries no credentials, and a flood of
// credential-less or wrongly named attempts must not reach the database:
// they are refused without a lookup, however many slots are taken.
func TestHookCredentiallessAttemptsSkipLookup(t *testing.T) {
	g := newGateStore(publisherFixture())
	_, h := newGateTestServer(t, g)
	for i := range 50 {
		ip := fmt.Sprintf("198.51.100.%d", i+1)
		for _, c := range []struct{ action, user, pass string }{
			{"publish", "", ""},
			{"publish", "s-aaa111", ""},
			{"publish", "", "pubsecret"},
			{"read", "", ""},
			{"read", "restream", ""},
			{"read", "web", ""},
			{"read", "someone", "x"},
		} {
			if code := hookCall(h, c.action, "s-aaa111", c.user, c.pass, ip); code != http.StatusUnauthorized {
				t.Fatalf("%s user=%q pass set=%v: status %d, want 401", c.action, c.user, c.pass != "", code)
			}
		}
	}
	if n := g.pathCalls.Load() + g.keyCalls.Load(); n != 0 {
		t.Fatalf("%d store lookups for 350 attempts without usable credentials, want 0", n)
	}
	// Usable credentials still reach the lookups.
	if code := hookCall(h, "publish", "s-aaa111", "s-aaa111", "pubsecret", "198.51.100.1"); code != http.StatusOK {
		t.Fatalf("publish with the stream's credentials: %d, want 200", code)
	}
	if code := hookCall(h, "read", "s-aaa111", "restream", testRestreamKey, "198.51.100.1"); code != http.StatusOK {
		t.Fatalf("read with the restream key: %d, want 200", code)
	}
}

// A flood of wrong-credential publish attempts whose lookups hang: one
// source holds at most perKey slots, other sources each one more, and a
// phone publishing from yet another address with the right credentials is
// still let through at once while every flooding lookup is held.
func TestHookPublishFloodLeavesLegitimatePublisher(t *testing.T) {
	g := newGateStore(publisherFixture(), "s-bbb222")
	s, h := newGateTestServer(t, g)
	n, per := cap(s.hookPub.slots), s.hookPub.perKey
	if n < 4 {
		t.Fatalf("hookPub has %d slots on a default pool, want at least pgxpool's floor of 4", n)
	}
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { close(g.release) })
	for range 3 * n {
		wg.Go(func() { hookCall(h, "publish", "s-bbb222", "x", "wrong", "203.0.113.66") })
	}
	waitHeld(t, g, int32(per))
	others := n - per - 1
	for i := range others {
		ip := fmt.Sprintf("203.0.113.%d", 100+i)
		wg.Go(func() { hookCall(h, "publish", "s-bbb222", "x", "wrong", ip) })
	}
	waitHeld(t, g, int32(per+others))
	time.Sleep(50 * time.Millisecond)
	if got := g.inside.Load(); got != int32(n-1) {
		t.Fatalf("%d lookups held, want %d (one source at most %d of %d slots)", got, n-1, per, n)
	}

	start := time.Now()
	if code := hookCall(h, "publish", "s-aaa111", "s-aaa111", "pubsecret", "198.51.100.7"); code != http.StatusOK || time.Since(start) > time.Second {
		t.Fatalf("legitimate publish during the flood: %d after %v, want 200 at once", code, time.Since(start))
	}
}

// MarkPublished runs after the lookup's slot is released: with the only slot
// of a one-slot gate and a publish held in MarkPublished, another publish
// attempt is still looked up and answered at once.
func TestHookMarkPublishedOutsideSlot(t *testing.T) {
	g := newGateStore(publisherFixture())
	g.markBlock, g.markEntered = make(chan struct{}), make(chan struct{}, 1)
	s, h := newGateTestServer(t, g)
	s.hookPub = newDBGate(1, 2*time.Second)

	done := make(chan int, 1)
	go func() { done <- hookCall(h, "publish", "s-aaa111", "s-aaa111", "pubsecret", "198.51.100.7") }()
	<-g.markEntered
	if held := len(s.hookPub.slots); held != 0 {
		t.Fatalf("%d hookPub slots held during MarkPublished, want 0", held)
	}
	start := time.Now()
	code := hookCall(h, "publish", "s-bbb222", "x", "wrong", "198.51.100.8")
	close(g.markBlock)
	if first := <-done; first != http.StatusOK {
		t.Fatalf("publish held in MarkPublished: %d, want 200", first)
	}
	if code != http.StatusUnauthorized || time.Since(start) > time.Second {
		t.Fatalf("publish attempt while another is in MarkPublished: %d after %v, want 401 at once", code, time.Since(start))
	}
}

// Restream read lookups have their own gate: with every hookRead slot held,
// a publish is still let through.
func TestHookReadFloodLeavesPublish(t *testing.T) {
	g := newGateStore(publisherFixture(), "s-bbb222")
	s, h := newGateTestServer(t, g)
	n := cap(s.hookRead.slots)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { close(g.release) })
	for i := range 4 * n {
		ip := fmt.Sprintf("203.0.113.%d", 10+i)
		wg.Go(func() { hookCall(h, "read", "s-bbb222", "restream", "wrong-key", ip) })
	}
	waitHeld(t, g, int32(n))
	if held := len(s.hookRead.slots); held != n {
		t.Fatalf("%d hookRead slots held, want %d", held, n)
	}
	start := time.Now()
	if code := hookCall(h, "publish", "s-aaa111", "s-aaa111", "pubsecret", "198.51.100.7"); code != http.StatusOK || time.Since(start) > time.Second {
		t.Fatalf("publish with every read slot held: %d after %v, want 200 at once", code, time.Since(start))
	}
}

// WHIP and WHEP reach MediaMTX through Caddy, so the hook sees Caddy's
// private address for every such client: there the whole gate is the
// bound, and a flood from that address holding all but one slot still
// leaves the last one to a publisher arriving through the same proxy.
func TestHookPublishFromProxyAddressUsesWholeGate(t *testing.T) {
	g := newGateStore(publisherFixture(), "s-bbb222")
	s, h := newGateTestServer(t, g)
	n := cap(s.hookPub.slots)
	s.hookPub = newDBGate(n, 2*time.Second)
	const caddy = "172.18.0.5"
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { close(g.release) })
	for range n - 1 {
		wg.Go(func() { hookCall(h, "publish", "s-bbb222", "x", "wrong", caddy) })
	}
	waitHeld(t, g, int32(n-1))
	start := time.Now()
	if code := hookCall(h, "publish", "s-aaa111", "s-aaa111", "pubsecret", caddy); code != http.StatusOK || time.Since(start) > time.Second {
		t.Fatalf("publish through the proxy with %d of %d slots held: %d after %v, want 200 at once", n-1, n, code, time.Since(start))
	}
}
