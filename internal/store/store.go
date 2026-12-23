// Package store implements Postgres persistence with hand-written SQL.
// Migrations are embedded in the binary and applied with goose at startup.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Sentinel errors surfaced to the API layer.
var (
	// ErrPinNotFound means the PIN is unknown or already used.
	ErrPinNotFound = errors.New("pin not found")
	// ErrPinExpired means the PIN exists but its TTL has passed.
	ErrPinExpired = errors.New("pin expired")
	// ErrConflict means a unique constraint was violated (e.g. duplicate
	// stream path or duplicate active PIN); the caller may retry with a
	// freshly generated value.
	ErrConflict = errors.New("unique constraint conflict")
	// ErrTeamNotFound means an operation referenced a team id that does not
	// exist (e.g. adding a member or assigning a stream to a missing team).
	ErrTeamNotFound = errors.New("team not found")
	// ErrStreamNotFound means an operation referenced a stream id that does
	// not exist (e.g. putting a missing stream into a view).
	ErrStreamNotFound = errors.New("stream not found")
	// ErrLimit means a per-team cap (streams, recording streams) is reached.
	ErrLimit = errors.New("limit reached")

	// Org invites (0016). ErrInviteNotFound: unknown token/id. The other
	// three mean the invite exists but is not pending.
	ErrInviteNotFound = errors.New("invite not found")
	ErrInviteExpired  = errors.New("invite expired")
	ErrInviteUsed     = errors.New("invite already used")
	ErrInviteRevoked  = errors.New("invite revoked")

	// ErrRegister wraps a RedeemOrgInvite register-callback failure, so the
	// caller can tell "the external account was not created" (map the
	// wrapped cause) from a local DB failure (500).
	ErrRegister = errors.New("register callback failed")
)

// Stream is a row of the streams table.
type Stream struct {
	ID            string
	Name          string
	Path          string
	PublishUser   string
	PublishPass   string
	CreatedAt     time.Time
	TeamID        *string // nil = unassigned (admin-only visibility)
	RecordEnabled bool    // Stage 5: record this stream in MediaMTX
	Kind          string  // 'device' (paired phone) or 'external' (ffmpeg, camera...)
	Comment       string  // free-form short description set by an admin ('' = none)
}

// Team is a row of the teams table.
type Team struct {
	ID        string
	Name      string
	Color     string // hex like '#3b82f6'; '' = no color (default look)
	CreatedAt time.Time
}

// TeamRef is the minimal team identity attached to streams.
type TeamRef struct {
	ID    string
	Name  string
	Color string // hex like '#3b82f6'; '' = no color (default look)
}

// TeamWithCounts is a team plus aggregate counts for the admin list.
type TeamWithCounts struct {
	Team
	MemberCount int
	StreamCount int
}

// TeamMember is a row of the team_members table.
type TeamMember struct {
	UserSub string
	AddedAt time.Time
}

// TeamMemberDetail is a member enriched from the users cache (LEFT JOIN).
// DisplayName/Email/State are "" when the sub has no cache row.
type TeamMemberDetail struct {
	UserSub     string
	Role        string // 'member' | 'lead'
	AddedBy     string
	AddedAt     time.Time
	DisplayName string
	Email       string
	State       string
}

// TeamMembership is a team a user belongs to, with their role in it.
type TeamMembership struct {
	Team
	Role string
}

// Device is a row of the devices table (token hash omitted on purpose).
type Device struct {
	ID         string
	Name       string
	CreatedAt  time.Time
	LastSeenAt *time.Time
}

// DeviceAuth is a device resolved from its token: its identity plus the stream
// it is paired to.
type DeviceAuth struct {
	DeviceID   string
	DeviceName string
	Stream     Stream
}

// DeviceRef is the stream a device token is paired to: its path and team
// (nil = unassigned).
type DeviceRef struct {
	StreamPath string
	TeamID     *string
}

// DeviceState is what GET /devices/me/state reports, plus the device's
// stream.
type DeviceState struct {
	DeviceRef
	StopRequestedAt *time.Time
	RecordEnabled   bool
}

// StreamWithDevice is a stream plus its currently paired device and team, if any.
type StreamWithDevice struct {
	Stream
	Device *Device
	Team   *TeamRef
}

// Store wraps a pgx connection pool.
type Store struct {
	pool *pgxpool.Pool
	// cred seals publish passwords, restream keys and invite tokens on
	// write and opens them on read (credentials.go).
	cred *auth.CredentialSealer
}

