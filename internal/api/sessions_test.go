package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/config"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

var sessT0 = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

const (
	sessPathA = "s-aaa111"
	sessPathB = "s-bbb222"
)

// sessStreamA is the stream at sessPathA with the 1.11.0 app paired.
var sessStreamA = usage.SessionStream{
	StreamID: streamA, TeamID: usageTeam, Kind: "device",
	InstallID: usageInstall, AppVersion: "1.11.0", AppVersionCode: 41,
}

func sessAt(d time.Duration) time.Time { return sessT0.Add(d) }

// sessAlive is path alive with publisher src over RTSP, counter not grown.
func sessAlive(path, src string) usage.PathObservation {
	return usage.PathObservation{Path: path, SourceType: "rtspSession", SourceID: src, Alive: true}
}

// sessGrew is path alive with publisher src over RTSP, counter grown.
func sessGrew(path, src string) usage.PathObservation {
	o := sessAlive(path, src)
	o.Grew = true
	return o
}

// sessDead is path listed but not alive.
func sessDead(path, src string) usage.PathObservation {
	o := sessAlive(path, src)
	o.Alive = false
	return o
}

// sessionHarness drives a session recorder on the test goroutine: the
// liveness hooks and the server's event methods queue items, drain handles
// them in order. now is the recorder's clock; sample sets it to the sample
// time plus lag. The recorder started at t0.
type sessionHarness struct {
	t    *testing.T
	fs   *fakeStore
	rec  *sessionRecorder
	srv  *server // only sessions is set: the handlers' event methods
	logs *recordHandler
	now  time.Time
	lag  time.Duration
}

func newSessionHarness(t *testing.T, fs *fakeStore) *sessionHarness {
	t.Helper()
	h := &sessionHarness{t: t, fs: fs, logs: &recordHandler{}, now: sessT0}
	h.rec = newSessionRecorder(fs, slog.New(h.logs))
	h.rec.now = func() time.Time { return h.now }
	h.rec.bootAt = sessT0
	h.srv = &server{sessions: h.rec}
	return h
}

// drain handles every queued item, oldest first.
func (h *sessionHarness) drain() {
	for {
		select {
		case it := <-h.rec.items:
			h.rec.handle(context.Background(), it)
		default:
			return
		}
	}
}

// sample feeds one successful sample taken at `at` and handles it.
func (h *sessionHarness) sample(at time.Time, obs ...usage.PathObservation) {
	h.now = at.Add(h.lag)
	h.rec.sample(at, obs)
	h.drain()
}

// feed samples once a second from t0+from to t0+to.
func (h *sessionHarness) feed(from, to time.Duration, obs ...usage.PathObservation) {
	for d := from; d <= to; d += time.Second {
		h.sample(sessAt(d), obs...)
	}
}

// rows returns the saved sessions by start.
func (h *sessionHarness) rows() []usage.Session { return h.fs.sessionSnapshot().rows }

// oneRow returns the only saved session.
func (h *sessionHarness) oneRow(when string) usage.Session {
	h.t.Helper()
	rows := h.rows()
	if len(rows) != 1 {
		h.t.Fatalf("%s: rows = %+v, want 1", when, rows)
	}
	return rows[0]
}

// warned fails unless a log line since the last call starts with prefix.
func (h *sessionHarness) warned(prefix string) {
	h.t.Helper()
	lines := h.logs.take()
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return
		}
	}
	h.t.Fatalf("logs %q, want a line starting with %q", lines, prefix)
}

// The session starts at the sample's time; the store's stale limit is 60 s
// before the recorder started, not before the clock at the first load, which
// here runs 400 ms ahead of the samples.
func TestSessionRecorderOpensAndSaves(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.lag = 400 * time.Millisecond

	h.sample(sessT0, sessAlive(sessPathA, "src1"))
	snap := fs.sessionSnapshot()
	if stale := sessT0.Add(-60 * time.Second); snap.prepareCalls != 1 || !snap.prepareStaleBefore.Equal(stale) {
		t.Fatalf("PrepareOpenSessions calls = %d, staleBefore = %v; want 1, %v", snap.prepareCalls, snap.prepareStaleBefore, stale)
	}
	if len(snap.rows) != 0 || len(snap.lookupCalls) != 0 {
		t.Fatalf("alive without growth: rows %+v, lookups %v; want none", snap.rows, snap.lookupCalls)
	}

	h.sample(sessAt(time.Second), sessGrew(sessPathA, "src1"))
	got := h.oneRow("after growth")
	want := usage.Session{
		ID: got.ID, Path: sessPathA, StreamID: streamA, TeamID: usageTeam, Kind: "device", Protocol: "rtsp",
		StartedAt: sessAt(time.Second), LastAliveAt: sessAt(time.Second),
		InstallID: usageInstall, AppVersion: "1.11.0", AppVersionCode: 41,
	}
	if len(got.ID) != 36 || !reflect.DeepEqual(got, want) {
		t.Fatalf("row = %+v, want %+v with a UUID", got, want)
	}

	h.feed(2*time.Second, 10*time.Second, sessGrew(sessPathA, "src1"))
	if got := h.oneRow("still publishing"); got.ID != want.ID || !got.EndedAt.IsZero() {
		t.Fatalf("row = %+v, want %s still open", got, want.ID)
	}
	if n := fs.sessionSnapshot().lookupCalls[sessPathA]; n != 1 {
		t.Fatalf("lookups = %d, want 1 (only at the start)", n)
	}
}

func TestSessionRecorderUnknownPath(t *testing.T) {
	fs := &fakeStore{}
	h := newSessionHarness(t, fs)

	h.feed(0, 59*time.Second, sessGrew(sessPathA, "src1"))
	if snap := fs.sessionSnapshot(); len(snap.rows) != 0 || snap.lookupCalls[sessPathA] != 1 {
		t.Fatalf("60 samples: rows %+v, lookups %d; want none and 1", snap.rows, snap.lookupCalls[sessPathA])
	}

	// The stream appears; it is looked up again once the minute is over.
	fs.sessionStreams = map[string]usage.SessionStream{sessPathA: sessStreamA}
	h.sample(sessAt(60*time.Second), sessGrew(sessPathA, "src1"))
	if n := fs.sessionSnapshot().lookupCalls[sessPathA]; n != 2 {
		t.Fatalf("after a minute: lookups = %d, want 2", n)
	}
	if got := h.oneRow("stream found"); !got.StartedAt.Equal(sessAt(60 * time.Second)) {
		t.Fatalf("row = %+v, want started at t0+60s", got)
	}
}

// A failed lookup is retried after sessionRetryAfter, not after a minute.
func TestSessionRecorderLookupError(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "src1"))

	fs.usageErr = errors.New("database is down")
	h.sample(sessAt(time.Second), sessGrew(sessPathA, "src1"))
	h.warned("WARN stream session lookup failed path=s-aaa111 err=database is down")
	fs.usageErr = nil
	h.feed(2*time.Second, 10*time.Second, sessGrew(sessPathA, "src1"))
	if snap := fs.sessionSnapshot(); len(snap.rows) != 0 || snap.lookupCalls[sessPathA] != 1 {
		t.Fatalf("within 10 s of the failure: rows %+v, lookups %d; want none and 1", snap.rows, snap.lookupCalls[sessPathA])
	}
	h.sample(sessAt(11*time.Second), sessGrew(sessPathA, "src1"))
	if got := h.oneRow("10 s after the failure"); !got.StartedAt.Equal(sessAt(11 * time.Second)) {
		t.Fatalf("row = %+v, want started at t0+11s", got)
	}
}

func TestSessionRecorderStopAndLateReport(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "src1"))
	h.feed(time.Second, 20*time.Second, sessGrew(sessPathA, "src1"))

	h.srv.sessionStopped(sessPathA, "device_stop", sessAt(15*time.Second))
	h.drain()
	got := h.oneRow("stopped")
	if got.EndReason != "device_stop" || !got.EndedAt.Equal(sessAt(15*time.Second)) {
		t.Fatalf("row = %+v, want device_stop ended at t0+15s", got)
	}

	// No open session: the report goes to the stream's last stored session.
	h.srv.sessionStopped(sessPathB, "system_stop", sessAt(16*time.Second))
	h.drain()
	want := []fakeLateStop{{path: sessPathB, reason: "system_stop", stoppedAt: sessAt(16 * time.Second)}}
	if got := fs.sessionSnapshot().lateStops; !reflect.DeepEqual(got, want) {
		t.Fatalf("late stops = %+v, want %+v", got, want)
	}

	// A stop from before the open session started concerns an earlier
	// session: it takes the late path, where the open session, the stream's
	// last, keeps it from changing anything.
	h.sample(sessAt(30*time.Second), sessGrew(sessPathA, "src2"))
	h.srv.sessionStopped(sessPathA, "device_stop", sessAt(25*time.Second))
	h.drain()
	want = append(want, fakeLateStop{path: sessPathA, reason: "device_stop", stoppedAt: sessAt(25 * time.Second)})
	if got := fs.sessionSnapshot().lateStops; !reflect.DeepEqual(got, want) {
		t.Fatalf("stop older than the open session: late stops = %+v, want %+v", got, want)
	}
	rows := h.rows()
	if len(rows) != 2 || rows[0].EndReason != "device_stop" ||
		!rows[1].StartedAt.Equal(sessAt(30*time.Second)) || !rows[1].EndedAt.IsZero() || rows[1].EndReason != "" {
		t.Fatalf("rows = %+v, want the t0+1s session device_stop and the t0+30s one still open", rows)
	}
}

