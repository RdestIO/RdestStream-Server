package store

import (
	"context"
	"fmt"
	"time"
)

// RecordChange is one real change of a stream's record_enabled, logged by
// SetStreamRecordEnabled.
type RecordChange struct {
	At      time.Time
	Enabled bool
}

// ListRecordChanges returns the record_enabled changes of a stream at or
// after since, oldest first.
func (s *Store) ListRecordChanges(ctx context.Context, streamID string, since time.Time) ([]RecordChange, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT changed_at, enabled FROM stream_record_changes
		 WHERE stream_id = $1::uuid AND changed_at >= $2
		 ORDER BY changed_at`, streamID, since)
	if err != nil {
		return nil, fmt.Errorf("list record changes: %w", err)
	}
	defer rows.Close()

	out := []RecordChange{}
	for rows.Next() {
		var c RecordChange
		if err := rows.Scan(&c.At, &c.Enabled); err != nil {
			return nil, fmt.Errorf("scan record change: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PruneRecordChanges deletes the record_enabled changes (of all streams)
// logged before the cutoff.
func (s *Store) PruneRecordChanges(ctx context.Context, before time.Time) error {
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM stream_record_changes WHERE changed_at < $1`, before); err != nil {
		return fmt.Errorf("prune record changes: %w", err)
	}
	return nil
}
