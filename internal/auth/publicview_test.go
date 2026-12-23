package auth

import (
	"strings"
	"testing"
	"time"
)

func TestPublicViewTokenRoundtrip(t *testing.T) {
	tok := SignPublicViewToken([]byte("secret"), "slug-abc123", time.Now().Add(PublicViewSessionTTL))
	if !VerifyPublicViewToken([]byte("secret"), "slug-abc123", tok) {
		t.Fatal("valid token must verify")
	}
	if !strings.Contains(tok, ".") {
		t.Fatalf("token %q must be <expiry>.<sig>", tok)
	}
}

func TestPublicViewTokenExpiry(t *testing.T) {
	future := SignPublicViewToken([]byte("secret"), "slug-abc123", time.Now().Add(2*time.Second))
	if !VerifyPublicViewToken([]byte("secret"), "slug-abc123", future) {
		t.Fatal("token expiring in the future must verify")
	}

	past := SignPublicViewToken([]byte("secret"), "slug-abc123", time.Now().Add(-2*time.Second))
	if VerifyPublicViewToken([]byte("secret"), "slug-abc123", past) {
		t.Fatal("expired token must be rejected")
	}
}

func TestPublicViewTokenWrongSlug(t *testing.T) {
	tok := SignPublicViewToken([]byte("secret"), "slug-abc123", time.Now().Add(PublicViewSessionTTL))
	if VerifyPublicViewToken([]byte("secret"), "slug-other", tok) {
		t.Fatal("token for another slug must be rejected")
	}
}

func TestPublicViewTokenWrongSecret(t *testing.T) {
	tok := SignPublicViewToken([]byte("secret"), "slug-abc123", time.Now().Add(PublicViewSessionTTL))
	if VerifyPublicViewToken([]byte("other-secret"), "slug-abc123", tok) {
		t.Fatal("token signed with another secret must be rejected")
	}
}

func TestPublicViewTokenMalformed(t *testing.T) {
	for _, tok := range []string{"", ".", "123", "abc.def", "123.", "12x.sig", "9999999999.wrongsig"} {
		if VerifyPublicViewToken([]byte("secret"), "slug-abc123", tok) {
			t.Fatalf("malformed token %q must be rejected", tok)
		}
	}
}

func TestPublicViewTokenTamperedExpiry(t *testing.T) {
	tok := SignPublicViewToken([]byte("secret"), "slug-abc123", time.Now().Add(time.Minute))
	// Extend the expiry without re-signing.
	_, sig, _ := strings.Cut(tok, ".")
	forged := "9999999999." + sig
	if VerifyPublicViewToken([]byte("secret"), "slug-abc123", forged) {
		t.Fatal("token with tampered expiry must be rejected")
	}
}

// TestPublicViewTokenDisjointFromPlayback pins down the design requirement
// that the "publicview|" purpose prefix makes public-view session tokens and
// playback tokens non-interchangeable, even though PLAYBACK_SECRET is reused
// for both and even when the slug and the playback path happen to be the
// same string.
func TestPublicViewTokenDisjointFromPlayback(t *testing.T) {
	secret := "shared-secret"
	expiresAt := time.Now().Add(time.Hour)

	playbackTok := SignPlaybackToken(secret, "same-value", PlaybackScopeAll, expiresAt)
	if VerifyPublicViewToken([]byte(secret), "same-value", playbackTok) {
		t.Fatal("a playback token must not verify as a public view session token")
	}

	pvTok := SignPublicViewToken([]byte(secret), "same-value", expiresAt)
	if VerifyPlaybackToken(secret, "same-value", PlaybackScopeAll, pvTok, time.Now()) {
		t.Fatal("a public view session token must not verify as a playback token")
	}
}
