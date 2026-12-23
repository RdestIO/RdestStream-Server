package api

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func TestIPKeyFoldsIPv6To64(t *testing.T) {
	cases := []struct{ a, b string }{
		{"2001:db8::1", "2001:db8::ffff"},
		{"2001:db8::1", "2001:db8:0:0:1234:5678:9abc:def0"},
		{"198.51.100.7", "198.51.100.7"},
		{"::ffff:198.51.100.7", "198.51.100.7"}, // IPv4-mapped is the IPv4 address
	}
	for _, c := range cases {
		if ipKey(c.a) != ipKey(c.b) {
			t.Fatalf("ipKey(%s) = %q, ipKey(%s) = %q; want one bucket", c.a, ipKey(c.a), c.b, ipKey(c.b))
		}
	}
	apart := []struct{ a, b string }{
		{"2001:db8::1", "2001:db8:0:1::1"},
		{"198.51.100.7", "198.51.100.8"}, // IPv4 stays per address
		{"::ffff:198.51.100.7", "::ffff:198.51.100.8"},
	}
	for _, c := range apart {
		if ipKey(c.a) == ipKey(c.b) {
			t.Fatalf("ipKey(%s) == ipKey(%s) = %q; want separate buckets", c.a, c.b, ipKey(c.a))
		}
	}
	if got := ipKey("not-an-ip"); got != "not-an-ip" {
		t.Fatalf("ipKey of a non-address = %q, want it unchanged", got)
	}
}

func TestRateLimiterFoldsIPv6(t *testing.T) {
	rl := newRateLimiter(2, time.Minute)
	if !rl.allow("2001:db8::1") || !rl.allow("2001:db8::2") {
		t.Fatal("first two requests of the /64 refused")
	}
	if rl.allow("2001:db8::3") {
		t.Fatal("third request of the same /64 allowed")
	}
	if !rl.allow("2001:db8:0:1::1") {
		t.Fatal("another /64 refused")
	}
}

// resolveVia runs one request through the server's client-address
// middleware and returns what clientIP reports to the handlers.
func resolveVia(t *testing.T, s *server, remoteAddr string, xff ...string) string {
	t.Helper()
	var got string
	h := s.clientAddr(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = clientIP(r) }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = remoteAddr
	for _, v := range xff {
		req.Header.Add("X-Forwarded-For", v)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got
}

func TestClientIPIgnoresXFFFromUntrustedPrivatePeer(t *testing.T) {
	s := &server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	// No TRUSTED_PROXIES: nobody may set X-Forwarded-For, private or not.
	for _, peer := range []string{"172.30.0.11:5555", "10.1.2.3:80", "127.0.0.1:80", "192.168.65.1:80", "203.0.113.7:5555"} {
		host, _, _ := net.SplitHostPort(peer)
		if got := resolveVia(t, s, peer, "198.51.100.1"); got != host {
			t.Fatalf("peer %s with spoofed XFF: clientIP = %q, want the peer %q", peer, got, host)
		}
	}

	tp, err := newTrustedProxies("172.30.0.10, 2001:db8:ffff::/48", nil, s.log)
	if err != nil {
		t.Fatalf("newTrustedProxies: %v", err)
	}
	s.proxies = tp
	cases := []struct {
		name, peer string
		xff        []string
		want       string
	}{
		{"trusted proxy: rightmost entry", "172.30.0.10:5555", []string{"198.51.100.1"}, "198.51.100.1"},
		{"trusted proxy: chain uses rightmost untrusted", "172.30.0.10:5555", []string{"192.0.2.9, 198.51.100.2"}, "198.51.100.2"},
		{"trusted proxy: trusted hops skipped", "172.30.0.10:5555", []string{"198.51.100.3, 2001:db8:ffff::7"}, "198.51.100.3"},
		{"trusted proxy: several headers", "172.30.0.10:5555", []string{"192.0.2.9", "198.51.100.4"}, "198.51.100.4"},
		{"trusted proxy: no XFF is the proxy", "172.30.0.10:5555", nil, "172.30.0.10"},
		{"trusted proxy: garbage falls back to the peer", "172.30.0.10:5555", []string{"not-an-ip"}, "172.30.0.10"},
		{"trusted proxy: IPv4-mapped entry unmapped", "172.30.0.10:5555", []string{"::ffff:198.51.100.5"}, "198.51.100.5"},
		{"other private peer: XFF ignored", "172.30.0.11:5555", []string{"198.51.100.6"}, "172.30.0.11"},
		{"bridge gateway: XFF ignored", "172.30.0.1:5555", []string{"198.51.100.7"}, "172.30.0.1"},
		{"IPv6 proxy in a trusted prefix", "[2001:db8:ffff::2]:443", []string{"2001:db8:1::5"}, "2001:db8:1::5"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := resolveVia(t, s, c.peer, c.xff...); got != c.want {
				t.Fatalf("clientIP = %q, want %q", got, c.want)
			}
		})
	}
}

