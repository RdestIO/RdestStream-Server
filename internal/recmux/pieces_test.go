package recmux_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/pmp4"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

// session is a segment of publisher session s (the first StreamID byte),
// segment number n, mtxi DTS dts, with audio.
func session(start time.Time, s byte, n uint64, dts time.Duration, parts int) recmuxtest.Segment {
	m := mtxi(n, dts, start)
	m.StreamID[0] = s
	return recmuxtest.Segment{Start: start, Mtxi: m, Parts: parts, Audio: true}
}

// piecesABC are the fixture pieces: A (3 parts, stream 1), B (2 parts,
// stream 2) and C (3 parts, stream 3), one file each.
func piecesABC() (a, b, c recmuxtest.Segment) {
	a = session(base, 1, 0, 0, 3)
	b = session(base.Add(4*time.Second), 2, 0, 0, 2)
	c = session(base.Add(7*time.Second), 3, 0, 0, 3)
	return a, b, c
}

func writePieces(t *testing.T, dir string, pieces ...[]recmuxtest.Segment) []recmux.Piece {
	t.Helper()
	out := make([]recmux.Piece, 0, len(pieces))
	for _, segs := range pieces {
		var p recmux.Piece
		for _, seg := range segs {
			p.Files = append(p.Files, recmuxtest.WriteSegment(t, dir, seg))
		}
		out = append(out, p)
	}
	return out
}

func buildPieces(t *testing.T, pieces []recmux.Piece, cut time.Duration, policy recmux.ParamPolicy) *recmux.Layout {
	t.Helper()
	l, err := recmux.BuildPieces(pieces, cut, policy)
	if err != nil {
		t.Fatalf("BuildPieces: %v", err)
	}
	return l
}

func writePiecesMP4(t *testing.T, pieces []recmux.Piece, cut time.Duration, policy recmux.ParamPolicy) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := recmux.WritePiecesMP4(pieces, cut, policy, &buf); err != nil {
		t.Fatalf("WritePiecesMP4: %v", err)
	}
	return buf.Bytes()
}

// dtsOf is the decode time of sample i of tr, in track ticks.
func dtsOf(tr *pmp4.Track, i int) int64 {
	d := int64(tr.TimeOffset)
	for _, sa := range tr.Samples[:i] {
		d += int64(sa.Duration)
	}
	return d
}

// outputEnd is the largest track end of an MP4 (TimeOffset + durations).
func outputEnd(tracks map[int]*pmp4.Track) time.Duration {
	var end time.Duration
	for _, tr := range tracks {
		ticks := dtsOf(tr, len(tr.Samples))
		end = max(end, time.Duration(ticks)*time.Second/time.Duration(tr.TimeScale))
	}
	return end
}

func pieceLength(t *testing.T, paths ...string) (longest, shortest time.Duration) {
	t.Helper()
	var files []recmux.FileInfo
	for _, p := range paths {
		files = append(files, readFileInfo(t, p))
	}
	return recmux.PieceLength(files)
}

func wantMismatch(t *testing.T, err error, piece int) *recmux.MismatchError {
	t.Helper()
	var me *recmux.MismatchError
	if !errors.As(err, &me) {
		t.Fatalf("err = %v, want a *MismatchError", err)
	}
	if me.Piece != piece {
		t.Fatalf("MismatchError.Piece = %d, want %d (%v)", me.Piece, piece, err)
	}
	return me
}

func TestBuildPiecesMatchesWritePiecesMP4(t *testing.T) {
	dir := t.TempDir()
	a1 := session(base, 1, 1, 7*time.Second, 3)
	a2 := session(base.Add(3*time.Second), 1, 2, 10*time.Second, 3)
	_, b, c := piecesABC()
	b.Start, c.Start = base.Add(7*time.Second), base.Add(10*time.Second)
	pieces := writePieces(t, dir, []recmuxtest.Segment{a1, a2}, []recmuxtest.Segment{b}, []recmuxtest.Segment{c})

	l := buildPieces(t, pieces, recmux.NoCut, recmux.ParamsIdentical)
	want := writePiecesMP4(t, pieces, recmux.NoCut, recmux.ParamsIdentical)
	got := readAll(t, l)
	if !bytes.Equal(got, want) {
		t.Fatalf("layout output (%d bytes) differs from WritePiecesMP4 (%d bytes)", len(got), len(want))
	}
	if int64(len(got)) != l.Size() {
		t.Fatalf("read %d bytes, Size() = %d", len(got), l.Size())
	}
	all := 0
	for _, s := range []recmuxtest.Segment{a1, a2, b, c} {
		all += s.VideoSamples() + s.AudioSamples()
	}
	if l.SampleCount() != all {
		t.Fatalf("SampleCount() = %d, want %d", l.SampleCount(), all)
	}
}

