package api

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

const (
	// sessionQueueSize bounds the samples and events waiting for the
	// session recorder.
	sessionQueueSize = 256
	// sessionStoreTimeout bounds each store call of the session recorder.
	sessionStoreTimeout = 5 * time.Second
	// sessionRetryAfter is the pause after a failed load, save or lookup.
	sessionRetryAfter = 10 * time.Second
	// sessionNoStreamTTL is how long a live path without a stream is not
	// looked up again.
	sessionNoStreamTTL = time.Minute
)

// sessionItemKind names a queued sample or handler event.
type sessionItemKind string

const (
	kindSample   sessionItemKind = "sample"
	kindStopped  sessionItemKind = "stopped"
	kindEnded    sessionItemKind = "ended"
	kindRepaired sessionItemKind = "repaired"
	kindDeleted  sessionItemKind = "deleted"
	kindReported sessionItemKind = "reported"
)

// sessionItem is one entry of the recorder's queue.
type sessionItem struct {
	kind           sessionItemKind
	at             time.Time               // sample time, stop time or report time
	obs            []usage.PathObservation // sample
	gap            bool                    // sample: samples were lost or failed since the previous one
	path           string                  // events
	reason         string                  // stopped, ended
	source         string                  // reported
	localRecording *bool                   // reported
}

// sessionRecorder turns liveness samples and handler events into
// stream_sessions rows (usage.Tracker). The liveness hooks and the server's
// event methods only queue, never blocking: a sample that does not fit is
// dropped and the next queued one carries a gap, so the lost time does not
// count as silence; an event that does not fit is dropped with a warning
// (warnThrottle, per event kind). One goroutine (run) owns the tracker and
// makes every store call, each bounded by sessionStoreTimeout. The open
// sessions are loaded from the store before the first item is applied;
// until then samples are gaps and events are dropped. drain hands run the
// last round at shutdown. From the shutdown's start (stopping) what fails to
// reach the store is counted, not logged.
type sessionRecorder struct {
	st        Store
	log       *slog.Logger
	now       func() time.Time // swappable for tests
	bootAt    time.Time        // when the recorder was created (server start); swappable for tests
	warnEvery time.Duration    // how often run logs held warnings; swappable for tests
	items     chan sessionItem
	missed    atomic.Bool       // a sample was dropped or failed since the last queued one
	fullDrops *warnThrottle     // events dropped for a full queue, by kind
	drainReq  chan sessionDrain // buffered: a pending request is taken before the next item
	stopping  atomic.Bool       // the shutdown has begun (beginStatsShutdown or drain)
	pending   atomic.Int32      // for drain: rows and held stop reports not in the store as last noted, plus an event in hand not yet applied
	lost      atomic.Int32      // events dropped since the shutdown began

	// Owned by run.
	tracker       *usage.Tracker
	loaded        bool                   // open sessions adopted from the store
	loadAfter     time.Time              // no load attempt before
	saveAfter     time.Time              // no save attempt before
	noStream      map[string]time.Time   // path -> no lookup before (no stream, or the lookup failed)
	lateStops     map[string]sessionItem // path -> newest stop report the tracker refused, until the path's rows are saved
	unloadedDrops *warnThrottle          // events dropped before the open sessions were loaded, by kind
}

// sessionDrain asks run for the last round within ctx and the answer on done.
type sessionDrain struct {
	ctx  context.Context
	done chan int // buffered: run never waits for a caller that left
}

const (
	msgEventQueueFull = "stream session event dropped: queue full"
	msgEventUnloaded  = "stream session event dropped: open sessions not loaded"
)

func newSessionRecorder(st Store, log *slog.Logger) *sessionRecorder {
	return &sessionRecorder{
		st:            st,
		log:           log,
		now:           time.Now,
		bootAt:        time.Now(),
		warnEvery:     usageDropWarnEvery,
		items:         make(chan sessionItem, sessionQueueSize),
		fullDrops:     newWarnThrottle(),
		drainReq:      make(chan sessionDrain, 1),
		tracker:       usage.NewTracker(usage.NewSessionID),
		noStream:      map[string]time.Time{},
		lateStops:     map[string]sessionItem{},
		unloadedDrops: newWarnThrottle(),
	}
}

// sample is the liveness onSample hook. The first sample dropped after a
// queued one is logged.
func (r *sessionRecorder) sample(at time.Time, obs []usage.PathObservation) {
	gap := r.missed.Swap(false)
	select {
	case r.items <- sessionItem{kind: kindSample, at: at, obs: obs, gap: gap}:
		return
	default:
	}
	r.missed.Store(true)
	if !gap {
		r.log.Warn("stream session sample dropped: queue full", "queue", cap(r.items))
	}
}

