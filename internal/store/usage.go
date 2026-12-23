package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

// nullIfEmpty writes an empty optional statistics field as NULL.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// nullIfZero writes a zero optional statistics number as NULL.
func nullIfZero(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

// nullIfZeroTime writes a zero optional time as NULL.
func nullIfZeroTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// UpsertAppActivity records the activity of a.Info.InstallID on a.Day at time
// at. The day's existing row takes the new descriptive fields (empty ones
// become NULL) and the later of the two last_at values; paired stays true
// once set, team_id changes only with a paired write, first_at keeps the
// first write.
func (s *Store) UpsertAppActivity(ctx context.Context, a usage.Activity, at time.Time) error {
	in := a.Info
	_, err := s.pool.Exec(ctx,
		`INSERT INTO app_activity_daily (day, install_id, app_version, app_version_code, android_sdk,
		                                 android_release, device_model, paired, team_id, first_at, last_at)
		 VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, $8, $9::uuid, $10, $10)
		 ON CONFLICT (day, install_id) DO UPDATE SET
		     app_version = EXCLUDED.app_version,
		     app_version_code = EXCLUDED.app_version_code,
		     android_sdk = EXCLUDED.android_sdk,
		     android_release = EXCLUDED.android_release,
		     device_model = EXCLUDED.device_model,
		     paired = app_activity_daily.paired OR EXCLUDED.paired,
		     team_id = CASE WHEN EXCLUDED.paired THEN EXCLUDED.team_id ELSE app_activity_daily.team_id END,
		     last_at = GREATEST(app_activity_daily.last_at, EXCLUDED.last_at)`,
		a.Day, in.InstallID, nullIfEmpty(in.AppVersion), nullIfZero(in.AppVersionCode), nullIfZero(in.AndroidSDK),
		nullIfEmpty(in.AndroidRelease), nullIfEmpty(in.DeviceModel), a.Paired, nullIfEmpty(a.TeamID), at,
	)
	if err != nil {
		return fmt.Errorf("upsert app activity: %w", err)
	}
	return nil
}

// UnpairedActivityInstalls returns the install ids of day's activity rows
// that are not paired, ascending.
func (s *Store) UnpairedActivityInstalls(ctx context.Context, day time.Time) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT install_id::text FROM app_activity_daily
		 WHERE day = $1 AND NOT paired
		 ORDER BY install_id`, day)
	if err != nil {
		return nil, fmt.Errorf("list unpaired activity: %w", err)
	}
	defer rows.Close()

	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan unpaired activity: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SetDeviceAppInfo stores the app fields on the device row of tokenHash,
// empty ones as NULL. The row is written only when a value differs; an
// unknown token is not an error.
func (s *Store) SetDeviceAppInfo(ctx context.Context, tokenHash string, info usage.AppInfo) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE devices
		 SET (install_id, app_version, app_version_code, android_sdk, android_release, device_model)
		     = ($2::uuid, $3::text, $4::int, $5::int, $6::text, $7::text)
		 WHERE token_hash = $1
		   AND (install_id, app_version, app_version_code, android_sdk, android_release, device_model)
		       IS DISTINCT FROM ($2::uuid, $3::text, $4::int, $5::int, $6::text, $7::text)`,
		tokenHash, nullIfEmpty(info.InstallID), nullIfEmpty(info.AppVersion), nullIfZero(info.AppVersionCode),
		nullIfZero(info.AndroidSDK), nullIfEmpty(info.AndroidRelease), nullIfEmpty(info.DeviceModel),
	)
	if err != nil {
		return fmt.Errorf("set device app info: %w", err)
	}
	return nil
}

