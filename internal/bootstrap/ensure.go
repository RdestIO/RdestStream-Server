// Package bootstrap provisions a freshly started Zitadel for RdestStream:
// project, role, the two OIDC applications, the user-sync machine user with
// its PAT, the first admin's role grant and, when configured, the SMTP
// provider. Every step looks its object up, creates it when absent and
// corrects it when it differs, so a repeated run changes nothing. A lookup
// accepts only exact matches inside the bootstrap organization (the one the
// admin PAT belongs to) and fails when more than one object matches.
//
// The sync PAT expires in 2099; the bootstrap file is the rotation
// mechanism. After writing the file, every run revokes the sync user's PATs
// other than the recorded one, and a run without a usable file issues a new
// PAT. To rotate the PAT, delete the bootstrap file, run bootstrap, then
// restart the server: it reads the file only at startup.
//
// Not managed by bootstrap (neither compared nor corrected):
//   - application settings outside OIDCConfig, such as the login version,
//     additional origins, ID token assertions and clock skew. An update of
//     an application sends only the OIDCConfig fields; Zitadel v4.22.1 was
//     seen resetting an omitted field (the grant types), so these may be
//     reset to Zitadel's defaults whenever an application is updated;
//   - project settings other than role assertion, such as "authorization
//     required" and "project access required";
//   - roles and memberships of the sync user outside the organization, such
//     as instance or project administrator roles;
//   - SMTP providers with a description other than smtpDescription.
//
// The admin grant step exists so that the instance has an administrator.
// It grants the admin role to the first admin (see adminUser). When no
// account qualifies as the first admin, the step is skipped while an active
// human user of the organization holds an active admin grant on the
// project, and fails otherwise. It never grants the role to another
// account.
package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Fixed names of the objects the bootstrap owns in Zitadel.
const (
	ProjectName   = "RdestStream"
	AdminRoleKey  = "admin"
	WebAppName    = "RdestStream Web"
	NativeAppName = "RdestStream Android"
	SyncUserName  = "rdeststream-sync"

	adminRoleDisplayName = "Administrator"
	syncUserDisplayName  = "RdestStream user sync"
	// syncUserRole is the least org role under which every call of
	// internal/zitadel succeeds (Zitadel v4.22.1).
	syncUserRole = "ORG_USER_MANAGER"
	// smtpDescription marks the SMTP provider the bootstrap owns.
	smtpDescription = "rdeststream"
)

// syncPATExpiry is the expiration date of the sync user's PAT.
var syncPATExpiry = time.Date(2099, time.January, 1, 0, 0, 0, 0, time.UTC)

// Step results printed after each step name. Skipped marks a step that does
// not apply to the configuration; Failed is used only by the sync PAT
// cleanup, which does not fail the run.
const (
	Created   = "created"
	Updated   = "updated"
	Unchanged = "unchanged"
	Skipped   = "skipped"
	Failed    = "failed"
)

// ErrAlreadyExists is returned by a create whose object already exists.
// The steps use it only to recover from a concurrent run that created the
// object between their lookup and their create.
var ErrAlreadyExists = errors.New("already exists")

// ErrNoChanges is returned by an update that would change nothing.
var ErrNoChanges = errors.New("no changes")

// ErrNotFound is returned by a removal whose object does not exist.
var ErrNotFound = errors.New("not found")

// ErrUnavailable is returned when Zitadel answers 502, 503 or 504 or cannot
// be reached.
var ErrUnavailable = errors.New("zitadel unavailable")

// Project is a project as Zitadel lists it. A project granted to another
// organization is listed once more, with GrantedOrgID set.
type Project struct {
	ID, Name, OrgID, GrantedOrgID string
	// RoleAssertion: roles are asserted on authentication.
	RoleAssertion bool
}

// Role is a project role.
type Role struct {
	Key, DisplayName string
}

// OIDCConfig is the OIDC part of an application, with Zitadel's enum names.
type OIDCConfig struct {
	RedirectURIs             []string
	PostLogoutRedirectURIs   []string
	ResponseTypes            []string
	GrantTypes               []string
	AppType                  string
	AuthMethod               string
	AccessTokenType          string
	AccessTokenRoleAssertion bool
	DevelopmentMode          bool
}

// App is an OIDC application.
type App struct {
	ID, ClientID, Name, ProjectID string
	OIDC                          OIDCConfig
}

// MachineUser is a machine (service) user.
type MachineUser struct {
	ID, Username, Name, OrgID string
}

// OrgMember is an administrator entry of a user. OrgID is empty for an
// entry on another resource (instance or project).
type OrgMember struct {
	UserID, OrgID string
	Roles         []string
}

// Zitadel's states of an active user and of a user locked out by the
// lockout policy. A locked user can sign in again once an administrator
// unlocks it.
const (
	UserStateActive = "USER_STATE_ACTIVE"
	UserStateLocked = "USER_STATE_LOCKED"
)

// usable reports whether state is that of an account that is or, once
// unlocked, will be able to sign in.
func usable(state string) bool { return state == UserStateActive || state == UserStateLocked }

// LockoutPolicy is a Zitadel lockout policy: after MaxPasswordAttempts
// consecutive wrong passwords, or MaxOTPAttempts wrong one-time codes, the
// user is locked until an administrator unlocks it; 0 locks nobody out.
// Default is true when the policy is not the resource's own (an
// organization following the instance's, or the instance's default).
type LockoutPolicy struct {
	MaxPasswordAttempts, MaxOTPAttempts uint64
	Default                             bool
}

// SecondFactorOTP is Zitadel's name of the authenticator-app second factor.
const SecondFactorOTP = "SECOND_FACTOR_TYPE_OTP"

// LoginPolicy is the part of a Zitadel login policy that the bootstrap
// reads: ForceMFA makes every user set up and use a second factor at
// sign-in, DefaultRedirectURI is where the login UI sends a user it holds
// no auth request for, SecondFactors are the second factors offered
// (Zitadel's SECOND_FACTOR_TYPE_* names), Default is as in LockoutPolicy.
// raw is the policy as the Client read it; an update sends it back with
// ForceMFA and DefaultRedirectURI set, because Zitadel replaces every field
// of a login policy.
type LoginPolicy struct {
	ForceMFA           bool
	DefaultRedirectURI string
	SecondFactors      []string
	Default            bool
	raw                map[string]json.RawMessage
}

