package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// User is a row of the users cache table (mirror of the Zitadel directory).
type User struct {
	Sub         string
	Email       string
	DisplayName string
	Username    string
	State       string // 'active' | 'inactive' | 'deleted'
	Locked      bool   // Zitadel's lockout, mirrored for display; State stays 'active'
	IsAdmin     bool
	// AdminKnown: IsAdmin was written by a directory sync with a successful
	// grants listing or by a panel grant/revoke, so false is a fact rather
	// than a default.
	AdminKnown bool
	Blocked    bool
	InvitedBy  string // sub of the admin/lead who created this account via the panel; '' = unknown/pre-feature/synced-only
	SyncedAt   *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// UserTeamRef is one team membership attached to a user row.
type UserTeamRef struct {
	ID    string
	Name  string
	Color string
	Role  string // 'member' | 'lead'
}

// UserWithTeams is a user plus their team memberships.
type UserWithTeams struct {
	User
	Teams []UserTeamRef
}

// UserQuery filters SearchUsers. Zero value lists everything (Limit required).
type UserQuery struct {
	Q         string // substring of display_name/email/username (case-insensitive) or sub (case-sensitive)
	State     string // '' = all
	NoTeam    bool   // only users with no team membership
	InvitedBy string // '' = no scoping; otherwise exact match on invited_by (the lead picker)
	Limit     int
	Offset    int
}

// UpsertUsers inserts or refreshes directory rows. blocked is never touched.
// invited_by is set on INSERT (from u.InvitedBy) but never touched by the
// UPDATE branch either — same pattern as blocked, since a directory sync
// never knows who invited an already-cached account. Callers that create an
// account (the admin create-user and lead-invite handlers) pass InvitedBy on
// the User they upsert; background sync passes rows with InvitedBy == "",
// which only takes effect for a row this call inserts for the first time.
// is_admin is updated from the grants listing only when updateAdmin is true,
// and is_admin and state only when the panel has not written them within
// PanelWriteHold (admin_set_at, state_set_at), locked only when the panel has
// not unlocked the account within LockedWriteHold (locked_set_at): a lagging Zitadel projection
// or the client's listing cache must not undo a grant, revoke, deactivate or
// reactivate the panel just made, since state and the admin flag decide
// whether the account's requests pass. is_admin_known becomes true wherever
// is_admin is taken from the grants listing and never goes back to false.
// A listed row's missed_passes goes back to 0. A sub purged within
// RevokedSubjectHold is not inserted again.
func (s *Store) UpsertUsers(ctx context.Context, users []User, updateAdmin bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	for _, u := range users {
		_, err := tx.Exec(ctx,
			`INSERT INTO users (sub, email, display_name, username, state, locked, is_admin, is_admin_known, invited_by, synced_at, updated_at)
			 SELECT $1::text, $2::text, $3::text, $4::text, $5::text, $11::boolean, $6::boolean, $8::boolean, $7::text, now(), now()
			 WHERE NOT EXISTS (SELECT 1 FROM revoked_subjects WHERE sub = $1::text AND revoked_at >= now() - make_interval(secs => $10::float8))
			 ON CONFLICT (sub) DO UPDATE SET
			   email = EXCLUDED.email,
			   display_name = EXCLUDED.display_name,
			   username = EXCLUDED.username,
			   state = CASE WHEN users.state_set_at IS NULL OR users.state_set_at < now() - make_interval(secs => $9::float8) THEN EXCLUDED.state ELSE users.state END,
			   locked = CASE WHEN users.locked_set_at IS NULL OR users.locked_set_at < now() - make_interval(secs => $12::float8) THEN EXCLUDED.locked ELSE users.locked END,
			   is_admin = CASE WHEN $8::boolean AND (users.admin_set_at IS NULL OR users.admin_set_at < now() - make_interval(secs => $9::float8)) THEN EXCLUDED.is_admin ELSE users.is_admin END,
			   is_admin_known = users.is_admin_known OR ($8::boolean AND (users.admin_set_at IS NULL OR users.admin_set_at < now() - make_interval(secs => $9::float8))),
			   missed_passes = 0,
			   first_missed_at = NULL,
			   synced_at = now(),
			   updated_at = now()`,
			u.Sub, u.Email, u.DisplayName, u.Username, u.State, u.IsAdmin, u.InvitedBy, updateAdmin,
			PanelWriteHold.Seconds(), RevokedSubjectHold.Seconds(), u.Locked, LockedWriteHold.Seconds())
		if err != nil {
			return fmt.Errorf("upsert user %s: %w", u.Sub, err)
		}
	}
	return tx.Commit(ctx)
}

// PanelWriteHold is how long the directory sync leaves a state or admin
// flag the panel wrote alone.
const PanelWriteHold = 10 * time.Minute

// LockedWriteHold is how long the directory sync leaves the lock flag the
// panel's unlock cleared alone. It decides nothing and is shorter than
// PanelWriteHold, so an account locked again soon after an unlock shows as
// locked from the first sync after it.
const LockedWriteHold = time.Minute

// MarkUsersDeletedExcept records one complete directory listing taken at
// listedAt: every cached user absent from presentSubs and created before
// createdBefore counts a missed pass, every present one goes back to 0, and
// a user that missed two consecutive passes is marked deleted. A second
// miss counts only from spacing after the pass that counted the first
// (first_missed_at); passes in between count nothing. It returns the number
// marked. Call ONLY after a listing that completed every page without
// error. Rows created later are spared: Zitadel's user search may not list
// an account created moments ago. Two passes are required because one
// listing can still lack an account (offset pages shift when an account is
// deleted between page fetches; a users projection can lag), and a deleted
// row refuses the account's requests. Two calls at once count one miss: a
// row the other transaction changed is checked again against its new
// values.
func (s *Store) MarkUsersDeletedExcept(ctx context.Context, presentSubs []string, createdBefore, listedAt time.Time, spacing time.Duration) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(ctx,
		`UPDATE users SET missed_passes = 0, first_missed_at = NULL
		 WHERE (missed_passes <> 0 OR first_missed_at IS NOT NULL) AND sub = ANY($1)`, presentSubs); err != nil {
		return 0, fmt.Errorf("reset missed passes: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE users SET missed_passes = missed_passes + 1
		 WHERE state <> 'deleted' AND NOT (sub = ANY($1)) AND created_at < $2
		   AND missed_passes > 0 AND first_missed_at <= $3`,
		presentSubs, createdBefore, listedAt.Add(-spacing)); err != nil {
		return 0, fmt.Errorf("count missed passes: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE users SET missed_passes = 1, first_missed_at = $3
		 WHERE state <> 'deleted' AND NOT (sub = ANY($1)) AND created_at < $2
		   AND missed_passes = 0`,
		presentSubs, createdBefore, listedAt); err != nil {
		return 0, fmt.Errorf("count first missed pass: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE users SET state = 'deleted', updated_at = now(), synced_at = now()
		 WHERE state <> 'deleted' AND missed_passes >= 2 AND NOT (sub = ANY($1))`, presentSubs)
	if err != nil {
		return 0, fmt.Errorf("mark users deleted: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return tag.RowsAffected(), nil
}

// LatestFirstMiss returns the latest first_missed_at of an account with one
// counted miss that is not deleted yet; zero when there is none.
func (s *Store) LatestFirstMiss(ctx context.Context) (time.Time, error) {
	var latest *time.Time
	if err := s.pool.QueryRow(ctx,
		`SELECT max(first_missed_at) FROM users WHERE state <> 'deleted' AND missed_passes > 0`,
	).Scan(&latest); err != nil {
		return time.Time{}, fmt.Errorf("latest first miss: %w", err)
	}
	if latest == nil {
		return time.Time{}, nil
	}
	return *latest, nil
}

// GetUser returns one cached user by sub.
func (s *Store) GetUser(ctx context.Context, sub string) (User, bool, error) {
	var u User
	err := s.pool.QueryRow(ctx,
		`SELECT sub, email, display_name, username, state, locked, is_admin, is_admin_known, blocked, invited_by, synced_at, created_at, updated_at
		 FROM users WHERE sub = $1`, sub,
	).Scan(&u.Sub, &u.Email, &u.DisplayName, &u.Username, &u.State, &u.Locked, &u.IsAdmin, &u.AdminKnown, &u.Blocked, &u.InvitedBy, &u.SyncedAt, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, false, nil
	}
	if err != nil {
		return User{}, false, fmt.Errorf("get user: %w", err)
	}
	return u, true, nil
}

// SearchUsers returns one page of the users cache plus the total match count
// and each user's team memberships.
func (s *Store) SearchUsers(ctx context.Context, q UserQuery) ([]UserWithTeams, int, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT sub, email, display_name, username, state, locked, is_admin, is_admin_known, blocked, invited_by, synced_at, created_at, updated_at,
		        count(*) OVER () AS total
		 FROM users u
		 WHERE ($1 = '' OR position(lower($1) in lower(u.display_name)) > 0
		        OR position(lower($1) in lower(u.email)) > 0
		        OR position(lower($1) in lower(u.username)) > 0
		        OR position($1 in u.sub) > 0)
		   AND ($2 = '' OR u.state = $2)
		   AND (NOT $3::bool OR NOT EXISTS (SELECT 1 FROM team_members m WHERE m.user_sub = u.sub))
		   AND ($6 = '' OR u.invited_by = $6)
		 ORDER BY lower(u.display_name), u.sub
		 LIMIT $4 OFFSET $5`,
		q.Q, q.State, q.NoTeam, q.Limit, q.Offset, q.InvitedBy)
	if err != nil {
		return nil, 0, fmt.Errorf("search users: %w", err)
	}
	defer rows.Close()

	out := []UserWithTeams{}
	total := 0
	subs := []string{}
	for rows.Next() {
		var u UserWithTeams
		if err := rows.Scan(&u.Sub, &u.Email, &u.DisplayName, &u.Username, &u.State, &u.Locked, &u.IsAdmin, &u.AdminKnown, &u.Blocked, &u.InvitedBy,
			&u.SyncedAt, &u.CreatedAt, &u.UpdatedAt, &total); err != nil {
			return nil, 0, fmt.Errorf("scan user: %w", err)
		}
		u.Teams = []UserTeamRef{}
		out = append(out, u)
		subs = append(subs, u.Sub)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(out) == 0 {
		return out, total, nil
	}

	trows, err := s.pool.Query(ctx,
		`SELECT m.user_sub, t.id::text, t.name, t.color, m.role
		 FROM team_members m JOIN teams t ON t.id = m.team_id
		 WHERE m.user_sub = ANY($1)
		 ORDER BY t.created_at, t.id`, subs)
	if err != nil {
		return nil, 0, fmt.Errorf("user teams: %w", err)
	}
	defer trows.Close()
	bySub := map[string][]UserTeamRef{}
	for trows.Next() {
		var sub string
		var ref UserTeamRef
		if err := trows.Scan(&sub, &ref.ID, &ref.Name, &ref.Color, &ref.Role); err != nil {
			return nil, 0, fmt.Errorf("scan user team: %w", err)
		}
		bySub[sub] = append(bySub[sub], ref)
	}
	if err := trows.Err(); err != nil {
		return nil, 0, err
	}
	for i := range out {
		if refs, ok := bySub[out[i].Sub]; ok {
			out[i].Teams = refs
		}
	}
	return out, total, nil
}

// SetUserBlocked toggles the local denylist flag. found=false when the sub
// has no cache row.
func (s *Store) SetUserBlocked(ctx context.Context, sub string, blocked bool) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE users SET blocked = $2, updated_at = now() WHERE sub = $1`, sub, blocked)
	if err != nil {
		return false, fmt.Errorf("set user blocked: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// SetUserState updates the mirrored account state ('active'|'inactive'|'deleted').
func (s *Store) SetUserState(ctx context.Context, sub, state string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE users SET state = $2, state_set_at = now(), updated_at = now() WHERE sub = $1`, sub, state)
	if err != nil {
		return false, fmt.Errorf("set user state: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// SetUserUnlocked clears the mirrored lockout after the panel's unlock and
// starts LockedWriteHold, so a listing taken before the unlock does not lock
// the row again.
func (s *Store) SetUserUnlocked(ctx context.Context, sub string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE users SET locked = false, locked_set_at = now(), updated_at = now() WHERE sub = $1`, sub)
	if err != nil {
		return false, fmt.Errorf("set user unlocked: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// SetUserAdminFlag updates the mirrored admin flag after a grant/revoke.
func (s *Store) SetUserAdminFlag(ctx context.Context, sub string, isAdmin bool) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE users SET is_admin = $2, is_admin_known = true, admin_set_at = now(), updated_at = now() WHERE sub = $1`, sub, isAdmin)
	if err != nil {
		return false, fmt.Errorf("set user admin flag: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// ListBlockedSubs returns the denylist: subs with blocked=true and subs
// purged within RevokedSubjectHold.
func (s *Store) ListBlockedSubs(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT sub FROM users WHERE blocked
		 UNION SELECT sub FROM revoked_subjects WHERE revoked_at >= now() - make_interval(secs => $1)`,
		RevokedSubjectHold.Seconds())
	if err != nil {
		return nil, fmt.Errorf("list blocked subs: %w", err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var sub string
		if err := rows.Scan(&sub); err != nil {
			return nil, fmt.Errorf("scan blocked sub: %w", err)
		}
		out = append(out, sub)
	}
	return out, rows.Err()
}

// CountActiveAdmins counts usable admin accounts (mirror-based): admin flag
// set, state active, not blocked. Used by the last-admin guard.
func (s *Store) CountActiveAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM users WHERE is_admin AND state = 'active' AND NOT blocked`,
	).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count active admins: %w", err)
	}
	return n, nil
}

// RemoveUserMemberships deletes every team membership of the sub (account
// deletion cleanup).
func (s *Store) RemoveUserMemberships(ctx context.Context, sub string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM team_members WHERE user_sub = $1`, sub)
	if err != nil {
		return 0, fmt.Errorf("remove user memberships: %w", err)
	}
	return tag.RowsAffected(), nil
}

// RevokedSubjectHold is how long a purged sub stays refused. It must exceed
// the longest access-token lifetime of the Zitadel instance (default 12 h).
const RevokedSubjectHold = 30 * 24 * time.Hour

// PurgeUser removes a users row in state 'deleted' and, in the same
// statement, records its sub in revoked_subjects, which keeps the sub refused
// (SubjectRevoked, ListBlockedSubs) and out of UpsertUsers for
// RevokedSubjectHold. Revocations older than that are pruned here.
// found=false when there is no such row (wrong sub, or the row is not in
// state 'deleted'). The returned row is the user's last-known identity for
// the caller's audit entry.
func (s *Store) PurgeUser(ctx context.Context, sub string) (User, bool, error) {
	var u User
	err := s.pool.QueryRow(ctx,
		`WITH purged AS (
		   DELETE FROM users WHERE sub = $1 AND state = 'deleted'
		   RETURNING sub, email, display_name, username, state, locked, is_admin, is_admin_known, blocked, invited_by, synced_at, created_at, updated_at
		 ), revoked AS (
		   INSERT INTO revoked_subjects (sub) SELECT sub FROM purged
		   ON CONFLICT (sub) DO UPDATE SET revoked_at = now()
		 ), pruned AS (
		   DELETE FROM revoked_subjects WHERE revoked_at < now() - make_interval(secs => $2) AND sub <> $1
		 )
		 SELECT * FROM purged`,
		sub, RevokedSubjectHold.Seconds(),
	).Scan(&u.Sub, &u.Email, &u.DisplayName, &u.Username, &u.State, &u.Locked, &u.IsAdmin, &u.AdminKnown, &u.Blocked, &u.InvitedBy, &u.SyncedAt, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, false, nil
	}
	if err != nil {
		return User{}, false, fmt.Errorf("purge user: %w", err)
	}
	return u, true, nil
}

// SubjectRevoked reports whether sub was purged within RevokedSubjectHold.
func (s *Store) SubjectRevoked(ctx context.Context, sub string) (bool, error) {
	var revoked bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM revoked_subjects WHERE sub = $1 AND revoked_at >= now() - make_interval(secs => $2))`,
		sub, RevokedSubjectHold.Seconds()).Scan(&revoked)
	if err != nil {
		return false, fmt.Errorf("subject revoked: %w", err)
	}
	return revoked, nil
}
