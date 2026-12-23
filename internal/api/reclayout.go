package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
)

const (
	recLayoutTTL = 10 * time.Minute // since last use
	// recLayoutMaxBytes bounds the memory of the cached layouts (about 4.6 MB
	// per hour of 15 fps video with audio).
	recLayoutMaxBytes int64 = 128 << 20

	recLayoutBuilds = 2 // concurrent layout builds across all keys
	// recLayoutBuildsPerCaller: concurrent builds of one client key
	// (gateKey); callers without one (private addresses) share all slots.
	recLayoutBuildsPerCaller = max(1, recLayoutBuilds/2)

	// recFailTTL: how long a failed build of a key is answered from the
	// failure cache instead of being retried; recFailMax bounds that cache.
	recFailTTL = 10 * time.Second
	recFailMax = 4096
)

// recLayoutCache keeps built MP4 layouts of recordings so that the many
// Range requests of one playback do not re-parse the segments. Entries expire
// recLayoutTTL after their last use; while the finished layouts weigh more
// than maxBytes the least recently used go, but the last one stays. One
// build per key runs at a time, one per group (the files of one recording),
// recLayoutBuildsPerCaller per client key and recLayoutBuilds in all.
type recLayoutCache struct {
	mu       sync.Mutex
	now      func() time.Time // injectable clock
	ttl      time.Duration
	maxBytes int64
	sizeOf   func(*recmux.Layout) int64 // weight of a layout (MemSize)
	entries  map[string]*recLayoutEntry
	failed   map[string]recFailure // failed builds by key, until expiry
	groups   *keyedMutex           // one build per group
	sem      chan struct{}         // build slots
	callers  map[string]*gateShare // build slots per client key (mu)
	builds   int                   // number of build calls (diagnostics, tests)
}

// recFailure is a failed build, answered for its key until until.
type recFailure struct {
	err   error
	until time.Time
}

type recLayoutEntry struct {
	ready    chan struct{} // closed when the build finishes
	layout   *recmux.Layout
	err      error
	size     int64 // sizeOf(layout)
	lastUsed time.Time
}

func newRecLayoutCache() *recLayoutCache {
	return &recLayoutCache{
		now:      time.Now,
		ttl:      recLayoutTTL,
		maxBytes: recLayoutMaxBytes,
		sizeOf:   (*recmux.Layout).MemSize,
		entries:  map[string]*recLayoutEntry{},
		failed:   map[string]recFailure{},
		groups:   newKeyedMutex(),
		sem:      make(chan struct{}, recLayoutBuilds),
		callers:  map[string]*gateShare{},
	}
}

func recLayoutKey(path string, start time.Time, duration time.Duration) string {
	return path + "|" + start.UTC().Format(time.RFC3339Nano) + "|" + duration.String()
}

// recLayoutKeyWhole is the key of a whole recording (whole=1) cut at duration.
func recLayoutKeyWhole(path string, start time.Time, duration time.Duration) string {
	return recLayoutKey(path, start, duration) + "|whole"
}

// recLayoutGroupWhole is the build group of every cut of the whole recording
// starting at start.
func recLayoutGroupWhole(path string, start time.Time) string {
	return path + "|" + start.UTC().Format(time.RFC3339Nano)
}

// done reports whether the entry's build has finished.
func (e *recLayoutEntry) done() bool {
	select {
	case <-e.ready:
		return true
	default:
		return false
	}
}

// has reports whether key has a layout, finished or being built.
func (c *recLayoutCache) has(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.entries[key]
	return ok
}

// failedErr is the error a failed build of key is answered with until
// recFailTTL ends; nil when there is none.
func (c *recLayoutCache) failedErr(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, ok := c.failed[key]
	if !ok || !c.now().Before(f.until) {
		return nil
	}
	return f.err
}

// fail answers key with err for recFailTTL, as a failed build of key would
// be; errors of a request that went away are not kept.
func (c *recLayoutCache) fail(key string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweepLocked(c.now())
	c.failLocked(key, err)
}

func (c *recLayoutCache) failLocked(key string, err error) {
	if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && len(c.failed) < recFailMax {
		c.failed[key] = recFailure{err: err, until: c.now().Add(recFailTTL)}
	}
}

// get is getFor without a client key.
func (c *recLayoutCache) get(ctx context.Context, key, group string, build func() (*recmux.Layout, error)) (*recmux.Layout, error) {
	return c.getFor(ctx, "", key, group, build)
}

