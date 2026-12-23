package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

// fakeDir is a scripted UsersDirectory.
type fakeDir struct {
	users      []zitadel.User
	usersErr   error
	incomplete bool // the listing is not Complete
	admins     []string
	adminsErr  error

	// Phase 3: account lifecycle + role writes. writeErr, when set,
	// short-circuits every write method below (list-read methods above are
	// unaffected). Successful calls are recorded in the slices/fields.
	createSub   string
	createSent  bool
	writeErr    error
	granted     []string
	revoked     []string
	deactivated []string
	reactivated []string
	unlocked    []string
	deleted     []string

	// Phase 6: records the args of the last CreateHumanUser call (even on a
	// writeErr short-circuit) so tests can assert a caller never reaches the
	// directory at all (createCalls == 0) and, when it does, that a lead
	// invites strictly by e-mail (invite=true, password="").
	createCalls       int
	createEmail       string
	createDisplayName string
	createPassword    string
	createInvite      bool

	// Org invites: records the last RegisterHumanUser call; registerErr, when
	// set, wins over writeErr for that method only.
	registerCalls    int
	registerEmail    string
	registerName     string
	registerPassword string
	registerErr      error
	// registerCtxErr records ctx.Err() as RegisterHumanUser saw it, so a test
	// can assert the redeem runs on a context the client cannot cancel.
	registerCtxErr error
	// registerBlock makes RegisterHumanUser wait for its context to end.
	registerBlock bool

	// listEntered, when set, gets a value from every ListUsers call, which
	// then waits until listRelease is closed.
	listEntered chan struct{}
	listRelease chan struct{}
}

func (d *fakeDir) ListUsers(context.Context) (zitadel.Listing, error) {
	if d.listEntered != nil {
		d.listEntered <- struct{}{}
		<-d.listRelease
	}
	if d.usersErr != nil {
		return zitadel.Listing{}, d.usersErr
	}
	return zitadel.Listing{Users: d.users, Complete: !d.incomplete, Total: uint64(len(d.users)), Read: len(d.users)}, nil
}
func (d *fakeDir) ListAdminSubs(context.Context) ([]string, error) { return d.admins, d.adminsErr }

func (d *fakeDir) CreateHumanUser(_ context.Context, email, displayName, password string, invite bool) (string, bool, error) {
	d.createCalls++
	d.createEmail, d.createDisplayName, d.createPassword, d.createInvite = email, displayName, password, invite
	if d.writeErr != nil {
		return "", false, d.writeErr
	}
	return d.createSub, d.createSent, nil
}

func (d *fakeDir) RegisterHumanUser(ctx context.Context, email, displayName, password string) (string, error) {
	d.registerCalls++
	d.registerCtxErr = ctx.Err()
	d.registerEmail, d.registerName, d.registerPassword = email, displayName, password
	if d.registerBlock {
		<-ctx.Done()
		return "", ctx.Err()
	}
	if d.registerErr != nil {
		return "", d.registerErr
	}
	if d.writeErr != nil {
		return "", d.writeErr
	}
	return d.createSub, nil
}

func (d *fakeDir) DeactivateUser(_ context.Context, sub string) error {
	if d.writeErr != nil {
		return d.writeErr
	}
	d.deactivated = append(d.deactivated, sub)
	return nil
}

func (d *fakeDir) ReactivateUser(_ context.Context, sub string) error {
	if d.writeErr != nil {
		return d.writeErr
	}
	d.reactivated = append(d.reactivated, sub)
	return nil
}

func (d *fakeDir) UnlockUser(_ context.Context, sub string) error {
	if d.writeErr != nil {
		return d.writeErr
	}
	d.unlocked = append(d.unlocked, sub)
	return nil
}

func (d *fakeDir) DeleteUser(_ context.Context, sub string) error {
	if d.writeErr != nil {
		return d.writeErr
	}
	d.deleted = append(d.deleted, sub)
	return nil
}

func (d *fakeDir) GrantAdmin(_ context.Context, sub string) error {
	if d.writeErr != nil {
		return d.writeErr
	}
	d.granted = append(d.granted, sub)
	return nil
}

