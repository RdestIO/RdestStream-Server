package store_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func u(sub, name, email string) store.User {
	return store.User{Sub: sub, DisplayName: name, Email: email, Username: name, State: "active"}
}

func TestUpsertAndSearchUsers(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	users := []store.User{u("u-1", "Anna Norris", "anna@example.com"), u("u-2", "John Kirby", "john@example.com")}
	if err := st.UpsertUsers(ctx, users, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	// Full list, total matches.
	got, total, err := st.SearchUsers(ctx, store.UserQuery{Limit: 10})
	if err != nil || total != 2 || len(got) != 2 {
		t.Fatalf("search all = %d/%d, err %v", len(got), total, err)
	}
	if got[0].DisplayName != "Anna Norris" { // ordered by lower(display_name)
		t.Fatalf("order: got %q first", got[0].DisplayName)
	}
	if got[0].SyncedAt == nil {
		t.Fatalf("synced_at not set on upsert")
	}

	// Search by q matches name/email/sub, case-insensitive.
	for _, q := range []string{"anna", "ANNA@", "u-1"} {
		got, total, err = st.SearchUsers(ctx, store.UserQuery{Q: q, Limit: 10})
		if err != nil || total != 1 || got[0].Sub != "u-1" {
			t.Fatalf("q=%q: got %d/%d err %v", q, len(got), total, err)
		}
	}

	// Pagination.
	got, total, err = st.SearchUsers(ctx, store.UserQuery{Limit: 1, Offset: 1})
	if err != nil || total != 2 || len(got) != 1 || got[0].Sub != "u-2" {
		t.Fatalf("page2 = %+v total %d err %v", got, total, err)
	}

	// Re-upsert updates identity but keeps blocked; updateAdmin=false keeps is_admin.
	users[0].DisplayName = "Anna Renamed"
	users[0].IsAdmin = true
	if err := st.UpsertUsers(ctx, users, true); err != nil {
		t.Fatalf("upsert2: %v", err)
	}
	one, found, err := st.GetUser(ctx, "u-1")
	if err != nil || !found || one.DisplayName != "Anna Renamed" || !one.IsAdmin {
		t.Fatalf("after update: %+v found=%v err=%v", one, found, err)
	}
	users[0].IsAdmin = false
	if err := st.UpsertUsers(ctx, users, false); err != nil { // grants unknown: do not touch is_admin
		t.Fatalf("upsert3: %v", err)
	}
	one, _, _ = st.GetUser(ctx, "u-1")
	if !one.IsAdmin {
		t.Fatalf("updateAdmin=false must keep is_admin=true")
	}
}

// TestUpsertUsersAdminFlagPinnedAfterManualWrite verifies the "manual write
// wins one sync cycle" rule in UpsertUsers: a manual SetUserAdminFlag write
// must survive one immediately-following sync pass (which may be carrying a
// stale/lagging grants read), and only the pass after that may overwrite it.
// age moves a users timestamp column of sub back by d, as if written that
// long ago.
func age(t *testing.T, st *store.Store, column, sub string, d time.Duration) {
	t.Helper()
	if _, err := st.PoolForTest().Exec(context.Background(),
		`UPDATE users SET `+column+` = `+column+` - make_interval(secs => $2) WHERE sub = $1`, sub, d.Seconds()); err != nil {
		t.Fatalf("age %s: %v", column, err)
	}
}

// An admin flag the panel wrote stays while store.PanelWriteHold runs, over
// any number of sync passes whose grants listing lags; after it the listing
// applies.
func TestUpsertUsersAdminFlagHeldAfterPanelWrite(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	seed := u("p-1", "Pinned", "pinned@example.com")
	if err := st.UpsertUsers(ctx, []store.User{seed}, true); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if found, err := st.SetUserAdminFlag(ctx, "p-1", true); err != nil || !found {
		t.Fatalf("set admin flag: found=%v err=%v", found, err)
	}
	stale := seed
	stale.IsAdmin = false
	for i := 0; i < 3; i++ {
		if err := st.UpsertUsers(ctx, []store.User{stale}, true); err != nil {
			t.Fatalf("upsert (held pass %d): %v", i, err)
		}
		if one, _, _ := st.GetUser(ctx, "p-1"); !one.IsAdmin {
			t.Fatalf("pass %d within the hold reverted the panel's grant: %+v", i, one)
		}
	}
	age(t, st, "admin_set_at", "p-1", store.PanelWriteHold+time.Second)
	if err := st.UpsertUsers(ctx, []store.User{stale}, true); err != nil {
		t.Fatalf("upsert (after hold): %v", err)
	}
	if one, _, _ := st.GetUser(ctx, "p-1"); one.IsAdmin {
		t.Fatalf("is_admin must follow the listing once the hold ends: %+v", one)
	}
}

// syncSpacing stands for the sync interval passed as the misses' spacing.
const syncSpacing = 10 * time.Minute

// spacedPasses returns successive listing times one syncSpacing apart.
func spacedPasses() func() time.Time {
	at := time.Now()
	return func() time.Time {
		at = at.Add(syncSpacing)
		return at
	}
}

// Two passes counting a missed listing each mark the row deleted; a listing
// that shows it in between resets the count.
func TestMarkUsersDeletedExcept(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-2", "B", "b@x")}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	cut := time.Now().Add(time.Minute)
	next := spacedPasses()
	if n, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, cut, next(), syncSpacing); err != nil || n != 0 {
		t.Fatalf("first miss marked = %d, err %v, want 0", n, err)
	}
	if n, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1", "u-2"}, cut, next(), syncSpacing); err != nil || n != 0 {
		t.Fatalf("listed again marked = %d, err %v, want 0", n, err)
	}
	if n, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, cut, next(), syncSpacing); err != nil || n != 0 {
		t.Fatalf("miss after a reset marked = %d, err %v, want 0", n, err)
	}
	if n, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, cut, next(), syncSpacing); err != nil || n != 1 {
		t.Fatalf("second consecutive miss marked = %d, err %v, want 1", n, err)
	}
	got, _, _ := st.SearchUsers(ctx, store.UserQuery{State: "deleted", Limit: 10})
	if len(got) != 1 || got[0].Sub != "u-2" {
		t.Fatalf("deleted = %+v", got)
	}
	if n, _ := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, cut, next(), syncSpacing); n != 0 {
		t.Fatalf("third mark = %d, want 0", n)
	}
}

