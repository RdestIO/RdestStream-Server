package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func mustCreatePin(t *testing.T, st *store.Store, streamID, pin string, expiresAt time.Time) {
	t.Helper()
	ok, err := st.CreatePin(context.Background(), streamID, pin, expiresAt)
	if err != nil || !ok {
		t.Fatalf("CreatePin(%s): ok=%v err=%v", pin, ok, err)
	}
}

func pinAttempts(t *testing.T, st *store.Store, pin string) int {
	t.Helper()
	var n int
	if err := st.PoolForTest().QueryRow(context.Background(),
		`SELECT attempts FROM pairing_pins WHERE pin = $1 ORDER BY created_at DESC LIMIT 1`, pin).Scan(&n); err != nil {
		t.Fatalf("read attempts of %s: %v", pin, err)
	}
	return n
}

func TestRedeemPinRotatesPublishPass(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-rot111")
	oldPass := s.PublishPass

	mustCreatePin(t, st, s.ID, "100001", time.Now().Add(10*time.Minute))
	first, err := st.RedeemPin(ctx, "100001", "hash-rot-1", "Pixel")
	if err != nil {
		t.Fatalf("RedeemPin: %v", err)
	}
	if first.PublishPass == oldPass || len(first.PublishPass) != 24 {
		t.Fatalf("first pairing: publish pass %q, want a fresh 24-character value (old %q)", first.PublishPass, oldPass)
	}
	stored, _, err := st.GetStreamByPath(ctx, s.Path)
	if err != nil || stored.PublishPass != first.PublishPass {
		t.Fatalf("stored pass %q err=%v, want the one returned by RedeemPin", stored.PublishPass, err)
	}

	mustCreatePin(t, st, s.ID, "100002", time.Now().Add(10*time.Minute))
	second, err := st.RedeemPin(ctx, "100002", "hash-rot-2", "Pixel 2")
	if err != nil {
		t.Fatalf("second RedeemPin: %v", err)
	}
	if second.PublishPass == first.PublishPass {
		t.Fatal("re-pairing kept the previous publish password")
	}
	stored, _, _ = st.GetStreamByPath(ctx, s.Path)
	if stored.PublishPass != second.PublishPass {
		t.Fatalf("stored pass %q, want the re-pairing's %q", stored.PublishPass, second.PublishPass)
	}
	if _, found, _ := st.TouchDeviceByTokenHash(ctx, "hash-rot-1"); found {
		t.Fatal("the replaced device's token still resolves")
	}

	// A failed redemption rotates nothing.
	if _, err := st.RedeemPin(ctx, "999999", "hash-rot-3", ""); !errors.Is(err, store.ErrPinNotFound) {
		t.Fatalf("unknown pin: err = %v, want ErrPinNotFound", err)
	}
	stored, _, _ = st.GetStreamByPath(ctx, s.Path)
	if stored.PublishPass != second.PublishPass {
		t.Fatal("a failed redemption changed the publish password")
	}
}

// Every failed attempt made while a PIN is open counts against it, whatever
// value it named; after store.PinMaxAttempts of them the right value is
// refused, and the device is not replaced.
func TestRedeemPinAttemptCap(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-cap111")
	mustPairDevice(t, st, s.ID, "200000", "hash-cap-old")
	before, _, _ := st.GetStreamByPath(ctx, s.Path)

	mustCreatePin(t, st, s.ID, "200001", time.Now().Add(10*time.Minute))
	for i := 0; i < store.PinMaxAttempts; i++ {
		if _, err := st.RedeemPin(ctx, fmt.Sprintf("3%05d", i), "hash-x", ""); !errors.Is(err, store.ErrPinNotFound) {
			t.Fatalf("wrong guess %d: err = %v, want ErrPinNotFound", i, err)
		}
	}
	if got := pinAttempts(t, st, "200001"); got != store.PinMaxAttempts {
		t.Fatalf("attempts = %d, want %d", got, store.PinMaxAttempts)
	}
	if _, err := st.RedeemPin(ctx, "200001", "hash-cap-new", ""); !errors.Is(err, store.ErrPinExhausted) {
		t.Fatalf("right pin after the cap: err = %v, want ErrPinExhausted", err)
	}
	if _, found, _ := st.TouchDeviceByTokenHash(ctx, "hash-cap-old"); !found {
		t.Fatal("an exhausted PIN replaced the paired device")
	}
	after, _, _ := st.GetStreamByPath(ctx, s.Path)
	if after.PublishPass != before.PublishPass {
		t.Fatal("an exhausted PIN rotated the publish password")
	}

	// One attempt below the cap the right value still pairs.
	mustCreatePin(t, st, s.ID, "200002", time.Now().Add(10*time.Minute))
	for i := 0; i < store.PinMaxAttempts-1; i++ {
		if _, err := st.RedeemPin(ctx, fmt.Sprintf("4%05d", i), "hash-y", ""); !errors.Is(err, store.ErrPinNotFound) {
			t.Fatalf("wrong guess %d: err = %v", i, err)
		}
	}
	if _, err := st.RedeemPin(ctx, "200002", "hash-cap-new2", ""); err != nil {
		t.Fatalf("right pin after %d failed attempts: %v", store.PinMaxAttempts-1, err)
	}
	// A used PIN no longer counts attempts.
	if _, err := st.RedeemPin(ctx, "499999", "hash-z", ""); !errors.Is(err, store.ErrPinNotFound) {
		t.Fatalf("guess after redemption: %v", err)
	}
	if got := pinAttempts(t, st, "200002"); got != store.PinMaxAttempts-1 {
		t.Fatalf("attempts of the used PIN = %d, want %d (frozen at redemption)", got, store.PinMaxAttempts-1)
	}
}