// OrphanAccountError is returned by RedeemOrgInvite when the register
// callback succeeded but the local bookkeeping (membership, invite use,
// commit) failed: the external account exists without a team. The API logs
// Sub loudly so an operator can repair it by hand.
type OrphanAccountError struct {
	Sub string
	Err error
}

func (e *OrphanAccountError) Error() string { return "orphan account " + e.Sub + ": " + e.Err.Error() }
func (e *OrphanAccountError) Unwrap() error { return e.Err }

// MinMaxConns is the smallest pool_max_conns New accepts: the API's gates
// for anonymous requests take one connection each at that size and leave
// one for everything else.
const MinMaxConns = 5

// DefaultPoolCap caps DefaultMaxConns. The bundled Postgres allows 100
// connections, which this pool shares with Zitadel.
const DefaultPoolCap = 40

// DefaultMaxConns is the pool maximum when DB_URL has no pool_max_conns:
// DefaultMaxConnsFor the CPU count.
func DefaultMaxConns() int32 {
	return DefaultMaxConnsFor(runtime.NumCPU())
}

// DefaultMaxConnsFor is four times the larger of 5 and cpus, at most
// DefaultPoolCap (reached at 10 CPUs). The API sizes its gates for
// anonymous requests from the pool maximum (api.newDBGateSizes): with this
// default the publish gate has at least max(4, CPUs) slots, the pool
// maximum before those gates, up to 19 CPUs, the restream key and route
// gates P/8 each, and max(4, P/4) connections stay outside the gates; a
// larger pool_max_conns raises them (api.newDBGateSizes).
func DefaultMaxConnsFor(cpus int) int32 {
	return int32(min(4*max(5, cpus), DefaultPoolCap))
}

// New applies pending migrations and opens the connection pool. The pool's
// maximum is DB_URL's pool_max_conns (at least MinMaxConns), otherwise
// DefaultMaxConns. credentialSecret (PLAYBACK_SECRET) derives the key of the
// credentials stored encrypted (auth.CredentialSealer); stored values that
// predate encryption are read as they are until ConvertCredentials seals
// them.
func New(ctx context.Context, dbURL, credentialSecret string) (*Store, error) {
	if credentialSecret == "" {
		return nil, errors.New("store: empty credential secret")
	}
	cfg, err := poolConfig(dbURL)
	if err != nil {
		return nil, err
	}
	if err := migrate(cfg.ConnConfig); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping: %w", err)
	}
	return &Store{pool: pool, cred: auth.NewCredentialSealer(credentialSecret)}, nil
}

// poolConfig parses dbURL. pgxpool fills in its own default maximum when
// pool_max_conns is absent, so the raw parameters tell whether it was set.
func poolConfig(dbURL string) (*pgxpool.Config, error) {
	raw, err := pgconn.ParseConfig(dbURL)
	if err != nil {
		return nil, fmt.Errorf("parse DB_URL: %w", err)
	}
	_, explicit := raw.RuntimeParams["pool_max_conns"]
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return nil, fmt.Errorf("parse DB_URL: %w", err)
	}
	switch {
	case !explicit:
		cfg.MaxConns = DefaultMaxConns()
	case cfg.MaxConns < MinMaxConns:
		return nil, fmt.Errorf("DB_URL pool_max_conns=%d: at least %d is required", cfg.MaxConns, MinMaxConns)
	}
	return cfg, nil
}

// MaxConns is the pool's maximum number of connections.
func (s *Store) MaxConns() int32 {
	return s.pool.Config().MaxConns
}

// migrate runs goose over its own database/sql connection. connCfg comes
// from pgxpool.ParseConfig, which has removed the pool_* parameters: as
// run-time parameters Postgres would refuse the connection.
func migrate(connCfg *pgx.ConnConfig) error {
	db := stdlib.OpenDB(*connCfg.Copy())
	defer db.Close()

	goose.SetBaseFS(migrationsFS)
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.Up(db, "migrations")
}

// Ping checks database connectivity (used by /healthz).
func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

// Close releases the connection pool.
func (s *Store) Close() {
	s.pool.Close()
}

// isUniqueViolation reports whether err is a Postgres unique_violation (23505).
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// isForeignKeyViolation reports whether err is a Postgres
// foreign_key_violation (23503), e.g. a reference to a missing team.
func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
