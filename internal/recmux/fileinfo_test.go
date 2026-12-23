package recmux_test

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

func readFileInfo(t *testing.T, path string) recmux.FileInfo {
	t.Helper()
	info, err := recmux.ReadFileInfo(path)
	if err != nil {
		t.Fatalf("ReadFileInfo(%s): %v", filepath.Base(path), err)
	}
	return info
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

func TestReadFileInfo(t *testing.T) {
	seg := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 7*time.Second, base), Parts: 3, Audio: true}
	p := recmuxtest.WriteSegment(t, t.TempDir(), seg)
	info := readFileInfo(t, p)

	if info.Path != p || !info.Start.Equal(base) || info.Size != fileSize(t, p) {
		t.Fatalf("Path=%q Start=%v Size=%d; want %q, %v, %d", info.Path, info.Start, info.Size, p, base, fileSize(t, p))
	}
	if len(info.Tracks) != 2 || info.Mtxi == nil || info.Mtxi.SegmentNumber != 1 {
		t.Fatalf("tracks=%d mtxi=%+v; want 2 tracks, segment number 1", len(info.Tracks), info.Mtxi)
	}
	// Sample 89 is odd and non-sync: PTS offset 1500 past its DTS 267000.
	if got, want := info.Spans[recmuxtest.VideoTrackID], (recmux.TrackSpan{End: 3*90000 + 1500, NextDTS: 3 * 90000}); got != want {
		t.Fatalf("video span = %+v, want %+v", got, want)
	}
	if got, want := info.Spans[recmuxtest.AudioTrackID], (recmux.TrackSpan{End: 141 * 1024, NextDTS: 141 * 1024}); got != want {
		t.Fatalf("audio span = %+v, want %+v", got, want)
	}
}

func TestReadFileInfoIncompleteTail(t *testing.T) {
	seg := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 3, Audio: true}
	whole, err := os.ReadFile(recmuxtest.WriteSegment(t, t.TempDir(), seg))
	if err != nil {
		t.Fatal(err)
	}
	seg.Parts = 2
	twoParts, err := os.ReadFile(recmuxtest.WriteSegment(t, t.TempDir(), seg))
	if err != nil {
		t.Fatal(err)
	}
	cut := int64(len(twoParts)) // the third part starts here
	moofSize := int64(binary.BigEndian.Uint32(whole[cut : cut+4]))
	if string(whole[cut+4:cut+8]) != "moof" {
		t.Fatal("third part does not start with moof")
	}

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
			p := filepath.Join(t.TempDir(), recmuxtest.FileName(base))
			if err := os.WriteFile(p, whole[:tc.size], 0o644); err != nil {
				t.Fatal(err)
			}
			info := readFileInfo(t, p)
			if v, a := info.Spans[recmuxtest.VideoTrackID], info.Spans[recmuxtest.AudioTrackID]; a.NextDTS != 94*1024 || v.NextDTS != 2*90000 {
				t.Fatalf("video %+v audio %+v; want 60 and 94 samples, video NextDTS 180000", v, a)
			}
			if info.Size != tc.size {
				t.Fatalf("Size = %d, want %d", info.Size, tc.size)
			}
		})
	}
}