// failed is the liveness onFailure hook.
func (r *sessionRecorder) failed() { r.missed.Store(true) }

// event queues a handler event.
func (r *sessionRecorder) event(it sessionItem) {
	select {
	case r.items <- it:
	default:
		r.warnEventDropped(r.fullDrops, msgEventQueueFull, it)
	}
}

// warnEventDropped logs a dropped event through t, by kind; a line that
// stands for more than one drop carries their number.
func (r *sessionRecorder) warnEventDropped(t *warnThrottle, msg string, it sessionItem) {
	attrs := []any{"event", string(it.kind), "path", it.path}
	if n, ok := t.note(r.now(), string(it.kind), attrs); ok {
		r.log.Warn(msg, withDropped(attrs, n)...)
	}
}

func withDropped(attrs []any, n int) []any {
	if n > 1 {
		return append(attrs, "dropped", n)
	}
	return attrs
}

// logHeldWarnings logs the dropped events that came within
// usageDropWarnEvery of their kind's previous line, once that is over.
func (r *sessionRecorder) logHeldWarnings() {
	now := r.now()
	r.fullDrops.flush(now, func(n int, attrs []any) { r.log.Warn(msgEventQueueFull, withDropped(attrs, n)...) })
	r.unloadedDrops.flush(now, func(n int, attrs []any) { r.log.Warn(msgEventUnloaded, withDropped(attrs, n)...) })
}

// run handles queued items in order until ctx is done or a drain request has
// been answered, and every warnEvery logs the held warnings. A pending drain
// request goes before the next queued item.
func (r *sessionRecorder) run(ctx context.Context) {
	tick := time.NewTicker(r.warnEvery)
	defer tick.Stop()
	for {
		select {
		case req := <-r.drainReq:
			req.done <- r.drainNow(req.ctx)
			return
		default:
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			r.logHeldWarnings()
		case it := <-r.items:
			r.apply(ctx, it)
		case req := <-r.drainReq:
			req.done <- r.drainNow(req.ctx)
			return
		}
	}
}

// drain asks run for the last round (drainNow), after which run returns, and
// reports what did not reach the store: what drainNow reports or, when run
// does not answer before ctx is done, what run last noted (pending and lost),
// plus the events left in the queue, which it takes off the queue. sample and
// event keep queueing; nothing takes the queue afterwards.
func (r *sessionRecorder) drain(ctx context.Context) (dropped int) {
	r.stopping.Store(true)
	req := sessionDrain{ctx: ctx, done: make(chan int, 1)}
	select {
	case r.drainReq <- req:
		select {
		case n := <-req.done:
			return n + r.dropQueuedEvents()
		case <-ctx.Done():
			select {
			case n := <-req.done:
				return n + r.dropQueuedEvents()
			default:
			}
		}
	case <-ctx.Done():
	}
	return r.notStored() + r.dropQueuedEvents()
}

// drainNow is the last round, on the calling goroutine and under ctx: it
// handles the queued items, saves every row that differs from the stored one,
// oldest first and regardless of the pause after a failed save, then hands
// the held stop reports to the store. It returns what did not reach the
// store: rows, held stop reports and events dropped since the shutdown began.
// Samples are observations, not writes, and are not counted. Without the
// open sessions loaded it loads and applies nothing. Once ctx is done it
// takes no further item. A panic is logged and the round ends.
func (r *sessionRecorder) drainNow(ctx context.Context) (dropped int) {
	defer func() {
		if p := recover(); p != nil {
			r.log.Warn("stream session drain failed", "panic", p)
			dropped = r.notStored()
		}
	}()
	if r.loaded {
		r.handleQueued(ctx)
		r.saveUnsaved(ctx)
		r.reportLateStops(ctx)
	}
	r.notePending()
	return r.notStored()
}

// notStored is what run last noted as not in the store: pending plus lost.
func (r *sessionRecorder) notStored() int {
	return int(r.pending.Load()) + int(r.lost.Load())
}

// quiet reports whether a failed store call goes unlogged: once ctx is done
// or the shutdown has begun. Once the shutdown has begun, what a failed load
// (its event, lost), save (its row) or stop report (held) leaves out of the
// store is counted; a failed lookup counts nothing, as samples are not
// counted.
func (r *sessionRecorder) quiet(ctx context.Context) bool {
	return ctx.Err() != nil || r.stopping.Load()
}

// handleQueued handles the queued items until the queue is empty or ctx is
// done.
func (r *sessionRecorder) handleQueued(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case it := <-r.items:
			r.apply(ctx, it)
		default:
			return
		}
	}
}

