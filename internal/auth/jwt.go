package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jwx-go/jwkfetch/v4"
	"github.com/lestrrat-go/httprc/v3"
	"github.com/lestrrat-go/jwx/v4/jwk"
	"github.com/lestrrat-go/jwx/v4/jws"
	"github.com/lestrrat-go/jwx/v4/jwt"
)

// RolesClaim is Zitadel's flat claim carrying project role grants; it does
// not name the project that granted them. Its value is a map whose keys are
// role names (values map org IDs to org domains). The project-keyed claim
// urn:zitadel:iam:org:project:<project id>:roles has the same shape.
const RolesClaim = "urn:zitadel:iam:org:project:roles"

// AdminRole is the Zitadel project role that grants admin access.
const AdminRole = "admin"

// StaticAdminSubject is the subject of the static ADMIN_TOKEN identity.
// Verify refuses a token with this subject, so no Zitadel account can pass
// for that identity.
const StaticAdminSubject = "static-admin"

// Claims is the subset of a verified access token the API layer needs.
// StaticAdmin is set only for the ADMIN_TOKEN identity, never by Verify.
type Claims struct {
	Subject     string
	Roles       map[string]bool
	StaticAdmin bool
}

// IsAdmin reports whether the token carries the admin project role.
func (c Claims) IsAdmin() bool { return c.Roles[AdminRole] }

// Verifier validates Zitadel RS256 access tokens against the issuer's JWKS
// and refuses ID tokens (checkTokenKind). Keys are cached and refreshed in the
// background; an unknown key ID triggers one rate-limited forced refresh (key
// rotation).
type Verifier struct {
	issuer    string
	jwksURL   string
	audiences []string // accepted aud values; empty = check skipped
	clients   []string // accepted client_id values; checked only when projectID is set
	projectID string

	cache *jwkfetch.Cache
	keys  jwk.Set         // live read-only view of the cached JWKS; empty until the first fetch succeeds
	life  context.Context // the cache's lifetime; JWKS fetches run on it, never on a request's context

	// At most one JWKS fetch runs at a time (fetchJWKS); a caller that finds
	// one running waits for it instead of starting another.
	mu           sync.Mutex
	inflight     *jwksFetch
	lastEmpty    time.Time     // start of the last fetch made while the cache was empty
	emptyEvery   time.Duration // minimum gap between such fetches
	lastForced   time.Time     // start of the last refresh for an unknown kid
	forceEvery   time.Duration // minimum gap between such refreshes
	fetchTimeout time.Duration // above jwkfetch's 30 s HTTP timeout, so the worker's fetch ends first
	skew         time.Duration
}

// jwksFetch is one JWKS fetch; err is set before done is closed.
type jwksFetch struct {
	done chan struct{}
	err  error
}

// errFetchTooSoon refuses a JWKS fetch inside the minimum gap.
var errFetchTooSoon = errors.New("jwks fetch attempted too recently")

