package api

import (
	"context"
	"errors"
	"net/netip"
	"strconv"
	"sync"
	"time"
)

// rateLimiter is a small in-memory sliding-window limiter keyed by client
// address. Its state is per process: a restart empties it and each replica
// counts on its own.
type rateLimiter struct {
	mu     sync.Mutex
	hits   map[string][]time.Time
	limit  int
	window time.Duration
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		hits:   make(map[string][]time.Time),
		limit:  limit,
		window: window,
	}
}

// allow records an attempt for the client address addr and reports whether
// it is within the limit. The bucket is ipKey(addr): an IPv6 /64 shares one.
func (rl *rateLimiter) allow(addr string) bool {
	key := ipKey(addr)
	now := time.Now()
	cutoff := now.Add(-rl.window)

	rl.mu.Lock()
	defer rl.mu.Unlock()

	kept := rl.hits[key][:0]
	for _, t := range rl.hits[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= rl.limit {
		rl.hits[key] = kept
		return false
	}
	rl.hits[key] = append(kept, now)
	return true
}

// sweep drops entries whose timestamps have all aged out, bounding memory for
// keys (IPs) that stop sending requests. Call periodically.
func (rl *rateLimiter) sweep() {
	cutoff := time.Now().Add(-rl.window)
	rl.mu.Lock()
	defer rl.mu.Unlock()
	for key, times := range rl.hits {
		fresh := false
		for _, t := range times {
			if t.After(cutoff) {
				fresh = true
				break
			}
		}
		if !fresh {
			delete(rl.hits, key)
		}
	}
}

// failureCounter counts failures per client address bucket (ipKey) in a
// sliding window, separately from the requests that caused them: a caller
// asks retryAfter before the guarded operation and records a failure after
// it. In memory, per process.
type failureCounter struct {
	mu     sync.Mutex
	fails  map[string][]time.Time
	max    int
	window time.Duration
	now    func() time.Time
}

func newFailureCounter(max int, window time.Duration) *failureCounter {
	return &failureCounter{fails: map[string][]time.Time{}, max: max, window: window, now: time.Now}
}

// retryAfter is 0 while addr's bucket holds fewer than max failures in the
// window, otherwise the time until the oldest of them ages out.
func (c *failureCounter) retryAfter(addr string) time.Duration {
	key := ipKey(addr)
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.prune(key, now)
	if len(kept) < c.max {
		return 0
	}
	return kept[len(kept)-c.max].Add(c.window).Sub(now)
}

// record counts one failure for addr's bucket.
func (c *failureCounter) record(addr string) {
	key := ipKey(addr)
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fails[key] = append(c.prune(key, now), now)
}

// prune drops key's failures older than the window; c.mu is held.
func (c *failureCounter) prune(key string, now time.Time) []time.Time {
	cutoff := now.Add(-c.window)
	kept := c.fails[key][:0]
	for _, t := range c.fails[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(c.fails, key)
		return nil
	}
	c.fails[key] = kept
	return kept
}

// sweep drops buckets whose failures have all aged out.
func (c *failureCounter) sweep() {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.fails {
		c.prune(key, now)
	}
}

// dbGate bounds how many requests from unauthenticated callers use the
// database at once, so a flood of them cannot hold every pool connection the
// panel and the devices need. One client key (gateKey) holds at most perKey
// of the slots, so a single source never holds them all; a flood from many
// sources still competes for them. Callers without a key share the whole
// gate. A caller that gets no slot within the gate's wait is refused.
type dbGate struct {
	slots  chan struct{}
	wait   time.Duration
	perKey int

	mu   sync.Mutex
	keys map[string]*gateShare
}

// gateShare is one client key's share of a dbGate; users counts the
// callers holding or waiting for it, and the entry goes when the last one
// leaves.
type gateShare struct {
	slots chan struct{}
	users int
}

// errGateBusy: no slot of the gate freed up within its wait.
var errGateBusy = errors.New("database gate busy")

// newDBGate makes a gate of n slots, at most half of them (at least one)
// per client key.
func newDBGate(n int, wait time.Duration) *dbGate {
	return &dbGate{
		slots:  make(chan struct{}, n),
		wait:   wait,
		perKey: max(1, n/2),
		keys:   map[string]*gateShare{},
	}
}

// gateKey is addr's client key in a dbGate: its ipKey when addr is a
// public address, otherwise "" (no per-key share). A private, loopback or
// link-local address is usually a proxy many clients share (Caddy in front
// of MediaMTX's WebRTC, a reverse proxy not in TRUSTED_PROXIES), and a share
// per proxy would let one client behind it take that share from the rest.
func gateKey(addr string) string {
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return ""
	}
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || isSharedAddress(a) {
		return ""
	}
	return ipKey(addr)
}

// sharedAddressSpace is RFC 6598's carrier-grade NAT range.
var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

