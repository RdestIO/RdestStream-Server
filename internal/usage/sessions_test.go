package usage

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

var sessT0 = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

const (
	sessP1 = "s-aaa111"
	sessP2 = "s-bbb222"
	sessP3 = "s-ccc333"
)

var sessStream = SessionStream{
	StreamID:       "stream-a",
	TeamID:         "team-1",
	Kind:           "device",
	InstallID:      testInstall,
	AppVersion:     "1.11.0",
	AppVersionCode: 41,
}

// sessAt returns sessT0 plus sec seconds.
func sessAt(sec int) time.Time { return sessT0.Add(time.Duration(sec) * time.Second) }

// newSessTracker returns a tracker whose session IDs are s1, s2, …
func newSessTracker() *Tracker {
	n := 0
	return NewTracker(func() string {
		n++
		return "s" + strconv.Itoa(n)
	})
}

func obsGrow(path, src string) PathObservation {
	return PathObservation{Path: path, SourceType: "rtspSession", SourceID: src, Alive: true, Grew: true}
}

func obsAlive(path, src string) PathObservation {
	return PathObservation{Path: path, SourceType: "rtspSession", SourceID: src, Alive: true}
}

func obsDead(path, src string) PathObservation {
	return PathObservation{Path: path, SourceType: "rtspSession", SourceID: src}
}

// feed observes obs once per second, from second `from` to second `to`
// inclusive, and returns every candidate.
func feed(tr *Tracker, from, to int, obs ...PathObservation) []PathObservation {
	var out []PathObservation
	for sec := from; sec <= to; sec++ {
		out = append(out, tr.Observe(sessAt(sec), obs)...)
	}
	return out
}

// startSession observes o at second sec, expects it as the only candidate,
// starts it with sessStream and returns the open session.
func startSession(t *testing.T, tr *Tracker, sec int, o PathObservation) Session {
	t.Helper()
	c := tr.Observe(sessAt(sec), []PathObservation{o})
	if len(c) != 1 || c[0] != o {
		t.Fatalf("+%ds: candidates %v, want [%v]", sec, c, o)
	}
	tr.Start(sessAt(sec), o, sessStream)
	return openSession(t, tr, o.Path)
}

func openSession(t *testing.T, tr *Tracker, path string) Session {
	t.Helper()
	s, ok := tr.Open(path)
	if !ok {
		t.Fatalf("no open session on %s", path)
	}
	return s
}

func noOpenSession(t *testing.T, tr *Tracker, path string) {
	t.Helper()
	if s, ok := tr.Open(path); ok {
		t.Fatalf("open session on %s: %s", path, fmtSession(s))
	}
}

// dirtySession returns the session with the given ID from Dirty().
func dirtySession(t *testing.T, tr *Tracker, id string) Session {
	t.Helper()
	for _, s := range tr.Dirty() {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("session %s not in Dirty()", id)
	return Session{}
}

func sessIDs(ss []Session) []string {
	ids := make([]string, len(ss))
	for i, s := range ss {
		ids[i] = s.ID
	}
	return ids
}

func sessBool(b bool) *bool { return &b }

func fmtBool(b *bool) string {
	if b == nil {
		return "nil"
	}
	return strconv.FormatBool(*b)
}

func fmtSession(s Session) string {
	lr := fmtBool(s.LocalRecording)
	s.LocalRecording = nil
	return fmt.Sprintf("%+v LocalRecording:%s", s, lr)
}

func checkSession(t *testing.T, got, want Session) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("session\n got %s\nwant %s", fmtSession(got), fmtSession(want))
	}
}

func checkEnded(t *testing.T, s Session, endedAt time.Time, reason string) {
	t.Helper()
	if !s.EndedAt.Equal(endedAt) || s.EndReason != reason {
		t.Fatalf("session %s ended at %s with %q, want %s with %q",
			s.ID, s.EndedAt.Format(time.TimeOnly), s.EndReason, endedAt.Format(time.TimeOnly), reason)
	}
}

func checkReported(t *testing.T, s Session, source string, localRecording *bool) {
	t.Helper()
	if s.Source != source || !reflect.DeepEqual(s.LocalRecording, localRecording) {
		t.Fatalf("session %s: source %q, local recording %s; want %q, %s",
			s.ID, s.Source, fmtBool(s.LocalRecording), source, fmtBool(localRecording))
	}
}

