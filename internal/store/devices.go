package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// TouchDeviceByTokenHash looks up a device by its token hash, updates its
// last_seen_at and returns the stream it is paired to (team included).
// Returns found=false when the token is unknown (revoked or never issued).
func (s *Store) TouchDeviceByTokenHash(ctx context.Context, tokenHash string) (Stream, bool, error) {
	var st Stream
	err := s.pool.QueryRow(ctx,
		`UPDATE devices d SET last_seen_at = now()
		 FROM streams s
		 WHERE d.token_hash = $1 AND s.id = d.stream_id
		 RETURNING s.id::text, s.name, s.path, s.publish_user, s.publish_pass, s.created_at, s.record_enabled, s.kind, s.comment, s.team_id::text`,
		tokenHash,
	).Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.RecordEnabled, &st.Kind, &st.Comment, &st.TeamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Stream{}, false, nil
	}
	if err != nil {
		return Stream{}, false, fmt.Errorf("touch device: %w", err)
	}
	return st, true, nil
}

// TouchDeviceAuth looks up a device by its token hash, updates its
// last_seen_at and returns the device identity together with its stream (team
// included). found=false when the token is unknown (revoked or never issued).
// Shared by the device endpoints that act on the paired stream.
func (s *Store) TouchDeviceAuth(ctx context.Context, tokenHash string) (DeviceAuth, bool, error) {
	var a DeviceAuth
	st := &a.Stream
	err := s.pool.QueryRow(ctx,
		`UPDATE devices d SET last_seen_at = now()
		 FROM streams s
		 WHERE d.token_hash = $1 AND s.id = d.stream_id
		 RETURNING d.id::text, d.name, s.id::text, s.name, s.path, s.publish_user, s.publish_pass, s.created_at, s.record_enabled, s.kind, s.comment, s.team_id::text`,
		tokenHash,
	).Scan(&a.DeviceID, &a.DeviceName, &st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.RecordEnabled, &st.Kind, &st.Comment, &st.TeamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeviceAuth{}, false, nil
	}
	if err != nil {
		return DeviceAuth{}, false, fmt.Errorf("touch device auth: %w", err)
	}
	return a, true, nil
}

// TouchDeviceState updates last_seen_at for the device identified by tokenHash
// and returns its pending stop-request marker (nil when none), the stream's
// record_enabled flag, path and team. found=false when the token is unknown
// (revoked or never issued). Used by the phone's periodic GET
// /devices/me/state poll while streaming.
func (s *Store) TouchDeviceState(ctx context.Context, tokenHash string) (DeviceState, bool, error) {
	var ds DeviceState
	err := s.pool.QueryRow(ctx,
		`UPDATE devices d SET last_seen_at = now()
		 FROM streams s
		 WHERE d.token_hash = $1 AND s.id = d.stream_id
		 RETURNING d.stop_requested_at, s.record_enabled, s.path, s.team_id::text`,
		tokenHash,
	).Scan(&ds.StopRequestedAt, &ds.RecordEnabled, &ds.StreamPath, &ds.TeamID)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeviceState{}, false, nil
	}
	if err != nil {
		return DeviceState{}, false, fmt.Errorf("touch device state: %w", err)
	}
	return ds, true, nil
}

// SetDeviceStopRequested marks the device paired to streamID to stop streaming,
// by stamping stop_requested_at = now(). Returns found=false when the stream has
// no paired device (e.g. an external-kind stream, or nobody paired yet).
func (s *Store) SetDeviceStopRequested(ctx context.Context, streamID string) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE devices SET stop_requested_at = now() WHERE stream_id = $1::uuid`,
		streamID,
	)
	if err != nil {
		return false, fmt.Errorf("set device stop requested: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteDevice revokes a device. Returns false if no device with that id exists.
func (s *Store) DeleteDevice(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM devices WHERE id = $1::uuid`, id)
	if err != nil {
		return false, fmt.Errorf("delete device: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// UnpairDevice revokes a device AND rotates its stream's publish password in one
// transaction, so the unpaired phone can no longer publish or resume streaming
// with its cached credentials. The same transaction sets the stream's stop
// reason to 'unpaired'. Returns the stream path (for the caller to kick the
// live MediaMTX session) and found=false when the device does not exist.
func (s *Store) UnpairDevice(ctx context.Context, deviceID, newPublishPass string) (string, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	sealedPass, err := s.seal(auth.ColumnPublishPass, newPublishPass)
	if err != nil {
		return "", false, err
	}
	var streamID, path string
	err = tx.QueryRow(ctx,
		`SELECT s.id::text, s.path
		 FROM devices d JOIN streams s ON s.id = d.stream_id
		 WHERE d.id = $1::uuid
		 FOR UPDATE OF s`, deviceID,
	).Scan(&streamID, &path)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("lookup device stream: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM devices WHERE id = $1::uuid`, deviceID); err != nil {
		return "", false, fmt.Errorf("delete device: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE streams SET publish_pass = $2, stop_reason = 'unpaired', stop_reason_at = now()
		 WHERE id = $1::uuid`, streamID, sealedPass,
	); err != nil {
		return "", false, fmt.Errorf("rotate publish pass: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, fmt.Errorf("commit: %w", err)
	}
	return path, true, nil
}

// UnpairStreamDevice is UnpairDevice addressed by stream and scoped to a
// team: it revokes the device paired to streamID and rotates the stream's
// publish password, in one transaction, only while the stream belongs to
// teamID. Returns the stream path and the removed device's id;
// found=false when the stream is not in the team or has no paired device.
func (s *Store) UnpairStreamDevice(ctx context.Context, streamID, teamID, newPublishPass string) (path, deviceID string, found bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", "", false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	sealedPass, err := s.seal(auth.ColumnPublishPass, newPublishPass)
	if err != nil {
		return "", "", false, err
	}
	err = tx.QueryRow(ctx,
		`SELECT s.path, d.id::text
		 FROM streams s JOIN devices d ON d.stream_id = s.id
		 WHERE s.id = $1::uuid AND s.team_id = $2::uuid
		 FOR UPDATE OF s`, streamID, teamID,
	).Scan(&path, &deviceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("lookup stream device: %w", err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM devices WHERE stream_id = $1::uuid`, streamID); err != nil {
		return "", "", false, fmt.Errorf("delete device: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE streams SET publish_pass = $2, stop_reason = 'unpaired', stop_reason_at = now()
		 WHERE id = $1::uuid`, streamID, sealedPass,
	); err != nil {
		return "", "", false, fmt.Errorf("rotate publish pass: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", "", false, fmt.Errorf("commit: %w", err)
	}
	return path, deviceID, true, nil
}