// A second miss counts only from one spacing after the first: passes in
// between neither count nor mark, two passes at once count one miss, and an
// upsert that lists the account clears the first.
func TestMarkUsersDeletedExceptSpacesMisses(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-2", "B", "b@x"), u("u-3", "C", "c@x")}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	cut := time.Now().Add(time.Minute)
	t0 := time.Now()
	present := []string{"u-1", "u-3"}
	for _, at := range []time.Time{t0, t0.Add(time.Second), t0.Add(syncSpacing - time.Second)} {
		if n, err := st.MarkUsersDeletedExcept(ctx, present, cut, at, syncSpacing); err != nil || n != 0 {
			t.Fatalf("miss at +%v marked = %d, err %v, want 0", at.Sub(t0), n, err)
		}
	}
	if n, err := st.MarkUsersDeletedExcept(ctx, present, cut, t0.Add(syncSpacing), syncSpacing); err != nil || n != 1 {
		t.Fatalf("miss one spacing after the first marked = %d, err %v, want 1", n, err)
	}

	t1 := t0.Add(time.Hour)
	var wg sync.WaitGroup
	var marked atomic.Int64
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, cut, t1, syncSpacing)
			if err != nil {
				t.Errorf("concurrent mark: %v", err)
			}
			marked.Add(n)
		}()
	}
	wg.Wait()
	if marked.Load() != 0 {
		t.Fatalf("two passes at once marked %d, want 0", marked.Load())
	}
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-3", "C", "c@x")}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if n, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, cut, t1.Add(syncSpacing), syncSpacing); err != nil || n != 0 {
		t.Fatalf("miss after a listing marked = %d, err %v, want 0", n, err)
	}
}

