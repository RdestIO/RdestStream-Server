package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

// fakeDownload is one AddAppDownload row.
type fakeDownload struct {
	day     time.Time
	version string
	code    int
	client  string
}

// enterUsage counts a statistics call, waits for usageBlock when it is set
// (or for ctx) and returns usageErr.
func (f *fakeStore) enterUsage(ctx context.Context, calls *int) error {
	f.usageMu.Lock()
	*calls++
	block := f.usageBlock
	f.usageMu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	return f.usageErr
}

func (f *fakeStore) UpsertAppActivity(ctx context.Context, a usage.Activity, _ time.Time) error {
	if err := f.enterUsage(ctx, &f.activityCalls); err != nil {
		return err
	}
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	f.activityRows = append(f.activityRows, a)
	return nil
}

func (f *fakeStore) SetDeviceAppInfo(ctx context.Context, tokenHash string, info usage.AppInfo) error {
	if err := f.enterUsage(ctx, &f.deviceInfoCalls); err != nil {
		return err
	}
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	if f.deviceInfos == nil {
		f.deviceInfos = map[string]usage.AppInfo{}
	}
	f.deviceInfos[tokenHash] = info
	return nil
}

func (f *fakeStore) AddAppDownload(ctx context.Context, day time.Time, version string, versionCode int, client string) error {
	if err := f.enterUsage(ctx, &f.downloadCalls); err != nil {
		return err
	}
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	f.downloads = append(f.downloads, fakeDownload{day: day, version: version, code: versionCode, client: client})
	return nil
}

func (f *fakeStore) UnpairedActivityInstalls(_ context.Context, day time.Time) ([]string, error) {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	f.unpairedDays = append(f.unpairedDays, day)
	if f.unpairedErr != nil {
		return nil, f.unpairedErr
	}
	return slices.Clone(f.unpairedInstalls), nil
}

// usageStartSnapshot is a copy of the days UnpairedActivityInstalls read.
func (f *fakeStore) usageStartSnapshot() []time.Time {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	return slices.Clone(f.unpairedDays)
}

// fakeLateStop is one LateStopReport call.
type fakeLateStop struct {
	path, reason string
	stoppedAt    time.Time
}

// enterSession notes the time left to ctx's deadline, panics with
// sessionPanic when it is set, and enters like every statistics call.
func (f *fakeStore) enterSession(ctx context.Context) error {
	var left time.Duration
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	f.usageMu.Lock()
	f.sessionDeadlines = append(f.sessionDeadlines, left)
	p := f.sessionPanic
	f.usageMu.Unlock()
	if p != nil {
		panic(p)
	}
	return f.enterUsage(ctx, &f.sessionCalls)
}

func (f *fakeStore) LookupSessionStream(ctx context.Context, path string) (usage.SessionStream, bool, error) {
	f.usageMu.Lock()
	if f.lookupCalls == nil {
		f.lookupCalls = map[string]int{}
	}
	f.lookupCalls[path]++
	f.usageMu.Unlock()
	if err := f.enterSession(ctx); err != nil {
		return usage.SessionStream{}, false, err
	}
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	ss, ok := f.sessionStreams[path]
	return ss, ok, nil
}

// SaveSession models the store's upsert by ID and its one-open-session-per-
// stream index.
func (f *fakeStore) SaveSession(ctx context.Context, s usage.Session) error {
	if err := f.enterSession(ctx); err != nil {
		return err
	}
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	open := s.EndedAt.IsZero() && s.EndReason == ""
	for id, row := range f.sessionRows {
		if open && id != s.ID && s.StreamID != "" && row.StreamID == s.StreamID && row.EndedAt.IsZero() && row.EndReason == "" {
			return fmt.Errorf("save session %s: stream %s already has open session %s", s.ID, s.StreamID, id)
		}
	}
	if f.sessionRows == nil {
		f.sessionRows = map[string]usage.Session{}
	}
	f.sessionRows[s.ID] = cloneFakeSession(s)
	return nil
}

func (f *fakeStore) PrepareOpenSessions(ctx context.Context, staleBefore time.Time) ([]usage.Session, error) {
	f.usageMu.Lock()
	f.prepareCalls++
	f.usageMu.Unlock()
	if err := f.enterSession(ctx); err != nil {
		return nil, err
	}
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	f.prepareStaleBefore = staleBefore
	out := make([]usage.Session, len(f.openAtStart))
	for i, s := range f.openAtStart {
		out[i] = cloneFakeSession(s)
	}
	return out, nil
}

