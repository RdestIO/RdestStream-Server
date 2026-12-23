package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

const (
	// usageQueueSize bounds the statistics writes waiting for the store.
	usageQueueSize = 1024
	// usageWriteTimeout bounds each statistics write.
	usageWriteTimeout = 5 * time.Second
	// usageDropWarnEvery spaces the repeated warnings of the statistics
	// workers (dropped and failed writes, dropped session events).
	usageDropWarnEvery = time.Minute
	// deviceInfoTTL is how long a device row's reported app fields are
	// remembered.
	deviceInfoTTL = time.Hour
)

// asyncWriter runs statistics writes one at a time off the request path.
// submit never blocks: with the queue full the write is dropped. Dropped and
// failed writes are logged through warnThrottle; run logs the held lines.
// drain hands run the queue's last round at shutdown. From the shutdown's
// start (stopping) a failed write is counted, not logged.
type asyncWriter struct {
	log       *slog.Logger
	jobs      chan usageJob
	now       func() time.Time
	warnEvery time.Duration   // how often run logs held warnings; swappable for tests
	drops     *warnThrottle   // writes dropped for a full queue
	fails     *warnThrottle   // writes that failed or panicked
	drainReq  chan asyncDrain // buffered: a pending request is taken before the next write
	stopping  atomic.Bool     // the shutdown has begun (beginStatsShutdown or drain)
	busy      atomic.Int32    // 1 while a write runs
	failed    atomic.Int32    // writes that failed since the shutdown began
}

type usageJob struct {
	name string
	fn   func(ctx context.Context) error
}

// asyncDrain asks run to drain the queue within ctx and answer on done.
type asyncDrain struct {
	ctx  context.Context
	done chan int // buffered: run never waits for a caller that left
}

func newAsyncWriter(log *slog.Logger, size int) *asyncWriter {
	return &asyncWriter{
		log:       log,
		jobs:      make(chan usageJob, size),
		now:       time.Now,
		warnEvery: usageDropWarnEvery,
		drops:     newWarnThrottle(),
		fails:     newWarnThrottle(),
		drainReq:  make(chan asyncDrain, 1),
	}
}

// submit queues fn and reports whether it fit. A dropped write is logged at
// the first drop, then at most once per usageDropWarnEvery with the number
// of drops since the previous warning.
func (w *asyncWriter) submit(name string, fn func(ctx context.Context) error) bool {
	select {
	case w.jobs <- usageJob{name: name, fn: fn}:
		return true
	default:
	}
	attrs := []any{"write", name}
	if n, ok := w.drops.note(w.now(), "", attrs); ok {
		w.warnDropped(n, attrs)
	}
	return false
}

func (w *asyncWriter) warnDropped(n int, attrs []any) {
	w.log.Warn("usage write dropped", append(attrs, "dropped", n, "queue", cap(w.jobs))...)
}

func (w *asyncWriter) warnFailed(n int, attrs []any) {
	w.log.Warn("usage write failed", append(attrs, "failed", n)...)
}

// logHeldWarnings logs the drops and failures that came within
// usageDropWarnEvery of their previous line, once that interval is over.
func (w *asyncWriter) logHeldWarnings() {
	now := w.now()
	w.drops.flush(now, w.warnDropped)
	w.fails.flush(now, w.warnFailed)
}

// run executes queued writes one at a time, each under usageWriteTimeout,
// until ctx is done or a drain request has been answered; a pending drain
// request goes before the next queued write. A failed or panicking write is
// logged, or counted once the shutdown has begun; nothing is logged once ctx
// is done. Every warnEvery the held warnings are logged.
func (w *asyncWriter) run(ctx context.Context) {
	tick := time.NewTicker(w.warnEvery)
	defer tick.Stop()
	for {
		select {
		case req := <-w.drainReq:
			req.done <- w.drainNow(req.ctx)
			return
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			w.logHeldWarnings()
		case j := <-w.jobs:
			w.busy.Store(1)
			if err := w.do(ctx, j); err != nil {
				switch {
				case w.stopping.Load():
					w.failed.Add(1)
				case ctx.Err() == nil:
					w.noteFailed(j, err)
				}
			}
			w.busy.Store(0)
		case req := <-w.drainReq:
			req.done <- w.drainNow(req.ctx)
			return
		}
	}
}

func (w *asyncWriter) noteFailed(j usageJob, err error) {
	attrs := []any{"write", j.name, "err", err}
	if n, ok := w.fails.note(w.now(), "", attrs); ok {
		w.warnFailed(n, attrs)
	}
}

