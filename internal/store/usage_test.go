package store_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

var (
	usageDay     = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC) // a usage.DayOf value
	usageT0      = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	usageInstall = "6f1c2a4e-8b3d-4c5e-9f7a-0b1c2d3e4f5a"
	usageTeam1   = "11111111-1111-4111-8111-111111111111"
	usageTeam2   = "22222222-2222-4222-8222-222222222222"
	usageInfo    = usage.AppInfo{
		InstallID:      usageInstall,
		AppVersion:     "1.11.0",
		AppVersionCode: 41,
		AndroidSDK:     30,
		AndroidRelease: "11",
		DeviceModel:    "Cat S62 Pro",
	}
)

func mustUpsertActivity(t *testing.T, st *store.Store, a usage.Activity, at time.Time) {
	t.Helper()
	if err := st.UpsertAppActivity(context.Background(), a, at); err != nil {
		t.Fatalf("UpsertAppActivity: %v", err)
	}
}

func mustListActivity(t *testing.T, st *store.Store, fromDay time.Time) []usage.ActivityRow {
	t.Helper()
	rows, err := st.ListAppActivity(context.Background(), fromDay)
	if err != nil {
		t.Fatalf("ListAppActivity: %v", err)
	}
	return rows
}

// checkActivity compares rows with want, days by Equal.
func checkActivity(t *testing.T, got, want []usage.ActivityRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("activity rows = %+v, want %+v", got, want)
	}
	for i := range got {
		g := got[i]
		if !g.Day.Equal(want[i].Day) {
			t.Fatalf("row %d day = %v, want %v", i, g.Day, want[i].Day)
		}
		g.Day = want[i].Day
		if g != want[i] {
			t.Fatalf("row %d = %+v, want %+v", i, g, want[i])
		}
	}
}

// activityTimes reads first_at and last_at, which ActivityRow leaves out.
func activityTimes(t *testing.T, st *store.Store, day time.Time, installID string) (first, last time.Time) {
	t.Helper()
	err := st.PoolForTest().QueryRow(context.Background(),
		`SELECT first_at, last_at FROM app_activity_daily WHERE day = $1 AND install_id = $2::uuid`,
		day, installID,
	).Scan(&first, &last)
	if err != nil {
		t.Fatalf("read activity times: %v", err)
	}
	return first, last
}

func activityRow(day time.Time, info usage.AppInfo, paired bool, teamID string) usage.ActivityRow {
	return usage.ActivityRow{
		Day:            day,
		InstallID:      info.InstallID,
		AppVersion:     info.AppVersion,
		AppVersionCode: info.AppVersionCode,
		AndroidSDK:     info.AndroidSDK,
		AndroidRelease: info.AndroidRelease,
		DeviceModel:    info.DeviceModel,
		Paired:         paired,
		TeamID:         teamID,
	}
}

