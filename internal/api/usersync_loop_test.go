package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

// loopClock is the sync loop's clock and timer in these tests: real time
// moves only by set, which fires the timers that are due; the wall clock is
// real time plus an offset that step changes, as a clock step does. Every
// call of after is reported on armed, so a test knows when the loop has
// finished a pass and waits again.
type loopClock struct {
	mu     sync.Mutex
	real   time.Time     // the monotonic time line
	offset time.Duration // the wall clock is real + offset
	start  time.Time     // real time when the syncer was made
	timers []loopTimer
	armed  chan struct{}
}

type loopTimer struct {
	at time.Time
	c  chan time.Time
}

// newLoopClock makes s's clock: real time start, the wall clock offset
// from it.
func newLoopClock(s *userSyncer, start time.Time, offset time.Duration) *loopClock {
	c := &loopClock{real: start, offset: offset, start: start, armed: make(chan struct{})}
	s.now = c.Now
	s.after = c.After
	s.elapsed = c.elapsed
	s.origin = start.Add(offset)
	return c
}

// Now is the wall clock.
func (c *loopClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.real.Add(c.offset)
}

// Real is real time.
func (c *loopClock) Real() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.real
}

func (c *loopClock) elapsed() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.real.Sub(c.start)
}

// step moves the wall clock by d; real time and the timers stay.
func (c *loopClock) step(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

func (c *loopClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	c.mu.Lock()
	// The loop waits on its latest timer only; an earlier one is abandoned.
	c.timers = c.timers[:0]
	if d <= 0 {
		ch <- c.real
	} else {
		c.timers = append(c.timers, loopTimer{at: c.real.Add(d), c: ch})
	}
	c.mu.Unlock()
	c.armed <- struct{}{}
	return ch
}

// next is the earliest pending timer; ok=false when none is pending.
func (c *loopClock) next() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.timers) == 0 {
		return time.Time{}, false
	}
	at := c.timers[0].at
	for _, t := range c.timers[1:] {
		if t.at.Before(at) {
			at = t.at
		}
	}
	return at, true
}

// set moves real time to t and fires every timer due by then; it returns
// the number fired.
func (c *loopClock) set(t time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.real = t
	n := 0
	kept := c.timers[:0]
	for _, tm := range c.timers {
		if tm.at.After(t) {
			kept = append(kept, tm)
			continue
		}
		tm.c <- t
		n++
	}
	c.timers = kept
	return n
}

// loopDir lists a set of accounts the test changes while the loop runs,
// and records the real time of every listing.
type loopDir struct {
	*fakeDir
	clock *loopClock

	mu       sync.Mutex
	users    map[string]string // sub → Zitadel state
	fail     bool              // ListUsers fails
	listings []time.Time
}

func (d *loopDir) ListUsers(context.Context) (zitadel.Listing, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listings = append(d.listings, d.clock.Real())
	if d.fail {
		return zitadel.Listing{}, errors.New("zitadel unreachable")
	}
	l := zitadel.Listing{Complete: true}
	for sub, state := range d.users {
		l.Users = append(l.Users, zitadel.User{Sub: sub, Username: sub, State: state})
	}
	l.Total, l.Read = uint64(len(l.Users)), len(l.Users)
	return l, nil
}

func (d *loopDir) ListAdminSubs(context.Context) ([]string, error) { return []string{}, nil }

func (d *loopDir) setState(sub, state string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if state == "" {
		delete(d.users, sub)
		return
	}
	d.users[sub] = state
}

func (d *loopDir) setClock(c *loopClock) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.clock = c
}

func (d *loopDir) setFail(fail bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fail = fail
}

func (d *loopDir) times() []time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.listings)
}

// userStater reads one cached account's state: the fake store or Postgres.
type userStater interface {
	GetUser(ctx context.Context, sub string) (store.User, bool, error)
}

// loopRig runs userSyncer.run on a loopClock that starts at base, over a
// directory listing "keep-1" and "gone-1" (both active).
type loopRig struct {
	t      *testing.T
	s      *userSyncer
	clock  *loopClock
	dir    *loopDir
	store  Store
	st     userStater
	base   time.Time
	cancel context.CancelFunc
	done   chan struct{}
}

// newLoopRig starts the loop; its first pass runs at base, 0:00. The clock
// starts an hour after the real time, so the rows that pass creates are
// older than newAccountGrace for every later pass.
func newLoopRig(t *testing.T, st Store) *loopRig {
	t.Helper()
	base := time.Now().Add(time.Hour).Truncate(time.Second)
	dir := &loopDir{fakeDir: &fakeDir{}, users: map[string]string{"keep-1": "active", "gone-1": "active"}}
	s := newUserSyncer(dir, st, syncLogger())
	clock := newLoopClock(s, base, 0)
	dir.clock = clock
	ctx, cancel := context.WithCancel(context.Background())
	r := &loopRig{t: t, s: s, clock: clock, dir: dir, store: st, st: st.(userStater), base: base, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		s.run(ctx)
	}()
	t.Cleanup(r.stop)
	r.waitArmed() // the first pass, at 0:00
	return r
}

