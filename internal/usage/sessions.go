package usage

import (
	"cmp"
	"crypto/rand"
	"fmt"
	"slices"
	"time"
)

const (
	// SessionSilence is how long an open session's path may go without being
	// alive, counted over successful samples only, before the session ends
	// as no_signal.
	SessionSilence = 60 * time.Second
	// SessionAliveEvery is the LastAliveAt advance over the saved row that
	// makes an otherwise unchanged open session due for a write.
	SessionAliveEvery = 30 * time.Second
	// SourceReportTTL is how long a source report waits for its path's
	// session to open.
	SourceReportTTL = 2 * time.Minute
	// StopReportMargin is how long after the current publisher was first
	// seen a stop report must be dated to be that publisher's stop; an
	// earlier one is about the previous session (the store's margin for the
	// stream's stop reason, store.stopReportMargin).
	StopReportMargin = 2 * time.Second
)

// PathObservation is one path of a successful liveness sample.
type PathObservation struct {
	Path, SourceType, SourceID string
	Alive                      bool // liveness verdict after the sample
	Grew                       bool // a path known from the previous successful sample grew its counter
}

// SessionStream is the stream a path belongs to and the app installation
// paired with it.
type SessionStream struct {
	StreamID, TeamID, Kind, InstallID, AppVersion string
	AppVersionCode                                int
}

// Session is a stream_sessions row. It is open while EndedAt is zero and
// EndReason is empty; "" and 0 stand for NULL.
type Session struct {
	ID, Path, StreamID, TeamID, Kind, Protocol string
	StartedAt, LastAliveAt, EndedAt            time.Time
	EndReason, InstallID, AppVersion           string
	AppVersionCode                             int
	Source                                     string
	LocalRecording                             *bool
}

func (s Session) isOpen() bool { return s.EndedAt.IsZero() && s.EndReason == "" }

var sessionProtocols = map[string]string{
	"rtspSession":   "rtsp",
	"rtspsSession":  "rtsps",
	"webRTCSession": "webrtc",
	"rtmpConn":      "rtmp",
	"rtmpsConn":     "rtmps",
	"srtConn":       "srt",
}

// ProtocolOf maps a MediaMTX Source.Type to a session protocol.
func ProtocolOf(sourceType string) string {
	if p, ok := sessionProtocols[sourceType]; ok {
		return p
	}
	return "other"
}

