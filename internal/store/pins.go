package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// PinMaxAttempts bounds the failed redemption attempts one PIN survives.
// Every attempt that does not pair counts against every PIN open at that
// moment, whichever value it named, because a wrong guess is a miss for
// every open PIN; a pairing counts against no other PIN. Once PinMaxAttempts
// failed attempts were made while a PIN was open it is refused even with the
// right value (ErrPinExhausted). An attacker therefore gets at most 30
// guesses per PIN: a hit chance of at most 3·10⁻⁵ per PIN in the 10⁶ space,
// however many source addresses the guesses come from. The count lives in
// the PIN's row and every redemption runs under pairingLockKey, so it holds
// across restarts and replicas and concurrent attempts cannot overshoot it.
const PinMaxAttempts = 30

// ErrPinExhausted means the PIN exists and is open, but PinMaxAttempts
// failed attempts were made while it was open; a new PIN is needed.
var ErrPinExhausted = errors.New("pin exhausted")

// pairingLockKey is the transaction-scoped advisory lock that serializes
// every PIN redemption, on every replica: each attempt reads the counts and
// counts itself under it.
const pairingLockKey int64 = 0x5244_5354_5049_4e00 // "RDSTPIN\0"

// CreatePin invalidates (deletes) all prior unused PINs of the stream and
// every expired unused PIN of any stream, then inserts a new one. Returns
// (false, nil) if the stream does not exist and ErrConflict if the PIN value
// collides with another active PIN.
func (s *Store) CreatePin(ctx context.Context, streamID, pin string, expiresAt time.Time) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM streams WHERE id = $1::uuid)`, streamID,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check stream: %w", err)
	}
	if !exists {
		return false, nil
	}

	// Expired unused PINs keep their value reserved in the partial unique
	// index and would answer pin_expired forever.
	if _, err := tx.Exec(ctx,
		`DELETE FROM pairing_pins
		 WHERE used_at IS NULL AND (stream_id = $1::uuid OR expires_at <= now())`, streamID); err != nil {
		return false, fmt.Errorf("delete old pins: %w", err)
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO pairing_pins (pin, stream_id, expires_at) VALUES ($1, $2::uuid, $3)`,
		pin, streamID, expiresAt); err != nil {
		if isUniqueViolation(err) {
			return false, ErrConflict
		}
		return false, fmt.Errorf("insert pin: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}

// RedeemPin exchanges a PIN for a device registration. Under pairingLockKey
// it looks the value up among the unused PINs. An attempt that does not pair
// (unknown value, expired PIN, PIN past its attempt cap) is counted against
// every open PIN (see PinMaxAttempts) and committed. Otherwise it marks the
// PIN used, deletes any device previously paired to the stream (one device
// per stream, new replaces old), gives the stream a fresh publish password,
// so credentials held by the replaced device stop authenticating, and
// inserts the new device with the given token hash; the returned stream
// carries the new password. Returns ErrPinNotFound for unknown or used PINs,
// ErrPinExpired for expired ones and ErrPinExhausted for a PIN past its
// attempt cap.
func (s *Store) RedeemPin(ctx context.Context, pin, tokenHash, deviceName string) (Stream, error) {
	newPass, err := auth.NewPublishPassword()
	if err != nil {
		return Stream{}, fmt.Errorf("generate publish password: %w", err)
	}
	sealedPass, err := s.seal(auth.ColumnPublishPass, newPass)
	if err != nil {
		return Stream{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Stream{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, pairingLockKey); err != nil {
		return Stream{}, fmt.Errorf("pairing lock: %w", err)
	}

	// At most one unused row per value (pairing_pins_active_pin_idx). The
	// row lock makes a concurrent CreatePin of the same stream, which deletes
	// the stream's unused PINs, either wait for this redemption or win and
	// leave no row here.
	var (
		pinID, streamID string
		attempts        int
		found, expired  bool
	)
	err = tx.QueryRow(ctx,
		`SELECT id::text, stream_id::text, attempts, expires_at <= now()
		 FROM pairing_pins WHERE pin = $1 AND used_at IS NULL
		 FOR UPDATE`, pin,
	).Scan(&pinID, &streamID, &attempts, &expired)
	switch {
	case err == nil:
		found = true
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return Stream{}, fmt.Errorf("select pin: %w", err)
	}

	if !found || expired || attempts >= PinMaxAttempts {
		if _, err := tx.Exec(ctx,
			`UPDATE pairing_pins SET attempts = attempts + 1
			 WHERE used_at IS NULL AND expires_at > now()`); err != nil {
			return Stream{}, fmt.Errorf("count attempt: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return Stream{}, fmt.Errorf("commit: %w", err)
		}
		switch {
		case !found:
			return Stream{}, ErrPinNotFound
		case expired:
			return Stream{}, ErrPinExpired
		default:
			return Stream{}, ErrPinExhausted
		}
	}

	if _, err := tx.Exec(ctx,
		`UPDATE pairing_pins SET used_at = now() WHERE id = $1::uuid`, pinID); err != nil {
		return Stream{}, fmt.Errorf("mark pin used: %w", err)
	}
	// The stream row is locked before its devices, in the order of
	// UnpairDevice and UnpairStreamDevice, so a concurrent unpair cannot
	// deadlock with this pairing.
	var st Stream
	if err := tx.QueryRow(ctx,
		`UPDATE streams SET publish_pass = $2 WHERE id = $1::uuid
		 RETURNING id::text, name, path, publish_user, publish_pass, created_at, record_enabled, kind, comment`,
		streamID, sealedPass,
	).Scan(&st.ID, &st.Name, &st.Path, &st.PublishUser, s.pass(&st.PublishPass), &st.CreatedAt, &st.RecordEnabled, &st.Kind, &st.Comment); err != nil {
		return Stream{}, fmt.Errorf("rotate publish pass: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`DELETE FROM devices WHERE stream_id = $1::uuid`, streamID); err != nil {
		return Stream{}, fmt.Errorf("delete old devices: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO devices (token_hash, stream_id, name) VALUES ($1, $2::uuid, $3)`,
		tokenHash, streamID, deviceName); err != nil {
		return Stream{}, fmt.Errorf("insert device: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Stream{}, fmt.Errorf("commit: %w", err)
	}
	return st, nil
}
