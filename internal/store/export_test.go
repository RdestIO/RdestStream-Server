package store

import (
	"database/sql"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"
)

// PoolForTest lets the external test package read columns the store API
// does not return.
func (s *Store) PoolForTest() *pgxpool.Pool { return s.pool }

// MigrateToForTest applies the migrations up to and including version, so a
// test can seed rows the way an older release left them.
func MigrateToForTest(dbURL string, version int64) error {
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		return err
	}
	defer db.Close()
	goose.SetBaseFS(migrationsFS)
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.UpTo(db, "migrations", version)
}
