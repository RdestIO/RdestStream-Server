package auth

import (
	"testing"
	"time"
)

// TestPublicViewTokenDoesNotVerifyAsPlayback: with the shared key, the
// session for slug "live" signs exactly the playback input of path
// "publicview", scope "live". Sessions signed with the derived key do not.
func TestPublicViewTokenDoesNotVerifyAsPlayback(t *testing.T) {
	const secret = "shared-secret"
	now := time.Now()
	exp := now.Add(time.Hour)

	shared := SignPublicViewToken([]byte(secret), "live", exp)
	if !VerifyPlaybackToken(secret, "publicview", PlaybackScopeLive, shared, now) {
		t.Fatal("test input no longer collides under the shared key; the test proves nothing")
	}

	v := NewPublicViewVerifier(secret, now)
	tok := v.Sign("live", exp)
	if VerifyPlaybackToken(secret, "publicview", PlaybackScopeLive, tok, now) {
		t.Fatal("a public view session verifies as a playback token")
	}
	if !v.Verify("live", tok, now) {
		t.Fatal("own session refused")
	}
	if v.Verify("live", SignPlaybackToken(secret, "publicview", PlaybackScopeLive, exp), now) {
		t.Fatal("a playback token verifies as a legacy session within the window")
	}
	beyond := now.Add(PublicViewSessionTTL + time.Hour)
	if v.Verify("live", SignPlaybackToken(secret, "publicview", PlaybackScopeLive, beyond), now) {
		t.Fatal("a playback token expiring after the legacy window verifies as a session")
	}
}

// TestPublicViewLegacySessionAcceptedUntilCutoff: a session signed with
// PLAYBACK_SECRET itself (older release) stays valid until its own expiry,
// but only when that expiry is within one session lifetime of the start.
func TestPublicViewLegacySessionAcceptedUntilCutoff(t *testing.T) {
	const secret = "shared-secret"
	start := time.Now()
	v := NewPublicViewVerifier(secret, start)

	issued := SignPublicViewToken([]byte(secret), "slug-abc", start.Add(PublicViewSessionTTL))
	if !v.Verify("slug-abc", issued, start.Add(time.Hour)) {
		t.Fatal("a session issued before the upgrade was refused")
	}
	if v.Verify("slug-abc", issued, start.Add(PublicViewSessionTTL+time.Second)) {
		t.Fatal("an expired legacy session was accepted")
	}
	late := SignPublicViewToken([]byte(secret), "slug-abc", start.Add(PublicViewSessionTTL+time.Minute))
	if v.Verify("slug-abc", late, start.Add(time.Hour)) {
		t.Fatal("a legacy session expiring after the window was accepted")
	}
	if v.Verify("slug-other", issued, start.Add(time.Hour)) {
		t.Fatal("a legacy session verified for another slug")
	}
}