func (d *fakeDir) RevokeAdmin(_ context.Context, sub string) error {
	if d.writeErr != nil {
		return d.writeErr
	}
	d.revoked = append(d.revoked, sub)
	return nil
}

func syncLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// fakeSyncClock makes s take its wall clock and its pass start times from
// a clock that only the returned function moves.
func fakeSyncClock(s *userSyncer) (advance func(time.Duration)) {
	var mu sync.Mutex
	start := time.Now()
	now := start
	s.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	s.origin = start
	s.elapsed = func() time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return now.Sub(start)
	}
	return func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
}

func TestUserSyncOnce(t *testing.T) {
	fs := &fakeStore{users: map[string]store.User{
		"gone-1": {Sub: "gone-1", State: "active"},
	}}
	dir := &fakeDir{
		users: []zitadel.User{
			{Sub: "u-1", DisplayName: "Anna", Email: "a@x", Username: "anna", State: "active"},
			{Sub: "u-2", DisplayName: "John", Email: "j@x", Username: "john", State: "inactive"},
		},
		admins: []string{"u-1"},
	}
	s := newUserSyncer(dir, fs, syncLogger())
	advance := fakeSyncClock(s)

	counts, err := s.SyncOnce(context.Background())
	if err != nil || counts.Synced != 2 || counts.MarkedDeleted != 0 {
		t.Fatalf("first pass counts = %+v err %v, want 0 marked", counts, err)
	}
	if u := fs.users["gone-1"]; u.State != "active" {
		t.Fatalf("gone-1 after one missed listing = %+v, want active", u)
	}
	advance(s.every)
	counts, err = s.SyncOnce(context.Background())
	if err != nil || counts.Synced != 2 || counts.MarkedDeleted != 1 {
		t.Fatalf("second pass counts = %+v err %v", counts, err)
	}
	if u := fs.users["u-1"]; !u.IsAdmin || u.DisplayName != "Anna" || u.State != "active" {
		t.Fatalf("u-1 = %+v", u)
	}
	if u := fs.users["u-2"]; u.IsAdmin || u.State != "inactive" {
		t.Fatalf("u-2 = %+v", u)
	}
	if u := fs.users["gone-1"]; u.State != "deleted" {
		t.Fatalf("gone-1 = %+v", u)
	}
	body := s.statusBody()
	if body["configured"] != true || body["degraded"] != false || body["last_sync_at"] == nil {
		t.Fatalf("status = %+v", body)
	}
}

// spacedSync returns a function running one pass of s, each one sync
// interval after the previous, so that every complete miss counts.
func spacedSync(s *userSyncer) func() (userSyncCounts, error) {
	advance := fakeSyncClock(s)
	return func() (userSyncCounts, error) {
		advance(s.every)
		return s.SyncOnce(context.Background())
	}
}

// TestUserSyncIncompleteListingMarksNothing: a listing that did not read
// every row Zitadel reported (a truncated page) counts no missed pass, also
// over many passes one interval apart; a complete listing that shows the
// account again resets a single earlier miss.
func TestUserSyncIncompleteListingMarksNothing(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	fs := &fakeStore{users: map[string]store.User{
		"est-1": {Sub: "est-1", State: "active", CreatedAt: old},
		"est-2": {Sub: "est-2", State: "active", CreatedAt: old},
	}}
	dir := &fakeDir{users: []zitadel.User{{Sub: "est-2", State: "active"}}, admins: []string{}, incomplete: true}
	pass := spacedSync(newUserSyncer(dir, fs, syncLogger()))
	for i := 0; i < 3; i++ {
		if counts, err := pass(); err != nil || counts.MarkedDeleted != 0 {
			t.Fatalf("incomplete pass %d: counts %+v err %v", i, counts, err)
		}
	}
	if u := fs.user("est-1"); u.State != "active" {
		t.Fatalf("est-1 after incomplete listings = %+v, want active", u)
	}
	// One complete miss, then a complete listing with the account: no lockout.
	dir.incomplete = false
	if _, err := pass(); err != nil {
		t.Fatal(err)
	}
	dir.users = append(dir.users, zitadel.User{Sub: "est-1", State: "active"})
	if _, err := pass(); err != nil {
		t.Fatal(err)
	}
	dir.users = dir.users[:1]
	if counts, err := pass(); err != nil || counts.MarkedDeleted != 0 {
		t.Fatalf("miss after a reset: counts %+v err %v, want 0 marked", counts, err)
	}
	if u := fs.user("est-1"); u.State != "active" {
		t.Fatalf("est-1 = %+v, want active (misses were not consecutive)", u)
	}
}

