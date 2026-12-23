package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/config"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// streamBody is the stream object shape from docs/api.md. rtsp_url is always
// the plain RTSP endpoint; rtsps_url is the encrypted one and is empty when
// RTSPS is not enabled (PUBLIC_RTSP_TLS). Both work in parallel when MediaMTX
// runs rtspEncryption=optional. rtmp_url and srt_url are empty when the
// instance does not serve that protocol (PUBLIC_RTMP_ENABLED,
// PUBLIC_SRT_ENABLED).
type streamBody struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Path            string `json:"path"`
	Kind            string `json:"kind"`
	Comment         string `json:"comment"`
	RTSPURL         string `json:"rtsp_url"`
	RTSPSURL        string `json:"rtsps_url"`
	WHIPURL         string `json:"whip_url"`
	RTMPURL         string `json:"rtmp_url"`
	SRTURL          string `json:"srt_url"`
	PublishUsername string `json:"publish_username"`
	PublishPassword string `json:"publish_password"`
	RecordEnabled   bool   `json:"record_enabled"`
}

// whepURL is the public WebRTC playback (WHEP) endpoint of a stream path.
func (s *server) whepURL(path string) string {
	return fmt.Sprintf("%s/%s/whep", strings.TrimSuffix(s.cfg.PublicWHEPBase, "/"), path)
}

func (s *server) streamBody(st store.Stream) streamBody {
	plainPort := s.cfg.PublicRTSPPort
	if plainPort == "" {
		plainPort = "8554"
	}
	tlsPort := s.cfg.PublicRTSPTLSPort
	if tlsPort == "" {
		tlsPort = "8322"
	}
	rtspsURL := ""
	if s.cfg.PublicRTSPTLS {
		rtspsURL = fmt.Sprintf("rtsps://%s:%s@%s:%s/%s",
			st.PublishUser, st.PublishPass, s.cfg.PublicRTSPHost, tlsPort, st.Path)
	}
	rtmpURL := ""
	if s.cfg.PublicRTMPEnabled {
		// MediaMTX reads RTMP credentials from the query string.
		rtmpURL = fmt.Sprintf("rtmp://%s:%s/%s?user=%s&pass=%s",
			s.cfg.PublicRTSPHost, s.cfg.PublicRTMPPort, st.Path, st.PublishUser, st.PublishPass)
	}
	srtURL := ""
	if s.cfg.PublicSRTEnabled {
		// MediaMTX SRT publish credentials ride in the streamid.
		srtURL = fmt.Sprintf("srt://%s:%s?streamid=publish:%s:%s:%s",
			s.cfg.PublicRTSPHost, s.cfg.PublicSRTPort, st.Path, st.PublishUser, st.PublishPass)
	}
	return streamBody{
		ID:      st.ID,
		Name:    st.Name,
		Path:    st.Path,
		Kind:    st.Kind,
		Comment: st.Comment,
		RTSPURL: fmt.Sprintf("rtsp://%s:%s@%s:%s/%s",
			st.PublishUser, st.PublishPass, s.cfg.PublicRTSPHost, plainPort, st.Path),
		RTSPSURL: rtspsURL,
		WHIPURL: fmt.Sprintf("%s/%s/whip",
			strings.TrimSuffix(s.cfg.WebRTCPublicBase, "/"), st.Path),
		RTMPURL:         rtmpURL,
		SRTURL:          srtURL,
		PublishUsername: st.PublishUser,
		PublishPassword: st.PublishPass,
		RecordEnabled:   st.RecordEnabled,
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: code, Message: message})
}

// bearerToken extracts the token from an "Authorization: Bearer <token>" header.
func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	return strings.TrimSpace(h[len(prefix):]), true
}

// clientAddrKey holds the client address the clientAddr middleware resolved.
type clientAddrKey struct{}

// clientAddr resolves the request's client address once, before any
// limiter runs, and stores it for clientIP.
func (s *server) clientAddr(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addr := resolveClientAddr(r, s.proxies)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientAddrKey{}, addr)))
	})
}

