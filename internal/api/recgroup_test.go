package api

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

var grpT0 = time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

func grpCfg() recJoinConfig {
	return recJoinConfig{MaxGap: 10 * time.Minute, Policy: recmux.ParamsIdentical, MaxBytes: recJoinMaxBytes, MaxPieces: recJoinMaxPieces}
}

// grpPiece is a closed, readable piece with video of one file whose init is
// that of seg (video, audio when seg.Audio).
func grpPiece(start time.Time, dur time.Duration, size int64, seg recmuxtest.Segment) recPiece {
	return recPiece{
		Start:    start,
		Files:    []recmux.FileInfo{{Start: start, Size: size, Tracks: recmuxtest.InitTracks(seg)}},
		Readable: true,
		Duration: dur,
		Longest:  dur,
		Size:     &size,
		HasVideo: true,
	}
}

var grpAV = recmuxtest.Segment{Audio: true}

// grpCounts returns the number of pieces of every group.
func grpCounts(groups []recGroup) []int {
	out := make([]int, len(groups))
	for i, g := range groups {
		out[i] = len(g.Pieces)
	}
	return out
}

func grpWant(t *testing.T, groups []recGroup, want ...int) {
	t.Helper()
	got := grpCounts(groups)
	if len(got) != len(want) {
		t.Fatalf("groups of %v pieces, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("groups of %v pieces, want %v", got, want)
		}
	}
}

func TestGroupGapLimit(t *testing.T) {
	a := grpPiece(grpT0, time.Minute, 100, grpAV)
	after := func(gap time.Duration) recPiece { return grpPiece(grpT0.Add(time.Minute+gap), time.Minute, 100, grpAV) }

	grpWant(t, groupPieces([]recPiece{a, after(10 * time.Minute)}, nil, grpCfg()), 2)
	grpWant(t, groupPieces([]recPiece{a, after(10*time.Minute + time.Nanosecond)}, nil, grpCfg()), 1, 1)
	grpWant(t, groupPieces([]recPiece{a, after(-400 * time.Millisecond)}, nil, grpCfg()), 2) // negative gap counts as 0

	off := grpCfg()
	off.MaxGap = 0
	grpWant(t, groupPieces([]recPiece{a, after(0)}, nil, off), 1, 1)
}

func TestGroupRecordingSwitchedOff(t *testing.T) {
	a := grpPiece(grpT0, time.Minute, 100, grpAV)
	b := grpPiece(grpT0.Add(70*time.Second), time.Minute, 100, grpAV)
	for _, tc := range []struct {
		name string
		off  time.Time
		want []int
	}{
		{"off inside A", grpT0.Add(30 * time.Second), []int{1, 1}},
		{"off at B's start", grpT0.Add(70 * time.Second), []int{1, 1}},
		{"off at A's start", grpT0, []int{2}},
		{"off after B's start", grpT0.Add(71 * time.Second), []int{2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grpWant(t, groupPieces([]recPiece{a, b}, []time.Time{tc.off}, grpCfg()), tc.want...)
		})
	}
}

func TestGroupParams(t *testing.T) {
	a := grpPiece(grpT0, time.Minute, 100, grpAV)
	alt := grpPiece(grpT0.Add(61*time.Second), time.Minute, 100, recmuxtest.Segment{Audio: true, SPS: recmuxtest.AltSPS})
	noAudio := grpPiece(grpT0.Add(61*time.Second), time.Minute, 100, recmuxtest.Segment{})
	same := grpCfg()
	same.Policy = recmux.ParamsSameCodec

	grpWant(t, groupPieces([]recPiece{a, alt}, nil, grpCfg()), 1, 1)
	grpWant(t, groupPieces([]recPiece{a, alt}, nil, same), 2)
	grpWant(t, groupPieces([]recPiece{a, noAudio}, nil, grpCfg()), 1, 1)
	grpWant(t, groupPieces([]recPiece{a, noAudio}, nil, same), 1, 1)

	// C has A's parameters but is compared with the head of B's group.
	c := grpPiece(grpT0.Add(122*time.Second), time.Minute, 100, grpAV)
	grpWant(t, groupPieces([]recPiece{a, alt, c}, nil, grpCfg()), 1, 1, 1)
}

func TestGroupSizeAndPieceCap(t *testing.T) {
	big := recJoinMaxBytes - 10
	a := grpPiece(grpT0, time.Minute, big, grpAV)
	grpWant(t, groupPieces([]recPiece{a, grpPiece(grpT0.Add(time.Minute), time.Minute, 10, grpAV)}, nil, grpCfg()), 2)
	grpWant(t, groupPieces([]recPiece{a, grpPiece(grpT0.Add(time.Minute), time.Minute, 11, grpAV)}, nil, grpCfg()), 1, 1)

	var many []recPiece
	for i := range recJoinMaxPieces + 1 {
		many = append(many, grpPiece(grpT0.Add(time.Duration(i)*time.Second), time.Second, 1, grpAV))
	}
	grpWant(t, groupPieces(many, nil, grpCfg()), 200, 1)

	// The cap counts the whole group, not the last two pieces.
	third := recJoinMaxBytes / 3
	abc := []recPiece{
		grpPiece(grpT0, time.Minute, third, grpAV),
		grpPiece(grpT0.Add(time.Minute), time.Minute, third, grpAV),
		grpPiece(grpT0.Add(2*time.Minute), time.Minute, third+3, grpAV),
	}
	grpWant(t, groupPieces(abc, nil, grpCfg()), 2, 1)
}

