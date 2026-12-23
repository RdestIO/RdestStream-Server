package usage

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"
)

const (
	aggInstallA = "aaaaaaaa-0000-4000-8000-00000000000a"
	aggInstallB = "bbbbbbbb-0000-4000-8000-00000000000b"
	aggInstallC = "cccccccc-0000-4000-8000-00000000000c"
	aggInstallD = "dddddddd-0000-4000-8000-00000000000d"
	aggTeam1    = "11111111-0000-4000-8000-000000000001"
	aggTeam2    = "22222222-0000-4000-8000-000000000002"
	aggStreamX  = "eeeeeeee-0000-4000-8000-00000000000e"
	aggStreamY  = "ffffffff-0000-4000-8000-00000000000f"
	aggStreamZ  = "99999999-0000-4000-8000-000000000009"
)

// aggDay parses YYYY-MM-DD as a DayOf value.
func aggDay(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse(time.DateOnly, s)
	if err != nil {
		t.Fatalf("time.Parse(%q): %v", s, err)
	}
	return d
}

func aggTimePtr(v time.Time) *time.Time { return &v }

func aggBool(b bool) *bool { return &b }

// aggInput returns an input for Now 2026-12-08T12:00:00Z in Warsaw, which
// gives the 7-day period 2026-12-02 … 2026-12-08.
func aggInput(t *testing.T, days int) StatsInput {
	t.Helper()
	return StatsInput{Now: mustTime(t, "2026-12-08T12:00:00Z"), Loc: warsaw(t), Days: days}
}