// A second missed listing counts only from one sync interval after the
// first: kicked and manual passes in between neither count nor mark.
func TestUserSyncMissesNeedOneInterval(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	fs := &fakeStore{users: map[string]store.User{
		"est-1": {Sub: "est-1", State: "active", CreatedAt: old},
		"est-2": {Sub: "est-2", State: "active", CreatedAt: old},
	}}
	dir := &fakeDir{users: []zitadel.User{{Sub: "est-2", State: "active"}}, admins: []string{}}
	s := newUserSyncer(dir, fs, syncLogger())
	advance := fakeSyncClock(s)
	for _, step := range []time.Duration{0, time.Second, time.Minute, s.every - 2*time.Minute} {
		advance(step)
		if counts, err := s.SyncOnce(context.Background()); err != nil || counts.MarkedDeleted != 0 {
			t.Fatalf("pass %v after the previous: counts %+v err %v, want 0 marked", step, counts, err)
		}
	}
	if u := fs.user("est-1"); u.State != "active" {
		t.Fatalf("est-1 after misses within one interval = %+v, want active", u)
	}
	advance(time.Minute)
	if counts, err := s.SyncOnce(context.Background()); err != nil || counts.MarkedDeleted != 1 {
		t.Fatalf("miss one interval after the first: counts %+v err %v, want 1 marked", counts, err)
	}
	if u := fs.user("est-1"); u.State != "deleted" {
		t.Fatalf("est-1 = %+v, want deleted", u)
	}
}

// The manual sync waits for a pass the loop is running, so one listing
// moment is never counted by two passes at once.
func TestUserSyncPassesDoNotOverlap(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	listing := []zitadel.User{}
	for sub := range fs.users {
		listing = append(listing, zitadel.User{Sub: sub, State: "active"})
	}
	dir := &fakeDir{users: listing, admins: []string{}, listEntered: make(chan struct{}, 4), listRelease: make(chan struct{})}
	var release sync.Once
	t.Cleanup(func() { release.Do(func() { close(dir.listRelease) }) })
	h := New(testConfig(), fs, nil, dir, syncLogger())
	select {
	case <-dir.listEntered: // the loop's first pass
	case <-time.After(5 * time.Second):
		t.Fatal("the loop never listed users")
	}
	done := make(chan int, 1)
	go func() {
		rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users/sync", nil,
			map[string]string{"Authorization": "Bearer test-admin-token"})
		done <- rec.Code
	}()
	select {
	case <-dir.listEntered:
		t.Fatal("the manual sync listed users while the loop's pass was running")
	case <-time.After(300 * time.Millisecond):
	}
	release.Do(func() { close(dir.listRelease) })
	select {
	case <-dir.listEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the manual sync never ran its pass")
	}
	if code := <-done; code != http.StatusOK {
		t.Fatalf("manual sync: %d, want 200", code)
	}
}

