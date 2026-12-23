package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/config"
)

// SMTPSettings is the SMTP provider the operator configured.
type SMTPSettings struct {
	Host, Port, User, Password, From, FromName string
	TLS                                        bool
}

// Inputs is what Run provisions.
type Inputs struct {
	PanelOrigin, AuthOrigin, AdminEmail string
	// SMTP is nil when SMTP_HOST is empty; Zitadel's SMTP configuration is
	// then left as it is.
	SMTP *SMTPSettings
	// Lockout holds the wanted lockout counts; see runner.lockoutPolicy.
	Lockout LockoutPolicy
	// UnlockAdmin unlocks a locked first admin.
	UnlockAdmin bool
	// ResetAdminMFA removes the first admin's second factors and passkeys.
	ResetAdminMFA bool
	// ForceMFA forces a second factor at sign-in; see runner.loginPolicy.
	ForceMFA bool
	// Previous is the last result, nil on the first run.
	Previous *config.BootstrapResult
	// Log receives one line per step; nil discards them.
	Log io.Writer
	// Warn receives one line per warning, "bootstrap: warning: …"; nil
	// discards them.
	Warn io.Writer
}

// Readiness polling: the first retry after readyFirstDelay, doubling up to
// readyMaxDelay.
const (
	readyFirstDelay = 100 * time.Millisecond
	readyMaxDelay   = 2 * time.Second
)

// Run waits until Zitadel is ready, provisions it through a and returns
// what the server needs. It prints "<step>: <result>" for every step to
// in.Log, the result being Created, Updated, Unchanged or Skipped, and
// warnings to in.Warn; an error names the step that failed. ctx bounds the
// whole run. Run neither writes
// the bootstrap file nor revokes the sync user's other PATs; the bootstrap
// subcommand does both, in that order, after Run.
func Run(ctx context.Context, a Admin, in Inputs) (config.BootstrapResult, error) {
	res, _, err := run(ctx, a, in)
	return res, err
}

// run is Run that also returns the sync user's ID.
func run(ctx context.Context, a Admin, in Inputs) (config.BootstrapResult, string, error) {
	log := in.Log
	if log == nil {
		log = io.Discard
	}
	orgID, err := waitReady(ctx, a)
	if err != nil {
		return config.BootstrapResult{}, "", err
	}
	r := &runner{a: a, in: in, orgID: orgID}
	// The PAT comes last: a failure in an earlier step then leaves no fresh
	// PAT behind that no result file records.
	steps := []struct {
		name string
		do   func(context.Context) (string, error)
	}{
		{"project " + ProjectName, r.project},
		{"role " + AdminRoleKey, r.role},
		{"app " + WebAppName, r.webApp},
		{"app " + NativeAppName, r.nativeApp},
		{"machine user " + SyncUserName, r.syncUser},
		{"org role " + syncUserRole, r.syncUserOrgRole},
		{"admin grant", r.adminGrant},
		{"admin unlock", r.adminUnlock},
		{"admin second factors", r.adminMFAReset},
		{"lockout policy", r.lockoutPolicy},
		{"login policy", r.loginPolicy},
		{"smtp provider", r.smtpProvider},
		{"smtp password", r.smtpPassword},
		{"sync PAT", r.syncPAT},
	}
	for _, s := range steps {
		res, err := s.do(ctx)
		if err != nil {
			return config.BootstrapResult{}, "", fmt.Errorf("%s: %w", s.name, err)
		}
		fmt.Fprintf(log, "%s: %s\n", s.name, res)
	}
	return config.BootstrapResult{
		Issuer:      in.AuthOrigin,
		ClientID:    r.webClientID,
		AppClientID: r.nativeClientID,
		ProjectID:   r.projectID,
		SyncPAT:     r.syncToken,
		SyncPATID:   r.syncTokenID,
	}, r.syncUserID, nil
}