// restart stops the loop and starts a new syncer on the same store and
// directory at real time base+at, its wall clock offset from real time: a
// server restart after the wall clock stepped by offset.
func (r *loopRig) restart(at, offset time.Duration) {
	r.t.Helper()
	r.stop()
	s := newUserSyncer(r.dir, r.store, syncLogger())
	clock := newLoopClock(s, r.at(at), offset)
	r.dir.setClock(clock)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.s, r.clock, r.cancel, r.done = s, clock, cancel, done
	go func() {
		defer close(done)
		s.run(ctx)
	}()
	r.waitArmed() // the new process's first pass
}

func (r *loopRig) stop() {
	r.cancel()
	// The loop may be blocked reporting a new timer.
	for {
		select {
		case <-r.done:
			return
		case <-r.clock.armed:
		}
	}
}

func (r *loopRig) waitArmed() {
	r.t.Helper()
	select {
	case <-r.clock.armed:
	case <-time.After(10 * time.Second):
		r.t.Fatal("the sync loop did not come back to its wait")
	}
}

func (r *loopRig) at(d time.Duration) time.Time { return r.base.Add(d) }

// advance moves the clock to base+d and waits for the pass a due timer
// starts.
func (r *loopRig) advance(d time.Duration) {
	r.t.Helper()
	if r.clock.set(r.at(d)) > 0 {
		r.waitArmed()
	}
}

func (r *loopRig) since(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := t.Sub(r.base)
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
}

func (r *loopRig) state(sub string) string {
	r.t.Helper()
	u, ok, err := r.st.GetUser(context.Background(), sub)
	if err != nil || !ok {
		r.t.Fatalf("GetUser(%s) = %+v, %v, %v", sub, u, ok, err)
	}
	return u.State
}

// runUntil advances the clock from event to event (the loop's own timers
// and the kicks, given as offsets from base, none at the same moment as a
// timer) up to end, running fn after each and stopping when it returns
// true. It returns the clock time at which fn returned true, zero if it
// never did.
func (r *loopRig) runUntil(end time.Duration, kicks []time.Duration, fn func() bool) time.Time {
	r.t.Helper()
	kicks = slices.Clone(kicks)
	for {
		nextTimer, hasTimer := r.clock.next()
		var nextKick time.Time
		if len(kicks) > 0 {
			nextKick = r.at(kicks[0])
		}
		switch {
		case len(kicks) > 0 && (!hasTimer || nextKick.Before(nextTimer)):
			if nextKick.After(r.at(end)) {
				return time.Time{}
			}
			kicks = kicks[1:]
			r.clock.set(nextKick)
			r.s.Kick()
			r.waitArmed()
		case hasTimer:
			if nextTimer.After(r.at(end)) {
				return time.Time{}
			}
			if r.clock.set(nextTimer) > 0 {
				r.waitArmed()
			}
		default:
			return time.Time{}
		}
		if fn() {
			return r.clock.Real()
		}
	}
}

// loopStores runs fn against the fake store and, with TEST_DB_URL, against
// Postgres.
func loopStores(t *testing.T, fn func(t *testing.T, newStore func(t *testing.T) Store)) {
	t.Run("fake", func(t *testing.T) {
		fn(t, func(*testing.T) Store { return &fakeStore{users: map[string]store.User{}} })
	})
	t.Run("postgres", func(t *testing.T) {
		fn(t, func(t *testing.T) Store { return newPGStore(t) })
	})
}

// The loop runs its own pass every 10 minutes whatever passes a kick runs
// in between: a kicked pass moves the next one neither earlier nor later.
func TestUserSyncLoopCadenceIgnoresKicks(t *testing.T) {
	r := newLoopRig(t, &fakeStore{users: map[string]store.User{}})
	kicks := []time.Duration{3 * time.Minute, 9*time.Minute + 59*time.Second, 19*time.Minute + 50*time.Second}
	r.runUntil(30*time.Minute, kicks, func() bool { return false })
	var got []string
	for _, l := range r.dir.times() {
		got = append(got, r.since(l))
	}
	want := []string{"0:00", "3:00", "9:59", "10:00", "19:50", "20:00", "30:00"}
	if !slices.Equal(got, want) {
		t.Fatalf("listings at %v, want %v", got, want)
	}
}