// AuthFactor is a second factor of a user, as Zitadel's management API
// lists them: Kind is one of the AuthFactor* names, or the entry's key for
// a kind this package does not know; ID identifies a security key
// (AuthFactorU2F) among several.
type AuthFactor struct {
	Kind, ID string
}

// The kinds of AuthFactor.
const (
	AuthFactorTOTP     = "otp" // authenticator app
	AuthFactorU2F      = "u2f" // security key
	AuthFactorOTPSMS   = "otpSms"
	AuthFactorOTPEmail = "otpEmail"
)

// knownAuthFactor reports whether kind is one of the AuthFactor* names,
// the kinds RemoveAuthFactor can remove.
func knownAuthFactor(kind string) bool {
	switch kind {
	case AuthFactorTOTP, AuthFactorU2F, AuthFactorOTPSMS, AuthFactorOTPEmail:
		return true
	}
	return false
}

// Human is a human user found by e-mail.
type Human struct {
	ID, Username, OrgID, State, Email string
	EmailVerified                     bool
}

// User is a user found by ID. Human is false for a machine user.
type User struct {
	ID, OrgID, State string
	Human            bool
}

// Authorization is a user's role grant on a project, owned by OrgID.
type Authorization struct {
	ID, UserID, ProjectID, OrgID string
	RoleKeys                     []string
	Active                       bool
}

// PAT is a personal access token as Zitadel lists it, without the token.
type PAT struct {
	ID, UserID string
}

// IssuedPAT is a newly issued personal access token. Zitadel shows the
// token only once.
type IssuedPAT struct {
	ID, Token string
}

// SMTP authentication kinds as Zitadel reports them.
const (
	AuthNone  = "none"
	AuthPlain = "plain"
)

// SMTPConfig is the non-secret part of an SMTP provider. Host includes the
// port.
type SMTPConfig struct {
	SenderAddress, SenderName, Host, User, ReplyTo string
	TLS                                            bool
}

// SMTPProvider is an SMTP provider as Zitadel lists it. The password is
// never returned.
type SMTPProvider struct {
	ID, Description string
	Active          bool
	// Auth is AuthNone, AuthPlain or the name of another kind.
	Auth   string
	Config SMTPConfig
}

// Admin is the set of Zitadel operations the bootstrap performs. Find
// methods return every candidate Zitadel lists for the query (none: an
// empty list and no error); the steps pick the exact match.
type Admin interface {
	// Ready returns nil once Zitadel answers its readiness probe.
	Ready(ctx context.Context) error
	// OrgID returns the ID of the organization of the admin PAT's user.
	OrgID(ctx context.Context) (string, error)

	// FindProjects lists the projects named name that orgID owns.
	FindProjects(ctx context.Context, orgID, name string) ([]Project, error)
	CreateProject(ctx context.Context, orgID, name string, roleAssertion bool) (string, error)
	UpdateProject(ctx context.Context, projectID string, roleAssertion bool) error

	FindRoles(ctx context.Context, projectID, key string) ([]Role, error)
	AddRole(ctx context.Context, projectID string, r Role) error
	UpdateRole(ctx context.Context, projectID string, r Role) error

	FindApps(ctx context.Context, projectID, name string) ([]App, error)
	CreateApp(ctx context.Context, projectID, name string, c OIDCConfig) (App, error)
	// UpdateApp replaces the whole OIDC configuration.
	UpdateApp(ctx context.Context, projectID, appID string, c OIDCConfig) error

	FindMachineUsers(ctx context.Context, username string) ([]MachineUser, error)
	CreateMachineUser(ctx context.Context, orgID, username, name string) (string, error)
	UpdateMachineUser(ctx context.Context, userID, name string) error

	// PATOwner returns the ID of the user pat authenticates, or "" when
	// Zitadel rejects it.
	PATOwner(ctx context.Context, pat string) (string, error)
	ListPATs(ctx context.Context, userID string) ([]PAT, error)
	IssuePAT(ctx context.Context, userID string, expires time.Time) (IssuedPAT, error)
	RevokePAT(ctx context.Context, userID, patID string) error

	FindOrgMembers(ctx context.Context, orgID, userID string) ([]OrgMember, error)
	CreateOrgMember(ctx context.Context, orgID, userID string, roles []string) error
	// UpdateOrgMember replaces the role list.
	UpdateOrgMember(ctx context.Context, orgID, userID string, roles []string) error

	// FindHumansByEmail lists the human users of orgID whose user name and
	// e-mail address are email, ignoring case.
	FindHumansByEmail(ctx context.Context, orgID, email string) ([]Human, error)
	// FindUsers lists the users of orgID among ids.
	FindUsers(ctx context.Context, orgID string, ids []string) ([]User, error)

	FindAuthorizations(ctx context.Context, userID, projectID string) ([]Authorization, error)
	// ListProjectAuthorizations lists the authorizations on projectID that
	// orgID owns.
	ListProjectAuthorizations(ctx context.Context, orgID, projectID string) ([]Authorization, error)
	CreateAuthorization(ctx context.Context, orgID, projectID, userID string, roleKeys []string) error
	// UpdateAuthorization replaces the role list.
	UpdateAuthorization(ctx context.Context, authorizationID string, roleKeys []string) error
	ActivateAuthorization(ctx context.Context, authorizationID string) error

	ListSMTPProviders(ctx context.Context) ([]SMTPProvider, error)
	// CreateSMTPProvider sends password only when c.User is set.
	CreateSMTPProvider(ctx context.Context, description string, c SMTPConfig, password string) (string, error)
	// UpdateSMTPProvider changes the non-secret fields and keeps the
	// authentication kind and the password.
	UpdateSMTPProvider(ctx context.Context, providerID, description string, c SMTPConfig) error
	SetSMTPPassword(ctx context.Context, providerID, password string) error
	ActivateSMTPProvider(ctx context.Context, providerID string) error
	DeleteSMTPProvider(ctx context.Context, providerID string) error

	GetInstanceLockoutPolicy(ctx context.Context) (LockoutPolicy, error)
	// UpdateInstanceLockoutPolicy sets the counts of the instance's default
	// policy, which every organization without its own follows.
	UpdateInstanceLockoutPolicy(ctx context.Context, p LockoutPolicy) error
	// GetOrgLockoutPolicy returns the policy that applies to orgID: its own,
	// or the instance's with Default set.
	GetOrgLockoutPolicy(ctx context.Context, orgID string) (LockoutPolicy, error)
	// UpdateOrgLockoutPolicy sets the counts of orgID's own policy.
	UpdateOrgLockoutPolicy(ctx context.Context, orgID string, p LockoutPolicy) error
	// UnlockUser unlocks a user the lockout policy locked.
	UnlockUser(ctx context.Context, userID string) error

	GetInstanceLoginPolicy(ctx context.Context) (LoginPolicy, error)
	// UpdateInstanceLoginPolicy sets ForceMFA and DefaultRedirectURI in the
	// instance's default login policy, a policy read by
	// GetInstanceLoginPolicy, and keeps its other fields.
	UpdateInstanceLoginPolicy(ctx context.Context, p LoginPolicy) error
	// AddInstanceSecondFactor offers factor in the instance's default login
	// policy.
	AddInstanceSecondFactor(ctx context.Context, factor string) error
	// GetOrgLoginPolicy returns the login policy that applies to orgID: its
	// own, or the instance's with Default set.
	GetOrgLoginPolicy(ctx context.Context, orgID string) (LoginPolicy, error)
	// UpdateOrgLoginPolicy is UpdateInstanceLoginPolicy for orgID's own
	// policy, read by GetOrgLoginPolicy.
	UpdateOrgLoginPolicy(ctx context.Context, orgID string, p LoginPolicy) error
	AddOrgSecondFactor(ctx context.Context, orgID, factor string) error

	// ListAuthFactors returns the second factors Zitadel lists for user
	// userID of orgID (v4.22.1 leaves out registrations not yet verified),
	// those of a kind this package does not know included.
	ListAuthFactors(ctx context.Context, orgID, userID string) ([]AuthFactor, error)
	// ListPasskeys returns the IDs of userID's passkeys.
	ListPasskeys(ctx context.Context, userID string) ([]string, error)
	// RemoveAuthFactor removes one second factor; ErrNotFound when the user
	// does not have it.
	RemoveAuthFactor(ctx context.Context, orgID, userID string, f AuthFactor) error
	// RemovePasskey removes one passkey; ErrNotFound when it does not exist.
	RemovePasskey(ctx context.Context, userID, passkeyID string) error
}

