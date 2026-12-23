package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

// Path liveness. MediaMTX keeps a path ready for as long as its publisher's
// session exists, even after the publisher stops sending media, so ready alone
// does not mean live. A path is alive when it is ready and its publisher's
// byte counter advanced within livenessSilence. The counter is the publisher
// session's bytesReceived, which keeps rising on a static WHIP source without
// audio (RTCP/STUN) while the path's own bytesReceived freezes; the path
// counter is the fallback for source types without a session list.
//
// A background loop (run) samples MediaMTX every livenessSampleTTL, so the
// silence is measured from the first sample that saw the counter stop, not
// from whenever a viewer happens to ask; requests read that snapshot. A
// sample fails as a whole when the paths list or any session list it needs
// cannot be fetched. Failures are logged on transitions only: a Warn at the
// first failed sample, an Info with the outage length at the next good one.
//
// Per path it also keeps the time of the sample that last saw a ready path's
// counter grow (lastData), for the time of a derived "no_signal". That time
// outlives the path leaving the MediaMTX list and is dropped after
// livenessLastDataTTL. A path seen for the first time has no growth yet, so
// after a server restart the time is unknown until data arrives again.
//
// An observer (the stream session recorder) may hook the sampling: onSample
// gets every successful sample as one usage.PathObservation per listed path,
// onFailure every failed sample. Both run under fetchMu and must not block.

const (
	// livenessSilence is how long a ready path may go without its counter
	// advancing before it counts as offline.
	livenessSilence = 5 * time.Second
	// livenessSampleTTL is the background loop's sampling period.
	livenessSampleTTL = time.Second
	// livenessStaleAfter is the snapshot age at which alivePaths samples on
	// demand instead (loop stalled, or nothing sampled yet after start), and
	// the age past which the last good sample no longer stands in for a
	// failed one.
	livenessStaleAfter = 3 * time.Second
	// livenessLastDataTTL is the age past which a lastData time is dropped.
	livenessLastDataTTL = 24 * time.Hour
)

// livenessPathState is the last observation of one path.
type livenessPathState struct {
	ready      bool
	sourceID   string
	counter    int64
	advancedAt time.Time
	sessionAt  time.Time // sample that first saw the current publisher
	readyAt    time.Time // MediaMTX's readyTime of the path; zero when not given
}

// liveness tracks, in memory, which MediaMTX paths carry a live publisher.
type liveness struct {
	mtx *mtxClient
	log *slog.Logger     // discards until New wires the server logger
	now func() time.Time // swappable for tests

	// Sampling observer; nil = none. Set before run starts.
	onSample  func(at time.Time, obs []usage.PathObservation)
	onFailure func()

	// fetchMu is held across a MediaMTX fetch, so the loop and on-demand
	// callers never fetch concurrently and queued callers share one sample.
	// It also guards sampledAt, sampleErr and failingSince.
	fetchMu      sync.Mutex
	sampledAt    time.Time
	sampleErr    error
	failingSince time.Time // first failed sample of the current outage; zero while sampling works

	mu         sync.Mutex // guards paths, lastDataAt and goodAt
	paths      map[string]livenessPathState
	lastDataAt map[string]time.Time // path -> sample that last saw its counter grow
	goodAt     time.Time            // time of the last successful sample; zero until one
}

func newLiveness(mtx *mtxClient) *liveness {
	return &liveness{
		mtx:        mtx,
		log:        slog.New(slog.DiscardHandler),
		now:        time.Now,
		paths:      map[string]livenessPathState{},
		lastDataAt: map[string]time.Time{},
	}
}