// waitReady polls until Zitadel answers its readiness probe and then the
// organization lookup, and returns the organization ID. Right after startup
// the probe succeeds while the API still answers 503 for about a second
// (v4.22.1: its gateway dialled the gRPC server before it listened), so an
// ErrUnavailable answer counts as not ready; any other error ends the run.
// The timeout error carries the last answer received before the deadline,
// not the deadline that cut a probe short.
func waitReady(ctx context.Context, a Admin) (string, error) {
	delay := readyFirstDelay
	var last error
	for {
		err := a.Ready(ctx)
		if err == nil {
			var orgID string
			if orgID, err = a.OrgID(ctx); err == nil {
				return orgID, nil
			}
			if !errors.Is(err, ErrUnavailable) && ctx.Err() == nil {
				return "", fmt.Errorf("organization: %w", err)
			}
		}
		if ctx.Err() == nil || last == nil {
			last = err
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("wait for zitadel: not ready before the timeout (BOOTSTRAP_TIMEOUT); check ZITADEL_INTERNAL_URL and the zitadel container: %w", last)
		case <-time.After(delay):
		}
		delay = min(2*delay, readyMaxDelay)
	}
}

// Settings is the environment of the bootstrap subcommand.
type Settings struct {
	InternalURL   string        // ZITADEL_INTERNAL_URL
	AuthDomain    string        // AUTH_DOMAIN, host[:port]
	PanelDomain   string        // PANEL_DOMAIN, host[:port]
	AdminEmail    string        // ADMIN_EMAIL
	AdminPATFile  string        // ZITADEL_ADMIN_PAT_FILE
	BootstrapFile string        // BOOTSTRAP_FILE
	Timeout       time.Duration // BOOTSTRAP_TIMEOUT
	SMTP          *SMTPSettings // nil when SMTP_HOST is empty
	// ZITADEL_LOCKOUT_PASSWORD_ATTEMPTS, ZITADEL_LOCKOUT_OTP_ATTEMPTS
	Lockout       LockoutPolicy
	UnlockAdmin   bool // BOOTSTRAP_UNLOCK_ADMIN
	ResetAdminMFA bool // BOOTSTRAP_RESET_ADMIN_MFA
	ForceMFA      bool // ZITADEL_FORCE_MFA
}

// Defaults of the optional variables. defaultBootstrapFile is also the
// server's default (internal/config).
const (
	defaultInternalURL   = "http://zitadel:8080"
	defaultAdminPATFile  = "/zitadel-admin-pat/admin.pat"
	defaultBootstrapFile = "/bootstrap/rdeststream.json"
	defaultTimeout       = 5 * time.Minute
	defaultSMTPFromName  = "RdestStream"
	// The count is of consecutive wrong passwords: a correct one, and an
	// unlock, reset it. A user locks itself out only after ten in a row,
	// while an online guesser gets ten tries between two successful
	// sign-ins of the account or two unlocks. One-time codes are asked only
	// after the right password.
	defaultLockoutPasswordAttempts = 10
	defaultLockoutOTPAttempts      = 5
)