// panelRoot is the panel's start page, where a signed-in user lands
// (web/src/App.tsx, route "/").
func panelRoot(panelOrigin string) string { return panelOrigin + "/" }

// webAppConfig is the panel's application: code flow with PKCE, silent renew
// through the refresh token, JWT access tokens carrying the roles. The panel
// (web/src/auth/AuthContext.tsx) uses exactly these two URIs.
func webAppConfig(panelOrigin string) OIDCConfig {
	return OIDCConfig{ // #nosec G101 -- Zitadel's enum names (OIDC_TOKEN_TYPE_JWT, ...), no credential
		RedirectURIs:             []string{panelOrigin + "/auth/callback"},
		PostLogoutRedirectURIs:   []string{panelRoot(panelOrigin)},
		ResponseTypes:            []string{"OIDC_RESPONSE_TYPE_CODE"},
		GrantTypes:               []string{"OIDC_GRANT_TYPE_AUTHORIZATION_CODE", "OIDC_GRANT_TYPE_REFRESH_TOKEN"},
		AppType:                  "OIDC_APP_TYPE_WEB",
		AuthMethod:               "OIDC_AUTH_METHOD_TYPE_NONE",
		AccessTokenType:          "OIDC_TOKEN_TYPE_JWT",
		AccessTokenRoleAssertion: true,
	}
}

// nativeAppSchemes are the Android app's application IDs, debug and
// release, which it uses as redirect URI schemes.
var nativeAppSchemes = []string{"pl.rdest.screenstream.dev", "pl.rdest.screenstream"}

// errPanelIPv6 is appRedirectKey's error for a panel host given as an IPv6
// literal: a valid PANEL_DOMAIN without an app login.
var errPanelIPv6 = errors.New("PANEL_DOMAIN is an IPv6 address, which the app's login redirect URI cannot carry")

// nativeAppPlaceholderURI is the native app's only redirect URI while the
// panel host has no key. It lies outside /auth/callback/, so the app never
// takes a login return on it, and it replaces the keys of an earlier panel
// host: Zitadel keeps the list when an update sends an empty one.
const nativeAppPlaceholderURI = "pl.rdest.screenstream:/auth/unused"

// appRedirectKey returns the last path segment of the Android app's login
// redirect URI for the panel origin, or why the app cannot log in to it
// (errPanelIPv6 for an IPv6 literal). LoadSettings refuses a PANEL_DOMAIN
// with any other error.
func appRedirectKey(panelOrigin string) (string, error) {
	u, err := url.Parse(panelOrigin)
	if err != nil || u.Hostname() == "" {
		return "", errors.New("the panel origin has no host")
	}
	return redirectKeyOfHost(u.Hostname())
}

// redirectKeyOfHost is the key the app computes from the host of the address
// it logs in to (RdestStream-Android, RedirectKey): the host in lower case,
// without one trailing dot. It refuses what the app refuses:
//   - any byte outside ASCII, checked before lower-casing (Go folds U+0130
//     to 'i' and U+212A to 'k'): the app reads no host in a U-label;
//   - a host outside the grammar of Android's java.net.URI (libcore
//     URI.parseHostname, which allows '_' unlike the JDK): every label
//     starts with a letter or digit, holds only letters, digits, '-' and
//     '_', and does not end with '-'; in a host of two or more labels the
//     last label starts with a letter;
//   - a last label that is a number (decimal, or 0x and hex digits), unless
//     the host is four decimal octets without leading zeros and without a
//     trailing dot: resolvers read 127.1, 010.0.0.1 and 0x7f000001 in
//     different ways.
//
// Each refusal names the rule the host broke. An IPv6 literal gives
// errPanelIPv6: a URI path cannot carry its brackets.
func redirectKeyOfHost(host string) (string, error) {
	for i := 0; i < len(host); i++ {
		if host[i] >= 0x80 {
			return "", errors.New("must be ASCII: write an internationalized domain name in its A-label form (xn--...)")
		}
	}
	if strings.Contains(host, ":") {
		return "", errPanelIPv6
	}
	text := strings.ToLower(host)
	name := strings.TrimSuffix(text, ".")
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if err := hostLabelError(l); err != nil {
			return "", err
		}
	}
	last := labels[len(labels)-1]
	if isNumericLabel(last) {
		if ip := net.ParseIP(name); name != text || ip == nil || ip.To4() == nil || ip.String() != name {
			return "", fmt.Errorf("ends in the label %q, which is numeric, so the host must be an IPv4 address of four decimal octets without leading zeros and without a trailing dot, as the Android app requires", last)
		}
	} else if len(labels) > 1 && (last[0] < 'a' || last[0] > 'z') {
		return "", fmt.Errorf("ends in the label %q, which starts with a digit: the last label of a name with two or more labels starts with a letter, as the Android app requires", last)
	}
	return name, nil
}