// clientIP returns the caller's address as resolved by the clientAddr
// middleware (full address, for logs; limiters fold it with ipKey). A
// request that did not pass the middleware gets its direct peer.
func clientIP(r *http.Request) string {
	if v, ok := r.Context().Value(clientAddrKey{}).(string); ok {
		return v
	}
	return resolveClientAddr(r, nil)
}

// resolveClientAddr returns the direct peer's address, unless the peer is a
// trusted proxy (TRUSTED_PROXIES): then the X-Forwarded-For entries are read
// from the right, skipping trusted proxies, and the first other address is
// the client. A malformed entry falls back to the peer. Any other peer's
// X-Forwarded-For is ignored, private range or not, so no client and no
// other container on the compose network can choose its limiter bucket.
func resolveClientAddr(r *http.Request, tp *trustedProxies) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	peer = peer.Unmap()
	xff := r.Header.Values("X-Forwarded-For")
	if len(xff) == 0 {
		return peer.String()
	}
	if tp == nil || !tp.trusts(peer) {
		// The proxy may have a new address (container recreated).
		if tp != nil && len(tp.hosts) > 0 && (peer.IsPrivate() || peer.IsLoopback()) {
			tp.refreshSoon()
		}
		return peer.String()
	}
	entries := strings.Split(strings.Join(xff, ","), ",")
	for i := len(entries) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(entries[i]))
		if err != nil {
			return peer.String()
		}
		a = a.Unmap()
		if i == 0 || !tp.trusts(a) {
			return a.String()
		}
	}
	return peer.String()
}

// ipKey is the limiter bucket of a client address: an IPv6 address is
// folded to its /64, the smallest prefix a subscriber usually gets, so one
// host cannot spread requests over its own /64; an IPv4 address (an
// IPv4-mapped one included) stays a bucket of its own, because a shared
// IPv4 prefix is often a carrier or CGNAT range of unrelated users. A value
// that is not an address is returned unchanged.
func ipKey(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return addr
	}
	return p.String()
}

// proxyRefreshMin is the shortest interval between two resolutions of the
// trusted proxy host names.
const proxyRefreshMin = 5 * time.Second

// proxyLookupTimeout bounds one resolution of the trusted proxy names.
const proxyLookupTimeout = 3 * time.Second

// trustedProxies are the peers allowed to set X-Forwarded-For: fixed
// addresses and prefixes, plus the current addresses of host names. A name
// is resolved as a rooted name (no resolver search domains) at start, and
// again, at most every proxyRefreshMin, when a private peer that is not
// trusted sends X-Forwarded-For.
type trustedProxies struct {
	prefixes []netip.Prefix
	hosts    []string
	lookup   func(ctx context.Context, host string) ([]netip.Addr, error)
	log      *slog.Logger

	mu          sync.RWMutex
	resolved    []netip.Addr
	hostState   map[string]proxyNameState // guarded by mu; logged on change only
	refreshing  atomic.Bool
	lastRefresh atomic.Int64 // unix nanoseconds of the last refresh start
}

// proxyNameState is what the last resolution of a trusted proxy name gave.
type proxyNameState int

const (
	proxyNameUnknown  proxyNameState = iota
	proxyNameWaiting                 // never resolved yet (e.g. Caddy not started)
	proxyNameResolved                // resolved
	proxyNameLost                    // resolved before, fails now
)

