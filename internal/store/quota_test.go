package store_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// TestCreateTeamStreamCap: concurrent creates never pass the per-team cap.
func TestCreateTeamStreamCap(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	team, err := st.CreateTeam(ctx, "Limit")
	if err != nil {
		t.Fatal(err)
	}
	const limit, tries = 3, 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, limited := 0, 0
	for i := 0; i < tries; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := fmt.Sprintf("s-cap%03d", i)
			_, err := st.CreateTeamStream(ctx, "Desk", p, p, "pw", "device", team.ID, limit)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				ok++
			case errors.Is(err, store.ErrLimit):
				limited++
			default:
				t.Errorf("create %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if ok != limit || limited != tries-limit {
		t.Fatalf("created %d, limited %d; want %d and %d", ok, limited, limit, tries-limit)
	}
	if _, err := st.CreateTeamStream(ctx, "Desk", "s-capxxx", "s-capxxx", "pw", "device", team.ID, 0); err != nil {
		t.Fatalf("uncapped create: %v", err)
	}
	if _, err := st.CreateTeamStream(ctx, "Desk", "s-capyyy", "s-capyyy", "pw", "device", "99999999-9999-9999-9999-999999999999", limit); !errors.Is(err, store.ErrTeamNotFound) {
		t.Fatalf("missing team: %v", err)
	}
}

// TestSetStreamRecordEnabledCap: concurrent switches never pass the cap;
// switching off and re-enabling an already recording stream are free.
func TestSetStreamRecordEnabledCap(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	team, err := st.CreateTeam(ctx, "Limit")
	if err != nil {
		t.Fatal(err)
	}
	const limit, n = 2, 8
	ids := make([]string, n)
	for i := range ids {
		p := fmt.Sprintf("s-rec%03d", i)
		s, err := st.CreateTeamStream(ctx, "Desk", p, p, "pw", "device", team.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = s.ID
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	on := []string{}
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, _, found, err := st.SetStreamRecordEnabledCapped(ctx, id, true, limit)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil && found:
				on = append(on, id)
			case errors.Is(err, store.ErrLimit):
			default:
				t.Errorf("switch %s: found=%v err=%v", id, found, err)
			}
		}(id)
	}
	wg.Wait()
	if len(on) != limit {
		t.Fatalf("recording streams = %d, want %d", len(on), limit)
	}
	if _, _, _, err := st.SetStreamRecordEnabledCapped(ctx, on[0], true, limit); err != nil {
		t.Fatalf("re-enable a recording stream at the cap: %v", err)
	}
	if _, _, _, err := st.SetStreamRecordEnabledCapped(ctx, on[0], false, limit); err != nil {
		t.Fatalf("switch off: %v", err)
	}
	if _, _, found, err := st.SetStreamRecordEnabledCapped(ctx, on[0], true, limit); err != nil || !found {
		t.Fatalf("switch on below the cap: found=%v err=%v", found, err)
	}
}
