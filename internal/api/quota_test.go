package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

// TestLeadCreateStreamCap: a lead cannot create streams past
// LEAD_MAX_STREAMS_PER_TEAM (team A already has streamA); an admin can.
func TestLeadCreateStreamCap(t *testing.T) {
	fs := leadStreamsFixture()
	cfg := testConfig()
	cfg.LeadMaxStreamsPerTeam = 3
	h, iss := newWriteZitadelTestServerCfg(t, cfg, fs, &fakeDir{})
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/streams"

	for i := 0; i < 2; i++ {
		rec := doJSON(t, h, http.MethodPost, url, map[string]any{"name": fmt.Sprintf("Desk %d", i), "kind": "device"}, lead)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %d: %d %q", i, rec.Code, rec.Body.String())
		}
	}
	audits := len(fs.auditLog)
	rec := doJSON(t, h, http.MethodPost, url, map[string]any{"name": "Desk X", "kind": "device"}, lead)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "stream_limit_reached" {
		t.Fatalf("create past the cap: %d %q", rec.Code, rec.Body.String())
	}
	if len(fs.auditLog) != audits {
		t.Fatalf("refused create audited: %+v", fs.auditLog[audits:])
	}

	admin := map[string]string{"Authorization": "Bearer test-admin-token"}
	rec = doJSON(t, h, http.MethodPost, "/api/v1/admin/streams", map[string]any{"name": "Admin", "kind": "device"}, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create: %d %q", rec.Code, rec.Body.String())
	}
}

// TestLeadRecordingStreamCap: a lead cannot switch recording on past
// LEAD_MAX_RECORDING_STREAMS_PER_TEAM; switching off and an admin are free.
func TestLeadRecordingStreamCap(t *testing.T) {
	fs := leadStreamsFixture()
	cfg := testConfig()
	cfg.LeadMaxRecordingStreamsPerTeam = 1
	h, iss := newWriteZitadelTestServerCfg(t, cfg, fs, &fakeDir{})
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}

	rec := doJSON(t, h, http.MethodPost, "/api/v1/teams/"+teamAID+"/streams", map[string]any{"name": "Second", "kind": "device"}, lead)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %q", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	second := created.ID

	on := map[string]any{"record_enabled": true}
	if rec := doJSON(t, h, http.MethodPatch, "/api/v1/teams/"+teamAID+"/streams/"+streamA, on, lead); rec.Code != http.StatusOK {
		t.Fatalf("first: %d %q", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPatch, "/api/v1/teams/"+teamAID+"/streams/"+second, on, lead)
	if rec.Code != http.StatusConflict || errCode(t, rec) != "recording_limit_reached" {
		t.Fatalf("second: %d %q", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodPatch, "/api/v1/teams/"+teamAID+"/streams/"+streamA, on, lead); rec.Code != http.StatusOK {
		t.Fatalf("re-enable at the cap: %d %q", rec.Code, rec.Body.String())
	}
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}
	if rec := doJSON(t, h, http.MethodPatch, "/api/v1/admin/streams/"+second, on, admin); rec.Code != http.StatusOK {
		t.Fatalf("admin: %d %q", rec.Code, rec.Body.String())
	}
	off := map[string]any{"record_enabled": false}
	if rec := doJSON(t, h, http.MethodPatch, "/api/v1/teams/"+teamAID+"/streams/"+second, off, lead); rec.Code != http.StatusOK {
		t.Fatalf("off above the cap: %d %q", rec.Code, rec.Body.String())
	}
}

// TestLeadInviteRateLimited: past LEAD_INVITES_PER_DAY a lead gets 429 and
// the directory is not called; refused e-mails (email_taken) count too.
func TestLeadInviteRateLimited(t *testing.T) {
	fs := leadInvitesFixture()
	fs.members[teamBID] = append(fs.members[teamBID], store.TeamMemberDetail{UserSub: "lead-2", Role: "lead"})
	dir := &fakeDir{createSub: "9000000001", createSent: true}
	cfg := testConfig()
	cfg.LeadInvitesPerDay = 2
	h, iss := newWriteZitadelTestServerCfg(t, cfg, fs, dir)
	tok := func(sub string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
	}
	url := "/api/v1/teams/" + teamAID + "/invites"
	body := func(i int) map[string]any {
		return map[string]any{"email": fmt.Sprintf("n%d@example.com", i), "display_name": "N"}
	}

	if rec := doJSON(t, h, http.MethodPost, url, body(0), tok("lead-1")); rec.Code != http.StatusCreated {
		t.Fatalf("first: %d %q", rec.Code, rec.Body.String())
	}
	dir.writeErr = zitadel.ErrEmailTaken
	if rec := doJSON(t, h, http.MethodPost, url, body(1), tok("lead-1")); rec.Code != http.StatusConflict {
		t.Fatalf("taken: %d %q", rec.Code, rec.Body.String())
	}
	dir.writeErr = nil
	calls := dir.createCalls
	rec := doJSON(t, h, http.MethodPost, url, body(2), tok("lead-1"))
	if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
		t.Fatalf("third: %d %q", rec.Code, rec.Body.String())
	}
	if dir.createCalls != calls {
		t.Fatalf("a refused invite reached the directory")
	}
	if rec := doJSON(t, h, http.MethodPost, "/api/v1/teams/"+teamBID+"/invites", body(3), tok("lead-2")); rec.Code != http.StatusCreated {
		t.Fatalf("another lead: %d %q", rec.Code, rec.Body.String())
	}
}

