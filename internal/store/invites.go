package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// OrgInvite is a row of org_invites plus derived fields: Status (never
// stored, see InviteStatus), CreatedByName (users cache) and TeamName.
type OrgInvite struct {
	ID            string
	Token         string
	Note          string
	CreatedBy     string
	CreatedByName string // display_name from the users cache; '' when unknown
	CreatedAt     time.Time
	ExpiresAt     time.Time
	UsedAt        *time.Time
	UsedBySub     string
	RevokedAt     *time.Time
	TeamID        string // '' until redeemed, or after the team was deleted
	TeamName      string // '' when TeamID == ''
	Status        string // pending | used | expired | revoked
	// Registration attempts in flight or answered email_taken (0036);
	// ReserveInviteAttempt caps it.
	EmailTakenCount int
}

// InviteStatus derives the invite's status at `now`: used beats revoked
// beats expired beats pending.
func InviteStatus(i OrgInvite, now time.Time) string {
	switch {
	case i.UsedAt != nil:
		return "used"
	case i.RevokedAt != nil:
		return "revoked"
	case !i.ExpiresAt.After(now):
		return "expired"
	default:
		return "pending"
	}
}

// InviteStatusErr maps a non-pending status to its sentinel error; nil for
// pending. Shared by the store's guarded writes and the API's fake.
func InviteStatusErr(status string) error {
	switch status {
	case "used":
		return ErrInviteUsed
	case "revoked":
		return ErrInviteRevoked
	case "expired":
		return ErrInviteExpired
	}
	return nil
}

const inviteSelect = `SELECT i.id::text, i.token, i.note, i.created_by, COALESCE(u.display_name, ''),
	        i.created_at, i.expires_at, i.used_at, i.used_by_sub, i.revoked_at,
	        COALESCE(i.team_id::text, ''), COALESCE(t.name, ''), i.email_taken_count
	 FROM org_invites i
	 LEFT JOIN users u ON u.sub = i.created_by
	 LEFT JOIN teams t ON t.id = i.team_id`

func (s *Store) scanInvite(row pgx.Row) (OrgInvite, error) {
	var i OrgInvite
	err := row.Scan(&i.ID, s.inviteToken(&i.Token), &i.Note, &i.CreatedBy, &i.CreatedByName,
		&i.CreatedAt, &i.ExpiresAt, &i.UsedAt, &i.UsedBySub, &i.RevokedAt, &i.TeamID, &i.TeamName, &i.EmailTakenCount)
	if err != nil {
		return OrgInvite{}, err
	}
	i.Status = InviteStatus(i, time.Now())
	return i, nil
}

// CreateOrgInvite inserts a pending invite and returns the row as Get/List
// would see it (CreatedByName joined in). The token is stored sealed, with
// its SHA-256 for lookups. ErrConflict on a token collision.
func (s *Store) CreateOrgInvite(ctx context.Context, token, note, createdBy string, expiresAt time.Time) (OrgInvite, error) {
	sealed, err := s.seal(auth.ColumnInviteToken, token)
	if err != nil {
		return OrgInvite{}, err
	}
	var id string
	if err := s.pool.QueryRow(ctx,
		`INSERT INTO org_invites (token, token_hash, note, created_by, expires_at) VALUES ($1, $2, $3, $4, $5) RETURNING id::text`,
		sealed, auth.HashToken(token), note, createdBy, expiresAt,
	).Scan(&id); err != nil {
		if isUniqueViolation(err) {
			return OrgInvite{}, ErrConflict
		}
		return OrgInvite{}, fmt.Errorf("insert org invite: %w", err)
	}
	i, err := s.scanInvite(s.pool.QueryRow(ctx, inviteSelect+` WHERE i.id = $1::uuid`, id))
	if err != nil {
		return OrgInvite{}, fmt.Errorf("reload org invite: %w", err)
	}
	return i, nil
}

