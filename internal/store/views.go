package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// View is a row of the views table (a saved multi-stream grid, private to
// its owner).
type View struct {
	ID        string
	OwnerSub  string
	Name      string
	CreatedAt time.Time
}

// ViewSummary is a view plus its stream count, for the owner's list.
type ViewSummary struct {
	View
	StreamCount int
}

// SharedViewSummary is a view shared to one of userSub's teams, for the
// recipient's list (ListSharedViews). Teams holds only the teams THE USER
// belongs to that this view is shared through, not every team it's shared
// to overall.
type SharedViewSummary struct {
	View
	StreamCount int
	OwnerName   string // from the users cache; '' when the owner has no cache row
	Teams       []TeamRef
}

// ViewStream is one stream of a view, in position order. TeamID is needed by
// the API layer to decide per-caller accessibility.
type ViewStream struct {
	ID       string
	Name     string
	Path     string
	Kind     string
	Comment  string
	TeamID   *string
	Position int
}

// CreateView inserts a view owned by ownerSub with the given streams
// (position = slice order). Returns ErrStreamNotFound when a stream id does
// not exist (FK violation).
func (s *Store) CreateView(ctx context.Context, ownerSub, name string, streamIDs []string) (View, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return View{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	v := View{OwnerSub: ownerSub, Name: name}
	err = tx.QueryRow(ctx,
		`INSERT INTO views (owner_sub, name) VALUES ($1, $2) RETURNING id::text, created_at`,
		ownerSub, name,
	).Scan(&v.ID, &v.CreatedAt)
	if err != nil {
		return View{}, fmt.Errorf("insert view: %w", err)
	}
	if err := insertViewStreams(ctx, tx, v.ID, streamIDs); err != nil {
		return View{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return View{}, fmt.Errorf("commit: %w", err)
	}
	return v, nil
}

// insertViewStreams writes the view_streams rows for viewID in slice order.
func insertViewStreams(ctx context.Context, tx pgx.Tx, viewID string, streamIDs []string) error {
	for i, sid := range streamIDs {
		if _, err := tx.Exec(ctx,
			`INSERT INTO view_streams (view_id, stream_id, position) VALUES ($1::uuid, $2::uuid, $3)`,
			viewID, sid, i,
		); err != nil {
			if isForeignKeyViolation(err) {
				return ErrStreamNotFound
			}
			return fmt.Errorf("insert view stream: %w", err)
		}
	}
	return nil
}

// ListViews returns ownerSub's views with stream counts.
func (s *Store) ListViews(ctx context.Context, ownerSub string) ([]ViewSummary, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT v.id::text, v.owner_sub, v.name, v.created_at,
		        (SELECT count(*) FROM view_streams vs WHERE vs.view_id = v.id)
		 FROM views v
		 WHERE v.owner_sub = $1
		 ORDER BY v.created_at, v.id`, ownerSub)
	if err != nil {
		return nil, fmt.Errorf("list views: %w", err)
	}
	defer rows.Close()

	out := []ViewSummary{}
	for rows.Next() {
		var v ViewSummary
		if err := rows.Scan(&v.ID, &v.OwnerSub, &v.Name, &v.CreatedAt, &v.StreamCount); err != nil {
			return nil, fmt.Errorf("scan view: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// GetView returns the view with the given id iff it belongs to ownerSub
// (owner scoping: other users' views look like they do not exist).
func (s *Store) GetView(ctx context.Context, id, ownerSub string) (View, bool, error) {
	var v View
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, owner_sub, name, created_at
		 FROM views WHERE id = $1::uuid AND owner_sub = $2`, id, ownerSub,
	).Scan(&v.ID, &v.OwnerSub, &v.Name, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return View{}, false, nil
	}
	if err != nil {
		return View{}, false, fmt.Errorf("get view: %w", err)
	}
	return v, true, nil
}

// ListViewStreams returns the streams of a view in position order. Streams
// deleted from the streams table cascade out of view_streams, so every row
// returned still exists.
func (s *Store) ListViewStreams(ctx context.Context, viewID string) ([]ViewStream, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT st.id::text, st.name, st.path, st.kind, st.comment, st.team_id::text, vs.position
		 FROM view_streams vs
		 JOIN streams st ON st.id = vs.stream_id
		 WHERE vs.view_id = $1::uuid
		 ORDER BY vs.position, st.id`, viewID)
	if err != nil {
		return nil, fmt.Errorf("list view streams: %w", err)
	}
	defer rows.Close()

	out := []ViewStream{}
	for rows.Next() {
		var vs ViewStream
		if err := rows.Scan(&vs.ID, &vs.Name, &vs.Path, &vs.Kind, &vs.Comment, &vs.TeamID, &vs.Position); err != nil {
			return nil, fmt.Errorf("scan view stream: %w", err)
		}
		out = append(out, vs)
	}
	return out, rows.Err()
}

// UpdateView renames a view (name non-nil) and/or replaces its stream set
// (streamIDs non-nil; position = slice order). Owner-scoped: returns
// found=false when the view does not exist or belongs to someone else.
func (s *Store) UpdateView(ctx context.Context, id, ownerSub string, name *string, streamIDs []string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Ownership check + row lock in one statement.
	var lockedID string
	err = tx.QueryRow(ctx,
		`SELECT id::text FROM views WHERE id = $1::uuid AND owner_sub = $2 FOR UPDATE`,
		id, ownerSub,
	).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock view: %w", err)
	}

	if name != nil {
		if _, err := tx.Exec(ctx, `UPDATE views SET name = $2 WHERE id = $1::uuid`, id, *name); err != nil {
			return false, fmt.Errorf("rename view: %w", err)
		}
	}
	if streamIDs != nil {
		if _, err := tx.Exec(ctx, `DELETE FROM view_streams WHERE view_id = $1::uuid`, id); err != nil {
			return false, fmt.Errorf("clear view streams: %w", err)
		}
		if err := insertViewStreams(ctx, tx, id, streamIDs); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}

// DeleteView removes a view (owner-scoped); view_streams cascade. Returns
// false when the view does not exist or belongs to someone else.
func (s *Store) DeleteView(ctx context.Context, id, ownerSub string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM views WHERE id = $1::uuid AND owner_sub = $2`, id, ownerSub)
	if err != nil {
		return false, fmt.Errorf("delete view: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteViewsByOwner deletes every saved view of the sub (account deletion
// cleanup; view_streams rows cascade).
func (s *Store) DeleteViewsByOwner(ctx context.Context, sub string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM views WHERE owner_sub = $1`, sub)
	if err != nil {
		return 0, fmt.Errorf("delete views by owner: %w", err)
	}
	return tag.RowsAffected(), nil
}

// SetViewTeams replaces the set of teams a view is shared with, in one tx:
// verifies the view belongs to ownerSub (found=false and no change
// otherwise, matching UpdateView/DeleteView), then deletes the existing
// view_teams rows and inserts teamIDs (duplicates collapse silently).
// Returns ErrTeamNotFound when a teamID does not exist (FK violation); the
// whole replace rolls back in that case. An empty teamIDs unshares the view
// from everyone.
func (s *Store) SetViewTeams(ctx context.Context, viewID, ownerSub string, teamIDs []string, sharedBy string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var lockedID string
	err = tx.QueryRow(ctx,
		`SELECT id::text FROM views WHERE id = $1::uuid AND owner_sub = $2 FOR UPDATE`,
		viewID, ownerSub,
	).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock view: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM view_teams WHERE view_id = $1::uuid`, viewID); err != nil {
		return false, fmt.Errorf("clear view teams: %w", err)
	}
	for _, teamID := range teamIDs {
		if _, err := tx.Exec(ctx,
			`INSERT INTO view_teams (view_id, team_id, shared_by) VALUES ($1::uuid, $2::uuid, $3)
			 ON CONFLICT (view_id, team_id) DO NOTHING`,
			viewID, teamID, sharedBy,
		); err != nil {
			if isForeignKeyViolation(err) {
				return false, ErrTeamNotFound
			}
			return false, fmt.Errorf("insert view team: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}

// ListViewTeams returns the teams a view is shared with, ordered by team
// created_at.
func (s *Store) ListViewTeams(ctx context.Context, viewID string) ([]TeamRef, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT t.id::text, t.name, t.color
		 FROM view_teams vt
		 JOIN teams t ON t.id = vt.team_id
		 WHERE vt.view_id = $1::uuid
		 ORDER BY t.created_at, t.id`, viewID)
	if err != nil {
		return nil, fmt.Errorf("list view teams: %w", err)
	}
	defer rows.Close()

	out := []TeamRef{}
	for rows.Next() {
		var t TeamRef
		if err := rows.Scan(&t.ID, &t.Name, &t.Color); err != nil {
			return nil, fmt.Errorf("scan view team: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetViewShared returns the view with the given id IF it is shared (via
// view_teams) to at least one team userSub belongs to AND userSub is not its
// owner (owners use GetView; this never returns your own views).
func (s *Store) GetViewShared(ctx context.Context, id, userSub string) (View, bool, error) {
	var v View
	err := s.pool.QueryRow(ctx,
		`SELECT v.id::text, v.owner_sub, v.name, v.created_at
		 FROM views v
		 JOIN view_teams vt ON vt.view_id = v.id
		 JOIN team_members m ON m.team_id = vt.team_id AND m.user_sub = $2
		 WHERE v.id = $1::uuid AND v.owner_sub <> $2
		 LIMIT 1`, id, userSub,
	).Scan(&v.ID, &v.OwnerSub, &v.Name, &v.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return View{}, false, nil
	}
	if err != nil {
		return View{}, false, fmt.Errorf("get shared view: %w", err)
	}
	return v, true, nil
}

// ListSharedViews returns views shared (via view_teams) to any team userSub
// belongs to, excluding userSub's own views. OwnerName comes from a LEFT
// JOIN against the users cache ("" when the owner has no cache row). A view
// shared through two of the caller's teams appears once, with both teams in
// Teams (which lists only the teams the caller belongs to, not every team
// the view is shared to).
func (s *Store) ListSharedViews(ctx context.Context, userSub string) ([]SharedViewSummary, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT DISTINCT v.id::text, v.owner_sub, v.name, v.created_at,
		        (SELECT count(*) FROM view_streams vs WHERE vs.view_id = v.id),
		        COALESCE(u.display_name, '')
		 FROM views v
		 JOIN view_teams vt ON vt.view_id = v.id
		 JOIN team_members m ON m.team_id = vt.team_id AND m.user_sub = $1
		 LEFT JOIN users u ON u.sub = v.owner_sub
		 WHERE v.owner_sub <> $1
		 -- ORDER BY expressions must appear verbatim in the SELECT DISTINCT
		 -- list for Postgres; use ordinal positions (4 = created_at, 1 = id)
		 -- rather than re-typing v.created_at, v.id (id there is ::text).
		 ORDER BY 4, 1`, userSub)
	if err != nil {
		return nil, fmt.Errorf("list shared views: %w", err)
	}
	defer rows.Close()

	out := []SharedViewSummary{}
	ids := []string{}
	for rows.Next() {
		var v SharedViewSummary
		if err := rows.Scan(&v.ID, &v.OwnerSub, &v.Name, &v.CreatedAt, &v.StreamCount, &v.OwnerName); err != nil {
			return nil, fmt.Errorf("scan shared view: %w", err)
		}
		v.Teams = []TeamRef{}
		out = append(out, v)
		ids = append(ids, v.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return out, nil
	}

	trows, err := s.pool.Query(ctx,
		`SELECT vt.view_id::text, t.id::text, t.name, t.color
		 FROM view_teams vt
		 JOIN teams t ON t.id = vt.team_id
		 JOIN team_members m ON m.team_id = vt.team_id AND m.user_sub = $1
		 WHERE vt.view_id = ANY($2::uuid[])
		 ORDER BY t.created_at, t.id`, userSub, ids)
	if err != nil {
		return nil, fmt.Errorf("shared view teams: %w", err)
	}
	defer trows.Close()
	byView := map[string][]TeamRef{}
	for trows.Next() {
		var viewID string
		var ref TeamRef
		if err := trows.Scan(&viewID, &ref.ID, &ref.Name, &ref.Color); err != nil {
			return nil, fmt.Errorf("scan shared view team: %w", err)
		}
		byView[viewID] = append(byView[viewID], ref)
	}
	if err := trows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if refs, ok := byView[out[i].ID]; ok {
			out[i].Teams = refs
		}
	}
	return out, nil
}