// A quick restart: publisher B replaces A on the path and continues A's open
// session. A's stop report, dated less than usage.StopReportMargin after B was
// first seen, is about A: the session stays open with B, which is not
// blocked, and the report takes the late path. B's own later report closes
// the session.
func TestSessionRecorderStopAfterQuickRestart(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "A"))
	h.feed(time.Second, 20*time.Second, sessGrew(sessPathA, "A"))
	h.feed(21*time.Second, 25*time.Second, sessGrew(sessPathA, "B"))

	aStop := sessAt(21*time.Second + 1500*time.Millisecond)
	h.srv.sessionStopped(sessPathA, "device_stop", aStop)
	h.drain()
	want := []fakeLateStop{{path: sessPathA, reason: "device_stop", stoppedAt: aStop}}
	if got := fs.sessionSnapshot().lateStops; !reflect.DeepEqual(got, want) {
		t.Fatalf("late stops = %+v, want %+v", got, want)
	}
	h.feed(26*time.Second, 40*time.Second, sessGrew(sessPathA, "B"))
	got := h.oneRow("after A's report")
	if !got.StartedAt.Equal(sessAt(time.Second)) || !got.EndedAt.IsZero() || got.EndReason != "" ||
		!got.LastAliveAt.Equal(sessAt(31*time.Second)) {
		t.Fatalf("row = %+v, want the t0+1s session open, saved alive at t0+31s", got)
	}

	h.srv.sessionStopped(sessPathA, "device_stop", sessAt(40*time.Second))
	h.drain()
	got = h.oneRow("after B's report")
	if got.EndReason != "device_stop" || !got.EndedAt.Equal(sessAt(40*time.Second)) {
		t.Fatalf("row = %+v, want device_stop ended at t0+40s", got)
	}
}

// A stop report without an open session waits until the rows of its path
// are saved: the store must hold the no_signal close before the report can
// rewrite it. Of reports held together, the newest applies.
func TestSessionRecorderLateStopWaitsForSave(t *testing.T) {
	cases := []struct {
		name     string
		failFrom time.Duration // saves fail from this sample on, until the reports are queued
	}{
		{"close not saved", 140 * time.Second},
		{"session never saved", 71 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
			h := newSessionHarness(t, fs)
			h.sample(sessT0, sessAlive(sessPathA, "src1"))
			// The previous session: t0+1s … t0+10s, closed as no_signal and saved.
			h.feed(time.Second, 10*time.Second, sessGrew(sessPathA, "src1"))
			h.feed(11*time.Second, 70*time.Second, sessDead(sessPathA, "src1"))
			// The last session: t0+71s … t0+80s, closed as no_signal at t0+140s.
			for d := 71 * time.Second; d <= 140*time.Second; d += time.Second {
				if d == tc.failFrom {
					fs.saveErr = errors.New("database is down")
				}
				if d <= 80*time.Second {
					h.sample(sessAt(d), sessGrew(sessPathA, "src2"))
				} else {
					h.sample(sessAt(d), sessDead(sessPathA, "src2"))
				}
			}

			h.srv.sessionStopped(sessPathA, "system_stop", sessAt(84*time.Second))
			h.srv.sessionStopped(sessPathA, "device_stop", sessAt(85*time.Second))
			h.drain()
			if n := len(fs.sessionSnapshot().lateStops); n != 0 {
				t.Fatalf("late stop reports with the close unsaved = %d, want 0", n)
			}

			fs.saveErr = nil
			h.feed(141*time.Second, 160*time.Second, sessDead(sessPathA, "src2"))
			snap := fs.sessionSnapshot()
			want := []fakeLateStop{{path: sessPathA, reason: "device_stop", stoppedAt: sessAt(85 * time.Second)}}
			if !reflect.DeepEqual(snap.lateStops, want) {
				t.Fatalf("late stops = %+v, want %+v", snap.lateStops, want)
			}
			if len(snap.rows) != 2 || snap.rows[0].EndReason != "no_signal" || snap.rows[1].EndReason != "device_stop" ||
				!snap.rows[1].StartedAt.Equal(sessAt(71*time.Second)) || !snap.rows[1].EndedAt.Equal(sessAt(80*time.Second)) {
				t.Fatalf("rows = %+v, want the t0+1s session no_signal, the t0+71s one device_stop ended at t0+80s", snap.rows)
			}
		})
	}
}

// After unpairing, the kicked publisher's last samples open nothing; a new
// publisher opens a session at once.
func TestSessionRecorderUnpairNoPhantom(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "src1"))
	h.feed(time.Second, 10*time.Second, sessGrew(sessPathA, "src1"))

	h.now = sessAt(10500 * time.Millisecond)
	h.srv.sessionEnded(sessPathA, "unpaired")
	h.drain()
	if got := h.oneRow("unpaired"); got.EndReason != "unpaired" || !got.EndedAt.Equal(sessAt(10*time.Second)) {
		t.Fatalf("row = %+v, want unpaired ended at t0+10s", got)
	}

	h.feed(11*time.Second, 15*time.Second, sessGrew(sessPathA, "src1"))
	if rows := h.rows(); len(rows) != 1 {
		t.Fatalf("old publisher's samples: rows = %+v, want 1", rows)
	}
	h.sample(sessAt(16*time.Second), sessGrew(sessPathA, "src2"))
	rows := h.rows()
	if len(rows) != 2 || !rows[1].StartedAt.Equal(sessAt(16*time.Second)) || !rows[1].EndedAt.IsZero() {
		t.Fatalf("new publisher: rows = %+v, want a second session open from t0+16s", rows)
	}
}

// Deleting the stream ends its open session without the stream id; the
// path, now without a stream, opens nothing.
func TestSessionRecorderStreamDeleted(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "src1"))
	h.feed(time.Second, 10*time.Second, sessGrew(sessPathA, "src1"))

	h.now = sessAt(10500 * time.Millisecond)
	delete(fs.sessionStreams, sessPathA)
	h.srv.sessionDeleted(sessPathA)
	h.drain()
	want := usage.Session{
		Path: sessPathA, TeamID: usageTeam, Kind: "device", Protocol: "rtsp",
		StartedAt: sessAt(time.Second), LastAliveAt: sessAt(10 * time.Second),
		EndedAt: sessAt(10 * time.Second), EndReason: "stream_deleted",
		InstallID: usageInstall, AppVersion: "1.11.0", AppVersionCode: 41,
	}
	got := h.oneRow("deleted")
	want.ID = got.ID
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("row = %+v, want %+v", got, want)
	}

	h.feed(11*time.Second, 20*time.Second, sessGrew(sessPathA, "src2"))
	if snap := fs.sessionSnapshot(); len(snap.rows) != 1 || snap.lookupCalls[sessPathA] != 2 {
		t.Fatalf("live path without a stream: rows %+v, lookups %d; want 1 row and 2 lookups", snap.rows, snap.lookupCalls[sessPathA])
	}
}

func TestSessionRecorderResumesAfterRestart(t *testing.T) {
	r1 := usage.Session{
		ID: "r1", Path: sessPathA, StreamID: streamA, TeamID: usageTeam, Kind: "device", Protocol: "rtsp",
		StartedAt: sessT0.Add(-10 * time.Minute), LastAliveAt: sessT0.Add(-5 * time.Second),
	}
	fs := &fakeStore{
		sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA},
		sessionRows:    map[string]usage.Session{"r1": r1},
		openAtStart:    []usage.Session{r1},
	}
	h := newSessionHarness(t, fs)

	h.sample(sessT0, sessAlive(sessPathA, "src1")) // first sight after the restart: no growth
	h.warned("INFO stream sessions resumed count=1")
	h.feed(time.Second, 30*time.Second, sessGrew(sessPathA, "src1"))

	want := r1
	want.LastAliveAt = sessAt(25 * time.Second) // 30 s past the stored t0-5s
	if got := h.oneRow("resumed"); !reflect.DeepEqual(got, want) {
		t.Fatalf("row = %+v, want %+v", got, want)
	}
	if n := fs.sessionSnapshot().lookupCalls[sessPathA]; n != 0 {
		t.Fatalf("lookups = %d, want 0 (the session was adopted)", n)
	}
}

// A failed save stops the round and saving pauses for 10 s; the sessions
// are saved afterwards with their original start.
func TestSessionRecorderStoreOutage(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{
		sessPathA: sessStreamA,
		sessPathB: {StreamID: streamB, Kind: "external"},
	}}
	h := newSessionHarness(t, fs)
	both := func(o func(path, src string) usage.PathObservation) []usage.PathObservation {
		return []usage.PathObservation{o(sessPathA, "src1"), o(sessPathB, "src2")}
	}
	h.sample(sessT0, both(sessAlive)...)

	fs.saveErr = errors.New("database is down")
	h.sample(sessAt(time.Second), both(sessGrew)...)
	h.warned("WARN stream session save failed path=s-aaa111 err=database is down")
	const calls = 4 // load, two lookups, one save
	if snap := fs.sessionSnapshot(); len(snap.rows) != 0 || snap.calls != calls {
		t.Fatalf("failed save: rows %+v, store calls %d; want none and %d", snap.rows, snap.calls, calls)
	}
	fs.saveErr = nil
	h.feed(2*time.Second, 10*time.Second, both(sessGrew)...)
	if snap := fs.sessionSnapshot(); len(snap.rows) != 0 || snap.calls != calls {
		t.Fatalf("within 10 s of the failure: rows %+v, store calls %d; want none and %d", snap.rows, snap.calls, calls)
	}

	h.sample(sessAt(11*time.Second), both(sessGrew)...)
	rows := h.rows()
	if len(rows) != 2 {
		t.Fatalf("10 s after the failure: rows = %+v, want 2", rows)
	}
	for _, got := range rows {
		if !got.StartedAt.Equal(sessAt(time.Second)) || !got.LastAliveAt.Equal(sessAt(11*time.Second)) || !got.EndedAt.IsZero() {
			t.Fatalf("row = %+v, want open, started at t0+1s, alive at t0+11s", got)
		}
	}
}