// An account the panel created moments before a sync stays active when
// Zitadel's user search does not list it yet: a deleted state refuses every
// request of the account (resolveAccess).
func TestUserSyncSparesAccountMissingFromLaggingListing(t *testing.T) {
	fs := &fakeStore{users: map[string]store.User{
		"old-1": {Sub: "old-1", State: "active", CreatedAt: time.Now().Add(-time.Hour)},
	}}
	// As handleCreateUser lands a new account in the cache.
	if err := fs.UpsertUsers(context.Background(), []store.User{{Sub: "new-1", State: "active"}}, false); err != nil {
		t.Fatal(err)
	}
	dir := &fakeDir{users: []zitadel.User{{Sub: "u-1", State: "active"}}, admins: []string{}}
	s := newUserSyncer(dir, fs, syncLogger())
	advance := fakeSyncClock(s)

	var marked int64
	for i := 0; i < 2; i++ {
		if i > 0 {
			advance(s.every)
		}
		counts, err := s.SyncOnce(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		marked += counts.MarkedDeleted
	}
	if marked != 1 {
		t.Fatalf("marked %d over two passes, want 1 (old-1)", marked)
	}
	if u := fs.users["new-1"]; u.State != "active" {
		t.Fatalf("new-1 = %+v, want active (created within the grace period)", u)
	}
	if u := fs.users["old-1"]; u.State != "deleted" {
		t.Fatalf("old-1 = %+v, want deleted", u)
	}
}

// The e2e sequence: an admin creates an account, a sync pass reads a listing
// that does not show it yet, the new account signs in and calls the API.
func TestCreatedUserUsableAfterLaggingSync(t *testing.T) {
	fs := &fakeStore{}
	seedAdmins(fs)
	listing := []zitadel.User{}
	for sub := range fs.users {
		listing = append(listing, zitadel.User{Sub: sub, State: "active"})
	}
	dir := &fakeDir{createSub: "9999999999", users: listing, admins: []string{}}
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = ""
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	s, h := newServer(cfg, fs, v, dir, syncLogger())

	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/users",
		map[string]string{"email": "new@example.com", "mode": "password", "password": "Looonger123!"},
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %q", rec.Code, rec.Body.String())
	}
	if _, err := s.userSync.SyncOnce(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	tok := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "9999999999"})}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/me", nil, tok); rec.Code != http.StatusOK {
		t.Fatalf("/me of the new account after a lagging sync: %d %q, want 200", rec.Code, rec.Body.String())
	}
}

func TestUserSyncListFailureMarksNothing(t *testing.T) {
	fs := &fakeStore{users: map[string]store.User{"u-1": {Sub: "u-1", State: "active"}}}
	dir := &fakeDir{usersErr: errors.New("boom")}
	s := newUserSyncer(dir, fs, syncLogger())
	pass := spacedSync(s)

	for i := 0; i < 3; i++ {
		if _, err := pass(); err == nil {
			t.Fatal("want error")
		}
	}
	if fs.users["u-1"].State != "active" {
		t.Fatalf("must not mark deleted on failure: %+v", fs.users["u-1"])
	}
	if body := s.statusBody(); body["degraded"] != true {
		t.Fatalf("status = %+v", body)
	}
}

// The first pass of a process reads the latest first miss before it lists:
// when that read fails, the pass fails without listing, and the next pass
// reads it again.
func TestUserSyncFirstMissReadFailureFailsPass(t *testing.T) {
	fs := &fakeStore{users: map[string]store.User{}, firstMissErr: errors.New("db down")}
	dir := &fakeDir{users: []zitadel.User{{Sub: "u-1", DisplayName: "Anna", State: "active"}}}
	s := newUserSyncer(dir, fs, syncLogger())
	if _, err := s.SyncOnce(context.Background()); err == nil {
		t.Fatal("want the store's error")
	}
	if _, ok := fs.users["u-1"]; ok {
		t.Fatal("a pass that could not read the latest first miss upserted the listing")
	}
	if body := s.statusBody(); body["degraded"] != true {
		t.Fatalf("status = %+v", body)
	}
	fs.usersMu.Lock()
	fs.firstMissErr = nil
	fs.usersMu.Unlock()
	if c, err := s.SyncOnce(context.Background()); err != nil || c.Synced != 1 {
		t.Fatalf("second pass = %+v, %v, want 1 synced", c, err)
	}
}