// NewVerifier builds a Verifier for the given issuer. The non-empty values
// among clientID (the web panel), projectID and extraClientIDs (e.g. the
// Android app's Native client id) are accepted audiences; if all are empty
// the audience check is skipped (dev). The non-empty values among clientID
// and extraClientIDs are the accepted clients; projectID is not one. A
// non-empty projectID enables the client check and selects the project-keyed
// roles claim instead of the flat one (Verify).
// The first JWKS fetch runs in the background and is retried on use, so an
// unreachable issuer does not prevent server startup. JWKS fetches run on
// ctx, not on the context of the request that needs them; the cache and its
// fetches stop when ctx is done.
func NewVerifier(ctx context.Context, issuer, clientID, projectID string, extraClientIDs ...string) (*Verifier, error) {
	jwksURL := strings.TrimSuffix(issuer, "/") + "/oauth/v2/keys"
	cache, err := jwkfetch.NewCache(ctx, httprc.NewClient())
	if err != nil {
		return nil, fmt.Errorf("start jwks cache: %w", err)
	}
	if err := cache.Register(ctx, jwksURL,
		jwkfetch.WithMinInterval(5*time.Minute),
		jwkfetch.WithWaitReady(false),
	); err != nil {
		return nil, fmt.Errorf("register jwks url: %w", err)
	}
	keys, err := cache.CachedSet(jwksURL)
	if err != nil {
		return nil, fmt.Errorf("jwks cached set: %w", err)
	}
	var clients []string
	for _, c := range append([]string{clientID}, extraClientIDs...) {
		if c != "" {
			clients = append(clients, c)
		}
	}
	audiences := slices.Clone(clients)
	if projectID != "" {
		audiences = append(audiences, projectID)
	}
	return &Verifier{
		issuer:       issuer,
		jwksURL:      jwksURL,
		audiences:    audiences,
		clients:      clients,
		projectID:    projectID,
		cache:        cache,
		keys:         keys,
		life:         ctx,
		emptyEvery:   5 * time.Second,
		forceEvery:   time.Minute,
		fetchTimeout: 35 * time.Second,
		skew:         30 * time.Second,
	}, nil
}

// Verify accepts raw only if, in this order:
//   - it is a JWT signed by a key of the issuer's JWKS, with matching iss and
//     valid exp/iat/nbf;
//   - it is an access token (checkTokenKind: jti and nbf present, no ID-token
//     claim, azp included); the kind is checked only on a signed token, so
//     its claims come from the issuer;
//   - its aud contains an accepted audience, unless none is configured;
//   - when a project id is configured, its client_id, if present, is a string
//     naming an accepted client (web panel, Android app). A token without
//     client_id passes this rule, and without a project id it is skipped.
//
// The roles come from the claim keyed by the configured project id, or from
// the flat RolesClaim when no project id is configured.
func (v *Verifier) Verify(ctx context.Context, raw string) (Claims, error) {
	tok, err := v.parse(ctx, raw)
	if err != nil {
		// The signing key may have rotated: force one JWKS refresh
		// (rate-limited) and retry if the token's kid is not cached.
		if v.refreshForUnknownKID(ctx, raw) {
			tok, err = v.parse(ctx, raw)
		}
		if err != nil {
			return Claims{}, fmt.Errorf("token invalid: %w", err)
		}
	}

	if err := checkTokenKind(tok); err != nil {
		return Claims{}, err
	}

	aud, _ := tok.Audience()
	if len(v.audiences) > 0 && !audienceMatches(aud, v.audiences) {
		return Claims{}, fmt.Errorf("token audience %v does not include an accepted client or project id", aud)
	}

	if v.projectID != "" && !v.clientAccepted(tok) {
		return Claims{}, errors.New("token client_id is not an accepted client")
	}

	sub, _ := tok.Subject()
	if sub == "" || sub == StaticAdminSubject {
		return Claims{}, fmt.Errorf("token subject %q is not accepted", sub)
	}
	claims := Claims{Subject: sub, Roles: map[string]bool{}}
	// The panel's and the app's tokens carry the same roles twice: in the
	// flat RolesClaim and keyed by project id (Zitadel v4.22.1). The flat
	// claim does not name the granting project, so with a project configured
	// only that project's keyed claim counts: a role granted in another
	// project of the same instance never applies here.
	rolesClaim := RolesClaim
	if v.projectID != "" {
		rolesClaim = "urn:zitadel:iam:org:project:" + v.projectID + ":roles"
	}
	addRoles(claims.Roles, tok, rolesClaim)
	return claims, nil
}

// clientAccepted reports whether tok has no client_id claim or one that is a
// string naming an accepted client.
func (v *Verifier) clientAccepted(tok jwt.Token) bool {
	c, ok := tok.Field("client_id")
	if !ok {
		return true
	}
	id, ok := c.(string)
	return ok && slices.Contains(v.clients, id)
}