// LatestFirstMiss is the latest first miss of an account that is neither
// listed again nor deleted.
func TestLatestFirstMiss(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if got, err := st.LatestFirstMiss(ctx); err != nil || !got.IsZero() {
		t.Fatalf("empty table: %v, %v, want zero", got, err)
	}
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-2", "B", "b@x"), u("u-3", "C", "c@x")}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	cut := time.Now().Add(time.Minute)
	t0 := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	if _, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1", "u-2"}, cut, t0, syncSpacing); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1", "u-3"}, cut, t0.Add(time.Minute), syncSpacing); err != nil {
		t.Fatal(err)
	}
	// u-2 missed at t0+1m, u-3 listed again.
	if got, err := st.LatestFirstMiss(ctx); err != nil || !got.Equal(t0.Add(time.Minute)) {
		t.Fatalf("after two passes: %v, %v, want %v", got, err, t0.Add(time.Minute))
	}
	if n, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, cut, t0.Add(time.Minute+syncSpacing), syncSpacing); err != nil || n != 1 {
		t.Fatalf("marked %d, %v, want 1 (u-2)", n, err)
	}
	// u-2 deleted; u-3 missed at t0+11m.
	if got, err := st.LatestFirstMiss(ctx); err != nil || !got.Equal(t0.Add(time.Minute+syncSpacing)) {
		t.Fatalf("after u-2 was marked: %v, %v, want %v", got, err, t0.Add(time.Minute+syncSpacing))
	}
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-3", "C", "c@x")}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got, err := st.LatestFirstMiss(ctx); err != nil || !got.IsZero() {
		t.Fatalf("after every account was listed again: %v, %v, want zero", got, err)
	}
}

// A row created at or after the cutoff counts no miss even when the listing
// lacks it (Zitadel's search may not show an account created moments ago).
func TestMarkUsersDeletedExceptSparesRecentRows(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-new", "N", "n@x")}, false); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	next := spacedPasses()
	for i := 0; i < 2; i++ {
		if n, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, time.Now().Add(-10*time.Minute), next(), syncSpacing); err != nil || n != 0 {
			t.Fatalf("marked = %d, err %v, want 0 (u-new is newer than the cutoff)", n, err)
		}
	}
	if got, _, _ := st.GetUser(ctx, "u-new"); got.State != "active" {
		t.Fatalf("u-new = %+v, want active", got)
	}
	var marked int64
	for i := 0; i < 2; i++ {
		n, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, time.Now().Add(time.Minute), next(), syncSpacing)
		if err != nil {
			t.Fatal(err)
		}
		marked += n
	}
	if marked != 1 {
		t.Fatalf("marked = %d, want 1 once the cutoff passes its creation", marked)
	}
}

// A state the panel wrote (reactivate) survives sync passes whose listing
// still shows the old state while store.PanelWriteHold runs; after it the
// listing applies.
func TestUpsertUsersKeepsPanelStateDuringHold(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	inactive := u("s-1", "S", "s@x")
	inactive.State = "inactive"
	if err := st.UpsertUsers(ctx, []store.User{inactive}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if _, err := st.SetUserState(ctx, "s-1", "active"); err != nil {
		t.Fatalf("set state: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := st.UpsertUsers(ctx, []store.User{inactive}, true); err != nil {
			t.Fatalf("upsert (lagging listing %d): %v", i, err)
		}
		if got, _, _ := st.GetUser(ctx, "s-1"); got.State != "active" {
			t.Fatalf("lagging pass %d: state %q, want active", i, got.State)
		}
	}
	age(t, st, "state_set_at", "s-1", store.PanelWriteHold+time.Second)
	if err := st.UpsertUsers(ctx, []store.User{inactive}, true); err != nil {
		t.Fatalf("upsert (after hold): %v", err)
	}
	if got, _, _ := st.GetUser(ctx, "s-1"); got.State != "inactive" {
		t.Fatalf("after the hold: state %q, want inactive", got.State)
	}
}

// A row the sync marked deleted takes the listing's state at the very next
// pass that lists it again (marking is a sync write, not a panel write).
func TestMarkedDeletedRestoredByNextListing(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-2", "B", "b@x")}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	next := spacedPasses()
	for i := 0; i < 2; i++ {
		if _, err := st.MarkUsersDeletedExcept(ctx, []string{"u-1"}, time.Now().Add(time.Minute), next(), syncSpacing); err != nil {
			t.Fatalf("mark: %v", err)
		}
	}
	if got, _, _ := st.GetUser(ctx, "u-2"); got.State != "deleted" {
		t.Fatalf("u-2 state %q, want deleted", got.State)
	}
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-2", "B", "b@x")}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got, _, _ := st.GetUser(ctx, "u-2"); got.State != "active" {
		t.Fatalf("u-2 state %q, want active", got.State)
	}
}