func isSharedAddress(a netip.Addr) bool { return sharedAddressSpace.Contains(a) }

// acquire takes one of key's slots (none for key "") and one of the gate's
// within the gate's wait (or until ctx ends); a free slot is taken even when
// ctx has ended. On success the caller must call release once.
func (g *dbGate) acquire(ctx context.Context, key string) (release func(), ok bool) {
	if key == "" {
		return g.acquireShared(ctx)
	}
	k := g.ref(key)
	var t *time.Timer
	defer func() {
		if t != nil {
			t.Stop()
		}
	}()
	take := func(slots chan struct{}) bool {
		select {
		case slots <- struct{}{}:
			return true
		default:
		}
		if t == nil {
			t = time.NewTimer(g.wait)
		}
		select {
		case slots <- struct{}{}:
			return true
		case <-t.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
	if !take(k.slots) {
		g.unref(key, k)
		return nil, false
	}
	if !take(g.slots) {
		<-k.slots
		g.unref(key, k)
		return nil, false
	}
	return func() {
		<-g.slots
		<-k.slots
		g.unref(key, k)
	}, true
}

// acquireShared is acquire without a per-key share.
func (g *dbGate) acquireShared(ctx context.Context) (release func(), ok bool) {
	select {
	case g.slots <- struct{}{}:
		return func() { <-g.slots }, true
	default:
	}
	t := time.NewTimer(g.wait)
	defer t.Stop()
	select {
	case g.slots <- struct{}{}:
		return func() { <-g.slots }, true
	case <-t.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
}

func (g *dbGate) ref(key string) *gateShare {
	g.mu.Lock()
	defer g.mu.Unlock()
	k := g.keys[key]
	if k == nil {
		k = &gateShare{slots: make(chan struct{}, g.perKey)}
		g.keys[key] = k
	}
	k.users++
	return k
}

func (g *dbGate) unref(key string, k *gateShare) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if k.users--; k.users == 0 {
		delete(g.keys, key)
	}
}

// do runs fn inside a slot taken for key; errGateBusy when none freed up.
func (g *dbGate) do(ctx context.Context, key string, fn func() error) error {
	release, ok := g.acquire(ctx, key)
	if !ok {
		return errGateBusy
	}
	defer release()
	return fn()
}

// retryAfterSeconds renders d as a Retry-After value, rounded up to whole
// seconds and at least 1.
func retryAfterSeconds(d time.Duration) string {
	n := int((d + time.Second - 1) / time.Second)
	if n < 1 {
		n = 1
	}
	return strconv.Itoa(n)
}

// logSampler lets one log line per key through per interval.
type logSampler struct {
	mu       sync.Mutex
	last     map[string]time.Time
	interval time.Duration
}

func newLogSampler(interval time.Duration) *logSampler {
	return &logSampler{last: map[string]time.Time{}, interval: interval}
}

// allow reports whether key may log now, and if so starts its interval.
func (l *logSampler) allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if t, ok := l.last[key]; ok && now.Sub(t) < l.interval {
		return false
	}
	l.last[key] = now
	return true
}

// sweep drops keys whose interval has passed.
func (l *logSampler) sweep() {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, t := range l.last {
		if now.Sub(t) >= l.interval {
			delete(l.last, k)
		}
	}
}

// pinGuard caps the number of failed attempts against a single key within
// a TTL that starts at the key's first failure. The public view links use
// it twice: per (slug, client bucket) and per slug.
type pinGuard struct {
	mu       sync.Mutex
	fails    map[string]int
	firstAt  map[string]time.Time
	maxFails int
	ttl      time.Duration
}

func newPinGuard(maxFails int, ttl time.Duration) *pinGuard {
	return &pinGuard{
		fails:    map[string]int{},
		firstAt:  map[string]time.Time{},
		maxFails: maxFails,
		ttl:      ttl,
	}
}

// blocked reports whether pin has already exhausted its failed-attempt budget.
func (g *pinGuard) blocked(pin string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if first, ok := g.firstAt[pin]; ok && time.Since(first) > g.ttl {
		delete(g.fails, pin)
		delete(g.firstAt, pin)
		return false
	}
	return g.fails[pin] >= g.maxFails
}

// recordFail increments the failed-attempt counter for pin.
func (g *pinGuard) recordFail(pin string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.firstAt[pin]; !ok {
		g.firstAt[pin] = time.Now()
	}
	g.fails[pin]++
}

// reset clears any recorded failures for key — call after a successful
// attempt so a legitimate user who fat-fingered a few tries beforehand does
// not stay one mistake away from tripping the guard.
func (g *pinGuard) reset(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.fails, key)
	delete(g.firstAt, key)
}

// sweep drops counters older than the TTL.
func (g *pinGuard) sweep() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for pin, first := range g.firstAt {
		if time.Since(first) > g.ttl {
			delete(g.fails, pin)
			delete(g.firstAt, pin)
		}
	}
}
