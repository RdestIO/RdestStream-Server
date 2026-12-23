package store

import (
	"context"
	"fmt"
	"time"
)

// RecordingLabel is an admin-set display name of a recording, stored under
// the exact start of each of its files. Recordings themselves live
// in MediaMTX; labels are app-side only, so a label whose segment was
// deleted (30-day retention) simply stops matching anything.
type RecordingLabel struct {
	StartTS time.Time
	Name    string
}

// SetRecordingLabels upserts the label of a recording under each of starts
// (the starts of its pieces), in one statement. Returns ErrStreamNotFound
// when the stream does not exist.
func (s *Store) SetRecordingLabels(ctx context.Context, streamID string, starts []time.Time, name string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO recording_labels (stream_id, start_ts, name)
		 SELECT DISTINCT $1::uuid, start_ts, $3 FROM unnest($2::timestamptz[]) AS start_ts
		 ON CONFLICT (stream_id, start_ts) DO UPDATE SET name = EXCLUDED.name`,
		streamID, starts, name)
	if err != nil {
		if isForeignKeyViolation(err) {
			return ErrStreamNotFound
		}
		return fmt.Errorf("set recording labels: %w", err)
	}
	return nil
}

// DeleteRecordingLabels removes the labels under starts (the recording falls
// back to its default display). Idempotent.
func (s *Store) DeleteRecordingLabels(ctx context.Context, streamID string, starts []time.Time) error {
	_, err := s.pool.Exec(ctx,
		`DELETE FROM recording_labels WHERE stream_id = $1::uuid AND start_ts = ANY($2::timestamptz[])`,
		streamID, starts)
	if err != nil {
		return fmt.Errorf("delete recording labels: %w", err)
	}
	return nil
}

// ListRecordingLabels returns all labels of a stream.
func (s *Store) ListRecordingLabels(ctx context.Context, streamID string) ([]RecordingLabel, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT start_ts, name FROM recording_labels WHERE stream_id = $1::uuid`, streamID)
	if err != nil {
		return nil, fmt.Errorf("list recording labels: %w", err)
	}
	defer rows.Close()

	out := []RecordingLabel{}
	for rows.Next() {
		var l RecordingLabel
		if err := rows.Scan(&l.StartTS, &l.Name); err != nil {
			return nil, fmt.Errorf("scan recording label: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// PruneRecordingLabels deletes labels (of all streams) whose segment start
// is before the cutoff — their recordings are gone anyway (MediaMTX
// retention). Cheap; called opportunistically from the list endpoint.
func (s *Store) PruneRecordingLabels(ctx context.Context, before time.Time) error {
	_, err := s.pool.Exec(ctx,
		`DELETE FROM recording_labels WHERE start_ts < $1`, before)
	if err != nil {
		return fmt.Errorf("prune recording labels: %w", err)
	}
	return nil
}