// LateStopReport records the call and applies the store's rule: the last
// saved session of path (by start) takes reason when it ended as no_signal
// and started at or before stoppedAt.
func (f *fakeStore) LateStopReport(ctx context.Context, path, reason string, stoppedAt time.Time) (bool, error) {
	if err := f.enterSession(ctx); err != nil {
		return false, err
	}
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	f.lateStops = append(f.lateStops, fakeLateStop{path: path, reason: reason, stoppedAt: stoppedAt})
	var last usage.Session
	for _, row := range f.sessionRows {
		if row.Path == path && (last.ID == "" || row.StartedAt.After(last.StartedAt)) {
			last = row
		}
	}
	if last.ID == "" || last.EndReason != "no_signal" || last.StartedAt.After(stoppedAt) {
		return false, nil
	}
	last.EndReason = reason
	f.sessionRows[last.ID] = last
	return true, nil
}

func (f *fakeStore) ListAppActivity(_ context.Context, fromDay time.Time) ([]usage.ActivityRow, error) {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	f.statsReads++
	f.statsActivityFrom = fromDay
	if f.statsActivityErr != nil {
		return nil, f.statsActivityErr
	}
	return slices.Clone(f.statsActivity), nil
}

func (f *fakeStore) ListAppDownloads(_ context.Context, fromDay time.Time) ([]usage.DownloadRow, error) {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	f.statsReads++
	f.statsDownloadsFrom = fromDay
	if f.statsDownloadsErr != nil {
		return nil, f.statsDownloadsErr
	}
	return slices.Clone(f.statsDownloads), nil
}

func (f *fakeStore) ListSessionsSince(_ context.Context, from time.Time) ([]usage.Session, error) {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	f.statsReads++
	f.statsSessionsFrom = from
	if f.statsSessionsErr != nil {
		return nil, f.statsSessionsErr
	}
	out := make([]usage.Session, len(f.statsSessions))
	for i, s := range f.statsSessions {
		out[i] = cloneFakeSession(s)
	}
	return out, nil
}

func (f *fakeStore) UsageFirstData(context.Context) (usage.FirstData, error) {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	f.statsReads++
	if f.statsFirstErr != nil {
		return usage.FirstData{}, f.statsFirstErr
	}
	return f.statsFirst, nil
}

func cloneFakeSession(s usage.Session) usage.Session {
	if s.LocalRecording != nil {
		v := *s.LocalRecording
		s.LocalRecording = &v
	}
	return s
}

// fakeUsage is a copy of what the statistics methods recorded.
type fakeUsage struct {
	activity        []usage.Activity
	activityCalls   int
	deviceInfos     map[string]usage.AppInfo
	deviceInfoCalls int
	downloads       []fakeDownload
	downloadCalls   int
	sessionCalls    int
}

func (u fakeUsage) calls() int {
	return u.activityCalls + u.deviceInfoCalls + u.downloadCalls + u.sessionCalls
}

func (f *fakeStore) usageSnapshot() fakeUsage {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	return fakeUsage{
		activity:        slices.Clone(f.activityRows),
		activityCalls:   f.activityCalls,
		deviceInfos:     maps.Clone(f.deviceInfos),
		deviceInfoCalls: f.deviceInfoCalls,
		downloads:       slices.Clone(f.downloads),
		downloadCalls:   f.downloadCalls,
		sessionCalls:    f.sessionCalls,
	}
}

// fakeStatsReads is a copy of what the statistics reads received.
type fakeStatsReads struct {
	calls                                     int
	activityFrom, downloadsFrom, sessionsFrom time.Time
}

func (f *fakeStore) statsReadSnapshot() fakeStatsReads {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	return fakeStatsReads{
		calls:         f.statsReads,
		activityFrom:  f.statsActivityFrom,
		downloadsFrom: f.statsDownloadsFrom,
		sessionsFrom:  f.statsSessionsFrom,
	}
}

// fakeSessions is a copy of what the session methods recorded.
type fakeSessions struct {
	rows               []usage.Session // by StartedAt, then ID
	lookupCalls        map[string]int
	calls              int
	prepareCalls       int
	prepareStaleBefore time.Time
	lateStops          []fakeLateStop
	deadlines          []time.Duration
}

func (f *fakeStore) sessionSnapshot() fakeSessions {
	f.usageMu.Lock()
	defer f.usageMu.Unlock()
	rows := make([]usage.Session, 0, len(f.sessionRows))
	for _, s := range f.sessionRows {
		rows = append(rows, cloneFakeSession(s))
	}
	slices.SortFunc(rows, func(a, b usage.Session) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return fakeSessions{
		rows:               rows,
		lookupCalls:        maps.Clone(f.lookupCalls),
		calls:              f.sessionCalls,
		prepareCalls:       f.prepareCalls,
		prepareStaleBefore: f.prepareStaleBefore,
		lateStops:          slices.Clone(f.lateStops),
		deadlines:          slices.Clone(f.sessionDeadlines),
	}
}