// observe records one sample of the MediaMTX path list taken at `at`.
// sessions maps publisher source.id to bytesReceived, merged across every
// session list fetched for the sample. A ready, already known path whose
// counter grew records `at` as its lastData; lastData entries older than
// livenessLastDataTTL are dropped. It returns one observation per listed
// path: Alive is the verdict after the sample, Grew the lastData rule.
func (l *liveness) observe(at time.Time, paths map[string]mtxPath, sessions map[string]int64) []usage.PathObservation {
	l.mu.Lock()
	defer l.mu.Unlock()
	for name := range l.paths {
		if _, ok := paths[name]; !ok {
			delete(l.paths, name)
		}
	}
	obs := make([]usage.PathObservation, 0, len(paths))
	for name, p := range paths {
		prev, known := l.paths[name]
		counter := p.BytesReceived
		if _, hasSessions := sourceKickPath[p.Source.Type]; hasSessions {
			if b, ok := sessions[p.Source.ID]; ok {
				counter = b
			}
		}
		grew := counter > prev.counter
		dataGrew := grew && known && p.Ready
		if dataGrew {
			l.lastDataAt[name] = at
		}
		next := livenessPathState{
			ready:      p.Ready,
			sourceID:   p.Source.ID,
			counter:    counter,
			advancedAt: prev.advancedAt,
			sessionAt:  prev.sessionAt,
		}
		if p.ReadyTime != nil {
			next.readyAt, _ = time.Parse(time.RFC3339Nano, *p.ReadyTime)
		}
		newPublisher := !known || !prev.ready || prev.sourceID != p.Source.ID
		if newPublisher {
			next.sessionAt = at
		}
		if newPublisher || grew {
			next.advancedAt = at
		}
		l.paths[name] = next
		obs = append(obs, usage.PathObservation{
			Path:       name,
			SourceType: p.Source.Type,
			SourceID:   p.Source.ID,
			Alive:      next.aliveAt(at),
			Grew:       dataGrew,
		})
	}
	for name, t := range l.lastDataAt {
		if at.Sub(t) > livenessLastDataTTL {
			delete(l.lastDataAt, name)
		}
	}
	l.goodAt = at
	return obs
}

// aliveAt reports whether the path is ready and its counter advanced less
// than livenessSilence before `at`.
func (s livenessPathState) aliveAt(at time.Time) bool {
	return s.ready && at.Sub(s.advancedAt) < livenessSilence
}

// aliveAt reports, for every path of the last observation, whether it is
// ready and its counter advanced less than livenessSilence before `at`.
func (l *liveness) aliveAt(at time.Time) map[string]bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.aliveAtLocked(at)
}

func (l *liveness) aliveAtLocked(at time.Time) map[string]bool {
	out := make(map[string]bool, len(l.paths))
	for name, s := range l.paths {
		out[name] = s.aliveAt(at)
	}
	return out
}

// snapshot returns the liveness from the last successful sample without
// waiting on a MediaMTX fetch (it never takes fetchMu). fresh reports that
// sample as at most livenessStaleAfter old; when it is false, alive must not
// be trusted.
func (l *liveness) snapshot() (alive map[string]bool, fresh bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	return l.aliveAtLocked(now), l.freshLocked(now)
}

// freshLocked reports whether the last successful sample is at most
// livenessStaleAfter old at now. The caller holds mu.
func (l *liveness) freshLocked(now time.Time) bool {
	return !l.goodAt.IsZero() && now.Sub(l.goodAt) <= livenessStaleAfter
}

// publisherSession returns the time of the sample that first saw path's
// current publisher (zero for a path not in the last sample) and whether
// path is live in a fresh snapshot. Like snapshot, it never waits on a
// MediaMTX fetch.
func (l *liveness) publisherSession(path string) (start time.Time, live bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.paths[path]
	if !ok {
		return time.Time{}, false
	}
	now := l.now()
	return st.sessionAt, l.freshLocked(now) && st.aliveAt(now)
}

// publishing reports whether path is ready in a fresh snapshot: a publisher
// session exists, whether or not it is sending media (a stalled source is
// still publishing). Like snapshot, it never waits on a MediaMTX fetch.
func (l *liveness) publishing(path string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	st, ok := l.paths[path]
	return ok && st.ready && l.freshLocked(l.now())
}

// publisherSince reports whether path is ready in a fresh snapshot (as
// publishing does) and since when its publisher session exists: MediaMTX's
// readyTime, or the sample that first saw the publisher when MediaMTX gives
// none. fresh is false when the snapshot is stale and nothing is known. Like
// snapshot, it never waits on a MediaMTX fetch.
func (l *liveness) publisherSince(path string) (since time.Time, publishing, fresh bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.freshLocked(l.now()) {
		return time.Time{}, false, false
	}
	st, ok := l.paths[path]
	switch {
	case !ok || !st.ready:
		return time.Time{}, false, true
	case !st.readyAt.IsZero():
		return st.readyAt, true, true
	default:
		return st.sessionAt, true, true
	}
}

