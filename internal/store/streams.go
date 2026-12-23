package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// CreateStream inserts a new stream. Returns ErrConflict if the path is taken.
func (s *Store) CreateStream(ctx context.Context, name, path, publishUser, publishPass, kind string) (Stream, error) {
	sealedPass, err := s.seal(auth.ColumnPublishPass, publishPass)
	if err != nil {
		return Stream{}, err
	}
	st := Stream{Name: name, Path: path, PublishUser: publishUser, PublishPass: publishPass, Kind: kind}
	err = s.pool.QueryRow(ctx,
		`INSERT INTO streams (name, path, publish_user, publish_pass, kind)
		 VALUES ($1, $2, $3, $4, $5)
		 RETURNING id::text, created_at`,
		name, path, publishUser, sealedPass, kind,
	).Scan(&st.ID, &st.CreatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return Stream{}, ErrConflict
		}
		return Stream{}, fmt.Errorf("insert stream: %w", err)
	}
	return st, nil
}

// CreateTeamStream inserts a new stream already assigned to a team — used by
// the team-lead self-service create endpoint (mirrors CreateStream, which
// always creates unassigned streams for the admin endpoint). Returns
// ErrConflict if the path is taken and ErrTeamNotFound if teamID does not
// reference an existing team. maxStreams > 0 caps the team's streams: at the
// cap it returns ErrLimit. The count runs under the team row's lock, so
// concurrent creates cannot pass the cap together.
func (s *Store) CreateTeamStream(ctx context.Context, name, path, publishUser, publishPass, kind, teamID string, maxStreams int) (Stream, error) {
	sealedPass, err := s.seal(auth.ColumnPublishPass, publishPass)
	if err != nil {
		return Stream{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Stream{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	if maxStreams > 0 {
		n, found, err := lockedTeamCount(ctx, tx, teamID, `SELECT count(*) FROM streams WHERE team_id = $1::uuid`)
		if err != nil {
			return Stream{}, fmt.Errorf("count team streams: %w", err)
		}
		if !found {
			return Stream{}, ErrTeamNotFound
		}
		if n >= maxStreams {
			return Stream{}, ErrLimit
		}
	}
	st := Stream{Name: name, Path: path, PublishUser: publishUser, PublishPass: publishPass, Kind: kind, TeamID: &teamID}
	err = tx.QueryRow(ctx,
		`INSERT INTO streams (name, path, publish_user, publish_pass, kind, team_id)
		 VALUES ($1, $2, $3, $4, $5, $6::uuid)
		 RETURNING id::text, created_at`,
		name, path, publishUser, sealedPass, kind, teamID,
	).Scan(&st.ID, &st.CreatedAt)
	if err != nil {
		if isUniqueViolation(err) {
			return Stream{}, ErrConflict
		}
		if isForeignKeyViolation(err) {
			return Stream{}, ErrTeamNotFound
		}
		return Stream{}, fmt.Errorf("insert team stream: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Stream{}, fmt.Errorf("commit: %w", err)
	}
	return st, nil
}

// lockedTeamCount locks the team row (FOR NO KEY UPDATE, which leaves
// inserts referencing the team free) and then runs countQuery ($1 = team
// id). Two statements on purpose: under READ COMMITTED a statement's
// snapshot predates its own lock wait, so a count in the locking statement
// would miss rows committed by the transaction it waited for. found is
// false when the team does not exist.
func lockedTeamCount(ctx context.Context, tx pgx.Tx, teamID, countQuery string) (n int, found bool, err error) {
	var one int
	err = tx.QueryRow(ctx, `SELECT 1 FROM teams WHERE id = $1::uuid FOR NO KEY UPDATE`, teamID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if err := tx.QueryRow(ctx, countQuery, teamID).Scan(&n); err != nil {
		return 0, true, err
	}
	return n, true, nil
}

// ListStreams returns all streams with their paired device and team (if any).
func (s *Store) ListStreams(ctx context.Context) ([]StreamWithDevice, error) {
	return s.listStreams(ctx,
		`SELECT s.id::text, s.name, s.path, s.publish_user, s.publish_pass, s.created_at, s.team_id::text, s.record_enabled, s.kind, s.comment,
		        d.id::text, d.name, d.created_at, d.last_seen_at,
		        t.name, t.color
		 FROM streams s
		 LEFT JOIN devices d ON d.stream_id = s.id
		 LEFT JOIN teams t ON t.id = s.team_id
		 ORDER BY s.created_at, s.id`)
}

// listStreams runs a stream listing query whose column list must match the
// scan below (stream columns incl. team_id and record_enabled, device
// columns, team name and color).
func (s *Store) listStreams(ctx context.Context, query string, args ...any) ([]StreamWithDevice, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list streams: %w", err)
	}
	defer rows.Close()

	out := []StreamWithDevice{}
	for rows.Next() {
		var (
			sw     StreamWithDevice
			devID  *string
			dName  *string
			dCr    *time.Time
			dSeen  *time.Time
			tName  *string
			tColor *string
		)
		if err := rows.Scan(&sw.ID, &sw.Name, &sw.Path, &sw.PublishUser, s.pass(&sw.PublishPass), &sw.CreatedAt, &sw.TeamID, &sw.RecordEnabled, &sw.Kind, &sw.Comment,
			&devID, &dName, &dCr, &dSeen, &tName, &tColor); err != nil {
			return nil, fmt.Errorf("scan stream: %w", err)
		}
		if devID != nil {
			sw.Device = &Device{ID: *devID, Name: *dName, CreatedAt: *dCr, LastSeenAt: dSeen}
		}
		if sw.TeamID != nil && tName != nil {
			sw.Team = &TeamRef{ID: *sw.TeamID, Name: *tName, Color: deref(tColor)}
		}
		out = append(out, sw)
	}
	return out, rows.Err()
}

// DeleteStream removes a stream; pins and devices cascade. Returns false if
// no stream with that id exists.
func (s *Store) DeleteStream(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM streams WHERE id = $1::uuid`, id)
	if err != nil {
		return false, fmt.Errorf("delete stream: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// GetStreamByID returns the stream with the given id, if any.
func (s *Store) GetStreamByID(ctx context.Context, id string) (Stream, bool, error) {
	var st Stream
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, name, path, publish_user, publish_pass, created_at, team_id::text, record_enabled, kind, comment
		 FROM streams WHERE id = $1::uuid`, id,
	).Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.TeamID, &st.RecordEnabled, &st.Kind, &st.Comment)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stream{}, false, nil
	}
	if err != nil {
		return Stream{}, false, fmt.Errorf("get stream by id: %w", err)
	}
	return st, true, nil
}

// SetStreamRecordEnabled toggles per-stream recording and, in the same
// transaction, logs the change in stream_record_changes when the value
// actually changes. Returns the updated stream with its team ref (if
// assigned) and found=false when the stream does not exist.
func (s *Store) SetStreamRecordEnabled(ctx context.Context, streamID string, enabled bool) (Stream, *TeamRef, bool, error) {
	return s.SetStreamRecordEnabledCapped(ctx, streamID, enabled, 0)
}

// SetStreamRecordEnabledCapped is SetStreamRecordEnabled that, with
// maxPerTeam > 0, refuses with ErrLimit to switch recording on for a stream
// of a team that already has maxPerTeam recording streams. The count runs
// under the team row's lock, taken after the stream row's, so concurrent
// switches cannot pass the cap together. Only a team deletion takes the two
// locks in the other order; Postgres then aborts one of the two with a
// deadlock error. Switching off, and streams without a team, are never
// capped.
func (s *Store) SetStreamRecordEnabledCapped(ctx context.Context, streamID string, enabled bool, maxPerTeam int) (Stream, *TeamRef, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Stream{}, nil, false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	// FOR NO KEY UPDATE, the lock the UPDATE below takes anyway: it does not
	// block inserts whose foreign key references the stream.
	var (
		was    bool
		teamID *string
	)
	err = tx.QueryRow(ctx,
		`SELECT record_enabled, team_id::text FROM streams WHERE id = $1::uuid FOR NO KEY UPDATE`, streamID,
	).Scan(&was, &teamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stream{}, nil, false, nil
	}
	if err != nil {
		return Stream{}, nil, false, fmt.Errorf("lock stream record_enabled: %w", err)
	}
	if enabled && !was && maxPerTeam > 0 && teamID != nil {
		n, _, err := lockedTeamCount(ctx, tx, *teamID, `SELECT count(*) FROM streams WHERE team_id = $1::uuid AND record_enabled`)
		if err != nil {
			return Stream{}, nil, false, fmt.Errorf("count team recording streams: %w", err)
		}
		if n >= maxPerTeam {
			return Stream{}, nil, false, ErrLimit
		}
	}

	var (
		st        Stream
		teamName  *string
		teamColor *string
	)
	err = tx.QueryRow(ctx,
		`UPDATE streams SET record_enabled = $2 WHERE id = $1::uuid
		 RETURNING id::text, name, path, publish_user, publish_pass, created_at, team_id::text, record_enabled, kind, comment,
		           (SELECT name FROM teams WHERE id = team_id),
		           (SELECT color FROM teams WHERE id = team_id)`,
		streamID, enabled,
	).Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.TeamID, &st.RecordEnabled, &st.Kind, &st.Comment, &teamName, &teamColor)
	if err != nil {
		return Stream{}, nil, false, fmt.Errorf("set stream record_enabled: %w", err)
	}
	if was != enabled {
		// clock_timestamp(), not now(): the time after the row lock, so the
		// log order matches the order in which concurrent toggles applied.
		if _, err := tx.Exec(ctx,
			`INSERT INTO stream_record_changes (stream_id, changed_at, enabled)
			 VALUES ($1::uuid, clock_timestamp(), $2)`, streamID, enabled,
		); err != nil {
			return Stream{}, nil, false, fmt.Errorf("log record_enabled change: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Stream{}, nil, false, fmt.Errorf("commit: %w", err)
	}
	var ref *TeamRef
	if st.TeamID != nil && teamName != nil {
		ref = &TeamRef{ID: *st.TeamID, Name: *teamName, Color: deref(teamColor)}
	}
	return st, ref, true, nil
}

// SetStreamComment updates the free-form comment of a stream. Returns the
// updated stream with its team ref (if assigned) and found=false when the
// stream does not exist.
func (s *Store) SetStreamComment(ctx context.Context, streamID, comment string) (Stream, *TeamRef, bool, error) {
	var (
		st        Stream
		teamName  *string
		teamColor *string
	)
	err := s.pool.QueryRow(ctx,
		`UPDATE streams SET comment = $2 WHERE id = $1::uuid
		 RETURNING id::text, name, path, publish_user, publish_pass, created_at, team_id::text, record_enabled, kind, comment,
		           (SELECT name FROM teams WHERE id = team_id),
		           (SELECT color FROM teams WHERE id = team_id)`,
		streamID, comment,
	).Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.TeamID, &st.RecordEnabled, &st.Kind, &st.Comment, &teamName, &teamColor)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stream{}, nil, false, nil
	}
	if err != nil {
		return Stream{}, nil, false, fmt.Errorf("set stream comment: %w", err)
	}
	var ref *TeamRef
	if st.TeamID != nil && teamName != nil {
		ref = &TeamRef{ID: *st.TeamID, Name: *teamName, Color: deref(teamColor)}
	}
	return st, ref, true, nil
}

