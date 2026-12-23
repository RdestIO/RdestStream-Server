package api

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func TestFailureCounterRetryAfter(t *testing.T) {
	c := newFailureCounter(3, time.Minute)
	now := time.Unix(1_000_000, 0)
	c.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if d := c.retryAfter("198.51.100.1"); d != 0 {
			t.Fatalf("before failure %d: retryAfter = %v, want 0", i+1, d)
		}
		c.record("198.51.100.1")
		now = now.Add(10 * time.Second)
	}
	// Failures at 0 s, 10 s, 20 s; now 30 s: the oldest ages out at 60 s.
	if d := c.retryAfter("198.51.100.1"); d != 30*time.Second {
		t.Fatalf("retryAfter = %v, want 30s", d)
	}
	if d := c.retryAfter("198.51.100.2"); d != 0 {
		t.Fatalf("another address: retryAfter = %v, want 0", d)
	}
	now = now.Add(30 * time.Second)
	if d := c.retryAfter("198.51.100.1"); d != 0 {
		t.Fatalf("after the oldest aged out: retryAfter = %v, want 0", d)
	}
	c.sweep()
}

// --- S-07: the health check from outside shares one database ping ---

type pingCountingStore struct {
	*fakeStore
	pings atomic.Int32
}

func (p *pingCountingStore) Ping(context.Context) error {
	p.pings.Add(1)
	return nil
}

func TestHealthzExternalDoesNotPingDBPerRequest(t *testing.T) {
	st := &pingCountingStore{fakeStore: &fakeStore{}}
	h := New(testConfig(), st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	get := func(remote string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/healthz", nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for i := 0; i < 50; i++ {
		if code := get(fmt.Sprintf("172.30.0.10:%d", 40000+i)); code != http.StatusOK {
			t.Fatalf("external healthz: status = %d", code)
		}
	}
	if n := st.pings.Load(); n != 1 {
		t.Fatalf("50 external health checks pinged %d times, want 1", n)
	}
	// The compose healthcheck (loopback) always gets a fresh ping.
	for i := 0; i < 3; i++ {
		if code := get("127.0.0.1:50000"); code != http.StatusOK {
			t.Fatalf("loopback healthz: status = %d", code)
		}
	}
	if n := st.pings.Load(); n != 4 {
		t.Fatalf("pings = %d after 3 loopback checks, want 4", n)
	}
}

// --- S-07: refused requests leave a sampled trace ---

type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedLog) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.b.String(), sub)
}