func TestUpsertAppActivity(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	mustUpsertActivity(t, st, usage.Activity{Day: usageDay, Info: usageInfo}, usageT0)
	checkActivity(t, mustListActivity(t, st, usageDay), []usage.ActivityRow{activityRow(usageDay, usageInfo, false, "")})

	// A later write replaces the descriptive fields and moves last_at only.
	newer := usageInfo
	newer.AppVersion = "1.11.1"
	mustUpsertActivity(t, st, usage.Activity{Day: usageDay, Info: newer}, usageT0.Add(time.Hour))
	checkActivity(t, mustListActivity(t, st, usageDay), []usage.ActivityRow{activityRow(usageDay, newer, false, "")})
	first, last := activityTimes(t, st, usageDay, usageInstall)
	if !first.Equal(usageT0) || !last.Equal(usageT0.Add(time.Hour)) {
		t.Fatalf("first_at, last_at = %v, %v; want %v, %v", first, last, usageT0, usageT0.Add(time.Hour))
	}

	// A write that arrives late keeps the later last_at.
	mustUpsertActivity(t, st, usage.Activity{Day: usageDay, Info: newer}, usageT0.Add(30*time.Minute))
	first, last = activityTimes(t, st, usageDay, usageInstall)
	if !first.Equal(usageT0) || !last.Equal(usageT0.Add(time.Hour)) {
		t.Fatalf("after a late write first_at, last_at = %v, %v; want %v, %v", first, last, usageT0, usageT0.Add(time.Hour))
	}

	// Paired stays true for the day; only a paired write changes the team.
	at := usageT0.Add(2 * time.Hour)
	for _, step := range []struct {
		name     string
		paired   bool
		teamID   string
		wantTeam string
	}{
		{"paired T1", true, usageTeam1, usageTeam1},
		{"unpaired without team", false, "", usageTeam1},
		{"paired T2", true, usageTeam2, usageTeam2},
	} {
		at = at.Add(time.Minute)
		mustUpsertActivity(t, st, usage.Activity{Day: usageDay, Info: newer, Paired: step.paired, TeamID: step.teamID}, at)
		rows := mustListActivity(t, st, usageDay)
		if len(rows) != 1 || !rows[0].Paired || rows[0].TeamID != step.wantTeam {
			t.Fatalf("%s: rows = %+v, want Paired true and TeamID %s", step.name, rows, step.wantTeam)
		}
	}

	// Empty descriptive fields are stored as NULL and read back empty.
	mustUpsertActivity(t, st, usage.Activity{Day: usageDay, Info: usage.AppInfo{InstallID: usageInstall}}, at.Add(time.Minute))
	checkActivity(t, mustListActivity(t, st, usageDay),
		[]usage.ActivityRow{activityRow(usageDay, usage.AppInfo{InstallID: usageInstall}, true, usageTeam2)})
	var allNull bool
	if err := st.PoolForTest().QueryRow(ctx,
		`SELECT app_version IS NULL AND app_version_code IS NULL AND android_sdk IS NULL
		        AND android_release IS NULL AND device_model IS NULL
		 FROM app_activity_daily WHERE day = $1 AND install_id = $2::uuid`,
		usageDay, usageInstall,
	).Scan(&allNull); err != nil {
		t.Fatalf("read descriptive columns: %v", err)
	}
	if !allNull {
		t.Fatal("descriptive columns after an empty write are not all NULL")
	}
	if first, _ := activityTimes(t, st, usageDay, usageInstall); !first.Equal(usageT0) {
		t.Fatalf("first_at = %v, want %v", first, usageT0)
	}
}

func TestUpsertAppActivityDays(t *testing.T) {
	st := newTestStore(t)
	next := usageDay.AddDate(0, 0, 1)
	other := usageInfo
	other.InstallID = "0a0b0c0d-0e0f-4a1b-8c2d-3e4f5a6b7c8d" // sorts before usageInstall

	mustUpsertActivity(t, st, usage.Activity{Day: usageDay, Info: usageInfo}, usageT0)
	mustUpsertActivity(t, st, usage.Activity{Day: next, Info: usageInfo}, usageT0.Add(24*time.Hour))
	mustUpsertActivity(t, st, usage.Activity{Day: usageDay, Info: other}, usageT0.Add(time.Hour))

	checkActivity(t, mustListActivity(t, st, usageDay), []usage.ActivityRow{
		activityRow(usageDay, other, false, ""),
		activityRow(usageDay, usageInfo, false, ""),
		activityRow(next, usageInfo, false, ""),
	})
	checkActivity(t, mustListActivity(t, st, next), []usage.ActivityRow{activityRow(next, usageInfo, false, "")})
}

// UnpairedActivityInstalls lists the installations of the day whose row is
// not paired, by id.
func TestUnpairedActivityInstalls(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if ids, err := st.UnpairedActivityInstalls(ctx, usageDay); err != nil || ids == nil || len(ids) != 0 {
		t.Fatalf("empty table: %v, %v; want an empty list", ids, err)
	}
	install := func(n int) string { return fmt.Sprintf("0a0b0c0d-0e0f-4a1b-8c2d-%012d", n) }
	write := func(n int, day time.Time, paired bool) {
		info := usageInfo
		info.InstallID = install(n)
		mustUpsertActivity(t, st, usage.Activity{Day: day, Info: info, Paired: paired}, usageT0)
	}
	write(2, usageDay, false)
	write(1, usageDay, false)
	write(3, usageDay, true)
	write(4, usageDay, false)
	write(4, usageDay, true) // paired later that day
	write(5, usageDay.AddDate(0, 0, -1), false)
	write(6, usageDay.AddDate(0, 0, 1), false)

	ids, err := st.UnpairedActivityInstalls(ctx, usageDay)
	if err != nil {
		t.Fatalf("UnpairedActivityInstalls: %v", err)
	}
	if want := []string{install(1), install(2)}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
}