// A switch-off logged while a hidden piece (no video) was recorded still
// separates the pieces around it: the window starts at the last listed
// piece of the recording.
func TestGroupSwitchOffDuringHiddenPiece(t *testing.T) {
	a := grpPiece(grpT0, time.Minute, 100, grpAV)
	b := grpPiece(grpT0.Add(61*time.Second), 10*time.Second, 100, grpAV)
	b.HasVideo = false
	c := grpPiece(grpT0.Add(72*time.Second), time.Minute, 100, grpAV)
	grpWant(t, groupPieces([]recPiece{a, b, c}, []time.Time{grpT0.Add(65 * time.Second)}, grpCfg()), 1, 1)
	grpWant(t, groupPieces([]recPiece{a, b, c}, nil, grpCfg()), 2)
}

func TestGroupSkipsPiecesWithoutVideo(t *testing.T) {
	a := grpPiece(grpT0, time.Minute, 100, grpAV)
	b := grpPiece(grpT0.Add(2*time.Minute), time.Minute, 100, grpAV)
	b.HasVideo = false
	c := grpPiece(grpT0.Add(10*time.Minute), time.Minute, 100, grpAV) // 9 min after A's end

	groups := groupPieces([]recPiece{a, b, c}, nil, grpCfg())
	grpWant(t, groups, 2)
	if p := groups[0].Pieces; !p[0].Start.Equal(a.Start) || !p[1].Start.Equal(c.Start) {
		t.Fatalf("pieces start at %v, %v; want A, C", p[0].Start, p[1].Start)
	}
	if got := groupPieces([]recPiece{b}, nil, grpCfg()); len(got) != 0 {
		t.Fatalf("pieces without video only: %d groups, want 0", len(got))
	}
}

func TestGroupTrailingPieceWithoutVideoYet(t *testing.T) {
	a := grpPiece(grpT0, time.Minute, 100, grpAV)
	trailing := func(start time.Time) recPiece {
		b := grpPiece(start, 0, 100, grpAV)
		b.HasVideo, b.InProgress = false, true
		return b
	}

	groups := groupPieces([]recPiece{a, trailing(grpT0.Add(61 * time.Second))}, nil, grpCfg())
	grpWant(t, groups, 1)
	if !groups[0].InProgress {
		t.Fatal("A with a joinable piece still without video: InProgress = false, want true")
	}

	groups = groupPieces([]recPiece{a, trailing(grpT0.Add(61 * time.Second))}, []time.Time{grpT0.Add(time.Minute)}, grpCfg())
	grpWant(t, groups, 1)
	if groups[0].InProgress {
		t.Fatal("trailing piece after an off: InProgress = true, want false")
	}

	groups = groupPieces([]recPiece{a, trailing(grpT0.Add(12 * time.Minute))}, nil, grpCfg())
	grpWant(t, groups, 1)
	if groups[0].InProgress {
		t.Fatal("trailing piece beyond MaxGap: InProgress = true, want false")
	}
}

// A piece being written that sorts before others (the clock stepped back)
// ends its recording: what follows its growing end cannot join it.
func TestGroupInProgressPieceEndsRecording(t *testing.T) {
	a := grpPiece(grpT0, time.Minute, 100, grpAV)
	a.InProgress = true
	b := grpPiece(grpT0.Add(61*time.Second), time.Minute, 100, grpAV)
	groups := groupPieces([]recPiece{a, b}, nil, grpCfg())
	grpWant(t, groups, 1, 1)
	if !groups[0].InProgress || groups[1].InProgress {
		t.Fatalf("in progress %v, %v; want true, false", groups[0].InProgress, groups[1].InProgress)
	}

	// The same for a piece without a video sample yet that would join A.
	a.InProgress = false
	hidden := grpPiece(grpT0.Add(61*time.Second), 0, 100, grpAV)
	hidden.HasVideo, hidden.InProgress = false, true
	c := grpPiece(grpT0.Add(62*time.Second), time.Minute, 100, grpAV)
	groups = groupPieces([]recPiece{a, hidden, c}, nil, grpCfg())
	grpWant(t, groups, 1, 1)
	if !groups[0].InProgress || groups[1].InProgress {
		t.Fatalf("hidden piece: in progress %v, %v; want true, false", groups[0].InProgress, groups[1].InProgress)
	}
}