// ListRecordingPaths returns the MediaMTX paths of all streams that have
// recording enabled (the reconciler's desired state).
func (s *Store) ListRecordingPaths(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT path FROM streams WHERE record_enabled ORDER BY path`)
	if err != nil {
		return nil, fmt.Errorf("list recording paths: %w", err)
	}
	defer rows.Close()

	out := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("scan recording path: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetStreamByPath returns the stream with the given path, if any.
func (s *Store) GetStreamByPath(ctx context.Context, path string) (Stream, bool, error) {
	var st Stream
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, name, path, publish_user, publish_pass, created_at, team_id::text, record_enabled, kind, comment
		 FROM streams WHERE path = $1`, path,
	).Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.TeamID, &st.RecordEnabled, &st.Kind, &st.Comment)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stream{}, false, nil
	}
	if err != nil {
		return Stream{}, false, fmt.Errorf("get stream by path: %w", err)
	}
	return st, true, nil
}

// GetRestreamKey returns the stream with the given id together with its
// restream read key (empty = restream disabled). The key is deliberately
// not a Stream field, so it never leaks through the stream list queries and
// no existing Scan has to change.
func (s *Store) GetRestreamKey(ctx context.Context, streamID string) (Stream, string, bool, error) {
	var (
		st  Stream
		key string
	)
	err := s.pool.QueryRow(ctx,
		`SELECT id::text, name, path, publish_user, publish_pass, created_at, team_id::text, record_enabled, kind, comment, restream_key
		 FROM streams WHERE id = $1::uuid`, streamID,
	).Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.TeamID, &st.RecordEnabled, &st.Kind, &st.Comment, s.key(&key))
	if errors.Is(err, pgx.ErrNoRows) {
		return Stream{}, "", false, nil
	}
	if err != nil {
		return Stream{}, "", false, fmt.Errorf("get restream key: %w", err)
	}
	return st, key, true, nil
}

