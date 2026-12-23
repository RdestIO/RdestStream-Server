package auth

import (
	"strings"
	"testing"
	"time"
)

func TestPlaybackTokenRoundtrip(t *testing.T) {
	now := time.Now()
	tok := SignPlaybackToken("secret", "s-abc123", PlaybackScopeAll, now.Add(5*time.Minute))

	if !VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeAll, tok, now) {
		t.Fatal("valid token must verify")
	}
	if !strings.Contains(tok, ".") {
		t.Fatalf("token %q must be <expiry>.<sig>", tok)
	}
}

func TestPlaybackTokenExpiry(t *testing.T) {
	now := time.Now()
	tok := SignPlaybackToken("secret", "s-abc123", PlaybackScopeAll, now.Add(5*time.Minute))

	if !VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeAll, tok, now.Add(5*time.Minute)) {
		t.Fatal("token at exact expiry must still verify")
	}
	if VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeAll, tok, now.Add(5*time.Minute+time.Second)) {
		t.Fatal("expired token must be rejected")
	}
}

func TestPlaybackTokenWrongPath(t *testing.T) {
	tok := SignPlaybackToken("secret", "s-abc123", PlaybackScopeAll, time.Now().Add(5*time.Minute))
	if VerifyPlaybackToken("secret", "s-other", PlaybackScopeAll, tok, time.Now()) {
		t.Fatal("token for another path must be rejected")
	}
}

func TestPlaybackTokenWrongSecret(t *testing.T) {
	tok := SignPlaybackToken("secret", "s-abc123", PlaybackScopeAll, time.Now().Add(5*time.Minute))
	if VerifyPlaybackToken("other-secret", "s-abc123", PlaybackScopeAll, tok, time.Now()) {
		t.Fatal("token signed with another secret must be rejected")
	}
}

func TestPlaybackTokenMalformed(t *testing.T) {
	for _, tok := range []string{"", ".", "123", "abc.def", "123.", "12x.sig", "9999999999.wrongsig"} {
		if VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeAll, tok, time.Now()) {
			t.Fatalf("malformed token %q must be rejected", tok)
		}
	}
}

func TestPlaybackTokenTamperedExpiry(t *testing.T) {
	now := time.Now()
	tok := SignPlaybackToken("secret", "s-abc123", PlaybackScopeAll, now.Add(time.Minute))
	// Extend the expiry without re-signing.
	_, sig, _ := strings.Cut(tok, ".")
	forged := "9999999999." + sig
	if VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeAll, forged, now) {
		t.Fatal("token with tampered expiry must be rejected")
	}
}

// --- scope semantics (security fix: public-view playback tokens must not
// unlock the recordings proxy) ---

func TestPlaybackTokenAllScopeUnlocksLive(t *testing.T) {
	tok := SignPlaybackToken("secret", "s-abc123", PlaybackScopeAll, time.Now().Add(5*time.Minute))
	if !VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeLive, tok, time.Now()) {
		t.Fatal("an all-scoped token must also satisfy a live-scope requirement")
	}
	if !VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeAll, tok, time.Now()) {
		t.Fatal("an all-scoped token must satisfy an all-scope requirement")
	}
}

func TestPlaybackTokenLiveScopeDoesNotUnlockAll(t *testing.T) {
	tok := SignPlaybackToken("secret", "s-abc123", PlaybackScopeLive, time.Now().Add(5*time.Minute))
	if !VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeLive, tok, time.Now()) {
		t.Fatal("a live-scoped token must satisfy a live-scope requirement")
	}
	if VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeAll, tok, time.Now()) {
		t.Fatal("a live-scoped token (e.g. issued to an anonymous public-view visitor) must NOT satisfy an all-scope requirement — this is what keeps it from reaching the recordings proxy")
	}
}

func TestRestreamPlaybackSecretBindsTokenToKey(t *testing.T) {
	now := time.Now()
	derived := RestreamPlaybackSecret("secret", "k1")
	tok := SignPlaybackToken(derived, "s-abc123", PlaybackScopeLive, now.Add(5*time.Minute))

	if !VerifyPlaybackToken(derived, "s-abc123", PlaybackScopeLive, tok, now) {
		t.Fatal("token must verify with the same derived secret")
	}
	if VerifyPlaybackToken("secret", "s-abc123", PlaybackScopeLive, tok, now) {
		t.Fatal("key-bound token must not verify with the base secret")
	}
	if VerifyPlaybackToken(RestreamPlaybackSecret("secret", "k2"), "s-abc123", PlaybackScopeLive, tok, now) {
		t.Fatal("key-bound token must not verify after the key changes")
	}
}
