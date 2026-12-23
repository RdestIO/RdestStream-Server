package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

const (
	appStatsInstallA = "aaaaaaaa-0000-4000-8000-00000000000a"
	appStatsInstallB = "bbbbbbbb-0000-4000-8000-00000000000b"
	appStatsInstallC = "cccccccc-0000-4000-8000-00000000000c"
	appStatsInstallD = "dddddddd-0000-4000-8000-00000000000d"
	appStatsTeam1    = "11111111-0000-4000-8000-000000000001"
	appStatsTeam2    = "22222222-0000-4000-8000-000000000002"
	appStatsStreamX  = "eeeeeeee-0000-4000-8000-00000000000e"
	appStatsStreamY  = "ffffffff-0000-4000-8000-00000000000f"
	appStatsStreamZ  = "99999999-0000-4000-8000-000000000009"
)

var appStatsAdmin = map[string]string{"Authorization": "Bearer test-admin-token"}

// appStatsFixture fills fs with the data of TestAggregateShape (package
// usage) moved so that its 2026-12-08 is today (a DayOf value), at the same
// Warsaw wall-clock times. A 30-day period also holds installation C (day
// -18), session S4 (day -7) and the download of day -8, which the 7-day
// period leaves out.
func appStatsFixture(t *testing.T, fs *fakeStore, today time.Time) {
	t.Helper()
	loc := warsawLocation(t)
	day := func(off int) time.Time { return today.AddDate(0, 0, off) }
	at := func(off, hour, minute int) time.Time {
		y, m, d := day(off).Date()
		return time.Date(y, m, d, hour, minute, 0, 0, loc)
	}
	yes, no := true, false

	fs.statsActivity = []usage.ActivityRow{
		{Day: day(-5), InstallID: appStatsInstallA, AppVersion: "1.10.0", AppVersionCode: 40,
			AndroidSDK: 30, AndroidRelease: "11", DeviceModel: "Cat S62 Pro"},
		{Day: day(0), InstallID: appStatsInstallA, AppVersion: "1.11.0", AppVersionCode: 41,
			AndroidSDK: 30, AndroidRelease: "11", DeviceModel: "Cat S62 Pro", Paired: true, TeamID: appStatsTeam1},
		{Day: day(0), InstallID: appStatsInstallB, AppVersion: "1.11.0", AppVersionCode: 41,
			AndroidSDK: 34, AndroidRelease: "14", DeviceModel: "Pixel 8", Paired: true, TeamID: appStatsTeam2},
		{Day: day(-18), InstallID: appStatsInstallC, AppVersion: "1.9.0", AppVersionCode: 39,
			AndroidSDK: 29, AndroidRelease: "10", DeviceModel: "Moto G8", Paired: true, TeamID: appStatsTeam1},
		{Day: day(-3), InstallID: appStatsInstallD},
	}
	fs.statsSessions = []usage.Session{
		{ID: "s1", StreamID: appStatsStreamX, TeamID: appStatsTeam1, Kind: "device", Protocol: "rtsp",
			StartedAt: at(0, 9, 0), LastAliveAt: at(0, 10, 0), EndedAt: at(0, 10, 0), EndReason: "device_stop",
			InstallID: appStatsInstallA, AppVersion: "1.11.0", AppVersionCode: 41, Source: "screen", LocalRecording: &yes},
		{ID: "s2", StreamID: appStatsStreamX, TeamID: appStatsTeam1, Kind: "device", Protocol: "webrtc",
			StartedAt: at(-1, 23, 30), LastAliveAt: at(-1, 23, 40), EndedAt: at(-1, 23, 40), EndReason: "no_signal",
			InstallID: appStatsInstallA, AppVersion: "1.11.0", AppVersionCode: 41, Source: "usb_grabber", LocalRecording: &no},
		{ID: "s3", StreamID: appStatsStreamY, TeamID: appStatsTeam2, Kind: "external", Protocol: "srt",
			StartedAt: at(0, 11, 0), LastAliveAt: at(0, 11, 20)},
		{ID: "s4", StreamID: appStatsStreamZ, TeamID: appStatsTeam2, Kind: "device", Protocol: "rtsp",
			StartedAt: at(-7, 23, 30), LastAliveAt: at(-7, 23, 45), EndedAt: at(-7, 23, 45), EndReason: "no_signal",
			InstallID: appStatsInstallB, AppVersion: "1.11.0", AppVersionCode: 41, Source: "screen", LocalRecording: &yes},
		{ID: "s5", StreamID: appStatsStreamZ, TeamID: appStatsTeam2, Kind: "device", Protocol: "rtsp",
			StartedAt: at(-6, 0, 30), LastAliveAt: at(-6, 1, 0), EndedAt: at(-6, 1, 0), EndReason: "unpaired",
			InstallID: appStatsInstallB, AppVersion: "1.11.0", AppVersionCode: 41},
	}
	fs.statsDownloads = []usage.DownloadRow{
		{Day: day(-8), AppVersion: "1.10.0", AppVersionCode: 40, Client: "app", Count: 4},
		{Day: day(-4), AppVersion: "1.10.0", AppVersionCode: 40, Client: "other", Count: 1},
		{Day: day(0), AppVersion: "1.11.0", AppVersionCode: 41, Client: "app", Count: 3},
		{Day: day(0), AppVersion: "1.11.0", AppVersionCode: 41, Client: "other", Count: 2},
	}
	activityDay, downloadDay, sessionStart := day(-18), day(-8), at(-7, 23, 30)
	fs.statsFirst = usage.FirstData{ActivityDay: &activityDay, DownloadDay: &downloadDay, SessionStart: &sessionStart}
}