// hostLabelError names the rule of libcore's URI.parseHostname that the
// lower-case label l breaks, or returns nil.
func hostLabelError(l string) error {
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	switch {
	case l == "":
		return errors.New("has an empty label (two dots in a row, or a leading dot), which the Android app refuses")
	case !alnum(l[0]):
		return fmt.Errorf("has the label %q, which starts with '%c': a label starts with a letter or a digit, as the Android app requires", l, l[0])
	}
	for i := 1; i < len(l); i++ {
		if c := l[i]; !alnum(c) && c != '-' && c != '_' {
			return fmt.Errorf("has the label %q, which holds '%c': a label holds only letters, digits, '-' and '_', as the Android app requires", l, c)
		}
	}
	if l[len(l)-1] == '-' {
		return fmt.Errorf("has the label %q, which ends with '-', which the Android app refuses", l)
	}
	return nil
}

func isNumericLabel(l string) bool {
	if hex, ok := strings.CutPrefix(l, "0x"); ok {
		return !strings.ContainsFunc(hex, func(c rune) bool { return (c < '0' || c > '9') && (c < 'a' || c > 'f') })
	}
	return !strings.ContainsFunc(l, func(c rune) bool { return c < '0' || c > '9' })
}

// nativeAppConfig is the Android app's application, as in
// docs/zitadel-app-login.md. The login redirect URIs are
// <scheme>:/auth/callback/<appRedirectKey>, for the debug and the release
// scheme. The key binds a code to the server the app started the login
// with: the identity provider of another deployment does not hold this
// server's key, so it never delivers a code to a login meant for this one
// (OAuth mix-up). A panel origin without a key, an IPv6 literal, gets only
// nativeAppPlaceholderURI. Development mode stays off: it would accept
// wildcard redirect URIs.
func nativeAppConfig(panelOrigin string) OIDCConfig {
	var redirects, logouts []string
	key, keyErr := appRedirectKey(panelOrigin)
	for _, s := range nativeAppSchemes {
		if keyErr == nil {
			redirects = append(redirects, s+":/auth/callback/"+key)
		}
		logouts = append(logouts, s+":/auth/logout")
	}
	if keyErr != nil {
		redirects = []string{nativeAppPlaceholderURI}
	}
	return OIDCConfig{ // #nosec G101 -- Zitadel's enum names (OIDC_TOKEN_TYPE_JWT, ...), no credential
		RedirectURIs:             redirects,
		PostLogoutRedirectURIs:   logouts,
		ResponseTypes:            []string{"OIDC_RESPONSE_TYPE_CODE"},
		GrantTypes:               []string{"OIDC_GRANT_TYPE_AUTHORIZATION_CODE", "OIDC_GRANT_TYPE_REFRESH_TOKEN"},
		AppType:                  "OIDC_APP_TYPE_NATIVE",
		AuthMethod:               "OIDC_AUTH_METHOD_TYPE_NONE",
		AccessTokenType:          "OIDC_TOKEN_TYPE_JWT",
		AccessTokenRoleAssertion: true,
		DevelopmentMode:          false,
	}
}

