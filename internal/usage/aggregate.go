package usage

import (
	"cmp"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// FirstData is the earliest row of each statistics table; nil = empty table.
type FirstData struct {
	ActivityDay, DownloadDay *time.Time // DayOf values
	SessionStart             *time.Time
}

// StatsInput is what Aggregate counts. Activity holds at most one row per day
// and installation (the table's key). Rows before the period are ignored.
type StatsInput struct {
	Now       time.Time
	Loc       *time.Location // STATS_TZ
	Days      int
	Activity  []ActivityRow
	Sessions  []Session
	Downloads []DownloadRow
	First     FirstData
}

// AppStats is the GET /admin/app-stats response. Lists are never nil.
type AppStats struct {
	Days            int                    `json:"days"`
	Since           string                 `json:"since"`
	CollectingSince *string                `json:"collecting_since"` // nil = no statistics rows yet
	Totals          StatsTotals            `json:"totals"`
	PerDay          []DayStats             `json:"per_day"`
	Versions        []VersionInstalls      `json:"versions"`
	VersionsPerDay  []DayVersionInstalls   `json:"versions_per_day"`
	Android         []AndroidInstalls      `json:"android"`
	Models          []ModelInstalls        `json:"models"`
	Downloads       []VersionDownloads     `json:"downloads"`
	Protocols       []ProtocolSessions     `json:"protocols"`
	StreamKinds     []KindSessions         `json:"stream_kinds"`
	Sources         []SourceSessions       `json:"sources"`
	LocalRecording  LocalRecordingSessions `json:"local_recording"`
	EndReasons      []ReasonSessions       `json:"end_reasons"`
	Frequency       []FrequencyBucket      `json:"frequency"`
}

// StatsTotals sums the period.
type StatsTotals struct {
	ActiveInstalls       int    `json:"active_installs"`
	PairedInstalls       int    `json:"paired_installs"`
	StreamingInstalls    int    `json:"streaming_installs"`
	ActiveTeams          int    `json:"active_teams"`
	ActiveStreams        int    `json:"active_streams"`
	Sessions             int    `json:"sessions"`
	StreamSeconds        int64  `json:"stream_seconds"`
	MedianSessionSeconds *int64 `json:"median_session_seconds"` // nil = no closed session
}

// DayStats is one calendar day of the period.
type DayStats struct {
	Day            string `json:"day"`
	ActiveInstalls int    `json:"active_installs"`
	Sessions       int    `json:"sessions"`
	StreamSeconds  int64  `json:"stream_seconds"`
}

// VersionInstalls counts installations by the version of their last active day.
type VersionInstalls struct {
	AppVersion     *string `json:"app_version"`
	AppVersionCode *int    `json:"app_version_code"`
	Installs       int     `json:"installs"`
}

// DayVersionInstalls counts the installations active on a day by version.
type DayVersionInstalls struct {
	Day        string  `json:"day"`
	AppVersion *string `json:"app_version"`
	Installs   int     `json:"installs"`
}

// AndroidInstalls counts installations by the Android of their last active day.
type AndroidInstalls struct {
	SDK      *int    `json:"sdk"`
	Release  *string `json:"release"`
	Installs int     `json:"installs"`
}

// ModelInstalls counts installations by the phone model of their last active day.
type ModelInstalls struct {
	Model    *string `json:"model"`
	Installs int     `json:"installs"`
}

// VersionDownloads counts started APK downloads by version and client.
type VersionDownloads struct {
	AppVersion     *string `json:"app_version"`
	AppVersionCode *int    `json:"app_version_code"`
	App            int64   `json:"app"`
	Other          int64   `json:"other"`
}

// ProtocolSessions counts sessions by protocol.
type ProtocolSessions struct {
	Protocol string `json:"protocol"`
	Sessions int    `json:"sessions"`
}

// KindSessions counts sessions by stream kind.
type KindSessions struct {
	Kind     string `json:"kind"`
	Sessions int    `json:"sessions"`
}

// SourceSessions counts sessions by reported image source.
type SourceSessions struct {
	Source   *string `json:"source"`
	Sessions int     `json:"sessions"`
}

// LocalRecordingSessions counts sessions by whether the phone recorded locally.
type LocalRecordingSessions struct {
	Yes     int `json:"yes"`
	No      int `json:"no"`
	Unknown int `json:"unknown"`
}

// ReasonSessions counts sessions by end reason; open sessions as "open".
type ReasonSessions struct {
	Reason   string `json:"reason"`
	Sessions int    `json:"sessions"`
}

// FrequencyBucket counts installations by their number of sessions.
type FrequencyBucket struct {
	Bucket   string `json:"bucket"`
	Installs int    `json:"installs"`
}

const (
	// topModels is how many models the response names; the rest are summed
	// as otherModels.
	topModels   = 15
	otherModels = "other"
	// openReason is the end_reasons entry of sessions still running.
	openReason = "open"
)

type versionKey struct {
	version string
	code    int
}

type androidKey struct {
	sdk     int
	release string
}

type dayVersionKey struct {
	day     string // FormatDay
	version string
}

// Aggregate counts the in.Days calendar days in in.Loc that end with the day
// of in.Now. Activity and downloads belong to the period by their day,
// sessions by the day they started in in.Loc. A session lasts until EndedAt,
// or LastAliveAt while open, and never less than zero. Installation versions,
// Android and models come from each installation's last active day in the
// period. Lists are ordered by count descending, then by key: version code
// and SDK descending, other keys ascending ignoring letter case, null last;
// frequency buckets in their fixed order, versions per day by day first.
func Aggregate(in StatsInput) AppStats {
	firstDay, _ := PeriodStart(in.Now, in.Loc, in.Days)
	out := AppStats{
		Days:            in.Days,
		Since:           FormatDay(firstDay),
		CollectingSince: collectingSince(in.First, in.Loc),
		PerDay:          make([]DayStats, in.Days),
	}
	dayIndex := make(map[string]int, in.Days) // FormatDay -> PerDay index
	for i, d := range PeriodDays(firstDay, in.Days) {
		out.PerDay[i].Day = FormatDay(d)
		dayIndex[out.PerDay[i].Day] = i
	}
	addActivity(&out, in.Activity, dayIndex)
	addDownloads(&out, in.Downloads, dayIndex)
	addSessions(&out, in.Sessions, in.Loc, dayIndex)
	return out
}

// addActivity fills the installation counts from the activity rows of the
// period's days (dayIndex).
func addActivity(out *AppStats, rows []ActivityRow, dayIndex map[string]int) {
	last := map[string]ActivityRow{} // by install id
	paired := map[string]bool{}
	dayVersions := map[dayVersionKey]int{}
	for _, r := range rows {
		day := FormatDay(r.Day)
		i, ok := dayIndex[day]
		if !ok {
			continue
		}
		out.PerDay[i].ActiveInstalls++
		dayVersions[dayVersionKey{day, r.AppVersion}]++
		if r.Paired {
			paired[r.InstallID] = true
		}
		if prev, ok := last[r.InstallID]; !ok || r.Day.After(prev.Day) {
			last[r.InstallID] = r
		}
	}
	out.Totals.ActiveInstalls = len(last)
	out.Totals.PairedInstalls = len(paired)

	versions := map[versionKey]int{}
	android := map[androidKey]int{}
	models := map[string]int{}
	for _, r := range last {
		versions[versionKey{r.AppVersion, r.AppVersionCode}]++
		android[androidKey{r.AndroidSDK, r.AndroidRelease}]++
		models[r.DeviceModel]++
	}
	out.Versions = []VersionInstalls{}
	for _, k := range rankKeys(versions, cmpVersionKey) {
		out.Versions = append(out.Versions, VersionInstalls{optString(k.version), optInt(k.code), versions[k]})
	}
	out.Android = []AndroidInstalls{}
	for _, k := range rankKeys(android, func(a, b androidKey) int {
		return cmp.Or(cmpDescNullLast(a.sdk, b.sdk), cmpNullLast(a.release, b.release))
	}) {
		out.Android = append(out.Android, AndroidInstalls{optInt(k.sdk), optString(k.release), android[k]})
	}
	out.Models = []ModelInstalls{}
	rest := 0
	for i, m := range rankKeys(models, cmpNullLast) {
		if i < topModels {
			out.Models = append(out.Models, ModelInstalls{optString(m), models[m]})
		} else {
			rest += models[m]
		}
	}
	if rest > 0 {
		out.Models = append(out.Models, ModelInstalls{optString(otherModels), rest})
	}
	dvKeys := slices.Collect(maps.Keys(dayVersions))
	slices.SortFunc(dvKeys, func(a, b dayVersionKey) int {
		return cmp.Or(strings.Compare(a.day, b.day), cmp.Compare(dayVersions[b], dayVersions[a]), cmpNullLast(a.version, b.version))
	})
	out.VersionsPerDay = []DayVersionInstalls{}
	for _, k := range dvKeys {
		out.VersionsPerDay = append(out.VersionsPerDay, DayVersionInstalls{k.day, optString(k.version), dayVersions[k]})
	}
}

// addDownloads fills downloads from the rows of the period's days (dayIndex).
func addDownloads(out *AppStats, rows []DownloadRow, dayIndex map[string]int) {
	type counts struct{ app, other int64 }
	byVersion := map[versionKey]counts{}
	for _, r := range rows {
		if _, ok := dayIndex[FormatDay(r.Day)]; !ok {
			continue
		}
		k := versionKey{r.AppVersion, r.AppVersionCode}
		c := byVersion[k]
		if r.Client == "app" {
			c.app += r.Count
		} else {
			c.other += r.Count
		}
		byVersion[k] = c
	}
	keys := slices.Collect(maps.Keys(byVersion))
	slices.SortFunc(keys, func(a, b versionKey) int {
		ca, cb := byVersion[a], byVersion[b]
		return cmp.Or(cmp.Compare(cb.app+cb.other, ca.app+ca.other), cmpVersionKey(a, b))
	})
	out.Downloads = []VersionDownloads{}
	for _, k := range keys {
		c := byVersion[k]
		out.Downloads = append(out.Downloads, VersionDownloads{optString(k.version), optInt(k.code), c.app, c.other})
	}
}

// addSessions fills the session counts from the sessions started on the
// period's days (dayIndex) in loc.
func addSessions(out *AppStats, sessions []Session, loc *time.Location, dayIndex map[string]int) {
	var total time.Duration
	var closed []time.Duration
	dayDur := make([]time.Duration, len(out.PerDay))
	teams, streams := map[string]bool{}, map[string]bool{}
	perInstall := map[string]int{}
	protocols, kinds, sources, reasons := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	for _, s := range sessions {
		i, ok := dayIndex[FormatDay(DayOf(s.StartedAt, loc))]
		if !ok {
			continue
		}
		end, reason := s.EndedAt, s.EndReason
		open := end.IsZero()
		if open {
			end, reason = s.LastAliveAt, openReason
		}
		d := max(end.Sub(s.StartedAt), 0)
		total += d
		if !open {
			closed = append(closed, d)
		}
		out.PerDay[i].Sessions++
		dayDur[i] += d
		out.Totals.Sessions++
		if s.TeamID != "" {
			teams[s.TeamID] = true
		}
		if s.StreamID != "" {
			streams[s.StreamID] = true
		}
		if s.InstallID != "" {
			perInstall[s.InstallID]++
		}
		protocols[s.Protocol]++
		kinds[s.Kind]++
		sources[s.Source]++
		reasons[reason]++
		switch {
		case s.LocalRecording == nil:
			out.LocalRecording.Unknown++
		case *s.LocalRecording:
			out.LocalRecording.Yes++
		default:
			out.LocalRecording.No++
		}
	}
	for i, d := range dayDur {
		out.PerDay[i].StreamSeconds = int64(d / time.Second)
	}
	out.Totals.StreamSeconds = int64(total / time.Second)
	out.Totals.MedianSessionSeconds = medianSeconds(closed)
	out.Totals.ActiveTeams = len(teams)
	out.Totals.ActiveStreams = len(streams)
	out.Totals.StreamingInstalls = len(perInstall)

	out.Protocols = []ProtocolSessions{}
	for _, k := range rankKeys(protocols, cmpNullLast) {
		out.Protocols = append(out.Protocols, ProtocolSessions{k, protocols[k]})
	}
	out.StreamKinds = []KindSessions{}
	for _, k := range rankKeys(kinds, cmpNullLast) {
		out.StreamKinds = append(out.StreamKinds, KindSessions{k, kinds[k]})
	}
	out.Sources = []SourceSessions{}
	for _, k := range rankKeys(sources, cmpNullLast) {
		out.Sources = append(out.Sources, SourceSessions{optString(k), sources[k]})
	}
	out.EndReasons = []ReasonSessions{}
	for _, k := range rankKeys(reasons, cmpNullLast) {
		out.EndReasons = append(out.EndReasons, ReasonSessions{k, reasons[k]})
	}
	out.Frequency = []FrequencyBucket{{Bucket: "1"}, {Bucket: "2-5"}, {Bucket: "6-20"}, {Bucket: "21+"}}
	for _, n := range perInstall {
		switch {
		case n == 1:
			out.Frequency[0].Installs++
		case n <= 5:
			out.Frequency[1].Installs++
		case n <= 20:
			out.Frequency[2].Installs++
		default:
			out.Frequency[3].Installs++
		}
	}
}

// collectingSince is the earliest day of the first rows, nil when every
// table is empty.
func collectingSince(f FirstData, loc *time.Location) *string {
	var days []time.Time
	if f.ActivityDay != nil {
		days = append(days, *f.ActivityDay)
	}
	if f.DownloadDay != nil {
		days = append(days, *f.DownloadDay)
	}
	if f.SessionStart != nil {
		days = append(days, DayOf(*f.SessionStart, loc))
	}
	if len(days) == 0 {
		return nil
	}
	return optString(FormatDay(slices.MinFunc(days, time.Time.Compare)))
}

// medianSeconds is the median of ds in seconds, the mean of the two middle
// values for an even count, rounded; nil for no durations.
func medianSeconds(ds []time.Duration) *int64 {
	if len(ds) == 0 {
		return nil
	}
	slices.Sort(ds)
	n := len(ds)
	m := ds[n/2].Seconds()
	if n%2 == 0 {
		m = (ds[n/2-1].Seconds() + m) / 2
	}
	v := int64(math.Round(m))
	return &v
}

// rankKeys returns the keys of counts by count descending, then by cmpKey.
func rankKeys[K comparable](counts map[K]int, cmpKey func(a, b K) int) []K {
	keys := slices.Collect(maps.Keys(counts))
	slices.SortFunc(keys, func(a, b K) int {
		return cmp.Or(cmp.Compare(counts[b], counts[a]), cmpKey(a, b))
	})
	return keys
}

// cmpVersionKey orders versions by code descending, then by name; unknown
// (null) parts last.
func cmpVersionKey(a, b versionKey) int {
	return cmp.Or(cmpDescNullLast(a.code, b.code), cmpNullLast(a.version, b.version))
}

// cmpNullLast orders strings ascending ignoring letter case, strings equal
// but for case by byte order, and "" (null) last.
func cmpNullLast(a, b string) int {
	switch {
	case a == b:
		return 0
	case a == "":
		return 1
	case b == "":
		return -1
	}
	return cmp.Or(strings.Compare(strings.ToLower(a), strings.ToLower(b)), strings.Compare(a, b))
}

// cmpDescNullLast orders numbers descending with 0 (null) last.
func cmpDescNullLast(a, b int) int {
	switch {
	case a == b:
		return 0
	case a == 0:
		return 1
	case b == 0:
		return -1
	}
	return cmp.Compare(b, a)
}

// optString is nil for "" (null).
func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// optInt is nil for 0 (null).
func optInt(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}
