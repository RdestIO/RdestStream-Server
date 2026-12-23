// Package auth generates the random secrets used by the server:
// device tokens, pairing PINs, stream paths and publish passwords.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

const (
	// DeviceTokenLen is the length of raw device tokens.
	DeviceTokenLen = 48
	// PublishPasswordLen is the length of stream publish passwords.
	PublishPasswordLen = 24
	// PINLen is the number of digits in a pairing PIN.
	PINLen = 6
	// PublicSlugLen is the length of public view link slugs.
	PublicSlugLen = 32

	alphanumeric = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	digits       = "0123456789"
)

// NewDeviceToken returns a 48-character alphanumeric device token.
func NewDeviceToken() (string, error) {
	return randString(DeviceTokenLen, alphanumeric)
}

// NewPublishPassword returns a 24-character alphanumeric publish password.
func NewPublishPassword() (string, error) {
	return randString(PublishPasswordLen, alphanumeric)
}

// RestreamUser is the fixed read username paired with a stream's restream
// key. It is shared by every stream: the key is the only
// secret.
const RestreamUser = "restream"

// EmbedUser is the read username paired with an embed-page playback token
// (POST /public/restream/{path}/playback), signed with
// RestreamPlaybackSecret. A name of its own lets a restream key change find
// and end the embed sessions without touching panel viewers (PlaybackUser).
const EmbedUser = "embed"

// NewRestreamKey returns a 24-character alphanumeric restream read key,
// drawn from the same generator as publish passwords.
func NewRestreamKey() (string, error) {
	return NewPublishPassword()
}

// NewPIN returns a 6-digit pairing PIN.
func NewPIN() (string, error) {
	return randString(PINLen, digits)
}

// NewPublicSlug returns a 32-character alphanumeric slug identifying a
// public view link. The alphanumeric charset is already URL-safe (no
// characters needing escaping), so the slug can be used directly as a path
// segment.
func NewPublicSlug() (string, error) {
	return randString(PublicSlugLen, alphanumeric)
}

// NewStreamPath returns a stream path of the form "s-<12 hex chars>" (48
// random bits). Streams created before kept their "s-<6 hex chars>" path.
func NewStreamPath() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return "s-" + hex.EncodeToString(b), nil
}

// HashToken returns the SHA-256 hex digest of a raw token. Only this hash is
// ever stored server-side.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// randString returns n characters drawn uniformly from charset using
// crypto/rand with rejection sampling (no modulo bias).
func randString(n int, charset string) (string, error) {
	if len(charset) == 0 || len(charset) > 256 {
		return "", fmt.Errorf("invalid charset length %d", len(charset))
	}
	// Largest multiple of len(charset) that fits in a byte; bytes at or above
	// this threshold are rejected to keep the distribution uniform.
	threshold := 256 - (256 % len(charset))

	out := make([]byte, 0, n)
	buf := make([]byte, 2*n)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("read random bytes: %w", err)
		}
		for _, b := range buf {
			if int(b) >= threshold {
				continue
			}
			out = append(out, charset[int(b)%len(charset)])
			if len(out) == n {
				break
			}
		}
	}
	return string(out), nil
}