// apply is handleItem with pending kept for drain: an event counts in it
// until handle has applied it to the tracker (pending then counts its rows).
func (r *sessionRecorder) apply(ctx context.Context, it sessionItem) {
	if it.kind != kindSample {
		r.pending.Add(1)
	}
	r.handleItem(ctx, it)
}

// saveUnsaved saves the rows that differ from the stored ones, oldest first,
// until one fails or ctx is done, noting pending after each.
func (r *sessionRecorder) saveUnsaved(ctx context.Context) {
	for _, s := range r.tracker.Unsaved() {
		if ctx.Err() != nil || r.save(ctx, s) != nil {
			return
		}
		r.notePending()
	}
}

// dropQueuedEvents empties the queue and returns the number of events in it.
func (r *sessionRecorder) dropQueuedEvents() (n int) {
	for {
		select {
		case it := <-r.items:
			if it.kind != kindSample {
				n++
			}
		default:
			return n
		}
	}
}

// notePending records for drain the rows and held stop reports not in the
// store.
func (r *sessionRecorder) notePending() {
	r.pending.Store(int32(len(r.tracker.Unsaved()) + len(r.lateStops)))
}

// handleItem is handle, then notePending, with a panic contained: the item
// is lost and logged, and the samples up to the next one count as a gap.
func (r *sessionRecorder) handleItem(ctx context.Context, it sessionItem) {
	defer func() {
		if p := recover(); p != nil {
			r.log.Warn("stream session item failed", "item", string(it.kind), "panic", p)
			r.tracker.Gap()
		}
	}()
	r.handle(ctx, it)
	r.notePending()
}

// handle applies one item to the tracker, saves the sessions whose rows
// changed and hands the held stop reports of saved paths to the store. Before
// those store calls it notes what is not in the store (pending). Store
// failures and events dropped before the open sessions are loaded are logged
// unless quiet; an event dropped once the shutdown has begun is counted
// (lost).
func (r *sessionRecorder) handle(ctx context.Context, it sessionItem) {
	if !r.ensureLoaded(ctx) {
		switch {
		case it.kind == kindSample:
			r.tracker.Gap()
		case r.stopping.Load():
			r.lost.Add(1)
		case ctx.Err() == nil:
			r.warnEventDropped(r.unloadedDrops, msgEventUnloaded, it)
		}
		return
	}
	switch it.kind {
	case kindSample:
		r.applySample(ctx, it)
	case kindStopped:
		// A report Stop refused (no open session, or one about the session
		// before the open one) may still rewrite the stream's last session
		// ended as no_signal, once the store holds the path's rows
		// (reportLateStops). An open session is the stream's last, so the
		// store leaves it alone.
		if !r.tracker.Stop(it.path, it.reason, it.at) {
			r.lateStops[it.path] = it
		}
	case kindEnded:
		r.tracker.End(it.path, it.reason)
	case kindRepaired:
		r.tracker.EndRepaired(it.path)
	case kindDeleted:
		r.tracker.StreamDeleted(it.path)
	case kindReported:
		r.tracker.Report(it.at, it.path, it.source, it.localRecording)
	}
	r.notePending()
	r.flush(ctx)
	r.reportLateStops(ctx)
}

// ensureLoaded adopts the store's open sessions once, after closing those
// silent for usage.SessionSilence when the recorder started; a later load
// keeps that cutoff. A failed load is retried after sessionRetryAfter.
func (r *sessionRecorder) ensureLoaded(ctx context.Context) bool {
	if r.loaded {
		return true
	}
	if r.now().Before(r.loadAfter) {
		return false
	}
	sctx, cancel := context.WithTimeout(ctx, sessionStoreTimeout)
	open, err := r.st.PrepareOpenSessions(sctx, r.bootAt.Add(-usage.SessionSilence))
	cancel()
	if err != nil {
		r.loadAfter = r.now().Add(sessionRetryAfter)
		if !r.quiet(ctx) {
			r.log.Warn("stream sessions load failed", "err", err)
		}
		return false
	}
	for _, s := range open {
		r.tracker.Adopt(s)
	}
	r.loaded = true
	r.log.Info("stream sessions resumed", "count", len(open))
	return true
}