func TestTrackerStartNeedsGrowth(t *testing.T) {
	tr := newSessTracker()
	if c := feed(tr, 0, 0, obsAlive(sessP1, "src1")); len(c) != 0 {
		t.Fatalf("Alive without Grew: candidates %v, want none", c)
	}
	o := obsGrow(sessP1, "src1")
	c := feed(tr, 1, 1, o)
	if len(c) != 1 || c[0] != o {
		t.Fatalf("Alive+Grew: candidates %v, want [%v]", c, o)
	}
	tr.Start(sessAt(1), c[0], sessStream)
	d := tr.Dirty()
	if len(d) != 1 {
		t.Fatalf("Dirty() = %v, want one session", sessIDs(d))
	}
	checkSession(t, d[0], Session{
		ID:             "s1",
		Path:           sessP1,
		StreamID:       "stream-a",
		TeamID:         "team-1",
		Kind:           "device",
		Protocol:       "rtsp",
		StartedAt:      sessAt(1),
		LastAliveAt:    sessAt(1),
		InstallID:      testInstall,
		AppVersion:     "1.11.0",
		AppVersionCode: 41,
	})
	if c := feed(tr, 2, 2, o); len(c) != 0 {
		t.Fatalf("growth with an open session: candidates %v, want none", c)
	}
}

func TestTrackerStartOnOpenPath(t *testing.T) {
	tr := newSessTracker()
	startSession(t, tr, 0, obsGrow(sessP1, "src1"))
	tr.Start(sessAt(1), obsGrow(sessP1, "src2"), sessStream)
	if s := openSession(t, tr, sessP1); s.ID != "s1" || !s.StartedAt.Equal(sessAt(0)) {
		t.Fatalf("open session %s, want s1 started at +0s", fmtSession(s))
	}
	tr.Start(sessAt(2), obsGrow(sessP2, "src3"), sessStream)
	if s := openSession(t, tr, sessP2); s.ID != "s2" {
		t.Fatalf("session on %s is %s, want s2", sessP2, s.ID)
	}
}

func TestTrackerMergesGapUnder60s(t *testing.T) {
	tr := newSessTracker()
	o := obsGrow(sessP1, "src1")
	startSession(t, tr, 0, o)
	c := feed(tr, 1, 10, o)
	c = append(c, feed(tr, 11, 69)...)
	c = append(c, feed(tr, 70, 70, o)...)
	if len(c) != 0 {
		t.Fatalf("candidates %v, want none", c)
	}
	if s := openSession(t, tr, sessP1); s.ID != "s1" || !s.LastAliveAt.Equal(sessAt(70)) {
		t.Fatalf("open session %s, want s1 alive at +70s", fmtSession(s))
	}
}

func TestTrackerClosesAfter60sOfSilence(t *testing.T) {
	tr := newSessTracker()
	startSession(t, tr, 0, obsGrow(sessP1, "src1"))
	feed(tr, 1, 10, obsGrow(sessP1, "src1"))
	feed(tr, 11, 69, obsDead(sessP1, "src1"))
	openSession(t, tr, sessP1)
	feed(tr, 70, 70, obsDead(sessP1, "src1"))
	noOpenSession(t, tr, sessP1)
	checkEnded(t, dirtySession(t, tr, "s1"), sessAt(10), "no_signal")
	if c := feed(tr, 71, 71, obsGrow(sessP1, "src1")); len(c) != 1 {
		t.Fatalf("growth after no_signal: candidates %v, want one", c)
	}
}

func TestTrackerSilenceMustBeUninterrupted(t *testing.T) {
	tr := newSessTracker()
	startSession(t, tr, 0, obsGrow(sessP1, "src1"))
	feed(tr, 1, 10, obsGrow(sessP1, "src1"))
	feed(tr, 11, 69, obsDead(sessP1, "src1"))
	feed(tr, 70, 70, obsAlive(sessP1, "src1"))
	feed(tr, 71, 129, obsDead(sessP1, "src1"))
	openSession(t, tr, sessP1)
	feed(tr, 130, 130, obsDead(sessP1, "src1"))
	noOpenSession(t, tr, sessP1)
	checkEnded(t, dirtySession(t, tr, "s1"), sessAt(10), "no_signal")
}