func TestSetDeviceAppInfo(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	team, err := st.CreateTeam(ctx, "Team usage")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	s := mustCreateStream(t, st, "Usage", "s-usage111")
	if _, _, _, err := st.SetStreamTeam(ctx, s.ID, &team.ID); err != nil {
		t.Fatalf("SetStreamTeam: %v", err)
	}
	mustPairDevice(t, st, s.ID, "511111", "hash-usage111")

	lookup := func(path string) (usage.SessionStream, bool) {
		t.Helper()
		ss, found, err := st.LookupSessionStream(ctx, path)
		if err != nil {
			t.Fatalf("LookupSessionStream(%s): %v", path, err)
		}
		return ss, found
	}

	if err := st.SetDeviceAppInfo(ctx, "hash-usage111", usageInfo); err != nil {
		t.Fatalf("SetDeviceAppInfo: %v", err)
	}
	want := usage.SessionStream{
		StreamID: s.ID, TeamID: team.ID, Kind: "device",
		InstallID: usageInstall, AppVersion: "1.11.0", AppVersionCode: 41,
	}
	if ss, found := lookup("s-usage111"); !found || ss != want {
		t.Fatalf("LookupSessionStream = %+v, %v; want %+v, true", ss, found, want)
	}
	var (
		sdk            int
		release, model string
	)
	if err := st.PoolForTest().QueryRow(ctx,
		`SELECT android_sdk, android_release, device_model FROM devices WHERE token_hash = $1`, "hash-usage111",
	).Scan(&sdk, &release, &model); err != nil {
		t.Fatalf("read device columns: %v", err)
	}
	if sdk != 30 || release != "11" || model != "Cat S62 Pro" {
		t.Fatalf("device sdk, release, model = %d, %q, %q", sdk, release, model)
	}

	// A changed version reaches the row.
	newer := usageInfo
	newer.AppVersion, newer.AppVersionCode = "1.11.1", 42
	if err := st.SetDeviceAppInfo(ctx, "hash-usage111", newer); err != nil {
		t.Fatalf("SetDeviceAppInfo(newer): %v", err)
	}
	want.AppVersion, want.AppVersionCode = "1.11.1", 42
	if ss, found := lookup("s-usage111"); !found || ss != want {
		t.Fatalf("after update LookupSessionStream = %+v, %v; want %+v, true", ss, found, want)
	}

	// The same values again leave the row version untouched.
	xmin := func() string {
		t.Helper()
		var v string
		if err := st.PoolForTest().QueryRow(ctx,
			`SELECT xmin::text FROM devices WHERE token_hash = $1`, "hash-usage111",
		).Scan(&v); err != nil {
			t.Fatalf("read xmin: %v", err)
		}
		return v
	}
	before := xmin()
	if err := st.SetDeviceAppInfo(ctx, "hash-usage111", newer); err != nil {
		t.Fatalf("SetDeviceAppInfo(same): %v", err)
	}
	if after := xmin(); after != before {
		t.Fatalf("xmin after an unchanged write = %s, want %s (row rewritten)", after, before)
	}

	if err := st.SetDeviceAppInfo(ctx, "hash-unknown", usageInfo); err != nil {
		t.Fatalf("SetDeviceAppInfo(unknown token) = %v, want nil", err)
	}

	bare := mustCreateStream(t, st, "Bare", "s-usage222")
	wantBare := usage.SessionStream{StreamID: bare.ID, Kind: "device"}
	if ss, found := lookup("s-usage222"); !found || ss != wantBare {
		t.Fatalf("stream without device: %+v, %v; want %+v, true", ss, found, wantBare)
	}

	if ss, found := lookup("s-nope"); found {
		t.Fatalf("LookupSessionStream(s-nope) = %+v, true; want found false", ss)
	}
}