// ListOrgInvites returns the newest `limit` invites.
func (s *Store) ListOrgInvites(ctx context.Context, limit int) ([]OrgInvite, error) {
	rows, err := s.pool.Query(ctx, inviteSelect+` ORDER BY i.created_at DESC, i.id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list org invites: %w", err)
	}
	defer rows.Close()
	out := []OrgInvite{}
	for rows.Next() {
		i, err := s.scanInvite(rows)
		if err != nil {
			return nil, fmt.Errorf("scan org invite: %w", err)
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// GetOrgInviteByToken returns the invite (any status) or ErrInviteNotFound.
func (s *Store) GetOrgInviteByToken(ctx context.Context, token string) (OrgInvite, error) {
	i, err := s.scanInvite(s.pool.QueryRow(ctx, inviteSelect+` WHERE i.token_hash = $1`, auth.HashToken(token)))
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgInvite{}, ErrInviteNotFound
	}
	if err != nil {
		return OrgInvite{}, fmt.Errorf("get org invite: %w", err)
	}
	return i, nil
}

// RevokeOrgInvite marks a pending invite revoked. ErrInviteNotFound for an
// unknown id; ErrInviteUsed/Revoked/Expired when it is not pending.
func (s *Store) RevokeOrgInvite(ctx context.Context, id string) (OrgInvite, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OrgInvite{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	// FOR UPDATE OF i: the outer joins in inviteSelect cannot be locked.
	i, err := s.scanInvite(tx.QueryRow(ctx, inviteSelect+` WHERE i.id = $1::uuid FOR UPDATE OF i`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgInvite{}, ErrInviteNotFound
	}
	if err != nil {
		return OrgInvite{}, fmt.Errorf("lock org invite: %w", err)
	}
	if err := InviteStatusErr(i.Status); err != nil {
		return OrgInvite{}, err
	}
	var revokedAt time.Time
	if err := tx.QueryRow(ctx,
		`UPDATE org_invites SET revoked_at = now() WHERE id = $1::uuid RETURNING revoked_at`, id,
	).Scan(&revokedAt); err != nil {
		return OrgInvite{}, fmt.Errorf("revoke org invite: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return OrgInvite{}, fmt.Errorf("commit: %w", err)
	}
	i.RevokedAt = &revokedAt
	i.Status = "revoked"
	return i, nil
}

// RedeemOrgInvite consumes a pending invite in one transaction: lock the
// invite (FOR UPDATE → no double use), create the team (name collision fails
// BEFORE any external call), run `register` (Zitadel account creation),
// then add the new sub as the team's lead and mark the invite used. A
// register failure rolls everything back and is returned wrapped in
// ErrRegister; a failure after a successful register is an
// *OrphanAccountError.
func (s *Store) RedeemOrgInvite(ctx context.Context, token, teamName, teamColor string,
	register func(ctx context.Context) (string, error)) (OrgInvite, Team, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return OrgInvite{}, Team{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	inv, err := s.scanInvite(tx.QueryRow(ctx, inviteSelect+` WHERE i.token_hash = $1 FOR UPDATE OF i`, auth.HashToken(token)))
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgInvite{}, Team{}, ErrInviteNotFound
	}
	if err != nil {
		return OrgInvite{}, Team{}, fmt.Errorf("lock org invite: %w", err)
	}
	if err := InviteStatusErr(inv.Status); err != nil {
		return OrgInvite{}, Team{}, err
	}

	team := Team{Name: teamName, Color: teamColor}
	if err := tx.QueryRow(ctx,
		`INSERT INTO teams (name, color) VALUES ($1, $2) RETURNING id::text, created_at`,
		teamName, teamColor,
	).Scan(&team.ID, &team.CreatedAt); err != nil {
		if isUniqueViolation(err) {
			return OrgInvite{}, Team{}, ErrConflict
		}
		return OrgInvite{}, Team{}, fmt.Errorf("insert team: %w", err)
	}

	sub, err := register(ctx)
	if err != nil {
		return OrgInvite{}, Team{}, fmt.Errorf("%w: %w", ErrRegister, err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO team_members (team_id, user_sub, role, added_by) VALUES ($1::uuid, $2, 'lead', $3)`,
		team.ID, sub, inv.CreatedBy); err != nil {
		return OrgInvite{}, Team{}, &OrphanAccountError{Sub: sub, Err: fmt.Errorf("insert lead: %w", err)}
	}
	var usedAt time.Time
	if err := tx.QueryRow(ctx,
		`UPDATE org_invites SET used_at = now(), used_by_sub = $2, team_id = $3::uuid
		 WHERE id = $1::uuid RETURNING used_at`,
		inv.ID, sub, team.ID,
	).Scan(&usedAt); err != nil {
		return OrgInvite{}, Team{}, &OrphanAccountError{Sub: sub, Err: fmt.Errorf("mark invite used: %w", err)}
	}
	if err := tx.Commit(ctx); err != nil {
		return OrgInvite{}, Team{}, &OrphanAccountError{Sub: sub, Err: fmt.Errorf("commit: %w", err)}
	}
	inv.UsedAt, inv.UsedBySub, inv.TeamID, inv.TeamName, inv.Status = &usedAt, sub, team.ID, team.Name, "used"
	return inv, team, nil
}

// ReserveInviteAttempt takes one registration attempt of invite id if fewer
// than max are in flight or were answered email_taken, and reports whether
// it did. The caller keeps the slot when Zitadel answers email_taken and
// gives it back (ReleaseInviteAttempt) on any other outcome.
func (s *Store) ReserveInviteAttempt(ctx context.Context, id string, max int) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE org_invites SET email_taken_count = email_taken_count + 1
		 WHERE id = $1::uuid AND email_taken_count < $2`, id, max)
	if err != nil {
		return false, fmt.Errorf("reserve invite attempt: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ReleaseInviteAttempt gives back a slot taken by ReserveInviteAttempt.
func (s *Store) ReleaseInviteAttempt(ctx context.Context, id string) error {
	if _, err := s.pool.Exec(ctx,
		`UPDATE org_invites SET email_taken_count = email_taken_count - 1
		 WHERE id = $1::uuid AND email_taken_count > 0`, id); err != nil {
		return fmt.Errorf("release invite attempt: %w", err)
	}
	return nil
}