// aggShapeInput is the TestAggregateShape data set; rows are deliberately
// not in day or start order.
func aggShapeInput(t *testing.T) StatsInput {
	t.Helper()
	in := aggInput(t, 7)
	in.Activity = []ActivityRow{
		{Day: aggDay(t, "2026-12-08"), InstallID: aggInstallA, AppVersion: "1.11.0", AppVersionCode: 41,
			AndroidSDK: 30, AndroidRelease: "11", DeviceModel: "Cat S62 Pro", Paired: true, TeamID: aggTeam1},
		{Day: aggDay(t, "2026-12-03"), InstallID: aggInstallA, AppVersion: "1.10.0", AppVersionCode: 40,
			AndroidSDK: 30, AndroidRelease: "11", DeviceModel: "Cat S62 Pro"},
		{Day: aggDay(t, "2026-12-08"), InstallID: aggInstallB, AppVersion: "1.11.0", AppVersionCode: 41,
			AndroidSDK: 34, AndroidRelease: "14", DeviceModel: "Pixel 8", Paired: true, TeamID: aggTeam2},
		{Day: aggDay(t, "2026-11-20"), InstallID: aggInstallC, AppVersion: "1.9.0", AppVersionCode: 39,
			AndroidSDK: 29, AndroidRelease: "10", DeviceModel: "Moto G8", Paired: true, TeamID: aggTeam1},
		{Day: aggDay(t, "2026-12-05"), InstallID: aggInstallD},
	}
	in.Sessions = []Session{
		// S1: last_alive_at lags ended_at, so a closed session must be timed by EndedAt.
		{ID: "s1", StreamID: aggStreamX, TeamID: aggTeam1, Kind: "device", Protocol: "rtsp",
			StartedAt: mustTime(t, "2026-12-08T08:00:00Z"), LastAliveAt: mustTime(t, "2026-12-08T08:59:45Z"),
			EndedAt: mustTime(t, "2026-12-08T09:00:00Z"), EndReason: "device_stop",
			InstallID: aggInstallA, AppVersion: "1.11.0", AppVersionCode: 41, Source: "screen", LocalRecording: aggBool(true)},
		{ID: "s3", StreamID: aggStreamY, TeamID: aggTeam2, Kind: "external", Protocol: "srt",
			StartedAt: mustTime(t, "2026-12-08T10:00:00Z"), LastAliveAt: mustTime(t, "2026-12-08T10:20:00Z")},
		{ID: "s2", StreamID: aggStreamX, TeamID: aggTeam1, Kind: "device", Protocol: "webrtc",
			StartedAt: mustTime(t, "2026-12-07T22:30:00Z"), LastAliveAt: mustTime(t, "2026-12-07T22:40:00Z"),
			EndedAt: mustTime(t, "2026-12-07T22:40:00Z"), EndReason: "no_signal",
			InstallID: aggInstallA, AppVersion: "1.11.0", AppVersionCode: 41, Source: "usb_grabber", LocalRecording: aggBool(false)},
		// S4: 23:30 on 2026-12-01 in Warsaw, the day before the period.
		{ID: "s4", StreamID: aggStreamZ, TeamID: aggTeam2, Kind: "device", Protocol: "rtsp",
			StartedAt: mustTime(t, "2026-12-01T22:30:00Z"), LastAliveAt: mustTime(t, "2026-12-01T22:45:00Z"),
			EndedAt: mustTime(t, "2026-12-01T22:45:00Z"), EndReason: "no_signal",
			InstallID: aggInstallB, AppVersion: "1.11.0", AppVersionCode: 41, Source: "screen", LocalRecording: aggBool(true)},
		// S5: 00:30 on 2026-12-02 in Warsaw, the period's first day.
		{ID: "s5", StreamID: aggStreamZ, TeamID: aggTeam2, Kind: "device", Protocol: "rtsp",
			StartedAt: mustTime(t, "2026-12-01T23:30:00Z"), LastAliveAt: mustTime(t, "2026-12-02T00:00:00Z"),
			EndedAt: mustTime(t, "2026-12-02T00:00:00Z"), EndReason: "unpaired",
			InstallID: aggInstallB, AppVersion: "1.11.0", AppVersionCode: 41},
	}
	in.Downloads = []DownloadRow{
		{Day: aggDay(t, "2026-12-08"), AppVersion: "1.11.0", AppVersionCode: 41, Client: "app", Count: 3},
		{Day: aggDay(t, "2026-12-04"), AppVersion: "1.10.0", AppVersionCode: 40, Client: "other", Count: 1},
		{Day: aggDay(t, "2026-12-08"), AppVersion: "1.11.0", AppVersionCode: 41, Client: "other", Count: 2},
		{Day: aggDay(t, "2026-11-30"), AppVersion: "1.10.0", AppVersionCode: 40, Client: "app", Count: 4},
	}
	in.First = FirstData{
		ActivityDay:  aggTimePtr(aggDay(t, "2026-11-20")),
		DownloadDay:  aggTimePtr(aggDay(t, "2026-11-30")),
		SessionStart: aggTimePtr(mustTime(t, "2026-12-01T22:30:00Z")),
	}
	return in
}

// aggJSON marshals v and decodes it into generic JSON values.
func aggJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("json.Unmarshal(%s): %v", b, err)
	}
	return out
}

// aggCheckJSON compares the JSON of got with the JSON document want.
func aggCheckJSON(t *testing.T, name string, got any, want string) {
	t.Helper()
	var w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: bad expectation %s: %v", name, want, err)
	}
	if g := aggJSON(t, got); !reflect.DeepEqual(g, w) {
		gb, _ := json.Marshal(g)
		wb, _ := json.Marshal(w)
		t.Errorf("%s\n got %s\nwant %s", name, gb, wb)
	}
}