// With more than one device row for a stream (two PINs redeemed at once),
// the session copies the app fields of the newest pairing.
func TestLookupSessionStreamNewestDevice(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Two devices", "s-usage444")
	mustPairDevice(t, st, s.ID, "544444", "hash-usage444")
	if err := st.SetDeviceAppInfo(ctx, "hash-usage444", usageInfo); err != nil {
		t.Fatalf("SetDeviceAppInfo: %v", err)
	}
	addDevice := func(hash, version string, code int, createdAt time.Time) {
		t.Helper()
		if _, err := st.PoolForTest().Exec(ctx,
			`INSERT INTO devices (token_hash, stream_id, name, created_at, install_id, app_version, app_version_code)
			 VALUES ($1, $2::uuid, 'Pixel', $3, $4::uuid, $5, $6)`,
			hash, s.ID, createdAt, usageInstall, version, code,
		); err != nil {
			t.Fatalf("insert device %s: %v", hash, err)
		}
	}
	check := func(when, version string, code int) {
		t.Helper()
		ss, found, err := st.LookupSessionStream(ctx, "s-usage444")
		if err != nil || !found || ss.AppVersion != version || ss.AppVersionCode != code {
			t.Fatalf("%s: LookupSessionStream = %+v, %v, %v; want version %s (%d)", when, ss, found, err, version, code)
		}
	}

	addDevice("hash-usage444-old", "1.10.0", 40, time.Now().Add(-time.Hour))
	check("older row added", "1.11.0", 41)
	addDevice("hash-usage444-new", "1.12.0", 43, time.Now().Add(time.Hour))
	check("newer row added", "1.12.0", 43)
}

func TestAddAppDownload(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	prev := usageDay.AddDate(0, 0, -1)

	add := func(day time.Time, client string) {
		t.Helper()
		if err := st.AddAppDownload(ctx, day, "1.11.0", 41, client); err != nil {
			t.Fatalf("AddAppDownload: %v", err)
		}
	}
	for range 3 {
		add(usageDay, "app")
	}
	add(usageDay, "other")
	add(prev, "app")

	check := func(fromDay time.Time, want []usage.DownloadRow) {
		t.Helper()
		got, err := st.ListAppDownloads(ctx, fromDay)
		if err != nil {
			t.Fatalf("ListAppDownloads: %v", err)
		}
		if len(got) != len(want) {
			t.Fatalf("ListAppDownloads(%s) = %+v, want %+v", usage.FormatDay(fromDay), got, want)
		}
		for i := range got {
			g := got[i]
			if !g.Day.Equal(want[i].Day) {
				t.Fatalf("row %d day = %v, want %v", i, g.Day, want[i].Day)
			}
			g.Day = want[i].Day
			if g != want[i] {
				t.Fatalf("row %d = %+v, want %+v", i, g, want[i])
			}
		}
	}
	today := []usage.DownloadRow{
		{Day: usageDay, AppVersion: "1.11.0", AppVersionCode: 41, Client: "app", Count: 3},
		{Day: usageDay, AppVersion: "1.11.0", AppVersionCode: 41, Client: "other", Count: 1},
	}
	check(usageDay, today)
	check(prev, append([]usage.DownloadRow{
		{Day: prev, AppVersion: "1.11.0", AppVersionCode: 41, Client: "app", Count: 1},
	}, today...))
}

func TestActivitySurvivesStreamAndTeamDelete(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	team, err := st.CreateTeam(ctx, "Team to delete")
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	s := mustCreateStream(t, st, "To delete", "s-usage333")
	if _, _, _, err := st.SetStreamTeam(ctx, s.ID, &team.ID); err != nil {
		t.Fatalf("SetStreamTeam: %v", err)
	}
	mustPairDevice(t, st, s.ID, "533333", "hash-usage333")
	if err := st.SetDeviceAppInfo(ctx, "hash-usage333", usageInfo); err != nil {
		t.Fatalf("SetDeviceAppInfo: %v", err)
	}
	mustUpsertActivity(t, st, usage.Activity{Day: usageDay, Info: usageInfo, Paired: true, TeamID: team.ID}, usageT0)
	want := []usage.ActivityRow{activityRow(usageDay, usageInfo, true, team.ID)}
	checkActivity(t, mustListActivity(t, st, usageDay), want)

	if ok, err := st.DeleteStream(ctx, s.ID); err != nil || !ok {
		t.Fatalf("DeleteStream: ok=%v err=%v", ok, err)
	}
	if ok, err := st.DeleteTeam(ctx, team.ID); err != nil || !ok {
		t.Fatalf("DeleteTeam: ok=%v err=%v", ok, err)
	}
	checkActivity(t, mustListActivity(t, st, usageDay), want)
}