// getFor returns the layout for key, building it with build when absent.
// A build first takes one of caller's slots (none for caller "") and only
// then registers the key, so requests of other callers for the same key do
// not wait behind that caller's slot: the first to get a slot builds and the
// rest wait for its build. Then it takes its group's lock and one of the
// recLayoutBuilds slots; a caller waiting for its own slot holds no group. A
// failed (or panicking) build is not cached as a layout; its error answers
// the key for recFailTTL, unless the build stopped because its request went
// away.
func (c *recLayoutCache) getFor(ctx context.Context, caller, key, group string, build func() (*recmux.Layout, error)) (*recmux.Layout, error) {
	releaseCaller := func() {}
	slot := false
	for {
		c.mu.Lock()
		now := c.now()
		c.sweepLocked(now)
		if f, ok := c.failed[key]; ok {
			c.mu.Unlock()
			releaseCaller()
			return nil, f.err
		}
		if e, ok := c.entries[key]; ok {
			e.lastUsed = now
			c.mu.Unlock()
			releaseCaller()
			select {
			case <-e.ready:
				if errors.Is(e.err, context.Canceled) && ctx.Err() == nil {
					return c.getFor(ctx, caller, key, group, build) // the building request left before building
				}
				return e.layout, e.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if slot {
			break // c.mu held
		}
		c.mu.Unlock()
		rel, err := c.callerSlot(ctx, caller)
		if err != nil {
			return nil, err
		}
		releaseCaller, slot = rel, true
	}
	e := &recLayoutEntry{ready: make(chan struct{}), lastUsed: c.now()}
	c.entries[key] = e
	c.builds++
	c.mu.Unlock()

	var layout *recmux.Layout
	unlock, err := c.groups.lock(ctx, group)
	if err == nil {
		select {
		case c.sem <- struct{}{}:
			layout, err = safeBuild(build)
			<-c.sem
		case <-ctx.Done():
			err = ctx.Err()
		}
		unlock()
	}
	releaseCaller()

	c.mu.Lock()
	e.layout, e.err = layout, err
	if err == nil {
		e.size = c.sizeOf(layout)
	}
	close(e.ready)
	if c.entries[key] == e { // not invalidated meanwhile
		if err != nil {
			delete(c.entries, key)
			c.failLocked(key, err)
		} else {
			e.lastUsed = c.now()
			c.evictLocked(e)
		}
	}
	c.mu.Unlock()
	return layout, err
}

// callerSlot takes one of caller's recLayoutBuildsPerCaller build slots,
// waiting until ctx ends; caller "" takes none.
func (c *recLayoutCache) callerSlot(ctx context.Context, caller string) (release func(), err error) {
	if caller == "" {
		return func() {}, nil
	}
	c.mu.Lock()
	k := c.callers[caller]
	if k == nil {
		k = &gateShare{slots: make(chan struct{}, recLayoutBuildsPerCaller)}
		c.callers[caller] = k
	}
	k.users++
	c.mu.Unlock()
	unref := func() {
		c.mu.Lock()
		if k.users--; k.users == 0 {
			delete(c.callers, caller)
		}
		c.mu.Unlock()
	}
	select {
	case k.slots <- struct{}{}:
		return func() { <-k.slots; unref() }, nil
	case <-ctx.Done():
		unref()
		return nil, ctx.Err()
	}
}

// safeBuild runs build, turning a panic (a corrupt segment can make the
// parser panic) into an error.
func safeBuild(build func() (*recmux.Layout, error)) (l *recmux.Layout, err error) {
	defer func() {
		if p := recover(); p != nil {
			l, err = nil, fmt.Errorf("recording layout build panicked: %v", p)
		}
	}()
	return build()
}

// sweepLocked drops finished entries unused for longer than the TTL and
// expired failures.
func (c *recLayoutCache) sweepLocked(now time.Time) {
	for k, e := range c.entries {
		if e.done() && now.Sub(e.lastUsed) > c.ttl {
			delete(c.entries, k)
		}
	}
	for k, f := range c.failed {
		if !now.Before(f.until) {
			delete(c.failed, k)
		}
	}
}

// evictLocked removes least recently used finished entries other than keep,
// the one just built, while the finished entries weigh more than maxBytes.
func (c *recLayoutCache) evictLocked(keep *recLayoutEntry) {
	for {
		var total int64
		var oldestKey string
		var oldest *recLayoutEntry
		for k, e := range c.entries {
			if !e.done() {
				continue
			}
			total += e.size
			if e != keep && (oldest == nil || e.lastUsed.Before(oldest.lastUsed)) {
				oldestKey, oldest = k, e
			}
		}
		if total <= c.maxBytes || oldest == nil {
			return
		}
		delete(c.entries, oldestKey)
	}
}

// invalidate drops the entry of key only while it still holds stale, the
// layout whose Open failed; a newer (or in-flight) entry is left alone.
func (c *recLayoutCache) invalidate(key string, stale *recmux.Layout) {
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && e.done() && e.layout == stale {
		delete(c.entries, key)
	}
	c.mu.Unlock()
}

// invalidatePath drops every entry and failure of a stream path.
func (c *recLayoutCache) invalidatePath(path string) {
	prefix := path + "|"
	c.mu.Lock()
	for k := range c.entries {
		if strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		}
	}
	for k := range c.failed {
		if strings.HasPrefix(k, prefix) {
			delete(c.failed, k)
		}
	}
	c.mu.Unlock()
}

func (c *recLayoutCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *recLayoutCache) buildCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.builds
}