// getAppStats requests the statistics with query as the admin and decodes
// the 200 response.
func getAppStats(t *testing.T, h http.Handler, query string) usage.AppStats {
	t.Helper()
	rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/app-stats"+query, nil, appStatsAdmin)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET app-stats%s: %d %s", query, rec.Code, rec.Body.String())
	}
	var st usage.AppStats
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return st
}

// checkAppStatsJSON compares the JSON of got with the JSON document want.
func checkAppStatsJSON(t *testing.T, name string, got any, want string) {
	t.Helper()
	gb, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("%s: marshal: %v", name, err)
	}
	var g, w any
	if err := json.Unmarshal(gb, &g); err != nil {
		t.Fatalf("%s: unmarshal %s: %v", name, gb, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: bad expectation %s: %v", name, want, err)
	}
	if !reflect.DeepEqual(g, w) {
		wb, _ := json.Marshal(w)
		t.Errorf("%s\n got %s\nwant %s", name, gb, wb)
	}
}

// checkAppStatsReads checks that the store has had calls reads, the last ones
// from the start of the days-day period that ends with the day of now, and
// returns that period's first day.
func checkAppStatsReads(t *testing.T, fs *fakeStore, calls, days int, now time.Time) time.Time {
	t.Helper()
	got := fs.statsReadSnapshot()
	if got.calls != calls {
		t.Fatalf("store reads = %d, want %d", got.calls, calls)
	}
	firstDay, from := usage.PeriodStart(now, warsawLocation(t), days)
	if !got.activityFrom.Equal(firstDay) || !got.downloadsFrom.Equal(firstDay) || !got.sessionsFrom.Equal(from) {
		t.Fatalf("reads from activity %v, downloads %v, sessions %v; want %v, %v, %v",
			got.activityFrom, got.downloadsFrom, got.sessionsFrom, firstDay, firstDay, from)
	}
	return firstDay
}

// appStatsNow is the handler's clock in these tests (23:59:30 in Warsaw); a
// handler reading the real clock gets another period.
var appStatsNow = time.Date(2026, 11, 2, 22, 59, 30, 0, time.UTC)