// drain asks run for the queue's last round (drainNow), after which run
// returns, and reports the writes not done: those that failed since the
// shutdown began, the one still running when run has not answered before
// ctx is done,
// and the queued ones, which it takes off the queue. submit keeps queueing;
// nothing takes the queue afterwards.
func (w *asyncWriter) drain(ctx context.Context) (dropped int) {
	w.stopping.Store(true)
	req := asyncDrain{ctx: ctx, done: make(chan int, 1)}
	select {
	case w.drainReq <- req:
		select {
		case n := <-req.done:
			return n + w.dropQueued()
		case <-ctx.Done():
			select {
			case n := <-req.done:
				return n + w.dropQueued()
			default:
			}
		}
	case <-ctx.Done():
	}
	return w.lost() + w.dropQueued()
}

// drainNow runs the queued writes on the calling goroutine, each under ctx
// and usageWriteTimeout, until the queue is empty or ctx is done, and returns
// the writes that failed since the shutdown began; a write that fails is not
// logged. Once ctx is done it takes no further write.
func (w *asyncWriter) drainNow(ctx context.Context) (dropped int) {
	for ctx.Err() == nil {
		select {
		case j := <-w.jobs:
			w.busy.Store(1)
			if err := w.do(ctx, j); err != nil {
				w.failed.Add(1)
			}
			w.busy.Store(0)
		default:
			return w.lost()
		}
	}
	return w.lost()
}

// lost is the write running and those that failed since the shutdown began. A
// failure is added before busy drops, and busy is read first, so a write
// ending meanwhile is counted, at worst twice, never missed.
func (w *asyncWriter) lost() int {
	busy := int(w.busy.Load())
	return busy + int(w.failed.Load())
}

// dropQueued empties the queue and returns the number of writes it held.
func (w *asyncWriter) dropQueued() (n int) {
	for {
		select {
		case <-w.jobs:
			n++
		default:
			return n
		}
	}
}

// do runs one write under usageWriteTimeout; a panic becomes its error.
func (w *asyncWriter) do(ctx context.Context, j usageJob) (err error) {
	jctx, cancel := context.WithTimeout(ctx, usageWriteTimeout)
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return j.fn(jctx)
}

// warnThrottle spaces repeated warnings, per key: the first occurrence is
// logged at once, later ones at most once per usageDropWarnEvery, the line
// counting the occurrences since the previous one. flush logs what a burst
// left unlogged. Safe for concurrent use.
type warnThrottle struct {
	mu   sync.Mutex
	keys map[string]*warnCount
}

type warnCount struct {
	n        int       // occurrences not logged yet
	attrs    []any     // attributes of the latest of them
	loggedAt time.Time // last line; zero = none yet
}

func newWarnThrottle() *warnThrottle {
	return &warnThrottle{keys: map[string]*warnCount{}}
}

// note counts one occurrence of key at now with attrs. It reports whether to
// log it now and how many occurrences that line stands for.
func (t *warnThrottle) note(now time.Time, key string, attrs []any) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.keys[key]
	if c == nil {
		c = &warnCount{}
		t.keys[key] = c
	}
	c.n++
	if !c.loggedAt.IsZero() && now.Sub(c.loggedAt) < usageDropWarnEvery {
		c.attrs = attrs
		return 0, false
	}
	n := c.n
	c.n, c.attrs, c.loggedAt = 0, nil, now
	return n, true
}

// flush calls emit, outside the lock, for each key with occurrences not
// logged yet and usageDropWarnEvery since its last line, with their number
// and the latest one's attributes.
func (t *warnThrottle) flush(now time.Time, emit func(n int, attrs []any)) {
	type line struct {
		n     int
		attrs []any
	}
	var due []line
	t.mu.Lock()
	for _, c := range t.keys {
		if c.n > 0 && now.Sub(c.loggedAt) >= usageDropWarnEvery {
			due = append(due, line{c.n, c.attrs})
			c.n, c.attrs, c.loggedAt = 0, nil, now
		}
	}
	t.mu.Unlock()
	for _, l := range due {
		emit(l.n, l.attrs)
	}
}

// usageDevice is the device token a handler resolved: its hash, the team of
// its stream, and whether the request counts as paired (a pairing request
// binds the new token but is not paired yet).
type usageDevice struct {
	TokenHash string
	TeamID    *string
	Paired    bool
}

// usageContext is what appUsage hands to the handlers of its routes.
type usageContext struct {
	info   usage.AppInfo
	device usageDevice
}

type usageContextKey struct{}

// markUsageDevice records the device a handler resolved for the request's
// statistics. Outside appUsage it does nothing.
func markUsageDevice(r *http.Request, d usageDevice) {
	if uc, ok := r.Context().Value(usageContextKey{}).(*usageContext); ok {
		uc.device = d
	}
}

// requestAppInfo returns the app headers appUsage parsed; zero outside it.
func requestAppInfo(r *http.Request) usage.AppInfo {
	if uc, ok := r.Context().Value(usageContextKey{}).(*usageContext); ok {
		return uc.info
	}
	return usage.AppInfo{}
}