// Until the open sessions are loaded, samples count as a gap and events are
// dropped; loading is retried after sessionRetryAfter, with the stale limit
// still 60 s before the recorder started.
func TestSessionRecorderLoadRetry(t *testing.T) {
	fs := &fakeStore{
		sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA},
		usageErr:       errors.New("database is down"),
	}
	h := newSessionHarness(t, fs)

	h.sample(sessT0, sessGrew(sessPathA, "src1"))
	h.warned("WARN stream sessions load failed err=database is down")
	h.now = sessAt(500 * time.Millisecond)
	h.srv.sessionStopped(sessPathB, "device_stop", sessT0)
	h.drain()
	h.warned("WARN stream session event dropped: open sessions not loaded event=stopped path=s-bbb222")
	h.feed(time.Second, 9*time.Second, sessGrew(sessPathA, "src1"))
	snap := fs.sessionSnapshot()
	if snap.prepareCalls != 1 || snap.calls != 1 || len(snap.rows) != 0 || len(snap.lateStops) != 0 {
		t.Fatalf("before the retry: %+v; want one PrepareOpenSessions call and nothing else", snap)
	}

	fs.usageErr = nil
	h.sample(sessAt(10*time.Second), sessGrew(sessPathA, "src1"))
	snap = fs.sessionSnapshot()
	if snap.prepareCalls != 2 || !snap.prepareStaleBefore.Equal(sessAt(-60*time.Second)) {
		t.Fatalf("retry: PrepareOpenSessions calls = %d, staleBefore = %v; want 2, t0-60s", snap.prepareCalls, snap.prepareStaleBefore)
	}
	if got := h.oneRow("loaded"); !got.StartedAt.Equal(sessAt(10 * time.Second)) {
		t.Fatalf("row = %+v, want started at t0+10s", got)
	}
}

func TestSessionRecorderReportBeforeOpen(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{
		sessPathA: sessStreamA,
		sessPathB: {StreamID: streamB, Kind: "external"},
	}}
	h := newSessionHarness(t, fs)
	yes := true

	h.srv.sessionReported(sessPathA, "usb_grabber", &yes)
	h.drain()
	h.sample(sessAt(60*time.Second), sessAlive(sessPathA, "src1"))
	h.sample(sessAt(61*time.Second), sessGrew(sessPathA, "src1"))
	got := h.oneRow("reported before the start")
	if got.Source != "usb_grabber" || got.LocalRecording == nil || !*got.LocalRecording {
		t.Fatalf("row = %+v, want usb_grabber with local recording", got)
	}

	// The report is dated when the handler queued it, not when the recorder
	// got to it: queued at t0, handled with a start 121 s later, it is too old.
	h.now = sessT0
	h.srv.sessionReported(sessPathB, "screen", &yes)
	h.sample(sessAt(121*time.Second), sessGrew(sessPathB, "src9"))
	rows := h.rows()
	if len(rows) != 2 || rows[1].Path != sessPathB || rows[1].Source != "" || rows[1].LocalRecording != nil {
		t.Fatalf("rows = %+v, want the s-bbb222 session without a source", rows)
	}
}

// A failed sample makes the next one a gap: the outage does not count
// towards the 60 s of silence.
func TestSessionRecorderGapAfterFailure(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "src1"))
	h.feed(time.Second, 10*time.Second, sessGrew(sessPathA, "src1"))

	for range 90 {
		h.rec.failed()
	}
	h.feed(101*time.Second, 160*time.Second, sessDead(sessPathA, "src1"))
	if got := h.oneRow("59 s of silence after the outage"); !got.EndedAt.IsZero() {
		t.Fatalf("row = %+v, want open", got)
	}
	h.sample(sessAt(161*time.Second), sessDead(sessPathA, "src1"))
	if got := h.oneRow("60 s of silence"); got.EndReason != "no_signal" || !got.EndedAt.Equal(sessAt(10*time.Second)) {
		t.Fatalf("row = %+v, want no_signal ended at t0+10s", got)
	}
}

// A panic while an item is handled loses that item only: it is logged, the
// recorder goes on, and the time up to the next sample counts as a gap.
func TestSessionRecorderSurvivesPanic(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "src1"))
	h.feed(time.Second, 10*time.Second, sessGrew(sessPathA, "src1"))
	h.feed(11*time.Second, 40*time.Second, sessDead(sessPathA, "src1")) // 30 s of silence

	fs.sessionPanic = "store exploded"
	h.srv.sessionStopped(sessPathB, "device_stop", sessAt(40*time.Second)) // reaches LateStopReport
	h.rec.handleItem(context.Background(), <-h.rec.items)
	h.warned("WARN stream session item failed item=stopped panic=store exploded")
	fs.sessionPanic = nil

	h.feed(100*time.Second, 129*time.Second, sessDead(sessPathA, "src1"))
	if got := h.oneRow("59 s of silence around the panic"); !got.EndedAt.IsZero() {
		t.Fatalf("row = %+v, want open", got)
	}
	h.sample(sessAt(130*time.Second), sessDead(sessPathA, "src1"))
	if got := h.oneRow("60 s of silence"); got.EndReason != "no_signal" || !got.EndedAt.Equal(sessAt(10*time.Second)) {
		t.Fatalf("row = %+v, want no_signal ended at t0+10s", got)
	}
}