// newAppStatsServer is newUsageServer with the statistics clock at appStatsNow
// and fs filled with appStatsFixture for that day.
func newAppStatsServer(t *testing.T, fs *fakeStore) (time.Time, http.Handler) {
	t.Helper()
	today := usage.DayOf(appStatsNow, warsawLocation(t))
	appStatsFixture(t, fs, today)
	srv, h := newUsageServer(t, fs)
	srv.usageNow = func() time.Time { return appStatsNow }
	return today, h
}

func TestAdminAppStats(t *testing.T) {
	fs := &fakeStore{}
	today, h := newAppStatsServer(t, fs)

	got := getAppStats(t, h, "")
	firstDay := checkAppStatsReads(t, fs, 4, 30, appStatsNow)
	if got.Days != 30 || got.Since != usage.FormatDay(firstDay) || len(got.PerDay) != 30 {
		t.Fatalf("days, since, len(per_day) = %d, %q, %d; want 30, %q, 30",
			got.Days, got.Since, len(got.PerDay), usage.FormatDay(firstDay))
	}
	checkAppStatsJSON(t, "totals", got.Totals, `{"active_installs": 4, "paired_installs": 3, "streaming_installs": 2,
		"active_teams": 2, "active_streams": 3, "sessions": 5, "stream_seconds": 8100, "median_session_seconds": 1350}`)
	checkAppStatsJSON(t, "per_day today", got.PerDay[29], `{"day": "`+usage.FormatDay(today)+`",
		"active_installs": 2, "sessions": 2, "stream_seconds": 4800}`)
	checkAppStatsJSON(t, "downloads", got.Downloads, `[
		{"app_version": "1.11.0", "app_version_code": 41, "app": 3, "other": 2},
		{"app_version": "1.10.0", "app_version_code": 40, "app": 4, "other": 1}]`)
	checkAppStatsJSON(t, "collecting_since", got.CollectingSince, `"`+usage.FormatDay(today.AddDate(0, 0, -18))+`"`)
}

func TestAdminAppStatsDays(t *testing.T) {
	fs := &fakeStore{}
	_, h := newAppStatsServer(t, fs)

	got := getAppStats(t, h, "?days=7")
	firstDay := checkAppStatsReads(t, fs, 4, 7, appStatsNow)
	if got.Days != 7 || got.Since != usage.FormatDay(firstDay) || len(got.PerDay) != 7 {
		t.Fatalf("days=7: days, since, len(per_day) = %d, %q, %d", got.Days, got.Since, len(got.PerDay))
	}
	checkAppStatsJSON(t, "totals days=7", got.Totals, `{"active_installs": 3, "paired_installs": 2, "streaming_installs": 2,
		"active_teams": 2, "active_streams": 3, "sessions": 4, "stream_seconds": 7200, "median_session_seconds": 1800}`)
	checkAppStatsJSON(t, "downloads days=7", got.Downloads, `[
		{"app_version": "1.11.0", "app_version_code": 41, "app": 3, "other": 2},
		{"app_version": "1.10.0", "app_version_code": 40, "app": 0, "other": 1}]`)

	got = getAppStats(t, h, "?days=")
	checkAppStatsReads(t, fs, 8, 30, appStatsNow)
	if got.Days != 30 || len(got.PerDay) != 30 {
		t.Fatalf("days=: days, len(per_day) = %d, %d, want 30, 30", got.Days, len(got.PerDay))
	}
	got = getAppStats(t, h, "?days=90")
	checkAppStatsReads(t, fs, 12, 90, appStatsNow)
	if got.Days != 90 || len(got.PerDay) != 90 {
		t.Fatalf("days=90: days, len(per_day) = %d, %d, want 90, 90", got.Days, len(got.PerDay))
	}

	for _, q := range []string{"?days=14", "?days=abc", "?days=-7", "?days=07"} {
		rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/app-stats"+q, nil, appStatsAdmin)
		if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_request" ||
			!strings.Contains(rec.Body.String(), "days must be 7, 30 or 90") {
			t.Errorf("%s: %d %s, want 400 invalid_request", q, rec.Code, rec.Body.String())
		}
	}
	if n := fs.statsReadSnapshot().calls; n != 12 {
		t.Errorf("store reads after the rejected requests = %d, want 12", n)
	}
}

