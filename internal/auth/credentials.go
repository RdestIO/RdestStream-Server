package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Credentials the panel or the Android app shows again (publish passwords,
// restream keys, pending organization-invite tokens) are stored encrypted
// with AES-256-GCM under a key derived from PLAYBACK_SECRET. A database
// dump or backup without the environment reveals none of them.
//
// Stored form: SealedPrefix + base64url(nonce || ciphertext || tag). The
// "1" names the key derivation (credentialKeyLabel); a later key gets a new
// prefix, so both can be read while rows are converted. A value without the
// prefix was written by a release before encryption and is read as it is
// until the server converts it at start.

// SealedPrefix starts every encrypted credential. Earlier releases stored
// only letters, digits, '-' and '_', so no plaintext value starts with it.
const SealedPrefix = "enc1:"

// Columns are the associated data of a sealed value: a value moved to
// another column does not open.
const (
	ColumnPublishPass = "streams.publish_pass"
	ColumnRestreamKey = "streams.restream_key"
	ColumnInviteToken = "org_invites.token" // #nosec G101 -- a column name, no credential
)

// ErrCredentialUndecryptable means a sealed value does not open with the
// current key: PLAYBACK_SECRET differs from the one it was sealed with, or
// the stored value was changed.
var ErrCredentialUndecryptable = errors.New("stored credential cannot be decrypted with the current PLAYBACK_SECRET")

// credentialKeyLabel is the HKDF info of the credential key.
const credentialKeyLabel = "rdeststream credentials at rest v1" // #nosec G101 -- a public HKDF label, no credential

// CredentialKey derives the AES-256 key of stored credentials from
// PLAYBACK_SECRET with HKDF-SHA256.
func CredentialKey(playbackSecret string) []byte {
	k, err := hkdf.Key(sha256.New, []byte(playbackSecret), nil, credentialKeyLabel, 32)
	if err != nil { // only for a length HKDF-SHA256 cannot produce
		panic(err)
	}
	return k
}

// CredentialSealer seals and opens stored credentials. Safe for concurrent
// use.
type CredentialSealer struct {
	aead cipher.AEAD
}

// NewCredentialSealer builds the sealer for PLAYBACK_SECRET.
func NewCredentialSealer(playbackSecret string) *CredentialSealer {
	block, err := aes.NewCipher(CredentialKey(playbackSecret))
	if err != nil { // a 32-byte key is always valid
		panic(err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return &CredentialSealer{aead: aead}
}

// IsSealed reports whether a stored value is in the encrypted form.
func IsSealed(stored string) bool { return strings.HasPrefix(stored, SealedPrefix) }

// Seal encrypts plain for column. The empty string stays empty: an empty
// restream key means "disabled".
func (c *CredentialSealer) Seal(column, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, c.aead.NonceSize(), c.aead.NonceSize()+len(plain)+c.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("credential nonce: %w", err)
	}
	out := c.aead.Seal(nonce, nonce, []byte(plain), []byte(column))
	return SealedPrefix + base64.RawURLEncoding.EncodeToString(out), nil
}

// Open returns the credential stored for column: a sealed value decrypted,
// any other value (empty, or written before encryption) as it is.
func (c *CredentialSealer) Open(column, stored string) (string, error) {
	enc, ok := strings.CutPrefix(stored, SealedPrefix)
	if !ok {
		return stored, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil || len(raw) < c.aead.NonceSize()+c.aead.Overhead() {
		return "", ErrCredentialUndecryptable
	}
	n := c.aead.NonceSize()
	plain, err := c.aead.Open(nil, raw[:n], raw[n:], []byte(column))
	if err != nil {
		return "", ErrCredentialUndecryptable
	}
	return string(plain), nil
}

// MediaMTXAPIUser is the user the server presents to MediaMTX's control
// API and playback server; the auth hook accepts those requests only from
// it, with MediaMTXAPIPassword.
const MediaMTXAPIUser = "server"

// mediaMTXAPILabel is the HKDF info of the MediaMTX API password.
const mediaMTXAPILabel = "rdeststream mediamtx api v1"

// MediaMTXAPIPassword derives the password of MediaMTXAPIUser from
// PLAYBACK_SECRET. Only the server needs it: it sends it, and its own auth
// hook checks it, so MediaMTX's configuration never holds it.
func MediaMTXAPIPassword(playbackSecret string) string {
	k, err := hkdf.Key(sha256.New, []byte(playbackSecret), nil, mediaMTXAPILabel, 32)
	if err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(k)
}
