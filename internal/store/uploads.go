package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Upload statuses (uploaded_recordings.status).
const (
	UploadStatusUploading = "uploading"
	UploadStatusComplete  = "complete"
)

// Upload is a row of uploaded_recordings: a recording sent by the Android app.
type Upload struct {
	ID, StreamID         string
	DeviceID             *string // nil once the device row is gone (re-paired / unpaired)
	DeviceName           string
	ClientID, Filename   string
	Name                 *string // panel-side display name; nil = none
	SizeBytes            int64
	ReceivedBytes        int64
	SHA256               *string
	StartTS              time.Time
	DurationMs           int64
	Status               string
	CreatedAt, UpdatedAt time.Time
	CompletedAt          *time.Time
}

// NewUpload is the input of CreateUpload. DeviceID may be empty (stored as NULL).
type NewUpload struct {
	StreamID, DeviceID, DeviceName, ClientID, Filename string
	SizeBytes                                          int64
	StartTS                                            time.Time
	DurationMs                                         int64
}

// UploadRef identifies an upload row, e.g. one that was deleted and whose
// file on disk the caller must remove.
type UploadRef struct {
	ID, StreamID string
}

const uploadColumns = `id::text, stream_id::text, device_id::text, device_name, client_id, filename, name,
	size_bytes, received_bytes, sha256, start_ts, duration_ms, status, created_at, updated_at, completed_at`

func scanUpload(row pgx.Row) (Upload, error) {
	var u Upload
	err := row.Scan(&u.ID, &u.StreamID, &u.DeviceID, &u.DeviceName, &u.ClientID, &u.Filename, &u.Name,
		&u.SizeBytes, &u.ReceivedBytes, &u.SHA256, &u.StartTS, &u.DurationMs, &u.Status,
		&u.CreatedAt, &u.UpdatedAt, &u.CompletedAt)
	return u, err
}

