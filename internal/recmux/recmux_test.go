package recmux_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/pmp4"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

var (
	base     = time.Date(2026, 12, 5, 10, 0, 0, 123456000, time.UTC)
	streamID = [16]byte{0x5c, 0x1e, 0x7a, 0x02, 0x9b, 0x44, 0x4d, 0x11, 0x8a, 0x3f, 0x60, 0x0d, 0xbe, 0xef, 0x01, 0x23}
)

func mtxi(number uint64, dts time.Duration, start time.Time) *recmux.Mtxi {
	return &recmux.Mtxi{
		StreamID:      streamID,
		SegmentNumber: number,
		DTS:           int64(dts),
		NTP:           start.UnixNano(),
	}
}

// twoSegments is one recording split into two concatenable segments
// (same stream, numbers 1 and 2), video and audio.
func twoSegments() (recmuxtest.Segment, recmuxtest.Segment) {
	s1 := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 7*time.Second, base), Parts: 3, Audio: true}
	s2Start := base.Add(3 * time.Second)
	s2 := recmuxtest.Segment{Start: s2Start, Mtxi: mtxi(2, 10*time.Second, s2Start), Parts: 3, Audio: true}
	return s1, s2
}

func writeMP4(t *testing.T, dir string, start time.Time, d time.Duration) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := recmux.WriteMP4(dir, start, d, &buf); err != nil {
		t.Fatalf("WriteMP4: %v", err)
	}
	return buf.Bytes()
}

func build(t *testing.T, dir string, start time.Time, d time.Duration) *recmux.Layout {
	t.Helper()
	l, err := recmux.Build(dir, start, d)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return l
}

func readAll(t *testing.T, l *recmux.Layout) []byte {
	t.Helper()
	r, err := l.Open()
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	return b
}

// buildMatchesWriteMP4 builds the layout, checks that reading it yields the
// WriteMP4 bytes and returns them.
func buildMatchesWriteMP4(t *testing.T, dir string, start time.Time, d time.Duration) (*recmux.Layout, []byte) {
	t.Helper()
	want := writeMP4(t, dir, start, d)
	l := build(t, dir, start, d)
	got := readAll(t, l)
	if !bytes.Equal(got, want) {
		t.Fatalf("reader output (%d bytes) differs from WriteMP4 (%d bytes)", len(got), len(want))
	}
	if int64(len(got)) != l.Size() {
		t.Fatalf("read %d bytes, Size() = %d", len(got), l.Size())
	}
	return l, got
}

func unmarshal(t *testing.T, b []byte) map[int]*pmp4.Track {
	t.Helper()
	var p pmp4.Presentation
	if err := p.Unmarshal(bytes.NewReader(b)); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	tracks := make(map[int]*pmp4.Track)
	for _, tr := range p.Tracks {
		tracks[tr.ID] = tr
	}
	return tracks
}

type sampleID struct {
	seg recmuxtest.Segment
	n   int
}

func samples(seg recmuxtest.Segment, from, to int) []sampleID {
	var out []sampleID
	for n := from; n < to; n++ {
		out = append(out, sampleID{seg, n})
	}
	return out
}

// checkPayloads compares every sample payload of a track with the fixture.
func checkPayloads(t *testing.T, tr *pmp4.Track, track int, want []sampleID) {
	t.Helper()
	if tr == nil {
		t.Fatalf("track %d missing", track)
	}
	if len(tr.Samples) != len(want) {
		t.Fatalf("track %d: %d samples, want %d", track, len(tr.Samples), len(want))
	}
	for i, sa := range tr.Samples {
		pl, err := sa.GetPayload()
		if err != nil {
			t.Fatalf("track %d sample %d: %v", track, i, err)
		}
		exp := recmuxtest.SamplePayload(want[i].seg, track, want[i].n)
		if !bytes.Equal(pl, exp) {
			t.Fatalf("track %d sample %d: payload mismatch", track, i)
		}
	}
}

// headerSize is the size of ftyp + moov + the mdat box header.
func headerSize(t *testing.T, b []byte) int64 {
	t.Helper()
	ftyp := int64(binary.BigEndian.Uint32(b[0:4]))
	moov := int64(binary.BigEndian.Uint32(b[ftyp : ftyp+4]))
	if string(b[ftyp+moov+4:ftyp+moov+8]) != "mdat" {
		t.Fatal("mdat not after moov")
	}
	return ftyp + moov + 8
}

