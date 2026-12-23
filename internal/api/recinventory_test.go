package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

var invBase = time.Date(2026, 12, 5, 10, 0, 0, 123456000, time.UTC)

// invMtxi is the mtxi of segment number of publisher session stream.
func invMtxi(stream byte, number uint64, dts time.Duration) *recmux.Mtxi {
	return &recmux.Mtxi{StreamID: [16]byte{stream, 0x5c, 0x1e}, SegmentNumber: number, DTS: int64(dts)}
}

// invSetMtime sets the modification time of a file.
func invSetMtime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// invWrite writes seg into dir with a modification time an hour ago.
func invWrite(t *testing.T, dir string, seg recmuxtest.Segment) string {
	t.Helper()
	p := recmuxtest.WriteSegment(t, dir, seg)
	invSetMtime(t, p, time.Now().Add(-time.Hour))
	return p
}

func invSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

func invList(start time.Time, seconds float64) recordingSegment {
	return recordingSegment{Start: start.Format(time.RFC3339Nano), Duration: seconds}
}

// invPieceA is one publisher session in two files (stream X, numbers 1 and
// 2): it plays 6.016666666 s (video end), its next DTS is at 6 s.
func invPieceA() (recmuxtest.Segment, recmuxtest.Segment) {
	s2Start := invBase.Add(2500 * time.Millisecond)
	return recmuxtest.Segment{Start: invBase, Mtxi: invMtxi('X', 1, 7*time.Second), Parts: 3, Audio: true},
		recmuxtest.Segment{Start: s2Start, Mtxi: invMtxi('X', 2, 10*time.Second), Parts: 3, Audio: true}
}

const (
	invALongest  = 6*time.Second + 16666666*time.Nanosecond
	invAShortest = 6 * time.Second
)

func filePaths(files []recmux.FileInfo) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}

func TestInventoryAssignsFilesByName(t *testing.T) {
	dir := t.TempDir()
	s1, s2 := invPieceA()
	p1, p2 := invWrite(t, dir, s1), invWrite(t, dir, s2)
	// Between A and B by name, but another session: not part of A.
	zStart := invBase.Add(5600 * time.Millisecond)
	invWrite(t, dir, recmuxtest.Segment{Start: zStart, Mtxi: invMtxi('Z', 3, 0), Parts: 1, Audio: true})
	bStart := invBase.Add(invALongest + 500*time.Millisecond).Truncate(time.Microsecond)
	pb := invWrite(t, dir, recmuxtest.Segment{Start: bStart, Mtxi: invMtxi('Y', 1, 0), Parts: 3, Audio: true})

	// /list order does not matter.
	got := inventoryPieces([]recordingSegment{invList(bStart, 3), invList(invBase, 5.5)}, dir, newRecFileCache(), time.Now(), recPublisher{})
	if len(got) != 2 {
		t.Fatalf("%d pieces, want 2", len(got))
	}
	a, b := got[0], got[1]
	if !a.Start.Equal(invBase) || !b.Start.Equal(bStart) {
		t.Fatalf("starts %v, %v; want %v, %v", a.Start, b.Start, invBase, bStart)
	}
	if paths := filePaths(a.Files); len(paths) != 2 || paths[0] != p1 || paths[1] != p2 {
		t.Fatalf("A files = %v, want [%s %s]", paths, p1, p2)
	}
	if paths := filePaths(b.Files); len(paths) != 1 || paths[0] != pb {
		t.Fatalf("B files = %v, want [%s]", paths, pb)
	}
	if a.Size == nil || *a.Size != invSize(t, p1)+invSize(t, p2) {
		t.Fatalf("A size = %v, want %d", a.Size, invSize(t, p1)+invSize(t, p2))
	}
	if b.Size == nil || *b.Size != invSize(t, pb) {
		t.Fatalf("B size = %v, want %d", b.Size, invSize(t, pb))
	}
	if !a.Readable || !a.HasVideo || a.InProgress || a.Duration != invALongest {
		t.Fatalf("A = readable %v video %v in progress %v duration %v; want true, true, false, %v",
			a.Readable, a.HasVideo, a.InProgress, a.Duration, invALongest)
	}
	// 3 parts: video end 270000 + 1500 ticks.
	if !b.Readable || b.Duration != 3*time.Second+16666666*time.Nanosecond {
		t.Fatalf("B = readable %v duration %v", b.Readable, b.Duration)
	}
}

