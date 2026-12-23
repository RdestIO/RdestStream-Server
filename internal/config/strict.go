package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

// MinSecretLen is the shortest PLAYBACK_SECRET, ADMIN_TOKEN and
// MEDIAMTX_HOOK_SECRET that ValidateStrict accepts, in characters.
const MinSecretLen = 32

// lettersAndDigits reports whether s holds only ASCII letters and digits.
func lettersAndDigits(s string) bool {
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// placeholderSecrets are the example values of the shipped env files. A
// secret that starts with one of them, in any case, is a placeholder.
var placeholderSecrets = []string{"change-me-admin", "change-me-viewer", "change-me-playback-secret", "CHANGE-ME"}

// ValidateStrict rejects configuration that is unsafe outside local
// development: PLAYBACK_SECRET, or a non-empty ADMIN_TOKEN or
// MEDIAMTX_HOOK_SECRET, that is a placeholder or shorter than MinSecretLen;
// a MEDIAMTX_HOOK_SECRET with anything but letters and digits; a DB_URL that pgx cannot parse
// or whose password is a placeholder (no password at all is valid:
// certificate or trust auth); ZITADEL_ISSUER without ZITADEL_CLIENT_ID or
// ZITADEL_PROJECT_ID; a TRUSTED_PROXIES entry that is neither an address, a
// prefix nor a host name. The error
// lists every violation, one line per variable, and never quotes a value.
// Load calls it unless DEV_MODE is true.
func (c *Config) ValidateStrict() error {
	var errs []error
	reject := func(name, problem string) {
		errs = append(errs, fmt.Errorf("%s: %s", name, problem))
	}

	switch pw, ok := dbURLPassword(c.DBURL); {
	case !ok:
		reject("DB_URL", "cannot be parsed")
	case isPlaceholder(pw):
		reject("DB_URL", "placeholder password")
	}
	if c.AdminToken != "" { // empty disables the static token
		if p := secretProblem(c.AdminToken); p != "" {
			reject("ADMIN_TOKEN", p+"; leave it empty to disable the static token")
		}
	}
	if c.MediaMTXHookSecret != "" { // empty leaves the hook open on the compose network
		// It goes unescaped into the userinfo of MediaMTX's authHTTPAddress
		// (compose.yaml), and Compose interpolates $ in .env.
		if p := secretProblem(c.MediaMTXHookSecret); p != "" {
			reject("MEDIAMTX_HOOK_SECRET", p)
		} else if !lettersAndDigits(c.MediaMTXHookSecret) {
			reject("MEDIAMTX_HOOK_SECRET", "letters and digits only")
		}
	}
	if c.ZitadelIssuer != "" {
		if c.ZitadelClientID == "" {
			reject("ZITADEL_CLIENT_ID", "required when ZITADEL_ISSUER is set")
		}
		if c.ZitadelProjectID == "" {
			reject("ZITADEL_PROJECT_ID", "required when ZITADEL_ISSUER is set")
		}
	}
	if p := secretProblem(c.PlaybackSecret); p != "" {
		reject("PLAYBACK_SECRET", p)
	}
	// Syntax only: a host name that does not resolve yet is valid.
	if _, _, err := ParseTrustedProxies(c.TrustedProxies); err != nil {
		reject("TRUSTED_PROXIES", err.Error())
	}

	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("unsafe configuration:\n%w", errors.Join(errs...))
}

// secretProblem describes why s is not an acceptable secret; "" when it is.
func secretProblem(s string) string {
	switch {
	case isPlaceholder(s):
		return "placeholder value"
	case utf8.RuneCountInString(s) < MinSecretLen:
		return fmt.Sprintf("shorter than %d characters", MinSecretLen)
	}
	return ""
}

func isPlaceholder(s string) bool {
	for _, p := range placeholderSecrets {
		if len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
			return true
		}
	}
	return false
}

// pgEnvMu serialises dbURLPassword's temporary changes to the environment.
var pgEnvMu sync.Mutex

// dbURLPassword returns the password pgx takes from dbURL, in URL or
// keyword/value form, as pgx parses it for the store; false when pgx cannot
// parse dbURL. A service or passfile that dbURL names itself counts as part
// of dbURL. pgx's other password sources are switched off while it parses:
// PGPASSWORD and PGSERVICE are unset and PGPASSFILE (which replaces the
// ~/.pgpass default) points at an empty file. The environment is restored
// before returning; Load runs before anything else reads it.
func dbURLPassword(dbURL string) (string, bool) {
	pgEnvMu.Lock()
	defer pgEnvMu.Unlock()
	for k, v := range map[string]string{"PGPASSWORD": "", "PGSERVICE": "", "PGPASSFILE": os.DevNull} {
		old, had := os.LookupEnv(k)
		if v == "" {
			_ = os.Unsetenv(k)
		} else {
			_ = os.Setenv(k, v)
		}
		defer func() {
			if had {
				_ = os.Setenv(k, old)
			} else {
				_ = os.Unsetenv(k)
			}
		}()
	}
	cfg, err := pgconn.ParseConfig(dbURL)
	if err != nil {
		return "", false
	}
	return cfg.Password, true
}