func TestTrackerSamplingOutageDoesNotCount(t *testing.T) {
	tr := newSessTracker()
	startSession(t, tr, 0, obsGrow(sessP1, "src1"))
	feed(tr, 1, 10, obsGrow(sessP1, "src1"))
	dead := obsDead(sessP1, "src1")
	feed(tr, 11, 40, dead)
	tr.Gap()
	feed(tr, 300, 300, dead)
	if s := openSession(t, tr, sessP1); !s.LastAliveAt.Equal(sessAt(10)) {
		t.Fatalf("after the outage: %s, want LastAliveAt +10s", fmtSession(s))
	}
	feed(tr, 301, 329, dead)
	openSession(t, tr, sessP1)
	feed(tr, 330, 330, dead)
	noOpenSession(t, tr, sessP1)
	checkEnded(t, dirtySession(t, tr, "s1"), sessAt(10), "no_signal")
}

func TestTrackerAliveSavedEvery30s(t *testing.T) {
	tr := newSessTracker()
	o := obsGrow(sessP1, "src1")
	tr.Saved(startSession(t, tr, 0, o))
	for sec := 1; sec <= 29; sec++ {
		feed(tr, sec, sec, o)
		if d := tr.Dirty(); len(d) != 0 {
			t.Fatalf("+%ds: Dirty() = %v, want empty", sec, sessIDs(d))
		}
	}
	feed(tr, 30, 30, o)
	d := tr.Dirty()
	if len(d) != 1 || !d[0].LastAliveAt.Equal(sessAt(30)) {
		t.Fatalf("+30s: Dirty() = %v, want s1 alive at +30s", d)
	}
	tr.Saved(d[0])
	for sec := 31; sec <= 59; sec++ {
		feed(tr, sec, sec, o)
		if d := tr.Dirty(); len(d) != 0 {
			t.Fatalf("+%ds: Dirty() = %v, want empty", sec, sessIDs(d))
		}
	}
	feed(tr, 60, 60, o)
	if d := tr.Dirty(); len(d) != 1 || !d[0].LastAliveAt.Equal(sessAt(60)) {
		t.Fatalf("+60s: Dirty() = %v, want s1 alive at +60s", d)
	}
}

func TestTrackerStopReport(t *testing.T) {
	tr := newSessTracker()
	startSession(t, tr, 0, obsGrow(sessP1, "src1"))
	feed(tr, 1, 20, obsGrow(sessP1, "src1"))
	feed(tr, 21, 22, obsAlive(sessP1, "src1"))
	if !tr.Stop(sessP1, "device_stop", sessAt(22)) {
		t.Fatal("Stop on the open session = false, want true")
	}
	noOpenSession(t, tr, sessP1)
	checkEnded(t, dirtySession(t, tr, "s1"), sessAt(20), "device_stop")
	if c := feed(tr, 25, 25, obsGrow(sessP1, "src2")); len(c) != 1 {
		t.Fatalf("new publisher after Stop: candidates %v, want one", c)
	}
	if tr.Stop(sessP1, "device_stop", sessAt(26)) {
		t.Fatal("Stop without an open session = true, want false")
	}
	startSession(t, tr, 100, obsGrow(sessP1, "src2"))
	if tr.Stop(sessP1, "device_stop", sessAt(50)) {
		t.Fatal("Stop before StartedAt = true, want false")
	}
	if s := openSession(t, tr, sessP1); s.ID != "s2" {
		t.Fatalf("open session %s, want s2", s.ID)
	}
}

func TestTrackerNoReopenSameSource(t *testing.T) {
	closers := []struct {
		name  string
		close func(t *testing.T, tr *Tracker)
	}{
		{"stop", func(t *testing.T, tr *Tracker) {
			if !tr.Stop(sessP1, "device_stop", sessAt(10)) {
				t.Fatal("Stop = false, want true")
			}
		}},
		{"unpaired", func(t *testing.T, tr *Tracker) { tr.End(sessP1, "unpaired") }},
	}
	for _, cl := range closers {
		t.Run(cl.name, func(t *testing.T) {
			closed := func() *Tracker {
				tr := newSessTracker()
				startSession(t, tr, 0, obsGrow(sessP1, "src1"))
				feed(tr, 1, 10, obsGrow(sessP1, "src1"))
				cl.close(t, tr)
				noOpenSession(t, tr, sessP1)
				return tr
			}

			tr := closed()
			if c := feed(tr, 11, 20, obsGrow(sessP1, "src1")); len(c) != 0 {
				t.Fatalf("same source: candidates %v, want none", c)
			}
			if c := feed(tr, 21, 21, obsGrow(sessP1, "src2")); len(c) != 1 {
				t.Fatalf("other source: candidates %v, want one", c)
			}

			tr = closed()
			if c := feed(tr, 11, 11, obsGrow(sessP1, "src1")); len(c) != 0 {
				t.Fatalf("same source: candidates %v, want none", c)
			}
			feed(tr, 12, 12)
			if c := feed(tr, 13, 13, obsGrow(sessP1, "src1")); len(c) != 1 {
				t.Fatalf("same source after a sample without the path: candidates %v, want one", c)
			}
		})
	}
}

