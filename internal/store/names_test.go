package store_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// TestNameLimitMigration: migration 0037 shortens names above 100 characters
// written by an older release (team names stay unique) and then refuses
// longer ones in the database.
func TestNameLimitMigration(t *testing.T) {
	dsn := newTestDBURL(t)
	if err := store.MigrateToForTest(dsn, 36); err != nil {
		t.Fatalf("migrate to 36: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx) //nolint:errcheck

	long := strings.Repeat("ż", 150)
	prefix := strings.Repeat("ż", 100)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO teams (id, name) VALUES
		('aaaaaaaa-0000-0000-0000-000000000001', $1),
		('aaaaaaaa-0000-0000-0000-000000000002', $1 || 'x'),
		('aaaaaaaa-0000-0000-0000-000000000003', $2),
		('aaaaaaaa-0000-0000-0000-000000000004', $3)`, long, prefix+"ó", strings.Repeat("a", 120))
	exec(`INSERT INTO teams (id, name) VALUES ('aaaaaaaa-0000-0000-0000-000000000005', $1)`, strings.Repeat("a", 100))
	exec(`INSERT INTO teams (id, name) VALUES ('aaaaaaaa-0000-0000-0000-000000000006', $1)`, strings.Repeat("b", 120))
	exec(`INSERT INTO streams (id, name, path, publish_user, publish_pass) VALUES
		('bbbbbbbb-0000-0000-0000-000000000001', $1, 's-long01', 's-long01', 'pw')`, long)
	exec(`INSERT INTO views (id, owner_sub, name) VALUES ('cccccccc-0000-0000-0000-000000000001', 'u1', $1)`, long)
	exec(`INSERT INTO recording_labels (stream_id, start_ts, name) VALUES
		('bbbbbbbb-0000-0000-0000-000000000001', now(), $1)`, long)
	exec(`INSERT INTO uploaded_recordings (stream_id, client_id, filename, name, size_bytes, start_ts) VALUES
		('bbbbbbbb-0000-0000-0000-000000000001', 'c1', 'f.mp4', $1, 1, now()),
		('bbbbbbbb-0000-0000-0000-000000000001', 'c2', 'g.mp4', NULL, 1, now())`, long)

	st, err := store.New(ctx, dsn, testCredentialSecret)
	if err != nil {
		t.Fatalf("migrate to latest: %v", err)
	}
	defer st.Close()

	var maxLen int
	for _, q := range []string{
		`SELECT max(char_length(name)) FROM teams`,
		`SELECT max(char_length(name)) FROM streams`,
		`SELECT max(char_length(name)) FROM views`,
		`SELECT max(char_length(name)) FROM recording_labels`,
		`SELECT max(char_length(name)) FROM uploaded_recordings`,
	} {
		if err := conn.QueryRow(ctx, q).Scan(&maxLen); err != nil || maxLen > 100 {
			t.Fatalf("%s = %d (err %v)", q, maxLen, err)
		}
	}
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(DISTINCT name) FROM teams`).Scan(&n); err != nil || n != 6 {
		t.Fatalf("distinct team names = %d (err %v), want 6", n, err)
	}
	var name string
	if err := conn.QueryRow(ctx, `SELECT name FROM teams WHERE id = 'aaaaaaaa-0000-0000-0000-000000000005'`).Scan(&name); err != nil || name != strings.Repeat("a", 100) {
		t.Fatalf("untouched team renamed to %q (err %v)", name, err)
	}
	if err := conn.QueryRow(ctx, `SELECT name FROM teams WHERE id = 'aaaaaaaa-0000-0000-0000-000000000006'`).Scan(&name); err != nil || name != strings.Repeat("b", 100) {
		t.Fatalf("unique long team name = %q (err %v), want its first 100 characters", name, err)
	}
	if err := conn.QueryRow(ctx, `SELECT name FROM streams WHERE id = 'bbbbbbbb-0000-0000-0000-000000000001'`).Scan(&name); err != nil || name != prefix {
		t.Fatalf("stream name = %q (err %v), want the first 100 characters", name, err)
	}
	for _, q := range []string{
		`UPDATE streams SET name = repeat('x', 101)`,
		`UPDATE views SET name = repeat('x', 101)`,
		`UPDATE teams SET name = repeat('x', 101) WHERE id = 'aaaaaaaa-0000-0000-0000-000000000005'`,
		`UPDATE recording_labels SET name = repeat('x', 101)`,
		`UPDATE uploaded_recordings SET name = repeat('x', 101) WHERE client_id = 'c1'`,
	} {
		if _, err := conn.Exec(ctx, q); err == nil {
			t.Errorf("%s: accepted", q)
		}
	}
}
