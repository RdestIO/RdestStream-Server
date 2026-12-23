package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CreateTeam inserts a new team. Returns ErrConflict when the name is taken.
func (s *Store) CreateTeam(ctx context.Context, name string) (Team, error) {
	t := Team{Name: name}
	err := s.pool.QueryRow(ctx,
		`INSERT INTO teams (name) VALUES ($1) RETURNING id::text, created_at`,
		name,
	).Scan(&t.ID, &t.CreatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return Team{}, ErrConflict
		}
		return Team{}, fmt.Errorf("insert team: %w", err)
	}
	return t, nil
}

// ListTeams returns all teams with member and stream counts.
func (s *Store) ListTeams(ctx context.Context) ([]TeamWithCounts, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT t.id::text, t.name, t.color, t.created_at,
		        (SELECT count(*) FROM team_members m WHERE m.team_id = t.id),
		        (SELECT count(*) FROM streams s WHERE s.team_id = t.id)
		 FROM teams t
		 ORDER BY t.created_at, t.id`)
	if err != nil {
		return nil, fmt.Errorf("list teams: %w", err)
	}
	defer rows.Close()

	out := []TeamWithCounts{}
	for rows.Next() {
		var t TeamWithCounts
		if err := rows.Scan(&t.ID, &t.Name, &t.Color, &t.CreatedAt, &t.MemberCount, &t.StreamCount); err != nil {
			return nil, fmt.Errorf("scan team: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetTeam returns the team with the given id, if any.
func (s *Store) GetTeam(ctx context.Context, id string) (Team, bool, error) {
	var t Team
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, name, color, created_at FROM teams WHERE id = $1::uuid`, id,
	).Scan(&t.ID, &t.Name, &t.Color, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Team{}, false, nil
	}
	if err != nil {
		return Team{}, false, fmt.Errorf("get team: %w", err)
	}
	return t, true, nil
}

// SetTeamColor updates the team's display color ("" clears it). Returns
// found=false when no team with that id exists.
func (s *Store) SetTeamColor(ctx context.Context, id, color string) (Team, bool, error) {
	var t Team
	err := s.pool.QueryRow(ctx,
		`UPDATE teams SET color = $2 WHERE id = $1::uuid
		 RETURNING id::text, name, color, created_at`, id, color,
	).Scan(&t.ID, &t.Name, &t.Color, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Team{}, false, nil
	}
	if err != nil {
		return Team{}, false, fmt.Errorf("set team color: %w", err)
	}
	return t, true, nil
}

// DeleteTeam removes a team; memberships cascade, streams get team_id = NULL.
// Returns false if no team with that id exists.
func (s *Store) DeleteTeam(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM teams WHERE id = $1::uuid`, id)
	if err != nil {
		return false, fmt.Errorf("delete team: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// AddTeamMember adds userSub to the team, idempotently (an existing row keeps
// its original role and added_by). Returns ErrTeamNotFound when the team does
// not exist.
func (s *Store) AddTeamMember(ctx context.Context, teamID, userSub, role, addedBy string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO team_members (team_id, user_sub, role, added_by) VALUES ($1::uuid, $2, $3, $4)
		 ON CONFLICT DO NOTHING`,
		teamID, userSub, role, addedBy)
	if err != nil {
		if isForeignKeyViolation(err) {
			return ErrTeamNotFound
		}
		return fmt.Errorf("add team member: %w", err)
	}
	return nil
}

// RemoveTeamMember removes userSub from the team, idempotently.
func (s *Store) RemoveTeamMember(ctx context.Context, teamID, userSub string) error {
	_, err := s.pool.Exec(ctx,
		`DELETE FROM team_members WHERE team_id = $1::uuid AND user_sub = $2`,
		teamID, userSub)
	if err != nil {
		return fmt.Errorf("remove team member: %w", err)
	}
	return nil
}

