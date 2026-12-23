package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ViewPublicLink is a row of the view_public_links table: an optional
// password-protected public link for one view, keyed by an unguessable slug.
type ViewPublicLink struct {
	ViewID       string
	Slug         string
	PasswordHash string
	CreatedBy    string
	CreatedAt    time.Time
}

// SetViewPublicLink publishes (or rotates) viewID's public link: verifies the
// view belongs to ownerSub (found=false otherwise, matching SetViewTeams),
// then upserts the slug/password hash in one statement (a second publish
// call replaces the previous slug — the old link stops resolving).
func (s *Store) SetViewPublicLink(ctx context.Context, viewID, ownerSub, slug, passwordHash, createdBy string) (bool, error) {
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

	_, err = tx.Exec(ctx,
		`INSERT INTO view_public_links (view_id, slug, password_hash, created_by, created_at)
		 VALUES ($1::uuid, $2, $3, $4, now())
		 ON CONFLICT (view_id) DO UPDATE
		     SET slug = excluded.slug, password_hash = excluded.password_hash,
		         created_by = excluded.created_by, created_at = excluded.created_at`,
		viewID, slug, passwordHash, createdBy,
	)
	if err != nil {
		return false, fmt.Errorf("upsert view public link: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}

// DeleteViewPublicLink unpublishes viewID's public link (owner-scoped).
// Returns found=false when the view has no link, does not exist, or belongs
// to someone else.
func (s *Store) DeleteViewPublicLink(ctx context.Context, viewID, ownerSub string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM view_public_links
		 USING views
		 WHERE view_public_links.view_id = views.id
		   AND views.id = $1::uuid
		   AND views.owner_sub = $2`,
		viewID, ownerSub,
	)
	if err != nil {
		return false, fmt.Errorf("delete view public link: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// GetViewPublicLink returns viewID's public link row, if any. No ownership
// check: callers that need owner scoping (e.g. the API's GET .../public)
// load the view via GetView first.
func (s *Store) GetViewPublicLink(ctx context.Context, viewID string) (ViewPublicLink, bool, error) {
	var l ViewPublicLink
	err := s.pool.QueryRow(ctx,
		`SELECT view_id::text, slug, password_hash, created_by, created_at
		 FROM view_public_links WHERE view_id = $1::uuid`, viewID,
	).Scan(&l.ViewID, &l.Slug, &l.PasswordHash, &l.CreatedBy, &l.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ViewPublicLink{}, false, nil
	}
	if err != nil {
		return ViewPublicLink{}, false, fmt.Errorf("get view public link: %w", err)
	}
	return l, true, nil
}

// GetViewByPublicSlug resolves a public link slug to its view and link row,
// for the unauthenticated public endpoints.
func (s *Store) GetViewByPublicSlug(ctx context.Context, slug string) (View, ViewPublicLink, bool, error) {
	var v View
	var l ViewPublicLink
	err := s.pool.QueryRow(ctx,
		`SELECT v.id::text, v.owner_sub, v.name, v.created_at,
		        l.view_id::text, l.slug, l.password_hash, l.created_by, l.created_at
		 FROM view_public_links l
		 JOIN views v ON v.id = l.view_id
		 WHERE l.slug = $1`, slug,
	).Scan(&v.ID, &v.OwnerSub, &v.Name, &v.CreatedAt,
		&l.ViewID, &l.Slug, &l.PasswordHash, &l.CreatedBy, &l.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return View{}, ViewPublicLink{}, false, nil
	}
	if err != nil {
		return View{}, ViewPublicLink{}, false, fmt.Errorf("get view by public slug: %w", err)
	}
	return v, l, true, nil
}