// A PIN invalidated by a new PIN for the same stream while its redemption
// is in flight does not pair: the redemption waits for the invalidation and
// then finds no PIN.
func TestRedeemPinRacingInvalidation(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-inv111")
	mustCreatePin(t, st, s.ID, "800001", time.Now().Add(10*time.Minute))

	// CreatePin's invalidation, held open.
	tx, err := st.PoolForTest().Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `DELETE FROM pairing_pins WHERE stream_id = $1::uuid AND used_at IS NULL`, s.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := st.RedeemPin(ctx, "800001", "hash-inv", "")
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if err := <-done; !errors.Is(err, store.ErrPinNotFound) {
		t.Fatalf("redeeming an invalidated PIN: err = %v, want ErrPinNotFound", err)
	}
	if _, found, _ := st.TouchDeviceByTokenHash(ctx, "hash-inv"); found {
		t.Fatal("an invalidated PIN paired a device")
	}
}

// Pairings count against no other PIN: more than PinMaxAttempts PINs open at
// once (several phones paired in a row) all pair.
func TestRedeemPinSuccessesDoNotCount(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	n := store.PinMaxAttempts + 2
	for i := 0; i < n; i++ {
		s := mustCreateStream(t, st, fmt.Sprintf("Desk %d", i), fmt.Sprintf("s-ok%04d", i))
		mustCreatePin(t, st, s.ID, fmt.Sprintf("7%05d", i), time.Now().Add(10*time.Minute))
	}
	for i := 0; i < n; i++ {
		if _, err := st.RedeemPin(ctx, fmt.Sprintf("7%05d", i), fmt.Sprintf("hash-ok-%d", i), ""); err != nil {
			t.Fatalf("pairing %d of %d: %v", i+1, n, err)
		}
	}
}

// Concurrent attempts are counted exactly, and the right value racing many
// wrong ones pairs only if fewer than PinMaxAttempts wrong ones came first.
func TestRedeemPinAttemptCapConcurrent(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-race11")
	const pin = "500001"
	mustCreatePin(t, st, s.ID, pin, time.Now().Add(10*time.Minute))

	const wrong = 3 * store.PinMaxAttempts
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, wrong)
	var rightErr error
	for i := 0; i < wrong; i++ {
		wg.Go(func() {
			<-start
			_, err := st.RedeemPin(ctx, fmt.Sprintf("6%05d", i), "hash-w", "")
			if !errors.Is(err, store.ErrPinNotFound) {
				errs <- err
			}
		})
		if i == wrong/2 {
			wg.Go(func() {
				<-start
				_, rightErr = st.RedeemPin(ctx, pin, "hash-right", "")
			})
		}
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("wrong guess: err = %v, want ErrPinNotFound", err)
	}
	got := pinAttempts(t, st, pin)
	switch {
	case rightErr == nil:
		if got < 0 || got >= store.PinMaxAttempts {
			t.Fatalf("paired after %d failed attempts, want 0..%d", got, store.PinMaxAttempts-1)
		}
	case errors.Is(rightErr, store.ErrPinExhausted):
		if got != wrong+1 {
			t.Fatalf("attempts = %d, want %d (every failed attempt counted)", got, wrong+1)
		}
	default:
		t.Fatalf("right pin: err = %v", rightErr)
	}
}

func TestRedeemPinExpired(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	s := mustCreateStream(t, st, "Desk 1", "s-exp111")
	mustCreatePin(t, st, s.ID, "700001", time.Now().Add(-time.Second))
	if _, err := st.RedeemPin(ctx, "700001", "hash-exp", ""); !errors.Is(err, store.ErrPinExpired) {
		t.Fatalf("expired pin: err = %v, want ErrPinExpired", err)
	}
}

// CreatePin drops every expired unused PIN, not only the stream's own, so
// expired values neither block new PINs nor answer pin_expired forever.
func TestCreatePinDropsExpired(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	a := mustCreateStream(t, st, "Desk A", "s-dropa1")
	b := mustCreateStream(t, st, "Desk B", "s-dropb1")
	mustCreatePin(t, st, a.ID, "800001", time.Now().Add(-time.Minute))
	mustCreatePin(t, st, a.ID, "800002", time.Now().Add(10*time.Minute)) // replaces a's expired one anyway

	mustCreatePin(t, st, b.ID, "800003", time.Now().Add(-time.Minute))
	// A PIN for stream a removes b's expired PIN too: its value is free again.
	mustCreatePin(t, st, a.ID, "800004", time.Now().Add(10*time.Minute))
	ok, err := st.CreatePin(ctx, a.ID, "800003", time.Now().Add(10*time.Minute))
	if err != nil || !ok {
		t.Fatalf("CreatePin reusing an expired value of another stream: ok=%v err=%v", ok, err)
	}
	var n int
	if err := st.PoolForTest().QueryRow(ctx,
		`SELECT count(*) FROM pairing_pins WHERE used_at IS NULL AND expires_at <= now()`).Scan(&n); err != nil {
		t.Fatalf("count expired: %v", err)
	}
	if n != 0 {
		t.Fatalf("%d expired unused PINs left, want 0", n)
	}
}