// newAppStatsZitadelServer is newUsageServer with a Zitadel verifier.
func newAppStatsZitadelServer(t *testing.T, fs *fakeStore) (http.Handler, *authtest.Issuer) {
	t.Helper()
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.StatsLocation = warsawLocation(t)
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = "" // audience check skipped in these tests
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	_, h := newServer(cfg, fs, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return h, iss
}

func TestAdminAppStatsAccess(t *testing.T) {
	const path = "/api/v1/admin/app-stats"
	fs := leadFixture()
	h, iss := newAppStatsZitadelServer(t, fs)

	if rec := doJSON(t, h, http.MethodGet, path, nil, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", rec.Code)
	}
	// A team member and a team lead get the refusal of GET /admin/stats.
	for _, sub := range []string{"member-1", "lead-1"} {
		tok := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
		got := doJSON(t, h, http.MethodGet, path, nil, tok)
		want := doJSON(t, h, http.MethodGet, "/api/v1/admin/stats", nil, tok)
		if got.Code != http.StatusForbidden || got.Code != want.Code || errCode(t, got) != errCode(t, want) {
			t.Errorf("%s: %d %s, want 403 like /admin/stats: %d %s", sub, got.Code, got.Body.String(), want.Code, want.Body.String())
		}
	}
	if rec := doJSON(t, h, http.MethodGet, path, nil, appStatsAdmin); rec.Code != http.StatusOK {
		t.Errorf("admin: %d %s, want 200", rec.Code, rec.Body.String())
	}
	if n := fs.statsReadSnapshot().calls; n != 4 {
		t.Errorf("store reads = %d, want 4 (admin only)", n)
	}

	off := &fakeStore{}
	if rec := doJSON(t, newTestServer(off), http.MethodGet, path, nil, appStatsAdmin); rec.Code != http.StatusNotFound {
		t.Errorf("statistics off: %d, want 404", rec.Code)
	}
	if n := off.statsReadSnapshot().calls; n != 0 {
		t.Errorf("statistics off: store reads = %d, want 0", n)
	}
}

// Each failing read answers 500 internal_error and ends the request.
func TestAdminAppStatsStoreError(t *testing.T) {
	down := errors.New("database is down")
	cases := []struct {
		read  string
		fail  func(*fakeStore)
		reads int // reads made, the failing one last
	}{
		{"ListAppActivity", func(f *fakeStore) { f.statsActivityErr = down }, 1},
		{"ListSessionsSince", func(f *fakeStore) { f.statsSessionsErr = down }, 2},
		{"ListAppDownloads", func(f *fakeStore) { f.statsDownloadsErr = down }, 3},
		{"UsageFirstData", func(f *fakeStore) { f.statsFirstErr = down }, 4},
	}
	for _, tc := range cases {
		t.Run(tc.read, func(t *testing.T) {
			fs := &fakeStore{}
			tc.fail(fs)
			_, h := newUsageServer(t, fs)
			rec := doJSON(t, h, http.MethodGet, "/api/v1/admin/app-stats", nil, appStatsAdmin)
			if rec.Code != http.StatusInternalServerError || errCode(t, rec) != "internal_error" {
				t.Fatalf("%d %s, want 500 internal_error", rec.Code, rec.Body.String())
			}
			if n := fs.statsReadSnapshot().calls; n != tc.reads {
				t.Fatalf("store reads = %d, want %d", n, tc.reads)
			}
		})
	}
}
