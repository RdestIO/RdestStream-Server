package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// --- Recordings: pieces grouped across publisher reconnects ---

const (
	// recJoinMaxBytes caps the file bytes of one recording (3.75 GiB), below
	// the 4 GiB limit of the joined MP4.
	recJoinMaxBytes int64 = 3840 << 20
	// recJoinMaxPieces caps the pieces of one recording.
	recJoinMaxPieces = 200
)

// errPlaybackUnavailable wraps a failed MediaMTX /list.
var errPlaybackUnavailable = errors.New("recording server unreachable")

// recJoinConfig are the rules of groupPieces.
type recJoinConfig struct {
	MaxGap    time.Duration // 0 = every piece alone
	Policy    recmux.ParamPolicy
	MaxBytes  int64
	MaxPieces int
}

// recJoin is the one place the list (groupPieces) and the mux (BuildPieces)
// take their rules from. Policy is the parameter check between the head
// piece of a recording and every later one (RECORDING_JOIN_PARAMS; unset in
// test configs means the default, same-codec).
func (s *server) recJoin() recJoinConfig {
	policy := recmux.ParamsSameCodec
	if s.cfg.RecordingJoinParams == "identical" {
		policy = recmux.ParamsIdentical
	}
	return recJoinConfig{
		MaxGap:    s.cfg.RecordingJoinMaxGap,
		Policy:    policy,
		MaxBytes:  recJoinMaxBytes,
		MaxPieces: recJoinMaxPieces,
	}
}

// recGroup is one recording: consecutive pieces, oldest first.
type recGroup struct {
	Pieces     []recPiece
	Start, End time.Time     // start of the first piece; start + duration of the last
	Duration   time.Duration // sum of the piece durations
	Longest    time.Duration // sum of the pieces' Longest: the length with every piece complete
	Size       *int64        // sum of the piece sizes; nil when a piece has none
	InProgress bool          // the last piece, or a piece without video that would join, is in progress
}

// groupPieces groups pieces (oldest first) into recordings, oldest first. A
// piece without video samples is hidden and does not close the open group.
// A piece joins the open group when grouping is on (cfg.MaxGap > 0), the
// group's head and the piece are readable, the gap after the group's last
// piece (negative counts as 0) is at most cfg.MaxGap, no switch-off in offs
// lies in (last start, piece start], recmux.Mismatch under cfg.Policy passes
// between the heads' first files, and the group stays within cfg.MaxBytes
// and cfg.MaxPieces. A piece hidden for want of video that is in progress
// and would join marks the open group in progress. A group in progress takes
// no further piece: its end still grows (a later piece then exists only after
// a backward clock step).
func groupPieces(pieces []recPiece, offs []time.Time, cfg recJoinConfig) []recGroup {
	groups := []recGroup{}
	for _, p := range pieces {
		n := len(groups)
		if !p.HasVideo {
			if p.InProgress && n > 0 && joins(&groups[n-1], p, offs, cfg) {
				groups[n-1].InProgress = true
			}
			continue
		}
		if n > 0 && joins(&groups[n-1], p, offs, cfg) {
			groups[n-1].add(p)
			continue
		}
		groups = append(groups, openGroup(p))
	}
	return groups
}

func openGroup(p recPiece) recGroup {
	g := recGroup{
		Pieces:     []recPiece{p},
		Start:      p.Start,
		End:        p.Start.Add(p.Duration),
		Duration:   p.Duration,
		Longest:    p.Longest,
		InProgress: p.InProgress,
	}
	if p.Size != nil {
		size := *p.Size
		g.Size = &size
	}
	return g
}

func (g *recGroup) add(p recPiece) {
	g.Pieces = append(g.Pieces, p)
	g.End = p.Start.Add(p.Duration)
	g.Duration += p.Duration
	g.Longest += p.Longest
	g.InProgress = p.InProgress
	if g.Size != nil && p.Size != nil {
		*g.Size += *p.Size
	} else {
		g.Size = nil
	}
}

// joins reports whether p may join g (see groupPieces).
func joins(g *recGroup, p recPiece, offs []time.Time, cfg recJoinConfig) bool {
	head, last := g.Pieces[0], g.Pieces[len(g.Pieces)-1]
	if cfg.MaxGap <= 0 || g.InProgress || !head.Readable || !p.Readable || len(head.Files) == 0 || len(p.Files) == 0 ||
		g.Size == nil || p.Size == nil {
		return false
	}
	if gap := max(0, p.Start.Sub(last.Start.Add(last.Duration))); gap > cfg.MaxGap {
		return false
	}
	for _, off := range offs {
		if last.Start.Before(off) && !off.After(p.Start) {
			return false
		}
	}
	if recmux.Mismatch(cfg.Policy, head.Files[0].Tracks, p.Files[0].Tracks) != "" {
		return false
	}
	return len(g.Pieces) < cfg.MaxPieces && *g.Size+*p.Size <= cfg.MaxBytes
}

// serverRecordings returns the recordings of a stream from MediaMTX's /list
// (a failure wraps errPlaybackUnavailable), the stream's recordings directory
// and the logged switch-offs since the earliest piece (a store failure is
// returned as is). The publisher counts as active while the stream publishes
// with recording on, from its session start or the last logged switch-on,
// whichever is later (see recPiece.InProgress).
func (s *server) serverRecordings(ctx context.Context, st store.Stream) ([]recGroup, error) {
	return s.recordings(ctx, st, false)
}

// serverRecordingsForDelete is serverRecordings, except that a stale
// liveness snapshot counts as an active publisher of unknown start when
// recording is on: a delete must not pass for want of knowledge (it needs
// the same MediaMTX API anyway).
func (s *server) serverRecordingsForDelete(ctx context.Context, st store.Stream) ([]recGroup, error) {
	return s.recordings(ctx, st, true)
}

func (s *server) recordings(ctx context.Context, st store.Stream, staleIsActive bool) ([]recGroup, error) {
	segs, err := s.playback.list(ctx, st.Path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPlaybackUnavailable, err)
	}
	cfg := s.recJoin()
	var pub recPublisher
	if since, ok, fresh := s.live.publisherSince(st.Path); st.RecordEnabled && (ok || !fresh && staleIsActive) {
		pub = recPublisher{Active: true, Since: since}
	}
	// The logged switches (kept 720 h): switch-offs separate pieces, and the
	// last switch-on bounds the publisher's start, since MediaMTX records
	// from then on only (a switch off and on keeps the publisher session).
	var changes []store.RecordChange
	if pub.Active || cfg.MaxGap > 0 {
		if changes, err = s.st.ListRecordChanges(ctx, st.ID, time.Time{}); err != nil {
			return nil, fmt.Errorf("list record changes: %w", err)
		}
	}
	for _, c := range changes {
		if pub.Active && c.Enabled && c.At.After(pub.Since) {
			pub.Since = c.At
		}
	}
	dir := s.recordingsDirFor(st.Path)
	if err := s.recFiles.warm(ctx, dir); err != nil {
		return nil, err // the request has gone
	}
	pieces := inventoryPieces(segs, dir, s.recFiles, time.Now(), pub)

	var offs []time.Time
	if cfg.MaxGap > 0 && len(pieces) > 1 {
		for _, c := range changes {
			if !c.Enabled && !c.At.Before(pieces[0].Start) {
				offs = append(offs, c.At)
			}
		}
	}
	return groupPieces(pieces, offs, cfg), nil
}