// appUsage wraps the app's routes (/app*, /devices/pair, /devices/me/*).
// After the handler answers, a request with a valid install id is recorded
// as the installation's daily activity, and a request whose handler marked
// a device token stores the app fields on that device row when they changed.
// Both are only queued; the store is never called on the request path.
// Without statistics the request passes through untouched.
func (s *server) appUsage(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.usageWriter == nil {
			next.ServeHTTP(w, r)
			return
		}
		uc := &usageContext{info: usage.ParseAppInfo(r.Header)}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), usageContextKey{}, uc)))
		s.queueAppUsage(uc.info, uc.device, s.usageNow())
	})
}

// queueAppUsage queues the activity and device-row writes of one request. A
// write that fails or does not fit in the queue releases its throttle entry,
// so the next request tries again.
func (s *server) queueAppUsage(info usage.AppInfo, dev usageDevice, now time.Time) {
	if info.InstallID == "" {
		return
	}
	s.queueActivity(info, dev, now)
	if dev.TokenHash != "" && s.deviceInfo.changed(dev.TokenHash, info, now) {
		hash := dev.TokenHash
		if !s.usageWriter.submit("device app info", func(ctx context.Context) error {
			err := s.st.SetDeviceAppInfo(ctx, hash, info)
			if err != nil {
				s.deviceInfo.forget(hash)
			}
			return err
		}) {
			s.deviceInfo.forget(hash)
		}
	}
}

// queueActivity queues the request's activity write when the throttle admits
// it. An unpaired write (Admit keeps Paired from the installation's earlier
// request that day while it remembers it) also needs the daily cap
// (usage.ActivityCap); a refused one is not remembered by the throttle, and
// the day's first refusal is logged.
func (s *server) queueActivity(info usage.AppInfo, dev usageDevice, now time.Time) {
	a := usage.Activity{Day: usage.DayOf(now, s.usageLoc), Info: info, Paired: dev.Paired}
	if dev.TeamID != nil {
		a.TeamID = *dev.TeamID
	}
	eff, ok := s.activity.Admit(now, a)
	if !ok {
		return
	}
	installID := info.InstallID
	if !eff.Paired {
		if ok, first := s.activityCap.Admit(eff.Day, installID); !ok {
			s.activity.Forget(installID)
			if first {
				s.log.Warn("app activity cap reached: new installations without a device token are not recorded until the day ends",
					"limit", usage.UnpairedActivityLimit, "day", usage.FormatDay(eff.Day))
			}
			return
		}
	}
	if !s.usageWriter.submit("app activity", func(ctx context.Context) error {
		err := s.st.UpsertAppActivity(ctx, eff, now)
		if err != nil {
			s.activity.Forget(installID)
		}
		return err
	}) {
		s.activity.Forget(installID)
	}
}

// seedActivityCap counts today's unpaired activity rows already in the store
// against the daily cap, so a restart does not reset it. It runs while the
// server is built, before any request, bounded by usageWriteTimeout; a failed
// read leaves the count at zero.
func (s *server) seedActivityCap() {
	day := usage.DayOf(s.usageNow(), s.usageLoc)
	ctx, cancel := context.WithTimeout(context.Background(), usageWriteTimeout)
	defer cancel()
	ids, err := s.st.UnpairedActivityInstalls(ctx, day)
	if err != nil {
		s.log.Warn("app activity cap: today's installations not read; counting from zero", "err", err)
		return
	}
	s.activityCap.Seed(day, ids)
	s.log.Info("app activity cap resumed", "count", len(ids), "day", usage.FormatDay(day))
}

// deviceInfoCache remembers the app fields last queued for each device token,
// so an unchanged device row is not rewritten on every poll. Only resolved
// tokens reach it, which bounds it by the number of paired devices.
type deviceInfoCache struct {
	mu      sync.Mutex
	entries map[string]deviceInfoEntry // by token hash
}

type deviceInfoEntry struct {
	info usage.AppInfo
	at   time.Time // when info was remembered
}

func newDeviceInfoCache() *deviceInfoCache {
	return &deviceInfoCache{entries: make(map[string]deviceInfoEntry)}
}

// changed reports whether info differs from what is remembered for tokenHash
// (or nothing is), and then remembers info with now.
func (c *deviceInfoCache) changed(tokenHash string, info usage.AppInfo, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[tokenHash]; ok && e.info == info {
		return false
	}
	c.entries[tokenHash] = deviceInfoEntry{info: info, at: now}
	return true
}

// forget drops what is remembered for tokenHash.
func (c *deviceInfoCache) forget(tokenHash string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, tokenHash)
}

// sweep drops entries remembered more than deviceInfoTTL before now.
func (c *deviceInfoCache) sweep(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for h, e := range c.entries {
		if now.Sub(e.at) > deviceInfoTTL {
			delete(c.entries, h)
		}
	}
}