func TestUserSyncGrantFailureKeepsAdminMirror(t *testing.T) {
	fs := &fakeStore{users: map[string]store.User{"u-1": {Sub: "u-1", IsAdmin: true, State: "active"}}}
	dir := &fakeDir{
		users:     []zitadel.User{{Sub: "u-1", DisplayName: "Anna", State: "active"}},
		adminsErr: errors.New("403"),
	}
	s := newUserSyncer(dir, fs, syncLogger())
	if _, err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !fs.users["u-1"].IsAdmin { // updateAdmin=false path
		t.Fatalf("is_admin mirror must survive grant failures")
	}
}

// TestUserSyncProjectIDUnconfiguredKeepsAdminMirror guards against a
// regression where zitadel.Client.ListAdminSubs returning (nil, nil) — its
// documented signal for "ZITADEL_PROJECT_ID not set, grants listing never
// attempted" — was indistinguishable from "no admins" and zeroed is_admin
// for every cached user. err == nil alone must not imply adminsKnown; only a
// non-nil subs slice may.
func TestUserSyncProjectIDUnconfiguredKeepsAdminMirror(t *testing.T) {
	fs := &fakeStore{users: map[string]store.User{"u-1": {Sub: "u-1", IsAdmin: true, State: "active"}}}
	dir := &fakeDir{
		users:  []zitadel.User{{Sub: "u-1", DisplayName: "Anna", State: "active"}},
		admins: nil, adminsErr: nil, // project id unconfigured: ListAdminSubs returns (nil, nil)
	}
	s := newUserSyncer(dir, fs, syncLogger())
	if _, err := s.SyncOnce(context.Background()); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if !fs.users["u-1"].IsAdmin {
		t.Fatalf("is_admin mirror must survive an unconfigured ZITADEL_PROJECT_ID (nil, nil)")
	}
}

func TestUserSyncEmptyListingSkipsMarkDeleted(t *testing.T) {
	fs := &fakeStore{users: map[string]store.User{"u-1": {Sub: "u-1", State: "active"}}}
	pass := spacedSync(newUserSyncer(&fakeDir{users: []zitadel.User{}}, fs, syncLogger()))
	for i := 0; i < 3; i++ {
		if _, err := pass(); err != nil {
			t.Fatalf("sync: %v", err)
		}
	}
	if fs.users["u-1"].State != "active" {
		t.Fatalf("empty listing must not mass-delete: %+v", fs.users["u-1"])
	}
}

func TestUserSyncNotConfigured(t *testing.T) {
	s := newUserSyncer(nil, &fakeStore{}, syncLogger())
	if _, err := s.SyncOnce(context.Background()); !errors.Is(err, zitadel.ErrNotConfigured) {
		t.Fatalf("err = %v", err)
	}
	if body := s.statusBody(); body["configured"] != false {
		t.Fatalf("status = %+v", body)
	}
}

// TestUserSyncKickIfStaleGatesOnLastAttempt guards against backoff being
// defeated by request traffic: KickIfStale must gate on the last ATTEMPT
// (set at the start of every SyncOnce, success or failure), not the last
// SUCCESS. Gating on success would mean that, while the directory is down,
// every GET /admin/users enqueues a kick that run()'s select consumes right
// away — turning the intended backoff into a retry on every request.
func TestUserSyncKickIfStaleGatesOnLastAttempt(t *testing.T) {
	fs := &fakeStore{}
	dir := &fakeDir{usersErr: errors.New("boom")}
	s := newUserSyncer(dir, fs, syncLogger())

	if _, err := s.SyncOnce(context.Background()); err == nil {
		t.Fatal("want error")
	}

	// The failing pass just set lastAttempt to "now" — a fresh attempt, even
	// a failed one, must not be treated as stale.
	s.KickIfStale(60 * time.Second)
	select {
	case <-s.kick:
		t.Fatal("KickIfStale must not kick right after a fresh (failed) attempt")
	default:
	}

	// Backdate lastAttempt beyond maxAge: now it must kick.
	s.mu.Lock()
	s.lastAttempt = time.Now().Add(-time.Hour)
	s.mu.Unlock()
	s.KickIfStale(60 * time.Second)
	select {
	case <-s.kick:
	default:
		t.Fatal("KickIfStale must kick once lastAttempt is stale")
	}
}
