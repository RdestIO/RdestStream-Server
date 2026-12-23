package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v4/jws"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
)

func newVerifier(t *testing.T, iss *authtest.Issuer, clientID, projectID string) *auth.Verifier {
	t.Helper()
	v, err := auth.NewVerifier(context.Background(), iss.URL(), clientID, projectID)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	return v
}

func TestVerifyValidToken(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newVerifier(t, iss, "", "")

	claims, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{Subject: "user-42"}))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if claims.Subject != "user-42" {
		t.Fatalf("subject = %q, want user-42", claims.Subject)
	}
	if claims.IsAdmin() {
		t.Fatal("token without roles must not be admin")
	}
}

// A signed token whose subject is the ADMIN_TOKEN identity's never verifies,
// and no verified token is marked StaticAdmin.
func TestVerifyRefusesStaticAdminSubject(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newVerifier(t, iss, "", "")
	tok := iss.Mint(t, authtest.TokenOpts{Subject: auth.StaticAdminSubject, Roles: []string{auth.AdminRole}})
	if claims, err := v.Verify(context.Background(), tok); err == nil {
		t.Fatalf("Verify accepted subject %q: %+v", auth.StaticAdminSubject, claims)
	}
	claims, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{Subject: "user-1", Roles: []string{auth.AdminRole}}))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if claims.StaticAdmin {
		t.Fatal("a verified token must never be the static admin")
	}
}

func TestVerifyRoles(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newVerifier(t, iss, "", "")

	claims, err := v.Verify(context.Background(),
		iss.Mint(t, authtest.TokenOpts{Roles: []string{"admin", "viewer"}}))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !claims.IsAdmin() {
		t.Fatal("token with admin role must be admin")
	}
	if !claims.Roles["viewer"] {
		t.Fatal("viewer role missing from claims")
	}

	claims, err = v.Verify(context.Background(),
		iss.Mint(t, authtest.TokenOpts{Roles: []string{"viewer"}}))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if claims.IsAdmin() {
		t.Fatal("token without admin role must not be admin")
	}
}

func TestVerifyExpired(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newVerifier(t, iss, "", "")

	tok := iss.Mint(t, authtest.TokenOpts{
		IssuedAt: time.Now().Add(-2 * time.Hour),
		Expires:  time.Now().Add(-time.Hour),
	})
	if _, err := v.Verify(context.Background(), tok); err == nil {
		t.Fatal("expired token must be rejected")
	}
}

func TestVerifyWrongIssuer(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newVerifier(t, iss, "", "")

	tok := iss.Mint(t, authtest.TokenOpts{Issuer: "https://evil.example.com"})
	if _, err := v.Verify(context.Background(), tok); err == nil {
		t.Fatal("wrong issuer must be rejected")
	}
}

func TestVerifyWrongKey(t *testing.T) {
	iss := authtest.NewIssuer(t)
	other := authtest.NewIssuer(t)
	v := newVerifier(t, iss, "", "")

	// Token signed by a different key but claiming our issuer.
	tok := other.Mint(t, authtest.TokenOpts{Issuer: iss.URL()})
	if _, err := v.Verify(context.Background(), tok); err == nil {
		t.Fatal("token signed with unknown key must be rejected")
	}
}

func TestVerifyGarbage(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newVerifier(t, iss, "", "")
	for _, raw := range []string{"", "garbage", "a.b.c"} {
		if _, err := v.Verify(context.Background(), raw); err == nil {
			t.Fatalf("garbage token %q must be rejected", raw)
		}
	}
}

func TestVerifyAudience(t *testing.T) {
	iss := authtest.NewIssuer(t)

	v := newVerifier(t, iss, "client-1", "project-1")
	cases := []struct {
		name string
		aud  []string
		ok   bool
	}{
		{"client id", []string{"client-1"}, true},
		{"project id", []string{"project-1", "other"}, true},
		{"both", []string{"client-1", "project-1"}, true},
		{"wrong", []string{"other"}, false},
		{"empty", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// An accepted client_id, so only aud decides.
			_, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{Audience: tc.aud, ClientID: "client-1"}))
			if tc.ok && err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("audience mismatch must be rejected")
			}
		})
	}

	// Neither client nor project id configured: audience check skipped (dev).
	vDev := newVerifier(t, iss, "", "")
	if _, err := vDev.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{Audience: []string{"whatever"}})); err != nil {
		t.Fatalf("dev verifier must skip audience check: %v", err)
	}
}