// fakeDiskUsage is a diskUsage stand-in for the recordings floor.
type fakeDiskUsage struct {
	mu          sync.Mutex
	total, free int64
}

func (u *fakeDiskUsage) set(total, free int64) {
	u.mu.Lock()
	u.total, u.free = total, free
	u.mu.Unlock()
}

func (u *fakeDiskUsage) usage(string) (int64, int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.total, u.free
}

// TestRecordingFloorDisablesRecord: below RECORDINGS_MIN_FREE_MB the
// reconciler sends record:false and adds no recording path; it switches back
// only above 1.5 times the floor; an unknown size (statfs failed) changes
// nothing.
func TestRecordingFloorDisablesRecord(t *testing.T) {
	fake := &fakeMTXConfigAPI{paths: map[string]bool{"s-aaa111": true}}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()
	fs := teamsFixture()
	for _, id := range []string{streamA, streamB} {
		if _, _, found, err := fs.SetStreamRecordEnabled(context.Background(), id, true); err != nil || !found {
			t.Fatalf("fixture: found=%v err=%v", found, err)
		}
	}
	const mb = 1 << 20
	u := &fakeDiskUsage{}
	rc := newReconciler(fs, newMTXClient(srv.URL, ""), slog.New(slog.NewTextHandler(io.Discard, nil)))
	rc.floor = newRecordFloor("/recordings", 100*mb, u.usage, rc.log)

	want := func(step string, paths map[string]bool) {
		t.Helper()
		if err := rc.reconcile(context.Background()); err != nil {
			t.Fatalf("%s: reconcile: %v", step, err)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if fmt.Sprint(fake.paths) != fmt.Sprint(paths) {
			t.Fatalf("%s: paths = %v, want %v", step, fake.paths, paths)
		}
	}
	u.set(1000*mb, 99*mb)
	want("below the floor", map[string]bool{"s-aaa111": false})
	if !rc.floor.paused() {
		t.Fatal("not paused below the floor")
	}
	u.set(1000*mb, 140*mb)
	want("above the floor, below 1.5x", map[string]bool{"s-aaa111": false})
	u.set(0, 0)
	want("statfs failed", map[string]bool{"s-aaa111": false})
	u.set(1000*mb, 150*mb)
	want("at 1.5x", map[string]bool{"s-aaa111": true, "s-bbb222": true})
	u.set(0, 0)
	want("statfs failed while recording", map[string]bool{"s-aaa111": true, "s-bbb222": true})

	off := newReconciler(fs, newMTXClient(srv.URL, ""), rc.log)
	off.floor = newRecordFloor("/recordings", 0, u.usage, rc.log)
	u.set(1000*mb, 0)
	if err := off.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if off.floor.paused() {
		t.Fatal("floor 0 paused recording")
	}
}

// TestAdminStatsRecordingPaused: the admin stats report a paused recordings
// floor (disk.recording_paused).
func TestAdminStatsRecordingPaused(t *testing.T) {
	cfg := testConfig()
	cfg.RecordingsDir = t.TempDir()
	cfg.RecordingsMinFreeMB = 1 << 30 // more than any test volume has free
	s, h := newServer(cfg, teamsFixture(), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.reconcile.floor.check()
	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/stats", nil, map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("stats: %d %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Disk struct {
			RecordingPaused bool `json:"recording_paused"`
		} `json:"disk"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.Disk.RecordingPaused {
		t.Fatalf("recording_paused = %v (err %v), body %s", resp.Disk.RecordingPaused, err, rec.Body.String())
	}
}

// TestInviteRefusalsAreLogged: the public registration and the per-lead
// invitation limiters log a refusal like the other limiters, once per
// limiter, client bucket and minute.
func TestInviteRefusalsAreLogged(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer, cfg.ZitadelClientID = iss.URL(), ""
	cfg.LeadInvitesPerDay = 1
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	var logs lockedLog
	fs := leadInvitesFixture()
	h := New(cfg, fs, v, &fakeDir{createSub: "9000000001", createSent: true}, slog.New(slog.NewTextHandler(&logs, nil)))

	reg := "/api/v1/public/invites/" + strings.Repeat("z", 43) + "/register"
	for i := 0; i < 7; i++ {
		doJSON(t, h, http.MethodPost, reg, registerBody(), nil)
	}
	if n := logs.count(`msg="rate limited" limiter=public_invite`); n != 1 {
		t.Fatalf("%d public_invite lines, want 1:\n%s", n, logs.String())
	}

	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	url := "/api/v1/teams/" + teamAID + "/invites"
	for i := 0; i < 3; i++ {
		doJSON(t, h, http.MethodPost, url, map[string]any{"email": fmt.Sprintf("m%d@example.com", i), "display_name": "M"}, lead)
	}
	if n := logs.count(`msg="rate limited" limiter=lead_invite`); n != 1 {
		t.Fatalf("%d lead_invite lines, want 1:\n%s", n, logs.String())
	}
}