// NewSessionID returns a random version 4 UUID.
func NewSessionID() string {
	var b [16]byte
	rand.Read(b[:]) // never returns an error; a failing system source crashes the program
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Tracker turns successful liveness samples, sampling gaps and handler events
// into stream sessions, at most one open per path. It has a single owner and
// no locking.
//
// Silence is counted in sample time between successive Observe calls; Gap
// drops the interval up to the next call, so lost or failed samples never
// count. A session closed by Stop or End blocks its publisher (MediaMTX
// source id) from opening a new session on the path until a sample shows the
// path without it, so a late sample of a stopped or kicked publisher does not
// reopen it. EndRepaired does not block: after a re-pair the same publisher's
// next sample with growth opens a session.
type Tracker struct {
	newID    func() string
	seq      uint64                     // creation counter, breaks StartedAt ties in Dirty
	open     map[string]*trackedSession // by path
	closed   map[string]*trackedSession // closed and not yet saved closed, by ID
	blocked  map[string]string          // path -> source id that may not open a session
	pending  map[string]sourceReport    // reports for paths without an open session
	lastAt   time.Time                  // time of the last Observe
	observed bool                       // lastAt counts: an Observe happened and no Gap since
}

type trackedSession struct {
	row         Session
	seq         uint64
	saved       *Session      // last saved row; nil = never saved
	silent      time.Duration // silence over successive successful samples
	sourceID    string        // publisher last seen alive; "" = not observed yet
	sourceSince time.Time     // when sourceID was first seen
}

type sourceReport struct {
	source         string
	localRecording *bool
	at             time.Time
}

// NewTracker returns an empty tracker that names sessions with newID.
func NewTracker(newID func() string) *Tracker {
	return &Tracker{
		newID:   newID,
		open:    map[string]*trackedSession{},
		closed:  map[string]*trackedSession{},
		blocked: map[string]string{},
		pending: map[string]sourceReport{},
	}
}

// Adopt resumes an open session read from the database. It counts as saved;
// its publisher is unknown until the first observation of its path. A path
// that already has an open session keeps it.
func (t *Tracker) Adopt(s Session) {
	if _, ok := t.open[s.Path]; ok {
		return
	}
	t.seq++
	saved := cloneSession(s)
	t.open[s.Path] = &trackedSession{row: cloneSession(s), seq: t.seq, saved: &saved}
}

// Gap records lost or failed samples since the last Observe: the next Observe
// adds no silence.
func (t *Tracker) Gap() { t.observed = false }

// Observe applies one successful sample taken at `at` and returns the
// observations that may start a session: alive and grown, on a path without
// an open session, from a publisher not blocked on that path. A path missing
// from obs counts as not alive.
func (t *Tracker) Observe(at time.Time, obs []PathObservation) []PathObservation {
	var step time.Duration
	if t.observed && at.After(t.lastAt) {
		step = at.Sub(t.lastAt)
	}
	byPath := make(map[string]PathObservation, len(obs))
	for _, o := range obs {
		byPath[o.Path] = o
	}
	for path, ts := range t.open {
		if o, ok := byPath[path]; ok && o.Alive {
			ts.silent = 0
			if o.Grew {
				ts.row.LastAliveAt = at
			}
			if o.SourceID != ts.sourceID {
				ts.sourceID, ts.sourceSince = o.SourceID, at
			}
			continue
		}
		ts.silent += step
		if ts.silent >= SessionSilence {
			t.close(ts, ts.row.LastAliveAt, "no_signal")
		}
	}
	for path, id := range t.blocked {
		if o, ok := byPath[path]; !ok || o.SourceID != id {
			delete(t.blocked, path)
		}
	}
	var candidates []PathObservation
	for _, o := range obs {
		if !o.Alive || !o.Grew {
			continue
		}
		if _, ok := t.open[o.Path]; ok {
			continue
		}
		if id, ok := t.blocked[o.Path]; ok && id == o.SourceID {
			continue
		}
		candidates = append(candidates, o)
	}
	for path, r := range t.pending {
		if at.Sub(r.at) > SourceReportTTL {
			delete(t.pending, path)
		}
	}
	t.lastAt, t.observed = at, true
	return candidates
}

// Start opens a session for candidate o of stream st at `at`, unless o.Path
// already has one. Installation fields are copied for device streams only. A
// pending report for the path no older than SourceReportTTL fills Source and
// LocalRecording; the pending report is dropped either way.
func (t *Tracker) Start(at time.Time, o PathObservation, st SessionStream) {
	if _, ok := t.open[o.Path]; ok {
		return
	}
	s := Session{
		ID:          t.newID(),
		Path:        o.Path,
		StreamID:    st.StreamID,
		TeamID:      st.TeamID,
		Kind:        st.Kind,
		Protocol:    ProtocolOf(o.SourceType),
		StartedAt:   at,
		LastAliveAt: at,
	}
	if st.Kind == "device" {
		s.InstallID, s.AppVersion, s.AppVersionCode = st.InstallID, st.AppVersion, st.AppVersionCode
	}
	if r, ok := t.pending[o.Path]; ok {
		if at.Sub(r.at) <= SourceReportTTL {
			s.Source, s.LocalRecording = r.source, r.localRecording
		}
		delete(t.pending, o.Path)
	}
	t.seq++
	t.open[o.Path] = &trackedSession{row: s, seq: t.seq, sourceID: o.SourceID, sourceSince: at}
}

// Report applies the app's source report for path: to the open session, or,
// without one, to a pending report dated `at`. A non-empty source replaces
// the previous one; local recording, once true, stays true. A pending report
// older than SourceReportTTL is replaced, not merged. A report with neither
// value changes nothing.
func (t *Tracker) Report(at time.Time, path, source string, localRecording *bool) {
	if source == "" && localRecording == nil {
		return
	}
	if ts, ok := t.open[path]; ok {
		mergeReport(&ts.row.Source, &ts.row.LocalRecording, source, localRecording)
		return
	}
	r, ok := t.pending[path]
	if ok && at.Sub(r.at) > SourceReportTTL {
		r = sourceReport{}
	}
	mergeReport(&r.source, &r.localRecording, source, localRecording)
	r.at = at
	t.pending[path] = r
}

func mergeReport(source *string, rec **bool, newSource string, newRec *bool) {
	if newSource != "" {
		*source = newSource
	}
	if newRec != nil && (*rec == nil || *newRec) {
		v := *newRec
		*rec = &v
	}
}

// Stop closes path's open session on a stop the phone reported at stoppedAt,
// ending it at the earlier of LastAliveAt and stoppedAt, and blocks its
// publisher. It returns false and changes nothing without an open session,
// with stoppedAt before the session's start, or with stoppedAt less than
// StopReportMargin after the current publisher was first seen: such a report
// is about the previous session (a quick restart before it arrived).
func (t *Tracker) Stop(path, reason string, stoppedAt time.Time) bool {
	ts, ok := t.open[path]
	if !ok || stoppedAt.Before(ts.row.StartedAt) || stoppedAt.Before(ts.sourceSince.Add(StopReportMargin)) {
		return false
	}
	t.block(path, ts.sourceID)
	endedAt := ts.row.LastAliveAt
	if stoppedAt.Before(endedAt) {
		endedAt = stoppedAt
	}
	t.close(ts, endedAt, reason)
	return true
}

// End closes path's open session at its LastAliveAt and blocks its publisher.
func (t *Tracker) End(path, reason string) {
	ts, ok := t.open[path]
	if !ok {
		return
	}
	t.block(path, ts.sourceID)
	t.close(ts, ts.row.LastAliveAt, reason)
}

// EndRepaired closes path's open session at its LastAliveAt as unpaired
// without blocking its publisher, which may be the re-paired phone still
// publishing: its next sample with growth opens a new session. A publisher
// already blocked on path stays blocked.
func (t *Tracker) EndRepaired(path string) {
	if ts, ok := t.open[path]; ok {
		t.close(ts, ts.row.LastAliveAt, "unpaired")
	}
}

// StreamDeleted ends path's open session as stream_deleted with no StreamID
// and drops the path's pending report.
func (t *Tracker) StreamDeleted(path string) {
	if ts, ok := t.open[path]; ok {
		ts.row.StreamID = ""
		t.End(path, "stream_deleted")
	}
	delete(t.pending, path)
}

// block keeps a known publisher from reopening a session on path.
func (t *Tracker) block(path, sourceID string) {
	if sourceID != "" {
		t.blocked[path] = sourceID
	}
}

func (t *Tracker) close(ts *trackedSession, endedAt time.Time, reason string) {
	ts.row.EndedAt, ts.row.EndReason = endedAt, reason
	delete(t.open, ts.row.Path)
	t.closed[ts.row.ID] = ts
}

// Dirty returns copies of the sessions whose row differs from the last saved
// one, ordered by StartedAt: never saved, closed, a different Source or
// LocalRecording, or LastAliveAt SessionAliveEvery or more past the saved one.
func (t *Tracker) Dirty() []Session { return t.rows((*trackedSession).dirty) }

// Unsaved returns copies of the sessions whose row differs in anything from
// the last saved one, ordered as Dirty: Dirty's sessions and the open ones
// whose LastAliveAt is past the saved one by less than SessionAliveEvery.
func (t *Tracker) Unsaved() []Session { return t.rows((*trackedSession).unsaved) }

// rows returns copies of the sessions for which due holds, by StartedAt, then
// creation.
func (t *Tracker) rows(due func(*trackedSession) bool) []Session {
	var sel []*trackedSession
	for _, m := range []map[string]*trackedSession{t.open, t.closed} {
		for _, ts := range m {
			if due(ts) {
				sel = append(sel, ts)
			}
		}
	}
	slices.SortFunc(sel, func(a, b *trackedSession) int {
		if c := a.row.StartedAt.Compare(b.row.StartedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.seq, b.seq)
	})
	out := make([]Session, len(sel))
	for i, ts := range sel {
		out[i] = cloneSession(ts.row)
	}
	return out
}

func (ts *trackedSession) dirty() bool {
	sv := ts.saved
	return sv == nil || !ts.row.isOpen() ||
		ts.row.Source != sv.Source ||
		!sameBool(ts.row.LocalRecording, sv.LocalRecording) ||
		ts.row.LastAliveAt.Sub(sv.LastAliveAt) >= SessionAliveEvery
}

func (ts *trackedSession) unsaved() bool {
	return ts.dirty() || ts.row.LastAliveAt.After(ts.saved.LastAliveAt)
}

// Saved records s as the session's saved row (matched by ID). A session saved
// closed leaves the tracker.
func (t *Tracker) Saved(s Session) {
	ts, ok := t.closed[s.ID]
	if !ok {
		ts, ok = t.open[s.Path]
		if !ok || ts.row.ID != s.ID {
			return
		}
	}
	saved := cloneSession(s)
	ts.saved = &saved
	if !s.isOpen() {
		delete(t.closed, s.ID)
	}
}

// Open returns a copy of path's open session.
func (t *Tracker) Open(path string) (Session, bool) {
	ts, ok := t.open[path]
	if !ok {
		return Session{}, false
	}
	return cloneSession(ts.row), true
}

// cloneSession copies s with its own LocalRecording.
func cloneSession(s Session) Session {
	if s.LocalRecording != nil {
		v := *s.LocalRecording
		s.LocalRecording = &v
	}
	return s
}

func sameBool(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