// Dropped events are logged per kind: the first drop at once, later ones in
// one line a minute with their number, the last batch by the worker.
func TestSessionRecorderEventDropWarnings(t *testing.T) {
	t.Run("queue full", func(t *testing.T) {
		logs := &recordHandler{}
		rec := newSessionRecorder(&fakeStore{}, slog.New(logs))
		now := sessT0
		rec.now = func() time.Time { return now }
		srv := &server{sessions: rec}
		for range sessionQueueSize {
			rec.items <- sessionItem{kind: kindSample, at: sessT0}
		}

		srv.sessionStopped(sessPathA, "device_stop", sessT0)
		srv.sessionEnded(sessPathA, "unpaired")
		now = sessAt(30 * time.Second)
		srv.sessionStopped(sessPathA, "device_stop", sessT0)
		srv.sessionStopped(sessPathB, "device_stop", sessT0)
		first := []string{
			"WARN stream session event dropped: queue full event=stopped path=s-aaa111",
			"WARN stream session event dropped: queue full event=ended path=s-aaa111",
		}
		if got := logs.take(); !reflect.DeepEqual(got, first) {
			t.Fatalf("logs = %q, want %q", got, first)
		}
		now = sessAt(59 * time.Second)
		rec.logHeldWarnings()
		if got := logs.take(); len(got) != 0 {
			t.Fatalf("within a minute: logs = %q, want none", got)
		}
		now = sessAt(60 * time.Second)
		rec.logHeldWarnings()
		want := []string{"WARN stream session event dropped: queue full event=stopped path=s-bbb222 dropped=2"}
		if got := logs.take(); !reflect.DeepEqual(got, want) {
			t.Fatalf("a minute after the first: logs = %q, want %q", got, want)
		}
		rec.logHeldWarnings()
		if got := logs.take(); len(got) != 0 {
			t.Fatalf("nothing held: logs = %q, want none", got)
		}
	})

	t.Run("open sessions not loaded", func(t *testing.T) {
		fs := &fakeStore{usageErr: errors.New("database is down")}
		h := newSessionHarness(t, fs)
		h.sample(sessT0, sessAlive(sessPathA, "src1"))
		h.warned("WARN stream sessions load failed")
		for range 3 {
			h.srv.sessionStopped(sessPathA, "device_stop", sessT0)
		}
		h.drain()
		want := []string{"WARN stream session event dropped: open sessions not loaded event=stopped path=s-aaa111"}
		if got := h.logs.take(); !reflect.DeepEqual(got, want) {
			t.Fatalf("logs = %q, want %q", got, want)
		}
		h.now = sessAt(60 * time.Second)
		h.rec.logHeldWarnings()
		want = []string{"WARN stream session event dropped: open sessions not loaded event=stopped path=s-aaa111 dropped=2"}
		if got := h.logs.take(); !reflect.DeepEqual(got, want) {
			t.Fatalf("a minute later: logs = %q, want %q", got, want)
		}
	})

	t.Run("worker logs the last batch", func(t *testing.T) {
		var logs lockedBuffer
		rec := newSessionRecorder(&fakeStore{}, slog.New(slog.NewTextHandler(&logs, nil)))
		var mu sync.Mutex
		now := sessT0
		rec.now = func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		rec.warnEvery = time.Millisecond
		srv := &server{sessions: rec}
		for range sessionQueueSize {
			rec.items <- sessionItem{kind: kindSample, at: sessT0}
		}
		srv.sessionDeleted(sessPathA)
		srv.sessionDeleted(sessPathB)
		if strings.Contains(logs.String(), "path=s-bbb222") {
			t.Fatalf("the second drop within a minute was logged at once:\n%s", logs.String())
		}
		mu.Lock()
		now = sessAt(time.Minute)
		mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go rec.run(ctx)
		deadline := time.Now().Add(2 * time.Second)
		for !strings.Contains(logs.String(), `msg="stream session event dropped: queue full" event=deleted path=s-bbb222`) {
			if time.Now().After(deadline) {
				t.Fatalf("no line for the held drop within 2 s:\n%s", logs.String())
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
}

// A full queue drops samples (remembered as a gap, one warning per stall)
// and events (a warning each), never blocking.
func TestSessionRecorderQueue(t *testing.T) {
	logs := &recordHandler{}
	rec := newSessionRecorder(&fakeStore{}, slog.New(logs))
	srv := &server{sessions: rec}
	within := func(what string, fn func()) {
		t.Helper()
		done := make(chan struct{})
		go func() {
			fn()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatalf("%s blocked on a full queue", what)
		}
	}

	for range sessionQueueSize {
		rec.sample(sessT0, nil)
	}
	if rec.missed.Load() || len(logs.take()) != 0 {
		t.Fatal("queue just full: missed or warned")
	}
	within("sample", func() { rec.sample(sessAt(time.Second), nil) })
	within("sample", func() { rec.sample(sessAt(2*time.Second), nil) })
	if !rec.missed.Load() {
		t.Fatal("dropped samples: missed = false, want true")
	}
	within("stop event", func() { srv.sessionStopped(sessPathA, "device_stop", sessT0) })
	want := []string{
		"WARN stream session sample dropped: queue full queue=256",
		"WARN stream session event dropped: queue full event=stopped path=s-aaa111",
	}
	if got := logs.take(); !reflect.DeepEqual(got, want) {
		t.Fatalf("logs = %q, want %q", got, want)
	}

	for range sessionQueueSize {
		<-rec.items
	}
	rec.sample(sessAt(3*time.Second), nil)
	rec.sample(sessAt(4*time.Second), nil)
	if a, b := <-rec.items, <-rec.items; !a.gap || b.gap || rec.missed.Load() {
		t.Fatalf("after the drops: gaps %v, %v, missed %v; want true, false, false", a.gap, b.gap, rec.missed.Load())
	}
}

// Every store call of the recorder runs under sessionStoreTimeout.
func TestSessionRecorderStoreCallsBounded(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "src1"))
	h.feed(time.Second, 3*time.Second, sessGrew(sessPathA, "src1"))
	h.srv.sessionStopped(sessPathA, "device_stop", sessAt(3*time.Second))
	h.srv.sessionStopped(sessPathA, "device_stop", sessAt(3*time.Second))
	h.drain()

	snap := fs.sessionSnapshot()
	if snap.calls != 5 || len(snap.deadlines) != 5 { // load, lookup, save open, save closed, late stop
		t.Fatalf("session store calls = %d, deadlines %v; want 5", snap.calls, snap.deadlines)
	}
	for i, left := range snap.deadlines {
		if left <= 4*time.Second || left > sessionStoreTimeout {
			t.Fatalf("call %d: deadline in %v, want about %v", i, left, sessionStoreTimeout)
		}
	}
}

func TestSessionRecorderOffWithoutStatsLocation(t *testing.T) {
	srv, _ := newServer(testConfig(), &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if srv.sessions != nil || srv.live.onSample != nil || srv.live.onFailure != nil {
		t.Fatal("session recorder or liveness hooks set without StatsLocation")
	}
	srv.sessionStopped(sessPathA, "device_stop", time.Now())
	srv.sessionEnded(sessPathA, "unpaired")
	srv.sessionDeleted(sessPathA)
	srv.sessionReported(sessPathA, "screen", nil)

	srv, _ = newUsageServer(t, &fakeStore{})
	if srv.sessions == nil || srv.live.onSample == nil || srv.live.onFailure == nil {
		t.Fatal("statistics on: session recorder or liveness hooks missing")
	}
}

// Through New: the liveness loop feeds the recorder, whose worker opens and
// saves the session of a path whose counter grows.
func TestSessionRecorderEndToEnd(t *testing.T) {
	f, mtx := newFakeLivenessMTX(t, livenessRoutePathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":8195}]}`)
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{"s-aaaaaa": sessStreamA}}
	cfg := testConfig()
	cfg.MediaMTXAPIURL = mtx.URL
	cfg.StatsLocation = warsawLocation(t)
	New(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	deadline := time.Now().Add(5 * time.Second)
	for counter := 8195; time.Now().Before(deadline); counter += 100 {
		f.sessions.Store(`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":` + strconv.Itoa(counter) + `}]}`)
		if rows := fs.sessionSnapshot().rows; len(rows) == 1 {
			if r := rows[0]; r.Path != "s-aaaaaa" || r.Protocol != "webrtc" || r.StreamID != streamA || !r.EndedAt.IsZero() {
				t.Fatalf("row = %+v, want an open webrtc session of s-aaaaaa", r)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no session saved within 5 s: %+v", fs.sessionSnapshot())
}

// queuedSessionEvents takes every queued handler event off srv's recorder,
// skipping liveness samples.
func queuedSessionEvents(srv *server) []sessionItem {
	var out []sessionItem
	for {
		select {
		case it := <-srv.sessions.items:
			if it.kind != kindSample {
				out = append(out, it)
			}
		default:
			return out
		}
	}
}

func TestMeStateQueuesSourceReport(t *testing.T) {
	fs := &fakeStore{stateFound: true, stateRef: store.DeviceRef{StreamPath: sessPathA, TeamID: strPtr(usageTeam)}}
	srv, h := newUsageServer(t, fs)
	device := map[string]string{"Authorization": "Bearer " + strings.Repeat("q", 48)}
	plain := doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil, device)
	if plain.Code != http.StatusOK {
		t.Fatalf("plain state: status = %d, want 200", plain.Code)
	}
	state := func(query string) {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state"+query, nil, device)
		if rec.Code != http.StatusOK || rec.Body.String() != plain.Body.String() {
			t.Fatalf("%q: %d %q, want 200 %q", query, rec.Code, rec.Body.String(), plain.Body.String())
		}
	}
	yes, no := true, false
	cases := []struct {
		query string
		want  []sessionItem
	}{
		{"", nil},
		{"?source=usb_grabber&local_recording=1", []sessionItem{{kind: kindReported, path: sessPathA, source: "usb_grabber", localRecording: &yes}}},
		{"?local_recording=0", []sessionItem{{kind: kindReported, path: sessPathA, localRecording: &no}}},
		{"?source=screen", []sessionItem{{kind: kindReported, path: sessPathA, source: "screen"}}},
		{"?source=hdmi&local_recording=yes", nil},
	}
	for _, tc := range cases {
		before := time.Now()
		state(tc.query)
		got := queuedSessionEvents(srv)
		for i := range got {
			if got[i].at.Before(before) || got[i].at.After(time.Now()) {
				t.Fatalf("%q: report dated %v, want the request time", tc.query, got[i].at)
			}
			got[i].at = time.Time{}
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%q: queued %+v, want %+v", tc.query, got, tc.want)
		}
	}
}

func TestMeStoppedQueuesSessionStop(t *testing.T) {
	fs := &fakeStore{stopFound: true, stopRef: store.DeviceRef{StreamPath: sessPathA, TeamID: strPtr(usageTeam)}}
	srv, h := newUsageServer(t, fs)
	device := map[string]string{"Authorization": "Bearer " + strings.Repeat("q", 48)}
	stopped := func(elapsed int, wantCode int) []sessionItem {
		t.Helper()
		rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/me/stopped",
			map[string]any{"reason": "device_stop", "elapsed_ms": elapsed}, device)
		if rec.Code != wantCode {
			t.Fatalf("elapsed_ms %d: status = %d, want %d", elapsed, rec.Code, wantCode)
		}
		return queuedSessionEvents(srv)
	}

	before := time.Now()
	got := stopped(140, http.StatusNoContent)
	after := time.Now()
	if len(got) != 1 || got[0].kind != kindStopped || got[0].path != sessPathA || got[0].reason != "device_stop" {
		t.Fatalf("queued %+v, want one stop of %s, device_stop", got, sessPathA)
	}
	if at := got[0].at; at.Before(before.Add(-140*time.Millisecond)) || at.After(after.Add(-140*time.Millisecond)) {
		t.Fatalf("stoppedAt %v, want 140 ms before the request (%v … %v)", at, before, after)
	}
	if got := stopped(600001, http.StatusNoContent); len(got) != 0 {
		t.Fatalf("report too old: queued %+v, want nothing", got)
	}
	fs.stopFound = false
	if got := stopped(0, http.StatusUnauthorized); len(got) != 0 {
		t.Fatalf("unknown token: queued %+v, want nothing", got)
	}
}

func TestUnpairQueuesSessionEnd(t *testing.T) {
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}
	fs := &fakeStore{deleteFound: true, unpairPath: sessPathA}
	srv, h := newUsageServer(t, fs)
	if rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/devices/"+streamA, nil, admin); rec.Code != http.StatusNoContent {
		t.Fatalf("unpair: status = %d, want 204", rec.Code)
	}
	want := []sessionItem{{kind: kindEnded, path: sessPathA, reason: "unpaired"}}
	if got := queuedSessionEvents(srv); !reflect.DeepEqual(got, want) {
		t.Fatalf("queued %+v, want %+v", got, want)
	}

	srv, h = newUsageServer(t, &fakeStore{unpairPath: sessPathA})
	if rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/devices/"+streamA, nil, admin); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown device: status = %d, want 404", rec.Code)
	}
	if got := queuedSessionEvents(srv); len(got) != 0 {
		t.Fatalf("unknown device: queued %+v, want nothing", got)
	}

}

// Pairing a new phone to a stream that is live ends its session as unpaired;
// pairing to an offline stream, or without a fresh liveness sample, ends
// none.
func TestPairQueuesSessionEnd(t *testing.T) {
	pair := func(t *testing.T, path, mtxURL string, wantStats int) []sessionItem {
		t.Helper()
		fs := &fakeStore{redeemStream: store.Stream{ID: streamA, Name: "Desk 1", Path: path, PublishUser: path, PublishPass: "PW"}}
		srv, h := newUsageServer(t, fs, func(c *config.Config) {
			if mtxURL != "" {
				c.MediaMTXAPIURL = mtxURL
			}
		})
		warmLiveness(t, h, wantStats)
		if rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "483920"}, nil); rec.Code != http.StatusOK {
			t.Fatalf("pair: status = %d, want 200", rec.Code)
		}
		return queuedSessionEvents(srv)
	}
	_, mtx := newFakeLivenessMTX(t, livenessRoutePathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":8195}]}`)

	want := []sessionItem{{kind: kindRepaired, path: "s-aaaaaa"}}
	if got := pair(t, "s-aaaaaa", mtx.URL, http.StatusOK); !reflect.DeepEqual(got, want) {
		t.Fatalf("live: queued %+v, want %+v", got, want)
	}
	if got := pair(t, "s-bbbbbb", mtx.URL, http.StatusOK); len(got) != 0 {
		t.Fatalf("offline: queued %+v, want nothing", got)
	}
	if got := pair(t, "s-aaaaaa", "", http.StatusServiceUnavailable); len(got) != 0 {
		t.Fatalf("MediaMTX down: queued %+v, want nothing", got)
	}
}