func TestReaderMatchesWriteMP4(t *testing.T) {
	dir := t.TempDir()
	s1, s2 := twoSegments()
	recmuxtest.WriteSegment(t, dir, s1)
	recmuxtest.WriteSegment(t, dir, s2)

	l, got := buildMatchesWriteMP4(t, dir, s1.Start, time.Hour)

	wantCount := s1.VideoSamples() + s2.VideoSamples() + s1.AudioSamples() + s2.AudioSamples()
	if l.SampleCount() != wantCount {
		t.Fatalf("SampleCount() = %d, want %d", l.SampleCount(), wantCount)
	}

	tracks := unmarshal(t, got)
	if len(tracks) != 2 {
		t.Fatalf("%d tracks, want 2", len(tracks))
	}
	video := tracks[recmuxtest.VideoTrackID]
	checkPayloads(t, video, recmuxtest.VideoTrackID,
		append(samples(s1, 0, s1.VideoSamples()), samples(s2, 0, s2.VideoSamples())...))
	if video.Samples[0].IsNonSyncSample {
		t.Fatal("first video sample is not a sync sample")
	}
	checkPayloads(t, tracks[recmuxtest.AudioTrackID], recmuxtest.AudioTrackID,
		append(samples(s1, 0, s1.AudioSamples()), samples(s2, 0, s2.AudioSamples())...))
}

func TestReaderRanges(t *testing.T) {
	dir := t.TempDir()
	s1, s2 := twoSegments()
	recmuxtest.WriteSegment(t, dir, s1)
	recmuxtest.WriteSegment(t, dir, s2)

	l := build(t, dir, s1.Start, time.Hour)
	full := readAll(t, l)
	size := l.Size()

	r, err := l.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	check := func(off, n int64) {
		t.Helper()
		pos, err := r.Seek(off, io.SeekStart)
		if err != nil || pos != off {
			t.Fatalf("Seek(%d) = %d, %v", off, pos, err)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			t.Fatalf("ReadFull(%d, %d): %v", off, n, err)
		}
		if !bytes.Equal(buf, full[off:off+n]) {
			t.Fatalf("range %d+%d differs from full output", off, n)
		}
	}

	// Boundaries: header/mdat, between two samples of one file, first sample
	// taken from the second file.
	hdr := headerSize(t, full)
	sample1 := int64(bytes.Index(full, recmuxtest.SamplePayload(s1, recmuxtest.VideoTrackID, 1)))
	fileVideo := int64(bytes.Index(full, recmuxtest.SamplePayload(s2, recmuxtest.VideoTrackID, 0)))
	fileAudio := int64(bytes.Index(full, recmuxtest.SamplePayload(s2, recmuxtest.AudioTrackID, 0)))
	if sample1 <= hdr || fileVideo <= hdr || fileAudio <= hdr {
		t.Fatalf("payloads not found: %d %d %d", sample1, fileVideo, fileAudio)
	}
	file2 := min(fileVideo, fileAudio)
	for _, b := range []int64{hdr, sample1, file2} {
		check(b-1, 2)
		check(b-37, 100)
		check(b, 1)
	}
	check(0, size)
	check(0, hdr+1)
	check(size-1, 1)

	rng := rand.New(rand.NewSource(20261205))
	for range 200 {
		off := rng.Int63n(size)
		n := 1 + rng.Int63n(min(size-off, 64*1024))
		check(off, n)
	}

	// Relative seeks.
	if pos, err := r.Seek(-10, io.SeekEnd); err != nil || pos != size-10 {
		t.Fatalf("Seek(-10, End) = %d, %v", pos, err)
	}
	if pos, err := r.Seek(-5, io.SeekCurrent); err != nil || pos != size-15 {
		t.Fatalf("Seek(-5, Current) = %d, %v", pos, err)
	}
	tail, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(tail, full[size-15:]) {
		t.Fatalf("tail read: %d bytes, %v", len(tail), err)
	}

	// End of file and invalid seeks.
	for _, off := range []int64{size, size + 100} {
		if _, err := r.Seek(off, io.SeekStart); err != nil {
			t.Fatalf("Seek(%d): %v", off, err)
		}
		if n, err := r.Read(make([]byte, 10)); n != 0 || err != io.EOF {
			t.Fatalf("Read at %d = %d, %v; want 0, EOF", off, n, err)
		}
	}
	if _, err := r.Seek(-1, io.SeekStart); err == nil {
		t.Fatal("negative Seek succeeded")
	}
	if _, err := r.Seek(0, 42); err == nil {
		t.Fatal("Seek with invalid whence succeeded")
	}
}