// invGarbage writes a file the reader rejects, named after start, an hour old.
func invGarbage(t *testing.T, dir string, start time.Time) string {
	t.Helper()
	p := filepath.Join(dir, recmuxtest.FileName(start))
	if err := os.WriteFile(p, []byte("not an mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	invSetMtime(t, p, time.Now().Add(-time.Hour))
	return p
}

// A file of the session that cannot be read does not cut the session's later
// files off its piece.
func TestInventoryContinuesPastUnreadableFile(t *testing.T) {
	dir := t.TempDir()
	f1 := invWrite(t, dir, recmuxtest.Segment{Start: invBase, Mtxi: invMtxi('X', 1, 0), Parts: 2, Audio: true})
	f2 := invGarbage(t, dir, invBase.Add(2*time.Second))
	f3 := invWrite(t, dir, recmuxtest.Segment{Start: invBase.Add(4 * time.Second), Mtxi: invMtxi('X', 3, 4*time.Second), Parts: 2, Audio: true})
	// Another session's file before the next piece: not A's.
	invWrite(t, dir, recmuxtest.Segment{Start: invBase.Add(6 * time.Second), Mtxi: invMtxi('Z', 4, 0), Parts: 1, Audio: true})
	bStart := invBase.Add(10 * time.Second)
	invWrite(t, dir, recmuxtest.Segment{Start: bStart, Mtxi: invMtxi('Y', 1, 0), Parts: 2, Audio: true})

	got := inventoryPieces([]recordingSegment{invList(invBase, 6.5), invList(bStart, 2)}, dir, newRecFileCache(), time.Now(), recPublisher{})
	if len(got) != 2 {
		t.Fatalf("%d pieces, want 2", len(got))
	}
	a := got[0]
	if paths := filePaths(a.Files); len(paths) != 3 || paths[0] != f1 || paths[1] != f2 || paths[2] != f3 {
		t.Fatalf("A files = %v, want [%s %s %s]", paths, f1, f2, f3)
	}
	if want := invSize(t, f1) + invSize(t, f2) + invSize(t, f3); a.Readable || a.Size == nil || *a.Size != want {
		t.Fatalf("A = readable %v size %v, want false, %d", a.Readable, a.Size, want)
	}

	// The next readable file must continue the numbering across the
	// unreadable ones: X 2 after X 1 and one unreadable file is not X's next.
	dir2 := t.TempDir()
	g1 := invWrite(t, dir2, recmuxtest.Segment{Start: invBase, Mtxi: invMtxi('X', 1, 0), Parts: 2, Audio: true})
	g2 := invGarbage(t, dir2, invBase.Add(2*time.Second))
	invWrite(t, dir2, recmuxtest.Segment{Start: invBase.Add(4 * time.Second), Mtxi: invMtxi('X', 2, 4*time.Second), Parts: 2, Audio: true})
	got = inventoryPieces([]recordingSegment{invList(invBase, 6.5)}, dir2, newRecFileCache(), time.Now(), recPublisher{})
	if paths := filePaths(got[0].Files); len(paths) != 2 || paths[0] != g1 || paths[1] != g2 {
		t.Fatalf("files = %v, want [%s %s]", paths, g1, g2)
	}
}

// A file MediaMTX has just created after the last piece's files (an hour
// rollover, or a session that appeared after /list was read) may not be
// readable yet: it does not make the piece unreadable, but the piece counts
// as written now.
func TestInventoryNewUnreadableTrailingFile(t *testing.T) {
	for _, tc := range []struct {
		name     string
		age      time.Duration
		assigned bool
	}{
		{"just created", time.Second, false},
		{"quiet for 20 s", 20 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			b1 := invWrite(t, dir, recmuxtest.Segment{Start: invBase, Mtxi: invMtxi('B', 1, 0), Parts: 2, Audio: true})
			b2 := filepath.Join(dir, recmuxtest.FileName(invBase.Add(2*time.Second)))
			if err := os.WriteFile(b2, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			invSetMtime(t, b2, time.Now().Add(-tc.age))
			p := inventoryPieces([]recordingSegment{invList(invBase, 2)}, dir, newRecFileCache(), time.Now(), recPublisher{})[0]
			if tc.assigned {
				if len(p.Files) != 2 || p.Readable {
					t.Fatalf("files %v readable %v, want b1 and b2, unreadable", filePaths(p.Files), p.Readable)
				}
				return
			}
			if paths := filePaths(p.Files); len(paths) != 1 || paths[0] != b1 || !p.Readable || !p.InProgress {
				t.Fatalf("files %v readable %v in progress %v, want [b1], readable, in progress", paths, p.Readable, p.InProgress)
			}
		})
	}
}

func TestInventoryDegradedFiles(t *testing.T) {
	t.Run("missing dir", func(t *testing.T) {
		// 16.4 * 1e9 is 16399999999.999998 in float64.
		segs := []recordingSegment{invList(invBase, 3.25), invList(invBase.Add(time.Minute), 2), invList(invBase.Add(2*time.Minute), 16.4)}
		got := inventoryPieces(segs, filepath.Join(t.TempDir(), "absent"), newRecFileCache(), time.Now(), recPublisher{})
		if len(got) != 3 {
			t.Fatalf("%d pieces, want 3", len(got))
		}
		for i, want := range []time.Duration{3250 * time.Millisecond, 2 * time.Second, 16400 * time.Millisecond} {
			p := got[i]
			if p.Readable || p.Duration != want || p.Size != nil || !p.HasVideo || len(p.Files) != 0 {
				t.Fatalf("piece %d = readable %v duration %v size %v video %v files %d; want false, %v, nil, true, 0",
					i, p.Readable, p.Duration, p.Size, p.HasVideo, len(p.Files), want)
			}
		}
	})

	dir := t.TempDir()
	tGarbage, tLegacy, tShifted, tInit := invBase, invBase.Add(time.Minute), invBase.Add(2*time.Minute), invBase.Add(3*time.Minute)
	garbage := filepath.Join(dir, recmuxtest.FileName(tGarbage))
	if err := os.WriteFile(garbage, []byte("not an mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	invSetMtime(t, garbage, time.Now().Add(-time.Hour))
	invWrite(t, dir, recmuxtest.Segment{Start: tLegacy, Parts: 2, Audio: true})
	invWrite(t, dir, recmuxtest.Segment{Start: tShifted, Mtxi: invMtxi('S', 1, 0), Parts: 2, Audio: true})
	invWrite(t, dir, recmuxtest.Segment{Start: tInit, Mtxi: invMtxi('I', 1, 0), Parts: 0, Audio: true})
	// The last part only partly on disk.
	tTail := invBase.Add(150 * time.Second)
	tail := invWrite(t, dir, recmuxtest.Segment{Start: tTail, Mtxi: invMtxi('T', 1, 0), Parts: 3, Audio: true})
	if err := os.Truncate(tail, invSize(t, tail)-10); err != nil {
		t.Fatal(err)
	}
	invSetMtime(t, tail, time.Now().Add(-time.Hour)) // closed (a recorder crash), not being written

	segs := []recordingSegment{
		invList(tGarbage, 1.5),
		invList(tLegacy, 2.5),
		invList(tShifted.Add(time.Microsecond), 4.5), // no file of that exact name
		invList(tTail, 3),
		invList(tInit, 0),
	}
	got := inventoryPieces(segs, dir, newRecFileCache(), time.Now(), recPublisher{})
	if len(got) != 5 {
		t.Fatalf("%d pieces, want 5", len(got))
	}

	g := got[0]
	if g.Readable || g.Duration != 1500*time.Millisecond || !g.HasVideo || g.Size == nil || *g.Size != invSize(t, garbage) ||
		len(g.Files) != 1 || g.Files[0].Path != garbage || g.Files[0].Size != invSize(t, garbage) || !g.Files[0].Start.Equal(tGarbage) {
		t.Fatalf("garbage piece = %+v", g)
	}
	if l := got[1]; l.Readable || l.Duration != 2500*time.Millisecond || !l.HasVideo || l.Size == nil || len(l.Files) != 1 {
		t.Fatalf("legacy piece = readable %v duration %v video %v size %v files %d", l.Readable, l.Duration, l.HasVideo, l.Size, len(l.Files))
	}
	if s := got[2]; s.Readable || s.Duration != 4500*time.Millisecond || !s.HasVideo || s.Size != nil || len(s.Files) != 0 {
		t.Fatalf("piece without an exact file name = readable %v duration %v video %v size %v files %d", s.Readable, s.Duration, s.HasVideo, s.Size, len(s.Files))
	}
	if p := got[3]; !p.Readable || !p.HasVideo || p.Duration != 2*time.Second+16666666*time.Nanosecond || p.Size == nil || *p.Size != invSize(t, tail) {
		t.Fatalf("piece with a half-written part = readable %v video %v duration %v size %v; want true, true, 2.016666666s, %d",
			p.Readable, p.HasVideo, p.Duration, p.Size, invSize(t, tail))
	}
	if i := got[4]; !i.Readable || i.HasVideo || i.Duration != 0 || i.InProgress {
		t.Fatalf("init-only piece = readable %v video %v duration %v in progress %v; want true, false, 0, false", i.Readable, i.HasVideo, i.Duration, i.InProgress)
	}
}

func TestInventoryInProgress(t *testing.T) {
	dir := t.TempDir()
	early := invWrite(t, dir, recmuxtest.Segment{Start: invBase.Add(-time.Minute), Mtxi: invMtxi('E', 1, 0), Parts: 2, Audio: true})
	s1, s2 := invPieceA()
	invWrite(t, dir, s1)
	last := invWrite(t, dir, s2)
	segs := []recordingSegment{invList(invBase.Add(-time.Minute), 2), invList(invBase, 5.5)}

	now := time.Now()
	for _, tc := range []struct {
		name  string
		mtime time.Duration // before now, of the newest file
		pub   recPublisher
		want  bool
	}{
		{"written 5 s ago", 5 * time.Second, recPublisher{}, true},
		{"quiet for 20 s", 20 * time.Second, recPublisher{}, false},
		{"quiet for 20 s, publishing", 20 * time.Second, recPublisher{Active: true}, true},
		{"quiet for 20 s, publishing since 30 s", 20 * time.Second, recPublisher{Active: true, Since: now.Add(-30 * time.Second)}, true},
		// A new publisher session that has written nothing yet: the piece
		// of the session before is closed.
		{"quiet for 20 s, publishing since 10 s", 20 * time.Second, recPublisher{Active: true, Since: now.Add(-10 * time.Second)}, false},
		{"written 5 s ago, publishing since 1 s", 5 * time.Second, recPublisher{Active: true, Since: now.Add(-time.Second)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invSetMtime(t, last, now.Add(-tc.mtime))
			got := inventoryPieces(segs, dir, newRecFileCache(), now, tc.pub)
			if len(got) != 2 {
				t.Fatalf("%d pieces, want 2", len(got))
			}
			p := got[1]
			wantDur := invALongest
			if tc.want {
				wantDur = invAShortest
			}
			if p.InProgress != tc.want || p.Duration != wantDur || p.Longest != invALongest || !p.ModTime.Equal(now.Add(-tc.mtime)) {
				t.Fatalf("last piece in progress %v duration %v mtime %v; want %v, %v, %v", p.InProgress, p.Duration, p.ModTime, tc.want, wantDur, now.Add(-tc.mtime))
			}
			if got[0].InProgress {
				t.Fatal("earlier piece in progress")
			}
		})
	}

	// File names out of order (the clock stepped back): the piece holding the
	// newest file is the one being written, wherever its name sorts.
	t.Run("earlier piece written now", func(t *testing.T) {
		invSetMtime(t, early, now)
		invSetMtime(t, last, now.Add(-time.Hour))
		got := inventoryPieces(segs, dir, newRecFileCache(), now, recPublisher{})
		if !got[0].InProgress || got[1].InProgress {
			t.Fatalf("in progress = %v, %v; want true, false", got[0].InProgress, got[1].InProgress)
		}
		if got[0].Duration != 2*time.Second || got[1].Duration != invALongest {
			t.Fatalf("durations %v, %v; want the earlier piece's shortest 2s, %v", got[0].Duration, got[1].Duration, invALongest)
		}
	})
	t.Run("earlier piece written by the publisher", func(t *testing.T) {
		invSetMtime(t, early, now.Add(-20*time.Second))
		invSetMtime(t, last, now.Add(-time.Hour))
		got := inventoryPieces(segs, dir, newRecFileCache(), now, recPublisher{Active: true, Since: now.Add(-time.Minute)})
		if !got[0].InProgress || got[1].InProgress {
			t.Fatalf("in progress = %v, %v; want true, false", got[0].InProgress, got[1].InProgress)
		}
	})
}

func TestInventoryCachesFileInfo(t *testing.T) {
	root := t.TempDir()
	dirX, dirY := filepath.Join(root, "s-x"), filepath.Join(root, "s-y")
	s1, s2 := invPieceA()
	invWrite(t, dirX, s1)
	invWrite(t, dirX, s2)
	cStart := invBase.Add(time.Minute)
	c := recmuxtest.Segment{Start: cStart, Mtxi: invMtxi('C', 1, 0), Parts: 2, Audio: true}
	invWrite(t, dirX, c)
	segsX := []recordingSegment{invList(invBase, 5.5), invList(cStart, 2)}
	invWrite(t, dirY, recmuxtest.Segment{Start: invBase, Mtxi: invMtxi('Y', 1, 0), Parts: 1})
	segsY := []recordingSegment{invList(invBase, 1)}

	cache := newRecFileCache()
	now := time.Now()
	inventoryPieces(segsX, dirX, cache, now, recPublisher{})
	inventoryPieces(segsX, dirX, cache, now, recPublisher{})
	if n := cache.reads(); n != 3 {
		t.Fatalf("reads after two calls = %d, want 3 (one per file)", n)
	}

	// The newest file grows by one part.
	c.Parts = 3
	invWrite(t, dirX, c)
	got := inventoryPieces(segsX, dirX, cache, now, recPublisher{})
	if n := cache.reads(); n != 4 {
		t.Fatalf("reads after the newest file grew = %d, want 4", n)
	}
	if v := got[1].Files[0].Spans[recmuxtest.VideoTrackID].NextDTS; v != 3*90000 {
		t.Fatalf("grown file: video next DTS %d, want %d (90 samples)", v, 3*90000)
	}

	for range 2 {
		inventoryPieces(segsY, dirY, cache, now, recPublisher{})
		inventoryPieces(segsX, dirX, cache, now, recPublisher{})
	}
	if n := cache.reads(); n != 5 {
		t.Fatalf("reads after alternating directories = %d, want 5", n)
	}

	// A file gone from its directory leaves the cache; the other directory
	// keeps its entries.
	if err := os.Remove(filepath.Join(dirX, recmuxtest.FileName(cStart))); err != nil {
		t.Fatal(err)
	}
	inventoryPieces(segsX[:1], dirX, cache, now, recPublisher{})
	cache.mu.Lock()
	_, kept := cache.dirs[dirX][recmuxtest.FileName(cStart)]
	nX, nY := len(cache.dirs[dirX]), len(cache.dirs[dirY])
	cache.mu.Unlock()
	if kept || nX != 2 || nY != 1 {
		t.Fatalf("after removing a file: entry kept %v, %d entries in X, %d in Y; want false, 2, 1", kept, nX, nY)
	}
}

// A file that could not be opened or read is read again next time; a file
// that could be read but not parsed is not.
func TestRecFileCacheKeepsParseErrorsOnly(t *testing.T) {
	dir := t.TempDir()
	c := newRecFileCache()
	path := invWrite(t, dir, recmuxtest.Segment{Start: invBase, Mtxi: invMtxi('X', 1, 0), Parts: 2, Audio: true})
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.info(path, fi); err == nil {
		t.Fatal("file away: no error")
	}
	if err := os.Rename(path+".away", path); err != nil {
		t.Fatal(err)
	}
	if _, err := c.info(path, fi); err != nil {
		t.Fatalf("file back, same size and time: %v", err)
	}

	garbage := invGarbage(t, dir, invBase.Add(time.Minute))
	gi, err := os.Stat(garbage)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.info(garbage, gi); err == nil {
		t.Fatal("garbage: no error")
	}
	reads := c.reads()
	if _, err := c.info(garbage, gi); err == nil || c.reads() != reads {
		t.Fatalf("garbage again: err %v, reads %d, want an error from the cache (%d reads)", err, c.reads(), reads)
	}
}

// Requests list a stream at the same time through the one server cache.
func TestInventoryConcurrentRequests(t *testing.T) {
	dir := t.TempDir()
	s1, s2 := invPieceA()
	invWrite(t, dir, s1)
	invWrite(t, dir, s2)
	segs := []recordingSegment{invList(invBase, 5.5)}
	cache := newRecFileCache()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				got := inventoryPieces(segs, dir, cache, time.Now(), recPublisher{})
				if len(got) != 1 || len(got[0].Files) != 2 || got[0].Duration != invALongest {
					t.Errorf("pieces %+v", got)
					return
				}
			}
		}()
	}
	wg.Wait()
}

// scanDir writes n one-part files of different sessions into a new directory.
func scanDir(t *testing.T, n int) string {
	t.Helper()
	dir := t.TempDir()
	for i := range n {
		invWrite(t, dir, recmuxtest.Segment{Start: invBase.Add(time.Duration(i) * time.Minute), Mtxi: invMtxi(byte(i), 1, 0), Parts: 1, Audio: true})
	}
	return dir
}

// holdScanSlots takes every scan slot and returns their release.
func holdScanSlots(c *recFileCache) func() {
	for range cap(c.slots) {
		c.slots <- struct{}{}
	}
	return func() {
		for range cap(c.slots) {
			<-c.slots
		}
	}
}

// waitScanRefs waits until the scan of dir has refs requesters.
func waitScanRefs(t *testing.T, c *recFileCache, dir string, refs int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		sc := c.scans[filepath.Clean(dir)]
		got := 0
		if sc != nil {
			got = sc.refs
		}
		c.mu.Unlock()
		if got == refs {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("scan of %s: %d requesters, want %d", dir, got, refs)
		}
		time.Sleep(time.Millisecond)
	}
}