func TestAggregateShape(t *testing.T) {
	got := Aggregate(aggShapeInput(t))

	if got.Days != 7 || got.Since != "2026-12-02" {
		t.Errorf("days, since = %d, %q, want 7, 2026-12-02", got.Days, got.Since)
	}
	aggCheckJSON(t, "collecting_since", got.CollectingSince, `"2026-11-20"`)
	aggCheckJSON(t, "totals", got.Totals, `{"active_installs": 3, "paired_installs": 2, "streaming_installs": 2,
		"active_teams": 2, "active_streams": 3, "sessions": 4, "stream_seconds": 7200, "median_session_seconds": 1800}`)
	aggCheckJSON(t, "per_day", got.PerDay, `[
		{"day": "2026-12-02", "active_installs": 0, "sessions": 1, "stream_seconds": 1800},
		{"day": "2026-12-03", "active_installs": 1, "sessions": 0, "stream_seconds": 0},
		{"day": "2026-12-04", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
		{"day": "2026-12-05", "active_installs": 1, "sessions": 0, "stream_seconds": 0},
		{"day": "2026-12-06", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
		{"day": "2026-12-07", "active_installs": 0, "sessions": 1, "stream_seconds": 600},
		{"day": "2026-12-08", "active_installs": 2, "sessions": 2, "stream_seconds": 4800}]`)
	aggCheckJSON(t, "versions", got.Versions, `[
		{"app_version": "1.11.0", "app_version_code": 41, "installs": 2},
		{"app_version": null, "app_version_code": null, "installs": 1}]`)
	aggCheckJSON(t, "versions_per_day", got.VersionsPerDay, `[
		{"day": "2026-12-03", "app_version": "1.10.0", "installs": 1},
		{"day": "2026-12-05", "app_version": null, "installs": 1},
		{"day": "2026-12-08", "app_version": "1.11.0", "installs": 2}]`)
	aggCheckJSON(t, "android", got.Android, `[
		{"sdk": 34, "release": "14", "installs": 1},
		{"sdk": 30, "release": "11", "installs": 1},
		{"sdk": null, "release": null, "installs": 1}]`)
	aggCheckJSON(t, "models", got.Models, `[
		{"model": "Cat S62 Pro", "installs": 1}, {"model": "Pixel 8", "installs": 1}, {"model": null, "installs": 1}]`)
	aggCheckJSON(t, "downloads", got.Downloads, `[
		{"app_version": "1.11.0", "app_version_code": 41, "app": 3, "other": 2},
		{"app_version": "1.10.0", "app_version_code": 40, "app": 0, "other": 1}]`)
	aggCheckJSON(t, "protocols", got.Protocols, `[
		{"protocol": "rtsp", "sessions": 2}, {"protocol": "srt", "sessions": 1}, {"protocol": "webrtc", "sessions": 1}]`)
	aggCheckJSON(t, "stream_kinds", got.StreamKinds, `[{"kind": "device", "sessions": 3}, {"kind": "external", "sessions": 1}]`)
	aggCheckJSON(t, "sources", got.Sources, `[
		{"source": null, "sessions": 2}, {"source": "screen", "sessions": 1}, {"source": "usb_grabber", "sessions": 1}]`)
	aggCheckJSON(t, "local_recording", got.LocalRecording, `{"yes": 1, "no": 1, "unknown": 2}`)
	aggCheckJSON(t, "end_reasons", got.EndReasons, `[
		{"reason": "device_stop", "sessions": 1}, {"reason": "no_signal", "sessions": 1},
		{"reason": "open", "sessions": 1}, {"reason": "unpaired", "sessions": 1}]`)
	aggCheckJSON(t, "frequency", got.Frequency, `[
		{"bucket": "1", "installs": 1}, {"bucket": "2-5", "installs": 1},
		{"bucket": "6-20", "installs": 0}, {"bucket": "21+", "installs": 0}]`)
}

// Rows dated after the period's last day (a read that ran past midnight after
// the handler took its now) count nowhere: not in totals, versions, the
// installation's last day, versions_per_day or downloads.
func TestAggregateIgnoresDaysAfterPeriod(t *testing.T) {
	want := aggJSON(t, Aggregate(aggShapeInput(t)))

	in := aggShapeInput(t)
	next := aggDay(t, "2026-12-09")
	const installE = "eeeeeeee-0000-4000-8000-00000000000e"
	in.Activity = append(in.Activity,
		ActivityRow{Day: next, InstallID: aggInstallA, AppVersion: "1.12.0", AppVersionCode: 42,
			AndroidSDK: 35, AndroidRelease: "15", DeviceModel: "Cat S75", Paired: true, TeamID: aggTeam2},
		ActivityRow{Day: next, InstallID: installE, AppVersion: "1.12.0", AppVersionCode: 42, Paired: true, TeamID: aggTeam2})
	// 00:30 on 2026-12-09 in Warsaw.
	in.Sessions = append(in.Sessions, Session{ID: "s6", StreamID: "stream-new", TeamID: "team-new", Kind: "device",
		Protocol: "rtmp", StartedAt: mustTime(t, "2026-12-08T23:30:00Z"), LastAliveAt: mustTime(t, "2026-12-09T00:30:00Z"),
		EndedAt: mustTime(t, "2026-12-09T00:30:00Z"), EndReason: "panel_stop", InstallID: installE, Source: "screen"})
	in.Downloads = append(in.Downloads, DownloadRow{Day: next, AppVersion: "1.12.0", AppVersionCode: 42, Client: "app", Count: 5})

	if got := aggJSON(t, Aggregate(in)); !reflect.DeepEqual(got, want) {
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		t.Errorf("with rows of 2026-12-09\n got %s\nwant %s", gb, wb)
	}
}