// LoadSettings reads the environment through getenv. The error has one
// line per invalid variable, starting with its name; it never quotes the
// SMTP password.
func LoadSettings(getenv func(string) string) (Settings, error) {
	get := func(k, def string) string {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			return v
		}
		return def
	}
	var errs []error
	bad := func(name, format string, a ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{name}, a...)...))
	}
	s := Settings{
		InternalURL:   strings.TrimSuffix(get("ZITADEL_INTERNAL_URL", defaultInternalURL), "/"),
		AuthDomain:    get("AUTH_DOMAIN", ""),
		PanelDomain:   get("PANEL_DOMAIN", ""),
		AdminEmail:    get("ADMIN_EMAIL", ""),
		AdminPATFile:  get("ZITADEL_ADMIN_PAT_FILE", defaultAdminPATFile),
		BootstrapFile: get("BOOTSTRAP_FILE", defaultBootstrapFile),
	}
	if err := checkInternalURL(s.InternalURL); err != nil {
		bad("ZITADEL_INTERNAL_URL", "%v", err)
	}
	if err := checkDomain(s.AuthDomain); err != nil {
		bad("AUTH_DOMAIN", "%v", err)
	}
	if err := checkPanelDomain(s.PanelDomain); err != nil {
		bad("PANEL_DOMAIN", "%v", err)
	}
	if s.AdminEmail == "" {
		bad("ADMIN_EMAIL", "required: the address Zitadel created the first admin with")
	}
	s.Timeout = defaultTimeout
	if v := get("BOOTSTRAP_TIMEOUT", ""); v != "" {
		if d, err := time.ParseDuration(v); err != nil || d <= 0 {
			bad("BOOTSTRAP_TIMEOUT", "want a positive duration such as 5m, got %q", v)
		} else {
			s.Timeout = d
		}
	}
	s.Lockout.MaxPasswordAttempts = defaultLockoutPasswordAttempts
	s.Lockout.MaxOTPAttempts = defaultLockoutOTPAttempts
	for _, c := range []struct {
		name string
		dst  *uint64
	}{{"ZITADEL_LOCKOUT_PASSWORD_ATTEMPTS", &s.Lockout.MaxPasswordAttempts}, {"ZITADEL_LOCKOUT_OTP_ATTEMPTS", &s.Lockout.MaxOTPAttempts}} {
		if v := get(c.name, ""); v != "" {
			n, err := strconv.ParseUint(v, 10, 32)
			if err != nil {
				bad(c.name, "want a count of attempts, 0 to leave Zitadel's setting alone, got %q", v)
				continue
			}
			*c.dst = n
		}
	}
	if v := get("BOOTSTRAP_UNLOCK_ADMIN", ""); v != "" {
		unlock, err := strconv.ParseBool(v)
		if err != nil {
			bad("BOOTSTRAP_UNLOCK_ADMIN", "want true or false, got %q", v)
		}
		s.UnlockAdmin = unlock
	}
	if v := get("BOOTSTRAP_RESET_ADMIN_MFA", ""); v != "" {
		reset, err := strconv.ParseBool(v)
		if err != nil {
			bad("BOOTSTRAP_RESET_ADMIN_MFA", "want true or false, got %q", v)
		}
		s.ResetAdminMFA = reset
	}
	if v := get("ZITADEL_FORCE_MFA", ""); v != "" {
		force, err := strconv.ParseBool(v)
		if err != nil {
			bad("ZITADEL_FORCE_MFA", "want true or false, got %q", v)
		}
		s.ForceMFA = force
	}
	if host := get("SMTP_HOST", ""); host != "" {
		smtp := &SMTPSettings{
			Host:     host,
			Port:     get("SMTP_PORT", ""),
			User:     get("SMTP_USER", ""),
			Password: getenv("SMTP_PASSWORD"),
			From:     get("SMTP_FROM", ""),
			FromName: get("SMTP_FROM_NAME", defaultSMTPFromName),
			TLS:      true,
		}
		if _, _, err := net.SplitHostPort(host); err == nil || strings.Contains(host, "/") {
			bad("SMTP_HOST", "want a host name without port (the port goes in SMTP_PORT), got %q", host)
		}
		if p, err := strconv.Atoi(smtp.Port); err != nil || p < 1 || p > 65535 {
			bad("SMTP_PORT", "required with SMTP_HOST: a port number, got %q", smtp.Port)
		}
		if smtp.From == "" {
			bad("SMTP_FROM", "required with SMTP_HOST: the sender address")
		}
		if smtp.User != "" && smtp.Password == "" {
			bad("SMTP_PASSWORD", "required with SMTP_USER")
		}
		if v := get("SMTP_TLS", ""); v != "" {
			tls, err := strconv.ParseBool(v)
			if err != nil {
				bad("SMTP_TLS", "want true or false, got %q", v)
			}
			smtp.TLS = tls
		}
		s.SMTP = smtp
	}
	return s, errors.Join(errs...)
}

// checkInternalURL accepts http(s)://host[:port]. Its errors quote at most
// the scheme and the host, never user information or a path.
func checkInternalURL(raw string) error {
	const want = "want http(s)://host[:port], such as " + defaultInternalURL
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" {
		return errors.New(want)
	}
	if u.User != nil {
		return errors.New("must not contain user information; " + want)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New(want)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return fmt.Errorf("%s; got %s://%s followed by a path, query or fragment", want, u.Scheme, u.Host)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%s; got an invalid port in %s://%s", want, u.Scheme, u.Host)
		}
	}
	return nil
}

// checkDomain accepts host or host:port, without scheme, user information
// or path. Its errors quote at most the host name.
func checkDomain(d string) error {
	const want = "want a host name, optionally with :port, without scheme, user information or path"
	if d == "" {
		return errors.New("required")
	}
	if strings.Contains(d, "@") {
		return errors.New("must not contain user information; " + want)
	}
	u, err := url.Parse("https://" + d)
	if err != nil || u.Host != d || u.Hostname() == "" || u.User != nil {
		return errors.New(want)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("invalid port after the host name %q", u.Hostname())
		}
	}
	return nil
}