// Concurrent requests for one stream share one scan: every file is read once.
func TestRecFileCacheWarmSharesOneScan(t *testing.T) {
	dir := scanDir(t, 6)
	c := newRecFileCache()
	release := holdScanSlots(c)
	errs := make(chan error, 3)
	for range 3 {
		go func() { errs <- c.warm(context.Background(), dir) }()
	}
	waitScanRefs(t, c, dir, 3)
	if n := c.reads(); n != 0 {
		t.Fatalf("%d reads before a scan slot was free, want 0", n)
	}
	release()
	for range 3 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if n := c.reads(); n != 6 {
		t.Fatalf("reads = %d, want 6 (one scan)", n)
	}
	if err := c.warm(context.Background(), dir); err != nil || c.reads() != 6 {
		t.Fatalf("warm again: err %v, reads %d, want nil, 6", err, c.reads())
	}
}

// A scan nobody waits for any more stops; the next request starts afresh.
func TestRecFileCacheWarmCancelledWithoutRequesters(t *testing.T) {
	dir := scanDir(t, 4)
	c := newRecFileCache()
	release := holdScanSlots(c)
	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	go func() { errs <- c.warm(ctx, dir) }()
	waitScanRefs(t, c, dir, 1)
	c.mu.Lock()
	sc := c.scans[filepath.Clean(dir)]
	c.mu.Unlock()
	cancel()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("warm after its request left: %v, want context.Canceled", err)
	}
	release()
	<-sc.done // the cancelled scan gets a slot and stops
	if n := c.reads(); n != 0 {
		t.Fatalf("cancelled scan read %d files, want 0", n)
	}
	if err := c.warm(context.Background(), dir); err != nil || c.reads() != 4 {
		t.Fatalf("new request: err %v, reads %d, want nil, 4", err, c.reads())
	}
}