// A stop dated less than StopReportMargin after the current publisher was
// first seen is about the previous session: Stop refuses it and neither
// closes the session nor blocks the publisher. From the margin on, it is the
// current publisher's stop.
func TestTrackerStopAfterQuickRestart(t *testing.T) {
	// A publishes from 0 to 30, B (a quick restart) from 31; the session
	// continues with B, first seen at 31.
	restarted := func(t *testing.T) *Tracker {
		t.Helper()
		tr := newSessTracker()
		startSession(t, tr, 0, obsGrow(sessP1, "A"))
		c := feed(tr, 1, 30, obsGrow(sessP1, "A"))
		c = append(c, feed(tr, 31, 40, obsGrow(sessP1, "B"))...)
		if len(c) != 0 {
			t.Fatalf("candidates %v, want none", c)
		}
		return tr
	}
	bSeen := sessAt(31)

	for _, tc := range []struct {
		name      string
		stoppedAt time.Time
	}{
		{"A's stop", sessAt(30)},
		{"first seen + 1.9 s", bSeen.Add(1900 * time.Millisecond)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := restarted(t)
			if tr.Stop(sessP1, "device_stop", tc.stoppedAt) {
				t.Fatal("Stop = true, want false (a report about the previous session)")
			}
			if c := feed(tr, 41, 41, obsGrow(sessP1, "B")); len(c) != 0 {
				t.Fatalf("candidates %v, want none (B continues s1)", c)
			}
			if s := openSession(t, tr, sessP1); s.ID != "s1" || !s.LastAliveAt.Equal(sessAt(41)) {
				t.Fatalf("open session %s, want s1 alive at +41s", fmtSession(s))
			}
		})
	}

	t.Run("first seen + 2 s", func(t *testing.T) {
		tr := restarted(t)
		stoppedAt := bSeen.Add(StopReportMargin)
		if !tr.Stop(sessP1, "device_stop", stoppedAt) {
			t.Fatal("Stop = false, want true (B's own stop)")
		}
		noOpenSession(t, tr, sessP1)
		checkEnded(t, dirtySession(t, tr, "s1"), stoppedAt, "device_stop")
		if c := feed(tr, 41, 41, obsGrow(sessP1, "B")); len(c) != 0 {
			t.Fatalf("publisher B after its own stop: candidates %v, want none", c)
		}
	})

	// The publisher that opened the session is first seen at its start.
	t.Run("new session", func(t *testing.T) {
		tr := newSessTracker()
		startSession(t, tr, 0, obsGrow(sessP1, "A"))
		if tr.Stop(sessP1, "device_stop", sessT0.Add(StopReportMargin-time.Millisecond)) {
			t.Fatal("Stop within the margin of the start = true, want false")
		}
		openSession(t, tr, sessP1)
		feed(tr, 1, 5, obsGrow(sessP1, "A"))
		if !tr.Stop(sessP1, "device_stop", sessT0.Add(StopReportMargin)) {
			t.Fatal("Stop at the margin of the start = false, want true")
		}
		checkEnded(t, dirtySession(t, tr, "s1"), sessT0.Add(StopReportMargin), "device_stop")
	})
}

