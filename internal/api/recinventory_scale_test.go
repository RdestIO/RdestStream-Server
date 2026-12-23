package api

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

// TestInventoryScale measures the cold inventory of a stream holding
// RECJOIN_INV_HOURS hours of 1 s parts, one publisher session of one hour per
// file, in RECJOIN_INV_DIR, with RECJOIN_INV_PAYLOAD bytes per sample (default
// 16). Missing files are generated there first (keep the
// directory out of the repository); with RECJOIN_INV_GEN_ONLY set the test
// only generates. Run one measurement per process: the peak RSS is the
// process's.
func TestInventoryScale(t *testing.T) {
	hours, _ := strconv.Atoi(os.Getenv("RECJOIN_INV_HOURS"))
	dir := os.Getenv("RECJOIN_INV_DIR")
	if hours <= 0 || dir == "" {
		t.Skip("RECJOIN_INV_HOURS and RECJOIN_INV_DIR not set")
	}
	payload := 16 // bytes per sample; RECJOIN_INV_PAYLOAD=2400 gives about 185 KB per part (1.5 Mbit/s)
	if v, err := strconv.Atoi(os.Getenv("RECJOIN_INV_PAYLOAD")); err == nil && v > 0 {
		payload = v
	}
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	segs := make([]recordingSegment, 0, hours)
	for h := range hours {
		seg := recmuxtest.Segment{Start: base.Add(time.Duration(h) * time.Hour), Mtxi: invMtxi(byte(h), 0, 0),
			Parts: 3600, Audio: true, Payload: payload}
		if p := filepath.Join(dir, recmuxtest.FileName(seg.Start)); !fileExists(p) {
			invSetMtime(t, recmuxtest.WriteSegment(t, dir, seg), time.Now().Add(-time.Hour))
		}
		segs = append(segs, invList(seg.Start, 3600))
	}
	if os.Getenv("RECJOIN_INV_GEN_ONLY") != "" {
		return
	}

	measure := func(name string, run func()) {
		runtime.GC()
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		t0 := time.Now()
		run()
		took := time.Since(t0)
		runtime.ReadMemStats(&m1)
		t.Logf("%s: %v, %d MB allocated", name, took.Round(time.Millisecond), (m1.TotalAlloc-m0.TotalAlloc)>>20)
	}
	// As a list request does it: the shared scan, then the inventory. Only
	// this first measurement sees files evicted from the page cache.
	list := func(c *recFileCache) []recPiece {
		if err := c.warm(context.Background(), dir); err != nil {
			t.Error(err)
		}
		return inventoryPieces(segs, dir, c, time.Now(), recPublisher{})
	}
	cache := newRecFileCache()
	var pieces []recPiece
	measure("cold list", func() { pieces = list(cache) })
	measure("warm list", func() { list(cache) })
	measure("cold, files read one by one (no shared scan)", func() {
		inventoryPieces(segs, dir, newRecFileCache(), time.Now(), recPublisher{})
	})
	shared := newRecFileCache()
	measure("cold, 3 concurrent requests", func() {
		var wg sync.WaitGroup
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				list(shared)
			}()
		}
		wg.Wait()
	})
	t.Logf("files read by the 3 requests: %d", shared.reads())
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err == nil {
		t.Logf("%d files, peak RSS %d MB", hours, ru.Maxrss>>10)
	}

	want := 3600*time.Second + 16666666*time.Nanosecond // last video sample ends 1500 ticks late
	if len(pieces) != hours {
		t.Fatalf("%d pieces, want %d", len(pieces), hours)
	}
	for _, p := range pieces {
		if !p.Readable || !p.HasVideo || p.Duration != want {
			t.Fatalf("piece %v: readable %v video %v duration %v, want true, true, %v", p.Start, p.Readable, p.HasVideo, p.Duration, want)
		}
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