func TestVerifyKeyRotation(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newVerifier(t, iss, "", "")

	// Warm the JWKS cache with the first key.
	if _, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{})); err != nil {
		t.Fatalf("Verify before rotation: %v", err)
	}

	// Rotate: new kid unknown to the cache → forced refresh must recover.
	iss.Rotate(t)
	if _, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{})); err != nil {
		t.Fatalf("Verify after rotation: %v", err)
	}
}

func TestVerifyAudienceExtra(t *testing.T) {
	iss := authtest.NewIssuer(t)

	cases := []struct {
		name    string
		client  string
		project string
		extra   []string
		aud     []string
		ok      bool
	}{
		{"client+app: client id", "client-1", "", []string{"app-1"}, []string{"client-1"}, true},
		{"client+app: app id", "client-1", "", []string{"app-1"}, []string{"app-1"}, true},
		{"client+app: app id among others", "client-1", "", []string{"app-1"}, []string{"app-1", "other"}, true},
		{"client+app: project id without project configured", "client-1", "", []string{"app-1"}, []string{"project-1"}, false},
		{"client+app: wrong", "client-1", "", []string{"app-1"}, []string{"other"}, false},
		{"client+app: no aud", "client-1", "", []string{"app-1"}, nil, false},

		{"all three: project id", "client-1", "project-1", []string{"app-1"}, []string{"project-1"}, true},
		{"all three: app id", "client-1", "project-1", []string{"app-1"}, []string{"app-1"}, true},
		{"all three: client id", "client-1", "project-1", []string{"app-1"}, []string{"client-1"}, true},
		{"all three: wrong", "client-1", "project-1", []string{"app-1"}, []string{"other"}, false},

		{"app only: app id", "", "", []string{"app-1"}, []string{"app-1"}, true},
		{"app only: client id", "", "", []string{"app-1"}, []string{"client-1"}, false},
		{"app only: wrong", "", "", []string{"app-1"}, []string{"other"}, false},

		{"client+empty extra: empty aud", "client-1", "", []string{""}, []string{""}, false},
		{"client+empty extra: client id", "client-1", "", []string{""}, []string{"client-1"}, true},

		// An empty extra audience does not enable the check (dev).
		{"empty extra only: anything", "", "", []string{""}, []string{"whatever"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := auth.NewVerifier(context.Background(), iss.URL(), tc.client, tc.project, tc.extra...)
			if err != nil {
				t.Fatalf("NewVerifier: %v", err)
			}
			// client-1 is accepted wherever a project is configured (the
			// only case with a client check), so only aud decides.
			_, err = v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{Audience: tc.aud, ClientID: "client-1"}))
			if tc.ok && err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if !tc.ok && err == nil {
				t.Fatal("audience mismatch must be rejected")
			}
		})
	}
}

func TestVerifyAppTokenRoles(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "client-1", "", "app-1")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}

	claims, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{
		Audience: []string{"app-1"},
		Subject:  "user-7",
		Roles:    []string{"admin"},
	}))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if claims.Subject != "user-7" {
		t.Fatalf("subject = %q, want user-7", claims.Subject)
	}
	if !claims.IsAdmin() {
		t.Fatal("app token with admin role must be admin")
	}
}

