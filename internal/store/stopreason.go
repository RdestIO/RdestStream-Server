package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// StopState is the stop-reason bookkeeping of a stream. Reason is one of the
// stored codes (device_stop, panel_stop, system_stop, usb_grabber_lost,
// device_error, unpaired) or nil; LastPublishAt is nil until the first
// authorized publish. Kept out of Stream so no existing Scan has to change.
type StopState struct {
	Reason        *string
	ReasonAt      *time.Time
	LastPublishAt *time.Time
}

// GetStopStates returns the stop state of the streams at the given paths,
// keyed by path. Paths with no stream are left out of the map.
func (s *Store) GetStopStates(ctx context.Context, paths []string) (map[string]StopState, error) {
	out := make(map[string]StopState, len(paths))
	if len(paths) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT path, stop_reason, stop_reason_at, last_publish_at
		 FROM streams WHERE path = ANY($1)`, paths)
	if err != nil {
		return nil, fmt.Errorf("get stop states: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			path string
			ss   StopState
		)
		if err := rows.Scan(&path, &ss.Reason, &ss.ReasonAt, &ss.LastPublishAt); err != nil {
			return nil, fmt.Errorf("scan stop state: %w", err)
		}
		out[path] = ss
	}
	return out, rows.Err()
}

// MarkPublished stamps last_publish_at = now() on the stream at path and
// clears its stop reason. An unknown path is a no-op.
func (s *Store) MarkPublished(ctx context.Context, path string) error {
	if _, err := s.pool.Exec(ctx,
		`UPDATE streams SET last_publish_at = now(), stop_reason = NULL, stop_reason_at = NULL
		 WHERE path = $1`, path,
	); err != nil {
		return fmt.Errorf("mark published: %w", err)
	}
	return nil
}

// stopReportMargin is how long after the stream's last publish a stop must
// lie to be stored. A quick stop → start sends the report of the old session
// while the new one publishes; the report's transit delay pushes its
// stopped_at (now − elapsed_ms on arrival) past the new publish, so a stop
// this close to the publish is taken for the earlier session.
const stopReportMargin = "2 seconds"

// RecordDeviceStop handles a stop report from the device identified by
// tokenHash: it touches the device's last_seen_at and stores reason with
// stop_reason_at = stoppedAt on the paired stream, unless stoppedAt is less
// than stopReportMargin after the stream's last publish (a late report about
// an earlier session). It returns the paired stream's path and team; found
// reflects only the device lookup, so a skipped report still returns true
// and the ref. A reason outside the CHECK list fails with an error.
func (s *Store) RecordDeviceStop(ctx context.Context, tokenHash, reason string, stoppedAt time.Time) (DeviceRef, bool, error) {
	var ref DeviceRef
	err := s.pool.QueryRow(ctx,
		`WITH d AS (
		     UPDATE devices SET last_seen_at = now()
		     WHERE token_hash = $1
		     RETURNING stream_id
		 ), u AS (
		     UPDATE streams s SET stop_reason = $2, stop_reason_at = $3
		     FROM d
		     WHERE s.id = d.stream_id
		       AND (s.last_publish_at IS NULL
		            OR s.last_publish_at <= $3::timestamptz - $4::interval)
		 )
		 SELECT s.path, s.team_id::text FROM d JOIN streams s ON s.id = d.stream_id`,
		tokenHash, reason, stoppedAt, stopReportMargin,
	).Scan(&ref.StreamPath, &ref.TeamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeviceRef{}, false, nil
	}
	if err != nil {
		return DeviceRef{}, false, fmt.Errorf("record device stop: %w", err)
	}
	return ref, true, nil
}

// SetStopReason stores reason with stop_reason_at = now() on the stream.
// An unknown stream id is a no-op; a reason outside the CHECK list fails
// with an error.
func (s *Store) SetStopReason(ctx context.Context, streamID, reason string) error {
	if _, err := s.pool.Exec(ctx,
		`UPDATE streams SET stop_reason = $2, stop_reason_at = now() WHERE id = $1::uuid`,
		streamID, reason,
	); err != nil {
		return fmt.Errorf("set stop reason: %w", err)
	}
	return nil
}

// ClearStopReasonIf clears the stream's stop reason and its time when the
// stored reason is reason; any other reason, an empty one or an unknown
// stream id is a no-op.
func (s *Store) ClearStopReasonIf(ctx context.Context, streamID, reason string) error {
	if _, err := s.pool.Exec(ctx,
		`UPDATE streams SET stop_reason = NULL, stop_reason_at = NULL
		 WHERE id = $1::uuid AND stop_reason = $2`,
		streamID, reason,
	); err != nil {
		return fmt.Errorf("clear stop reason: %w", err)
	}
	return nil
}