// A 7-day period across the end of summer time (2026-10-25 03:00 CEST →
// 02:00 CET): the first day starts at 00:00 CEST, the last ones are cut at
// CET midnights, and a session over the change lasts its real time.
func TestAggregateAcrossDST(t *testing.T) {
	in := StatsInput{Now: mustTime(t, "2026-10-27T12:00:00Z"), Loc: warsaw(t), Days: 7}
	session := func(id, start, end string) Session {
		return Session{ID: id, Kind: "external", Protocol: "srt", StartedAt: mustTime(t, start),
			LastAliveAt: mustTime(t, end), EndedAt: mustTime(t, end), EndReason: "no_signal"}
	}
	in.Sessions = []Session{
		session("before", "2026-10-20T21:30:00Z", "2026-10-20T21:40:00Z"),  // 20.10 23:30 CEST
		session("first", "2026-10-20T22:30:00Z", "2026-10-20T22:40:00Z"),   // 21.10 00:30 CEST
		session("change", "2026-10-25T00:30:00Z", "2026-10-25T01:30:00Z"),  // 02:30 CEST → 02:30 CET
		session("late", "2026-10-26T22:30:00Z", "2026-10-26T22:35:00Z"),    // 26.10 23:30 CET
		session("lastday", "2026-10-26T23:30:00Z", "2026-10-26T23:31:00Z"), // 27.10 00:30 CET
	}
	in.Activity = []ActivityRow{
		{Day: aggDay(t, "2026-10-20"), InstallID: aggInstallA},
		{Day: aggDay(t, "2026-10-21"), InstallID: aggInstallB},
	}
	in.Downloads = []DownloadRow{
		{Day: aggDay(t, "2026-10-20"), AppVersion: "1.10.0", AppVersionCode: 40, Client: "app", Count: 4},
		{Day: aggDay(t, "2026-10-21"), AppVersion: "1.11.0", AppVersionCode: 41, Client: "app", Count: 1},
	}

	got := Aggregate(in)
	if got.Since != "2026-10-21" {
		t.Errorf("since = %q, want 2026-10-21", got.Since)
	}
	aggCheckJSON(t, "per_day", got.PerDay, `[
		{"day": "2026-10-21", "active_installs": 1, "sessions": 1, "stream_seconds": 600},
		{"day": "2026-10-22", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
		{"day": "2026-10-23", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
		{"day": "2026-10-24", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
		{"day": "2026-10-25", "active_installs": 0, "sessions": 1, "stream_seconds": 3600},
		{"day": "2026-10-26", "active_installs": 0, "sessions": 1, "stream_seconds": 300},
		{"day": "2026-10-27", "active_installs": 0, "sessions": 1, "stream_seconds": 60}]`)
	if got.Totals.Sessions != 4 || got.Totals.StreamSeconds != 4560 || got.Totals.ActiveInstalls != 1 {
		t.Errorf("sessions, stream_seconds, active_installs = %d, %d, %d; want 4, 4560, 1",
			got.Totals.Sessions, got.Totals.StreamSeconds, got.Totals.ActiveInstalls)
	}
	aggCheckJSON(t, "downloads", got.Downloads, `[{"app_version": "1.11.0", "app_version_code": 41, "app": 1, "other": 0}]`)
}