// decodeMinted returns the JOSE typ header and the claims of raw.
func decodeMinted(t *testing.T, raw string) (string, map[string]any) {
	t.Helper()
	msg, err := jws.ParseString(raw)
	if err != nil {
		t.Fatalf("parse jws: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(msg.Payload(), &claims); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	typ, _ := msg.Signatures()[0].ProtectedHeaders().Type()
	return typ, claims
}

// The minted shapes mirror the claim names measured on Zitadel's tokens of
// both clients (measured 2026-12-09).
func TestMintKinds(t *testing.T) {
	iss := authtest.NewIssuer(t)
	aud := []string{"app-1"}
	cases := []struct {
		name  string
		opts  authtest.TokenOpts
		typ   string
		names string
	}{
		{"zero options", authtest.TokenOpts{},
			"JWT", "client_id exp groups iat iss jti nbf sub"},
		{"access token", authtest.TokenOpts{Kind: authtest.AccessToken, Audience: aud},
			"JWT", "aud client_id exp groups iat iss jti nbf sub"},
		{"access token with roles", authtest.TokenOpts{Audience: aud, Roles: []string{"admin"}},
			"JWT", "aud client_id exp groups iat iss jti nbf sub urn:zitadel:iam:org:project:roles"},
		{"access token with project-keyed roles", authtest.TokenOpts{Audience: aud, Roles: []string{"admin"}, RolesProject: "project-1"},
			"JWT", "aud client_id exp groups iat iss jti nbf sub urn:zitadel:iam:org:project:project-1:roles"},
		{"access token without client id", authtest.TokenOpts{Audience: aud, OmitClientID: true},
			"JWT", "aud exp groups iat iss jti nbf sub"},
		{"ID token", authtest.TokenOpts{Kind: authtest.IDToken, Audience: aud},
			"JWT", "amr at_hash aud auth_time azp client_id exp groups iat iss sid sub"},
		{"ID token without client id", authtest.TokenOpts{Kind: authtest.IDToken, Audience: aud, OmitClientID: true},
			"JWT", "amr at_hash aud auth_time azp exp groups iat iss sid sub"},
		{"bare", authtest.TokenOpts{Kind: authtest.Bare, Audience: aud},
			"", "aud exp iat iss sub"},
		{"typ and extra claims", authtest.TokenOpts{Kind: authtest.IDToken, Type: "at+jwt", Extra: map[string]any{"jti": "x", "nbf": time.Now()}},
			"at+jwt", "amr at_hash auth_time azp client_id exp groups iat iss jti nbf sid sub"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			typ, claims := decodeMinted(t, iss.Mint(t, tc.opts))
			if typ != tc.typ {
				t.Fatalf("typ = %q, want %q", typ, tc.typ)
			}
			if got := strings.Join(slices.Sorted(maps.Keys(claims)), " "); got != tc.names {
				t.Fatalf("claims = %s, want %s", got, tc.names)
			}
		})
	}

	jti := func() any {
		_, claims := decodeMinted(t, iss.Mint(t, authtest.TokenOpts{}))
		return claims["jti"]
	}
	if a, b := jti(), jti(); a == b {
		t.Fatalf("two tokens share jti %v", a)
	}

	clients := []struct {
		name string
		opts authtest.TokenOpts
		want map[string]any
	}{
		{"default", authtest.TokenOpts{Kind: authtest.IDToken},
			map[string]any{"client_id": "authtest-client", "azp": "authtest-client"}},
		{"access token", authtest.TokenOpts{ClientID: "panel-1"},
			map[string]any{"client_id": "panel-1"}},
		{"ID token", authtest.TokenOpts{Kind: authtest.IDToken, ClientID: "panel-1"},
			map[string]any{"client_id": "panel-1", "azp": "panel-1"}},
	}
	for _, tc := range clients {
		t.Run("client id "+tc.name, func(t *testing.T) {
			_, claims := decodeMinted(t, iss.Mint(t, tc.opts))
			for name, want := range tc.want {
				if claims[name] != want {
					t.Fatalf("%s = %v, want %v", name, claims[name], want)
				}
			}
		})
	}
}

func TestVerifyRejectsIDToken(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "panel-1", "", "app-1")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	accessExtra := map[string]any{"jti": "312345678901234567", "nbf": time.Now()}
	cases := []struct {
		name  string
		kind  authtest.Kind
		typ   string
		extra map[string]any
		aud   []string
		ok    bool
	}{
		{"panel ID token", authtest.IDToken, "", nil, []string{"panel-1"}, false},
		{"app ID token", authtest.IDToken, "", nil, []string{"app-1"}, false},
		{"panel access token", authtest.AccessToken, "", nil, []string{"panel-1"}, true},
		{"app access token", authtest.AccessToken, "", nil, []string{"app-1"}, true},
		// typ is JWT on both kinds and is not consulted.
		{"ID token with typ at+jwt", authtest.IDToken, "at+jwt", nil, []string{"app-1"}, false},
		{"access token with typ at+jwt", authtest.AccessToken, "at+jwt", nil, []string{"app-1"}, true},
		// Claims of both kinds: refused.
		{"ID token with jti and nbf", authtest.IDToken, "", accessExtra, []string{"app-1"}, false},
		{"access token with azp", authtest.AccessToken, "", map[string]any{"azp": "app-1"}, []string{"app-1"}, false},
		// Refused for its kind before the audience check, whose error
		// carries the aud values.
		{"ID token for another audience", authtest.IDToken, "", nil, []string{"other-client"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{
				Kind: tc.kind, Type: tc.typ, Extra: tc.extra, Audience: tc.aud,
				Subject: "user-7", Roles: []string{"admin"},
			}))
			if tc.ok {
				if err != nil {
					t.Fatalf("Verify: %v", err)
				}
				if claims.Subject != "user-7" || !claims.IsAdmin() {
					t.Fatalf("claims = %+v, want user-7 with admin", claims)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted, want refused")
			}
			if !strings.HasPrefix(err.Error(), "token is not an access token: ") {
				t.Fatalf("error = %q, want the token kind refusal", err)
			}
		})
	}
}