func TestTrackerEndAndDelete(t *testing.T) {
	tr := newSessTracker()
	startSession(t, tr, 0, obsGrow(sessP1, "src1"))
	feed(tr, 1, 10, obsGrow(sessP1, "src1"))
	feed(tr, 11, 12, obsAlive(sessP1, "src1"))
	tr.End(sessP1, "unpaired")
	noOpenSession(t, tr, sessP1)
	s1 := dirtySession(t, tr, "s1")
	if !s1.LastAliveAt.Equal(sessAt(10)) {
		t.Fatalf("s1 LastAliveAt %s, want +10s", s1.LastAliveAt.Format(time.TimeOnly))
	}
	checkEnded(t, s1, s1.LastAliveAt, "unpaired")
	tr.End(sessP1, "unpaired")
	tr.End(sessP3, "unpaired")
	if got := strings.Join(sessIDs(tr.Dirty()), " "); got != "s1" {
		t.Fatalf("End without an open session: Dirty() = [%s], want [s1]", got)
	}
	checkEnded(t, dirtySession(t, tr, "s1"), sessAt(10), "unpaired")

	// A pending report and an open session on the same path: Adopt does
	// not consume pending reports.
	tr.Report(sessAt(20), sessP2, "usb_grabber", sessBool(true))
	tr.Adopt(Session{
		ID: "r1", Path: sessP2, StreamID: "stream-b", TeamID: "team-2", Kind: "device", Protocol: "rtsp",
		StartedAt: sessAt(-60), LastAliveAt: sessAt(15),
	})
	tr.StreamDeleted(sessP2)
	noOpenSession(t, tr, sessP2)
	r1 := dirtySession(t, tr, "r1")
	checkEnded(t, r1, sessAt(15), "stream_deleted")
	if r1.StreamID != "" {
		t.Fatalf("r1 StreamID %q after StreamDeleted, want empty", r1.StreamID)
	}
	tr.Start(sessAt(30), obsGrow(sessP2, "src2"), sessStream)
	checkReported(t, openSession(t, tr, sessP2), "", nil)

	// Without an open session StreamDeleted still drops the pending report.
	tr.Report(sessAt(40), sessP1, "screen", sessBool(true))
	tr.StreamDeleted(sessP1)
	tr.Start(sessAt(50), obsGrow(sessP1, "src3"), sessStream)
	checkReported(t, openSession(t, tr, sessP1), "", nil)
}

func TestTrackerAdopt(t *testing.T) {
	adopted := Session{
		ID:          "r1",
		Path:        sessP1,
		StartedAt:   sessT0.Add(-10 * time.Minute),
		LastAliveAt: sessT0.Add(-20 * time.Second),
	}

	t.Run("resumes", func(t *testing.T) {
		tr := newSessTracker()
		tr.Adopt(adopted)
		if d := tr.Dirty(); len(d) != 0 {
			t.Fatalf("Dirty() after Adopt = %v, want empty", sessIDs(d))
		}
		c := feed(tr, 0, 0, obsAlive(sessP1, "src1"))
		c = append(c, feed(tr, 1, 1, obsGrow(sessP1, "src1"))...)
		if len(c) != 0 {
			t.Fatalf("candidates %v, want none", c)
		}
		if s := openSession(t, tr, sessP1); s.ID != "r1" || !s.LastAliveAt.Equal(sessAt(1)) {
			t.Fatalf("open session %s, want r1 alive at +1s", fmtSession(s))
		}
		// The observed publisher is known now and End blocks it.
		tr.End(sessP1, "unpaired")
		if c := feed(tr, 2, 2, obsGrow(sessP1, "src1")); len(c) != 0 {
			t.Fatalf("same source after End: candidates %v, want none", c)
		}
	})

	t.Run("silent", func(t *testing.T) {
		tr := newSessTracker()
		tr.Adopt(adopted)
		feed(tr, 0, 59)
		openSession(t, tr, sessP1)
		feed(tr, 60, 60)
		noOpenSession(t, tr, sessP1)
		checkEnded(t, dirtySession(t, tr, "r1"), adopted.LastAliveAt, "no_signal")
	})
}

func TestTrackerSourceReports(t *testing.T) {
	tr := newSessTracker()
	tr.Saved(startSession(t, tr, 0, obsGrow(sessP1, "src1")))
	steps := []struct {
		source     string
		recording  bool
		wantSource string
		wantRec    bool
	}{
		{"screen", false, "screen", false},
		{"usb_grabber", true, "usb_grabber", true},
		{"screen", false, "screen", true},
	}
	for i, st := range steps {
		rec := st.recording
		tr.Report(sessAt(i+1), sessP1, st.source, &rec)
		rec = !rec // the tracker keeps its own copy
		d := tr.Dirty()
		if len(d) != 1 {
			t.Fatalf("report %d: Dirty() = %v, want one session", i+1, sessIDs(d))
		}
		checkReported(t, d[0], st.wantSource, &st.wantRec)
		tr.Saved(d[0])
	}
	tr.Report(sessAt(4), sessP1, "", nil)
	if d := tr.Dirty(); len(d) != 0 {
		t.Fatalf("empty report: Dirty() = %v, want empty", sessIDs(d))
	}
	s := openSession(t, tr, sessP1)
	checkReported(t, s, "screen", sessBool(true))
	*s.LocalRecording = false // Open returns a copy
	checkReported(t, openSession(t, tr, sessP1), "screen", sessBool(true))
}