// An account deleted in Zitadel's console is refused (state deleted in the
// users cache) between 10 and 20 minutes after the deletion, whatever
// passes kicks start in between: the first complete listing without it
// records a miss, the first pass that starts at least 10 minutes later
// marks it, and the loop's own passes are 10 minutes apart. The account's
// row is older than newAccountGrace.
func TestUserSyncConsoleDeletionBound(t *testing.T) {
	m := time.Minute
	cases := []struct {
		name    string
		deleted time.Duration
		kicks   []time.Duration
		marked  time.Duration // when the cache marks it deleted
	}{
		{"no kicks", 1 * time.Second, nil, 20 * m},
		// The review's case: before the fix the kick at 19:50 moved the
		// loop's next pass to 29:50.
		{"kick 10 s before the loop's pass", 1 * time.Second, []time.Duration{19*m + 50*time.Second}, 20 * m},
		// A kicked pass records the first miss: the loop's pass 5 minutes
		// later counts nothing, the one after marks.
		{"first miss by a kicked pass", 4 * m, []time.Duration{5 * m}, 20 * m},
		// Kicks at every half minute: the kicked pass at 1:30 records the
		// first miss, the one at 11:30 marks.
		{"kicks every minute", 30 * time.Second, halfMinutes(1, 29), 11*m + 30*time.Second},
		{"deleted just before the loop's pass", 9*m + 59*time.Second, []time.Duration{15 * m, 19*m + 59*time.Second}, 20 * m},
	}
	loopStores(t, func(t *testing.T, newStore func(*testing.T) Store) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := newLoopRig(t, newStore(t))
				r.advance(tc.deleted)
				r.dir.setState("gone-1", "")
				got := r.runUntil(40*m, tc.kicks, func() bool { return r.state("gone-1") == "deleted" })
				if got.IsZero() {
					var at []string
					for _, l := range r.dir.times() {
						at = append(at, r.since(l))
					}
					t.Fatalf("gone-1 still %q at 40:00; listings at %v", r.state("gone-1"), at)
				}
				if want := r.at(tc.marked); !got.Equal(want) {
					t.Fatalf("gone-1 marked deleted at %s, want %s", r.since(got), r.since(want))
				}
				if d := got.Sub(r.at(tc.deleted)); d < 10*m || d > 20*m {
					t.Fatalf("marked %v after the deletion, want 10 to 20 minutes", d)
				}
				if s := r.state("keep-1"); s != "active" {
					t.Fatalf("keep-1 = %q, want active", s)
				}
			})
		}
	})
}

// halfMinutes returns from:30 to to:30, one minute apart.
func halfMinutes(from, to int) []time.Duration {
	var out []time.Duration
	for i := from; i <= to; i++ {
		out = append(out, time.Duration(i)*time.Minute+30*time.Second)
	}
	return out
}

// A manual sync marks the account as soon as 10 minutes have passed since
// the pass that recorded the first miss: when a kicked pass recorded it,
// that is before the loop's own pass that would mark it.
func TestUserSyncManualSyncAfterKickedFirstMiss(t *testing.T) {
	loopStores(t, func(t *testing.T, newStore func(*testing.T) Store) {
		r := newLoopRig(t, newStore(t))
		r.advance(4 * time.Minute)
		r.dir.setState("gone-1", "")
		r.advance(5 * time.Minute)
		r.s.Kick() // records the first miss
		r.waitArmed()
		for _, tc := range []struct {
			at   time.Duration
			want string
		}{
			{14*time.Minute + 59*time.Second, "active"},
			{15 * time.Minute, "deleted"},
		} {
			r.clock.set(r.at(tc.at))
			if _, err := r.s.SyncOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := r.state("gone-1"); got != tc.want {
				t.Fatalf("after a manual sync at %s: gone-1 = %q, want %q", r.since(r.at(tc.at)), got, tc.want)
			}
		}
	})
}

// A deactivation made in Zitadel's console applies at the loop's next
// pass, at most 10 minutes later, or at once with a manual sync.
func TestUserSyncConsoleDeactivationBound(t *testing.T) {
	loopStores(t, func(t *testing.T, newStore func(*testing.T) Store) {
		r := newLoopRig(t, newStore(t))
		r.advance(time.Second)
		r.dir.setState("gone-1", "inactive")
		got := r.runUntil(30*time.Minute, nil, func() bool { return r.state("gone-1") == "inactive" })
		if want := r.at(10 * time.Minute); !got.Equal(want) {
			t.Fatalf("console deactivation applied at %s, want 10:00", r.since(got))
		}
		r.dir.setState("keep-1", "inactive")
		r.advance(12 * time.Minute)
		if _, err := r.s.SyncOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s := r.state("keep-1"); s != "inactive" {
			t.Fatalf("keep-1 after a manual sync = %q, want inactive", s)
		}
	})
}