func TestAggregateEmpty(t *testing.T) {
	got := Aggregate(aggInput(t, 7))

	b, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	for _, k := range []string{"versions", "versions_per_day", "android", "models", "downloads",
		"protocols", "stream_kinds", "sources", "end_reasons"} {
		if string(raw[k]) != "[]" {
			t.Errorf("%s = %s, want []", k, raw[k])
		}
	}
	aggCheckJSON(t, "empty", got, `{
		"days": 7, "since": "2026-12-02", "collecting_since": null,
		"totals": {"active_installs": 0, "paired_installs": 0, "streaming_installs": 0, "active_teams": 0,
			"active_streams": 0, "sessions": 0, "stream_seconds": 0, "median_session_seconds": null},
		"per_day": [
			{"day": "2026-12-02", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
			{"day": "2026-12-03", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
			{"day": "2026-12-04", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
			{"day": "2026-12-05", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
			{"day": "2026-12-06", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
			{"day": "2026-12-07", "active_installs": 0, "sessions": 0, "stream_seconds": 0},
			{"day": "2026-12-08", "active_installs": 0, "sessions": 0, "stream_seconds": 0}],
		"versions": [], "versions_per_day": [], "android": [], "models": [], "downloads": [],
		"protocols": [], "stream_kinds": [], "sources": [],
		"local_recording": {"yes": 0, "no": 0, "unknown": 0},
		"end_reasons": [],
		"frequency": [{"bucket": "1", "installs": 0}, {"bucket": "2-5", "installs": 0},
			{"bucket": "6-20", "installs": 0}, {"bucket": "21+", "installs": 0}]}`)
}

// aggModelRows returns n installations active on 2026-12-08 with model.
func aggModelRows(t *testing.T, model string, n int) []ActivityRow {
	t.Helper()
	rows := make([]ActivityRow, n)
	for i := range rows {
		rows[i] = ActivityRow{Day: aggDay(t, "2026-12-08"), InstallID: fmt.Sprintf("%s/%d", model, i), DeviceModel: model}
	}
	return rows
}

func TestAggregateModelsTop15(t *testing.T) {
	in := aggInput(t, 7)
	want := "["
	for k := 1; k <= 17; k++ {
		model := fmt.Sprintf("Phone %02d", k)
		in.Activity = append(in.Activity, aggModelRows(t, model, 18-k)...)
		if k <= 15 {
			want += fmt.Sprintf(`{"model": %q, "installs": %d},`, model, 18-k)
		}
	}
	want += `{"model": "other", "installs": 3}]`
	aggCheckJSON(t, "models", Aggregate(in).Models, want)

	// An unknown model ranks like any other and falls into "other" below the 15th.
	in = aggInput(t, 7)
	in.Activity = aggModelRows(t, "", 1)
	want = "["
	for k := 1; k <= 15; k++ {
		model := fmt.Sprintf("Phone %02d", k)
		in.Activity = append(in.Activity, aggModelRows(t, model, 2)...)
		want += fmt.Sprintf(`{"model": %q, "installs": 2},`, model)
	}
	want += `{"model": "other", "installs": 1}]`
	aggCheckJSON(t, "models with unknown", Aggregate(in).Models, want)
}

// Equal counts are ordered ignoring letter case, names equal but for case by
// byte order, so a lower-case manufacturer is not the first to fall into
// "other".
func TestAggregateTiesIgnoreCase(t *testing.T) {
	in := aggInput(t, 7)
	for _, m := range []string{"Xiaomi Redmi Note 10", "samsung Galaxy A52", "Motorola Edge",
		"motorola moto g84 5G", "Samsung Galaxy A52", "Google Pixel 8"} {
		in.Activity = append(in.Activity, aggModelRows(t, m, 1)...)
	}
	aggCheckJSON(t, "models", Aggregate(in).Models, `[
		{"model": "Google Pixel 8", "installs": 1},
		{"model": "Motorola Edge", "installs": 1},
		{"model": "motorola moto g84 5G", "installs": 1},
		{"model": "Samsung Galaxy A52", "installs": 1},
		{"model": "samsung Galaxy A52", "installs": 1},
		{"model": "Xiaomi Redmi Note 10", "installs": 1}]`)

	in = aggInput(t, 7)
	in.Activity = aggModelRows(t, "motorola moto g84 5G", 1)
	want := `[{"model": "motorola moto g84 5G", "installs": 1},`
	for k := 1; k <= 15; k++ {
		model := fmt.Sprintf("Phone %02d", k)
		in.Activity = append(in.Activity, aggModelRows(t, model, 1)...)
		if k <= 14 {
			want += fmt.Sprintf(`{"model": %q, "installs": 1},`, model)
		}
	}
	want += `{"model": "other", "installs": 1}]`
	aggCheckJSON(t, "models past the 15th", Aggregate(in).Models, want)
}