func TestBuildPiecesJoinsSessions(t *testing.T) {
	// The files of TestBuildStopsAtSegmentGap/"mtxi other stream".
	dir := t.TempDir()
	s1 := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 7*time.Second, base), Parts: 2, Audio: true}
	s2Start := base.Add(2 * time.Second)
	m := mtxi(2, 9*time.Second, s2Start)
	m.StreamID[0] ^= 0xff
	s2 := recmuxtest.Segment{Start: s2Start, Mtxi: m, Parts: 2, Audio: true}
	pieces := writePieces(t, dir, []recmuxtest.Segment{s1}, []recmuxtest.Segment{s2})

	tracks := unmarshal(t, readAll(t, buildPieces(t, pieces, recmux.NoCut, recmux.ParamsIdentical)))
	checkPayloads(t, tracks[recmuxtest.VideoTrackID], recmuxtest.VideoTrackID,
		append(samples(s1, 0, s1.VideoSamples()), samples(s2, 0, s2.VideoSamples())...))
	checkPayloads(t, tracks[recmuxtest.AudioTrackID], recmuxtest.AudioTrackID,
		append(samples(s1, 0, s1.AudioSamples()), samples(s2, 0, s2.AudioSamples())...))
}

func TestBuildPiecesTimeline(t *testing.T) {
	dir := t.TempDir()
	a, b, _ := piecesABC()
	b.AudioDelay = 70 * time.Millisecond
	pieces := writePieces(t, dir, []recmuxtest.Segment{a}, []recmuxtest.Segment{b})

	tracks := unmarshal(t, readAll(t, buildPieces(t, pieces, recmux.NoCut, recmux.ParamsIdentical)))
	video, audio := tracks[recmuxtest.VideoTrackID], tracks[recmuxtest.AudioTrackID]
	// A's video ends with sample 89 at 267000 + PTS offset 1500 + 3000.
	if got := dtsOf(video, 90); got != 271500 {
		t.Fatalf("video sample 90 (B's first) DTS = %d, want 271500", got)
	}
	if got := video.Samples[89].Duration; got != 4500 {
		t.Fatalf("A's last video duration = %d, want 4500", got)
	}
	// 271500/90000 s on the 48 kHz grid is 144800; B's audio starts 3360 ticks (70 ms) later.
	if got := dtsOf(audio, 141); got != 144800+3360 {
		t.Fatalf("audio sample 141 (B's first) DTS = %d, want %d", got, 144800+3360)
	}
	if got := audio.Samples[140].Duration; got != 4800 {
		t.Fatalf("A's last audio duration = %d, want 4800", got)
	}
	la, _ := pieceLength(t, pieces[0].Files...)
	lb, _ := pieceLength(t, pieces[1].Files...)
	if d := outputEnd(tracks) - (la + lb); d < 0 || d > 21*time.Microsecond {
		t.Fatalf("output end - sum of piece lengths = %v, want [0, 21µs]", d)
	}
}

func TestBuildPiecesSinglePieceMatchesBuild(t *testing.T) {
	t.Run("one file", func(t *testing.T) {
		dir := t.TempDir()
		seg := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 3, Audio: true}
		pieces := writePieces(t, dir, []recmuxtest.Segment{seg})
		got := readAll(t, buildPieces(t, pieces, recmux.NoCut, recmux.ParamsIdentical))
		if want := writeMP4(t, dir, base, 3*time.Second); !bytes.Equal(got, want) {
			t.Fatalf("BuildPieces (%d bytes) differs from WriteMP4 (%d bytes)", len(got), len(want))
		}
		if w := writePiecesMP4(t, pieces, recmux.NoCut, recmux.ParamsIdentical); !bytes.Equal(got, w) {
			t.Fatal("WritePiecesMP4 differs from BuildPieces")
		}
	})

	t.Run("two files", func(t *testing.T) {
		// The files of TestPieceLength: /list reports the wall duration
		// 5.5 s, the media of s2 runs to 6 s.
		dir := t.TempDir()
		s1 := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 7*time.Second, base), Parts: 3, Audio: true}
		s2Start := base.Add(2500 * time.Millisecond)
		s2 := recmuxtest.Segment{Start: s2Start, Mtxi: mtxi(2, 10*time.Second, s2Start), Parts: 3, Audio: true}
		pieces := writePieces(t, dir, []recmuxtest.Segment{s1, s2})

		tracks := unmarshal(t, writePiecesMP4(t, pieces, recmux.NoCut, recmux.ParamsIdentical))
		checkPayloads(t, tracks[recmuxtest.VideoTrackID], recmuxtest.VideoTrackID,
			append(samples(s1, 0, s1.VideoSamples()), samples(s2, 0, s2.VideoSamples())...))
		checkPayloads(t, tracks[recmuxtest.AudioTrackID], recmuxtest.AudioTrackID,
			append(samples(s1, 0, s1.AudioSamples()), samples(s2, 0, s2.AudioSamples())...))

		today := unmarshal(t, writeMP4(t, dir, base, 5500*time.Millisecond))
		if n, all := len(today[recmuxtest.VideoTrackID].Samples), s1.VideoSamples()+s2.VideoSamples(); n >= all {
			t.Fatalf("WriteMP4 with the /list duration has %d video samples, want fewer than %d", n, all)
		}
	})
}

