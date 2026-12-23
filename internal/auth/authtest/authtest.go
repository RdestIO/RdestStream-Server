// Package authtest provides an in-process fake Zitadel issuer for tests:
// an httptest server exposing a JWKS at /oauth/v2/keys plus helpers to mint
// RS256 access and ID tokens signed with the corresponding private key.
package authtest

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/lestrrat-go/jwx/v4/jwa"
	"github.com/lestrrat-go/jwx/v4/jwk"
	"github.com/lestrrat-go/jwx/v4/jws"
	"github.com/lestrrat-go/jwx/v4/jwt"
)

// RolesClaim mirrors auth.RolesClaim (kept literal to avoid an import cycle).
const RolesClaim = "urn:zitadel:iam:org:project:roles"

// Issuer is a fake OIDC issuer serving a JWKS over HTTP.
type Issuer struct {
	srv *httptest.Server

	mu  sync.Mutex
	key jwk.Key // current private key
	set jwk.Set // published public set
	seq int
}

// NewIssuer starts the fake issuer with a fresh RSA key. It is closed
// automatically at test cleanup.
func NewIssuer(t *testing.T) *Issuer {
	t.Helper()
	i := &Issuer{}
	i.rotate(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/v2/keys", func(w http.ResponseWriter, _ *http.Request) {
		i.mu.Lock()
		defer i.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(i.set)
	})
	i.srv = httptest.NewServer(mux)
	t.Cleanup(i.srv.Close)
	return i
}

// URL returns the issuer URL (used both as `iss` and to derive the JWKS URL).
func (i *Issuer) URL() string { return i.srv.URL }

// Rotate replaces the signing key with a fresh one (new kid) and publishes
// only the new public key, simulating a Zitadel key rotation.
func (i *Issuer) Rotate(t *testing.T) {
	t.Helper()
	i.rotate(t)
}

func (i *Issuer) rotate(t *testing.T) {
	t.Helper()
	raw, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	key, err := jwk.Import[jwk.Key](raw)
	if err != nil {
		t.Fatalf("jwk from raw: %v", err)
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.seq++
	if err := key.Set(jwk.KeyIDKey, fmt.Sprintf("test-key-%d", i.seq)); err != nil {
		t.Fatalf("set kid: %v", err)
	}
	if err := key.Set(jwk.AlgorithmKey, jwa.RS256()); err != nil {
		t.Fatalf("set alg: %v", err)
	}
	pub, err := jwk.PublicKeyOf(key)
	if err != nil {
		t.Fatalf("public key: %v", err)
	}
	set := jwk.NewSet()
	if err := set.AddKey(pub); err != nil {
		t.Fatalf("add key: %v", err)
	}
	i.key = key
	i.set = set
}

// Kind selects the claim names of a minted token. AccessToken and IDToken
// mirror Zitadel's tokens of the web panel and the Android app (identical
// names for both clients, measured on 2026-12-09).
type Kind int

const (
	// AccessToken: aud client_id exp groups iat iss jti nbf sub, header typ JWT.
	AccessToken Kind = iota
	// IDToken: amr at_hash aud auth_time azp client_id exp groups iat iss sid
	// sub, header typ JWT.
	IDToken
	// Bare: aud exp iat iss sub, no typ header.
	Bare
)

// clientID is the default client_id (and azp) of minted tokens.
const clientID = "authtest-client"

// TokenOpts controls the minted token. Zero values get sensible defaults:
// an access token, iss = issuer URL, sub = "user-1", iat = nbf = now,
// exp = now + 1h, a random jti.
type TokenOpts struct {
	Kind     Kind
	Type     string // JOSE typ header; empty = the kind's own
	Issuer   string
	Subject  string
	Audience []string // empty = no aud claim
	Roles    []string // keys of the Zitadel roles claim; empty = no claim
	// RolesProject, when set, puts Roles in the project-keyed claim
	// urn:zitadel:iam:org:project:<RolesProject>:roles instead of RolesClaim.
	RolesProject string
	// ClientID is the client_id of an AccessToken or IDToken and an
	// IDToken's azp; empty = "authtest-client". OmitClientID leaves
	// client_id out (an IDToken keeps azp).
	ClientID     string
	OmitClientID bool
	IssuedAt     time.Time
	Expires      time.Time
	Extra        map[string]any // claims set last, over the kind's own
}

// Mint returns a signed RS256 token built from o.
func (i *Issuer) Mint(t *testing.T, o TokenOpts) string {
	t.Helper()
	if o.Issuer == "" {
		o.Issuer = i.srv.URL
	}
	if o.Subject == "" {
		o.Subject = "user-1"
	}
	if o.IssuedAt.IsZero() {
		o.IssuedAt = time.Now()
	}
	if o.Expires.IsZero() {
		o.Expires = time.Now().Add(time.Hour)
	}
	b := jwt.NewBuilder().
		Issuer(o.Issuer).
		Subject(o.Subject).
		IssuedAt(o.IssuedAt).
		Expiration(o.Expires)
	if len(o.Audience) > 0 {
		b = b.Audience(o.Audience)
	}
	client := o.ClientID
	if client == "" {
		client = clientID
	}
	switch o.Kind {
	case AccessToken:
		b = b.JwtID(randomID(t)).
			NotBefore(o.IssuedAt).
			Claim("groups", []string{})
	case IDToken:
		b = b.Claim("amr", []string{"pwd"}).
			Claim("at_hash", randomID(t)).
			Claim("auth_time", o.IssuedAt.Unix()).
			Claim("azp", client).
			Claim("groups", []string{}).
			Claim("sid", randomID(t))
	}
	if o.Kind != Bare && !o.OmitClientID {
		b = b.Claim("client_id", client)
	}
	if len(o.Roles) > 0 {
		roles := map[string]any{}
		for _, r := range o.Roles {
			roles[r] = map[string]any{"326000000000000001": "example.zitadel.cloud"}
		}
		claim := RolesClaim
		if o.RolesProject != "" {
			claim = "urn:zitadel:iam:org:project:" + o.RolesProject + ":roles"
		}
		b = b.Claim(claim, roles)
	}
	for name, value := range o.Extra {
		b = b.Claim(name, value)
	}
	tok, err := b.Build()
	if err != nil {
		t.Fatalf("build token: %v", err)
	}
	payload, err := json.Marshal(tok)
	if err != nil {
		t.Fatalf("marshal token: %v", err)
	}
	typ := o.Type
	if typ == "" && o.Kind != Bare {
		typ = "JWT"
	}
	hdrs := jws.NewHeaders()
	if typ != "" {
		if err := hdrs.Set(jws.TypeKey, typ); err != nil {
			t.Fatalf("set typ: %v", err)
		}
	}
	i.mu.Lock()
	key := i.key
	i.mu.Unlock()
	// jws.Sign, not jwt.Sign: jwt.Sign adds typ JWT, which Bare must lack.
	signed, err := jws.Sign(payload, jws.WithKey(jwa.RS256(), key, jws.WithProtectedHeaders(hdrs)))
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return string(signed)
}

func randomID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("random id: %v", err)
	}
	return hex.EncodeToString(b)
}