func TestSearchUsersTeamsAndNoTeam(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-2", "B", "b@x")}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	team, err := st.CreateTeam(ctx, "Team A")
	if err != nil {
		t.Fatalf("team: %v", err)
	}
	if err := st.AddTeamMember(ctx, team.ID, "u-1", "lead", "admin-1"); err != nil {
		t.Fatalf("member: %v", err)
	}

	got, _, err := st.SearchUsers(ctx, store.UserQuery{Q: "A", Limit: 10})
	if err != nil || len(got) != 1 {
		t.Fatalf("search: %+v err %v", got, err)
	}
	if len(got[0].Teams) != 1 || got[0].Teams[0].Name != "Team A" || got[0].Teams[0].Role != "lead" {
		t.Fatalf("teams = %+v", got[0].Teams)
	}

	got, total, err := st.SearchUsers(ctx, store.UserQuery{NoTeam: true, Limit: 10})
	if err != nil || total != 1 || got[0].Sub != "u-2" {
		t.Fatalf("no_team = %+v/%d err %v", got, total, err)
	}
}

func TestUserFlagsAndCleanup(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	seed := []store.User{
		{Sub: "a-1", DisplayName: "Admin1", State: "active", IsAdmin: true},
		{Sub: "a-2", DisplayName: "Admin2", State: "active", IsAdmin: true},
		{Sub: "u-1", DisplayName: "User", State: "active"},
	}
	if err := st.UpsertUsers(ctx, seed, true); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if n, err := st.CountActiveAdmins(ctx); err != nil || n != 2 {
		t.Fatalf("admins = %d err %v", n, err)
	}

	// Block: flag set, listed, excluded from active-admin count.
	if found, err := st.SetUserBlocked(ctx, "a-2", true); err != nil || !found {
		t.Fatalf("block: %v %v", found, err)
	}
	if subs, err := st.ListBlockedSubs(ctx); err != nil || len(subs) != 1 || subs[0] != "a-2" {
		t.Fatalf("blocked = %v err %v", subs, err)
	}
	if n, _ := st.CountActiveAdmins(ctx); n != 1 {
		t.Fatalf("admins after block = %d", n)
	}

	// State + admin flag setters.
	if found, err := st.SetUserState(ctx, "u-1", "inactive"); err != nil || !found {
		t.Fatalf("state: %v %v", found, err)
	}
	if found, err := st.SetUserAdminFlag(ctx, "u-1", true); err != nil || !found {
		t.Fatalf("adminflag: %v %v", found, err)
	}
	u, _, _ := st.GetUser(ctx, "u-1")
	if u.State != "inactive" || !u.IsAdmin {
		t.Fatalf("u-1 = %+v", u)
	}
	if n, _ := st.CountActiveAdmins(ctx); n != 1 { // u-1 admin but inactive
		t.Fatalf("admins after inactive-admin = %d", n)
	}
	if found, _ := st.SetUserBlocked(ctx, "ghost", true); found {
		t.Fatal("ghost must not be found")
	}

	// Cleanup: memberships + views of a deleted user.
	team, _ := st.CreateTeam(ctx, "Team X")
	if err := st.AddTeamMember(ctx, team.ID, "u-1", "member", "a-1"); err != nil {
		t.Fatalf("member: %v", err)
	}
	stream, err := st.CreateStream(ctx, "S", "s-xyz111", "s-xyz111", "pw", "device")
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if _, err := st.CreateView(ctx, "u-1", "Mine", []string{stream.ID}); err != nil {
		t.Fatalf("view: %v", err)
	}
	if n, err := st.RemoveUserMemberships(ctx, "u-1"); err != nil || n != 1 {
		t.Fatalf("memberships removed = %d err %v", n, err)
	}
	if n, err := st.DeleteViewsByOwner(ctx, "u-1"); err != nil || n != 1 {
		t.Fatalf("views removed = %d err %v", n, err)
	}
	if views, _ := st.ListViews(ctx, "u-1"); len(views) != 0 {
		t.Fatalf("views left = %d", len(views))
	}
}