// addRoles merges the role names from a Zitadel roles claim (a map keyed by
// role name) into dst.
func addRoles(dst map[string]bool, tok jwt.Token, claim string) {
	rc, ok := tok.Field(claim)
	if !ok {
		return
	}
	if m, ok := rc.(map[string]any); ok {
		for role := range m {
			dst[role] = true
		}
	}
}

func (v *Verifier) parse(ctx context.Context, raw string) (jwt.Token, error) {
	set, err := v.keySet(ctx, raw)
	if err != nil {
		return nil, err
	}
	return jwt.Parse([]byte(raw),
		jwt.WithContext(ctx),
		jwt.WithKeySet(set),
		jwt.WithValidate(true),
		jwt.WithIssuer(v.issuer),
		jwt.WithAcceptableSkew(v.skew),
	)
}

// keySet returns the cached JWKS. Until the first fetch has succeeded (the
// issuer was slow or unreachable so far) a token that names a key waits for a
// JWKS fetch (at most one every emptyEvery); any other token gets the empty
// set and fails without reaching the issuer.
func (v *Verifier) keySet(ctx context.Context, raw string) (jwk.Set, error) {
	if v.keys.Len() > 0 || tokenKeyID(raw) == "" {
		return v.keys, nil
	}
	if err := v.fetchJWKS(ctx, &v.lastEmpty, v.emptyEvery); err != nil {
		return nil, fmt.Errorf("fetch jwks: %w", err)
	}
	return v.keys, nil
}

// fetchJWKS waits for the JWKS fetch in flight or, when none runs and the
// previous one recorded in *last started at least every ago, starts one. The
// fetch runs on v.life with fetchTimeout, so a caller whose ctx ends stops
// waiting without ending the fetch for the others. *last is guarded by v.mu.
func (v *Verifier) fetchJWKS(ctx context.Context, last *time.Time, every time.Duration) error {
	v.mu.Lock()
	f := v.inflight
	if f == nil {
		if time.Since(*last) < every {
			v.mu.Unlock()
			return errFetchTooSoon
		}
		*last = time.Now()
		f = &jwksFetch{done: make(chan struct{})}
		v.inflight = f
		go v.runFetch(f)
	}
	v.mu.Unlock()
	select {
	case <-f.done:
		return f.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (v *Verifier) runFetch(f *jwksFetch) {
	ctx, cancel := context.WithTimeout(v.life, v.fetchTimeout)
	defer cancel()
	_, f.err = v.cache.Refresh(ctx, v.jwksURL)
	v.mu.Lock()
	v.inflight = nil
	v.mu.Unlock()
	close(f.done)
}

// refreshForUnknownKID refreshes the JWKS when the token references a key ID
// absent from the cached set. Returns true if a refresh succeeded and a retry
// makes sense. On a populated cache refreshes start at most once per
// forceEvery, to keep garbage tokens from hammering the issuer; on an empty
// cache the keySet gap applies.
func (v *Verifier) refreshForUnknownKID(ctx context.Context, raw string) bool {
	kid := tokenKeyID(raw)
	if kid == "" {
		return false
	}
	if _, found := v.keys.LookupKeyID(kid); found {
		return false // key is known; the failure was not a kid miss
	}
	last, every := &v.lastForced, v.forceEvery
	if v.keys.Len() == 0 {
		last, every = &v.lastEmpty, v.emptyEvery
	}
	return v.fetchJWKS(ctx, last, every) == nil
}

// tokenKeyID returns the key ID of raw's first signature, or "" when raw is
// not a JWS or names no key.
func tokenKeyID(raw string) string {
	msg, err := jws.ParseString(raw)
	if err != nil || len(msg.Signatures()) == 0 {
		return ""
	}
	kid, _ := msg.Signatures()[0].ProtectedHeaders().KeyID()
	return kid
}

// audienceMatches reports whether aud contains one of the accepted values
// (all non-empty; NewVerifier filters empty ones out).
func audienceMatches(aud, accepted []string) bool {
	for _, a := range aud {
		for _, want := range accepted {
			if a == want {
				return true
			}
		}
	}
	return false
}