// mustSessionStream creates a device stream at path, assigned to a new team
// when withTeam.
func mustSessionStream(t *testing.T, st *store.Store, path string, withTeam bool) store.Stream {
	t.Helper()
	if !withTeam {
		return mustCreateStream(t, st, "Sessions "+path, path)
	}
	ctx := context.Background()
	team, err := st.CreateTeam(ctx, "Team "+path)
	if err != nil {
		t.Fatalf("CreateTeam: %v", err)
	}
	s, err := st.CreateTeamStream(ctx, "Sessions "+path, path, path, "pw-"+path, "device", team.ID, 0)
	if err != nil {
		t.Fatalf("CreateTeamStream(%s): %v", path, err)
	}
	return s
}

// sessionRow returns an open device session of stream s started at `at`.
func sessionRow(s store.Stream, at time.Time) usage.Session {
	teamID := ""
	if s.TeamID != nil {
		teamID = *s.TeamID
	}
	return usage.Session{
		ID: usage.NewSessionID(), Path: s.Path, StreamID: s.ID, TeamID: teamID, Kind: "device", Protocol: "rtsp",
		StartedAt: at, LastAliveAt: at, InstallID: usageInstall, AppVersion: "1.11.0", AppVersionCode: 41,
	}
}

// closedSession returns ss ended at endedAt, last alive then.
func closedSession(ss usage.Session, endedAt time.Time, reason string) usage.Session {
	ss.LastAliveAt, ss.EndedAt, ss.EndReason = endedAt, endedAt, reason
	return ss
}

// withoutPath returns copies of ss as ListSessionsSince reads them.
func withoutPath(ss ...usage.Session) []usage.Session {
	out := make([]usage.Session, len(ss))
	for i, s := range ss {
		s.Path = ""
		out[i] = s
	}
	return out
}

func sessionBool(b bool) *bool { return &b }

func mustSaveSession(t *testing.T, st *store.Store, ss usage.Session) {
	t.Helper()
	if err := st.SaveSession(context.Background(), ss); err != nil {
		t.Fatalf("SaveSession(%s): %v", ss.ID, err)
	}
}

func mustListSessions(t *testing.T, st *store.Store, from time.Time) []usage.Session {
	t.Helper()
	ss, err := st.ListSessionsSince(context.Background(), from)
	if err != nil {
		t.Fatalf("ListSessionsSince: %v", err)
	}
	return ss
}

// normSession puts the times of s in UTC, so equal rows compare equal.
func normSession(s usage.Session) usage.Session {
	s.StartedAt, s.LastAliveAt, s.EndedAt = s.StartedAt.UTC(), s.LastAliveAt.UTC(), s.EndedAt.UTC()
	return s
}

func fmtSessionRow(s usage.Session) string {
	lr := "nil"
	if s.LocalRecording != nil {
		lr = strconv.FormatBool(*s.LocalRecording)
	}
	s = normSession(s)
	s.LocalRecording = nil
	return fmt.Sprintf("%+v LocalRecording:%s", s, lr)
}

func checkSessions(t *testing.T, got, want []usage.Session) {
	t.Helper()
	if len(got) != len(want) {
		var rows []string
		for _, s := range got {
			rows = append(rows, fmtSessionRow(s))
		}
		t.Fatalf("%d sessions, want %d:\n%s", len(got), len(want), strings.Join(rows, "\n"))
	}
	for i := range got {
		if !reflect.DeepEqual(normSession(got[i]), normSession(want[i])) {
			t.Fatalf("session %d\n got %s\nwant %s", i, fmtSessionRow(got[i]), fmtSessionRow(want[i]))
		}
	}
}

// sessionNulls reports whether the optional columns of session id are all NULL.
func sessionNulls(t *testing.T, st *store.Store, id string) bool {
	t.Helper()
	var allNull bool
	if err := st.PoolForTest().QueryRow(context.Background(),
		`SELECT team_id IS NULL AND ended_at IS NULL AND end_reason IS NULL AND install_id IS NULL
		        AND app_version IS NULL AND app_version_code IS NULL AND source IS NULL AND local_recording IS NULL
		 FROM stream_sessions WHERE id = $1::uuid`, id,
	).Scan(&allNull); err != nil {
		t.Fatalf("read session columns: %v", err)
	}
	return allNull
}