// A stream with nothing new to read does not wait for a scan slot held by
// other streams' scans: all files cached, or only the newest one grown (the
// inventory reads that one itself).
func TestRecFileCacheWarmSkipsSlotWithoutWork(t *testing.T) {
	dir := scanDir(t, 4)
	c := newRecFileCache()
	if err := c.warm(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	release := holdScanSlots(c)
	defer release()
	quick := func(what string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := c.warm(ctx, dir); err != nil {
			t.Fatalf("%s: warm while the slots are taken: %v", what, err)
		}
	}
	quick("all cached")

	newest := recmuxtest.Segment{Start: invBase.Add(3 * time.Minute), Mtxi: invMtxi(3, 1, 0), Parts: 2, Audio: true}
	invWrite(t, dir, newest)
	quick("newest file grown")

	invWrite(t, dir, recmuxtest.Segment{Start: invBase.Add(time.Minute), Mtxi: invMtxi(1, 1, 0), Parts: 2, Audio: true})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := c.warm(ctx, dir); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("two files to read, slots taken: %v, want to wait (deadline exceeded)", err)
	}
}

// A scan reads several files at once (a cold disk serves concurrent reads
// faster than one after another), within recScanReaders.
func TestRecFileCacheScanReadsInParallel(t *testing.T) {
	dir := scanDir(t, 8)
	c := newRecFileCache()
	var mu sync.Mutex
	inFlight, peak := 0, 0
	c.read = func(path string) (recmux.FileInfo, error) {
		mu.Lock()
		inFlight++
		peak = max(peak, inFlight)
		mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		defer func() {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}()
		return recmux.ReadFileInfo(path)
	}
	if err := c.warm(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if peak != recScanReaders || c.reads() != 8 {
		t.Fatalf("peak concurrent reads %d, reads %d; want %d, 8", peak, c.reads(), recScanReaders)
	}
}

// Only a parse error a build hit in a file is remembered for that file, not
// an I/O error (opening or reading it can work next time) nor a mismatch.
func TestRecFileCacheRemembersDamagedFilesOnly(t *testing.T) {
	dir := scanDir(t, 3)
	files, err := filepath.Glob(filepath.Join(dir, "*.mp4"))
	if err != nil || len(files) != 3 {
		t.Fatalf("files %v err %v", files, err)
	}
	c := newRecFileCache()
	if err := c.warm(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	c.noteBuildError(&recmux.FileError{Piece: 0, Path: files[0], Err: &fs.PathError{Op: "read", Path: files[0], Err: syscall.EIO}})
	c.noteBuildError(&recmux.MismatchError{Piece: 1, File: files[1], Reason: "parameters differ"})
	c.noteBuildError(fmt.Errorf("layout: %w", &recmux.FileError{Piece: 2, Path: files[2], Err: errors.New("invalid track ID: 99")}))
	for i, f := range files {
		fi, err := os.Stat(f)
		if err != nil {
			t.Fatal(err)
		}
		_, ierr := c.info(f, fi)
		if (ierr != nil) != (i == 2) {
			t.Fatalf("file %d: info err %v, want an error only for the damaged file", i, ierr)
		}
	}
}

// A scan cancelled before it runs reads nothing, also when a slot is free
// at the same moment (a select with both cases ready picks either).
func TestRecFileCacheScanStopsWhenCancelled(t *testing.T) {
	dir := scanDir(t, 4)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := range 50 {
		c := newRecFileCache()
		sc := &recScan{done: make(chan struct{}), cancel: func() {}}
		c.scan(ctx, dir, sc)
		if n := c.reads(); n != 0 || !errors.Is(sc.err, context.Canceled) {
			t.Fatalf("run %d: %d reads, err %v; want 0, context.Canceled", i, n, sc.err)
		}
	}
}
