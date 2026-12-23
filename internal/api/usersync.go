package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

// userSyncCounts summarizes one sync pass.
type userSyncCounts struct {
	Synced        int
	MarkedDeleted int64
}

// userSyncer keeps the local users cache in step with the Zitadel directory:
// a slow periodic loop, an on-demand kick (opportunistic refresh from the
// admin users endpoint) and a manual POST /admin/users/sync. dir == nil means
// the directory is not configured; the cache then just serves whatever it has.
type userSyncer struct {
	dir  UsersDirectory
	st   Store
	log  *slog.Logger
	kick chan struct{}

	every      time.Duration // the loop's normal interval, also the spacing of two counted misses
	maxBackoff time.Duration
	now        func() time.Time                     // wall clock
	elapsed    func() time.Duration                 // monotonic time since origin
	origin     time.Time                            // wall clock when elapsed was 0
	after      func(time.Duration) <-chan time.Time // the loop's timer; time.After

	// pass is held for a whole SyncOnce: the loop's and the manual passes
	// never overlap.
	pass chan struct{}

	mu          sync.Mutex
	lift        time.Duration // added to clock once, see liftClock
	lifted      bool
	lastSync    time.Time // last successful pass
	lastAttempt time.Time // start of the most recent pass, successful or not
	lastErr     error
}

// newAccountGrace: a cached account created less than this long before a
// pass started is not marked deleted when the listing lacks it. Zitadel's
// user search reads a projection that may not show an account created
// moments ago, and handleCreateUser kicks a pass right after creating one.
const newAccountGrace = 10 * time.Minute

func newUserSyncer(dir UsersDirectory, st Store, log *slog.Logger) *userSyncer {
	start := time.Now()
	return &userSyncer{
		dir:        dir,
		st:         st,
		log:        log,
		kick:       make(chan struct{}, 1),
		every:      10 * time.Minute,
		maxBackoff: 2 * time.Minute,
		now:        time.Now,
		elapsed:    func() time.Duration { return time.Since(start) },
		origin:     start.Round(0),
		after:      time.After,
		pass:       make(chan struct{}, 1),
	}
}

// Kick asks the loop to sync as soon as possible (non-blocking).
func (u *userSyncer) Kick() {
	select {
	case u.kick <- struct{}{}:
	default:
	}
}

// KickIfStale kicks only when the most recent sync attempt (successful or
// not) is older than maxAge. Gating on the last ATTEMPT rather than the last
// SUCCESS is deliberate: while the directory is down, every SyncOnce fails
// and lastSync never advances, so gating on lastSync would make every
// incoming GET /admin/users enqueue a kick — run()'s select consumes it
// immediately, and backoff turns into retry-per-request.
func (u *userSyncer) KickIfStale(maxAge time.Duration) {
	u.mu.Lock()
	stale := time.Since(u.lastAttempt) > maxAge
	u.mu.Unlock()
	if stale {
		u.Kick()
	}
}

// run loops forever: a pass, then a wait for the next own pass, a retry or
// a kick. Returns immediately when the directory is not configured.
//
// The loop's own passes keep their cadence: a successful pass that started
// at or after the time the next own pass was due sets the next one to
// u.every after its own start; a kicked pass before that time, and the
// retries of a failed one, leave it where it is. So the second missed
// listing of a deleted account, which counts only from u.every after the
// first (MarkUsersDeletedExcept), comes from the second own pass after the
// deletion at the latest, whatever passes kicks start in between.
func (u *userSyncer) run(ctx context.Context) {
	if u.dir == nil {
		return
	}
	failures := 0
	var next, retry time.Time // next own pass; retry after a failure (zero: none)
	for {
		_, started, err := u.syncPass(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			wait := min(u.maxBackoff, time.Duration(1<<min(failures, 6))*time.Second)
			retry = u.clock().Add(wait)
			u.log.Warn("user directory sync failed; will retry", "attempt", failures, "retry_in", wait.String(), "err", err)
		} else {
			failures = 0
			retry = time.Time{}
			if !started.Before(next) {
				next = started.Add(u.every)
			}
		}
		// After a failure, wake for the retry unless the own pass falls
		// due before it; an own pass that is due already waits for the
		// retry too.
		wake := next
		if !retry.IsZero() && (retry.Before(next) || !next.After(u.clock())) {
			wake = retry
		}
		select {
		case <-ctx.Done():
			return
		case <-u.after(wake.Sub(u.clock())):
		case <-u.kick:
		}
	}
}

// clock is the time the loop schedules on and stamps its passes with: the
// wall clock when the syncer was made plus the monotonic time since, so a
// step of the wall clock moves neither the loop's passes nor the spacing of
// two misses. liftClock may raise it once.
func (u *userSyncer) clock() time.Time {
	u.mu.Lock()
	lift := u.lift
	u.mu.Unlock()
	return u.origin.Add(lift + u.elapsed())
}