func TestPurgeUser(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	seed := []store.User{
		{Sub: "d-1", DisplayName: "Ghost", Email: "ghost@x", Username: "ghost", State: "deleted"},
		{Sub: "a-1", DisplayName: "Active", Email: "a@x", Username: "a", State: "active"},
	}
	if err := st.UpsertUsers(ctx, seed, true); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Purge a deleted row: returned identity matches, row is gone afterwards.
	u, found, err := st.PurgeUser(ctx, "d-1")
	if err != nil || !found {
		t.Fatalf("purge d-1: found=%v err=%v", found, err)
	}
	if u.Sub != "d-1" || u.DisplayName != "Ghost" || u.Email != "ghost@x" {
		t.Fatalf("purge returned = %+v", u)
	}
	if _, found, _ := st.GetUser(ctx, "d-1"); found {
		t.Fatal("d-1 must be gone after purge")
	}

	// Purge an active row: refused (found=false), row untouched.
	_, found, err = st.PurgeUser(ctx, "a-1")
	if err != nil || found {
		t.Fatalf("purge active row: found=%v err=%v, want found=false", found, err)
	}
	if _, found, _ := st.GetUser(ctx, "a-1"); !found {
		t.Fatal("a-1 must still exist (state != deleted)")
	}

	// Purge a missing sub: found=false, no error.
	_, found, err = st.PurgeUser(ctx, "ghost")
	if err != nil || found {
		t.Fatalf("purge missing: found=%v err=%v, want found=false", found, err)
	}
}