func TestBuildPiecesRefusesMismatch(t *testing.T) {
	t.Run("SPS", func(t *testing.T) {
		dir := t.TempDir()
		a, b, _ := piecesABC()
		b.SPS = recmuxtest.AltSPS
		pieces := writePieces(t, dir, []recmuxtest.Segment{a}, []recmuxtest.Segment{b})
		_, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsIdentical)
		wantMismatch(t, err, 1)
		wantMismatch(t, recmux.WritePiecesMP4(pieces, recmux.NoCut, recmux.ParamsIdentical, &bytes.Buffer{}), 1)
		if _, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsSameCodec); err != nil {
			t.Fatalf("ParamsSameCodec: %v", err)
		}
	})

	t.Run("no audio", func(t *testing.T) {
		dir := t.TempDir()
		a, b, _ := piecesABC()
		b.Audio = false
		pieces := writePieces(t, dir, []recmuxtest.Segment{a}, []recmuxtest.Segment{b})
		for _, policy := range []recmux.ParamPolicy{recmux.ParamsIdentical, recmux.ParamsSameCodec} {
			_, err := recmux.BuildPieces(pieces, recmux.NoCut, policy)
			wantMismatch(t, err, 1)
		}
	})

	for _, tc := range []struct {
		name string
		mod  func(*recmuxtest.Segment)
	}{
		{"second file of another stream", func(s *recmuxtest.Segment) { s.Mtxi.StreamID[0] ^= 0xff }},
		{"second file without mtxi", func(s *recmuxtest.Segment) { s.Mtxi = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			a1 := session(base, 1, 1, 7*time.Second, 3)
			a2 := session(base.Add(3*time.Second), 1, 2, 10*time.Second, 3)
			tc.mod(&a2)
			_, b, _ := piecesABC()
			b.Start = base.Add(7 * time.Second)
			pieces := writePieces(t, dir, []recmuxtest.Segment{a1, a2}, []recmuxtest.Segment{b})
			_, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsSameCodec)
			if me := wantMismatch(t, err, 0); me.File != pieces[0].Files[1] {
				t.Fatalf("MismatchError.File = %q, want %q", me.File, pieces[0].Files[1])
			}
		})
	}

	t.Run("single file without mtxi", func(t *testing.T) {
		dir := t.TempDir()
		seg := recmuxtest.Segment{Start: base, Parts: 2, Audio: true}
		pieces := writePieces(t, dir, []recmuxtest.Segment{seg})
		got := readAll(t, buildPieces(t, pieces, recmux.NoCut, recmux.ParamsIdentical))
		if want := writeMP4(t, dir, base, time.Hour); !bytes.Equal(got, want) {
			t.Fatal("legacy single file: BuildPieces differs from WriteMP4")
		}
	})
}

func TestBuildPiecesRefusesPieceWithoutVideo(t *testing.T) {
	dir := t.TempDir()
	a, b, c := piecesABC()
	b.NoVideoSamples = true
	pieces := writePieces(t, dir, []recmuxtest.Segment{a}, []recmuxtest.Segment{b}, []recmuxtest.Segment{c})

	_, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsIdentical)
	if me := wantMismatch(t, err, 1); me.Reason != "no video samples" {
		t.Fatalf("Reason = %q, want %q", me.Reason, "no video samples")
	}
	if _, err := recmux.BuildPieces([]recmux.Piece{pieces[0], pieces[2]}, recmux.NoCut, recmux.ParamsIdentical); err != nil {
		t.Fatalf("[A, C]: %v", err)
	}
}