// Re-pairing a live stream: the old device's session ends as unpaired, and
// the next growing sample of the same publisher (the re-paired phone still
// publishing) opens a session with the new device's installation.
func TestSessionRecorderRepair(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "old"))
	h.feed(time.Second, 10*time.Second, sessGrew(sessPathA, "old"))

	newDevice := sessStreamA
	newDevice.InstallID, newDevice.AppVersion, newDevice.AppVersionCode = "9e8d7c6b-5a49-4382-a716-1f2e3d4c5b6a", "1.12.0", 42
	fs.usageMu.Lock()
	fs.sessionStreams[sessPathA] = newDevice
	fs.usageMu.Unlock()
	h.now = sessAt(10500 * time.Millisecond)
	h.srv.sessionRepaired(sessPathA)
	h.drain()
	h.feed(11*time.Second, 12*time.Second, sessGrew(sessPathA, "old"))

	rows := h.rows()
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2", rows)
	}
	if r := rows[0]; r.EndReason != "unpaired" || !r.EndedAt.Equal(sessAt(10*time.Second)) || r.InstallID != usageInstall {
		t.Fatalf("old device's session = %+v, want unpaired at t0+10s, installation %s", r, usageInstall)
	}
	if r := rows[1]; !r.StartedAt.Equal(sessAt(11*time.Second)) || !r.EndedAt.IsZero() ||
		r.InstallID != newDevice.InstallID || r.AppVersion != "1.12.0" || r.AppVersionCode != 42 {
		t.Fatalf("new device's session = %+v, want open from t0+11s with installation %s 1.12.0 (42)", r, newDevice.InstallID)
	}
}

// newUsageZitadelServer is newZitadelTestServer with statistics on, through
// newServer (the recorder's worker does not run).
func newUsageZitadelServer(t *testing.T, fs *fakeStore) (*server, http.Handler, *authtest.Issuer) {
	t.Helper()
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = ""
	cfg.StatsLocation = warsawLocation(t)
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	srv, h := newServer(cfg, fs, v, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return srv, h, iss
}

func TestDeleteStreamQueuesSessionDelete(t *testing.T) {
	want := []sessionItem{{kind: kindDeleted, path: sessPathA}}

	t.Run("admin", func(t *testing.T) {
		admin := map[string]string{"Authorization": "Bearer test-admin-token"}
		st := store.Stream{ID: streamA, Name: "Desk 1", Path: sessPathA}
		srv, h := newUsageServer(t, &fakeStore{deleteFound: true, streamByPath: map[string]store.Stream{sessPathA: st}})
		if rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/streams/"+streamA, nil, admin); rec.Code != http.StatusNoContent {
			t.Fatalf("delete: status = %d, want 204", rec.Code)
		}
		if got := queuedSessionEvents(srv); !reflect.DeepEqual(got, want) {
			t.Fatalf("queued %+v, want %+v", got, want)
		}

		srv, h = newUsageServer(t, &fakeStore{streamByPath: map[string]store.Stream{sessPathA: st}})
		if rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/streams/"+streamA, nil, admin); rec.Code != http.StatusNotFound {
			t.Fatalf("store says not found: status = %d, want 404", rec.Code)
		}
		if got := queuedSessionEvents(srv); len(got) != 0 {
			t.Fatalf("not deleted: queued %+v, want nothing", got)
		}
	})

	t.Run("lead", func(t *testing.T) {
		fs := leadFixture()
		fs.deleteFound = true
		srv, h, iss := newUsageZitadelServer(t, fs)
		tok := func(sub string) map[string]string {
			return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: sub})}
		}
		url := "/api/v1/teams/" + teamAID + "/streams/" + streamA
		if rec := doJSON(t, h, http.MethodDelete, url, nil, tok("member-1")); rec.Code != http.StatusForbidden {
			t.Fatalf("member: status = %d, want 403", rec.Code)
		}
		if got := queuedSessionEvents(srv); len(got) != 0 {
			t.Fatalf("forbidden: queued %+v, want nothing", got)
		}
		if rec := doJSON(t, h, http.MethodDelete, url, nil, tok("lead-1")); rec.Code != http.StatusNoContent {
			t.Fatalf("lead: status = %d, want 204", rec.Code)
		}
		if got := queuedSessionEvents(srv); !reflect.DeepEqual(got, want) {
			t.Fatalf("queued %+v, want %+v", got, want)
		}
	})
}

// sessionHandlerFixture is a store on which every handler that queues a
// session event, and the publish hook, succeeds for stream A (s-aaa111) of
// team A, led by lead-1.
func sessionHandlerFixture() *fakeStore {
	fs := leadFixture()
	sA := fs.streamByPath[sessPathA]
	sA.PublishUser, sA.PublishPass = sessPathA, "pubsecret"
	fs.streamByPath[sessPathA] = sA
	ref := store.DeviceRef{StreamPath: sessPathA, TeamID: strPtr(teamAID)}
	fs.stateFound, fs.stateRef = true, ref
	fs.stopFound, fs.stopRef = true, ref
	fs.deleteFound, fs.unpairPath = true, sessPathA
	return fs
}

// checkSessionHandlerAnswers sends the state poll with a source report, the
// stop report, unpairing, both stream deletes and a publish to h and to a
// server without statistics: each answer comes within 1 s and matches.
func checkSessionHandlerAnswers(t *testing.T, h http.Handler, iss *authtest.Issuer) {
	t.Helper()
	ref, refIss := newZitadelTestServer(t, sessionHandlerFixture())
	device := map[string]string{"Authorization": "Bearer " + strings.Repeat("q", 48)}
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}
	lead := func(iss *authtest.Issuer) map[string]string {
		return map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}
	}
	calls := []struct {
		name, method, path string
		body               any
		headers            func(*authtest.Issuer) map[string]string
		status             int
	}{
		{"state poll", http.MethodGet, "/api/v1/devices/me/state?source=screen&local_recording=1", nil,
			func(*authtest.Issuer) map[string]string { return device }, http.StatusOK},
		{"stop report", http.MethodPost, "/api/v1/devices/me/stopped", map[string]any{"reason": "device_stop", "elapsed_ms": 140},
			func(*authtest.Issuer) map[string]string { return device }, http.StatusNoContent},
		{"unpair", http.MethodDelete, "/api/v1/admin/devices/" + streamA, nil,
			func(*authtest.Issuer) map[string]string { return admin }, http.StatusNoContent},
		{"admin stream delete", http.MethodDelete, "/api/v1/admin/streams/" + streamA, nil,
			func(*authtest.Issuer) map[string]string { return admin }, http.StatusNoContent},
		{"lead stream delete", http.MethodDelete, "/api/v1/teams/" + teamAID + "/streams/" + streamA, nil, lead, http.StatusNoContent},
		{"publish", http.MethodPost, "/api/v1/mediamtx/auth",
			map[string]any{"user": sessPathA, "password": "pubsecret", "action": "publish", "path": sessPathA, "protocol": "rtsp"},
			func(*authtest.Issuer) map[string]string { return nil }, http.StatusOK},
	}
	for _, c := range calls {
		want := httptest.NewRecorder()
		ref.ServeHTTP(want, buildRequest(t, c.method, c.path, c.body, c.headers(refIss)))
		got := serveWithin(t, h, buildRequest(t, c.method, c.path, c.body, c.headers(iss)))
		if got.Code != c.status || got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Fatalf("%s: %d %q, want %d %q", c.name, got.Code, got.Body.String(), want.Code, want.Body.String())
		}
	}
}

// With the recorder's queue full, every handler that queues a session event
// answers at once and as without statistics; the events are dropped.
func TestSessionQueueFullNeverBlocksHandlers(t *testing.T) {
	fs := sessionHandlerFixture()
	srv, h, iss := newUsageZitadelServer(t, fs)
	var logs lockedBuffer
	srv.sessions.log = slog.New(slog.NewTextHandler(&logs, nil))
	for len(srv.sessions.items) < cap(srv.sessions.items) {
		srv.sessions.items <- sessionItem{kind: kindSample, at: sessT0}
	}

	checkSessionHandlerAnswers(t, h, iss)
	if n := len(srv.sessions.items); n != sessionQueueSize {
		t.Fatalf("queue holds %d items, want %d", n, sessionQueueSize)
	}
	for _, ev := range []string{"event=reported", "event=stopped", "event=ended", "event=deleted"} {
		if !strings.Contains(logs.String(), `msg="stream session event dropped: queue full" `+ev) {
			t.Fatalf("no drop warning with %s:\n%s", ev, logs.String())
		}
	}
	if n := fs.usageSnapshot().calls(); n != 0 {
		t.Fatalf("statistics calls = %d, want 0", n)
	}
}

// With the recorder's worker running against a hanging or failing store,
// every handler that queues a session event answers at once and as without
// statistics.
func TestSessionStoreFaultsNeverChangeAnswers(t *testing.T) {
	run := func(t *testing.T, fs *fakeStore) *server {
		t.Helper()
		srv, h, iss := newUsageZitadelServer(t, fs)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go srv.sessions.run(ctx)
		checkSessionHandlerAnswers(t, h, iss)
		return srv
	}

	t.Run("store hangs", func(t *testing.T) {
		fs := sessionHandlerFixture()
		block := make(chan struct{})
		fs.usageBlock = block
		t.Cleanup(func() { close(block) })
		run(t, fs)
		deadline := time.Now().Add(time.Second)
		for fs.sessionSnapshot().calls == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if snap := fs.sessionSnapshot(); snap.calls != 1 || snap.prepareCalls != 1 {
			t.Fatalf("session store calls = %d (%d loads), want the worker stuck in its first load", snap.calls, snap.prepareCalls)
		}
	})

	t.Run("store fails", func(t *testing.T) {
		fs := sessionHandlerFixture()
		fs.usageErr = errors.New("database is down")
		srv := run(t, fs)
		deadline := time.Now().Add(time.Second)
		for len(srv.sessions.items) > 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if snap := fs.sessionSnapshot(); snap.prepareCalls != 1 || len(snap.rows) != 0 || len(snap.lateStops) != 0 {
			t.Fatalf("after the events: %+v; want one failed load and nothing written", snap)
		}
	})
}