// checkPanelDomain is checkDomain plus the Android app's rule for the host
// (redirectKeyOfHost): a host the app cannot log in to is refused, except an
// IPv6 literal, which only leaves the app without a login. The host is not
// converted to an A-label: a conversion here could give another A-label
// than the app's IDNA (ß, ς, ZWJ/ZWNJ).
func checkPanelDomain(d string) error {
	if err := checkDomain(d); err != nil {
		return err
	}
	u, _ := url.Parse("https://" + d) // parsed by checkDomain
	if _, err := redirectKeyOfHost(u.Hostname()); err != nil && !errors.Is(err, errPanelIPv6) {
		return err
	}
	return nil
}

// origin returns https://<domain>, without the port when it is 443.
func origin(domain string) string {
	if h, p, err := net.SplitHostPort(domain); err == nil && p == "443" {
		domain = h
		if strings.Contains(h, ":") {
			domain = "[" + h + "]"
		}
	}
	return "https://" + domain
}

// AuthOrigin is Zitadel's public origin, the issuer.
func (s Settings) AuthOrigin() string { return origin(s.AuthDomain) }

// PanelOrigin is the panel's public origin.
func (s Settings) PanelOrigin() string { return origin(s.PanelDomain) }

// Main runs the bootstrap subcommand with the environment getenv reads and
// returns the exit code: 0 on success, 1 when a step fails, 2 on an invalid
// environment.
func Main(ctx context.Context, getenv func(string) string, stdout, stderr io.Writer) int {
	s, err := LoadSettings(getenv)
	if err != nil {
		fmt.Fprintf(stderr, "bootstrap: invalid environment:\n%v\n", err)
		return 2
	}
	return execute(ctx, s, NewClient(s.InternalURL, s.AuthDomain, s.AdminPATFile), stdout, stderr)
}

// execute provisions Zitadel through a, writes the result to
// s.BootstrapFile only after every step succeeded, and then revokes the
// sync user's PATs other than the recorded one. A failed write fails the
// run and revokes nothing: the PAT the server holds stays valid. A failed
// revocation only warns: the file is consistent, and the next run retries.
// An unreadable previous file only costs the sync PAT, which is issued
// anew.
func execute(ctx context.Context, s Settings, a Admin, stdout, stderr io.Writer) int {
	var prev *config.BootstrapResult
	if r, ok, err := config.ReadBootstrapFile(s.BootstrapFile); err != nil {
		fmt.Fprintf(stderr, "bootstrap: ignoring the previous result: %v\n", err)
	} else if ok {
		prev = &r
	}
	ctx, cancel := context.WithTimeout(ctx, s.Timeout)
	defer cancel()
	res, syncUserID, err := run(ctx, a, Inputs{
		PanelOrigin:   s.PanelOrigin(),
		AuthOrigin:    s.AuthOrigin(),
		AdminEmail:    s.AdminEmail,
		SMTP:          s.SMTP,
		Lockout:       s.Lockout,
		UnlockAdmin:   s.UnlockAdmin,
		ResetAdminMFA: s.ResetAdminMFA,
		ForceMFA:      s.ForceMFA,
		Previous:      prev,
		Log:           stdout,
		Warn:          stderr,
	})
	if err != nil {
		fmt.Fprintf(stderr, "bootstrap: %v\n", err)
		return 1
	}
	if err := config.WriteBootstrapFile(s.BootstrapFile, res); err != nil {
		fmt.Fprintf(stderr, "bootstrap: %v\n", err)
		return 1
	}
	result := Created
	switch {
	case prev != nil && *prev == res:
		result = Unchanged
	case prev != nil:
		result = Updated
	}
	fmt.Fprintf(stdout, "bootstrap file %s: %s\n", s.BootstrapFile, result)
	cleanup, err := revokeOtherSyncPATs(ctx, a, syncUserID, res.SyncPATID)
	if err != nil {
		fmt.Fprintf(stdout, "sync PAT cleanup: %s\n", Failed)
		fmt.Fprintf(stderr, "bootstrap: warning: sync PAT cleanup: %v; the next run retries it\n", err)
		return 0
	}
	fmt.Fprintf(stdout, "sync PAT cleanup: %s\n", cleanup)
	return 0
}
