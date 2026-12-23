package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// Credentials the panel or the app shows again are stored sealed
// (auth.CredentialSealer): streams.publish_pass, streams.restream_key and
// org_invites.token. Every write goes through seal, every read through a
// sealedScan, so the API layer only ever sees plaintext. Invite tokens are
// looked up by org_invites.token_hash (SHA-256, migration 0039), never by
// the sealed column.

// sealedScan is a Scan destination that opens a sealed column into dst. A
// value that does not open (PLAYBACK_SECRET changed, or the row was edited)
// reads as "": a publish password that never matches, a disabled restream
// key, an invite link that cannot be shown. ConvertCredentials counts such
// values at start.
type sealedScan struct {
	cred   *auth.CredentialSealer
	column string
	dst    *string
}

// Scan implements sql.Scanner.
func (x *sealedScan) Scan(src any) error {
	var raw string
	switch v := src.(type) {
	case nil:
	case string:
		raw = v
	case []byte:
		raw = string(v)
	default:
		return fmt.Errorf("scan %s: unexpected type %T", x.column, src)
	}
	plain, err := x.cred.Open(x.column, raw)
	if err != nil {
		plain = ""
	}
	*x.dst = plain
	return nil
}

// pass, key and inviteToken are the Scan destinations of the three sealed
// columns.
func (s *Store) pass(dst *string) *sealedScan {
	return &sealedScan{cred: s.cred, column: auth.ColumnPublishPass, dst: dst}
}

func (s *Store) key(dst *string) *sealedScan {
	return &sealedScan{cred: s.cred, column: auth.ColumnRestreamKey, dst: dst}
}

func (s *Store) inviteToken(dst *string) *sealedScan {
	return &sealedScan{cred: s.cred, column: auth.ColumnInviteToken, dst: dst}
}

// seal encrypts a credential for column.
func (s *Store) seal(column, plain string) (string, error) {
	v, err := s.cred.Seal(column, plain)
	if err != nil {
		return "", fmt.Errorf("seal %s: %w", column, err)
	}
	return v, nil
}

// CredentialConversion is what ConvertCredentials found.
type CredentialConversion struct {
	// Converted counts values written in clear by an earlier release that
	// this run sealed.
	Converted int
	// Undecryptable counts sealed values that do not open with the current
	// PLAYBACK_SECRET. They are left as they are.
	Undecryptable int
}

// credentialColumns are the sealed columns, with the table's key column.
var credentialColumns = []struct{ table, id, column, label string }{
	{"streams", "id", "publish_pass", auth.ColumnPublishPass},
	{"streams", "id", "restream_key", auth.ColumnRestreamKey},
	{"org_invites", "id", "token", auth.ColumnInviteToken},
}

// ConvertCredentials seals every credential an earlier release stored in
// clear, row by row. Each update applies only while the row still holds the
// value read (compare and set), so a concurrent rotation is never undone,
// and a run that stops halfway leaves a database every reader handles:
// unsealed values are read as they are. Running it again converts only what
// is left. Sealed values are never rewritten; those that do not open with the
// current key are counted in Undecryptable.
func (s *Store) ConvertCredentials(ctx context.Context) (CredentialConversion, error) {
	var res CredentialConversion
	for _, c := range credentialColumns {
		rows, err := s.pool.Query(ctx,
			fmt.Sprintf(`SELECT %s::text, %s FROM %s WHERE %s <> ''`, c.id, c.column, c.table, c.column))
		if err != nil {
			return res, fmt.Errorf("read %s: %w", c.label, err)
		}
		type row struct{ id, value string }
		var plain []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.value); err != nil {
				rows.Close()
				return res, fmt.Errorf("scan %s: %w", c.label, err)
			}
			if !auth.IsSealed(r.value) {
				plain = append(plain, r)
			} else if _, err := s.cred.Open(c.label, r.value); errors.Is(err, auth.ErrCredentialUndecryptable) {
				res.Undecryptable++
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return res, fmt.Errorf("read %s: %w", c.label, err)
		}
		for _, r := range plain {
			sealed, err := s.seal(c.label, r.value)
			if err != nil {
				return res, err
			}
			tag, err := s.pool.Exec(ctx,
				fmt.Sprintf(`UPDATE %s SET %s = $3 WHERE %s = $1::uuid AND %s = $2`, c.table, c.column, c.id, c.column),
				r.id, r.value, sealed)
			if err != nil {
				return res, fmt.Errorf("seal %s: %w", c.label, err)
			}
			res.Converted += int(tag.RowsAffected())
		}
	}
	return res, nil
}