// lastData returns the time of the sample that last saw path's counter
// grow, if one is kept. Like snapshot, it never waits on a MediaMTX fetch.
func (l *liveness) lastData(path string) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t, ok := l.lastDataAt[path]
	return t, ok
}

// run samples MediaMTX at once and then every livenessSampleTTL until ctx is
// done. A slow fetch delays the next tick instead of piling fetches up.
func (l *liveness) run(ctx context.Context) {
	t := time.NewTicker(livenessSampleTTL)
	defer t.Stop()
	for {
		l.refresh(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// refresh takes one sample of MediaMTX into the snapshot.
func (l *liveness) refresh(ctx context.Context) {
	l.fetchMu.Lock()
	defer l.fetchMu.Unlock()
	_, _ = l.sampleLocked(ctx)
}

// alivePaths returns the liveness of every MediaMTX path from the snapshot
// the loop keeps, sampling on demand only when the snapshot is missing or
// livenessStaleAfter old. After a failed sample it keeps serving the last
// good one while that is at most livenessStaleAfter old; past that it
// returns the error, and callers treat liveness as unknown (stats answer
// 503, lists report every path offline without a stop reason). A failed
// sample is cached like a good one, so callers do not each wait out a
// timeout.
func (l *liveness) alivePaths(ctx context.Context) (map[string]bool, error) {
	l.fetchMu.Lock()
	defer l.fetchMu.Unlock()

	err := l.sampleErr
	if now := l.now(); l.sampledAt.IsZero() || now.Sub(l.sampledAt) >= livenessStaleAfter {
		_, err = l.sampleLocked(ctx)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if err != nil && !l.freshLocked(now) {
		return nil, err
	}
	return l.aliveAtLocked(now), nil
}

// sampleLocked fetches MediaMTX, folds the result into the observation,
// records the sample time and error and passes a successful sample to
// onSample. A failed fetch (paths list or a needed session list) folds
// nothing. The caller holds fetchMu.
func (l *liveness) sampleLocked(ctx context.Context) (map[string]bool, error) {
	// The sample is shared by every caller queued on fetchMu, so one caller
	// going away must not fail it; the client timeout still bounds the fetch.
	ctx = context.WithoutCancel(ctx)
	paths, err := l.mtx.listPaths(ctx)
	if err != nil {
		return nil, l.failLocked("paths", err)
	}

	collections := map[string]bool{}
	for _, p := range paths {
		if !p.Ready || p.Source.ID == "" {
			continue
		}
		if c, ok := sourceKickPath[p.Source.Type]; ok {
			collections[c] = true
		}
	}
	// Without its session list a path's liveness is unknown: neither the
	// path counter nor the previous observation stands in for it.
	sessions := map[string]int64{}
	for c := range collections {
		m, err := l.mtx.sessionBytes(ctx, c)
		if err != nil {
			return nil, l.failLocked(c, err)
		}
		for id, b := range m {
			sessions[id] = b
		}
	}

	at := l.now()
	obs := l.observe(at, paths, sessions)
	if !l.failingSince.IsZero() {
		l.log.Info("mediamtx liveness sampling recovered",
			"outage", at.Sub(l.failingSince).Round(time.Millisecond))
		l.failingSince = time.Time{}
	}
	l.sampledAt, l.sampleErr = at, nil
	if l.onSample != nil {
		l.onSample(at, obs)
	}
	return l.aliveAt(at), nil
}

// failLocked records a failed sample whose fetch of list ("paths" or a
// session collection) returned err, logs the first failure of an outage and
// tells onFailure. The caller holds fetchMu.
func (l *liveness) failLocked(list string, err error) error {
	now := l.now()
	if l.failingSince.IsZero() {
		l.log.Warn("mediamtx liveness sampling failed", "list", list, "err", err)
		l.failingSince = now
	}
	l.sampledAt, l.sampleErr = now, err
	if l.onFailure != nil {
		l.onFailure()
	}
	return err
}