func TestReadFileInfoErrors(t *testing.T) {
	dir := t.TempDir()

	garbage := filepath.Join(dir, recmuxtest.FileName(base))
	if err := os.WriteFile(garbage, []byte("not an mp4, just some bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := recmux.ReadFileInfo(garbage); err == nil {
		t.Fatal("garbage file: err = nil, want an error")
	}

	full, err := os.ReadFile(recmuxtest.WriteSegment(t, t.TempDir(), recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 1}))
	if err != nil {
		t.Fatal(err)
	}
	ftyp := binary.BigEndian.Uint32(full[0:4])
	cutMoov := filepath.Join(t.TempDir(), recmuxtest.FileName(base))
	if err := os.WriteFile(cutMoov, full[:ftyp+20], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := recmux.ReadFileInfo(cutMoov); err == nil {
		t.Fatal("truncated moov: err = nil, want an error")
	}

	badName := filepath.Join(t.TempDir(), "recording.mp4")
	if err := os.WriteFile(badName, full, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := recmux.ReadFileInfo(badName); err == nil {
		t.Fatal("file name without a start time: err = nil, want an error")
	}

	initOnly := readFileInfo(t, recmuxtest.WriteSegment(t, t.TempDir(), recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 0, Audio: true}))
	if len(initOnly.Spans) != 0 || len(initOnly.Tracks) != 2 {
		t.Fatalf("init only: spans %+v, %d tracks; want no spans, 2 tracks", initOnly.Spans, len(initOnly.Tracks))
	}

	legacy := readFileInfo(t, recmuxtest.WriteSegment(t, t.TempDir(), recmuxtest.Segment{Start: base, Parts: 1}))
	if legacy.Mtxi != nil || legacy.Spans[recmuxtest.VideoTrackID].NextDTS != 30*3000 {
		t.Fatalf("legacy: mtxi %+v, video %+v; want nil, 30 samples", legacy.Mtxi, legacy.Spans[recmuxtest.VideoTrackID])
	}

	noVideo := readFileInfo(t, recmuxtest.WriteSegment(t, t.TempDir(),
		recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 2, Audio: true, NoVideoSamples: true}))
	if _, ok := noVideo.Spans[recmuxtest.VideoTrackID]; ok || noVideo.Spans[recmuxtest.AudioTrackID].NextDTS != 94*1024 || len(noVideo.Tracks) != 2 {
		t.Fatalf("no video samples: spans %+v, %d tracks; want audio only, 2 tracks", noVideo.Spans, len(noVideo.Tracks))
	}
	if recmux.HasVideoSamples([]recmux.FileInfo{noVideo}) {
		t.Fatal("HasVideoSamples(no video samples) = true")
	}
	if !recmux.HasVideoSamples([]recmux.FileInfo{noVideo, legacy}) {
		t.Fatal("HasVideoSamples(with a normal file) = false")
	}
	if recmux.HasVideoSamples([]recmux.FileInfo{initOnly}) {
		t.Fatal("HasVideoSamples(init only) = true")
	}
}

func TestPieceLength(t *testing.T) {
	dir := t.TempDir()
	s1 := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 7*time.Second, base), Parts: 3, Audio: true}
	s2Start := base.Add(2500 * time.Millisecond)
	s2 := recmuxtest.Segment{Start: s2Start, Mtxi: mtxi(2, 10*time.Second, s2Start), Parts: 3, Audio: true}
	files := []recmux.FileInfo{
		readFileInfo(t, recmuxtest.WriteSegment(t, dir, s1)),
		readFileInfo(t, recmuxtest.WriteSegment(t, dir, s2)),
	}

	// Video ends at 270000 + 271500 ticks; its next DTS is 270000 + 270000
	// (audio: 288384/48000 = 6.008 s for both).
	longest, shortest := recmux.PieceLength(files)
	if want := 6*time.Second + 16666666*time.Nanosecond; longest != want {
		t.Fatalf("longest = %v, want %v", longest, want)
	}
	if shortest != 6*time.Second {
		t.Fatalf("shortest = %v, want 6s", shortest)
	}

	noVideo := readFileInfo(t, recmuxtest.WriteSegment(t, t.TempDir(),
		recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 2, Audio: true, NoVideoSamples: true}))
	if longest, shortest := recmux.PieceLength([]recmux.FileInfo{noVideo}); shortest != 0 || longest != 94*1024*time.Second/48000 {
		t.Fatalf("no video samples: longest %v shortest %v; want 2.005333s, 0", longest, shortest)
	}

	initOnly := readFileInfo(t, recmuxtest.WriteSegment(t, t.TempDir(),
		recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 0, Audio: true}))
	if longest, shortest := recmux.PieceLength([]recmux.FileInfo{initOnly}); longest != 0 || shortest != 0 {
		t.Fatalf("init only: longest %v shortest %v; want 0, 0", longest, shortest)
	}
}

// A track time scale of 0 would divide by zero in PieceLength (outside
// ReadFileInfo's recover): the file is refused (mediacommon's init parser
// answers "invalid timescale").
func TestReadFileInfoRejectsZeroTimeScale(t *testing.T) {
	path := recmuxtest.WriteSegment(t, t.TempDir(), recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 2, Audio: true})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	i := bytes.Index(b, []byte("mdhd")) // the first track's media header
	if i < 0 {
		t.Fatal("no mdhd")
	}
	at := i + 16 // type, version+flags, creation, modification (32-bit)
	if b[i+4] == 1 {
		at = i + 24 // 64-bit times
	}
	binary.BigEndian.PutUint32(b[at:], 0)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := recmux.ReadFileInfo(path)
	if err == nil {
		t.Fatalf("time scale 0 read without an error (tracks %d)", len(info.Tracks))
	}
}