// newTrustedProxies parses a TRUSTED_PROXIES value (config.ParseTrustedProxies).
// lookup resolves host names; nil uses the system resolver.
func newTrustedProxies(v string, lookup func(ctx context.Context, host string) ([]netip.Addr, error), log *slog.Logger) (*trustedProxies, error) {
	prefixes, hosts, err := config.ParseTrustedProxies(v)
	if err != nil {
		return nil, fmt.Errorf("TRUSTED_PROXIES: %w", err)
	}
	tp := &trustedProxies{prefixes: prefixes, hosts: hosts, lookup: lookup, log: log, hostState: map[string]proxyNameState{}}
	if tp.lookup == nil {
		tp.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	return tp, nil
}

// trusts reports whether a is a trusted proxy.
func (t *trustedProxies) trusts(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	for _, p := range t.prefixes {
		if p.Contains(a) {
			return true
		}
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, r := range t.resolved {
		if r == a {
			return true
		}
	}
	return false
}

// refresh resolves every host name and replaces the resolved addresses. A
// name that does not resolve contributes none (fail closed). Only a change
// of a name's state is logged: waiting (never resolved; the server starts
// before Caddy), resolved, and lost after having resolved.
func (t *trustedProxies) refresh(ctx context.Context) {
	if len(t.hosts) == 0 {
		return
	}
	t.lastRefresh.Store(time.Now().UnixNano())
	var addrs []netip.Addr
	states := make(map[string]proxyNameState, len(t.hosts))
	errs := make(map[string]error, len(t.hosts))
	for _, h := range t.hosts {
		lctx, cancel := context.WithTimeout(ctx, proxyLookupTimeout)
		got, err := t.lookup(lctx, h+".")
		cancel()
		if err != nil {
			states[h], errs[h] = proxyNameWaiting, err
			continue
		}
		states[h] = proxyNameResolved
		for _, a := range got {
			addrs = append(addrs, a.Unmap().WithZone(""))
		}
	}
	t.mu.Lock()
	t.resolved = addrs
	changed := map[string]proxyNameState{}
	for h, st := range states {
		prev := t.hostState[h]
		if st == proxyNameWaiting && (prev == proxyNameResolved || prev == proxyNameLost) {
			st = proxyNameLost
		}
		if st != prev {
			changed[h] = st
		}
		t.hostState[h] = st
	}
	t.mu.Unlock()
	if t.log == nil {
		return
	}
	for h, st := range changed {
		switch st {
		case proxyNameWaiting:
			t.log.Info("waiting for the trusted proxy name to resolve; until then its X-Forwarded-For is ignored", "host", h, "err", errs[h])
		case proxyNameResolved:
			t.log.Info("trusted proxy name resolved", "host", h)
		case proxyNameLost:
			t.log.Warn("trusted proxy name no longer resolves; its X-Forwarded-For is ignored", "host", h, "err", errs[h])
		}
	}
}

// refreshSoon starts a background refresh unless one is running or the last
// one started less than proxyRefreshMin ago.
func (t *trustedProxies) refreshSoon() {
	if time.Since(time.Unix(0, t.lastRefresh.Load())) < proxyRefreshMin {
		return
	}
	if !t.refreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer t.refreshing.Store(false)
		t.refresh(context.Background())
	}()
}

// trustedProxiesFromConfig builds the trusted proxies from the configured
// TRUSTED_PROXIES value (config.Load: unset is "caddy") and starts resolving
// its host names. Empty trusts no peer. An invalid value, which config.Load
// refuses in every mode, is logged as an error and trusts no peer (a Config
// built without Load). lookup nil uses the system resolver.
func trustedProxiesFromConfig(v string, lookup func(ctx context.Context, host string) ([]netip.Addr, error), logger *slog.Logger) *trustedProxies {
	if strings.TrimSpace(v) == "" {
		logger.Info("TRUSTED_PROXIES is empty; X-Forwarded-For is ignored and every client is keyed by its direct peer address")
		return nil
	}
	tp, err := newTrustedProxies(v, lookup, logger)
	if err != nil {
		logger.Error("invalid TRUSTED_PROXIES; no proxy trusted", "err", err)
		return nil
	}
	if len(tp.hosts) > 0 {
		tp.refreshing.Store(true)
		go func() {
			defer tp.refreshing.Store(false)
			tp.refresh(context.Background())
		}()
	}
	return tp
}

// constEq is a constant-time string equality check.
func constEq(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// intQueryParam parses an integer query parameter; def when absent/invalid.
func intQueryParam(r *http.Request, name string, def int) int {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}
