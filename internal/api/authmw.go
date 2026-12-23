package api

import (
	"context"
	"net/http"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

// TokenVerifier validates a bearer token and returns its claims. Implemented
// by *auth.Verifier; nil when Zitadel is not configured.
type TokenVerifier interface {
	Verify(ctx context.Context, raw string) (auth.Claims, error)
}

// ctxKey is the private type for request-context keys of this package.
type ctxKey int

// claimsKey stores the auth.Claims of the authenticated caller.
const claimsKey ctxKey = iota

// claimsFrom returns the claims stored by requireUser/requireAdmin.
func claimsFrom(ctx context.Context) auth.Claims {
	c, _ := ctx.Value(claimsKey).(auth.Claims)
	return c
}

// authenticate resolves the bearer token to claims. The static ADMIN_TOKEN
// (when configured) acts as an admin identity so existing curl workflows and
// userless E2E keep working; otherwise the token must be a valid Zitadel JWT.
func (s *server) authenticate(r *http.Request) (auth.Claims, bool) {
	token, ok := bearerToken(r)
	if !ok {
		return auth.Claims{}, false
	}
	if s.cfg.AdminToken != "" && constEq(token, s.cfg.AdminToken) {
		return auth.Claims{Subject: auth.StaticAdminSubject, Roles: map[string]bool{auth.AdminRole: true}, StaticAdmin: true}, true
	}
	if s.verifier == nil {
		return auth.Claims{}, false
	}
	claims, err := s.verifier.Verify(r.Context(), token)
	if err != nil {
		s.log.Warn("jwt rejected", "err", err, "remote", clientIP(r))
		return auth.Claims{}, false
	}
	return claims, true
}

// resolveAccess applies the users cache to verified claims, once per
// request: a cached account that is blocked, inactive or deleted is refused
// (401 account_blocked), and the admin role is dropped from the claims when
// the cache knows the account is no admin (users.is_admin_known, set by a
// grants listing or a panel grant/revoke). A sub without a cache row, or
// whose flag nobody asserted, keeps what the token says, unless the sub was
// purged within store.RevokedSubjectHold. Only the ADMIN_TOKEN identity
// (Claims.StaticAdmin, which Verify never sets) is exempt. Writes the error
// response itself when it returns false.
func (s *server) resolveAccess(w http.ResponseWriter, r *http.Request) (auth.Claims, bool) {
	claims, ok := s.authenticate(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "invalid_token", "missing or invalid bearer token")
		return auth.Claims{}, false
	}
	if claims.StaticAdmin {
		return claims, true
	}
	if s.deny.IsBlocked(claims.Subject) {
		writeError(w, http.StatusUnauthorized, "account_blocked", "this account has been deactivated")
		return auth.Claims{}, false
	}
	u, found, err := s.st.GetUser(r.Context(), claims.Subject)
	if err != nil {
		s.internalError(w, "get user access", err)
		return auth.Claims{}, false
	}
	if !found {
		revoked, err := s.st.SubjectRevoked(r.Context(), claims.Subject)
		if err != nil {
			s.internalError(w, "get user revocation", err)
			return auth.Claims{}, false
		}
		if revoked {
			writeError(w, http.StatusUnauthorized, "account_blocked", "this account has been deactivated")
			return auth.Claims{}, false
		}
		return claims, true
	}
	if u.Blocked || u.State != "active" {
		writeError(w, http.StatusUnauthorized, "account_blocked", "this account has been deactivated")
		return auth.Claims{}, false
	}
	if claims.IsAdmin() && u.AdminKnown && !u.IsAdmin {
		roles := make(map[string]bool, len(claims.Roles))
		for k, v := range claims.Roles {
			if k != auth.AdminRole {
				roles[k] = v
			}
		}
		claims.Roles = roles
		// The role may have been granted in Zitadel's console since the last
		// sync; at most one extra sync a minute.
		s.userSync.KickIfStale(time.Minute)
	}
	return claims, true
}

// requireUser admits any authenticated caller (valid Zitadel JWT, or the
// static admin token — admin implies user). Claims, after resolveAccess,
// land in the request context (claimsFrom).
func (s *server) requireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := s.resolveAccess(w, r)
		if !ok {
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), claimsKey, claims)))
	})
}

// requireAdmin admits callers with the Zitadel "admin" project role, unless
// the users cache knows the role was revoked, or the static ADMIN_TOKEN.
// Authenticated non-admins get 403.
func (s *server) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := s.resolveAccess(w, r)
		if !ok {
			return
		}
		if !claims.IsAdmin() {
			writeError(w, http.StatusForbidden, "forbidden", "admin role required")
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), claimsKey, claims)))
	})
}
