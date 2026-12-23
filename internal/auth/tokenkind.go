package auth

import (
	"fmt"

	"github.com/lestrrat-go/jwx/v4/jwt"
)

// Zitadel signs access and ID tokens alike (header typ "JWT" on both), so the
// kind is told by claim names, measured on both clients' tokens on 2026-12-09.
var (
	// accessEvidence: every access token carries all of them, no ID token any.
	accessEvidence = []string{"jti", "nbf"}
	// idOnlyClaims: ID-token claims; any of them refuses the token.
	idOnlyClaims = []string{"at_hash", "c_hash", "nonce", "auth_time", "azp", "sid", "amr"}
)

// checkTokenKind accepts tok as an access token only if it carries every
// accessEvidence claim and none of idOnlyClaims. The error names the claim,
// never a value.
func checkTokenKind(tok jwt.Token) error {
	for _, name := range idOnlyClaims {
		if _, ok := tok.Field(name); ok {
			return fmt.Errorf("token is not an access token: %s present", name)
		}
	}
	for _, name := range accessEvidence {
		if _, ok := tok.Field(name); !ok {
			return fmt.Errorf("token is not an access token: %s missing", name)
		}
	}
	return nil
}