// applySample observes a sample and starts a session for each candidate
// whose path belongs to a stream. A path without a stream is not looked up
// again for sessionNoStreamTTL, one whose lookup failed for
// sessionRetryAfter.
func (r *sessionRecorder) applySample(ctx context.Context, it sessionItem) {
	if it.gap {
		r.tracker.Gap()
	}
	now := r.now()
	for path, until := range r.noStream {
		if !now.Before(until) {
			delete(r.noStream, path)
		}
	}
	for _, c := range r.tracker.Observe(it.at, it.obs) {
		if _, skip := r.noStream[c.Path]; skip {
			continue
		}
		sctx, cancel := context.WithTimeout(ctx, sessionStoreTimeout)
		st, found, err := r.st.LookupSessionStream(sctx, c.Path)
		cancel()
		switch {
		case err != nil:
			r.noStream[c.Path] = r.now().Add(sessionRetryAfter)
			if !r.quiet(ctx) {
				r.log.Warn("stream session lookup failed", "path", c.Path, "err", err)
			}
		case !found:
			r.noStream[c.Path] = r.now().Add(sessionNoStreamTTL)
		default:
			r.tracker.Start(it.at, c, st)
		}
	}
}

// reportLateStops hands each held stop report whose path has no unsaved row
// left to the store, so the store already holds the session it may concern,
// noting pending after each. Once ctx is done the rest stay held.
func (r *sessionRecorder) reportLateStops(ctx context.Context) {
	if len(r.lateStops) == 0 {
		return
	}
	unsaved := map[string]bool{}
	for _, s := range r.tracker.Dirty() {
		unsaved[s.Path] = true
	}
	for _, path := range slices.Collect(maps.Keys(r.lateStops)) { // lateStop may hold a report again
		if ctx.Err() != nil {
			return
		}
		if unsaved[path] {
			continue
		}
		it := r.lateStops[path]
		delete(r.lateStops, path)
		r.lateStop(ctx, it)
		r.notePending()
	}
}

// lateStop hands a stop report the tracker refused to the store. When quiet,
// a report that fails stays held, to be counted; otherwise it is dropped
// with a warning.
func (r *sessionRecorder) lateStop(ctx context.Context, it sessionItem) {
	sctx, cancel := context.WithTimeout(ctx, sessionStoreTimeout)
	defer cancel()
	if _, err := r.st.LateStopReport(sctx, it.path, it.reason, it.at); err != nil {
		if r.quiet(ctx) {
			r.lateStops[it.path] = it
			return
		}
		r.log.Warn("stream session late stop report failed", "path", it.path, "err", err)
	}
}

// flush saves the sessions whose rows changed, oldest first, so a closed
// session reaches the store before the next open one of its stream. A failed
// save ends the round and pauses saving for sessionRetryAfter; the tracker
// keeps the rows due.
func (r *sessionRecorder) flush(ctx context.Context) {
	if r.now().Before(r.saveAfter) {
		return
	}
	for _, s := range r.tracker.Dirty() {
		if err := r.save(ctx, s); err != nil {
			r.saveAfter = r.now().Add(sessionRetryAfter)
			return
		}
	}
}

// save writes s under sessionStoreTimeout and records it as saved. A failure
// is logged unless quiet.
func (r *sessionRecorder) save(ctx context.Context, s usage.Session) error {
	sctx, cancel := context.WithTimeout(ctx, sessionStoreTimeout)
	err := r.st.SaveSession(sctx, s)
	cancel()
	if err != nil {
		if !r.quiet(ctx) {
			r.log.Warn("stream session save failed", "path", s.Path, "err", err)
		}
		return err
	}
	r.tracker.Saved(s)
	return nil
}

// sessionStopped queues the phone's accepted stop report for the session of
// path. Without statistics it does nothing.
func (s *server) sessionStopped(path, reason string, stoppedAt time.Time) {
	if s.sessions == nil {
		return
	}
	s.sessions.event(sessionItem{kind: kindStopped, at: stoppedAt, path: path, reason: reason})
}

// sessionEnded queues the end of path's open session for reason.
func (s *server) sessionEnded(path, reason string) {
	if s.sessions == nil {
		return
	}
	s.sessions.event(sessionItem{kind: kindEnded, path: path, reason: reason})
}

// sessionRepaired queues the end of path's open session as unpaired after
// the live stream was paired with a new device; its publisher stays free to
// open the new device's session.
func (s *server) sessionRepaired(path string) {
	if s.sessions == nil {
		return
	}
	s.sessions.event(sessionItem{kind: kindRepaired, path: path})
}

// sessionDeleted queues the end of path's open session after its stream was
// deleted.
func (s *server) sessionDeleted(path string) {
	if s.sessions == nil {
		return
	}
	s.sessions.event(sessionItem{kind: kindDeleted, path: path})
}

// sessionReported queues the app's source report for path, dated now.
func (s *server) sessionReported(path, source string, localRecording *bool) {
	if s.sessions == nil {
		return
	}
	s.sessions.event(sessionItem{kind: kindReported, at: s.sessions.now(), path: path, source: source, localRecording: localRecording})
}