// The publish hook makes no statistics call and queues nothing.
func TestMediaMTXAuthMakesNoUsageCalls(t *testing.T) {
	fs := &fakeStore{streamByPath: map[string]store.Stream{
		sessPathA: {ID: streamA, Path: sessPathA, PublishUser: sessPathA, PublishPass: "pubsecret"},
	}}
	srv, h := newUsageServer(t, fs)
	rec := doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth", map[string]any{
		"user": sessPathA, "password": "pubsecret", "action": "publish", "path": sessPathA, "protocol": "rtsp",
	}, appHeaders(usageInstall))
	if rec.Code != http.StatusOK {
		t.Fatalf("publish: status = %d, want 200", rec.Code)
	}
	if !reflect.DeepEqual(fs.published, []string{sessPathA}) {
		t.Fatalf("published = %v, want [%s]", fs.published, sessPathA)
	}
	waitUsage(t, srv)
	if n := len(srv.sessions.items); n != 0 {
		t.Fatalf("session queue holds %d items, want 0", n)
	}
	if u, s := fs.usageSnapshot(), fs.sessionSnapshot(); u.calls() != 0 || s.calls != 0 || s.prepareCalls != 0 || len(s.lookupCalls) != 0 {
		t.Fatalf("statistics calls: usage %+v, sessions %+v; want none", u, s)
	}
}

// A session opened right after a re-pair, before the new device row has its
// app fields, opens without an installation and without warnings.
func TestSessionRecorderRepairBeforeDeviceInfo(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "old"))
	h.feed(time.Second, 10*time.Second, sessGrew(sessPathA, "old"))

	fs.usageMu.Lock()
	fs.sessionStreams[sessPathA] = usage.SessionStream{StreamID: streamA, TeamID: usageTeam, Kind: "device"}
	fs.usageMu.Unlock()
	h.now = sessAt(10500 * time.Millisecond)
	h.srv.sessionRepaired(sessPathA)
	h.drain()
	h.sample(sessAt(11*time.Second), sessGrew(sessPathA, "old"))

	rows := h.rows()
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2", rows)
	}
	if r := rows[0]; r.EndReason != "unpaired" || !r.EndedAt.Equal(sessAt(10*time.Second)) || r.InstallID != usageInstall {
		t.Fatalf("old device's session = %+v, want unpaired at t0+10s, installation %s", r, usageInstall)
	}
	if r := rows[1]; !r.StartedAt.Equal(sessAt(11*time.Second)) || !r.EndedAt.IsZero() ||
		r.StreamID != streamA || r.Kind != "device" || r.InstallID != "" || r.AppVersion != "" || r.AppVersionCode != 0 {
		t.Fatalf("new device's session = %+v, want open from t0+11s on %s without installation", r, streamA)
	}
	for _, l := range h.logs.take() {
		if strings.HasPrefix(l, "WARN") {
			t.Fatalf("logged %q, want no warning", l)
		}
	}
}

// blockStore makes the store's statistics calls wait for release (or their
// context).
func blockStore(fs *fakeStore) (release func()) {
	block := make(chan struct{})
	fs.usageMu.Lock()
	fs.usageBlock = block
	fs.usageMu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(block) }) }
}