func TestAggregateFrequencyBuckets(t *testing.T) {
	in := aggInput(t, 7)
	start := mustTime(t, "2026-12-08T08:00:00Z")
	for i, n := range []int{1, 2, 5, 6, 20, 21} {
		for j := range n {
			at := start.Add(time.Duration(j) * time.Minute)
			in.Sessions = append(in.Sessions, Session{ID: fmt.Sprintf("s%d-%d", i, j), Kind: "device", Protocol: "rtsp",
				StartedAt: at, LastAliveAt: at, EndedAt: at, EndReason: "device_stop", InstallID: fmt.Sprintf("install-%d", i)})
		}
	}
	// Sessions without an installation do not count.
	in.Sessions = append(in.Sessions, Session{ID: "ext", Kind: "external", Protocol: "srt", StartedAt: start, LastAliveAt: start})

	got := Aggregate(in)
	aggCheckJSON(t, "frequency", got.Frequency, `[
		{"bucket": "1", "installs": 1}, {"bucket": "2-5", "installs": 2},
		{"bucket": "6-20", "installs": 2}, {"bucket": "21+", "installs": 1}]`)
	if got.Totals.StreamingInstalls != 6 || got.Totals.Sessions != 56 {
		t.Errorf("streaming_installs, sessions = %d, %d, want 6, 56", got.Totals.StreamingInstalls, got.Totals.Sessions)
	}
}

func TestAggregateMedianEven(t *testing.T) {
	in := aggInput(t, 7)
	start := mustTime(t, "2026-12-08T08:00:00Z")
	in.Sessions = []Session{
		{ID: "a", Kind: "device", Protocol: "rtsp", StartedAt: start, LastAliveAt: start.Add(60 * time.Second),
			EndedAt: start.Add(60 * time.Second), EndReason: "device_stop"},
		{ID: "b", Kind: "device", Protocol: "rtsp", StartedAt: start, LastAliveAt: start.Add(121 * time.Second),
			EndedAt: start.Add(121 * time.Second), EndReason: "no_signal"},
		// Open sessions are left out of the median.
		{ID: "c", Kind: "device", Protocol: "rtsp", StartedAt: start, LastAliveAt: start.Add(time.Hour)},
	}
	aggCheckJSON(t, "median_session_seconds", Aggregate(in).Totals.MedianSessionSeconds, `91`)
}