func TestRateLimitedRequestIsLogged(t *testing.T) {
	cfg := testConfig()
	cfg.RateLimitPerMin = 1
	var logs lockedLog
	h := New(cfg, &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	call := func(remote string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/config", nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	call("198.51.100.20:1000")
	for i := 0; i < 5; i++ {
		if code := call("198.51.100.20:1000"); code != http.StatusTooManyRequests {
			t.Fatalf("request %d: status = %d, want 429", i+2, code)
		}
	}
	if n := logs.count(`msg="rate limited" limiter=global remote=198.51.100.20`); n != 1 {
		t.Fatalf("%d rate-limited lines for one address within a minute, want 1:\n%s", n, logs.String())
	}
	call("198.51.100.21:1000")
	call("198.51.100.21:1000")
	if n := logs.count(`msg="rate limited" limiter=global`); n != 2 {
		t.Fatalf("%d rate-limited lines for two addresses, want 2", n)
	}
}

// --- S-07: anonymous database use is bounded ---

// A flood of MediaMTX hook lookups from many sources holds at most the
// hookPub gate's slots in store calls at once and a flood of embed status
// polls at most restreamDB's; the rest are refused with 503, and a
// signed-in request still reaches the store.
func TestAnonymousDBUseBounded(t *testing.T) {
	const gateWait = 200 * time.Millisecond
	for _, c := range []struct {
		name string
		gate func(s *server) **dbGate
		call func(h http.Handler, i int) int
	}{
		{"mediamtx hook", func(s *server) **dbGate { return &s.hookPub }, func(h http.Handler, i int) int {
			return hookCall(h, "publish", "s-bbb222", "x", "wrong", fmt.Sprintf("203.0.113.%d", i+1))
		}},
		{"restream status", func(s *server) **dbGate { return &s.restreamDB }, func(h http.Handler, i int) int {
			return postRestreamStatusFrom(t, h, fmt.Sprintf("203.0.113.%d", i+1), "s-bbb222", keyBody("k")).Code
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newGateStore(publisherFixture(), "s-bbb222")
			s, h := newGateTestServer(t, g)
			gate := c.gate(s)
			slots := cap((*gate).slots)
			*gate = newDBGate(slots, gateWait)

			flood := slots + 4
			var wg sync.WaitGroup
			codes := make(chan int, flood)
			for i := range flood {
				wg.Go(func() { codes <- c.call(h, i) })
			}
			waitHeld(t, g, int32(slots))
			time.Sleep(gateWait + 100*time.Millisecond)
			if n := g.inside.Load(); n != int32(slots) {
				t.Fatalf("%d store calls at once, want %d", n, slots)
			}
			rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/streams", nil, map[string]string{"Authorization": "Bearer test-admin-token"})
			if rec.Code != http.StatusOK {
				t.Fatalf("signed-in request during the flood: status = %d, want 200", rec.Code)
			}
			close(g.release)
			wg.Wait()
			close(codes)
			busy := 0
			for code := range codes {
				if code == http.StatusServiceUnavailable {
					busy++
				}
			}
			if busy != flood-slots {
				t.Fatalf("%d requests refused with 503, want %d", busy, flood-slots)
			}
		})
	}
}

// For every pool size the store accepts and any CPU count, each gate has a
// slot, read and restream have P/8, the publish gate has max(P/4, max(4,
// CPUs)) as far as the gates and the reserve max(4, P/4) allow, the gates
// stay below P, and from P = 8 they leave the whole reserve. Publish has
// max(4, CPUs) slots from P = 2 max(4, CPUs) + 3, read from 8 max(4, CPUs).
// On the default
// pool: read and restream 2 up to 5 CPUs, CPUs/2 on 6-9, 5 from 10; publish
// at least max(4, CPUs) up to 19 CPUs, 19 above; reserve 5, CPUs, 10.
func TestDBGateSizesLeavePoolConnection(t *testing.T) {
	for cpus := 1; cpus <= 64; cpus++ {
		c := max(4, cpus)
		for p := int32(store.MinMaxConns); p <= 256; p++ {
			g := newDBGateSizes(p, cpus)
			n := int(p)
			if g.hookPublish < 1 || g.hookRead < 1 || g.restream < 1 || g.pair != 1 {
				t.Fatalf("pool %d, %d CPUs: a gate without slots: %+v", p, cpus, g)
			}
			if want := max(1, n/8); g.hookRead != want || g.restream != want {
				t.Fatalf("pool %d: read/restream %d/%d slots, want %d", p, g.hookRead, g.restream, want)
			}
			reserve := max(4, n/4)
			if g.reserve != reserve {
				t.Fatalf("pool %d: reserve %d, want %d", p, g.reserve, reserve)
			}
			others := g.hookRead + g.restream + g.pair
			if want := max(1, min(max(n/4, c), n-others-reserve)); g.hookPublish != want {
				t.Fatalf("pool %d, %d CPUs: %d publish slots, want %d", p, cpus, g.hookPublish, want)
			}
			sum := g.hookPublish + others
			if sum >= n {
				t.Fatalf("pool %d, %d CPUs: gates hold up to %d connections, want fewer", p, cpus, sum)
			}
			if n >= 8 && n-sum < reserve {
				t.Fatalf("pool %d, %d CPUs: gates leave %d connections, want the reserve %d", p, cpus, n-sum, reserve)
			}
			if (n >= 2*c+3 && g.hookPublish < c) || (n >= 8*c && g.hookRead < c) {
				t.Fatalf("pool %d, %d CPUs: %+v, want at least %d publish slots from %d and read slots from %d", p, cpus, g, c, 2*c+3, 8*c)
			}
		}
		def := newDBGateSizes(store.DefaultMaxConnsFor(cpus), cpus)
		left := int(store.DefaultMaxConnsFor(cpus)) - def.hookPublish - def.hookRead - def.restream - def.pair
		wantRead, wantReserve := 2, 5
		switch {
		case cpus >= 10:
			wantRead, wantReserve = 5, 10
		case cpus >= 6:
			wantRead, wantReserve = cpus/2, cpus
		}
		if def.hookRead != wantRead || def.restream != wantRead || def.reserve != wantReserve || left < wantReserve {
			t.Fatalf("default pool, %d CPUs: %+v leaving %d, want read/restream %d and reserve %d", cpus, def, left, wantRead, wantReserve)
		}
		if def.hookRead >= c {
			t.Fatalf("default pool, %d CPUs: read gate %d, documented as fewer than max(4, CPUs)", cpus, def.hookRead)
		}
		if (cpus <= 19 && def.hookPublish < c) || (cpus >= 19 && def.hookPublish != 19) {
			t.Fatalf("default pool, %d CPUs: %d publish slots, want at least %d up to 19 CPUs and 19 above", cpus, def.hookPublish, c)
		}
	}
	def := newDBGateSizes(store.DefaultMaxConns(), runtime.NumCPU())
	s, _ := newGateTestServer(t, &fakeStore{})
	if cap(s.hookPub.slots) != def.hookPublish || cap(s.restreamDB.slots) != def.restream {
		t.Fatalf("server gates %d/%d, want %+v", cap(s.hookPub.slots), cap(s.restreamDB.slots), def)
	}
	small := &maxConnsStore{fakeStore: &fakeStore{}, max: store.MinMaxConns}
	s, _ = newGateTestServer(t, small)
	if cap(s.hookPub.slots) != 1 || cap(s.hookRead.slots) != 1 || cap(s.restreamDB.slots) != 1 || cap(s.pairDB.slots) != 1 {
		t.Fatal("a store reporting its pool maximum does not size the gates")
	}
}

// maxConnsStore reports a pool maximum like *store.Store.
type maxConnsStore struct {
	*fakeStore
	max int32
}

func (m *maxConnsStore) MaxConns() int32 { return m.max }

// One client key holds at most half of a gate's slots (at least one);
// another key still gets one, and a key's waiting callers hold no slot.
func TestDBGatePerKey(t *testing.T) {
	g := newDBGate(4, 100*time.Millisecond)
	var releases []func()
	for range 2 {
		rel, ok := g.acquire(context.Background(), "a")
		if !ok {
			t.Fatal("key a: first two acquires refused")
		}
		releases = append(releases, rel)
	}
	if _, ok := g.acquire(context.Background(), "a"); ok {
		t.Fatal("key a got a third slot of four")
	}
	if len(g.slots) != 2 {
		t.Fatalf("%d slots held after a refused acquire, want 2", len(g.slots))
	}
	rel, ok := g.acquire(context.Background(), "b")
	if !ok {
		t.Fatal("key b refused while key a holds half")
	}
	rel()
	for _, r := range releases {
		r()
	}
	if len(g.slots) != 0 || len(g.keys) != 0 {
		t.Fatalf("after release: %d slots, %d keys, want 0 and 0", len(g.slots), len(g.keys))
	}
	if one := newDBGate(1, time.Millisecond); one.perKey != 1 {
		t.Fatalf("one-slot gate: perKey %d, want 1", one.perKey)
	}
	// MediaMTX may have hung up already: a free slot is still taken.
	done, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range 100 {
		rel, ok := g.acquire(done, "a")
		if !ok {
			t.Fatalf("attempt %d with an ended context and free slots refused", i)
		}
		rel()
	}
}

// Public addresses get their own share of a gate; private, loopback,
// link-local and carrier-grade NAT addresses, usually a proxy, share the
// whole gate.
func TestGateKey(t *testing.T) {
	for addr, want := range map[string]string{
		"203.0.113.9":        "203.0.113.9",
		"::ffff:203.0.113.9": "203.0.113.9",
		"2001:db8:1:2:3::4":  "2001:db8:1:2::/64",
		"172.18.0.5":         "",
		"10.0.0.1":           "",
		"192.168.1.20":       "",
		"127.0.0.1":          "",
		"::1":                "",
		"fe80::1":            "",
		"fd00::1":            "",
		"100.64.0.1":         "",
		"0.0.0.0":            "",
		"not-an-address":     "",
		"":                   "",
	} {
		if got := gateKey(addr); got != want {
			t.Errorf("gateKey(%q) = %q, want %q", addr, got, want)
		}
	}
}

// Every slot of the restream gate held by hanging lookups; a phone's
// publish with the right credentials is still let through at once.
func TestPublishHookNotStarvedByPublicRoutes(t *testing.T) {
	g := newGateStore(publisherFixture(), "s-bbb222")
	s, h := newGateTestServer(t, g)
	n := cap(s.restreamDB.slots)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { close(g.release) })
	for i := range 3 * n {
		wg.Go(func() { postRestreamStatusFrom(t, h, fmt.Sprintf("203.0.113.%d", i+1), "s-bbb222", keyBody("k")) })
	}
	waitHeld(t, g, int32(n))
	if held := len(s.restreamDB.slots); held != n {
		t.Fatalf("%d restream slots held, want %d", held, n)
	}
	start := time.Now()
	if code := hookCall(h, "publish", "s-aaa111", "s-aaa111", "pubsecret", "198.51.100.7"); code != http.StatusOK || time.Since(start) > time.Second {
		t.Fatalf("publish hook with the public slots taken: status = %d after %v, want 200 at once", code, time.Since(start))
	}
}

// --- S-16: server timeouts ---

func TestNewHTTPServerTimeouts(t *testing.T) {
	srv := NewHTTPServer(":8080", http.NotFoundHandler())
	if srv.ReadHeaderTimeout != 10*time.Second || srv.ReadTimeout != 30*time.Second || srv.IdleTimeout != serverIdleTimeout {
		t.Fatalf("ReadHeaderTimeout = %v, ReadTimeout = %v, IdleTimeout = %v", srv.ReadHeaderTimeout, srv.ReadTimeout, srv.IdleTimeout)
	}
	if serverIdleTimeout <= 2*time.Minute {
		t.Fatalf("IdleTimeout %v must outlast Caddy's 2-minute upstream keep-alive", serverIdleTimeout)
	}
	// A write deadline would cut long downloads.
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout = %v, want none", srv.WriteTimeout)
	}
}