// liftClock runs at the first pass of the process: when a previous process
// stored a first miss later than clock (the wall clock stepped back since
// that process started), it raises clock to that miss, so the second miss
// counts at most 10 minutes of this process after it starts.
func (u *userSyncer) liftClock(ctx context.Context) error {
	u.mu.Lock()
	done := u.lifted
	u.mu.Unlock()
	if done {
		return nil
	}
	latest, err := u.st.LatestFirstMiss(ctx)
	if err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if now := u.origin.Add(u.lift + u.elapsed()); latest.After(now) {
		u.lift += latest.Sub(now)
	}
	u.lifted = true
	return nil
}

// SyncOnce performs one full pass: list users (+ best-effort admin grants),
// upsert the cache and count absentees' missed passes (the store marks an
// account deleted at its second consecutive miss, counted only from u.every
// after the first). Counting is skipped on a failed, empty or incomplete
// listing so a broken PAT or a truncated page can never mark established
// accounts deleted. A call waits for a pass already running.
func (u *userSyncer) SyncOnce(ctx context.Context) (userSyncCounts, error) {
	counts, _, err := u.syncPass(ctx)
	return counts, err
}

// syncPass is SyncOnce; it also returns the time the pass started on clock,
// once it held the pass slot (zero when it never did). The spacing of two
// counted misses is measured on these times; the age of a row (created_at,
// the database's clock) is measured on the wall clock.
func (u *userSyncer) syncPass(ctx context.Context) (userSyncCounts, time.Time, error) {
	if u.dir == nil {
		return userSyncCounts{}, time.Time{}, zitadel.ErrNotConfigured
	}
	select {
	case u.pass <- struct{}{}:
	case <-ctx.Done():
		return userSyncCounts{}, time.Time{}, ctx.Err()
	}
	defer func() { <-u.pass }()
	wall := u.now()
	u.mu.Lock()
	u.lastAttempt = wall
	u.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if err := u.liftClock(ctx); err != nil {
		u.fail(err)
		return userSyncCounts{}, u.clock(), err
	}
	started := u.clock()

	listing, err := u.dir.ListUsers(ctx)
	if err != nil {
		u.fail(err)
		return userSyncCounts{}, started, err
	}
	zu := listing.Users

	admins := map[string]bool{}
	adminsKnown := false
	if subs, err := u.dir.ListAdminSubs(ctx); err != nil {
		u.log.Warn("zitadel admin grants unavailable; is_admin mirror not updated", "err", err)
	} else {
		// A genuinely successful grants listing always returns a non-nil slice
		// (zitadel.Client.ListAdminSubs builds it as out := []string{}, even
		// when zero users hold the role). (nil, nil) instead means
		// ZITADEL_PROJECT_ID is not configured on the server, so grants
		// listing was never attempted — leave the is_admin mirror untouched
		// rather than zeroing it out for every user.
		adminsKnown = subs != nil
		for _, s := range subs {
			admins[s] = true
		}
	}

	users := make([]store.User, 0, len(zu))
	subs := make([]string, 0, len(zu))
	for _, x := range zu {
		users = append(users, store.User{
			Sub: x.Sub, Email: x.Email, DisplayName: x.DisplayName, Username: x.Username,
			State: x.State, Locked: x.Locked, IsAdmin: admins[x.Sub],
		})
		subs = append(subs, x.Sub)
	}
	if err := u.st.UpsertUsers(ctx, users, adminsKnown); err != nil {
		u.fail(err)
		return userSyncCounts{}, started, err
	}

	var marked int64
	switch {
	case len(subs) == 0: // an empty directory listing is suspicious — never mass-delete
		u.log.Warn("zitadel directory listing empty; skipping deleted-marking")
	case !listing.Complete:
		u.log.Warn("zitadel directory listing incomplete; skipping deleted-marking",
			"total", listing.Total, "read", listing.Read)
	default:
		marked, err = u.st.MarkUsersDeletedExcept(ctx, subs, wall.Add(-newAccountGrace), started, u.every)
		if err != nil {
			u.fail(err)
			return userSyncCounts{}, started, err
		}
	}

	u.mu.Lock()
	u.lastSync = time.Now()
	u.lastErr = nil
	u.mu.Unlock()
	return userSyncCounts{Synced: len(users), MarkedDeleted: marked}, started, nil
}

func (u *userSyncer) fail(err error) {
	u.mu.Lock()
	u.lastErr = err
	u.mu.Unlock()
}

// statusBody is the `directory` object attached to admin users responses.
func (u *userSyncer) statusBody() map[string]any {
	u.mu.Lock()
	defer u.mu.Unlock()
	var last any
	if !u.lastSync.IsZero() {
		last = u.lastSync.UTC().Format(time.RFC3339)
	}
	return map[string]any{
		"configured":   u.dir != nil,
		"degraded":     u.dir != nil && u.lastErr != nil,
		"last_sync_at": last,
	}
}