// GetRestreamKeyByPath returns the restream read key of the stream at path
// (empty = disabled) for the MediaMTX auth hook and the public playback
// endpoint. found=false when no stream has that path.
func (s *Store) GetRestreamKeyByPath(ctx context.Context, path string) (string, bool, error) {
	var key string
	err := s.pool.QueryRow(ctx,
		`SELECT restream_key FROM streams WHERE path = $1`, path,
	).Scan(s.key(&key))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("get restream key by path: %w", err)
	}
	return key, true, nil
}

// SetRestreamKey stores the restream read key of a stream; an empty key
// disables restream. Returns the updated stream and found=false when the
// stream does not exist.
func (s *Store) SetRestreamKey(ctx context.Context, streamID, key string) (Stream, bool, error) {
	sealedKey, err := s.seal(auth.ColumnRestreamKey, key)
	if err != nil {
		return Stream{}, false, err
	}
	var st Stream
	err = s.pool.QueryRow(ctx,
		`UPDATE streams SET restream_key = $2 WHERE id = $1::uuid
		 RETURNING id::text, name, path, publish_user, publish_pass, created_at, team_id::text, record_enabled, kind, comment`,
		streamID, sealedKey,
	).Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.TeamID, &st.RecordEnabled, &st.Kind, &st.Comment)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stream{}, false, nil
	}
	if err != nil {
		return Stream{}, false, fmt.Errorf("set restream key: %w", err)
	}
	return st, true, nil
}
