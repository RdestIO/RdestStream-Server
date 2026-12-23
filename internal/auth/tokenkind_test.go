package auth

import (
	"maps"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v4/jwt"
)

const projectRolesClaim = "urn:zitadel:iam:org:project:project-1:roles"

// accessShape and idShape carry the claim names of Zitadel's access and ID
// tokens, identical for the web panel and the Android app (measured on
// 2026-12-09); values are made up.
func accessShape(client string) map[string]any {
	now := time.Now()
	roles := map[string]any{"admin": map[string]any{"326000000000000001": "example.zitadel.cloud"}}
	return map[string]any{
		"aud":             []string{client, "project-1"},
		"client_id":       client,
		"exp":             now.Add(time.Hour),
		"groups":          []string{},
		"iat":             now,
		"iss":             "https://auth.example.com",
		"jti":             "312345678901234567",
		"nbf":             now,
		"sub":             "user-1",
		projectRolesClaim: roles,
		RolesClaim:        roles,
	}
}

func idShape(client string) map[string]any {
	now := time.Now()
	return map[string]any{
		"amr":       []string{"pwd"},
		"at_hash":   "aGFzaC1vZi10aGUtYXQ",
		"aud":       []string{client, "project-1"},
		"auth_time": now.Unix(),
		"azp":       client,
		"client_id": client,
		"exp":       now.Add(time.Hour),
		"groups":    []string{},
		"iat":       now,
		"iss":       "https://auth.example.com",
		"sid":       "V1_312345678901234567",
		"sub":       "user-1",
	}
}

func with(claims map[string]any, name string, value any) map[string]any {
	c := maps.Clone(claims)
	c[name] = value
	return c
}

func without(claims map[string]any, names ...string) map[string]any {
	c := maps.Clone(claims)
	for _, n := range names {
		delete(c, n)
	}
	return c
}

func buildToken(t *testing.T, claims map[string]any) jwt.Token {
	t.Helper()
	b := jwt.NewBuilder()
	for name, value := range claims {
		b = b.Claim(name, value)
	}
	tok, err := b.Build()
	if err != nil {
		t.Fatalf("build token: %v", err)
	}
	return tok
}

func TestCheckTokenKind(t *testing.T) {
	now := time.Now()
	bare := map[string]any{
		"iss": "https://auth.example.com",
		"sub": "user-1",
		"aud": []string{"panel-1"},
		"iat": now,
		"exp": now.Add(time.Hour),
	}
	type row struct {
		name   string
		claims map[string]any
		reason string // "" = accepted as an access token
	}
	rows := []row{
		{"panel access token", accessShape("panel-1"), ""},
		{"app access token", accessShape("app-1"), ""},
		{"access token of a user without roles", without(accessShape("app-1"), RolesClaim, projectRolesClaim), ""},
		{"access token with project-keyed roles only", without(accessShape("app-1"), RolesClaim), ""},
		{"panel ID token", idShape("panel-1"), "at_hash present"},
		{"app ID token", idShape("app-1"), "at_hash present"},
		{"ID token with jti and nbf added", with(with(idShape("app-1"), "jti", "312345678901234567"), "nbf", now), "at_hash present"},
		{"no evidence of either kind", bare, "jti missing"},
	}
	// Literal lists, so dropping a name from the rule fails a row.
	for _, name := range []string{"at_hash", "c_hash", "nonce", "auth_time", "azp", "sid", "amr"} {
		rows = append(rows, row{"access token with " + name, with(accessShape("app-1"), name, "x"), name + " present"})
	}
	for _, name := range []string{"jti", "nbf"} {
		rows = append(rows, row{"access token without " + name, without(accessShape("app-1"), name), name + " missing"})
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			err := checkTokenKind(buildToken(t, tc.claims))
			if tc.reason == "" {
				if err != nil {
					t.Fatalf("checkTokenKind: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted, want refused")
			}
			if want := "token is not an access token: " + tc.reason; err.Error() != want {
				t.Fatalf("error = %q, want %q", err, want)
			}
		})
	}
}