func TestBuildPiecesIncompleteTail(t *testing.T) {
	a, b, _ := piecesABC()
	bShort := b
	bShort.Parts--
	whole, err := os.ReadFile(recmuxtest.WriteSegment(t, t.TempDir(), b))
	if err != nil {
		t.Fatal(err)
	}
	lessOne, err := os.ReadFile(recmuxtest.WriteSegment(t, t.TempDir(), bShort))
	if err != nil {
		t.Fatal(err)
	}
	cut := int64(len(lessOne)) // B's last part starts here
	if string(whole[cut+4:cut+8]) != "moof" {
		t.Fatal("B's last part does not start with moof")
	}
	moofSize := int64(binary.BigEndian.Uint32(whole[cut : cut+4]))
	want := a.VideoSamples() + a.AudioSamples() + bShort.VideoSamples() + bShort.AudioSamples()

	for _, tc := range []struct {
		name string
		size int64
	}{
		{"last mdat 10 bytes short", int64(len(whole)) - 10},
		{"moof without mdat", cut + moofSize},
		{"half a box header", cut + 4},
		{"half a moof", cut + moofSize/2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pieces := writePieces(t, dir, []recmuxtest.Segment{a}, []recmuxtest.Segment{b})
			if err := os.Truncate(pieces[1].Files[0], tc.size); err != nil {
				t.Fatal(err)
			}
			l, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsIdentical)
			if err != nil {
				t.Fatalf("BuildPieces: %v", err)
			}
			if l.SampleCount() != want {
				t.Fatalf("SampleCount() = %d, want %d (all but B's last part)", l.SampleCount(), want)
			}
			if got := writePiecesMP4(t, pieces, recmux.NoCut, recmux.ParamsIdentical); !bytes.Equal(got, readAll(t, l)) {
				t.Fatal("WritePiecesMP4 differs from BuildPieces")
			}
		})
	}

	t.Run("Build", func(t *testing.T) {
		dir := t.TempDir()
		pieces := writePieces(t, dir, []recmuxtest.Segment{b})
		if err := os.Truncate(pieces[0].Files[0], int64(len(whole))-10); err != nil {
			t.Fatal(err)
		}
		if _, err := recmux.Build(dir, b.Start, time.Hour); err == nil || errors.Is(err, recmux.ErrNotFound) {
			t.Fatalf("Build err = %v, want a past-end-of-file error", err)
		}
	})
}

func TestBuildPiecesCut(t *testing.T) {
	dir := t.TempDir()
	a, b, _ := piecesABC()
	pieces := writePieces(t, dir, []recmuxtest.Segment{a}, []recmuxtest.Segment{b})
	cut := 271500*time.Second/90000 + time.Second // B's base + 1 s

	tracks := unmarshal(t, readAll(t, buildPieces(t, pieces, cut, recmux.ParamsIdentical)))
	if n := len(tracks[recmuxtest.VideoTrackID].Samples); n != 90+30 {
		t.Fatalf("video samples = %d, want %d", n, 90+30)
	}
}

// A piece whose base is within the cut margin on every track would have all
// its samples cut: it is not opened, rather than refused for want of video.
func TestBuildPiecesSkipsPieceInsideCutMargin(t *testing.T) {
	dir := t.TempDir()
	a, b, _ := piecesABC()
	pieces := writePieces(t, dir, []recmuxtest.Segment{a}, []recmuxtest.Segment{b})
	// B's base: video 271500 (A's video end), audio 144800, both at 3.0166 s.
	// 21.5 µs later the cut is video tick 271501 and audio tick 144801: one
	// tick past B's base on both tracks.
	cut := 3016688167 * time.Nanosecond
	l, err := recmux.BuildPieces(pieces, cut, recmux.ParamsIdentical)
	if err != nil {
		t.Fatalf("BuildPieces: %v", err)
	}
	if want := a.VideoSamples() + a.AudioSamples(); l.SampleCount() != want {
		t.Fatalf("samples %d, want A's %d", l.SampleCount(), want)
	}
}