// CreateUpload registers an upload, idempotently per (stream, client_id), in
// one transaction serialized per stream. An existing row for the same
// client_id is returned unchanged (created=false) when it is complete or has
// the same size; an unfinished row of another size is replaced. When the
// stream would exceed maxUnfinished unfinished uploads, the longest idle ones
// are deleted. Every deleted row is returned in evicted so the caller can
// remove its file. A missing stream yields ErrStreamNotFound.
func (s *Store) CreateUpload(ctx context.Context, in NewUpload, maxUnfinished int) (u Upload, created bool, evicted []UploadRef, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Upload{}, false, nil, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	var one int
	err = tx.QueryRow(ctx, `SELECT 1 FROM streams WHERE id = $1::uuid FOR UPDATE`, in.StreamID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return Upload{}, false, nil, ErrStreamNotFound
	}
	if err != nil {
		return Upload{}, false, nil, fmt.Errorf("lock stream: %w", err)
	}

	existing, err := scanUpload(tx.QueryRow(ctx,
		`SELECT `+uploadColumns+` FROM uploaded_recordings WHERE stream_id = $1::uuid AND client_id = $2`,
		in.StreamID, in.ClientID))
	switch {
	case err == nil:
		if existing.Status == UploadStatusComplete || existing.SizeBytes == in.SizeBytes {
			if err := tx.Commit(ctx); err != nil {
				return Upload{}, false, nil, fmt.Errorf("commit: %w", err)
			}
			return existing, false, nil, nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM uploaded_recordings WHERE id = $1::uuid`, existing.ID); err != nil {
			return Upload{}, false, nil, fmt.Errorf("delete replaced upload: %w", err)
		}
		evicted = append(evicted, UploadRef{ID: existing.ID, StreamID: existing.StreamID})
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return Upload{}, false, nil, fmt.Errorf("select upload: %w", err)
	}

	rows, err := tx.Query(ctx,
		`SELECT id::text, stream_id::text FROM uploaded_recordings
		 WHERE stream_id = $1::uuid AND status = 'uploading'
		 ORDER BY updated_at ASC, id`, in.StreamID)
	if err != nil {
		return Upload{}, false, nil, fmt.Errorf("select unfinished: %w", err)
	}
	var unfinished []UploadRef
	for rows.Next() {
		var r UploadRef
		if err := rows.Scan(&r.ID, &r.StreamID); err != nil {
			rows.Close()
			return Upload{}, false, nil, fmt.Errorf("scan unfinished: %w", err)
		}
		unfinished = append(unfinished, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return Upload{}, false, nil, fmt.Errorf("select unfinished: %w", err)
	}
	for len(unfinished) >= maxUnfinished && len(unfinished) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM uploaded_recordings WHERE id = $1::uuid`, unfinished[0].ID); err != nil {
			return Upload{}, false, nil, fmt.Errorf("evict upload: %w", err)
		}
		evicted = append(evicted, unfinished[0])
		unfinished = unfinished[1:]
	}

	u, err = scanUpload(tx.QueryRow(ctx,
		`INSERT INTO uploaded_recordings (stream_id, device_id, device_name, client_id, filename, size_bytes, start_ts, duration_ms)
		 VALUES ($1::uuid, NULLIF($2, '')::uuid, $3, $4, $5, $6, $7, $8)
		 RETURNING `+uploadColumns,
		in.StreamID, in.DeviceID, in.DeviceName, in.ClientID, in.Filename, in.SizeBytes, in.StartTS, in.DurationMs))
	if err != nil {
		return Upload{}, false, nil, fmt.Errorf("insert upload: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Upload{}, false, nil, fmt.Errorf("commit: %w", err)
	}
	return u, true, evicted, nil
}

// GetUpload returns the upload with the given id, only within streamID.
func (s *Store) GetUpload(ctx context.Context, streamID, id string) (Upload, bool, error) {
	u, err := scanUpload(s.pool.QueryRow(ctx,
		`SELECT `+uploadColumns+` FROM uploaded_recordings WHERE stream_id = $1::uuid AND id = $2::uuid`,
		streamID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Upload{}, false, nil
	}
	if err != nil {
		return Upload{}, false, fmt.Errorf("get upload: %w", err)
	}
	return u, true, nil
}

// SetUploadReceived records the confirmed byte count of an unfinished upload.
// false when there is no such unfinished row.
func (s *Store) SetUploadReceived(ctx context.Context, id string, received int64) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE uploaded_recordings SET received_bytes = $2, updated_at = now()
		 WHERE id = $1::uuid AND status = 'uploading'`, id, received)
	if err != nil {
		return false, fmt.Errorf("set upload received: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// CompleteUpload marks an unfinished upload complete with its checksum and the
// duration read from the file. false when there is no such unfinished row.
func (s *Store) CompleteUpload(ctx context.Context, id, sha256 string, durationMs int64) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE uploaded_recordings
		 SET status = 'complete', sha256 = $2, duration_ms = $3, completed_at = now(), updated_at = now()
		 WHERE id = $1::uuid AND status = 'uploading'`, id, sha256, durationMs)
	if err != nil {
		return false, fmt.Errorf("complete upload: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteUpload removes an upload of any status, only within streamID.
func (s *Store) DeleteUpload(ctx context.Context, streamID, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`DELETE FROM uploaded_recordings WHERE stream_id = $1::uuid AND id = $2::uuid`, streamID, id)
	if err != nil {
		return false, fmt.Errorf("delete upload: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// ListStreamUploads returns the stream's complete uploads, newest start first.
func (s *Store) ListStreamUploads(ctx context.Context, streamID string) ([]Upload, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+uploadColumns+` FROM uploaded_recordings
		 WHERE stream_id = $1::uuid AND status = 'complete'
		 ORDER BY start_ts DESC, id`, streamID)
	if err != nil {
		return nil, fmt.Errorf("list uploads: %w", err)
	}
	defer rows.Close()
	var out []Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, fmt.Errorf("scan upload: %w", err)
		}
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list uploads: %w", err)
	}
	return out, nil
}

// SetUploadName sets the display name of an upload; an empty name clears it.
// false when the upload does not exist in streamID.
func (s *Store) SetUploadName(ctx context.Context, streamID, id, name string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE uploaded_recordings SET name = NULLIF($3, '') WHERE stream_id = $1::uuid AND id = $2::uuid`,
		streamID, id, name)
	if err != nil {
		return false, fmt.Errorf("set upload name: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteExpiredUploads deletes complete uploads completed before completedBefore
// and unfinished ones idle since before idleBefore, returning the deleted rows.
func (s *Store) DeleteExpiredUploads(ctx context.Context, completedBefore, idleBefore time.Time) ([]UploadRef, error) {
	rows, err := s.pool.Query(ctx,
		`DELETE FROM uploaded_recordings
		 WHERE (status = 'complete' AND completed_at < $1) OR (status = 'uploading' AND updated_at < $2)
		 RETURNING id::text, stream_id::text`, completedBefore, idleBefore)
	if err != nil {
		return nil, fmt.Errorf("delete expired uploads: %w", err)
	}
	defer rows.Close()
	var out []UploadRef
	for rows.Next() {
		var r UploadRef
		if err := rows.Scan(&r.ID, &r.StreamID); err != nil {
			return nil, fmt.Errorf("scan expired upload: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("delete expired uploads: %w", err)
	}
	return out, nil
}

// ExistingUploadIDs returns the subset of ids that have a row.
func (s *Store) ExistingUploadIDs(ctx context.Context, ids []string) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id::text FROM uploaded_recordings WHERE id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("existing upload ids: %w", err)
	}
	defer rows.Close()
	out := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan upload id: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("existing upload ids: %w", err)
	}
	return out, nil
}

// UploadsTotalBytes is the sum of received_bytes over all uploads.
func (s *Store) UploadsTotalBytes(ctx context.Context) (int64, error) {
	var n int64
	if err := s.pool.QueryRow(ctx,
		`SELECT COALESCE(sum(received_bytes), 0)::bigint FROM uploaded_recordings`).Scan(&n); err != nil {
		return 0, fmt.Errorf("uploads total bytes: %w", err)
	}
	return n, nil
}