func TestSaveSessionUpsert(t *testing.T) {
	st := newTestStore(t)
	s := mustSessionStream(t, st, "s-sess111", true)

	open := sessionRow(s, usageT0)
	mustSaveSession(t, st, open)
	checkSessions(t, mustListSessions(t, st, usageT0), withoutPath(open))
	mustSaveSession(t, st, open)
	checkSessions(t, mustListSessions(t, st, usageT0), withoutPath(open))

	alive := open
	alive.LastAliveAt = usageT0.Add(30 * time.Second)
	alive.Source, alive.LocalRecording = "screen", sessionBool(true)
	mustSaveSession(t, st, alive)
	checkSessions(t, mustListSessions(t, st, usageT0), withoutPath(alive))

	closed := alive
	closed.EndedAt, closed.EndReason = alive.LastAliveAt, "device_stop"
	mustSaveSession(t, st, closed)
	checkSessions(t, mustListSessions(t, st, usageT0), withoutPath(closed))

	// An update writes only last_alive_at, ended_at, end_reason, source and
	// local_recording.
	other := mustSessionStream(t, st, "s-sess222", true)
	rewrite := closed
	rewrite.StreamID, rewrite.TeamID, rewrite.Kind, rewrite.Protocol = other.ID, *other.TeamID, "external", "srt"
	rewrite.StartedAt = usageT0.Add(time.Second)
	rewrite.InstallID, rewrite.AppVersion, rewrite.AppVersionCode = "", "", 0
	mustSaveSession(t, st, rewrite)
	checkSessions(t, mustListSessions(t, st, usageT0), withoutPath(closed))

	// Empty optional fields are stored as NULL and read back empty.
	bare := usage.Session{
		ID: usage.NewSessionID(), Path: s.Path, StreamID: s.ID, Kind: "device", Protocol: "rtsp",
		StartedAt: usageT0.Add(time.Minute), LastAliveAt: usageT0.Add(time.Minute),
	}
	mustSaveSession(t, st, bare)
	checkSessions(t, mustListSessions(t, st, usageT0), withoutPath(closed, bare))
	if !sessionNulls(t, st, bare.ID) {
		t.Fatal("optional columns of a session without them are not all NULL")
	}
}

func TestSaveSessionOneOpenPerStream(t *testing.T) {
	st := newTestStore(t)
	s := mustSessionStream(t, st, "s-sess111", true)

	first := sessionRow(s, usageT0)
	mustSaveSession(t, st, first)
	second := sessionRow(s, usageT0.Add(time.Minute))
	var pgErr *pgconn.PgError
	if err := st.SaveSession(context.Background(), second); !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("SaveSession of a second open session of the stream = %v, want a unique violation", err)
	}
	checkSessions(t, mustListSessions(t, st, usageT0), withoutPath(first))

	first = closedSession(first, usageT0.Add(30*time.Second), "device_stop")
	mustSaveSession(t, st, first)
	mustSaveSession(t, st, second)
	checkSessions(t, mustListSessions(t, st, usageT0), withoutPath(first, second))
}

func TestSaveSessionDeletedStream(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustSessionStream(t, st, "s-sess111", true)
	if ok, err := st.DeleteStream(ctx, s.ID); err != nil || !ok {
		t.Fatalf("DeleteStream: ok=%v err=%v", ok, err)
	}

	// The session still names the deleted stream.
	gone := closedSession(sessionRow(s, usageT0), usageT0.Add(time.Minute), "no_signal")
	if err := st.SaveSession(ctx, gone); err != nil {
		t.Fatalf("SaveSession with a deleted stream: %v", err)
	}
	var streamNull bool
	if err := st.PoolForTest().QueryRow(ctx,
		`SELECT stream_id IS NULL FROM stream_sessions WHERE id = $1::uuid`, gone.ID,
	).Scan(&streamNull); err != nil {
		t.Fatalf("read stream_id: %v", err)
	}
	if !streamNull {
		t.Fatal("stream_id of a session of a deleted stream is not NULL")
	}
	want := withoutPath(gone)
	want[0].StreamID = ""
	checkSessions(t, mustListSessions(t, st, usageT0), want)
}