// Fail closed: every measured access token of both clients carries jti and
// nbf (measured 2026-12-09), and no service-user token
// calls this API, so a token with neither kind's claims is refused.
func TestVerifyBareTokenRejected(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "panel-1", "", "app-1")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	_, err = v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{Kind: authtest.Bare, Audience: []string{"panel-1"}}))
	if err == nil || !strings.Contains(err.Error(), "not an access token") {
		t.Fatalf("Verify = %v, want the token kind refusal", err)
	}
}

// projectAud is the aud of every token of the project's clients: both client
// ids and the project id (Zitadel v4.22.1).
var projectAud = []string{"panel-1", "app-1", "project-1"}

// newProjectVerifier is configured as in production: web panel, Android app
// and project.
func newProjectVerifier(t *testing.T, iss *authtest.Issuer) *auth.Verifier {
	t.Helper()
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "panel-1", "project-1", "app-1")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	return v
}

// flatRoles is the flat roles claim with the given role keys, for Extra:
// TokenOpts puts Roles in one claim only.
func flatRoles(roles ...string) map[string]any {
	m := map[string]any{}
	for _, r := range roles {
		m[r] = map[string]any{"326000000000000001": "example.zitadel.cloud"}
	}
	return map[string]any{auth.RolesClaim: m}
}

// With a project id configured, admin in the flat roles claim alone does not
// make the caller admin.
func TestFlatAdminRoleIsIgnoredWhenProjectIDIsSet(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newProjectVerifier(t, iss)
	claims, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{
		Audience: projectAud, ClientID: "panel-1", Roles: []string{"admin"},
	}))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if len(claims.Roles) != 0 {
		t.Fatalf("roles = %v, want none", claims.Roles)
	}
}

// The project-keyed admin role makes the caller admin, alone or next to the
// flat claim (the shape of both clients' tokens).
func TestProjectKeyedAdminRoleGrantsAdmin(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newProjectVerifier(t, iss)
	for _, client := range []string{"panel-1", "app-1"} {
		for name, extra := range map[string]map[string]any{
			"keyed claim only": nil,
			"both claims":      flatRoles("admin"),
		} {
			t.Run(client+" "+name, func(t *testing.T) {
				claims, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{
					Audience: projectAud, ClientID: client,
					Roles: []string{"admin"}, RolesProject: "project-1", Extra: extra,
				}))
				if err != nil {
					t.Fatalf("Verify: %v", err)
				}
				if !claims.IsAdmin() {
					t.Fatalf("roles = %v, want admin", claims.Roles)
				}
			})
		}
	}
}

// A role granted in another project of the instance arrives keyed by that
// project's id and in the flat claim, which does not name the project; it
// does not make the caller admin here.
func TestRoleKeyedToAnotherProjectIsIgnored(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v := newProjectVerifier(t, iss)
	claims, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{
		Audience: projectAud, ClientID: "panel-1",
		Roles: []string{"admin"}, RolesProject: "project-2", Extra: flatRoles("admin"),
	}))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if len(claims.Roles) != 0 {
		t.Fatalf("roles = %v, want none", claims.Roles)
	}
}