// TestAggregateSessionEdges: negative durations count as 0, the median of
// an odd count is the middle duration rounded, stream_seconds truncates the
// sum, sessions of deleted streams or without a team are not counted as
// active streams or teams, and local_recording keeps yes and no apart.
func TestAggregateSessionEdges(t *testing.T) {
	in := aggInput(t, 7)
	start := mustTime(t, "2026-12-08T08:00:00Z")
	ms := func(n int) time.Time { return start.Add(time.Duration(n) * time.Millisecond) }
	in.Sessions = []Session{
		{ID: "a", StreamID: aggStreamX, TeamID: aggTeam1, Kind: "device", Protocol: "rtsp",
			StartedAt: start, LastAliveAt: ms(10600), EndedAt: ms(10600), EndReason: "device_stop", LocalRecording: aggBool(true)},
		{ID: "b", StreamID: "", TeamID: aggTeam1, Kind: "device", Protocol: "rtsp",
			StartedAt: start, LastAliveAt: ms(20900), EndedAt: ms(20900), EndReason: "stream_deleted", LocalRecording: aggBool(true)},
		{ID: "c", StreamID: aggStreamY, TeamID: "", Kind: "external", Protocol: "rtmp",
			StartedAt: start, LastAliveAt: ms(-5000), EndedAt: ms(-5000), EndReason: "no_signal", LocalRecording: aggBool(false)},
		{ID: "d", StreamID: aggStreamY, TeamID: "", Kind: "external", Protocol: "rtmp",
			StartedAt: start, LastAliveAt: ms(-1000)},
	}
	in.First = FirstData{SessionStart: aggTimePtr(mustTime(t, "2026-12-01T23:30:00Z"))}

	got := Aggregate(in)
	aggCheckJSON(t, "totals", got.Totals, `{"active_installs": 0, "paired_installs": 0, "streaming_installs": 0,
		"active_teams": 1, "active_streams": 2, "sessions": 4, "stream_seconds": 31, "median_session_seconds": 11}`)
	if d := got.PerDay[6]; d.Day != "2026-12-08" || d.Sessions != 4 || d.StreamSeconds != 31 {
		t.Errorf("per_day[6] = %+v, want 2026-12-08 with 4 sessions, 31 s", d)
	}
	aggCheckJSON(t, "local_recording", got.LocalRecording, `{"yes": 2, "no": 1, "unknown": 1}`)
	aggCheckJSON(t, "collecting_since", got.CollectingSince, `"2026-12-02"`)
}

// TestAggregatePairedAnyDay: an installation paired on any day of the
// period counts as paired, and its last day gives its version.
func TestAggregatePairedAnyDay(t *testing.T) {
	in := aggInput(t, 7)
	in.Activity = []ActivityRow{
		{Day: aggDay(t, "2026-12-04"), InstallID: aggInstallA, AppVersion: "1.10.0", AppVersionCode: 40, Paired: true, TeamID: aggTeam1},
		{Day: aggDay(t, "2026-12-06"), InstallID: aggInstallA, AppVersion: "1.11.0", AppVersionCode: 41},
		{Day: aggDay(t, "2026-12-06"), InstallID: aggInstallB, AppVersion: "1.11.0", AppVersionCode: 41},
	}
	got := Aggregate(in)
	if got.Totals.ActiveInstalls != 2 || got.Totals.PairedInstalls != 1 {
		t.Errorf("active_installs, paired_installs = %d, %d, want 2, 1", got.Totals.ActiveInstalls, got.Totals.PairedInstalls)
	}
	aggCheckJSON(t, "versions", got.Versions, `[{"app_version": "1.11.0", "app_version_code": 41, "installs": 2}]`)
}