func TestTrackerPendingReport(t *testing.T) {
	for _, sampled := range []bool{false, true} {
		t.Run(fmt.Sprintf("sampled=%v", sampled), func(t *testing.T) {
			tr := newSessTracker()
			for _, p := range []string{sessP1, sessP2, sessP3} {
				tr.Report(sessAt(0), p, "usb_grabber", sessBool(true))
			}
			starts := []struct {
				path      string
				sec       int
				source    string
				recording *bool
			}{
				{sessP1, 119, "usb_grabber", sessBool(true)},
				{sessP3, 120, "usb_grabber", sessBool(true)},
				{sessP2, 121, "", nil},
			}
			last := 0
			for _, st := range starts {
				if sampled {
					feed(tr, last+1, st.sec)
					last = st.sec
					if _, kept := tr.pending[st.path]; kept != (st.source != "") {
						t.Fatalf("+%ds: pending report for %s kept = %v", st.sec, st.path, kept)
					}
				}
				tr.Start(sessAt(st.sec), obsGrow(st.path, "src-"+st.path), sessStream)
				checkReported(t, openSession(t, tr, st.path), st.source, st.recording)
			}
		})
	}
}

func TestTrackerPendingReportExpiredNotMerged(t *testing.T) {
	tr := newSessTracker()
	tr.Report(sessAt(0), sessP1, "usb_grabber", sessBool(true))
	tr.Report(sessAt(121), sessP1, "screen", nil)
	tr.Start(sessAt(122), obsGrow(sessP1, "src1"), sessStream)
	checkReported(t, openSession(t, tr, sessP1), "screen", nil)
}

func TestTrackerExternalNoInstall(t *testing.T) {
	tr := newSessTracker()
	st := SessionStream{StreamID: "stream-x", TeamID: "team-1", Kind: "external", InstallID: "x", AppVersion: "1.11.0", AppVersionCode: 41}
	tr.Start(sessAt(0), obsGrow(sessP1, "src1"), st)
	s := openSession(t, tr, sessP1)
	if s.InstallID != "" || s.AppVersion != "" || s.AppVersionCode != 0 {
		t.Fatalf("external session %s, want no installation fields", fmtSession(s))
	}
	if s.StreamID != "stream-x" || s.TeamID != "team-1" || s.Kind != "external" {
		t.Fatalf("external session %s, want the stream fields", fmtSession(s))
	}

	st.Kind = "device"
	tr.Start(sessAt(0), obsGrow(sessP2, "src2"), st)
	s = openSession(t, tr, sessP2)
	if s.InstallID != "x" || s.AppVersion != "1.11.0" || s.AppVersionCode != 41 {
		t.Fatalf("device session %s, want the installation fields", fmtSession(s))
	}
}

func TestProtocolOf(t *testing.T) {
	cases := map[string]string{
		"rtspSession":   "rtsp",
		"rtspsSession":  "rtsps",
		"webRTCSession": "webrtc",
		"rtmpConn":      "rtmp",
		"rtmpsConn":     "rtmps",
		"srtConn":       "srt",
		"hlsSource":     "other",
		"":              "other",
	}
	for in, want := range cases {
		if got := ProtocolOf(in); got != want {
			t.Errorf("ProtocolOf(%q) = %q, want %q", in, got, want)
		}
	}

	tr := newSessTracker()
	startSession(t, tr, 0, obsGrow(sessP1, "src1"))
	o := obsGrow(sessP1, "src2")
	o.SourceType = "webRTCSession"
	feed(tr, 1, 5, o)
	if s := openSession(t, tr, sessP1); s.ID != "s1" || s.Protocol != "rtsp" {
		t.Fatalf("after a source type change: %s, want s1 with protocol rtsp", fmtSession(s))
	}
}

