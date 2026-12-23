package store_test

import (
	"context"
	"testing"
	"time"
)

// TestRetentionDeletesOlderRows: PruneRetention deletes audit entries,
// daily activity and download rows and ended stream sessions older than the
// cutoff, and keeps newer rows and sessions still open.
func TestRetentionDeletesOlderRows(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	db := st.PoolForTest()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	old, recent := now.AddDate(0, 0, -40), now.AddDate(0, 0, -5)
	cutoff := now.AddDate(0, 0, -30)

	exec(`INSERT INTO audit_log (at, actor_sub, action) VALUES ($1, 'a', 'old'), ($2, 'a', 'new')`, old, recent)
	exec(`INSERT INTO app_activity_daily (day, install_id, first_at, last_at) VALUES
		($1::date, '11111111-0000-0000-0000-000000000001', $1, $1),
		($2::date, '11111111-0000-0000-0000-000000000001', $2, $2)`, old, recent)
	exec(`INSERT INTO app_downloads_daily (day, app_version, app_version_code, client, count) VALUES
		($1::date, '1.0', 1, 'app', 3), ($2::date, '1.0', 1, 'app', 4)`, old, recent)
	exec(`INSERT INTO stream_sessions (id, stream_kind, protocol, started_at, last_alive_at, ended_at) VALUES
		('22222222-0000-0000-0000-000000000001', 'device', 'rtsp', $1, $1, $1),
		('22222222-0000-0000-0000-000000000002', 'device', 'rtsp', $1, $1, NULL),
		('22222222-0000-0000-0000-000000000003', 'device', 'rtsp', $2, $2, $2)`, old, recent)

	got, err := st.PruneRetention(ctx, cutoff, cutoff.Format(time.DateOnly))
	if err != nil {
		t.Fatal(err)
	}
	if got.Audit != 1 || got.Activity != 1 || got.Downloads != 1 || got.Sessions != 1 {
		t.Fatalf("deleted = %+v, want one row of each", got)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM audit_log WHERE action = 'new'`:                                    1,
		`SELECT count(*) FROM audit_log`:                                                         1,
		`SELECT count(*) FROM app_activity_daily`:                                                1,
		`SELECT count(*) FROM app_downloads_daily`:                                               1,
		`SELECT count(*) FROM stream_sessions`:                                                   2,
		`SELECT count(*) FROM stream_sessions WHERE id = '22222222-0000-0000-0000-000000000002'`: 1,
	} {
		var n int
		if err := db.QueryRow(ctx, q).Scan(&n); err != nil || n != want {
			t.Errorf("%s = %d (err %v), want %d", q, n, err, want)
		}
	}
}
