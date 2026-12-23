package auth

import (
	"regexp"
	"testing"
)

var (
	alnumRe = regexp.MustCompile(`^[a-zA-Z0-9]+$`)
	pinFmt  = regexp.MustCompile(`^[0-9]{6}$`)
	pathFmt = regexp.MustCompile(`^s-[0-9a-f]{12}$`)
)

func TestNewDeviceToken(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		tok, err := NewDeviceToken()
		if err != nil {
			t.Fatalf("NewDeviceToken: %v", err)
		}
		if len(tok) != DeviceTokenLen {
			t.Fatalf("token length = %d, want %d", len(tok), DeviceTokenLen)
		}
		if !alnumRe.MatchString(tok) {
			t.Fatalf("token %q contains non-alphanumeric characters", tok)
		}
		if seen[tok] {
			t.Fatalf("duplicate token generated: %q", tok)
		}
		seen[tok] = true
	}
}

func TestNewPublishPassword(t *testing.T) {
	pass, err := NewPublishPassword()
	if err != nil {
		t.Fatalf("NewPublishPassword: %v", err)
	}
	if len(pass) != PublishPasswordLen {
		t.Fatalf("password length = %d, want %d", len(pass), PublishPasswordLen)
	}
	if !alnumRe.MatchString(pass) {
		t.Fatalf("password %q contains non-alphanumeric characters", pass)
	}
}

func TestNewPIN(t *testing.T) {
	for i := 0; i < 100; i++ {
		pin, err := NewPIN()
		if err != nil {
			t.Fatalf("NewPIN: %v", err)
		}
		if !pinFmt.MatchString(pin) {
			t.Fatalf("pin %q is not exactly 6 digits", pin)
		}
	}
}

func TestNewStreamPath(t *testing.T) {
	for i := 0; i < 100; i++ {
		p, err := NewStreamPath()
		if err != nil {
			t.Fatalf("NewStreamPath: %v", err)
		}
		if !pathFmt.MatchString(p) {
			t.Fatalf("path %q does not match s-<12 hex>", p)
		}
	}
}

func TestNewPublicSlug(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		slug, err := NewPublicSlug()
		if err != nil {
			t.Fatalf("NewPublicSlug: %v", err)
		}
		if len(slug) != PublicSlugLen {
			t.Fatalf("slug length = %d, want %d", len(slug), PublicSlugLen)
		}
		if !alnumRe.MatchString(slug) {
			t.Fatalf("slug %q contains non-alphanumeric characters", slug)
		}
		if seen[slug] {
			t.Fatalf("duplicate slug generated: %q", slug)
		}
		seen[slug] = true
	}
}

func TestHashToken(t *testing.T) {
	// sha256("abc")
	const want = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if got := HashToken("abc"); got != want {
		t.Fatalf("HashToken(abc) = %q, want %q", got, want)
	}
	if HashToken("a") == HashToken("b") {
		t.Fatal("different inputs produced the same hash")
	}
}

func TestNewRestreamKey(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		key, err := NewRestreamKey()
		if err != nil {
			t.Fatalf("NewRestreamKey: %v", err)
		}
		if len(key) != 24 {
			t.Fatalf("key length = %d, want 24", len(key))
		}
		if !alnumRe.MatchString(key) {
			t.Fatalf("key %q contains non-alphanumeric characters", key)
		}
		if seen[key] {
			t.Fatalf("duplicate key generated: %q", key)
		}
		seen[key] = true
	}
	if RestreamUser != "restream" {
		t.Fatalf("RestreamUser = %q, want %q", RestreamUser, "restream")
	}
}