// A pass that fails is retried after a backoff; a retry that succeeds
// before the loop's own pass is due does not move that pass.
func TestUserSyncFailedKickedPassKeepsCadence(t *testing.T) {
	r := newLoopRig(t, &fakeStore{users: map[string]store.User{}})
	r.advance(10 * time.Minute)
	r.advance(15 * time.Minute)
	r.dir.setFail(true)
	r.s.Kick()
	r.waitArmed() // the kicked pass failed; a retry is due 2 s later
	r.dir.setFail(false)
	r.runUntil(30*time.Minute, nil, func() bool { return false })
	var got []string
	for _, l := range r.dir.times() {
		got = append(got, r.since(l))
	}
	want := []string{"0:00", "10:00", "15:00", "15:02", "20:00", "30:00"}
	if !slices.Equal(got, want) {
		t.Fatalf("listings at %v, want %v", got, want)
	}
}

// A failed pass is retried after a growing backoff, also when it was the
// loop's own pass (now overdue), and the first pass that succeeds again
// sets the next own pass 10 minutes after itself.
func TestUserSyncFailedPassBacksOff(t *testing.T) {
	r := newLoopRig(t, &fakeStore{users: map[string]store.User{}})
	r.dir.setFail(true)
	r.advance(10 * time.Minute) // the loop's own pass fails
	for _, gap := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second} {
		at, ok := r.clock.next()
		if !ok || !at.Equal(r.clock.Real().Add(gap)) {
			t.Fatalf("after a failed pass at %s: next pass at %s (pending %v), want %v later", r.since(r.clock.Real()), r.since(at), ok, gap)
		}
		r.advance(at.Sub(r.base))
	}
	r.dir.setFail(false)
	at, _ := r.clock.next()
	r.advance(at.Sub(r.base)) // succeeds
	if next, ok := r.clock.next(); !ok || !next.Equal(at.Add(10*time.Minute)) {
		t.Fatalf("after the pass at %s succeeded: next pass at %s, want 10 minutes later", r.since(at), r.since(next))
	}
}

// A step of the wall clock after the first miss moves neither the loop's
// passes nor the spacing of the two misses: the passes are stamped from the
// monotonic clock, so the account is marked by the loop's second pass after
// the deletion as without a step.
func TestUserSyncClockStepAfterFirstMiss(t *testing.T) {
	m := time.Minute
	cases := []struct {
		name  string
		step  time.Duration
		kicks []time.Duration
	}{
		{"back 0.2 s", -200 * time.Millisecond, nil},
		{"back 5 min", -5 * m, nil},
		{"forward 5 min, kicked pass at 15:30", 5 * m, []time.Duration{15*m + 30*time.Second}},
	}
	loopStores(t, func(t *testing.T, newStore func(*testing.T) Store) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := newLoopRig(t, newStore(t))
				r.advance(time.Second)
				r.dir.setState("gone-1", "")
				r.advance(10 * m) // the loop's pass records the first miss
				r.advance(15 * m)
				r.clock.step(tc.step)
				got := r.runUntil(40*m, tc.kicks, func() bool { return r.state("gone-1") == "deleted" })
				if want := r.at(20 * m); !got.Equal(want) {
					var at []string
					for _, l := range r.dir.times() {
						at = append(at, r.since(l))
					}
					t.Fatalf("gone-1 marked deleted at %s, want 20:00; listings at %v", r.since(got), at)
				}
			})
		}
	})
}

// A restart after the first miss: the new process stamps its passes from
// the wall clock, but never before the latest first miss stored. After a
// backward step the account is marked by the new process's second pass at
// the latest, as without a step; a forward step since the previous process
// started counts at the restart.
func TestUserSyncRestartAfterFirstMiss(t *testing.T) {
	m := time.Minute
	cases := []struct {
		name   string
		offset time.Duration // wall clock minus real time in the new process
		marked time.Duration
	}{
		{"clock unchanged", 0, 23 * m},
		{"clock 0.2 s back", -200 * time.Millisecond, 23 * m},
		{"clock 5 min back", -5 * m, 23 * m},
		{"clock 30 min back", -30 * m, 23 * m},
		// Stamps 21:00 at the restart, 11 minutes after the first miss.
		{"clock 8 min forward", 8 * m, 13 * m},
	}
	loopStores(t, func(t *testing.T, newStore func(*testing.T) Store) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := newLoopRig(t, newStore(t))
				r.advance(time.Second)
				r.dir.setState("gone-1", "")
				r.advance(10 * m) // the loop's pass records the first miss
				r.restart(13*m, tc.offset)
				got := r.at(13 * m)
				if r.state("gone-1") != "deleted" {
					got = r.runUntil(70*m, nil, func() bool { return r.state("gone-1") == "deleted" })
				}
				if want := r.at(tc.marked); !got.Equal(want) {
					var at []string
					for _, l := range r.dir.times() {
						at = append(at, r.since(l))
					}
					t.Fatalf("gone-1 marked deleted at %s, want %s; listings at %v", r.since(got), r.since(want), at)
				}
			})
		}
	})
}