func TestTrackerDirtyOrderAndSaved(t *testing.T) {
	tr := newSessTracker()
	startSession(t, tr, 0, obsGrow(sessP1, "src1"))
	feed(tr, 1, 10, obsGrow(sessP1, "src1"))
	if !tr.Stop(sessP1, "device_stop", sessAt(10)) {
		t.Fatal("Stop = false, want true")
	}
	d := tr.Dirty()
	if len(d) != 1 || d[0].ID != "s1" {
		t.Fatalf("Dirty() = %v, want [s1]", sessIDs(d))
	}
	checkEnded(t, d[0], sessAt(10), "device_stop")

	startSession(t, tr, 11, obsGrow(sessP1, "src2"))
	d = tr.Dirty()
	if got := strings.Join(sessIDs(d), " "); got != "s1 s2" {
		t.Fatalf("Dirty() = [%s], want [s1 s2]", got)
	}
	tr.Saved(d[0])
	tr.Saved(d[1])
	if d := tr.Dirty(); len(d) != 0 {
		t.Fatalf("Dirty() after Saved = %v, want empty", sessIDs(d))
	}
	if s := openSession(t, tr, sessP1); s.ID != "s2" {
		t.Fatalf("open session %s, want s2", s.ID)
	}
}

func TestNewSessionID(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		id := NewSessionID()
		if parseUUID(id) != id {
			t.Fatalf("NewSessionID() = %q, want a lower-case UUID", id)
		}
		if id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) {
			t.Fatalf("NewSessionID() = %q, want version 4, variant 10", id)
		}
		if seen[id] {
			t.Fatalf("NewSessionID() repeated %q", id)
		}
		seen[id] = true
	}
}

// A re-pair ends the open session as unpaired without blocking its
// publisher: the same connection's next sample with growth opens a new
// session. A publisher blocked by a stop report or an unpair stays blocked.
func TestTrackerEndRepaired(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, tr *Tracker)
	}{
		{"same publisher keeps growing", func(t *testing.T, tr *Tracker) {
			tr.EndRepaired(sessP1)
			noOpenSession(t, tr, sessP1)
			checkEnded(t, dirtySession(t, tr, "s1"), sessAt(10), "unpaired")
			c := feed(tr, 11, 11, obsGrow(sessP1, "src1"))
			if len(c) != 1 {
				t.Fatalf("same publisher after a re-pair: candidates %v, want one", c)
			}
			tr.Start(sessAt(11), c[0], sessStream)
			if s := openSession(t, tr, sessP1); s.ID != "s2" || !s.StartedAt.Equal(sessAt(11)) {
				t.Fatalf("open session %s, want s2 started at +11s", fmtSession(s))
			}
		}},
		{"ends at the last alive moment", func(t *testing.T, tr *Tracker) {
			feed(tr, 11, 12, obsAlive(sessP1, "src1"))
			tr.EndRepaired(sessP1)
			checkEnded(t, dirtySession(t, tr, "s1"), sessAt(10), "unpaired")
		}},
		{"no growth", func(t *testing.T, tr *Tracker) {
			tr.EndRepaired(sessP1)
			if c := feed(tr, 11, 12, obsAlive(sessP1, "src1")); len(c) != 0 {
				t.Fatalf("alive without growth: candidates %v, want none", c)
			}
			if c := feed(tr, 13, 13, obsGrow(sessP1, "src1")); len(c) != 1 {
				t.Fatalf("growth: candidates %v, want one", c)
			}
		}},
		{"after a stop report", func(t *testing.T, tr *Tracker) {
			if !tr.Stop(sessP1, "device_stop", sessAt(10)) {
				t.Fatal("Stop = false, want true")
			}
			tr.EndRepaired(sessP1)
			checkEnded(t, dirtySession(t, tr, "s1"), sessAt(10), "device_stop")
			if c := feed(tr, 11, 12, obsGrow(sessP1, "src1")); len(c) != 0 {
				t.Fatalf("stopped publisher: candidates %v, want none", c)
			}
		}},
		{"stop report after the re-pair", func(t *testing.T, tr *Tracker) {
			tr.EndRepaired(sessP1)
			startSession(t, tr, 11, obsGrow(sessP1, "src1"))
			feed(tr, 12, 20, obsGrow(sessP1, "src1"))
			if !tr.Stop(sessP1, "device_stop", sessAt(20)) {
				t.Fatal("Stop = false, want true")
			}
			if c := feed(tr, 21, 22, obsGrow(sessP1, "src1")); len(c) != 0 {
				t.Fatalf("stopped publisher: candidates %v, want none", c)
			}
		}},
		{"second re-pair after the reopen", func(t *testing.T, tr *Tracker) {
			tr.EndRepaired(sessP1)
			startSession(t, tr, 11, obsGrow(sessP1, "src1"))
			tr.EndRepaired(sessP1)
			s2 := dirtySession(t, tr, "s2")
			checkEnded(t, s2, sessAt(11), "unpaired")
			if !s2.StartedAt.Equal(sessAt(11)) {
				t.Fatalf("s2 started at %s, want +11s (a zero-length row)", s2.StartedAt.Format(time.TimeOnly))
			}
			c := feed(tr, 12, 12, obsGrow(sessP1, "src1"))
			if len(c) != 1 {
				t.Fatalf("same publisher after the second re-pair: candidates %v, want one", c)
			}
			tr.Start(sessAt(12), c[0], sessStream)
			if s := openSession(t, tr, sessP1); s.ID != "s3" || !s.StartedAt.Equal(sessAt(12)) {
				t.Fatalf("open session %s, want s3 started at +12s", fmtSession(s))
			}
		}},
		{"unpair still blocks", func(t *testing.T, tr *Tracker) {
			tr.End(sessP1, "unpaired")
			if c := feed(tr, 11, 12, obsGrow(sessP1, "src1")); len(c) != 0 {
				t.Fatalf("unpaired publisher: candidates %v, want none", c)
			}
		}},
		{"path without a session", func(t *testing.T, tr *Tracker) {
			before := tr.Dirty()
			tr.EndRepaired(sessP3)
			if after := tr.Dirty(); !reflect.DeepEqual(after, before) {
				t.Fatalf("Dirty() = %v, want %v", sessIDs(after), sessIDs(before))
			}
			if s := openSession(t, tr, sessP1); s.ID != "s1" {
				t.Fatalf("open session %s, want s1", s.ID)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newSessTracker()
			startSession(t, tr, 0, obsGrow(sessP1, "src1"))
			feed(tr, 1, 10, obsGrow(sessP1, "src1"))
			tc.run(t, tr)
		})
	}
}