func TestParseTrustedProxies(t *testing.T) {
	for _, bad := range []string{"300.1.1.1", "10.0.0.0/33", "bad host!", "-caddy", "a..b"} {
		if _, err := newTrustedProxies(bad, nil, nil); err == nil {
			t.Fatalf("newTrustedProxies(%q): no error", bad)
		}
	}
	tp, err := newTrustedProxies(" caddy , 172.30.0.0/24,2001:db8::1 ", nil, nil)
	if err != nil {
		t.Fatalf("newTrustedProxies: %v", err)
	}
	if len(tp.hosts) != 1 || tp.hosts[0] != "caddy" || len(tp.prefixes) != 2 {
		t.Fatalf("hosts = %v prefixes = %v", tp.hosts, tp.prefixes)
	}
	if !tp.trusts(netip.MustParseAddr("172.30.0.77")) || !tp.trusts(netip.MustParseAddr("2001:db8::1")) {
		t.Fatal("listed address not trusted")
	}
	if tp.trusts(netip.MustParseAddr("172.30.1.1")) {
		t.Fatal("address outside the list trusted")
	}
}

// A host name is resolved without the resolver's search domains, and again
// when the proxy's address changes (Caddy recreated): a request from an
// untrusted private peer that carries X-Forwarded-For starts one refresh,
// at most every proxyRefreshMin.
func TestTrustedProxyHostRefresh(t *testing.T) {
	var addr atomic.Value
	addr.Store("172.30.0.10")
	var lookups atomic.Int32
	var asked atomic.Value
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		lookups.Add(1)
		asked.Store(host)
		return []netip.Addr{netip.MustParseAddr(addr.Load().(string))}, nil
	}
	s := &server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	tp, err := newTrustedProxies("caddy", lookup, s.log)
	if err != nil {
		t.Fatalf("newTrustedProxies: %v", err)
	}
	s.proxies = tp
	tp.refresh(context.Background())
	if got := asked.Load(); got != "caddy." {
		t.Fatalf("looked up %q, want the rooted name caddy.", got)
	}
	if got := resolveVia(t, s, "172.30.0.10:1", "198.51.100.1"); got != "198.51.100.1" {
		t.Fatalf("clientIP = %q, want 198.51.100.1", got)
	}

	addr.Store("172.30.0.20") // Caddy recreated with another address
	tp.lastRefresh.Store(0)
	if got := resolveVia(t, s, "172.30.0.20:1", "198.51.100.2"); got != "172.30.0.20" {
		t.Fatalf("before the refresh: clientIP = %q, want the peer", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for resolveVia(t, s, "172.30.0.20:1", "198.51.100.2") != "198.51.100.2" {
		if time.Now().After(deadline) {
			t.Fatal("new proxy address never trusted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if tp.trusts(netip.MustParseAddr("172.30.0.10")) {
		t.Fatal("old proxy address still trusted")
	}
	n := lookups.Load()
	for i := 0; i < 20; i++ {
		resolveVia(t, s, "172.30.0.99:1", "198.51.100.3")
	}
	time.Sleep(50 * time.Millisecond)
	if got := lookups.Load(); got > n+1 {
		t.Fatalf("%d lookups for 20 requests within proxyRefreshMin, want at most 1", got-n)
	}
}

// ingestTestStream is the stream the streamBody ingest URL tests render.
var ingestTestStream = store.Stream{
	ID:          "1e8e7c3a-5b1f-4c2e-9a77-0d3b2f6a9c10",
	Name:        "Desk 1",
	Path:        "s-7f3a2b",
	PublishUser: "s-7f3a2b",
	PublishPass: "PASSWORD",
	Kind:        "device",
}

const (
	wantStreamRTSPURL = "rtsp://s-7f3a2b:PASSWORD@stream.example.com:8554/s-7f3a2b"
	wantStreamRTMPURL = "rtmp://stream.example.com:1935/s-7f3a2b?user=s-7f3a2b&pass=PASSWORD"
	wantStreamSRTURL  = "srt://stream.example.com:8890?streamid=publish:s-7f3a2b:s-7f3a2b:PASSWORD"
)

// ingestTestServer is testConfig with explicit RTMP/SRT ports (streamBody has
// no port fallback; config.Load supplies 1935/8890) and the given flags.
func ingestTestServer(rtmp, srt bool) *server {
	cfg := testConfig()
	cfg.PublicRTMPPort = "1935"
	cfg.PublicSRTPort = "8890"
	cfg.PublicRTMPEnabled = rtmp
	cfg.PublicSRTEnabled = srt
	return &server{cfg: cfg}
}

func TestStreamBodyRTMPAndSRTURLsAreEmptyWhenDisabled(t *testing.T) {
	b := ingestTestServer(false, false).streamBody(ingestTestStream)
	if b.RTMPURL != "" || b.SRTURL != "" {
		t.Fatalf("rtmp_url = %q, srt_url = %q; want both empty", b.RTMPURL, b.SRTURL)
	}
}

func TestStreamBodyRTMPURLPresentWhenEnabled(t *testing.T) {
	b := ingestTestServer(true, false).streamBody(ingestTestStream)
	if b.RTMPURL != wantStreamRTMPURL {
		t.Fatalf("rtmp_url = %q, want %q", b.RTMPURL, wantStreamRTMPURL)
	}
	if b.SRTURL != "" {
		t.Fatalf("srt_url = %q with SRT disabled, want empty", b.SRTURL)
	}
}

func TestStreamBodySRTURLPresentWhenEnabled(t *testing.T) {
	b := ingestTestServer(false, true).streamBody(ingestTestStream)
	if b.SRTURL != wantStreamSRTURL {
		t.Fatalf("srt_url = %q, want %q", b.SRTURL, wantStreamSRTURL)
	}
	if b.RTMPURL != "" {
		t.Fatalf("rtmp_url = %q with RTMP disabled, want empty", b.RTMPURL)
	}
}

func TestStreamBodyRTSPURLIsAlwaysPresent(t *testing.T) {
	for _, flags := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		b := ingestTestServer(flags[0], flags[1]).streamBody(ingestTestStream)
		if b.RTSPURL != wantStreamRTSPURL {
			t.Fatalf("rtmp=%v srt=%v: rtsp_url = %q, want %q", flags[0], flags[1], b.RTSPURL, wantStreamRTSPURL)
		}
	}
}

// TestTrustedProxiesFromConfig: the configured value builds the trusted set;
// "" trusts nobody; a name that does not resolve yet (the server starts
// before Caddy) trusts nobody, logs once at info that it waits, and once
// when it resolves, never a warning or an error.
func TestTrustedProxiesFromConfig(t *testing.T) {
	if tp := trustedProxiesFromConfig("", nil, slog.New(slog.NewTextHandler(io.Discard, nil))); tp != nil && (len(tp.hosts) > 0 || len(tp.prefixes) > 0) {
		t.Fatalf("empty value trusts %v %v", tp.hosts, tp.prefixes)
	}

	var up atomic.Bool
	lookup := func(_ context.Context, host string) ([]netip.Addr, error) {
		if !up.Load() {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return []netip.Addr{netip.MustParseAddr("172.30.0.10")}, nil
	}
	var logs bytes.Buffer
	var logMu sync.Mutex
	logger := slog.New(slog.NewTextHandler(&lockedWriter{w: &logs, mu: &logMu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	tp := trustedProxiesFromConfig("caddy", lookup, logger)
	if tp == nil {
		t.Fatal("caddy: no trusted proxies")
	}
	for tp.refreshing.Load() {
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 3; i++ {
		tp.refresh(context.Background())
	}
	if tp.trusts(netip.MustParseAddr("172.30.0.10")) {
		t.Fatal("unresolved name trusted")
	}
	up.Store(true)
	tp.refresh(context.Background())
	tp.refresh(context.Background())
	if !tp.trusts(netip.MustParseAddr("172.30.0.10")) {
		t.Fatal("resolved caddy not trusted")
	}
	logMu.Lock()
	out := logs.String()
	logMu.Unlock()
	if strings.Contains(out, "level=WARN") || strings.Contains(out, "level=ERROR") {
		t.Fatalf("warning or error logged:\n%s", out)
	}
	if n := strings.Count(out, "waiting for the trusted proxy name"); n != 1 {
		t.Fatalf("waiting logged %d times, want 1:\n%s", n, out)
	}
	if n := strings.Count(out, "trusted proxy name resolved"); n != 1 {
		t.Fatalf("resolved logged %d times, want 1:\n%s", n, out)
	}
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