func TestPrepareOpenSessions(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	live := mustSessionStream(t, st, "s-sess111", true)
	quiet := mustSessionStream(t, st, "s-sess222", true)
	edge := mustSessionStream(t, st, "s-sess333", false)
	gone := mustSessionStream(t, st, "s-sess444", true)
	goneQuiet := mustSessionStream(t, st, "s-sess555", true)

	done := closedSession(sessionRow(quiet, usageT0.Add(-time.Hour)), usageT0.Add(-50*time.Minute), "device_stop")
	stale := sessionRow(quiet, usageT0.Add(-20*time.Minute))
	stale.LastAliveAt = usageT0.Add(-61 * time.Second)
	atLimit := sessionRow(edge, usageT0.Add(-15*time.Minute))
	atLimit.LastAliveAt = usageT0.Add(-60 * time.Second)
	fresh := sessionRow(live, usageT0.Add(-10*time.Minute))
	fresh.LastAliveAt = usageT0.Add(-10 * time.Second)
	fresh.Source, fresh.LocalRecording = "usb_grabber", sessionBool(false)
	orphan := sessionRow(gone, usageT0.Add(-5*time.Minute))
	orphan.LastAliveAt = usageT0.Add(-5 * time.Second)
	staleOrphan := sessionRow(goneQuiet, usageT0.Add(-4*time.Minute))
	staleOrphan.LastAliveAt = usageT0.Add(-2 * time.Minute)
	for _, ss := range []usage.Session{done, stale, atLimit, fresh, orphan, staleOrphan} {
		mustSaveSession(t, st, ss)
	}
	for _, s := range []store.Stream{gone, goneQuiet} {
		if ok, err := st.DeleteStream(ctx, s.ID); err != nil || !ok {
			t.Fatalf("DeleteStream(%s): ok=%v err=%v", s.Path, ok, err)
		}
	}

	// t0 is the server's start: sessions silent for more than 60 s end.
	got, err := st.PrepareOpenSessions(ctx, usageT0.Add(-60*time.Second))
	if err != nil {
		t.Fatalf("PrepareOpenSessions: %v", err)
	}
	checkSessions(t, got, []usage.Session{atLimit, fresh})

	stale = closedSession(stale, stale.LastAliveAt, "no_signal")
	orphan = closedSession(orphan, orphan.LastAliveAt, "stream_deleted")
	staleOrphan = closedSession(staleOrphan, staleOrphan.LastAliveAt, "no_signal")
	orphan.StreamID, staleOrphan.StreamID = "", ""
	checkSessions(t, mustListSessions(t, st, usageT0.Add(-time.Hour)),
		withoutPath(done, stale, atLimit, fresh, orphan, staleOrphan))
}

func TestLateStopReport(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustSessionStream(t, st, "s-sess111", true)
	at := func(minutes int) time.Time { return usageT0.Add(time.Duration(minutes) * time.Minute) }
	late := func(reason string, stoppedAt time.Time, want bool) {
		t.Helper()
		got, err := st.LateStopReport(ctx, s.Path, reason, stoppedAt)
		if err != nil || got != want {
			t.Fatalf("LateStopReport(%s, %s) = %v, %v; want %v, nil", reason, stoppedAt.Format(time.TimeOnly), got, err, want)
		}
	}
	reasons := func(want ...string) {
		t.Helper()
		var got []string
		for _, ss := range mustListSessions(t, st, usageT0) {
			got = append(got, ss.EndReason)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("end reasons %q, want %q", got, want)
		}
	}

	mustSaveSession(t, st, closedSession(sessionRow(s, usageT0), at(1), "no_signal"))
	late("device_stop", usageT0.Add(-time.Second), false)
	reasons("no_signal")
	late("device_stop", at(5), true)
	reasons("device_stop")

	// Only the stream's last session can take the report: not when it is
	// open, closed for another reason, or closed by a stop after an older
	// no_signal session.
	mustSaveSession(t, st, closedSession(sessionRow(s, at(10)), at(11), "no_signal"))
	third := sessionRow(s, at(20))
	mustSaveSession(t, st, third)
	late("device_stop", at(25), false)
	reasons("device_stop", "no_signal", "")
	mustSaveSession(t, st, closedSession(third, at(21), "unpaired"))
	late("device_stop", at(25), false)
	reasons("device_stop", "no_signal", "unpaired")
	mustSaveSession(t, st, closedSession(sessionRow(s, at(30)), at(31), "device_stop"))
	late("system_stop", at(35), false)
	reasons("device_stop", "no_signal", "unpaired", "device_stop")

	// A stop dated at the session's start applies, with the reported reason.
	mustSaveSession(t, st, closedSession(sessionRow(s, at(40)), at(41), "no_signal"))
	late("system_stop", at(15), false)
	reasons("device_stop", "no_signal", "unpaired", "device_stop", "no_signal")
	late("system_stop", at(40), true)
	reasons("device_stop", "no_signal", "unpaired", "device_stop", "system_stop")

	if ok, err := st.LateStopReport(ctx, "s-nope", "device_stop", at(50)); err != nil || ok {
		t.Fatalf("LateStopReport(unknown path) = %v, %v; want false, nil", ok, err)
	}
}

