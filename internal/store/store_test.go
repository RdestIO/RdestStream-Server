package store_test

import (
	"context"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// withPoolMaxConns returns dsn with pool_max_conns=n in its query.
func withPoolMaxConns(t *testing.T, dsn, n string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	q := u.Query()
	q.Set("pool_max_conns", n)
	u.RawQuery = q.Encode()
	return u.String()
}

// pool_max_conns in DB_URL reaches the pool and is not sent to Postgres as
// a run-time parameter by the migration connection (Postgres rejects
// unknown parameters).
func TestNewHonoursPoolMaxConns(t *testing.T) {
	dsn := withPoolMaxConns(t, newTestDBURL(t), "7")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.New(ctx, dsn, testCredentialSecret)
	if err != nil {
		t.Fatalf("store.New with pool_max_conns: %v", err)
	}
	defer st.Close()
	if _, err := st.CreateStream(ctx, "pool", "s-a1b2c3", "s-a1b2c3", "pw", "device"); err != nil {
		t.Fatalf("CreateStream after migrations: %v", err)
	}
}

// Without pool_max_conns the pool has DefaultMaxConns, four times the larger
// of 5 and the CPU count but at most 40; with it, exactly that value.
func TestNewPoolMaxConns(t *testing.T) {
	for cpus := 1; cpus <= 128; cpus++ {
		if got, want := store.DefaultMaxConnsFor(cpus), min(4*max(5, int32(cpus)), 40); got != want {
			t.Fatalf("DefaultMaxConnsFor(%d) = %d, want %d", cpus, got, want)
		}
	}
	if got, want := store.DefaultMaxConns(), store.DefaultMaxConnsFor(runtime.NumCPU()); got != want {
		t.Fatalf("DefaultMaxConns = %d, want %d", got, want)
	}
	if store.DefaultPoolCap != 40 {
		t.Fatalf("DefaultPoolCap = %d, want 40", store.DefaultPoolCap)
	}
	st := newTestStore(t)
	if got := st.MaxConns(); got != store.DefaultMaxConns() {
		t.Fatalf("MaxConns without pool_max_conns = %d, want %d", got, store.DefaultMaxConns())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st7, err := store.New(ctx, withPoolMaxConns(t, newTestDBURL(t), "7"), testCredentialSecret)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	defer st7.Close()
	if got := st7.MaxConns(); got != 7 {
		t.Fatalf("MaxConns with pool_max_conns=7 = %d, want 7", got)
	}
}

// A pool_max_conns below MinMaxConns stops startup.
func TestNewRejectsTooSmallPool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.New(ctx, withPoolMaxConns(t, newTestDBURL(t), "4"), testCredentialSecret)
	if err == nil {
		st.Close()
		t.Fatal("store.New with pool_max_conns=4: want an error")
	}
	if !strings.Contains(err.Error(), "pool_max_conns=4") {
		t.Fatalf("error %q does not name pool_max_conns=4", err)
	}
}
