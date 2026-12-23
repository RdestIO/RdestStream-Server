package store

import (
	"context"
	"fmt"
	"time"
)

// RetentionCounts are the rows one PruneRetention pass deleted, per table.
type RetentionCounts struct {
	Audit, Activity, Downloads, Sessions int64
}

// PruneRetention deletes audit_log entries and ended stream_sessions older
// than before, and app_activity_daily and app_downloads_daily rows of days
// before beforeDay (YYYY-MM-DD, a day of the statistics' time zone). Sessions
// still open are kept whatever their age.
func (s *Store) PruneRetention(ctx context.Context, before time.Time, beforeDay string) (RetentionCounts, error) {
	var c RetentionCounts
	for _, d := range []struct {
		table, sql string
		arg        any
		n          *int64
	}{
		{"audit_log", `DELETE FROM audit_log WHERE at < $1`, before, &c.Audit},
		{"stream_sessions", `DELETE FROM stream_sessions WHERE ended_at IS NOT NULL AND ended_at < $1`, before, &c.Sessions},
		{"app_activity_daily", `DELETE FROM app_activity_daily WHERE day < $1::date`, beforeDay, &c.Activity},
		{"app_downloads_daily", `DELETE FROM app_downloads_daily WHERE day < $1::date`, beforeDay, &c.Downloads},
	} {
		tag, err := s.pool.Exec(ctx, d.sql, d.arg)
		if err != nil {
			return c, fmt.Errorf("prune %s: %w", d.table, err)
		}
		*d.n = tag.RowsAffected()
	}
	return c, nil
}