// waitSessionCalls waits up to 2 s for the store's n-th session call.
func waitSessionCalls(t *testing.T, fs *fakeStore, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for fs.sessionSnapshot().calls < n {
		if time.Now().After(deadline) {
			t.Fatalf("session store calls = %d, want %d within 2 s", fs.sessionSnapshot().calls, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// openSaved opens a session on sessPathA at t0+1s, saved then, and keeps it
// growing to t0+to (under 30 s: the store still has t0+1s).
func (h *sessionHarness) openSaved(to time.Duration) {
	h.t.Helper()
	h.sample(sessT0, sessAlive(sessPathA, "src1"))
	h.feed(time.Second, to, sessGrew(sessPathA, "src1"))
	if got := h.oneRow("open"); !got.LastAliveAt.Equal(sessAt(time.Second)) {
		h.t.Fatalf("row = %+v, want last_alive_at t0+1s in the store", got)
	}
}

// drainNow saves an open session's current last_alive_at, which the 30 s rule
// had not written yet.
func TestSessionRecorderDrainSavesAliveAt(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.openSaved(20 * time.Second)

	if n := h.rec.drainNow(context.Background()); n != 0 {
		t.Fatalf("dropped = %d, want 0", n)
	}
	if got := h.oneRow("drained"); !got.LastAliveAt.Equal(sessAt(20*time.Second)) || !got.EndedAt.IsZero() {
		t.Fatalf("row = %+v, want open with last_alive_at t0+20s", got)
	}
}

// drainNow first applies what is queued: a stop report closes the session a
// queued sample kept alive.
func TestSessionRecorderDrainAppliesQueued(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.openSaved(10 * time.Second)
	h.now = sessAt(11 * time.Second)
	h.rec.sample(sessAt(11*time.Second), []usage.PathObservation{sessGrew(sessPathA, "src1")})
	h.srv.sessionStopped(sessPathA, "device_stop", sessAt(11*time.Second))

	if n := h.rec.drainNow(context.Background()); n != 0 {
		t.Fatalf("dropped = %d, want 0", n)
	}
	if got := h.oneRow("drained"); got.EndReason != "device_stop" || !got.EndedAt.Equal(sessAt(11*time.Second)) {
		t.Fatalf("row = %+v, want device_stop ended at t0+11s", got)
	}
}

// After a failed save the recorder pauses saving for sessionRetryAfter;
// drainNow saves anyway.
func TestSessionRecorderDrainIgnoresSaveBackoff(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.openSaved(10 * time.Second)
	fs.saveErr = errors.New("database is down")
	h.srv.sessionStopped(sessPathA, "device_stop", sessAt(10*time.Second))
	h.drain()
	h.warned("WARN stream session save failed path=s-aaa111 err=database is down")
	fs.saveErr = nil

	if n := h.rec.drainNow(context.Background()); n != 0 {
		t.Fatalf("dropped = %d, want 0", n)
	}
	if got := h.oneRow("drained"); got.EndReason != "device_stop" || !got.EndedAt.Equal(sessAt(10*time.Second)) {
		t.Fatalf("row = %+v, want device_stop ended at t0+10s", got)
	}
}

// A hanging store ends drainNow with its context: the rows not saved are
// dropped, and nothing is logged as failed.
func TestSessionRecorderDrainBounded(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{
		sessPathA: sessStreamA,
		sessPathB: {StreamID: streamB, Kind: "external"},
	}}
	h := newSessionHarness(t, fs)
	both := func(o func(path, src string) usage.PathObservation) []usage.PathObservation {
		return []usage.PathObservation{o(sessPathA, "src1"), o(sessPathB, "src2")}
	}
	h.sample(sessT0, both(sessAlive)...)
	h.feed(time.Second, 20*time.Second, both(sessGrew)...)
	if rows := h.rows(); len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2", rows)
	}
	h.logs.take()
	calls := fs.sessionSnapshot().calls
	t.Cleanup(blockStore(fs))

	ctx, cancel := context.WithCancel(context.Background())
	wait := startAsync(t, "drainNow", func() int { return h.rec.drainNow(ctx) })
	waitSessionCalls(t, fs, calls+1)
	cancel()
	if n := wait(); n != 2 {
		t.Fatalf("dropped = %d, want 2 (both rows)", n)
	}
	for _, l := range h.logs.take() {
		if strings.HasPrefix(l, "WARN") {
			t.Fatalf("logged %q, want no warning", l)
		}
	}
}

// drain hands the round to the running worker, which saves the open
// session's last_alive_at and returns.
func TestSessionRecorderDrainViaRun(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.openSaved(20 * time.Second)
	runCtx, stopRun := context.WithCancel(context.Background())
	t.Cleanup(stopRun)
	stopped := make(chan struct{})
	go func() {
		h.rec.run(runCtx)
		close(stopped)
	}()

	if n := startAsync(t, "drain", func() int { return h.rec.drain(context.Background()) })(); n != 0 {
		t.Fatalf("dropped = %d, want 0", n)
	}
	waitClosed(t, stopped, "worker returns after the drain")
	if got := h.oneRow("drained"); !got.LastAliveAt.Equal(sessAt(20 * time.Second)) {
		t.Fatalf("row = %+v, want last_alive_at t0+20s", got)
	}
}

// Before the open sessions are loaded, the last round neither loads nor
// applies anything: the queued events are dropped, the samples are not
// counted.
func TestSessionRecorderDrainNotLoaded(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.rec.sample(sessT0, []usage.PathObservation{sessGrew(sessPathA, "src1")})
	h.srv.sessionStopped(sessPathA, "device_stop", sessT0)
	h.srv.sessionEnded(sessPathB, "unpaired")
	wait := startAsync(t, "drain", func() int { return h.rec.drain(context.Background()) })
	waitUntil(t, "the drain request is pending", func() bool { return len(h.rec.drainReq) == 1 })
	stopped := startRecorder(t, h)

	if n := wait(); n != 2 {
		t.Fatalf("dropped = %d, want 2 (the events)", n)
	}
	waitClosed(t, stopped, "worker returns after the drain")
	if snap := fs.sessionSnapshot(); snap.calls != 0 || snap.prepareCalls != 0 {
		t.Fatalf("session store calls = %d (%d loads), want none", snap.calls, snap.prepareCalls)
	}
}

// Items queued while the last round saves: the event is dropped, the sample
// is not counted, and queueing never waits.
func TestSessionRecorderDrainArrivals(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.openSaved(20 * time.Second)
	calls := fs.sessionSnapshot().calls
	release := blockStore(fs)
	t.Cleanup(release)
	wait := startAsync(t, "drain", func() int { return h.rec.drain(context.Background()) })
	waitUntil(t, "the drain request is pending", func() bool { return len(h.rec.drainReq) == 1 })
	stopped := startRecorder(t, h)

	waitSessionCalls(t, fs, calls+1) // the open session's save
	noBlock(t, "sample", func() {
		h.rec.sample(sessAt(21*time.Second), []usage.PathObservation{sessGrew(sessPathA, "src1")})
	})
	noBlock(t, "stop event", func() { h.srv.sessionStopped(sessPathA, "device_stop", sessAt(21*time.Second)) })
	release()
	if n := wait(); n != 1 {
		t.Fatalf("dropped = %d, want 1 (the stop report)", n)
	}
	waitClosed(t, stopped, "worker returns after the drain")
	if got := h.oneRow("drained"); !got.LastAliveAt.Equal(sessAt(20*time.Second)) || !got.EndedAt.IsZero() {
		t.Fatalf("row = %+v, want open with last_alive_at t0+20s", got)
	}
}

// A worker stuck in a hanging store never takes the drain: drain returns with
// its context, counting the queued events and the rows not in the store (here
// the row the stuck item closed), not the samples. Once the worker's own
// context ends, it returns without a failure line.
func TestSessionRecorderDrainStuckWorker(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.openSaved(time.Second) // the store has the whole row
	h.now = sessAt(21 * time.Second)
	h.logs.take()
	calls := fs.sessionSnapshot().calls
	t.Cleanup(blockStore(fs))
	runCtx, stopRun := context.WithCancel(context.Background())
	t.Cleanup(stopRun)
	stopped := make(chan struct{})
	go func() {
		h.rec.run(runCtx)
		close(stopped)
	}()

	h.srv.sessionStopped(sessPathA, "device_stop", sessAt(21*time.Second)) // closes the session; its save hangs
	waitSessionCalls(t, fs, calls+1)
	h.srv.sessionStopped(sessPathB, "device_stop", sessAt(21*time.Second))
	h.rec.sample(sessAt(22*time.Second), []usage.PathObservation{sessGrew(sessPathB, "src2")})
	ctx, cancel := context.WithCancel(context.Background())
	wait := startAsync(t, "drain", func() int { return h.rec.drain(ctx) })
	cancel()
	if n := wait(); n != 2 {
		t.Fatalf("dropped = %d, want 2 (the closed row, the queued stop report)", n)
	}

	stopRun()
	waitClosed(t, stopped, "worker returns once its context ends")
	for _, l := range h.logs.take() {
		if strings.HasPrefix(l, "WARN") {
			t.Fatalf("logged %q, want no warning", l)
		}
	}
}

// lateStopHang is a fakeStore whose LateStopReport waits for its context.
type lateStopHang struct {
	*fakeStore
	entered chan struct{}
}

func (s *lateStopHang) LateStopReport(ctx context.Context, _, _ string, _ time.Time) (bool, error) {
	close(s.entered)
	<-ctx.Done()
	return false, ctx.Err()
}

// A stop report held until its path's close is saved goes out after
// drainNow saved that close; when the context ends during the report, it is
// dropped without a failure line.
func TestSessionRecorderDrainLateStops(t *testing.T) {
	setup := heldLateStop

	t.Run("sent", func(t *testing.T) {
		fs, h := setup(t)
		if n := h.rec.drainNow(context.Background()); n != 0 {
			t.Fatalf("dropped = %d, want 0", n)
		}
		want := []fakeLateStop{{path: sessPathA, reason: "device_stop", stoppedAt: sessAt(9 * time.Second)}}
		if got := fs.sessionSnapshot().lateStops; !reflect.DeepEqual(got, want) {
			t.Fatalf("late stops = %+v, want %+v", got, want)
		}
		if got := h.oneRow("drained"); got.EndReason != "device_stop" || !got.EndedAt.Equal(sessAt(10*time.Second)) {
			t.Fatalf("row = %+v, want device_stop ended at t0+10s", got)
		}
	})

	t.Run("cut by the context", func(t *testing.T) {
		fs, h := setup(t)
		hang := &lateStopHang{fakeStore: fs, entered: make(chan struct{})}
		h.rec.st = hang
		ctx, cancel := context.WithCancel(context.Background())
		wait := startAsync(t, "drainNow", func() int { return h.rec.drainNow(ctx) })
		waitClosed(t, hang.entered, "the late stop report starts")
		cancel()
		if n := wait(); n != 1 {
			t.Fatalf("dropped = %d, want 1 (the stop report)", n)
		}
		if got := h.oneRow("drained"); got.EndReason != "no_signal" {
			t.Fatalf("row = %+v, want the no_signal close saved", got)
		}
		for _, l := range h.logs.take() {
			if strings.HasPrefix(l, "WARN") {
				t.Fatalf("logged %q, want no warning", l)
			}
		}
	})
}

// openSession feeds the recorder of f the liveness samples of a session on
// sessPathA from t0+1s, growing to t0+20s, and waits until its worker has
// handled them: the store has the row as of t0+1s.
func (f *flushServer) openSession(t *testing.T, fs *fakeStore) {
	t.Helper()
	f.srv.sessions.sample(sessT0, []usage.PathObservation{sessAlive(sessPathA, "src1")})
	for d := time.Second; d <= 20*time.Second; d += time.Second {
		f.srv.sessions.sample(sessAt(d), []usage.PathObservation{sessGrew(sessPathA, "src1")})
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(fs.sessionSnapshot().rows) == 0 || len(f.srv.sessions.items) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("samples not handled within 2 s: rows %+v", fs.sessionSnapshot().rows)
		}
		time.Sleep(time.Millisecond)
	}
}

// The flush saves an open session's current last_alive_at, which the 30 s
// rule had not written yet.
func TestFlushStatisticsSavesOpenSession(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	f := newFlushServer(t, fs)
	f.openSession(t, fs)

	f.flush(t, context.Background())()
	rows := fs.sessionSnapshot().rows
	if len(rows) != 1 || !rows[0].LastAliveAt.Equal(sessAt(20*time.Second)) || !rows[0].EndedAt.IsZero() {
		t.Fatalf("rows = %+v, want one open with last_alive_at t0+20s", rows)
	}
	if !strings.Contains(f.logs.String(), `msg="statistics flushed"`) || len(f.warnings()) != 0 {
		t.Fatalf("logs:\n%s\nwant statistics flushed and no warning", f.logs.String())
	}
	waitClosed(t, f.recorderStopped, "recorder stops after the flush")
}

// A worker stuck loading the open sessions for an event never takes the
// drain: drain counts the event in hand. Once the worker's context ends, the
// event is not logged as dropped.
func TestSessionRecorderDrainStuckLoading(t *testing.T) {
	fs := &fakeStore{}
	h := newSessionHarness(t, fs)
	t.Cleanup(blockStore(fs))
	runCtx, stopRun := context.WithCancel(context.Background())
	t.Cleanup(stopRun)
	stopped := make(chan struct{})
	go func() {
		h.rec.run(runCtx)
		close(stopped)
	}()
	h.srv.sessionStopped(sessPathA, "device_stop", sessT0)
	waitSessionCalls(t, fs, 1) // the load hangs

	ctx, cancel := context.WithCancel(context.Background())
	wait := startAsync(t, "drain", func() int { return h.rec.drain(ctx) })
	cancel()
	if n := wait(); n != 1 {
		t.Fatalf("dropped = %d, want 1 (the stop report in hand)", n)
	}
	stopRun()
	waitClosed(t, stopped, "worker returns once its context ends")
	for _, l := range h.logs.take() {
		if strings.HasPrefix(l, "WARN") {
			t.Fatalf("logged %q, want no warning", l)
		}
	}
}

// returnSignals is a fakeStore whose activity write and session load each
// close a channel when they first return.
type returnSignals struct {
	*fakeStore
	activityDone, loadDone chan struct{}
	activityOnce, loadOnce sync.Once
}

func (s *returnSignals) UpsertAppActivity(ctx context.Context, a usage.Activity, at time.Time) error {
	defer s.activityOnce.Do(func() { close(s.activityDone) })
	return s.fakeStore.UpsertAppActivity(ctx, a, at)
}

func (s *returnSignals) PrepareOpenSessions(ctx context.Context, staleBefore time.Time) ([]usage.Session, error) {
	defer s.loadOnce.Do(func() { close(s.loadDone) })
	return s.fakeStore.PrepareOpenSessions(ctx, staleBefore)
}

// NewWithFlush runs both statistics workers on the context the flush ends:
// once a flush on a hanging store is abandoned, the store calls still running
// return at once, not after their own 5 s.
func TestFlushStatisticsStopsStoreCalls(t *testing.T) {
	fs := &fakeStore{stopFound: true, stopRef: store.DeviceRef{StreamPath: sessPathA, TeamID: strPtr(usageTeam)}}
	t.Cleanup(blockStore(fs))
	st := &returnSignals{fakeStore: fs, activityDone: make(chan struct{}), loadDone: make(chan struct{})}
	cfg := testConfig()
	cfg.StatsLocation = warsawLocation(t)
	h, stats := NewWithFlush(cfg, st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// One request: an activity write for the writer, a stop report for the
	// recorder, whose first item starts the load of the open sessions.
	req := buildRequest(t, http.MethodPost, "/api/v1/devices/me/stopped", map[string]any{"reason": "device_stop", "elapsed_ms": 140},
		withBearer(appHeaders(usageInstall), strings.Repeat("q", 48)))
	if rec := serveWithin(t, h, req); rec.Code != http.StatusNoContent {
		t.Fatalf("stop report: status = %d, want 204", rec.Code)
	}
	waitActivityCalls(t, fs, 1)
	deadline := time.Now().Add(2 * time.Second)
	for fs.sessionSnapshot().prepareCalls == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the open sessions' load did not start within 2 s")
		}
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	noBlock(t, "flush", func() { stats.Flush(ctx) })
	waitClosed(t, st.activityDone, "the hanging activity write returns")
	waitClosed(t, st.loadDone, "the hanging load returns")
}

// heldLateStop is a recorder holding a stop report for sessPathA, dated
// t0+9s, until the no_signal close of the session t0+1s…t0+10s (the store
// failed to save it) is saved.
func heldLateStop(t *testing.T) (*fakeStore, *sessionHarness) {
	t.Helper()
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "src1"))
	h.feed(time.Second, 10*time.Second, sessGrew(sessPathA, "src1"))
	fs.saveErr = errors.New("database is down")
	h.feed(11*time.Second, 70*time.Second, sessDead(sessPathA, "src1")) // closed as no_signal, not saved
	h.srv.sessionStopped(sessPathA, "device_stop", sessAt(9*time.Second))
	h.drain()
	fs.saveErr = nil
	if n := len(fs.sessionSnapshot().lateStops); n != 0 {
		t.Fatalf("late stop reports before the close is saved = %d, want 0", n)
	}
	h.logs.take()
	return fs, h
}