func TestBuildStartInsideSegment(t *testing.T) {
	dir := t.TempDir()
	seg := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 5, Audio: true}
	recmuxtest.WriteSegment(t, dir, seg)

	_, got := buildMatchesWriteMP4(t, dir, base.Add(2500*time.Millisecond), 2*time.Second)

	// GOP trimming keeps the key frame at 2.0 s (sample 60); samples run
	// until DTS 4.5 s (sample 134).
	tracks := unmarshal(t, got)
	video := tracks[recmuxtest.VideoTrackID]
	checkPayloads(t, video, recmuxtest.VideoTrackID, samples(seg, 60, 135))
	if video.Samples[0].IsNonSyncSample {
		t.Fatal("first video sample is not a sync sample")
	}

	t.Run("start before first segment", func(t *testing.T) {
		_, got := buildMatchesWriteMP4(t, dir, base.Add(-10*time.Second), time.Hour)
		tracks := unmarshal(t, got)
		checkPayloads(t, tracks[recmuxtest.VideoTrackID], recmuxtest.VideoTrackID, samples(seg, 0, seg.VideoSamples()))
		checkPayloads(t, tracks[recmuxtest.AudioTrackID], recmuxtest.AudioTrackID, samples(seg, 0, seg.AudioSamples()))
	})
}

func TestBuildStopsAtSegmentGap(t *testing.T) {
	afterS1 := func(s1 recmuxtest.Segment, gap time.Duration) time.Time {
		return s1.Start.Add(time.Duration(s1.Parts)*time.Second + gap)
	}

	for _, tc := range []struct {
		name   string
		segs   func() (recmuxtest.Segment, recmuxtest.Segment)
		joined bool
	}{
		{"mtxi numbers 1 and 3", func() (recmuxtest.Segment, recmuxtest.Segment) {
			s1 := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 7*time.Second, base), Parts: 2, Audio: true}
			s2Start := afterS1(s1, 0)
			return s1, recmuxtest.Segment{Start: s2Start, Mtxi: mtxi(3, 9*time.Second, s2Start), Parts: 2, Audio: true}
		}, false},
		{"mtxi other stream", func() (recmuxtest.Segment, recmuxtest.Segment) {
			s1 := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 7*time.Second, base), Parts: 2, Audio: true}
			s2Start := afterS1(s1, 0)
			m := mtxi(2, 9*time.Second, s2Start)
			m.StreamID[0] ^= 0xff
			return s1, recmuxtest.Segment{Start: s2Start, Mtxi: m, Parts: 2, Audio: true}
		}, false},
		{"legacy 5 s gap", func() (recmuxtest.Segment, recmuxtest.Segment) {
			s1 := recmuxtest.Segment{Start: base, Parts: 2, Audio: true}
			return s1, recmuxtest.Segment{Start: afterS1(s1, 5*time.Second), Parts: 2, Audio: true}
		}, false},
		{"legacy within tolerance", func() (recmuxtest.Segment, recmuxtest.Segment) {
			s1 := recmuxtest.Segment{Start: base, Parts: 2, Audio: true}
			return s1, recmuxtest.Segment{Start: afterS1(s1, 500*time.Millisecond), Parts: 2, Audio: true}
		}, true},
		{"mtxi numbers 1 and 2", func() (recmuxtest.Segment, recmuxtest.Segment) {
			s1 := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 7*time.Second, base), Parts: 2, Audio: true}
			s2Start := afterS1(s1, 5*time.Second)
			return s1, recmuxtest.Segment{Start: s2Start, Mtxi: mtxi(2, 9*time.Second, s2Start), Parts: 2, Audio: true}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			s1, s2 := tc.segs()
			recmuxtest.WriteSegment(t, dir, s1)
			recmuxtest.WriteSegment(t, dir, s2)

			l, got := buildMatchesWriteMP4(t, dir, s1.Start, time.Hour)

			wantVideo := samples(s1, 0, s1.VideoSamples())
			wantAudio := samples(s1, 0, s1.AudioSamples())
			if tc.joined {
				wantVideo = append(wantVideo, samples(s2, 0, s2.VideoSamples())...)
				wantAudio = append(wantAudio, samples(s2, 0, s2.AudioSamples())...)
			}
			if l.SampleCount() != len(wantVideo)+len(wantAudio) {
				t.Fatalf("SampleCount() = %d, want %d", l.SampleCount(), len(wantVideo)+len(wantAudio))
			}
			tracks := unmarshal(t, got)
			checkPayloads(t, tracks[recmuxtest.VideoTrackID], recmuxtest.VideoTrackID, wantVideo)
			checkPayloads(t, tracks[recmuxtest.AudioTrackID], recmuxtest.AudioTrackID, wantAudio)
		})
	}
}

