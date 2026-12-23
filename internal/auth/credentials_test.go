package auth

import (
	"errors"
	"strings"
	"testing"
)

const testSecret = "0123456789abcdefghijklmnopqrstuvwxyzABCD"

func TestCredentialSealerRoundTrip(t *testing.T) {
	c := NewCredentialSealer(testSecret)
	sealed, err := c.Seal(ColumnPublishPass, "AbCdEfGhIjKlMnOpQrStUvWx")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if !strings.HasPrefix(sealed, SealedPrefix) || strings.Contains(sealed, "AbCdEfGh") {
		t.Fatalf("sealed = %q, want %q prefix and no plaintext", sealed, SealedPrefix)
	}
	again, _ := c.Seal(ColumnPublishPass, "AbCdEfGhIjKlMnOpQrStUvWx")
	if again == sealed {
		t.Fatal("two seals of one value are equal; want a fresh nonce each time")
	}
	plain, err := c.Open(ColumnPublishPass, sealed)
	if err != nil || plain != "AbCdEfGhIjKlMnOpQrStUvWx" {
		t.Fatalf("Open = %q, %v", plain, err)
	}
}

func TestCredentialSealerEmptyAndLegacy(t *testing.T) {
	c := NewCredentialSealer(testSecret)
	if s, err := c.Seal(ColumnRestreamKey, ""); err != nil || s != "" {
		t.Fatalf(`Seal("") = %q, %v; want "" (restream disabled stays '')`, s, err)
	}
	if p, err := c.Open(ColumnRestreamKey, ""); err != nil || p != "" {
		t.Fatalf(`Open("") = %q, %v`, p, err)
	}
	// A value written by an earlier release (no prefix) is read as it is.
	if p, err := c.Open(ColumnPublishPass, "legacyPlainPassword12345"); err != nil || p != "legacyPlainPassword12345" {
		t.Fatalf("Open(legacy) = %q, %v", p, err)
	}
}

func TestCredentialSealerRefusesWrongKeyColumnAndTampering(t *testing.T) {
	c := NewCredentialSealer(testSecret)
	sealed, _ := c.Seal(ColumnRestreamKey, "restreamKeyValue12345678")

	other := NewCredentialSealer(testSecret + "x")
	if _, err := other.Open(ColumnRestreamKey, sealed); !errors.Is(err, ErrCredentialUndecryptable) {
		t.Fatalf("Open under another secret: err = %v, want ErrCredentialUndecryptable", err)
	}
	if _, err := c.Open(ColumnPublishPass, sealed); !errors.Is(err, ErrCredentialUndecryptable) {
		t.Fatalf("Open as another column: err = %v, want ErrCredentialUndecryptable", err)
	}
	tampered := sealed[:len(sealed)-2] + "AA"
	if tampered == sealed {
		tampered = sealed[:len(sealed)-2] + "BB"
	}
	if _, err := c.Open(ColumnRestreamKey, tampered); !errors.Is(err, ErrCredentialUndecryptable) {
		t.Fatalf("Open(tampered): err = %v, want ErrCredentialUndecryptable", err)
	}
	for _, bad := range []string{SealedPrefix, SealedPrefix + "!!!", SealedPrefix + "AAAA"} {
		if _, err := c.Open(ColumnRestreamKey, bad); !errors.Is(err, ErrCredentialUndecryptable) {
			t.Fatalf("Open(%q): err = %v, want ErrCredentialUndecryptable", bad, err)
		}
	}
}

// The key is HKDF-derived with its own label: it is neither PLAYBACK_SECRET
// itself nor the public view key.
func TestCredentialKeyIsDerived(t *testing.T) {
	k := CredentialKey(testSecret)
	if len(k) != 32 {
		t.Fatalf("key length %d, want 32", len(k))
	}
	if string(k) == testSecret[:32] || string(k) == string(PublicViewKey(testSecret)) {
		t.Fatal("credential key equals PLAYBACK_SECRET or the public view key")
	}
	if string(MediaMTXAPIPassword(testSecret)) == "" || MediaMTXAPIPassword(testSecret) == MediaMTXAPIPassword(testSecret+"x") {
		t.Fatal("MediaMTX API password does not depend on the secret")
	}
}