// Unsaved holds every session whose row differs from the saved one: Dirty's
// sessions and an open session whose LastAliveAt moved less than
// SessionAliveEvery past the saved one. It is ordered as Dirty.
func TestTrackerUnsaved(t *testing.T) {
	tr := newSessTracker()
	o := obsGrow(sessP1, "src1")
	tr.Saved(startSession(t, tr, 0, o))
	if u := tr.Unsaved(); len(u) != 0 {
		t.Fatalf("just saved: Unsaved() = %v, want empty", sessIDs(u))
	}

	feed(tr, 1, 20, o)
	if d := tr.Dirty(); len(d) != 0 {
		t.Fatalf("+20s: Dirty() = %v, want empty", sessIDs(d))
	}
	u := tr.Unsaved()
	if len(u) != 1 || u[0].ID != "s1" || !u[0].LastAliveAt.Equal(sessAt(20)) {
		t.Fatalf("+20s: Unsaved() = %v, want s1 alive at +20s", u)
	}
	tr.Saved(u[0])
	feed(tr, 21, 22, obsAlive(sessP1, "src1"))
	if u := tr.Unsaved(); len(u) != 0 {
		t.Fatalf("saved, alive without growth: Unsaved() = %v, want empty", sessIDs(u))
	}

	startSession(t, tr, 23, obsGrow(sessP2, "src2"))
	if !tr.Stop(sessP1, "device_stop", sessAt(23)) {
		t.Fatal("Stop = false, want true")
	}
	u = tr.Unsaved()
	if got := strings.Join(sessIDs(u), " "); got != "s1 s2" {
		t.Fatalf("closed s1, never saved s2: Unsaved() = [%s], want [s1 s2]", got)
	}
	checkEnded(t, u[0], sessAt(20), "device_stop")
	if d := tr.Dirty(); !reflect.DeepEqual(d, u) {
		t.Fatalf("Dirty() = %v, want the same as Unsaved()", sessIDs(d))
	}
}