// slowReadSeeker serves data with a pause before every read.
type slowReadSeeker struct {
	*bytes.Reader
	pause time.Duration
}

func (s *slowReadSeeker) Read(p []byte) (int, error) {
	time.Sleep(s.pause)
	if len(p) > 4096 {
		p = p[:4096]
	}
	return s.Reader.Read(p)
}

// On a real listener with NewHTTPServer and a short ReadTimeout: a Range
// download and a response written after the body was read outlive the read
// timeout with a live request context, a body read through stallReader (the
// upload chunk path) may take longer than the read timeout while it keeps
// arriving, and a client that trickles a plain body is cut off.
func TestServerReadTimeoutOnRealListener(t *testing.T) {
	const readTimeout = 150 * time.Millisecond
	data := bytes.Repeat([]byte("0123456789abcdef"), 4096) // 64 KiB
	var mu sync.Mutex
	ctxErrs := map[string]error{}
	var slowBodyErr error
	slowBodyDone := make(chan struct{})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /media", func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, &slowReadSeeker{Reader: bytes.NewReader(data), pause: 20 * time.Millisecond})
		mu.Lock()
		ctxErrs["media"] = r.Context().Err()
		mu.Unlock()
	})
	mux.HandleFunc("POST /echo", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		time.Sleep(4 * readTimeout)
		mu.Lock()
		ctxErrs["echo"] = r.Context().Err()
		mu.Unlock()
		_, _ = w.Write(b)
	})
	mux.HandleFunc("PUT /chunk", func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, stallReader(w, r.Body, 2*readTimeout))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, n)
	})
	mux.HandleFunc("POST /slow", func(w http.ResponseWriter, r *http.Request) {
		_, slowBodyErr = io.ReadAll(r.Body)
		close(slowBodyDone)
	})
	srv := NewHTTPServer("127.0.0.1:0", mux)
	srv.ReadTimeout = readTimeout
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	base := "http://" + ln.Addr().String()

	req, _ := http.NewRequest(http.MethodGet, base+"/media", nil)
	req.Header.Set("Range", "bytes=1000-")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("range request: %v", err)
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusPartialContent || !bytes.Equal(got, data[1000:]) {
		t.Fatalf("range download: status %d, %d bytes, err %v; want 206 and %d bytes", resp.StatusCode, len(got), err, len(data)-1000)
	}

	resp, err = http.Post(base+"/echo", "application/json", strings.NewReader(`{"pin":"123456"}`))
	if err != nil {
		t.Fatalf("echo: %v", err)
	}
	got, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(got) != `{"pin":"123456"}` {
		t.Fatalf("echo: status %d body %q", resp.StatusCode, got)
	}
	mu.Lock()
	if ctxErrs["media"] != nil || ctxErrs["echo"] != nil {
		t.Fatalf("request contexts ended early: media %v, echo %v", ctxErrs["media"], ctxErrs["echo"])
	}
	mu.Unlock()

	// 8 pieces 100 ms apart: 700 ms in all, each gap within the stall bound.
	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < 8; i++ {
			_, _ = pw.Write(bytes.Repeat([]byte("x"), 1000))
			time.Sleep(100 * time.Millisecond)
		}
		_ = pw.Close()
	}()
	req, _ = http.NewRequest(http.MethodPut, base+"/chunk", pr)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("chunk: %v", err)
	}
	got, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(got) != "8000" {
		t.Fatalf("chunk read through stallReader for 700 ms: status %d body %q, want 200 8000", resp.StatusCode, got)
	}

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	start := time.Now()
	fmt.Fprintf(conn, "POST /slow HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 100\r\n\r\n{\"pin\":")
	select {
	case <-slowBodyDone:
	case <-time.After(5 * time.Second):
		t.Fatal("a trickled body was never cut off")
	}
	if slowBodyErr == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("trickled body: err %v after %v, want a timeout near %v", slowBodyErr, time.Since(start), readTimeout)
	}
	_, _ = bufio.NewReader(conn).ReadString('\n')
}