// With a project id configured, a client_id must be the web panel's or the
// Android app's; the project id is an audience, not a client. The error
// never quotes the value.
func TestForeignClientIDIsRejected(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cases := []struct {
		name   string
		app    string // Android app client id configured
		client any
		ok     bool
	}{
		{"panel", "app-1", "panel-1", true},
		{"app", "app-1", "app-1", true},
		{"client of another project", "app-1", "other-client", false},
		{"project id", "app-1", "project-1", false},
		{"empty", "app-1", "", false},
		{"empty, app not configured", "", "", false},
		{"number", "app-1", 42, false},
		{"list", "app-1", []string{"panel-1"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := auth.NewVerifier(context.Background(), iss.URL(), "panel-1", "project-1", tc.app)
			if err != nil {
				t.Fatalf("NewVerifier: %v", err)
			}
			_, err = v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{
				Audience: projectAud, Extra: map[string]any{"client_id": tc.client},
			}))
			if tc.ok {
				if err != nil {
					t.Fatalf("Verify: %v", err)
				}
				return
			}
			if err == nil || err.Error() != "token client_id is not an accepted client" {
				t.Fatalf("Verify = %v, want the client refusal", err)
			}
		})
	}

	// No client configured (only DEV_MODE loads this): every client_id is
	// foreign.
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "project-1")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	_, err = v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{Audience: projectAud, ClientID: "panel-1"}))
	if err == nil || err.Error() != "token client_id is not an accepted client" {
		t.Fatalf("Verify without a configured client = %v, want the client refusal", err)
	}
}

// An access token without client_id passes the client check, also when no
// client is configured, and its project-keyed role counts.
func TestTokenWithoutClientIDIsAccepted(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cases := []struct {
		name, client, app string
	}{
		{"panel, app and project", "panel-1", "app-1"},
		{"project only", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := auth.NewVerifier(context.Background(), iss.URL(), tc.client, "project-1", tc.app)
			if err != nil {
				t.Fatalf("NewVerifier: %v", err)
			}
			claims, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{
				Audience: []string{"project-1"}, OmitClientID: true,
				Roles: []string{"admin"}, RolesProject: "project-1",
			}))
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if !claims.IsAdmin() {
				t.Fatalf("roles = %v, want admin", claims.Roles)
			}
		})
	}
}

// Without a project id (dev) the flat claim grants roles and client_id is
// not checked.
func TestFlatClaimStillWorksWithoutProjectID(t *testing.T) {
	iss := authtest.NewIssuer(t)
	cases := []struct {
		name, client, app string
		aud               []string
	}{
		{"nothing configured", "", "", nil},
		{"panel and app", "panel-1", "app-1", []string{"panel-1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := auth.NewVerifier(context.Background(), iss.URL(), tc.client, "", tc.app)
			if err != nil {
				t.Fatalf("NewVerifier: %v", err)
			}
			claims, err := v.Verify(context.Background(), iss.Mint(t, authtest.TokenOpts{
				Audience: tc.aud, ClientID: "other-client", Roles: []string{"admin"},
			}))
			if err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if !claims.IsAdmin() {
				t.Fatalf("roles = %v, want admin", claims.Roles)
			}
		})
	}
}

// The kind is read from claims under the issuer's signature: an ID token
// rewritten into the access shape without re-signing fails the signature.
func TestVerifyIDTokenRewrittenAsAccessRejected(t *testing.T) {
	iss := authtest.NewIssuer(t)
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "panel-1", "", "app-1")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	parts := strings.Split(iss.Mint(t, authtest.TokenOpts{Kind: authtest.IDToken, Audience: []string{"app-1"}}), ".")
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	for _, name := range []string{"amr", "at_hash", "auth_time", "azp", "sid"} {
		delete(claims, name)
	}
	claims["jti"] = "312345678901234567"
	claims["nbf"] = claims["iat"]
	payload, err = json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	parts[1] = base64.RawURLEncoding.EncodeToString(payload)

	_, err = v.Verify(context.Background(), strings.Join(parts, "."))
	if err == nil || !strings.HasPrefix(err.Error(), "token invalid: ") {
		t.Fatalf("Verify = %v, want a signature failure", err)
	}
}