func TestSessionsSurviveStreamDelete(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustSessionStream(t, st, "s-sess111", true)
	closed := closedSession(sessionRow(s, usageT0), usageT0.Add(time.Minute), "device_stop")
	mustSaveSession(t, st, closed)

	if ok, err := st.DeleteStream(ctx, s.ID); err != nil || !ok {
		t.Fatalf("DeleteStream: ok=%v err=%v", ok, err)
	}
	want := withoutPath(closed)
	want[0].StreamID = ""
	checkSessions(t, mustListSessions(t, st, usageT0), want)

	if ok, err := st.DeleteTeam(ctx, *s.TeamID); err != nil || !ok {
		t.Fatalf("DeleteTeam: ok=%v err=%v", ok, err)
	}
	checkSessions(t, mustListSessions(t, st, usageT0), want)
}

func TestListSessionsSinceBoundary(t *testing.T) {
	st := newTestStore(t)
	s := mustSessionStream(t, st, "s-sess111", true)
	on := sessionRow(s, usageT0)
	before := closedSession(sessionRow(s, usageT0.Add(-time.Microsecond)), usageT0.Add(-time.Microsecond), "no_signal")
	mustSaveSession(t, st, on)
	mustSaveSession(t, st, before)

	checkSessions(t, mustListSessions(t, st, usageT0), withoutPath(on))
	checkSessions(t, mustListSessions(t, st, usageT0.Add(-time.Microsecond)), withoutPath(before, on))
}

func TestUsageFirstData(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	first, err := st.UsageFirstData(ctx)
	if err != nil {
		t.Fatalf("UsageFirstData: %v", err)
	}
	if first.ActivityDay != nil || first.DownloadDay != nil || first.SessionStart != nil {
		t.Fatalf("empty database: UsageFirstData = %+v, want three nil", first)
	}

	// The later row of each table is written first.
	mustUpsertActivity(t, st, usage.Activity{Day: usageDay, Info: usageInfo}, usageT0)
	mustUpsertActivity(t, st, usage.Activity{Day: usageDay.AddDate(0, 0, -2), Info: usageInfo}, usageT0)
	for _, day := range []time.Time{usageDay.AddDate(0, 0, -1), usageDay.AddDate(0, 0, -3)} {
		if err := st.AddAppDownload(ctx, day, "1.11.0", 41, "app"); err != nil {
			t.Fatalf("AddAppDownload: %v", err)
		}
	}
	s := mustSessionStream(t, st, "s-first111", false)
	mustSaveSession(t, st, closedSession(sessionRow(s, usageT0), usageT0.Add(time.Minute), "device_stop"))
	mustSaveSession(t, st, closedSession(sessionRow(s, usageT0.Add(-time.Hour)), usageT0.Add(-time.Hour+time.Minute), "no_signal"))

	first, err = st.UsageFirstData(ctx)
	if err != nil {
		t.Fatalf("UsageFirstData: %v", err)
	}
	check := func(name string, got *time.Time, want time.Time) {
		t.Helper()
		if got == nil || !got.Equal(want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	check("ActivityDay", first.ActivityDay, usageDay.AddDate(0, 0, -2))
	check("DownloadDay", first.DownloadDay, usageDay.AddDate(0, 0, -3))
	check("SessionStart", first.SessionStart, usageT0.Add(-time.Hour))
}