// ListTeamMembers returns the members of a team.
func (s *Store) ListTeamMembers(ctx context.Context, teamID string) ([]TeamMember, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT user_sub, added_at FROM team_members
		 WHERE team_id = $1::uuid ORDER BY added_at, user_sub`, teamID)
	if err != nil {
		return nil, fmt.Errorf("list team members: %w", err)
	}
	defer rows.Close()

	out := []TeamMember{}
	for rows.Next() {
		var m TeamMember
		if err := rows.Scan(&m.UserSub, &m.AddedAt); err != nil {
			return nil, fmt.Errorf("scan team member: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListTeamMembersDetailed returns the members of a team enriched from the
// users cache.
func (s *Store) ListTeamMembersDetailed(ctx context.Context, teamID string) ([]TeamMemberDetail, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT m.user_sub, m.role, m.added_by, m.added_at,
		        COALESCE(u.display_name, ''), COALESCE(u.email, ''), COALESCE(u.state, '')
		 FROM team_members m
		 LEFT JOIN users u ON u.sub = m.user_sub
		 WHERE m.team_id = $1::uuid ORDER BY m.added_at, m.user_sub`, teamID)
	if err != nil {
		return nil, fmt.Errorf("list team members detailed: %w", err)
	}
	defer rows.Close()

	out := []TeamMemberDetail{}
	for rows.Next() {
		var m TeamMemberDetail
		if err := rows.Scan(&m.UserSub, &m.Role, &m.AddedBy, &m.AddedAt, &m.DisplayName, &m.Email, &m.State); err != nil {
			return nil, fmt.Errorf("scan team member: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// RenameTeam updates the team name. Returns ErrConflict when the name is
// taken and found=false when no team with that id exists.
func (s *Store) RenameTeam(ctx context.Context, id, name string) (Team, bool, error) {
	var t Team
	err := s.pool.QueryRow(ctx,
		`UPDATE teams SET name = $2 WHERE id = $1::uuid
		 RETURNING id::text, name, color, created_at`, id, name,
	).Scan(&t.ID, &t.Name, &t.Color, &t.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Team{}, false, nil
	}
	if err != nil {
		if isUniqueViolation(err) {
			return Team{}, false, ErrConflict
		}
		return Team{}, false, fmt.Errorf("rename team: %w", err)
	}
	return t, true, nil
}

// ListTeamStreams returns the streams assigned to a team.
func (s *Store) ListTeamStreams(ctx context.Context, teamID string) ([]Stream, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id::text, name, path, publish_user, publish_pass, created_at, team_id::text, record_enabled, kind, comment
		 FROM streams WHERE team_id = $1::uuid ORDER BY created_at, id`, teamID)
	if err != nil {
		return nil, fmt.Errorf("list team streams: %w", err)
	}
	defer rows.Close()

	out := []Stream{}
	for rows.Next() {
		var st Stream
		if err := rows.Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.TeamID, &st.RecordEnabled, &st.Kind, &st.Comment); err != nil {
			return nil, fmt.Errorf("scan team stream: %w", err)
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// ListTeamsForUser returns the teams userSub is a member of, with their role.
func (s *Store) ListTeamsForUser(ctx context.Context, userSub string) ([]TeamMembership, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT t.id::text, t.name, t.color, t.created_at, m.role
		 FROM teams t
		 JOIN team_members m ON m.team_id = t.id
		 WHERE m.user_sub = $1
		 ORDER BY t.created_at, t.id`, userSub)
	if err != nil {
		return nil, fmt.Errorf("list teams for user: %w", err)
	}
	defer rows.Close()

	out := []TeamMembership{}
	for rows.Next() {
		var t TeamMembership
		if err := rows.Scan(&t.ID, &t.Name, &t.Color, &t.CreatedAt, &t.Role); err != nil {
			return nil, fmt.Errorf("scan team: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// IsTeamMember reports whether userSub belongs to the team.
func (s *Store) IsTeamMember(ctx context.Context, teamID, userSub string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM team_members WHERE team_id = $1::uuid AND user_sub = $2)`,
		teamID, userSub,
	).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("is team member: %w", err)
	}
	return ok, nil
}

// SetStreamTeam assigns (teamID non-nil) or unassigns (teamID nil) a stream's
// team. Returns found=false when the stream does not exist and
// ErrTeamNotFound when the referenced team does not exist.
func (s *Store) SetStreamTeam(ctx context.Context, streamID string, teamID *string) (Stream, *TeamRef, bool, error) {
	var (
		st        Stream
		teamName  *string
		teamColor *string
	)
	err := s.pool.QueryRow(ctx,
		`UPDATE streams SET team_id = $2::uuid WHERE id = $1::uuid
		 RETURNING id::text, name, path, publish_user, publish_pass, created_at, team_id::text, record_enabled, kind, comment,
		           (SELECT name FROM teams WHERE id = team_id),
		           (SELECT color FROM teams WHERE id = team_id)`,
		streamID, teamID,
	).Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.TeamID, &st.RecordEnabled, &st.Kind, &st.Comment, &teamName, &teamColor)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stream{}, nil, false, nil
	}
	if err != nil {
		if isForeignKeyViolation(err) {
			return Stream{}, nil, false, ErrTeamNotFound
		}
		return Stream{}, nil, false, fmt.Errorf("set stream team: %w", err)
	}
	var ref *TeamRef
	if st.TeamID != nil && teamName != nil {
		ref = &TeamRef{ID: *st.TeamID, Name: *teamName, Color: deref(teamColor)}
	}
	return st, ref, true, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ListStreamsForUser returns only streams assigned to a team userSub belongs
// to (streams with team_id IS NULL are admin-only and excluded here).
func (s *Store) ListStreamsForUser(ctx context.Context, userSub string) ([]StreamWithDevice, error) {
	return s.listStreams(ctx,
		`SELECT s.id::text, s.name, s.path, s.publish_user, s.publish_pass, s.created_at, s.team_id::text, s.record_enabled, s.kind, s.comment,
		        d.id::text, d.name, d.created_at, d.last_seen_at,
		        t.name, t.color
		 FROM streams s
		 JOIN team_members m ON m.team_id = s.team_id AND m.user_sub = $1
		 LEFT JOIN devices d ON d.stream_id = s.id
		 LEFT JOIN teams t ON t.id = s.team_id
		 ORDER BY s.created_at, s.id`, userSub)
}

// GetTeamMemberRole returns the member's role in the team ('member'|'lead').
// found=false when the sub is not a member.
func (s *Store) GetTeamMemberRole(ctx context.Context, teamID, sub string) (string, bool, error) {
	var role string
	err := s.pool.QueryRow(ctx,
		`SELECT role FROM team_members WHERE team_id = $1::uuid AND user_sub = $2`, teamID, sub,
	).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get team member role: %w", err)
	}
	return role, true, nil
}

// SetTeamMemberRole updates a member's role. found=false when the sub is not
// a member of the team.
func (s *Store) SetTeamMemberRole(ctx context.Context, teamID, sub, role string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE team_members SET role = $3 WHERE team_id = $1::uuid AND user_sub = $2`,
		teamID, sub, role)
	if err != nil {
		return false, fmt.Errorf("set team member role: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// IsLeadOfAnyTeam reports whether sub leads at least one team (gates the
// lead-scoped user picker).
func (s *Store) IsLeadOfAnyTeam(ctx context.Context, sub string) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM team_members WHERE user_sub = $1 AND role = 'lead')`, sub,
	).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("is lead of any team: %w", err)
	}
	return ok, nil
}