// equal compares two configurations; list order does not matter.
func (c OIDCConfig) equal(o OIDCConfig) bool {
	return sameSet(c.RedirectURIs, o.RedirectURIs) && sameSet(c.PostLogoutRedirectURIs, o.PostLogoutRedirectURIs) &&
		sameSet(c.ResponseTypes, o.ResponseTypes) && sameSet(c.GrantTypes, o.GrantTypes) &&
		c.AppType == o.AppType && c.AuthMethod == o.AuthMethod && c.AccessTokenType == o.AccessTokenType &&
		c.AccessTokenRoleAssertion == o.AccessTokenRoleAssertion && c.DevelopmentMode == o.DevelopmentMode
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

// only returns the one item keep accepts, nil when none does, and an error
// counting what when several do.
func only[T any](items []T, keep func(T) bool, what string) (*T, error) {
	var found []T
	for _, it := range items {
		if keep(it) {
			found = append(found, it)
		}
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return &found[0], nil
	}
	return nil, fmt.Errorf("%d %s; want at most one", len(found), what)
}

// ensure looks an object up, creates it when absent and corrects it when it
// differs. find returns nil for an absent object. fix compares the found
// object with the wanted state, updates it when they differ and reports
// whether it did; an update answered with ErrNoChanges counts as no change.
// A create that fails with ErrAlreadyExists lost a race against a
// concurrent run: the object is looked up again and fixed like a found one.
func ensure[T any](find func() (*T, error), create func() (*T, error), fix func(*T) (bool, error)) (*T, string, error) {
	cur, err := find()
	if err != nil {
		return nil, "", fmt.Errorf("find: %w", err)
	}
	if cur == nil {
		created, err := create()
		if err == nil {
			return created, Created, nil
		}
		if !errors.Is(err, ErrAlreadyExists) {
			return nil, "", fmt.Errorf("create: %w", err)
		}
		if cur, err = find(); err != nil {
			return nil, "", fmt.Errorf("find after a duplicate create: %w", err)
		}
		if cur == nil {
			return nil, "", errors.New("create reports a duplicate, but the lookup finds none; an object of that name may exist outside the bootstrap organization or project")
		}
	}
	changed, err := fix(cur)
	if errors.Is(err, ErrNoChanges) {
		changed, err = false, nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("update: %w", err)
	}
	if changed {
		return cur, Updated, nil
	}
	return cur, Unchanged, nil
}

// runner carries the IDs one step finds for the next.
type runner struct {
	a  Admin
	in Inputs

	orgID, projectID, syncUserID string
	webClientID, nativeClientID  string
	syncToken, syncTokenID       string
	smtpID                       string
	smtpCreated                  bool // the password went with the create
	// admin is the first admin, set by adminGrant; nil when no account
	// qualifies.
	admin *Human
}

// ownProject picks the project named ProjectName that orgID owns. The
// extra rows of grants to other organizations are skipped.
func ownProject(ps []Project, orgID string) (*Project, error) {
	var found []Project
	for _, p := range ps {
		if p.Name == ProjectName && p.OrgID == orgID && p.GrantedOrgID == "" &&
			!slices.ContainsFunc(found, func(f Project) bool { return f.ID == p.ID }) {
			found = append(found, p)
		}
	}
	switch len(found) {
	case 0:
		return nil, nil
	case 1:
		return &found[0], nil
	}
	return nil, fmt.Errorf("%d projects named %q in organization %s; want at most one", len(found), ProjectName, orgID)
}

func (r *runner) project(ctx context.Context) (string, error) {
	p, res, err := ensure(
		func() (*Project, error) {
			ps, err := r.a.FindProjects(ctx, r.orgID, ProjectName)
			if err != nil {
				return nil, err
			}
			return ownProject(ps, r.orgID)
		},
		func() (*Project, error) {
			id, err := r.a.CreateProject(ctx, r.orgID, ProjectName, true)
			if err != nil {
				return nil, err
			}
			return &Project{ID: id, RoleAssertion: true}, nil
		},
		func(p *Project) (bool, error) {
			if p.RoleAssertion {
				return false, nil
			}
			return true, r.a.UpdateProject(ctx, p.ID, true)
		})
	if err != nil {
		return "", err
	}
	r.projectID = p.ID
	return res, nil
}

func (r *runner) role(ctx context.Context) (string, error) {
	want := Role{Key: AdminRoleKey, DisplayName: adminRoleDisplayName}
	_, res, err := ensure(
		func() (*Role, error) {
			rs, err := r.a.FindRoles(ctx, r.projectID, want.Key)
			if err != nil {
				return nil, err
			}
			return only(rs, func(x Role) bool { return x.Key == want.Key }, "roles with key "+want.Key)
		},
		func() (*Role, error) { return &want, r.a.AddRole(ctx, r.projectID, want) },
		func(cur *Role) (bool, error) {
			if cur.DisplayName == want.DisplayName {
				return false, nil
			}
			return true, r.a.UpdateRole(ctx, r.projectID, want)
		})
	return res, err
}

// app ensures the application name with the configuration want and
// returns it: a found one with the configuration it had, a created one with
// want.
func (r *runner) app(ctx context.Context, name string, want OIDCConfig) (App, string, error) {
	a, res, err := ensure(
		func() (*App, error) {
			as, err := r.a.FindApps(ctx, r.projectID, name)
			if err != nil {
				return nil, err
			}
			return only(as, func(x App) bool { return x.Name == name && x.ProjectID == r.projectID },
				fmt.Sprintf("applications named %q in the project", name))
		},
		func() (*App, error) {
			a, err := r.a.CreateApp(ctx, r.projectID, name, want)
			if err != nil {
				return nil, err
			}
			a.OIDC = want
			return &a, nil
		},
		func(cur *App) (bool, error) {
			if cur.OIDC.equal(want) {
				return false, nil
			}
			// The whole configuration: Zitadel resets omitted fields.
			return true, r.a.UpdateApp(ctx, r.projectID, cur.ID, want)
		})
	if err != nil {
		return App{}, "", err
	}
	if a.ClientID == "" {
		return App{}, "", errors.New("the application has no client ID")
	}
	return *a, res, nil
}

func (r *runner) webApp(ctx context.Context) (string, error) {
	a, res, err := r.app(ctx, WebAppName, webAppConfig(r.in.PanelOrigin))
	r.webClientID = a.ClientID
	return res, err
}

// nativeApp ensures the Android app's application. Without a redirect key
// for the panel it warns once per run that the app has no login.
func (r *runner) nativeApp(ctx context.Context) (string, error) {
	a, res, err := r.app(ctx, NativeAppName, nativeAppConfig(r.in.PanelOrigin))
	r.nativeClientID = a.ClientID
	if _, keyErr := appRedirectKey(r.in.PanelOrigin); err == nil && keyErr != nil {
		r.warn("app %s: %v; the app cannot log in to this server, and the application's only redirect URI is %s, on which the app accepts no login",
			NativeAppName, keyErr, nativeAppPlaceholderURI)
	}
	return res, err
}

func (r *runner) syncUser(ctx context.Context) (string, error) {
	u, res, err := ensure(
		func() (*MachineUser, error) {
			us, err := r.a.FindMachineUsers(ctx, SyncUserName)
			if err != nil {
				return nil, err
			}
			return only(us, func(x MachineUser) bool { return x.Username == SyncUserName && x.OrgID == r.orgID },
				"machine users named "+SyncUserName+" in the organization")
		},
		func() (*MachineUser, error) {
			id, err := r.a.CreateMachineUser(ctx, r.orgID, SyncUserName, syncUserDisplayName)
			if err != nil {
				return nil, err
			}
			return &MachineUser{ID: id, Name: syncUserDisplayName}, nil
		},
		func(cur *MachineUser) (bool, error) {
			if cur.Name == syncUserDisplayName {
				return false, nil
			}
			return true, r.a.UpdateMachineUser(ctx, cur.ID, syncUserDisplayName)
		})
	if err != nil {
		return "", err
	}
	r.syncUserID = u.ID
	return res, nil
}

// syncUserOrgRole gives the sync user exactly syncUserRole on the
// organization; other roles are removed.
func (r *runner) syncUserOrgRole(ctx context.Context) (string, error) {
	want := []string{syncUserRole}
	_, res, err := ensure(
		func() (*OrgMember, error) {
			ms, err := r.a.FindOrgMembers(ctx, r.orgID, r.syncUserID)
			if err != nil {
				return nil, err
			}
			return only(ms, func(x OrgMember) bool { return x.UserID == r.syncUserID && x.OrgID == r.orgID },
				"administrator entries of the sync user on the organization")
		},
		func() (*OrgMember, error) {
			return &OrgMember{Roles: want}, r.a.CreateOrgMember(ctx, r.orgID, r.syncUserID, want)
		},
		func(cur *OrgMember) (bool, error) {
			if sameSet(cur.Roles, want) {
				return false, nil
			}
			return true, r.a.UpdateOrgMember(ctx, r.orgID, r.syncUserID, want)
		})
	return res, err
}

// adminGrant grants the admin role to the first admin, keeping the other
// roles of an existing grant and reactivating an inactive one. Without a
// qualifying first admin it grants nothing: see otherAdmin.
func (r *runner) adminGrant(ctx context.Context) (string, error) {
	admin, err := r.adminUser(ctx)
	if err != nil {
		return "", err
	}
	if admin == nil {
		return r.otherAdmin(ctx)
	}
	r.admin = admin
	userID := admin.ID
	_, res, err := ensure(
		func() (*Authorization, error) {
			as, err := r.a.FindAuthorizations(ctx, userID, r.projectID)
			if err != nil {
				return nil, err
			}
			return only(as, func(x Authorization) bool {
				return x.UserID == userID && x.ProjectID == r.projectID && x.OrgID == r.orgID
			}, "authorizations of the admin on the project in the organization")
		},
		func() (*Authorization, error) {
			return &Authorization{}, r.a.CreateAuthorization(ctx, r.orgID, r.projectID, userID, []string{AdminRoleKey})
		},
		func(cur *Authorization) (bool, error) {
			changed := false
			if !slices.Contains(cur.RoleKeys, AdminRoleKey) {
				err := r.a.UpdateAuthorization(ctx, cur.ID, append(slices.Clone(cur.RoleKeys), AdminRoleKey))
				if err != nil && !errors.Is(err, ErrNoChanges) {
					return false, err
				}
				changed = err == nil
			}
			if !cur.Active {
				if err := r.a.ActivateAuthorization(ctx, cur.ID); err != nil {
					return false, fmt.Errorf("activate: %w", err)
				}
				changed = true
			}
			return changed, nil
		})
	return res, err
}

// adminUser returns the first admin: the active human user of the
// bootstrap organization whose user name is ADMIN_EMAIL (Zitadel names the
// first admin so) and whose verified e-mail address is ADMIN_EMAIL. Other
// accounts never qualify. A locked account qualifies: anybody who knows
// the address can lock it with wrong passwords, and the server waits for
// this run. It returns nil when no account qualifies.
func (r *runner) adminUser(ctx context.Context) (*Human, error) {
	email := r.in.AdminEmail
	hs, err := r.a.FindHumansByEmail(ctx, r.orgID, email)
	if err != nil {
		return nil, fmt.Errorf("find the user with ADMIN_EMAIL: %w", err)
	}
	return only(hs, func(h Human) bool {
		return h.OrgID == r.orgID && strings.EqualFold(h.Username, email) && usable(h.State) &&
			strings.EqualFold(h.Email, email) && h.EmailVerified
	}, fmt.Sprintf("users qualify as the first admin for ADMIN_EMAIL %q", email))
}

// adminUnlock unlocks the first admin when the lockout policy locked it
// and the operator asked for it (BOOTSTRAP_UNLOCK_ADMIN); a locked first
// admin is otherwise left locked, with a warning naming the command. The
// admin PAT that runs the bootstrap is a machine user's and no password
// locks it, so this is the way back in when nobody else can unlock the
// first admin.
func (r *runner) adminUnlock(ctx context.Context) (string, error) {
	if r.admin == nil {
		return Skipped, nil
	}
	if r.admin.State != UserStateLocked {
		return Unchanged, nil
	}
	if !r.in.UnlockAdmin {
		r.warn("admin unlock: the first admin %q is locked after too many wrong passwords or one-time codes; "+
			"to unlock it, run: docker compose run --rm -e BOOTSTRAP_UNLOCK_ADMIN=true bootstrap", r.in.AdminEmail)
		return Unchanged, nil
	}
	if err := r.a.UnlockUser(ctx, r.admin.ID); err != nil {
		return "", err
	}
	return Updated, nil
}

// adminMFAReset removes every second factor and passkey of the first admin
// when the operator asked for it (BOOTSTRAP_RESET_ADMIN_MFA): the way back
// in for a first admin who lost its authenticator or security key, whom
// Zitadel's login otherwise keeps asking for it. The admin then signs in
// with its password and, with ZITADEL_FORCE_MFA, sets up a new factor.
// Without the request nothing is read.
func (r *runner) adminMFAReset(ctx context.Context) (string, error) {
	if !r.in.ResetAdminMFA || r.admin == nil {
		return Skipped, nil
	}
	id := r.admin.ID
	factors, err := r.a.ListAuthFactors(ctx, r.orgID, id)
	if err != nil {
		return "", err
	}
	passkeys, err := r.a.ListPasskeys(ctx, id)
	if err != nil {
		return "", err
	}
	if len(factors) == 0 && len(passkeys) == 0 {
		return Unchanged, nil
	}
	for _, f := range factors {
		if !knownAuthFactor(f.Kind) {
			continue // left for the second listing to report
		}
		if err := r.a.RemoveAuthFactor(ctx, r.orgID, id, f); err != nil && !errors.Is(err, ErrNotFound) {
			return "", err
		}
	}
	for _, p := range passkeys {
		if err := r.a.RemovePasskey(ctx, id, p); err != nil && !errors.Is(err, ErrNotFound) {
			return "", err
		}
	}
	// A not-found answer counts as removed above; the second listing shows
	// whether the factors are really gone.
	if factors, err = r.a.ListAuthFactors(ctx, r.orgID, id); err != nil {
		return "", err
	}
	if passkeys, err = r.a.ListPasskeys(ctx, id); err != nil {
		return "", err
	}
	if len(factors) > 0 || len(passkeys) > 0 {
		kinds := make([]string, 0, len(factors))
		for _, f := range factors {
			kinds = append(kinds, fmt.Sprintf("%q", f.Kind))
		}
		return "", fmt.Errorf("the first admin still has %d second factor(s) [%s] and %d passkey(s) after their removal; remove them with Zitadel's API (docs/zitadel.md, section 10)", len(factors), strings.Join(kinds, " "), len(passkeys))
	}
	return Updated, nil
}

// lockoutPolicy makes Zitadel lock a user out after in.Lockout's counts of
// wrong passwords and one-time codes, in the instance's default policy and
// in the bootstrap organization's own policy if it has one (which
// overrides the default for its users). Per count, a policy that already
// locks out at or below the wanted count is left as it is, so a stricter
// policy an operator set stays; one that locks out later, or never (0), is
// set to the wanted count. A wanted count of 0 leaves that count alone.
func (r *runner) lockoutPolicy(ctx context.Context) (string, error) {
	want := r.in.Lockout
	if want.MaxPasswordAttempts == 0 && want.MaxOTPAttempts == 0 {
		return Skipped, nil
	}
	changed := false
	cur, err := r.a.GetInstanceLockoutPolicy(ctx)
	if err != nil {
		return "", fmt.Errorf("instance: %w", err)
	}
	if next, ok := tighten(cur, want); ok {
		switch err := r.a.UpdateInstanceLockoutPolicy(ctx, next); {
		case err == nil:
			changed = true
		case !errors.Is(err, ErrNoChanges):
			return "", fmt.Errorf("instance: %w", err)
		}
	}
	cur, err = r.a.GetOrgLockoutPolicy(ctx, r.orgID)
	if err != nil {
		return "", fmt.Errorf("organization: %w", err)
	}
	if next, ok := tighten(cur, want); ok && !cur.Default {
		switch err := r.a.UpdateOrgLockoutPolicy(ctx, r.orgID, next); {
		case err == nil:
			changed = true
		case !errors.Is(err, ErrNoChanges):
			return "", fmt.Errorf("organization: %w", err)
		}
	}
	if changed {
		return Updated, nil
	}
	return Unchanged, nil
}

// tighten returns cur with each count that locks out later than want's,
// or never, set to want's, and whether that changed anything.
func tighten(cur, want LockoutPolicy) (LockoutPolicy, bool) {
	next := LockoutPolicy{
		MaxPasswordAttempts: tightenCount(cur.MaxPasswordAttempts, want.MaxPasswordAttempts),
		MaxOTPAttempts:      tightenCount(cur.MaxOTPAttempts, want.MaxOTPAttempts),
	}
	return next, next.MaxPasswordAttempts != cur.MaxPasswordAttempts || next.MaxOTPAttempts != cur.MaxOTPAttempts
}

func tightenCount(cur, want uint64) uint64 {
	if want == 0 || (cur > 0 && cur <= want) {
		return cur
	}
	return want
}

// loginPolicy sets, in the instance's default login policy and in the
// bootstrap organization's own policy if it has one:
//
//   - the default redirect URI to the panel's root (panelRoot), on every
//     run: the login UI sends a user there when it holds no auth request,
//     such as after a password reset whose mail link was opened in another
//     browser or after an hour (Zitadel v4.23.2). Another value, set in the
//     console or for an earlier PANEL_DOMAIN, is replaced;
//   - when in.ForceMFA is set, a second factor at every sign-in (forceMfa).
//     A policy that offers no second factor first gets the authenticator
//     app (OTP), so users have one to set up. Zitadel's login policy cannot
//     single out administrators: it applies to every user of the instance
//     or of the organization. Unset leaves forceMfa as it is, so MFA forced
//     in the console stays forced.
func (r *runner) loginPolicy(ctx context.Context) (string, error) {
	want := panelRoot(r.in.PanelOrigin)
	cur, err := r.a.GetInstanceLoginPolicy(ctx)
	if err != nil {
		return "", fmt.Errorf("instance: %w", err)
	}
	changed, err := setLoginPolicy(ctx, cur, want, r.in.ForceMFA, r.a.AddInstanceSecondFactor, r.a.UpdateInstanceLoginPolicy)
	if err != nil {
		return "", fmt.Errorf("instance: %w", err)
	}
	cur, err = r.a.GetOrgLoginPolicy(ctx, r.orgID)
	if err != nil {
		return "", fmt.Errorf("organization: %w", err)
	}
	if !cur.Default {
		orgChanged, err := setLoginPolicy(ctx, cur, want, r.in.ForceMFA,
			func(ctx context.Context, factor string) error { return r.a.AddOrgSecondFactor(ctx, r.orgID, factor) },
			func(ctx context.Context, p LoginPolicy) error { return r.a.UpdateOrgLoginPolicy(ctx, r.orgID, p) })
		if err != nil {
			return "", fmt.Errorf("organization: %w", err)
		}
		changed = changed || orgChanged
	}
	if changed {
		return Updated, nil
	}
	return Unchanged, nil
}

// setLoginPolicy gives cur the default redirect URI redirect and, when
// forceMFA is set, offers OTP in it if it offers no second factor and
// forces MFA. One update carries both fields: an update built from the same
// read would reset the other. It reports whether anything changed.
func setLoginPolicy(ctx context.Context, cur LoginPolicy, redirect string, forceMFA bool,
	addFactor func(context.Context, string) error, update func(context.Context, LoginPolicy) error) (bool, error) {
	changed := false
	if forceMFA && len(cur.SecondFactors) == 0 {
		switch err := addFactor(ctx, SecondFactorOTP); {
		case err == nil:
			changed = true
		case !errors.Is(err, ErrAlreadyExists):
			return false, fmt.Errorf("offer the second factor %s: %w", SecondFactorOTP, err)
		}
	}
	next := cur
	next.DefaultRedirectURI = redirect
	next.ForceMFA = cur.ForceMFA || forceMFA
	if next.DefaultRedirectURI != cur.DefaultRedirectURI || next.ForceMFA != cur.ForceMFA {
		switch err := update(ctx, next); {
		case err == nil:
			changed = true
		case !errors.Is(err, ErrNoChanges):
			return false, fmt.Errorf("update: %w", err)
		}
	}
	return changed, nil
}

// otherAdmin handles a first admin that is missing or does not qualify. The
// step is skipped, with a warning, while an active (or locked) human user
// of the organization holds an active authorization with the admin role on
// the project; otherwise it fails with the way to recover.
func (r *runner) otherAdmin(ctx context.Context) (string, error) {
	email := r.in.AdminEmail
	as, err := r.a.ListProjectAuthorizations(ctx, r.orgID, r.projectID)
	if err != nil {
		return "", fmt.Errorf("list the authorizations on the project: %w", err)
	}
	var ids []string
	for _, x := range as {
		if x.Active && x.OrgID == r.orgID && x.ProjectID == r.projectID && slices.Contains(x.RoleKeys, AdminRoleKey) &&
			!slices.Contains(ids, x.UserID) {
			ids = append(ids, x.UserID)
		}
	}
	if len(ids) > 0 {
		us, err := r.a.FindUsers(ctx, r.orgID, ids)
		if err != nil {
			return "", fmt.Errorf("find the users holding the admin role: %w", err)
		}
		if slices.ContainsFunc(us, func(u User) bool {
			return u.Human && usable(u.State) && u.OrgID == r.orgID && slices.Contains(ids, u.ID)
		}) {
			r.warn("admin grant: the first admin for ADMIN_EMAIL %q was not found or does not qualify; the instance already has an active administrator, so nothing was granted", email)
			return Skipped, nil
		}
	}
	return "", fmt.Errorf("no account qualifies as the first admin for ADMIN_EMAIL %q, and no active human user of organization %s holds an active grant of the %s role on the project. "+
		"The first admin must be a user of organization %s, with ADMIN_EMAIL as user name, active, and with ADMIN_EMAIL as verified e-mail address. "+
		"To recover, reactivate that account in Zitadel, or set its user name and its verified e-mail address to ADMIN_EMAIL",
		email, r.orgID, AdminRoleKey, r.orgID)
}

// warn writes one warning line to in.Warn.
func (r *runner) warn(format string, a ...any) {
	if r.in.Warn != nil {
		fmt.Fprintf(r.in.Warn, "bootstrap: warning: "+format+"\n", a...)
	}
}

func (s *SMTPSettings) config() SMTPConfig {
	return SMTPConfig{
		SenderAddress: s.From,
		SenderName:    s.FromName,
		Host:          net.JoinHostPort(s.Host, s.Port),
		User:          s.User,
		TLS:           s.TLS,
	}
}

func (s *SMTPSettings) auth() string {
	if s.User != "" {
		return AuthPlain
	}
	return AuthNone
}

// smtpProvider ensures one active provider described smtpDescription with
// the configured settings. Without SMTP settings it is skipped and changes
// nothing, not even a provider it created earlier. It fails when several
// providers carry that description.
func (r *runner) smtpProvider(ctx context.Context) (string, error) {
	s := r.in.SMTP
	if s == nil {
		return Skipped, nil
	}
	want := s.config()
	list, err := r.a.ListSMTPProviders(ctx)
	if err != nil {
		return "", fmt.Errorf("find: %w", err)
	}
	cur, err := only(list, func(p SMTPProvider) bool { return p.Description == smtpDescription },
		fmt.Sprintf("SMTP providers described %q", smtpDescription))
	if err != nil {
		return "", err
	}
	replaced := false
	if cur != nil && cur.Auth != s.auth() {
		// Changing the authentication kind needs the kind in the update,
		// which hits the password defect of Zitadel v4.22.1: replace the
		// provider instead.
		if err := r.a.DeleteSMTPProvider(ctx, cur.ID); err != nil {
			return "", fmt.Errorf("delete to change the authentication kind: %w", err)
		}
		cur, replaced = nil, true
	}
	if cur == nil {
		password := ""
		if s.User != "" {
			password = s.Password
		}
		id, err := r.a.CreateSMTPProvider(ctx, smtpDescription, want, password)
		if err != nil {
			return "", fmt.Errorf("create: %w", err)
		}
		r.smtpID, r.smtpCreated = id, true
		if err := r.a.ActivateSMTPProvider(ctx, id); err != nil {
			return "", fmt.Errorf("activate: %w", err)
		}
		if replaced {
			return Updated, nil
		}
		return Created, nil
	}
	r.smtpID = cur.ID
	changed := false
	if cur.Config != want {
		// Without the password: Zitadel v4.22.1 loses an update carrying
		// one. The password follows in its own step.
		err := r.a.UpdateSMTPProvider(ctx, cur.ID, smtpDescription, want)
		if err != nil && !errors.Is(err, ErrNoChanges) {
			return "", fmt.Errorf("update: %w", err)
		}
		changed = err == nil
	}
	if !cur.Active {
		if err := r.a.ActivateSMTPProvider(ctx, cur.ID); err != nil {
			return "", fmt.Errorf("activate: %w", err)
		}
		changed = true
	}
	if changed {
		return Updated, nil
	}
	return Unchanged, nil
}

// smtpPassword sets the password of an existing provider with
// authentication. Zitadel never returns the stored password, so whether
// SMTP_PASSWORD changed cannot be known: it is set on every run, and this
// step never reports unchanged. It is skipped without SMTP, without
// SMTP_USER and after a create in this run, which carried the password.
func (r *runner) smtpPassword(ctx context.Context) (string, error) {
	s := r.in.SMTP
	if s == nil || s.User == "" || r.smtpCreated {
		return Skipped, nil
	}
	if err := r.a.SetSMTPPassword(ctx, r.smtpID, s.Password); err != nil {
		return "", err
	}
	return Updated, nil
}

// syncPAT keeps the previous PAT while it authenticates the sync user and
// its recorded ID is one of the sync user's PATs, and issues a new one
// otherwise. The ID matters: the cleanup after the write revokes every
// other PAT. A failed check fails the step: issuing on every transient
// error would pile up PATs.
func (r *runner) syncPAT(ctx context.Context) (string, error) {
	if p := r.in.Previous; p != nil && p.SyncPAT != "" && p.SyncPATID != "" {
		owner, err := r.a.PATOwner(ctx, p.SyncPAT)
		if err != nil {
			return "", fmt.Errorf("check the previous PAT: %w", err)
		}
		if owner == r.syncUserID {
			pats, err := r.a.ListPATs(ctx, r.syncUserID)
			if err != nil {
				return "", fmt.Errorf("list: %w", err)
			}
			if slices.ContainsFunc(pats, func(t PAT) bool { return t.ID == p.SyncPATID && t.UserID == r.syncUserID }) {
				r.syncToken, r.syncTokenID = p.SyncPAT, p.SyncPATID
				return Unchanged, nil
			}
		}
	}
	pat, err := r.a.IssuePAT(ctx, r.syncUserID, syncPATExpiry)
	if err != nil {
		return "", fmt.Errorf("issue: %w", err)
	}
	if pat.Token == "" || pat.ID == "" {
		return "", errors.New("the issued PAT or its ID is empty")
	}
	r.syncToken, r.syncTokenID = pat.Token, pat.ID
	return Created, nil
}

// revokeOtherSyncPATs revokes every PAT of the sync user except keepID, the
// one the bootstrap file records. It runs only after the file was written.
// A failed revocation does not stop the others.
func revokeOtherSyncPATs(ctx context.Context, a Admin, userID, keepID string) (string, error) {
	if userID == "" || keepID == "" {
		return "", errors.New("no sync user or recorded PAT ID")
	}
	pats, err := a.ListPATs(ctx, userID)
	if err != nil {
		return "", fmt.Errorf("list: %w", err)
	}
	var errs []string
	revoked := 0
	for _, p := range pats {
		if p.ID == keepID || p.UserID != userID {
			continue
		}
		if err := a.RevokePAT(ctx, userID, p.ID); err != nil {
			errs = append(errs, fmt.Sprintf("revoke PAT %s: %v", p.ID, err))
			continue
		}
		revoked++
	}
	if len(errs) > 0 {
		return "", errors.New(strings.Join(errs, "; "))
	}
	if revoked == 0 {
		return Unchanged, nil
	}
	return Updated, nil
}