func TestBuildNotFound(t *testing.T) {
	t.Run("empty directory", func(t *testing.T) {
		if _, err := recmux.Build(t.TempDir(), base, time.Hour); !errors.Is(err, recmux.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("no matching file names", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"notes.txt", "2026-12-05_10-00-00-123456.ts", "2026-12-05_10-00-00.mp4"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(filepath.Join(dir, recmuxtest.FileName(base)), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := recmux.Build(dir, base, time.Hour); !errors.Is(err, recmux.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("missing directory", func(t *testing.T) {
		_, err := recmux.Build(filepath.Join(t.TempDir(), "absent"), base, time.Hour)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("err = %v, want fs.ErrNotExist", err)
		}
	})

	dir := t.TempDir()
	seg := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 2, Audio: true}
	recmuxtest.WriteSegment(t, dir, seg)

	t.Run("start after last segment", func(t *testing.T) {
		start := base.Add(10 * time.Second)
		if _, err := recmux.Build(dir, start, 5*time.Second); !errors.Is(err, recmux.ErrNotFound) {
			t.Fatalf("Build err = %v, want ErrNotFound", err)
		}
		if err := recmux.WriteMP4(dir, start, 5*time.Second, io.Discard); !errors.Is(err, recmux.ErrNotFound) {
			t.Fatalf("WriteMP4 err = %v, want ErrNotFound", err)
		}
	})

	t.Run("end before first segment", func(t *testing.T) {
		if _, err := recmux.Build(dir, base.Add(-time.Hour), time.Minute); !errors.Is(err, recmux.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})
}

func TestReaderStableWhileSegmentGrows(t *testing.T) {
	dir := t.TempDir()
	s1, s2 := twoSegments()
	recmuxtest.WriteSegment(t, dir, s1)
	s2.Parts = 2
	p2 := recmuxtest.WriteSegment(t, dir, s2)

	l, want := buildMatchesWriteMP4(t, dir, s1.Start, time.Hour)

	// The recorder appends one more part: same file, written with 3 parts,
	// shares the first bytes.
	s2.Parts = 3
	grown, err := os.ReadFile(recmuxtest.WriteSegment(t, t.TempDir(), s2))
	if err != nil {
		t.Fatal(err)
	}
	cur, err := os.ReadFile(p2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(grown, cur) {
		t.Fatal("grown segment does not extend the current one")
	}
	f, err := os.OpenFile(p2, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(grown[len(cur):]); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if got := readAll(t, l); !bytes.Equal(got, want) {
		t.Fatal("reader output changed after the segment grew")
	}
	if l2 := build(t, dir, s1.Start, time.Hour); l2.SampleCount() <= l.SampleCount() {
		t.Fatalf("rebuilt layout has %d samples, want more than %d", l2.SampleCount(), l.SampleCount())
	}
}

func TestOpenMissingFile(t *testing.T) {
	dir := t.TempDir()
	s1, s2 := twoSegments()
	recmuxtest.WriteSegment(t, dir, s1)
	p2 := recmuxtest.WriteSegment(t, dir, s2)

	l := build(t, dir, s1.Start, time.Hour)
	if err := os.Remove(p2); err != nil {
		t.Fatal(err)
	}
	r, err := l.Open()
	if err == nil {
		r.Close()
		t.Fatal("Open succeeded with a missing segment file")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want fs.ErrNotExist", err)
	}
}

func TestBuildFailsWhenSampleIsPastEndOfFile(t *testing.T) {
	dir := t.TempDir()
	seg := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 2, Audio: true}
	p := recmuxtest.WriteSegment(t, dir, seg)

	// The last part's mdat is only partly on disk.
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, fi.Size()-10); err != nil {
		t.Fatal(err)
	}

	if err := recmux.WriteMP4(dir, base, time.Hour, io.Discard); err == nil || errors.Is(err, recmux.ErrNotFound) {
		t.Fatalf("WriteMP4 err = %v, want a read error", err)
	}
	if _, err := recmux.Build(dir, base, time.Hour); err == nil || errors.Is(err, recmux.ErrNotFound) {
		t.Fatalf("Build err = %v, want a past-end-of-file error", err)
	}
}
