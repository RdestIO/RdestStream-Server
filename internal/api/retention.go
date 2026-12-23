package api

import (
	"context"
	"time"
)

// retentionEvery is the interval between two RETENTION_DAYS passes.
const retentionEvery = 24 * time.Hour

// runRetentionJanitor prunes at once, then every retentionEvery, until ctx
// ends. Started only when RETENTION_DAYS is above 0.
func (s *server) runRetentionJanitor(ctx context.Context) {
	s.sweepRetention(ctx, time.Now())
	t := time.NewTicker(retentionEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.sweepRetention(ctx, now)
		}
	}
}

// sweepRetention deletes audit entries, ended stream sessions and daily app
// statistics older than RETENTION_DAYS; days count in STATS_TZ.
func (s *server) sweepRetention(ctx context.Context, now time.Time) {
	days := s.cfg.RetentionDays
	if days <= 0 {
		return
	}
	before := now.AddDate(0, 0, -days)
	loc := s.cfg.StatsLocation
	if loc == nil {
		loc = time.UTC
	}
	c, err := s.st.PruneRetention(ctx, before, before.In(loc).Format(time.DateOnly))
	if err != nil {
		s.log.Warn("retention: prune failed", "err", err)
		return
	}
	if c.Audit+c.Sessions+c.Activity+c.Downloads > 0 {
		s.log.Info("retention: old rows deleted", "days", days,
			"audit_log", c.Audit, "stream_sessions", c.Sessions,
			"app_activity_daily", c.Activity, "app_downloads_daily", c.Downloads)
	}
}