func TestBuildPiecesStopsAtCut(t *testing.T) {
	dir := t.TempDir()
	a, b, _ := piecesABC()
	b.NoVideoSamples = true
	pieces := writePieces(t, dir, []recmuxtest.Segment{a}, []recmuxtest.Segment{b})
	la, _ := pieceLength(t, pieces[0].Files...)

	// B starts at the cut: not refused for want of video, not even opened.
	missing := recmux.Piece{Files: []string{filepath.Join(dir, "absent", recmuxtest.FileName(base))}}
	for _, ps := range [][]recmux.Piece{pieces, {pieces[0], missing}} {
		l, err := recmux.BuildPieces(ps, la, recmux.ParamsIdentical)
		if err != nil {
			t.Fatalf("BuildPieces: %v", err)
		}
		if want := a.VideoSamples() + a.AudioSamples(); l.SampleCount() != want {
			t.Fatalf("SampleCount() = %d, want %d", l.SampleCount(), want)
		}
	}
	if _, err := recmux.BuildPieces([]recmux.Piece{pieces[0], missing}, recmux.NoCut, recmux.ParamsIdentical); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file before the cut: err = %v, want fs.ErrNotExist", err)
	}
}

func TestBuildPiecesFreezeKeepsBytesWhenTheFileGrows(t *testing.T) {
	// The recorder rounds each part's base time on its own: B's third part
	// starts one tick after the end of the second. A layout cut at B's
	// shortest length must not change when that part arrives.
	a, b, _ := piecesABC()
	b.VideoJitter = 1
	short, grown := b, b
	short.Parts, grown.Parts = 2, 3

	dirShort, dirGrown := t.TempDir(), t.TempDir()
	ps := writePieces(t, dirShort, []recmuxtest.Segment{a}, []recmuxtest.Segment{short})
	pg := writePieces(t, dirGrown, []recmuxtest.Segment{a}, []recmuxtest.Segment{grown})
	la, _ := pieceLength(t, ps[0].Files...)
	_, sb := pieceLength(t, ps[1].Files...)
	cut := la + sb

	before := readAll(t, buildPieces(t, ps, cut, recmux.ParamsIdentical))
	after := readAll(t, buildPieces(t, pg, cut, recmux.ParamsIdentical))
	if !bytes.Equal(before, after) {
		t.Fatalf("output changed after the file grew: %d bytes, then %d", len(before), len(after))
	}
}

func TestBuildPiecesFreezeIgnoresPartStartingEarly(t *testing.T) {
	// VideoJitter -1: every part starts one tick before the previous one
	// ends. After 10 parts the video ends at 899991 ticks = 9 × 99999, so
	// the shortest length 9.9999 s is exact in nanoseconds and the 11th
	// part's first sample (899990) lies one tick before the cut.
	for _, parts := range []int{9, 10} {
		t.Run(fmt.Sprintf("%d parts", parts), func(t *testing.T) {
			b := session(base, 2, 0, 0, parts)
			b.VideoJitter = -1
			short, grown := b, b
			grown.Parts++
			ps := writePieces(t, t.TempDir(), []recmuxtest.Segment{short})
			pg := writePieces(t, t.TempDir(), []recmuxtest.Segment{grown})
			_, sb := pieceLength(t, ps[0].Files...)

			before := buildPieces(t, ps, sb, recmux.ParamsIdentical)
			after := buildPieces(t, pg, sb, recmux.ParamsIdentical)
			if want := short.VideoSamples() + short.AudioSamples(); before.SampleCount() != want {
				t.Fatalf("cut at the shortest length: %d samples, want all %d on disk", before.SampleCount(), want)
			}
			if after.SampleCount() != before.SampleCount() || !bytes.Equal(readAll(t, before), readAll(t, after)) {
				t.Fatalf("output changed after the file grew: %d samples, then %d", before.SampleCount(), after.SampleCount())
			}
		})
	}
}