// AddAppDownload counts one started download of the APK version on day.
func (s *Store) AddAppDownload(ctx context.Context, day time.Time, version string, versionCode int, client string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO app_downloads_daily (day, app_version, app_version_code, client, count)
		 VALUES ($1, $2, $3, $4, 1)
		 ON CONFLICT (day, app_version, app_version_code, client)
		 DO UPDATE SET count = app_downloads_daily.count + 1`,
		day, version, versionCode, client,
	)
	if err != nil {
		return fmt.Errorf("add app download: %w", err)
	}
	return nil
}

// ListAppActivity returns the activity rows of fromDay and later days, by day
// and installation; NULL columns read as zero values.
func (s *Store) ListAppActivity(ctx context.Context, fromDay time.Time) ([]usage.ActivityRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT day, install_id::text, COALESCE(app_version, ''), COALESCE(app_version_code, 0),
		        COALESCE(android_sdk, 0), COALESCE(android_release, ''), COALESCE(device_model, ''),
		        paired, COALESCE(team_id::text, '')
		 FROM app_activity_daily
		 WHERE day >= $1
		 ORDER BY day, install_id`, fromDay)
	if err != nil {
		return nil, fmt.Errorf("list app activity: %w", err)
	}
	defer rows.Close()

	out := []usage.ActivityRow{}
	for rows.Next() {
		var r usage.ActivityRow
		if err := rows.Scan(&r.Day, &r.InstallID, &r.AppVersion, &r.AppVersionCode,
			&r.AndroidSDK, &r.AndroidRelease, &r.DeviceModel, &r.Paired, &r.TeamID); err != nil {
			return nil, fmt.Errorf("scan app activity: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListAppDownloads returns the download counts of fromDay and later days, by
// day, version and client.
func (s *Store) ListAppDownloads(ctx context.Context, fromDay time.Time) ([]usage.DownloadRow, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT day, app_version, app_version_code, client, count
		 FROM app_downloads_daily
		 WHERE day >= $1
		 ORDER BY day, app_version, app_version_code, client`, fromDay)
	if err != nil {
		return nil, fmt.Errorf("list app downloads: %w", err)
	}
	defer rows.Close()

	out := []usage.DownloadRow{}
	for rows.Next() {
		var r usage.DownloadRow
		if err := rows.Scan(&r.Day, &r.AppVersion, &r.AppVersionCode, &r.Client, &r.Count); err != nil {
			return nil, fmt.Errorf("scan app download: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LookupSessionStream returns the stream at path with its team, kind and the
// app fields of the device paired with it, the newest pairing when there are
// several (empty without a device or without reported fields). found=false
// when no stream has that path.
func (s *Store) LookupSessionStream(ctx context.Context, path string) (usage.SessionStream, bool, error) {
	var ss usage.SessionStream
	err := s.pool.QueryRow(ctx,
		`SELECT s.id::text, COALESCE(s.team_id::text, ''), s.kind,
		        COALESCE(d.install_id::text, ''), COALESCE(d.app_version, ''), COALESCE(d.app_version_code, 0)
		 FROM streams s
		 LEFT JOIN devices d ON d.stream_id = s.id
		 WHERE s.path = $1
		 ORDER BY d.created_at DESC
		 LIMIT 1`, path,
	).Scan(&ss.StreamID, &ss.TeamID, &ss.Kind, &ss.InstallID, &ss.AppVersion, &ss.AppVersionCode)
	if errors.Is(err, pgx.ErrNoRows) {
		return usage.SessionStream{}, false, nil
	}
	if err != nil {
		return usage.SessionStream{}, false, fmt.Errorf("lookup session stream: %w", err)
	}
	return ss, true, nil
}

// SaveSession inserts the session row or updates an existing one (by id).
// Empty strings, zero numbers and a zero EndedAt are written as NULL. A new
// row whose stream no longer exists gets a NULL stream_id. An update writes
// only last_alive_at, ended_at, end_reason, source and local_recording. A
// second open session of a stream is rejected by the database.
func (s *Store) SaveSession(ctx context.Context, ss usage.Session) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO stream_sessions (id, stream_id, team_id, stream_kind, protocol, started_at, last_alive_at,
		                             ended_at, end_reason, install_id, app_version, app_version_code, source, local_recording)
		 VALUES ($1::uuid, (SELECT id FROM streams WHERE id = $2::uuid), $3::uuid, $4, $5, $6, $7,
		         $8, $9, $10::uuid, $11, $12, $13, $14)
		 ON CONFLICT (id) DO UPDATE SET
		     last_alive_at = EXCLUDED.last_alive_at,
		     ended_at = EXCLUDED.ended_at,
		     end_reason = EXCLUDED.end_reason,
		     source = EXCLUDED.source,
		     local_recording = EXCLUDED.local_recording`,
		ss.ID, nullIfEmpty(ss.StreamID), nullIfEmpty(ss.TeamID), ss.Kind, ss.Protocol, ss.StartedAt, ss.LastAliveAt,
		nullIfZeroTime(ss.EndedAt), nullIfEmpty(ss.EndReason), nullIfEmpty(ss.InstallID), nullIfEmpty(ss.AppVersion),
		nullIfZero(ss.AppVersionCode), nullIfEmpty(ss.Source), ss.LocalRecording,
	)
	if err != nil {
		return fmt.Errorf("save session: %w", err)
	}
	return nil
}

// PrepareOpenSessions closes, in one transaction, the open sessions last alive
// before staleBefore (no_signal) and then the open sessions whose stream is
// gone (stream_deleted), both ended at last_alive_at. It returns the sessions
// still open, by start, with their stream's path.
func (s *Store) PrepareOpenSessions(ctx context.Context, staleBefore time.Time) ([]usage.Session, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin prepare sessions: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	if _, err := tx.Exec(ctx,
		`UPDATE stream_sessions SET ended_at = last_alive_at, end_reason = 'no_signal'
		 WHERE ended_at IS NULL AND last_alive_at < $1`, staleBefore,
	); err != nil {
		return nil, fmt.Errorf("close stale sessions: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`UPDATE stream_sessions SET ended_at = last_alive_at, end_reason = 'stream_deleted'
		 WHERE ended_at IS NULL AND stream_id IS NULL`,
	); err != nil {
		return nil, fmt.Errorf("close sessions of deleted streams: %w", err)
	}
	rows, err := tx.Query(ctx,
		`SELECT `+sessionColumns+`, s.path
		 FROM stream_sessions ss
		 JOIN streams s ON s.id = ss.stream_id
		 WHERE ss.ended_at IS NULL
		 ORDER BY ss.started_at, ss.id`)
	if err != nil {
		return nil, fmt.Errorf("list open sessions: %w", err)
	}
	out, err := collectSessions(rows, true)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit prepare sessions: %w", err)
	}
	return out, nil
}

// LateStopReport sets end_reason to reason on the last session (by start) of
// the stream at path when that session ended as no_signal and started at or
// before stoppedAt. It reports whether a row changed.
func (s *Store) LateStopReport(ctx context.Context, path, reason string, stoppedAt time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE stream_sessions SET end_reason = $2
		 WHERE id = (SELECT ss.id FROM stream_sessions ss
		             JOIN streams s ON s.id = ss.stream_id
		             WHERE s.path = $1
		             ORDER BY ss.started_at DESC
		             LIMIT 1)
		   AND end_reason = 'no_signal' AND started_at <= $3`,
		path, reason, stoppedAt,
	)
	if err != nil {
		return false, fmt.Errorf("late stop report: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// ListSessionsSince returns the sessions started at or after from, by start;
// NULL columns read as zero values and Path is empty.
func (s *Store) ListSessionsSince(ctx context.Context, from time.Time) ([]usage.Session, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT `+sessionColumns+`
		 FROM stream_sessions ss
		 WHERE ss.started_at >= $1
		 ORDER BY ss.started_at, ss.id`, from)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	return collectSessions(rows, false)
}

// UsageFirstData returns the first day of the activity and download tables
// and the earliest session start; nil for an empty table.
func (s *Store) UsageFirstData(ctx context.Context) (usage.FirstData, error) {
	var f usage.FirstData
	err := s.pool.QueryRow(ctx,
		`SELECT (SELECT min(day) FROM app_activity_daily),
		        (SELECT min(day) FROM app_downloads_daily),
		        (SELECT min(started_at) FROM stream_sessions)`,
	).Scan(&f.ActivityDay, &f.DownloadDay, &f.SessionStart)
	if err != nil {
		return usage.FirstData{}, fmt.Errorf("usage first data: %w", err)
	}
	return f, nil
}

// sessionColumns are the stream_sessions columns (alias ss) in the order
// collectSessions scans them; NULL reads as "" or 0, ended_at as the zero
// time and local_recording as nil.
const sessionColumns = `ss.id::text, COALESCE(ss.stream_id::text, ''), COALESCE(ss.team_id::text, ''),
	ss.stream_kind, ss.protocol, ss.started_at, ss.last_alive_at, ss.ended_at, COALESCE(ss.end_reason, ''),
	COALESCE(ss.install_id::text, ''), COALESCE(ss.app_version, ''), COALESCE(ss.app_version_code, 0),
	COALESCE(ss.source, ''), ss.local_recording`

// collectSessions reads rows of sessionColumns, followed by the stream path
// when withPath, and closes rows.
func collectSessions(rows pgx.Rows, withPath bool) ([]usage.Session, error) {
	defer rows.Close()
	out := []usage.Session{}
	for rows.Next() {
		var (
			ss      usage.Session
			endedAt *time.Time
		)
		dest := []any{&ss.ID, &ss.StreamID, &ss.TeamID, &ss.Kind, &ss.Protocol, &ss.StartedAt, &ss.LastAliveAt,
			&endedAt, &ss.EndReason, &ss.InstallID, &ss.AppVersion, &ss.AppVersionCode, &ss.Source, &ss.LocalRecording}
		if withPath {
			dest = append(dest, &ss.Path)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		if endedAt != nil {
			ss.EndedAt = *endedAt
		}
		out = append(out, ss)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read sessions: %w", err)
	}
	return out, nil
}