// TestAggregateOrdering: count first; then versions by code and Android by
// SDK descending, other keys ascending, null last among equal counts;
// downloads by app+other.
func TestAggregateOrdering(t *testing.T) {
	in := aggInput(t, 7)
	day := aggDay(t, "2026-12-08")
	row := func(id, version string, code, sdk int, release string) ActivityRow {
		return ActivityRow{Day: day, InstallID: id, AppVersion: version, AppVersionCode: code,
			AndroidSDK: sdk, AndroidRelease: release}
	}
	in.Activity = []ActivityRow{
		row("i1", "", 0, 0, ""),
		row("i2", "1.9.0", 39, 30, "11"),
		row("i3", "1.10.0", 40, 30, ""),
		row("i4", "1.2.3", 0, 30, "11"),
		row("i5", "1.11.0", 41, 34, "14"),
		row("i6", "1.11.0", 41, 34, "14"),
		row("i7", "", 41, 0, "14"),
	}
	in.Downloads = []DownloadRow{
		{Day: day, AppVersion: "1.11.0", AppVersionCode: 41, Client: "app", Count: 2},
		{Day: day, AppVersion: "", AppVersionCode: 0, Client: "other", Count: 2},
		{Day: day, AppVersion: "1.10.0", AppVersionCode: 40, Client: "app", Count: 1},
		{Day: day, AppVersion: "1.10.0", AppVersionCode: 40, Client: "other", Count: 3},
	}
	got := Aggregate(in)
	aggCheckJSON(t, "versions", got.Versions, `[
		{"app_version": "1.11.0", "app_version_code": 41, "installs": 2},
		{"app_version": null, "app_version_code": 41, "installs": 1},
		{"app_version": "1.10.0", "app_version_code": 40, "installs": 1},
		{"app_version": "1.9.0", "app_version_code": 39, "installs": 1},
		{"app_version": "1.2.3", "app_version_code": null, "installs": 1},
		{"app_version": null, "app_version_code": null, "installs": 1}]`)
	aggCheckJSON(t, "versions_per_day", got.VersionsPerDay, `[
		{"day": "2026-12-08", "app_version": "1.11.0", "installs": 2},
		{"day": "2026-12-08", "app_version": null, "installs": 2},
		{"day": "2026-12-08", "app_version": "1.10.0", "installs": 1},
		{"day": "2026-12-08", "app_version": "1.2.3", "installs": 1},
		{"day": "2026-12-08", "app_version": "1.9.0", "installs": 1}]`)
	aggCheckJSON(t, "android", got.Android, `[
		{"sdk": 34, "release": "14", "installs": 2},
		{"sdk": 30, "release": "11", "installs": 2},
		{"sdk": 30, "release": null, "installs": 1},
		{"sdk": null, "release": "14", "installs": 1},
		{"sdk": null, "release": null, "installs": 1}]`)
	aggCheckJSON(t, "downloads", got.Downloads, `[
		{"app_version": "1.10.0", "app_version_code": 40, "app": 1, "other": 3},
		{"app_version": "1.11.0", "app_version_code": 41, "app": 2, "other": 0},
		{"app_version": null, "app_version_code": null, "app": 0, "other": 2}]`)
}

func TestAggregateJSONFieldNames(t *testing.T) {
	doc, ok := aggJSON(t, Aggregate(aggShapeInput(t))).(map[string]any)
	if !ok {
		t.Fatal("response is not a JSON object")
	}
	keys := func(name string, v any) []string {
		t.Helper()
		obj, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%s is not a JSON object: %v", name, v)
		}
		var out []string
		for k := range obj {
			out = append(out, k)
		}
		slices.Sort(out)
		return out
	}
	check := func(name string, v any, want ...string) {
		t.Helper()
		slices.Sort(want)
		if got := keys(name, v); !slices.Equal(got, want) {
			t.Errorf("%s keys = %v, want %v", name, got, want)
		}
	}
	first := func(name string) any {
		t.Helper()
		list, ok := doc[name].([]any)
		if !ok || len(list) == 0 {
			t.Fatalf("%s = %v, want a non-empty list", name, doc[name])
		}
		return list[0]
	}

	check("response", doc, "days", "since", "collecting_since", "totals", "per_day", "versions", "versions_per_day",
		"android", "models", "downloads", "protocols", "stream_kinds", "sources", "local_recording", "end_reasons", "frequency")
	check("totals", doc["totals"], "active_installs", "paired_installs", "streaming_installs", "active_teams",
		"active_streams", "sessions", "stream_seconds", "median_session_seconds")
	check("per_day", first("per_day"), "day", "active_installs", "sessions", "stream_seconds")
	check("versions", first("versions"), "app_version", "app_version_code", "installs")
	check("versions_per_day", first("versions_per_day"), "day", "app_version", "installs")
	check("android", first("android"), "sdk", "release", "installs")
	check("models", first("models"), "model", "installs")
	check("downloads", first("downloads"), "app_version", "app_version_code", "app", "other")
	check("protocols", first("protocols"), "protocol", "sessions")
	check("stream_kinds", first("stream_kinds"), "kind", "sessions")
	check("sources", first("sources"), "source", "sessions")
	check("local_recording", doc["local_recording"], "yes", "no", "unknown")
	check("end_reasons", first("end_reasons"), "reason", "sessions")
	check("frequency", first("frequency"), "bucket", "installs")
}