func TestBuildPiecesClosedRecordingKeepsEverySample(t *testing.T) {
	// A closed recording is cut at the sum of its piece lengths, as the
	// list reports it: the output equals the uncut one.
	a1 := session(base, 1, 1, 7*time.Second, 3)
	a2 := session(base.Add(2500*time.Millisecond), 1, 2, 10*time.Second, 3)
	b := session(base.Add(7*time.Second), 2, 0, 0, 2)
	b.AudioDelay = 70 * time.Millisecond // audio ends last
	c := session(base.Add(10*time.Second), 3, 0, 0, 10)
	c.VideoJitter = -1 // ends at 899991 ticks: the length is exact in nanoseconds
	d := session(base.Add(21*time.Second), 4, 0, 0, 9)
	d.VideoJitter = 1

	for _, tc := range []struct {
		name string
		segs [][]recmuxtest.Segment
	}{
		{"one piece", [][]recmuxtest.Segment{{b}}},
		{"one piece, length exact in ns", [][]recmuxtest.Segment{{c}}},
		{"four pieces", [][]recmuxtest.Segment{{a1, a2}, {b}, {c}, {d}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pieces := writePieces(t, t.TempDir(), tc.segs...)
			var sum time.Duration
			all := 0
			for k, p := range pieces {
				l, _ := pieceLength(t, p.Files...)
				sum += l
				for _, seg := range tc.segs[k] {
					all += seg.VideoSamples() + seg.AudioSamples()
				}
			}
			cut := buildPieces(t, pieces, sum, recmux.ParamsIdentical)
			if cut.SampleCount() != all {
				t.Fatalf("cut at the summed lengths %v: %d samples, want %d", sum, cut.SampleCount(), all)
			}
			if !bytes.Equal(readAll(t, cut), readAll(t, buildPieces(t, pieces, recmux.NoCut, recmux.ParamsIdentical))) {
				t.Fatal("output cut at the summed lengths differs from the uncut one")
			}
		})
	}
}

func TestBuildPiecesTooLarge(t *testing.T) {
	dir := t.TempDir()
	seg := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 2, Audio: true}
	pieces := writePieces(t, dir, []recmuxtest.Segment{seg})
	size := buildPieces(t, pieces, recmux.NoCut, recmux.ParamsIdentical).Size()

	recmux.SetMaxOutputSize(t, size-1)
	if _, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsIdentical); !errors.Is(err, recmux.ErrTooLarge) {
		t.Fatalf("BuildPieces err = %v, want ErrTooLarge", err)
	}
	var buf bytes.Buffer
	if err := recmux.WritePiecesMP4(pieces, recmux.NoCut, recmux.ParamsIdentical, &buf); !errors.Is(err, recmux.ErrTooLarge) {
		t.Fatalf("WritePiecesMP4 err = %v, want ErrTooLarge", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("WritePiecesMP4 wrote %d bytes before refusing", buf.Len())
	}
	if _, err := recmux.Build(dir, base, time.Hour); !errors.Is(err, recmux.ErrTooLarge) {
		t.Fatalf("Build err = %v, want ErrTooLarge", err)
	}

	recmux.SetMaxOutputSize(t, size)
	if _, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsIdentical); err != nil {
		t.Fatalf("BuildPieces at the limit: %v", err)
	}
	if err := recmux.WritePiecesMP4(pieces, recmux.NoCut, recmux.ParamsIdentical, &bytes.Buffer{}); err != nil {
		t.Fatalf("WritePiecesMP4 at the limit: %v", err)
	}
	if _, err := recmux.Build(dir, base, time.Hour); err != nil {
		t.Fatalf("Build at the limit: %v", err)
	}
}

// corruptTrackID sets the track ID of the n-th tfhd box (0-based) of a file
// to 99, a track the init does not have: that part no longer parses.
func corruptTrackID(t *testing.T, path string, n int) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	at := -1
	for i, from := 0, 0; i <= n; i++ {
		k := bytes.Index(b[from:], []byte("tfhd"))
		if k < 0 {
			t.Fatalf("no tfhd #%d", n)
		}
		at, from = from+k, from+k+4
	}
	binary.BigEndian.PutUint32(b[at+8:], 99) // type, version+flags, then track_ID
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A part damaged in the middle of a file: the header walk does not see it,
// the build does, and names the file.
func TestBuildPiecesNamesTheDamagedFile(t *testing.T) {
	dir := t.TempDir()
	a, b, c := piecesABC()
	b.Parts = 4
	pieces := writePieces(t, dir, []recmuxtest.Segment{a}, []recmuxtest.Segment{b}, []recmuxtest.Segment{c})
	corruptTrackID(t, pieces[1].Files[0], 2) // the second part's first track
	if _, err := recmux.ReadFileInfo(pieces[1].Files[0]); err != nil {
		t.Fatalf("header walk: %v, want the damage unseen", err)
	}
	_, err := recmux.BuildPieces(pieces, recmux.NoCut, recmux.ParamsIdentical)
	var fe *recmux.FileError
	if !errors.As(err, &fe) || fe.Piece != 1 || fe.Path != pieces[1].Files[0] {
		t.Fatalf("err = %v, want a *FileError for piece 1, %s", err, pieces[1].Files[0])
	}
}