// An ID-shaped token signed by a key the issuer does not publish is refused
// for its signature, not for its kind: the kind is judged only on a signed
// token, so a forged ID token is never logged as a replayed one.
func TestVerifyForgedIDTokenRefusedForSignature(t *testing.T) {
	iss := authtest.NewIssuer(t)
	other := authtest.NewIssuer(t)
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "app-1", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	tok := other.Mint(t, authtest.TokenOpts{Kind: authtest.IDToken, Issuer: iss.URL(), Audience: []string{"app-1"}})
	_, err = v.Verify(context.Background(), tok)
	if err == nil || !strings.HasPrefix(err.Error(), "token invalid: ") {
		t.Fatalf("Verify = %v, want a signature failure (token invalid: …)", err)
	}
}

// While the JWKS cache is empty (the issuer fails), only a token that names a
// key makes Verify fetch the JWKS; malformed tokens do not reach the issuer.
func TestVerifyEmptyCacheFetchesOnlyForKeyedTokens(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	v, err := auth.NewVerifier(context.Background(), srv.URL, "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	// The registration's background fetch.
	for deadline := time.Now().Add(2 * time.Second); hits.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("no background JWKS fetch within 2 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	base := hits.Load()

	for _, raw := range []string{"", "garbage", "a.b.c", "eyJhbGciOiJub25lIn0.e30."} {
		if _, err := v.Verify(context.Background(), raw); err == nil {
			t.Fatalf("Verify(%q) accepted", raw)
		}
	}
	if got := hits.Load() - base; got != 0 {
		t.Fatalf("malformed tokens fetched the JWKS %d times, want 0", got)
	}

	tok := authtest.NewIssuer(t).Mint(t, authtest.TokenOpts{Issuer: srv.URL})
	if _, err := v.Verify(context.Background(), tok); err == nil {
		t.Fatal("accepted without a JWKS")
	}
	if hits.Load() == base {
		t.Fatal("a token naming a key did not fetch the JWKS")
	}
}

// Fifty keyed tokens arrive while the cache is empty and the issuer holds
// every JWKS request open; a third of the requests give up after 100 ms.
// Once the issuer answers, the waiting requests verify, the issuer saw only a
// few requests, and the cache still refreshes: a rotated key verifies within
// 5 s.
func TestVerifyConcurrentFetchesOnEmptyCacheThenRotation(t *testing.T) {
	iss := authtest.NewIssuer(t)
	hold := make(chan struct{})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
		resp, err := http.Get(iss.URL() + "/oauth/v2/keys")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	v, err := auth.NewVerifier(ctx, srv.URL, "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	tok := iss.Mint(t, authtest.TokenOpts{Issuer: srv.URL})

	const n = 50
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rctx, rcancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer rcancel()
			if i%3 == 0 {
				time.AfterFunc(100*time.Millisecond, rcancel)
			}
			_, errs[i] = v.Verify(rctx, tok)
		}()
	}
	time.Sleep(500 * time.Millisecond)
	close(hold)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(25 * time.Second):
		t.Fatal("concurrent verifications did not return within 25 s")
	}
	for i, err := range errs {
		if i%3 != 0 && err != nil {
			t.Errorf("request %d (not cancelled): %v", i, err)
		}
	}

	iss.Rotate(t)
	rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer rcancel()
	if _, err := v.Verify(rctx, iss.Mint(t, authtest.TokenOpts{Issuer: srv.URL})); err != nil {
		t.Fatalf("token of the rotated key: %v", err)
	}
	if h := hits.Load(); h > 4 {
		t.Fatalf("the issuer got %d JWKS requests, want at most 4", h)
	}
}

// While the cache is empty and the issuer fails, keyed tokens start at most
// one JWKS fetch per gap; the others fail without reaching the issuer.
func TestVerifyEmptyCacheFetchGap(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	v, err := auth.NewVerifier(context.Background(), srv.URL, "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Second); hits.Load() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("no background JWKS fetch within 2 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	base := hits.Load()

	tok := authtest.NewIssuer(t).Mint(t, authtest.TokenOpts{Issuer: srv.URL})
	for range 10 {
		if _, err := v.Verify(context.Background(), tok); err == nil {
			t.Fatal("accepted without a JWKS")
		}
	}
	if got := hits.Load() - base; got != 1 {
		t.Fatalf("10 keyed tokens within the gap fetched the JWKS %d times, want 1", got)
	}
}
