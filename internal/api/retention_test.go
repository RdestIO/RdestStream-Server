package api

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// retentionStore records PruneRetention calls.
type retentionStore struct {
	*fakeStore
	before []time.Time
	days   []string
}

func (r *retentionStore) PruneRetention(_ context.Context, before time.Time, beforeDay string) (store.RetentionCounts, error) {
	r.before = append(r.before, before)
	r.days = append(r.days, beforeDay)
	return store.RetentionCounts{Audit: 1}, nil
}

// TestRetentionSweepUsesConfiguredDays: RETENTION_DAYS=N prunes rows older
// than N days (the day boundary in STATS_TZ); 0 prunes nothing.
func TestRetentionSweepUsesConfiguredDays(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Skip("no tzdata")
	}
	rs := &retentionStore{fakeStore: teamsFixture()}
	cfg := testConfig()
	cfg.RetentionDays = 30
	s := &server{cfg: cfg, st: rs, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg.StatsLocation = loc

	now := time.Date(2026, 12, 20, 23, 30, 0, 0, time.UTC) // 00:30 on the 21st in Warsaw
	s.sweepRetention(context.Background(), now)
	if len(rs.before) != 1 || !rs.before[0].Equal(now.AddDate(0, 0, -30)) || rs.days[0] != "2026-11-21" {
		t.Fatalf("calls = %v %v", rs.before, rs.days)
	}

	cfg.RetentionDays = 0
	s.sweepRetention(context.Background(), now)
	if len(rs.before) != 1 {
		t.Fatalf("RETENTION_DAYS=0 pruned: %v", rs.before)
	}
}
