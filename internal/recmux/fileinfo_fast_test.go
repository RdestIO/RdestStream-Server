package recmux_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

// sameFileInfo checks that ReadFileInfo's header walk gives what parsing
// every part gives, for path cut at size bytes.
func sameFileInfo(t *testing.T, path string, size int64) {
	t.Helper()
	fast, ferr := recmux.ReadFileInfoPrefix(path, size, false)
	full, uerr := recmux.ReadFileInfoPrefix(path, size, true)
	if (ferr == nil) != (uerr == nil) {
		t.Fatalf("%s cut at %d: header walk err %v, full parse err %v", filepath.Base(path), size, ferr, uerr)
	}
	if ferr == nil && !reflect.DeepEqual(fast, full) {
		t.Fatalf("%s cut at %d:\nheader walk %+v\nfull parse  %+v", filepath.Base(path), size, fast.Spans, full.Spans)
	}
}

// cutPoints are the whole size, every step bytes, and the last tail bytes
// one by one: every state of a file being written, at that granularity.
func cutPoints(size, step, tail int64) []int64 {
	var out []int64
	for c := int64(0); c < size; c += step {
		out = append(out, c)
	}
	for c := max(0, size-tail); c <= size; c++ {
		out = append(out, c)
	}
	return out
}

func TestReadFileInfoFastMatchesFull(t *testing.T) {
	dir := t.TempDir()
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	segs := []recmuxtest.Segment{
		{Start: at(0), Mtxi: mtxi(1, 0, at(0)), Parts: 3, Audio: true},
		{Start: at(1), Mtxi: mtxi(1, 0, at(1)), Parts: 4},                                    // video only
		{Start: at(2), Mtxi: mtxi(1, 0, at(2)), Parts: 4, Audio: true, NoVideoSamples: true}, // audio samples only
		{Start: at(3), Mtxi: mtxi(1, 0, at(3)), Parts: 4, Audio: true, AudioDelay: 70 * time.Millisecond},
		{Start: at(4), Mtxi: mtxi(1, 0, at(4)), Parts: 6, Audio: true, VideoJitter: 1},
		{Start: at(5), Mtxi: mtxi(1, 0, at(5)), Parts: 10, Audio: true, VideoJitter: -1},
		{Start: at(6), Parts: 2, Audio: true}, // legacy, no mtxi
		{Start: at(7), Mtxi: mtxi(1, 0, at(7)), Parts: 0, Audio: true},
		{Start: at(8), Mtxi: mtxi(1, 0, at(8)), Parts: 2, Audio: true, SPS: recmuxtest.AltSPS},
	}
	for _, seg := range segs {
		p := recmuxtest.WriteSegment(t, dir, seg)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cutPoints(fi.Size(), 1013, 300) {
			sameFileInfo(t, p, c)
		}
	}
}

// TestCorpusFileInfoFastMatchesFull: every file of the real MediaMTX corpus
// (sets a-d), whole and cut short at many points.
func TestCorpusFileInfoFastMatchesFull(t *testing.T) {
	dir := corpusDir(t)
	files := 0
	for _, set := range []string{"a", "b", "c", "d"} {
		names, err := filepath.Glob(filepath.Join(dir, set, "*.mp4"))
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range names {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range cutPoints(fi.Size(), max(fi.Size()/12, 1), 0) {
				sameFileInfo(t, p, c)
			}
			for k := int64(1); k <= 24; k++ { // inside the last parts
				sameFileInfo(t, p, fi.Size()-k*977)
			}
			sameFileInfo(t, p, fi.Size())
			files++
		}
	}
	if files == 0 {
		t.Fatal("no corpus files")
	}
	t.Logf("%d files", files)
}
