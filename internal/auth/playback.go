package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strconv"
	"strings"
	"time"
)

// PlaybackUser is the fixed username presented together with a playback token
// (as the HTTP basic-auth / RTSP password) when reading a stream.
const PlaybackUser = "web"

// PlaybackTTL is how long issued playback tokens stay valid.
const PlaybackTTL = 5 * time.Minute

// Playback token scopes. "all" unlocks both live playback and the
// recordings proxy (GET .../recordings/media); "live" unlocks only live
// playback (the MediaMTX read hook). This is what stops a playback token
// handed to an anonymous public-view visitor (necessarily "live", since
// there is no authenticated identity behind it to team-scope recordings
// access) from also being usable to pull historical recordings.
const (
	PlaybackScopeAll  = "all"
	PlaybackScopeLive = "live"
)

// SignPlaybackToken returns a short-lived playback token for a stream path,
// scoped to scope (PlaybackScopeAll or PlaybackScopeLive): "<unix
// expiry>.<base64url HMAC-SHA256(secret, "<path>|<scope>|<unix expiry>")>".
// The token is protocol-agnostic within its scope: MediaMTX accepts it for
// any read action (WHEP, RTSP and, where enabled, RTMP or SRT) on exactly
// that path until it expires.
func SignPlaybackToken(secret, path, scope string, expiresAt time.Time) string {
	exp := strconv.FormatInt(expiresAt.Unix(), 10)
	return exp + "." + playbackSig(secret, path, scope, exp)
}

// VerifyPlaybackToken reports whether token grants requiredScope access to
// path at time now. A token verifies for requiredScope if it was signed for
// exactly that scope, or for PlaybackScopeAll (an "all"-scoped token unlocks
// everything a narrower scope does; a "live"-scoped token unlocks only
// "live"). Both underlying HMAC comparisons are constant-time and always
// performed, even for expired tokens or an already-"all" requiredScope.
func VerifyPlaybackToken(secret, path, requiredScope, token string, now time.Time) bool {
	expStr, sig, found := strings.Cut(token, ".")
	if !found {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil {
		return false
	}
	matchesAll := hmac.Equal([]byte(sig), []byte(playbackSig(secret, path, PlaybackScopeAll, expStr)))
	matchesRequired := hmac.Equal([]byte(sig), []byte(playbackSig(secret, path, requiredScope, expStr)))
	return (matchesAll || matchesRequired) && now.Unix() <= exp
}

// RestreamPlaybackSecret derives the signing secret for playback tokens
// issued to restream embed viewers from the stream's current
// restream key, so disabling or rotating the key invalidates every token
// signed under it at the next connection attempt. Panel and public-view
// tokens keep using the base secret directly.
func RestreamPlaybackSecret(playbackSecret, key string) string {
	mac := hmac.New(sha256.New, []byte(playbackSecret))
	mac.Write([]byte("restream|" + key))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func playbackSig(secret, path, scope, exp string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(path + "|" + scope + "|" + exp))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
