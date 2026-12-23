package auth

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"time"
)

// PublicViewSessionTTL is how long a password-protected public view session
// (the pv_session_<slug> cookie) stays valid after a successful password
// check.
const PublicViewSessionTTL = 12 * time.Hour

// SignPublicViewToken returns a signed session token for a public view
// link's slug: "<unix expiry>.<base64url HMAC-SHA256(secret, "publicview|<slug>|<unix
// expiry>")>". The server signs with PublicViewKey, not PLAYBACK_SECRET
// (PublicViewVerifier); the "publicview|" prefix keeps the input format of
// sessions issued before that change.
func SignPublicViewToken(secret []byte, slug string, expiresAt time.Time) string {
	exp := strconv.FormatInt(expiresAt.Unix(), 10)
	return exp + "." + publicViewSig(secret, slug, exp)
}

// VerifyPublicViewToken reports whether token is a valid, unexpired session
// for slug. The HMAC comparison is constant-time and always performed, even
// for expired tokens.
func VerifyPublicViewToken(secret []byte, slug, token string) bool {
	expStr, sig, found := strings.Cut(token, ".")
	if !found {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return false
	}
	sigOK := hmac.Equal([]byte(sig), []byte(publicViewSig(secret, slug, expStr)))
	return sigOK && time.Now().Unix() <= exp
}

func publicViewSig(secret []byte, slug, exp string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("publicview|" + slug + "|" + exp))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// publicViewKeyLabel is the HKDF info that derives the public view session
// key from PLAYBACK_SECRET.
const publicViewKeyLabel = "rdeststream public view session v1"

// PublicViewKey derives the key that signs public view sessions from
// PLAYBACK_SECRET with HKDF-SHA256. Playback tokens are signed with
// PLAYBACK_SECRET itself, so no input of one kind can verify as the other.
func PublicViewKey(playbackSecret string) []byte {
	k, err := hkdf.Key(sha256.New, []byte(playbackSecret), nil, publicViewKeyLabel, sha256.Size)
	if err != nil { // only for a length HKDF-SHA256 cannot produce
		panic(err)
	}
	return k
}

// PublicViewVerifier signs public view sessions with PublicViewKey and
// verifies them. Sessions an older release signed with PLAYBACK_SECRET itself
// stay valid until their own expiry if that falls within one session
// lifetime of the verifier's start, so an upgrade logs nobody out.
type PublicViewVerifier struct {
	key, legacy []byte
	legacyUntil int64 // unix seconds
}

// NewPublicViewVerifier builds the verifier at process start.
func NewPublicViewVerifier(playbackSecret string, start time.Time) *PublicViewVerifier {
	return &PublicViewVerifier{
		key:         PublicViewKey(playbackSecret),
		legacy:      []byte(playbackSecret),
		legacyUntil: start.Add(PublicViewSessionTTL).Unix(),
	}
}

// Sign returns a session token for slug (SignPublicViewToken, derived key).
func (v *PublicViewVerifier) Sign(slug string, expiresAt time.Time) string {
	return SignPublicViewToken(v.key, slug, expiresAt)
}

// Verify reports whether token is a valid, unexpired session for slug at
// now. Both HMACs are always computed.
func (v *PublicViewVerifier) Verify(slug, token string, now time.Time) bool {
	expStr, sig, found := strings.Cut(token, ".")
	if !found {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return false
	}
	current := hmac.Equal([]byte(sig), []byte(publicViewSig(v.key, slug, expStr)))
	legacy := hmac.Equal([]byte(sig), []byte(publicViewSig(v.legacy, slug, expStr)))
	// Under PLAYBACK_SECRET, the session input for a slug equal to a
	// playback scope is the playback input of path "publicview": such a
	// slug never gets a legacy session.
	legacy = legacy && exp <= v.legacyUntil && slug != PlaybackScopeAll && slug != PlaybackScopeLive
	return (current || legacy) && now.Unix() <= exp
}
