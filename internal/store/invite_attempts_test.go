package store_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestInviteAttemptReservation: concurrent reservations never pass max; a
// release frees one slot.
func TestInviteAttemptReservation(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	inv, err := st.CreateOrgInvite(ctx, "tok-attempts-000000000000000000000000000000", "n", "admin", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	const max = 5
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := st.ReserveInviteAttempt(ctx, inv.ID, max)
			if err != nil {
				t.Error(err)
			}
			if got {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != max {
		t.Fatalf("reserved %d, want %d", ok.Load(), max)
	}
	if err := st.ReleaseInviteAttempt(ctx, inv.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := st.ReserveInviteAttempt(ctx, inv.ID, max); err != nil || !got {
		t.Fatalf("after release: %v %v", got, err)
	}
	if got, err := st.ReserveInviteAttempt(ctx, inv.ID, max); err != nil || got {
		t.Fatalf("at max again: %v %v", got, err)
	}
	for i := 0; i < 10; i++ {
		if err := st.ReleaseInviteAttempt(ctx, inv.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.GetOrgInviteByToken(ctx, inv.Token)
	if err != nil || got.EmailTakenCount != 0 {
		t.Fatalf("count after releases = %d (err %v), want 0", got.EmailTakenCount, err)
	}
}