// TestPurgeUserRevokesSubject: a purged sub is reported revoked and blocked,
// a directory listing does not insert it again, and its revocation is pruned
// by a later purge once store.RevokedSubjectHold has passed. A sub never
// seen is not revoked.
func TestPurgeUserRevokesSubject(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	gone := u("d-1", "Ghost", "ghost@x")
	gone.State = "deleted"
	other := u("d-2", "Second", "second@x")
	other.State = "deleted"
	if err := st.UpsertUsers(ctx, []store.User{gone, other}, true); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, found, err := st.PurgeUser(ctx, "d-1"); err != nil || !found {
		t.Fatalf("purge: found=%v err=%v", found, err)
	}
	if revoked, err := st.SubjectRevoked(ctx, "d-1"); err != nil || !revoked {
		t.Fatalf("SubjectRevoked(d-1) = %v, %v; want true", revoked, err)
	}
	if revoked, err := st.SubjectRevoked(ctx, "never-seen"); err != nil || revoked {
		t.Fatalf("SubjectRevoked(never-seen) = %v, %v; want false", revoked, err)
	}
	blocked, err := st.ListBlockedSubs(ctx)
	if err != nil || len(blocked) != 1 || blocked[0] != "d-1" {
		t.Fatalf("ListBlockedSubs = %v, %v; want [d-1]", blocked, err)
	}
	active := u("d-1", "Ghost", "ghost@x")
	if err := st.UpsertUsers(ctx, []store.User{active}, true); err != nil {
		t.Fatalf("upsert of a revoked sub: %v", err)
	}
	if _, found, _ := st.GetUser(ctx, "d-1"); found {
		t.Fatal("a listing re-inserted a revoked sub")
	}

	if _, err := st.PoolForTest().Exec(ctx,
		`UPDATE revoked_subjects SET revoked_at = now() - make_interval(secs => $1) WHERE sub = 'd-1'`,
		(store.RevokedSubjectHold + time.Minute).Seconds()); err != nil {
		t.Fatal(err)
	}
	if revoked, _ := st.SubjectRevoked(ctx, "d-1"); revoked {
		t.Fatal("a revocation older than the hold still counts")
	}
	if _, found, err := st.PurgeUser(ctx, "d-2"); err != nil || !found {
		t.Fatalf("purge d-2: found=%v err=%v", found, err)
	}
	var n int
	if err := st.PoolForTest().QueryRow(ctx, `SELECT count(*) FROM revoked_subjects WHERE sub = 'd-1'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expired revocation rows = %d, %v; want pruned", n, err)
	}
}

// TestUpsertUsersPreservesInvitedBy guards the invited_by column's sync
// semantics, mirroring how `blocked` already behaves: it is set only by the
// INSERT branch (recorded once, at account-creation time, by the API
// handlers that create/invite a user) and is NEVER touched by the UPDATE
// branch a background directory sync runs — the sync never knows who
// invited someone, so it must not blank the column back out.
func TestUpsertUsersPreservesInvitedBy(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	// Creation path: the row lands with invited_by set (e.g. the admin
	// create-user or lead-invite handler upserting the brand-new account).
	created := u("c-1", "New Person", "new@x")
	created.InvitedBy = "lead-1"
	if err := st.UpsertUsers(ctx, []store.User{created}, true); err != nil {
		t.Fatalf("create upsert: %v", err)
	}
	one, found, err := st.GetUser(ctx, "c-1")
	if err != nil || !found || one.InvitedBy != "lead-1" {
		t.Fatalf("after create: %+v found=%v err=%v", one, found, err)
	}

	// A subsequent sync-style pass never carries invited_by (the directory
	// has no concept of it) — the row's identity fields still update
	// normally, but invited_by must survive untouched.
	synced := created
	synced.InvitedBy = ""
	synced.DisplayName = "New Person Renamed"
	if err := st.UpsertUsers(ctx, []store.User{synced}, true); err != nil {
		t.Fatalf("sync upsert: %v", err)
	}
	one, found, err = st.GetUser(ctx, "c-1")
	if err != nil || !found || one.InvitedBy != "lead-1" {
		t.Fatalf("invited_by must survive a sync pass: %+v found=%v err=%v", one, found, err)
	}
	if one.DisplayName != "New Person Renamed" {
		t.Fatalf("other fields must still update from the sync pass: %+v", one)
	}

	// A brand-new row seen for the first time by a sync pass (invited_by
	// unset, e.g. an account created directly in the Zitadel console) lands
	// with invited_by = '' — legacy/unknown, never NULL/error.
	if err := st.UpsertUsers(ctx, []store.User{u("s-1", "Synced", "sync@x")}, true); err != nil {
		t.Fatalf("sync-only upsert: %v", err)
	}
	one, found, err = st.GetUser(ctx, "s-1")
	if err != nil || !found || one.InvitedBy != "" {
		t.Fatalf("sync-only row invited_by = %+v found=%v err=%v, want ''", one, found, err)
	}
}

// TestSearchUsersInvitedByFilter covers the exact-match invited_by filter
// SearchUsers gained for the lead picker (GET /api/v1/users scopes to
// InvitedBy = the calling lead's sub).
func TestSearchUsersInvitedByFilter(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	byLead1 := u("i-1", "Invited By Lead1", "i1@x")
	byLead1.InvitedBy = "lead-1"
	byLead2 := u("i-2", "Invited By Lead2", "i2@x")
	byLead2.InvitedBy = "lead-2"
	legacy := u("i-3", "Before Feature", "i3@x") // InvitedBy left ''
	if err := st.UpsertUsers(ctx, []store.User{byLead1, byLead2, legacy}, true); err != nil {
		t.Fatalf("seed: %v", err)
	}

	got, total, err := st.SearchUsers(ctx, store.UserQuery{InvitedBy: "lead-1", Limit: 10})
	if err != nil || total != 1 || len(got) != 1 || got[0].Sub != "i-1" {
		t.Fatalf("invited_by=lead-1: %+v total=%d err=%v", got, total, err)
	}

	// No filter: all three visible (InvitedBy zero value = no scoping).
	got, total, err = st.SearchUsers(ctx, store.UserQuery{Limit: 10})
	if err != nil || total != 3 {
		t.Fatalf("no filter: %+v total=%d err=%v", got, total, err)
	}

	// A lead with no invited users at all: empty result, not an error.
	got, total, err = st.SearchUsers(ctx, store.UserQuery{InvitedBy: "lead-nobody", Limit: 10})
	if err != nil || total != 0 || len(got) != 0 {
		t.Fatalf("invited_by=lead-nobody: %+v total=%d err=%v", got, total, err)
	}
}

// TestUserAdminKnown: is_admin_known is set by a sync with grants and by a
// panel grant/revoke, never by an insert without grants, and never cleared.
func TestUserAdminKnown(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	known := func(sub string) bool {
		t.Helper()
		got, found, err := st.GetUser(ctx, sub)
		if err != nil || !found {
			t.Fatalf("GetUser(%s): found=%v err=%v", sub, found, err)
		}
		return got.AdminKnown
	}

	// Panel create / invite: no grants listing.
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-2", "B", "b@x")}, false); err != nil {
		t.Fatal(err)
	}
	if known("u-1") || known("u-2") {
		t.Fatal("insert without grants marked is_admin known")
	}
	// Sync with grants: both rows unmodified since their last sync.
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x")}, true); err != nil {
		t.Fatal(err)
	}
	if !known("u-1") || known("u-2") {
		t.Fatalf("after sync with grants: u-1 known=%v u-2 known=%v", known("u-1"), known("u-2"))
	}
	// Panel revoke.
	if _, err := st.SetUserAdminFlag(ctx, "u-2", false); err != nil {
		t.Fatal(err)
	}
	if !known("u-2") {
		t.Fatal("panel revoke did not mark is_admin known")
	}
	// A later sync without grants keeps it.
	if err := st.UpsertUsers(ctx, []store.User{u("u-1", "A", "a@x"), u("u-2", "B", "b@x")}, false); err != nil {
		t.Fatal(err)
	}
	if !known("u-1") || !known("u-2") {
		t.Fatal("sync without grants cleared is_admin_known")
	}
	// A new row from a sync with grants.
	if err := st.UpsertUsers(ctx, []store.User{u("u-3", "C", "c@x")}, true); err != nil {
		t.Fatal(err)
	}
	if !known("u-3") {
		t.Fatal("insert from a sync with grants not marked known")
	}
}

// The directory's lockout flag is mirrored for the panel; an unlock from the
// panel holds against lagging listings like a state change.
func TestUserLockedMirror(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	locked := u("l-1", "L", "l@x")
	locked.Locked = true
	if err := st.UpsertUsers(ctx, []store.User{locked}, true); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if got, _, _ := st.GetUser(ctx, "l-1"); !got.Locked || got.State != "active" {
		t.Fatalf("after a locked listing: %+v, want Locked and active", got)
	}
	page, _, err := st.SearchUsers(ctx, store.UserQuery{Limit: 10})
	if err != nil || len(page) != 1 || !page[0].Locked {
		t.Fatalf("SearchUsers = %+v, %v; want the user Locked", page, err)
	}
	if found, err := st.SetUserUnlocked(ctx, "l-1"); err != nil || !found {
		t.Fatalf("SetUserUnlocked: %v %v", found, err)
	}
	if err := st.UpsertUsers(ctx, []store.User{locked}, true); err != nil {
		t.Fatalf("upsert (lagging): %v", err)
	}
	if got, _, _ := st.GetUser(ctx, "l-1"); got.Locked {
		t.Fatal("a lagging listing re-locked the user within the hold")
	}
	// The unlock holds the lock flag only, and only for LockedWriteHold: an
	// account locked again soon after (the repeated-lockout attack) shows at
	// the next sync after it, and a state change is not held by the unlock.
	if store.LockedWriteHold >= store.PanelWriteHold {
		t.Fatalf("LockedWriteHold %v, want it shorter than PanelWriteHold %v", store.LockedWriteHold, store.PanelWriteHold)
	}
	age(t, st, "locked_set_at", "l-1", store.LockedWriteHold+time.Second)
	inactive := locked
	inactive.State = "inactive"
	if err := st.UpsertUsers(ctx, []store.User{inactive}, true); err != nil {
		t.Fatalf("upsert (after hold): %v", err)
	}
	if got, _, _ := st.GetUser(ctx, "l-1"); !got.Locked || got.State != "inactive" {
		t.Fatalf("after the lock hold: %+v, want Locked and inactive", got)
	}
	// A panel state write does not hold the lock flag.
	if _, err := st.SetUserState(ctx, "l-1", "active"); err != nil {
		t.Fatalf("SetUserState: %v", err)
	}
	unlockedListing := locked
	unlockedListing.Locked = false
	if err := st.UpsertUsers(ctx, []store.User{unlockedListing}, true); err != nil {
		t.Fatalf("upsert (unlocked in Zitadel): %v", err)
	}
	if got, _, _ := st.GetUser(ctx, "l-1"); got.Locked || got.State != "active" {
		t.Fatalf("after an unlock in Zitadel during a state hold: %+v, want not Locked and active", got)
	}
	if found, err := st.SetUserUnlocked(ctx, "nobody"); err != nil || found {
		t.Fatalf("SetUserUnlocked(unknown) = %v, %v; want not found", found, err)
	}
}