// startRecorder runs the harness's recorder on a context the test's cleanup
// ends; the channel closes when run returns. The test leaves h.now alone
// afterwards.
func startRecorder(t *testing.T, h *sessionHarness) <-chan struct{} {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stopped := make(chan struct{})
	go func() {
		h.rec.run(ctx)
		close(stopped)
	}()
	return stopped
}

// noWarnings fails the test when the recorder logged a warning since the
// last take.
func (h *sessionHarness) noWarnings() {
	h.t.Helper()
	for _, l := range h.logs.take() {
		if strings.HasPrefix(l, "WARN") {
			h.t.Fatalf("logged %q, want no warning", l)
		}
	}
}

// lateStopFails is a fakeStore whose LateStopReport fails at once.
type lateStopFails struct{ *fakeStore }

func (s *lateStopFails) LateStopReport(context.Context, string, string, time.Time) (bool, error) {
	return false, errors.New("database is down")
}

// A store call already running when the drain begins that then fails by
// itself (its own timeout), and a stop report the store refuses during the
// last round: what they leave out of the store is counted, without a line
// of its own.
func TestSessionRecorderDrainCountsOwnFailures(t *testing.T) {
	failHanging := func(fs *fakeStore, release func()) {
		fs.usageMu.Lock()
		fs.usageErr = context.DeadlineExceeded
		fs.usageMu.Unlock()
		release()
	}

	t.Run("load", func(t *testing.T) {
		fs := &fakeStore{}
		h := newSessionHarness(t, fs)
		release := blockStore(fs)
		t.Cleanup(release)
		stopped := startRecorder(t, h)
		h.srv.sessionStopped(sessPathA, "device_stop", sessT0)
		waitSessionCalls(t, fs, 1) // the first load
		wait := startAsync(t, "drain", func() int { return h.rec.drain(context.Background()) })
		waitUntil(t, "the drain request is pending", func() bool { return len(h.rec.drainReq) == 1 })
		failHanging(fs, release)
		if n := wait(); n != 1 {
			t.Fatalf("dropped = %d, want 1 (the stop report)", n)
		}
		waitClosed(t, stopped, "worker returns after the drain")
		h.noWarnings()
	})

	t.Run("save", func(t *testing.T) {
		fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
		h := newSessionHarness(t, fs)
		h.openSaved(time.Second)
		h.now = sessAt(21 * time.Second)
		calls := fs.sessionSnapshot().calls
		release := blockStore(fs)
		t.Cleanup(release)
		stopped := startRecorder(t, h)
		h.srv.sessionStopped(sessPathA, "device_stop", sessAt(21*time.Second)) // closes the session; its save hangs
		waitSessionCalls(t, fs, calls+1)
		wait := startAsync(t, "drain", func() int { return h.rec.drain(context.Background()) })
		waitUntil(t, "the drain request is pending", func() bool { return len(h.rec.drainReq) == 1 })
		failHanging(fs, release)
		if n := wait(); n != 1 {
			t.Fatalf("dropped = %d, want 1 (the closed row)", n)
		}
		waitClosed(t, stopped, "worker returns after the drain")
		h.noWarnings()
	})

	t.Run("late stop", func(t *testing.T) {
		fs, h := heldLateStop(t)
		h.rec.st = &lateStopFails{fakeStore: fs}
		stopped := startRecorder(t, h)
		if n := startAsync(t, "drain", func() int { return h.rec.drain(context.Background()) })(); n != 1 {
			t.Fatalf("dropped = %d, want 1 (the stop report)", n)
		}
		waitClosed(t, stopped, "worker returns after the drain")
		if got := h.oneRow("drained"); got.EndReason != "no_signal" {
			t.Fatalf("row = %+v, want the no_signal close saved", got)
		}
		h.noWarnings()
	})
}

// hangSecondSave is a fakeStore whose second SaveSession waits for release,
// whatever its context.
type hangSecondSave struct {
	*fakeStore
	saves            int // called from the recorder's goroutine only
	entered, release chan struct{}
}

func (s *hangSecondSave) SaveSession(ctx context.Context, row usage.Session) error {
	s.saves++
	if s.saves == 2 {
		close(s.entered)
		<-s.release
	}
	return s.fakeStore.SaveSession(ctx, row)
}

// The last round ends with its context in the middle of its saves: drain
// counts only the row not saved yet, and the round, finishing late, takes
// nothing off the queue.
func TestSessionRecorderDrainPartialSave(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{
		sessPathA: sessStreamA,
		sessPathB: {StreamID: streamB, Kind: "external"},
	}}
	h := newSessionHarness(t, fs)
	both := func(o func(path, src string) usage.PathObservation) []usage.PathObservation {
		return []usage.PathObservation{o(sessPathA, "src1"), o(sessPathB, "src2")}
	}
	h.sample(sessT0, both(sessAlive)...)
	h.feed(time.Second, 20*time.Second, both(sessGrew)...) // two rows stored at t0+1s, alive to t0+20s
	hang := &hangSecondSave{fakeStore: fs, entered: make(chan struct{}), release: make(chan struct{})}
	h.rec.st = hang
	ctx, cancel := context.WithCancel(context.Background())
	wait := startAsync(t, "drain", func() int { return h.rec.drain(ctx) })
	waitUntil(t, "the drain request is pending", func() bool { return len(h.rec.drainReq) == 1 })
	stopped := startRecorder(t, h)
	waitClosed(t, hang.entered, "the second save starts")

	cancel()
	if n := wait(); n != 1 {
		t.Fatalf("dropped = %d, want 1 (the row not saved yet)", n)
	}
	noBlock(t, "stop event", func() { h.srv.sessionStopped(sessPathA, "device_stop", sessAt(21*time.Second)) })
	close(hang.release)
	waitClosed(t, stopped, "worker returns after its last round")
	if n := len(h.rec.items); n != 1 {
		t.Fatalf("queue holds %d items, want 1 (the late stop report)", n)
	}
}

// A panic in the last round is logged, and the round counts what is not in
// the store; the worker answers and returns.
func TestSessionRecorderDrainPanic(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.openSaved(20 * time.Second)
	fs.usageMu.Lock()
	fs.sessionPanic = "store exploded"
	fs.usageMu.Unlock()
	stopped := startRecorder(t, h)

	if n := startAsync(t, "drain", func() int { return h.rec.drain(context.Background()) })(); n != 1 {
		t.Fatalf("dropped = %d, want 1 (the open row)", n)
	}
	waitClosed(t, stopped, "worker returns after the drain")
	h.warned("WARN stream session drain failed panic=store exploded")
}

// After a re-pair the replaced phone's last seconds open the new device's
// session; a new phone publishing within 60 s of them continues that same
// session: one row for the tail, the pause and the new broadcast.
func TestSessionRecorderRepairTailThenNewPhone(t *testing.T) {
	fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
	h := newSessionHarness(t, fs)
	h.sample(sessT0, sessAlive(sessPathA, "old"))
	h.feed(time.Second, 10*time.Second, sessGrew(sessPathA, "old"))
	h.now = sessAt(10500 * time.Millisecond)
	h.srv.sessionRepaired(sessPathA)
	h.drain()

	h.feed(11*time.Second, 20*time.Second, sessGrew(sessPathA, "old")) // the replaced phone's last seconds
	h.feed(21*time.Second, 40*time.Second)                             // nobody publishes
	h.feed(41*time.Second, 45*time.Second, sessGrew(sessPathA, "new")) // the new phone
	rows := h.rows()
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2", rows)
	}
	if r := rows[0]; r.EndReason != "unpaired" || !r.EndedAt.Equal(sessAt(10*time.Second)) {
		t.Fatalf("old device's session = %+v, want unpaired at t0+10s", r)
	}
	// Stored at its start, then again 30 s later, at the new phone's first
	// growth.
	if r := rows[1]; !r.StartedAt.Equal(sessAt(11*time.Second)) || !r.EndedAt.IsZero() || !r.LastAliveAt.Equal(sessAt(41*time.Second)) {
		t.Fatalf("new device's session = %+v, want open from t0+11s, stored alive at t0+41s", r)
	}
}

// With the recorder's queue full, pairing a phone to a live stream answers at
// once and marks the stream unpaired; the re-pair event is dropped with a
// warning.
func TestPairWhileLiveQueueFullNeverBlocks(t *testing.T) {
	_, mtx := newFakeLivenessMTX(t, livenessRoutePathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":8195}]}`)
	fs := &fakeStore{redeemStream: store.Stream{ID: streamA, Name: "Desk 1", Path: "s-aaaaaa", PublishUser: "s-aaaaaa", PublishPass: "PW"}}
	cfg := testConfig()
	cfg.StatsLocation = warsawLocation(t)
	cfg.MediaMTXAPIURL = mtx.URL
	var logs lockedBuffer
	srv, h := newServer(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { srv.stopKicks(context.Background()) })
	warmLiveness(t, h, http.StatusOK)
	for len(srv.sessions.items) < cap(srv.sessions.items) { // the liveness loop queues samples too
		select {
		case srv.sessions.items <- sessionItem{kind: kindSample, at: sessT0}:
		default:
		}
	}

	rec := serveWithin(t, h, buildRequest(t, http.MethodPost, "/api/v1/devices/pair", map[string]string{"pin": "483920"}, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("pair: status = %d, want 200", rec.Code)
	}
	if got := fs.stopReasons[streamA]; got != "unpaired" {
		t.Fatalf("stop reason = %q, want unpaired (the live branch)", got)
	}
	if !strings.Contains(logs.String(), `msg="stream session event dropped: queue full" event=repaired path=s-aaaaaa`) {
		t.Fatalf("no drop warning for the re-pair event:\n%s", logs.String())
	}
}
