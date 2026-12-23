package recmux_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

// cancelAfter is a context whose Err reports context.Canceled from its
// (n+1)-th call on: the build sees the request leave part-way through.
type cancelAfter struct {
	context.Context
	n atomic.Int64
}

func newCancelAfter(n int64) *cancelAfter {
	c := &cancelAfter{Context: context.Background()}
	c.n.Store(n)
	return c
}

func (c *cancelAfter) Err() error {
	if c.n.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

// TestRecordingBuildStopsOnCancel: a build stops within one segment once
// its context is cancelled, for both a lookup by time and joined pieces.
func TestRecordingBuildStopsOnCancel(t *testing.T) {
	dir := t.TempDir()
	seg := recmuxtest.Segment{Start: base, Mtxi: mtxi(1, 0, base), Parts: 20, Audio: true}
	file := recmuxtest.WriteSegment(t, dir, seg)

	if _, err := recmux.BuildContext(newCancelAfter(1<<30), dir, base, time.Hour); err != nil {
		t.Fatalf("BuildContext, never cancelled: %v", err)
	}
	ctx := newCancelAfter(3)
	if _, err := recmux.BuildContext(ctx, dir, base, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("BuildContext cancelled after 3 checks: err = %v, want context.Canceled", err)
	}
	if left := ctx.n.Load(); left < -2 {
		t.Fatalf("BuildContext kept checking after the cancel (%d extra checks)", -left)
	}

	pieces := []recmux.Piece{{Files: []string{file}}}
	if _, err := recmux.BuildPiecesContext(newCancelAfter(1<<30), pieces, time.Hour, recmux.ParamsSameCodec); err != nil {
		t.Fatalf("BuildPiecesContext, never cancelled: %v", err)
	}
	if _, err := recmux.BuildPiecesContext(newCancelAfter(3), pieces, time.Hour, recmux.ParamsSameCodec); !errors.Is(err, context.Canceled) {
		t.Fatalf("BuildPiecesContext cancelled after 3 checks: err = %v, want context.Canceled", err)
	}
}