func TestGroupUnreadablePieceStandsAlone(t *testing.T) {
	a := grpPiece(grpT0, time.Minute, 100, grpAV)
	b := recPiece{Start: grpT0.Add(61 * time.Second), Duration: 42 * time.Second, HasVideo: true}
	c := grpPiece(grpT0.Add(2*time.Minute), time.Minute, 100, grpAV)

	groups := groupPieces([]recPiece{a, b, c}, nil, grpCfg())
	grpWant(t, groups, 1, 1, 1)
	if g := groups[1]; g.Size != nil || g.Duration != 42*time.Second || !g.Start.Equal(b.Start) {
		t.Fatalf("unreadable piece's group: size %v duration %v start %v", g.Size, g.Duration, g.Start)
	}
}

func TestGroupFields(t *testing.T) {
	a := grpPiece(grpT0, time.Minute, 100, grpAV)
	b := grpPiece(grpT0.Add(65*time.Second), 30*time.Second, 200, grpAV)
	c := grpPiece(grpT0.Add(2*time.Minute), 45*time.Second, 300, grpAV)
	c.InProgress = true
	c.Longest = 46 * time.Second // in progress: its listed length is its shortest track end

	groups := groupPieces([]recPiece{a, b, c}, nil, grpCfg())
	grpWant(t, groups, 3)
	g := groups[0]
	if !g.Start.Equal(a.Start) || g.Duration != 135*time.Second || g.Longest != 136*time.Second ||
		!g.End.Equal(c.Start.Add(45*time.Second)) || g.Size == nil || *g.Size != 600 || !g.InProgress {
		t.Fatalf("group = start %v duration %v longest %v end %v size %v in progress %v", g.Start, g.Duration, g.Longest, g.End, g.Size, g.InProgress)
	}
	if *a.Size != 100 {
		t.Fatalf("piece A's size changed to %d", *a.Size)
	}
}

// recJoinSegs are three publisher sessions of stream A, 2 s each (video end
// 2.016666 s), 1 s and 0.2 s apart.
func recJoinSegs() [3]recmuxtest.Segment {
	pieceLen := 2*time.Second + 16666666*time.Nanosecond
	s1 := grpT0.Add(123456 * time.Microsecond)
	s2 := s1.Add(pieceLen + time.Second).Truncate(time.Microsecond)
	s3 := s2.Add(pieceLen + 200*time.Millisecond).Truncate(time.Microsecond)
	return [3]recmuxtest.Segment{
		{Start: s1, Mtxi: invMtxi('1', 1, 0), Parts: 2, Audio: true},
		{Start: s2, Mtxi: invMtxi('2', 1, 0), Parts: 2, Audio: true},
		{Start: s3, Mtxi: invMtxi('3', 1, 0), Parts: 2, Audio: true},
	}
}

func TestServerRecordingsJoinsAcrossReconnects(t *testing.T) {
	e := newRecJoinEnv(t)
	segs := recJoinSegs()
	for _, s := range segs {
		e.addPiece(t, s)
	}
	e.fs.recordChanges = map[string][]store.RecordChange{
		streamA: {{At: segs[2].Start.Add(-100 * time.Millisecond), Enabled: false}},
	}

	groups := e.groups(t)
	grpWant(t, groups, 2, 1)
	if !groups[0].Start.Equal(segs[0].Start) || !groups[1].Start.Equal(segs[2].Start) {
		t.Fatalf("groups start at %v, %v; want %v, %v", groups[0].Start, groups[1].Start, segs[0].Start, segs[2].Start)
	}
	if groups[0].Size == nil || groups[1].Size == nil || *groups[0].Size <= *groups[1].Size {
		t.Fatalf("sizes %v, %v; want the two-piece group larger", groups[0].Size, groups[1].Size)
	}

	// Without the off all three join.
	e.fs.recordChanges = nil
	grpWant(t, e.groups(t), 3)
}

func TestServerRecordingsWithoutFiles(t *testing.T) {
	e := newRecJoinEnv(t)
	segs := recJoinSegs()
	for _, s := range segs {
		e.addPiece(t, s)
	}
	e.srv.cfg.RecordingsDir = filepath.Join(t.TempDir(), "absent")

	groups := e.groups(t)
	grpWant(t, groups, 1, 1, 1)
	for i, g := range groups {
		if g.Duration != 2*time.Second || g.Size != nil || !g.Start.Equal(segs[i].Start) {
			t.Fatalf("group %d: duration %v size %v start %v; want 2s, nil, %v", i, g.Duration, g.Size, g.Start, segs[i].Start)
		}
	}

	e.mu.Lock()
	e.listFail = true
	e.mu.Unlock()
	st, _, _ := e.fs.GetStreamByID(context.Background(), streamA)
	if _, err := e.srv.serverRecordings(context.Background(), st); !errors.Is(err, errPlaybackUnavailable) {
		t.Fatalf("/list failing: err = %v, want errPlaybackUnavailable", err)
	}
}
