package bootstrap

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/config"
)

func TestEnsureWebAppUpdatesRedirectsWhenDomainChanges(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	f.resetCalls()

	in := testInputs()
	in.PanelOrigin = "https://panel2.example.test"
	in.Previous = &first
	second, lines := mustRun(t, f, in)

	// The native app's redirect URIs are keyed on the panel's host.
	if !slices.Contains(lines, "app RdestStream Web: updated") || !slices.Contains(lines, "app RdestStream Android: updated") {
		t.Fatalf("lines %q; want both apps updated", lines)
	}
	// The login policy's default redirect URI moves with the panel.
	if w := f.writes(); !slices.Equal(w, []string{"UpdateApp", "UpdateApp", "UpdateInstanceLoginPolicy"}) {
		t.Fatalf("writes %v, want two UpdateApp and one UpdateInstanceLoginPolicy", w)
	}
	if got := f.instanceLogin.DefaultRedirectURI; got != "https://panel2.example.test/" {
		t.Fatalf("default redirect URI %q, want https://panel2.example.test/", got)
	}
	if got, want := f.app(second.ProjectID, NativeAppName).OIDC.RedirectURIs, []string{
		"pl.rdest.screenstream.dev:/auth/callback/panel2.example.test",
		"pl.rdest.screenstream:/auth/callback/panel2.example.test",
	}; !slices.Equal(got, want) {
		t.Fatalf("native app redirect URIs %q, want %q", got, want)
	}
	web := f.app(second.ProjectID, WebAppName).OIDC
	// The update carries the whole configuration: Zitadel resets omitted
	// fields, such as the refresh-token grant.
	want := OIDCConfig{
		RedirectURIs:             []string{"https://panel2.example.test/auth/callback"},
		PostLogoutRedirectURIs:   []string{"https://panel2.example.test/"},
		ResponseTypes:            []string{"OIDC_RESPONSE_TYPE_CODE"},
		GrantTypes:               []string{"OIDC_GRANT_TYPE_AUTHORIZATION_CODE", "OIDC_GRANT_TYPE_REFRESH_TOKEN"},
		AppType:                  "OIDC_APP_TYPE_WEB",
		AuthMethod:               "OIDC_AUTH_METHOD_TYPE_NONE",
		AccessTokenType:          "OIDC_TOKEN_TYPE_JWT",
		AccessTokenRoleAssertion: true,
	}
	if !oidcEqual(web, want) {
		t.Fatalf("web app config after the update:\n  %+v\nwant:\n  %+v", web, want)
	}
	if second.ClientID != first.ClientID || second.AppClientID != first.AppClientID {
		t.Fatal("client IDs changed")
	}
}

func oidcEqual(a, b OIDCConfig) bool {
	return slices.Equal(a.RedirectURIs, b.RedirectURIs) && slices.Equal(a.PostLogoutRedirectURIs, b.PostLogoutRedirectURIs) &&
		slices.Equal(a.ResponseTypes, b.ResponseTypes) && slices.Equal(a.GrantTypes, b.GrantTypes) &&
		a.AppType == b.AppType && a.AuthMethod == b.AuthMethod && a.AccessTokenType == b.AccessTokenType &&
		a.AccessTokenRoleAssertion == b.AccessTokenRoleAssertion && a.DevelopmentMode == b.DevelopmentMode
}

func TestNativeAppConfig(t *testing.T) {
	f := newFake()
	var warn bytes.Buffer
	in := testInputs()
	in.Warn = &warn
	res, _ := mustRun(t, f, in)
	want := OIDCConfig{
		RedirectURIs: []string{
			"pl.rdest.screenstream.dev:/auth/callback/panel.example.test",
			"pl.rdest.screenstream:/auth/callback/panel.example.test",
		},
		PostLogoutRedirectURIs:   []string{"pl.rdest.screenstream.dev:/auth/logout", "pl.rdest.screenstream:/auth/logout"},
		ResponseTypes:            []string{"OIDC_RESPONSE_TYPE_CODE"},
		GrantTypes:               []string{"OIDC_GRANT_TYPE_AUTHORIZATION_CODE", "OIDC_GRANT_TYPE_REFRESH_TOKEN"},
		AppType:                  "OIDC_APP_TYPE_NATIVE",
		AuthMethod:               "OIDC_AUTH_METHOD_TYPE_NONE",
		AccessTokenType:          "OIDC_TOKEN_TYPE_JWT",
		AccessTokenRoleAssertion: true,
		DevelopmentMode:          false,
	}
	if got := f.app(res.ProjectID, NativeAppName).OIDC; !oidcEqual(got, want) {
		t.Fatalf("native app config:\n  %+v\nwant:\n  %+v", got, want)
	}
	if warn.Len() != 0 {
		t.Fatalf("warnings %q, want none", warn.String())
	}
}

// panelHosts are PANEL_DOMAIN values with the key of the Android app's
// login redirect URI: "" for a host the app refuses, "IPv6" for an IPv6
// literal. The app reads the host with Android's java.net.URI (libcore
// URI.parseHostname: a label starts with a letter or digit, then letters,
// digits, '-' and '_', and does not end with '-'; in a host of two or more
// labels the last label starts with a letter) and computes the key with
// RedirectKey (RdestStream-Android, RedirectKeyTest): lower case, one
// trailing dot removed, the port dropped, a numeric last label only as four
// decimal octets without leading zeros.
var panelHosts = map[string]string{
	"stream.example.com":       "stream.example.com",
	"Stream.Example.COM":       "stream.example.com",
	"stream.example.com.":      "stream.example.com",
	"Stream.Example.COM.:8443": "stream.example.com",
	"stream.example.com:8443":  "stream.example.com",
	"XN--BCHER-KVA.example":    "xn--bcher-kva.example",
	"localhost:8443":           "localhost",
	"localhost.":               "localhost",
	"my_host.example.test":     "my_host.example.test",
	"a_.example":               "a_.example",
	"3com.example":             "3com.example",
	"3cx":                      "3cx",
	"192.0.2.10":               "192.0.2.10",
	"192.0.2.10:8443":          "192.0.2.10",
	"127.0.0.1":                "127.0.0.1",
	"0.0.0.0":                  "0.0.0.0",
	"10.0.0.1.example.test":    "10.0.0.1.example.test",

	"010.0.0.1":         "",
	"127.1":             "",
	"123":               "",
	"0x7f000001":        "",
	"1.2.3.0x4":         "",
	"256.1.1.1":         "",
	"192.0.2.10.":       "",
	"example.com..":     "",
	".example.com":      "",
	"-a.example":        "",
	"_a.example":        "",
	"a-.example":        "",
	"a.-b.example":      "",
	"example.1a":        "",
	"example.0xg":       "",
	"example.123":       "",
	"bücher.example":    "",
	"straße.example":    "",
	"İexample.com":      "",
	"\u212Aexample.com": "",
	"exa+mple.com":      "",

	"[2001:db8::1]":      "IPv6",
	"[::1]:8443":         "IPv6",
	"[::ffff:192.0.2.7]": "IPv6",
}

func TestAppRedirectKey(t *testing.T) {
	for host, want := range panelHosts {
		got, err := appRedirectKey("https://" + host)
		switch want {
		case "IPv6":
			if !errors.Is(err, errPanelIPv6) {
				t.Errorf("appRedirectKey(%q) = %q, %v; want errPanelIPv6", host, got, err)
			}
		case "":
			if err == nil || errors.Is(err, errPanelIPv6) {
				t.Errorf("appRedirectKey(%q) = %q, %v; want a refusal", host, got, err)
			}
		default:
			if err != nil || got != want {
				t.Errorf("appRedirectKey(%q) = %q, %v; want %q", host, got, err, want)
			}
		}
	}
	for _, origin := range []string{"https://", "https://exa%2Bmple.com"} {
		if got, err := appRedirectKey(origin); err == nil || errors.Is(err, errPanelIPv6) {
			t.Errorf("appRedirectKey(%q) = %q, %v; want a refusal", origin, got, err)
		}
	}
	// A zone, which checkDomain refuses in PANEL_DOMAIN.
	if got, err := appRedirectKey("https://[fe80::1%25eth0]"); !errors.Is(err, errPanelIPv6) {
		t.Errorf("appRedirectKey of a zoned IPv6 literal = %q, %v; want errPanelIPv6", got, err)
	}
}

// Bytes outside ASCII are refused before the host is lower-cased: Go folds
// U+0130 to 'i' and the Kelvin sign U+212A to 'k'.
func TestAppRedirectKeyRefusesNonASCIIBeforeLowerCasing(t *testing.T) {
	for _, host := range []string{"\u0130example.com", "\u212Aexample.com", "example.co\u212A"} {
		if got, err := appRedirectKey("https://" + host); err == nil || !strings.Contains(err.Error(), "A-label") {
			t.Errorf("appRedirectKey(%q) = %q, %v; want the A-label refusal", host, got, err)
		}
	}
}

// Each refusal names the rule the host broke, and only that rule: a single
// numeric label such as 123 is not told that its last label must start with
// a letter, which a single label need not.
func TestRedirectKeyOfHostNamesTheBrokenRule(t *testing.T) {
	const ipv4 = "is numeric, so the host must be an IPv4 address of four decimal octets without leading zeros and without a trailing dot, as the Android app requires"
	for host, want := range map[string]string{
		"123":           `ends in the label "123", which ` + ipv4,
		"123.":          `ends in the label "123", which ` + ipv4,
		"0x7f000001":    `ends in the label "0x7f000001", which ` + ipv4,
		"127.1":         `ends in the label "1", which ` + ipv4,
		"010.0.0.1":     `ends in the label "1", which ` + ipv4,
		"192.0.2.10.":   `ends in the label "10", which ` + ipv4,
		"example.123":   `ends in the label "123", which ` + ipv4,
		"example.1a":    `ends in the label "1a", which starts with a digit: the last label of a name with two or more labels starts with a letter, as the Android app requires`,
		"example.0xg":   `ends in the label "0xg", which starts with a digit: the last label of a name with two or more labels starts with a letter, as the Android app requires`,
		"-a.example":    `has the label "-a", which starts with '-': a label starts with a letter or a digit, as the Android app requires`,
		"_a.example":    `has the label "_a", which starts with '_': a label starts with a letter or a digit, as the Android app requires`,
		"a-.example":    `has the label "a-", which ends with '-', which the Android app refuses`,
		"exa+mple.com":  `has the label "exa+mple", which holds '+': a label holds only letters, digits, '-' and '_', as the Android app requires`,
		"example.com..": `has an empty label (two dots in a row, or a leading dot), which the Android app refuses`,
		".example.com":  `has an empty label (two dots in a row, or a leading dot), which the Android app refuses`,
		"\u0130x.com":   "must be ASCII: write an internationalized domain name in its A-label form (xn--...)",
	} {
		_, err := redirectKeyOfHost(host)
		if err == nil || err.Error() != want {
			t.Errorf("redirectKeyOfHost(%q) error = %v\nwant %s", host, err, want)
		}
		if err != nil && (host == "123" || host == "123.") && strings.Contains(err.Error(), "starts with a letter") {
			t.Errorf("redirectKeyOfHost(%q) names the last-label letter rule, which a single label need not meet: %v", host, err)
		}
	}
}

// Exactly the two keyed redirect URIs; never the bare :/auth of earlier
// releases; development mode off whatever the panel origin.
func TestNativeAppConfigRegistersOnlyTheKeyedRedirectURIs(t *testing.T) {
	for origin, key := range map[string]string{
		"https://stream.example.com":      "stream.example.com",
		"https://Stream.Example.COM.":     "stream.example.com",
		"https://stream.example.com:8443": "stream.example.com",
		"https://192.0.2.10":              "192.0.2.10",
		"https://xn--bcher-kva.example":   "xn--bcher-kva.example",
		"https://[2001:db8::1]":           "",
		"https://[2001:db8::1]:8443":      "",
		"https://010.0.0.1":               "",
	} {
		c := nativeAppConfig(origin)
		// Without a key, one URI outside /auth/callback/, which the app never
		// accepts a login return on.
		want := []string{"pl.rdest.screenstream:/auth/unused"}
		if key != "" {
			want = []string{"pl.rdest.screenstream.dev:/auth/callback/" + key, "pl.rdest.screenstream:/auth/callback/" + key}
		}
		if !slices.Equal(c.RedirectURIs, want) {
			t.Errorf("%s: redirect URIs %q, want %q", origin, c.RedirectURIs, want)
		}
		for _, legacy := range []string{"pl.rdest.screenstream:/auth", "pl.rdest.screenstream.dev:/auth"} {
			if slices.Contains(c.RedirectURIs, legacy) {
				t.Errorf("%s: redirect URIs %q contain %s", origin, c.RedirectURIs, legacy)
			}
		}
		if !slices.Equal(c.PostLogoutRedirectURIs, []string{"pl.rdest.screenstream.dev:/auth/logout", "pl.rdest.screenstream:/auth/logout"}) {
			t.Errorf("%s: post-logout URIs %q", origin, c.PostLogoutRedirectURIs)
		}
		if c.DevelopmentMode || c.AppType != "OIDC_APP_TYPE_NATIVE" {
			t.Errorf("%s: development mode %v, app type %s; want off, native", origin, c.DevelopmentMode, c.AppType)
		}
	}
}

// An IPv6 panel: the native app's only redirect URI is the placeholder,
// and the run says so in one warning.
func TestNativeAppOnIPv6PanelRegistersOnlyThePlaceholder(t *testing.T) {
	f := newFake()
	var warn bytes.Buffer
	in := testInputs()
	in.PanelOrigin = "https://[2001:db8::1]"
	in.Warn = &warn
	res, lines := mustRun(t, f, in)
	if !slices.Contains(lines, "app RdestStream Android: created") {
		t.Fatalf("lines %q; want the native app created", lines)
	}
	if got := f.app(res.ProjectID, NativeAppName).OIDC.RedirectURIs; !slices.Equal(got, []string{"pl.rdest.screenstream:/auth/unused"}) {
		t.Fatalf("native app redirect URIs %q, want only the placeholder", got)
	}
	checkIPv6Warning(t, warn.String())
}

// checkIPv6Warning wants exactly one warning, which says what bootstrap did.
func checkIPv6Warning(t *testing.T, w string) {
	t.Helper()
	want := "bootstrap: warning: app RdestStream Android: PANEL_DOMAIN is an IPv6 address, which the app's login redirect URI cannot carry; " +
		"the app cannot log in to this server, and the application's only redirect URI is pl.rdest.screenstream:/auth/unused, on which the app accepts no login\n"
	if w != want {
		t.Fatalf("warnings %q, want %q", w, want)
	}
}

// A panel that moves to an IPv6 address: the keyed URIs are replaced by the
// placeholder, which stays on later runs, and a move back restores the keys.
func TestNativeAppPanelMovingToIPv6LeavesOnlyThePlaceholder(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	for run, want := range []string{"updated", "unchanged"} {
		var warn bytes.Buffer
		in := testInputs()
		in.PanelOrigin = "https://[2001:db8::1]:8443"
		in.Previous = &first
		in.Warn = &warn
		_, lines := mustRun(t, f, in)
		if !slices.Contains(lines, "app RdestStream Android: "+want) {
			t.Fatalf("run %d: lines %q; want the native app %s", run+1, lines, want)
		}
		if got := f.app(first.ProjectID, NativeAppName).OIDC.RedirectURIs; !slices.Equal(got, []string{"pl.rdest.screenstream:/auth/unused"}) {
			t.Fatalf("run %d: native app redirect URIs %q, want only the placeholder", run+1, got)
		}
		checkIPv6Warning(t, warn.String())
	}
	var warn bytes.Buffer
	in := testInputs()
	in.Previous = &first
	in.Warn = &warn
	_, lines := mustRun(t, f, in)
	if !slices.Contains(lines, "app RdestStream Android: updated") || warn.Len() != 0 {
		t.Fatalf("lines %q, warnings %q; want the native app updated without a warning", lines, warn.String())
	}
	if got := f.app(first.ProjectID, NativeAppName).OIDC; !oidcEqual(got, nativeAppConfig(testPanel)) {
		t.Fatalf("native app config %+v, want %+v", got, nativeAppConfig(testPanel))
	}
}

// An application registered by an earlier release, with the bare :/auth,
// is rewritten to the keyed URIs.
func TestNativeAppLegacyRedirectURIsAreReplaced(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	f.app(first.ProjectID, NativeAppName).OIDC.RedirectURIs = []string{"pl.rdest.screenstream.dev:/auth", "pl.rdest.screenstream:/auth"}
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	_, lines := mustRun(t, f, in)
	if !slices.Contains(lines, "app RdestStream Android: updated") || !slices.Equal(f.writes(), []string{"UpdateApp"}) {
		t.Fatalf("lines %q, writes %v; want the native app updated once", lines, f.writes())
	}
	if got := f.app(first.ProjectID, NativeAppName).OIDC; !oidcEqual(got, nativeAppConfig(testPanel)) {
		t.Fatalf("native app config %+v, want %+v", got, nativeAppConfig(testPanel))
	}
}

func TestNativeAppDriftIsCorrected(t *testing.T) {
	for name, drift := range map[string]func(c *OIDCConfig){
		"development mode": func(c *OIDCConfig) { c.DevelopmentMode = true },
		"another host's key": func(c *OIDCConfig) {
			c.RedirectURIs = append(c.RedirectURIs, "pl.rdest.screenstream:/auth/callback/other.example.test")
		},
		"a wildcard redirect URI": func(c *OIDCConfig) { c.RedirectURIs = append(c.RedirectURIs, "pl.rdest.screenstream:/auth/callback/*") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			first, _ := mustRun(t, f, testInputs())
			drift(&f.app(first.ProjectID, NativeAppName).OIDC)
			f.resetCalls()
			in := testInputs()
			in.Previous = &first
			_, lines := mustRun(t, f, in)
			if !slices.Contains(lines, "app RdestStream Android: updated") || !slices.Equal(f.writes(), []string{"UpdateApp"}) {
				t.Fatalf("lines %q, writes %v; want the native app updated once", lines, f.writes())
			}
			if got := f.app(first.ProjectID, NativeAppName).OIDC; !oidcEqual(got, nativeAppConfig(testPanel)) {
				t.Fatalf("native app config %+v, want %+v", got, nativeAppConfig(testPanel))
			}
		})
	}
}

// Zitadel may list URIs in another order; that is no difference.
func TestAppURIOrderIsNoChange(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	a := f.app(first.ProjectID, NativeAppName)
	slices.Reverse(a.OIDC.RedirectURIs)
	slices.Reverse(a.OIDC.GrantTypes)
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	mustRun(t, f, in)
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes %v, want none", w)
	}
}

func TestCorrectsDriftedObjects(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	sync := f.machine(SyncUserName)
	f.projects[0].RoleAssertion = false
	f.roles[first.ProjectID][0].DisplayName = "Renamed"
	sync.Name = "Renamed"
	f.members[sync.ID] = []string{"ORG_OWNER", "ORG_USER_MANAGER"}
	f.app(first.ProjectID, NativeAppName).OIDC.GrantTypes = []string{"OIDC_GRANT_TYPE_AUTHORIZATION_CODE"}
	f.resetCalls()

	in := testInputs()
	in.Previous = &first
	_, lines := mustRun(t, f, in)

	wantLines(t, lines,
		"project RdestStream: updated",
		"role admin: updated",
		"app RdestStream Web: unchanged",
		"app RdestStream Android: updated",
		"machine user rdeststream-sync: updated",
		"org role ORG_USER_MANAGER: updated",
		"admin grant: unchanged",
		"admin unlock: unchanged",
		"admin second factors: skipped",
		"lockout policy: unchanged",
		"login policy: unchanged",
		"smtp provider: skipped",
		"smtp password: skipped",
		"sync PAT: unchanged",
	)
	if !f.projects[0].RoleAssertion || f.roles[first.ProjectID][0].DisplayName != "Administrator" || sync.Name != "RdestStream user sync" {
		t.Fatal("project, role or machine user not corrected")
	}
	if got := f.members[sync.ID]; !slices.Equal(got, []string{"ORG_USER_MANAGER"}) {
		t.Fatalf("sync user org roles %v, want exactly ORG_USER_MANAGER", got)
	}
	if got := f.app(first.ProjectID, NativeAppName).OIDC.GrantTypes; len(got) != 2 {
		t.Fatalf("native app grant types %v, want both", got)
	}
}

// A create that reports a duplicate (a concurrent run created the object
// after the lookup) falls back to a second lookup instead of failing.
func TestCreateRaceFallsBackToLookup(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	for _, op := range []string{"FindProjects", "FindRoles", "FindApps", "FindMachineUsers", "FindOrgMembers", "FindAuthorizations"} {
		f.blind[op] = 1
	}
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	second, lines := mustRun(t, f, in)
	for _, l := range lines {
		if !strings.HasSuffix(l, ": unchanged") && !strings.HasSuffix(l, ": skipped") {
			t.Errorf("line %q is neither unchanged nor skipped", l)
		}
	}
	if f.count("CreateProject") != 1 || f.count("CreateMachineUser") != 1 {
		t.Fatalf("calls %v; want the creates attempted", f.calls)
	}
	if second != first || len(f.projects) != 1 || len(f.machines) != 1 || len(f.authz) != 1 {
		t.Fatal("the race fallback duplicated an object or changed the result")
	}
}

func TestGrantsAdminToUserWithAdminEmail(t *testing.T) {
	t.Run("new grant", func(t *testing.T) {
		f := newFake()
		f.humans = append(f.humans, Human{ID: "human-other", Username: "other", OrgID: "org-1", State: UserStateActive, Email: "other@example.test", EmailVerified: true})
		in := testInputs()
		in.AdminEmail = "Admin@Example.TEST"
		res, _ := mustRun(t, f, in)
		if len(f.authz) != 1 {
			t.Fatalf("%d authorizations, want 1", len(f.authz))
		}
		a := f.authz[0]
		if a.UserID != "human-admin" || a.ProjectID != res.ProjectID || a.OrgID != f.orgID || !slices.Equal(a.RoleKeys, []string{"admin"}) || !a.Active {
			t.Fatalf("authorization user %q project %q org %q roles %v active %v; want human-admin, the project, %q, [admin], active", a.UserID, a.ProjectID, a.OrgID, a.RoleKeys, a.Active, f.orgID)
		}
	})
	t.Run("grant without admin keeps its roles", func(t *testing.T) {
		f := newFake()
		first, _ := mustRun(t, f, testInputs())
		f.authz[0].RoleKeys = []string{"viewer"}
		f.resetCalls()
		in := testInputs()
		in.Previous = &first
		_, lines := mustRun(t, f, in)
		if got := f.authz[0].RoleKeys; !slices.Equal(got, []string{"viewer", "admin"}) {
			t.Fatalf("roles %v, want [viewer admin]", got)
		}
		if !slices.Contains(lines, "admin grant: updated") {
			t.Fatalf("lines %q lack admin grant: updated", lines)
		}
	})
	t.Run("several users with the e-mail: the first admin", func(t *testing.T) {
		f := newFake()
		imposter := defaultAdmin()
		imposter.ID, imposter.Username = "human-imposter", "imposter"
		f.humans = []Human{imposter, defaultAdmin()}
		mustRun(t, f, testInputs())
		if len(f.authz) != 1 || f.authz[0].UserID != "human-admin" {
			t.Fatal("admin granted to the wrong user")
		}
	})
}

// grantWrites are the calls that grant or restore a role.
var grantWrites = []string{"CreateAuthorization", "UpdateAuthorization", "ActivateAuthorization"}

func wantNoGrant(t *testing.T, f *fakeZitadel) {
	t.Helper()
	for _, op := range grantWrites {
		if n := f.count(op); n != 0 {
			t.Fatalf("%s called %d times, want 0", op, n)
		}
	}
}

// wantRecoveryError checks the admin grant failure: it names ADMIN_EMAIL,
// the conditions of the first admin and the way to recover.
func wantRecoveryError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("Run succeeded; want the admin grant to fail")
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "admin grant: ") {
		t.Fatalf("error %q does not name the admin grant step", msg)
	}
	for _, want := range []string{
		`ADMIN_EMAIL "` + testAdminEmail + `"`,
		"a user of organization org-1",
		"with ADMIN_EMAIL as user name, active, and with ADMIN_EMAIL as verified e-mail address",
		"reactivate that account",
		"set its user name and its verified e-mail address to ADMIN_EMAIL",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q lacks %q", msg, want)
		}
	}
}

// firstAdminSpoilers make the first admin stop qualifying. A locked account
// still qualifies: see TestLockedFirstAdminStaysTheFirstAdmin.
var firstAdminSpoilers = map[string]func(h *Human){
	"another organization": func(h *Human) { h.OrgID = "org-foreign" },
	"renamed":              func(h *Human) { h.Username = "renamed" },
	"inactive":             func(h *Human) { h.State = "USER_STATE_INACTIVE" },
	"e-mail changed":       func(h *Human) { h.Email = "new-address@example.test" },
	"unverified e-mail":    func(h *Human) { h.EmailVerified = false },
}

// Only the first admin qualifies: an active user of the bootstrap
// organization whose user name and verified e-mail are ADMIN_EMAIL. On a
// fresh instance, a single account holding the address that fails any
// condition gets nothing, and without another administrator the step fails.
func TestAdminGrantRequiresTheFirstAdmin(t *testing.T) {
	for name, spoil := range firstAdminSpoilers {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			spoil(&f.humans[0])
			_, _, err := runFake(t, f, testInputs())
			wantRecoveryError(t, err)
			wantNoGrant(t, f)
		})
	}
	t.Run("two qualifying users", func(t *testing.T) {
		f := newFake()
		twin := defaultAdmin()
		twin.ID = "human-twin"
		f.humans = append(f.humans, twin)
		_, _, err := runFake(t, f, testInputs())
		if err == nil || !strings.Contains(err.Error(), "ADMIN_EMAIL") || len(f.authz) != 0 {
			t.Fatalf("Run error %v, %d authorizations; want an error naming ADMIN_EMAIL and none", err, len(f.authz))
		}
	})
}

// addAdmin adds an active human user of the bootstrap organization with an
// active grant of the admin role (and another role) on projectID.
func (f *fakeZitadel) addAdmin(id, projectID string) *fakeAuthz {
	f.humans = append(f.humans, Human{ID: id, Username: id + "@example.test", OrgID: f.orgID, State: UserStateActive, Email: id + "@example.test", EmailVerified: true})
	a := &fakeAuthz{Authorization{ID: f.id("authz"), UserID: id, ProjectID: projectID, OrgID: f.orgID, RoleKeys: []string{"viewer", AdminRoleKey}, Active: true}}
	f.authz = append(f.authz, a)
	return a
}

// afterFirstRun runs the bootstrap once against f, applies change with the
// project's ID and returns the inputs of the next run, the calls reset.
func afterFirstRun(t *testing.T, f *fakeZitadel, change func(projectID string)) Inputs {
	t.Helper()
	first, _ := mustRun(t, f, testInputs())
	change(first.ProjectID)
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	return in
}

// The step makes sure that the instance has an administrator: once the
// first admin no longer qualifies, another active human administrator of
// the organization is enough, and nobody is granted anything.
func TestAdminStepSkipsWhenAnotherActiveAdminExists(t *testing.T) {
	spoilers := map[string]func(f *fakeZitadel){"deleted": func(f *fakeZitadel) { f.humans = f.humans[1:] }}
	for name, spoil := range firstAdminSpoilers {
		spoilers[name] = func(f *fakeZitadel) { spoil(&f.humans[0]) }
	}
	for name, spoil := range spoilers {
		t.Run(name, func(t *testing.T) {
			s := testSettings(t)
			f := newFake()
			if code, _, stderr := executeFake(t, s, f); code != 0 {
				t.Fatalf("first run: exit %d, stderr %q", code, stderr)
			}
			res, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
			f.addAdmin("human-other", res.ProjectID)
			// The first admin's own grant stays active, but the account
			// no longer qualifies: it is not reactivated or extended.
			f.authz[0].RoleKeys = []string{"viewer"}
			spoil(f)
			f.resetCalls()
			code, lines, stderr := executeFake(t, s, f)
			if code != 0 {
				t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
			}
			if !slices.Contains(lines, "admin grant: skipped") {
				t.Fatalf("lines %q lack admin grant: skipped", lines)
			}
			wantNoGrant(t, f)
			if !strings.HasPrefix(stderr, "bootstrap: warning: admin grant: ") || strings.Count(stderr, "\n") != 1 ||
				!strings.Contains(stderr, testAdminEmail) || !strings.Contains(stderr, "already has an active administrator") {
				t.Fatalf("stderr %q; want one warning line naming ADMIN_EMAIL", stderr)
			}
			if w := f.writes(); len(w) != 0 {
				t.Fatalf("writes %v, want none", w)
			}
		})
	}
}

// The first admin itself still counts as an administrator while it is an
// active human user of the organization with an active admin grant, even
// after it was renamed or its e-mail changed.
func TestFirstAdminThatNoLongerQualifiesStillCountsAsAdministrator(t *testing.T) {
	for _, name := range []string{"renamed", "e-mail changed", "unverified e-mail"} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			in := afterFirstRun(t, f, func(string) { firstAdminSpoilers[name](&f.humans[0]) })
			var warn bytes.Buffer
			in.Warn = &warn
			_, lines, err := runFake(t, f, in)
			if err != nil || !slices.Contains(lines, "admin grant: skipped") || strings.Count(warn.String(), "\n") != 1 {
				t.Fatalf("Run error %v, lines %q, warnings %q; want admin grant: skipped and one warning", err, lines, warn.String())
			}
			wantNoGrant(t, f)
		})
	}
}

func TestAdminStepFailsWhenNoAdminExists(t *testing.T) {
	cases := map[string]func(f *fakeZitadel){
		// The first admin's account fails a condition and with it the grant
		// it holds no longer counts.
		"first admin inactive with its grant": func(f *fakeZitadel) { f.humans[0].State = "USER_STATE_INACTIVE" },
		"first admin renamed, its grant inactive": func(f *fakeZitadel) {
			f.humans[0].Username = "renamed"
			f.authz[0].Active = false
		},
		"first admin deleted": func(f *fakeZitadel) { f.humans = f.humans[1:] },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			s := testSettings(t)
			f := newFake()
			if code, _, stderr := executeFake(t, s, f); code != 0 {
				t.Fatalf("first run: exit %d, stderr %q", code, stderr)
			}
			before, _ := os.ReadFile(s.BootstrapFile)
			change(f)
			f.resetCalls()
			code, lines, stderr := executeFake(t, s, f)
			if code != 1 || slices.Contains(lines, "admin grant: skipped") {
				t.Fatalf("exit %d, lines %q; want 1 and no skipped admin grant", code, lines)
			}
			msg, ok := strings.CutPrefix(strings.TrimSuffix(stderr, "\n"), "bootstrap: ")
			if !ok || strings.Contains(msg, "\n") {
				t.Fatalf("stderr %q; want one error line", stderr)
			}
			wantRecoveryError(t, errors.New(msg))
			wantNoGrant(t, f)
			if after, _ := os.ReadFile(s.BootstrapFile); !bytes.Equal(before, after) {
				t.Fatal("a failed run changed the file")
			}
		})
	}
}

// otherAdminFails sets up a second run in which the first admin no longer
// qualifies and the only other candidate is what add creates, and checks
// that the step fails and grants nothing.
func otherAdminFails(t *testing.T, add func(f *fakeZitadel, projectID string)) {
	t.Helper()
	f := newFake()
	in := afterFirstRun(t, f, func(pid string) {
		f.humans[0].State = "USER_STATE_INACTIVE"
		add(f, pid)
	})
	_, lines, err := runFake(t, f, in)
	if slices.Contains(lines, "admin grant: skipped") {
		t.Fatal("admin grant skipped")
	}
	wantRecoveryError(t, err)
	wantNoGrant(t, f)
}

func TestInactiveAdminAuthorizationDoesNotCount(t *testing.T) {
	otherAdminFails(t, func(f *fakeZitadel, pid string) { f.addAdmin("human-other", pid).Active = false })
}

func TestMachineUserAdminDoesNotCount(t *testing.T) {
	otherAdminFails(t, func(f *fakeZitadel, pid string) {
		f.machines = append(f.machines, &MachineUser{ID: "machine-admin", Username: "ci", Name: "CI", OrgID: f.orgID})
		f.authz = append(f.authz, &fakeAuthz{Authorization{ID: "authz-machine", UserID: "machine-admin", ProjectID: pid, OrgID: f.orgID, RoleKeys: []string{AdminRoleKey}, Active: true}})
	})
}

func TestInactiveUserWithAdminDoesNotCount(t *testing.T) {
	// USER_STATE_LOCKED counts: see TestLockedOtherAdminCounts.
	for _, state := range []string{"USER_STATE_INACTIVE", "USER_STATE_INITIAL"} {
		t.Run(state, func(t *testing.T) {
			otherAdminFails(t, func(f *fakeZitadel, pid string) {
				f.addAdmin("human-other", pid)
				f.humans[len(f.humans)-1].State = state
			})
		})
	}
}

// Only an authorization of the bootstrap organization on the project with
// the admin role, held by a user of that organization, counts.
func TestAdminOutsideTheScopeDoesNotCount(t *testing.T) {
	for name, spoil := range map[string]func(f *fakeZitadel, a *fakeAuthz){
		"user of another organization":          func(f *fakeZitadel, _ *fakeAuthz) { f.humans[len(f.humans)-1].OrgID = "org-foreign" },
		"authorization of another organization": func(_ *fakeZitadel, a *fakeAuthz) { a.OrgID = "org-foreign" },
		"authorization on another project":      func(_ *fakeZitadel, a *fakeAuthz) { a.ProjectID = "project-foreign" },
		"authorization without the admin role":  func(_ *fakeZitadel, a *fakeAuthz) { a.RoleKeys = []string{"viewer"} },
	} {
		t.Run(name, func(t *testing.T) {
			otherAdminFails(t, func(f *fakeZitadel, pid string) { spoil(f, f.addAdmin("human-other", pid)) })
		})
	}
	t.Run("user not among the authorized", func(t *testing.T) {
		// An active human user of the organization without a grant; the
		// fake lists every user whatever the requested IDs.
		otherAdminFails(t, func(f *fakeZitadel, pid string) {
			f.humans = append(f.humans, Human{ID: "human-plain", Username: "plain", OrgID: f.orgID, State: UserStateActive})
		})
	})
}

func TestInactiveAdminGrantIsReactivated(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	f.authz[0].Active = false
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	_, lines := mustRun(t, f, in)
	if !slices.Contains(lines, "admin grant: updated") || f.count("ActivateAuthorization") != 1 || f.count("UpdateAuthorization") != 0 || !f.authz[0].Active {
		t.Fatalf("lines %q, ActivateAuthorization %d, UpdateAuthorization %d, active %v; want updated, 1, 0, true",
			lines, f.count("ActivateAuthorization"), f.count("UpdateAuthorization"), f.authz[0].Active)
	}
	f.resetCalls()
	_, lines = mustRun(t, f, in)
	if !slices.Contains(lines, "admin grant: unchanged") {
		t.Fatalf("lines %q lack admin grant: unchanged", lines)
	}
}

func TestFailsClearlyWhenAdminUserIsMissing(t *testing.T) {
	f := newFake()
	f.humans = nil
	_, _, err := runFake(t, f, testInputs())
	wantRecoveryError(t, err)
	wantNoGrant(t, f)
}

func TestSMTPUnsetLeavesProviderAlone(t *testing.T) {
	f := newFake()
	f.smtp = []*fakeSMTP{
		{SMTPProvider{ID: "smtp-operator", Description: "set up in the console", Active: true, Auth: AuthPlain, Config: SMTPConfig{Host: "mail.example.test:465"}}, "x"},
		{SMTPProvider{ID: "smtp-ours", Description: smtpDescription, Auth: AuthNone, Config: SMTPConfig{Host: "old.example.test:25"}}, ""},
	}
	_, lines := mustRun(t, f, testInputs())
	for _, c := range f.calls {
		if strings.Contains(c, "SMTP") {
			t.Errorf("SMTP call %s with SMTP_HOST unset", c)
		}
	}
	if len(f.smtp) != 2 || !f.smtp[0].Active || f.smtp[1].Active {
		t.Fatal("SMTP providers changed")
	}
	if !slices.Contains(lines, "smtp provider: skipped") || !slices.Contains(lines, "smtp password: skipped") {
		t.Fatalf("lines %q lack the skipped SMTP lines", lines)
	}
}

// smtpCalls returns the SMTP operations among f's calls, in order.
func smtpCalls(f *fakeZitadel) []string {
	var c []string
	for _, x := range f.calls {
		if strings.Contains(x, "SMTP") {
			c = append(c, x)
		}
	}
	return c
}

func TestSMTPChangedUpdatesProvider(t *testing.T) {
	f := newFake()
	in := testInputs()
	in.SMTP = testSMTP()
	first, _ := mustRun(t, f, in)
	f.resetCalls()

	in.Previous = &first
	in.SMTP = testSMTP()
	in.SMTP.FromName = "RdestStream 2"
	in.SMTP.Password = "smtp-test-password-2"
	_, lines := mustRun(t, f, in)

	// Zitadel v4.22.1 loses an update that carries the password: the fields
	// go first without it, then the password through its own call.
	if got := smtpCalls(f); !slices.Equal(got, []string{"ListSMTPProviders", "UpdateSMTPProvider", "SetSMTPPassword"}) {
		t.Fatalf("SMTP calls %v, want list, update, set password", got)
	}
	p := f.smtp[0]
	want := SMTPConfig{SenderAddress: "noreply@example.test", SenderName: "RdestStream 2", Host: "smtp.example.test:587", User: "mailer", TLS: true}
	if len(f.smtp) != 1 || p.Config != want || p.password != "smtp-test-password-2" || !p.Active || p.Description != "rdeststream" {
		t.Fatalf("provider config %+v active %v; want %+v, active, the new password", p.Config, p.Active, want)
	}
	if !slices.Contains(lines, "smtp provider: updated") || !slices.Contains(lines, "smtp password: updated") {
		t.Fatalf("lines %q lack the SMTP updates", lines)
	}
}

func TestSMTPAuthKindChangeReplacesProvider(t *testing.T) {
	f := newFake()
	in := testInputs()
	in.SMTP = testSMTP()
	first, _ := mustRun(t, f, in)
	old := f.smtp[0].ID
	f.resetCalls()

	in.Previous = &first
	in.SMTP = testSMTP()
	in.SMTP.User, in.SMTP.Password = "", ""
	_, lines := mustRun(t, f, in)

	if got := smtpCalls(f); !slices.Equal(got, []string{"ListSMTPProviders", "DeleteSMTPProvider", "CreateSMTPProvider", "ActivateSMTPProvider"}) {
		t.Fatalf("SMTP calls %v, want list, delete, create, activate", got)
	}
	if len(f.smtp) != 1 || f.smtp[0].ID == old || f.smtp[0].Auth != AuthNone || !f.smtp[0].Active {
		t.Fatal("want one new active provider without authentication")
	}
	if !slices.Contains(lines, "smtp provider: updated") || !slices.Contains(lines, "smtp password: skipped") {
		t.Fatalf("lines %q lack smtp provider: updated and smtp password: skipped", lines)
	}
}

func TestSMTPInactiveProviderIsActivated(t *testing.T) {
	f := newFake()
	f.smtp = []*fakeSMTP{
		{SMTPProvider{ID: "smtp-operator", Description: "console", Active: true, Auth: AuthNone}, ""},
	}
	in := testInputs()
	in.SMTP = testSMTP()
	in.SMTP.User, in.SMTP.Password = "", ""
	first, _ := mustRun(t, f, in)
	// Someone activated another provider.
	f.smtp[0].Active, f.smtp[1].Active = true, false
	f.resetCalls()
	in.Previous = &first
	_, lines := mustRun(t, f, in)
	if got := smtpCalls(f); !slices.Equal(got, []string{"ListSMTPProviders", "ActivateSMTPProvider"}) {
		t.Fatalf("SMTP calls %v, want list, activate", got)
	}
	if len(f.smtp) != 2 || f.smtp[0].Active || !f.smtp[1].Active {
		t.Fatal("want ours active and the operator's kept, inactive")
	}
	if !slices.Contains(lines, "smtp provider: updated") {
		t.Fatalf("lines %q lack smtp provider: updated", lines)
	}
}

// Two providers carry the bootstrap's description: which one to keep is
// not the bootstrap's choice, so it changes neither.
func TestFailsOnTwoSMTPProvidersWithOurDescription(t *testing.T) {
	f := newFake()
	in := testInputs()
	in.SMTP = testSMTP()
	first, _ := mustRun(t, f, in)
	f.smtp = append(f.smtp, &fakeSMTP{SMTPProvider{ID: "smtp-twin", Description: smtpDescription, Auth: AuthNone, Config: SMTPConfig{Host: "other.example.test:25"}}, ""})
	f.resetCalls()
	in.Previous = &first
	_, _, err := runFake(t, f, in)
	if err == nil || !strings.HasPrefix(err.Error(), "smtp provider: ") || !strings.Contains(err.Error(), `2 SMTP providers described "rdeststream"`) {
		t.Fatalf("Run error %v; want the smtp provider step to fail on two providers", err)
	}
	if got := smtpCalls(f); !slices.Equal(got, []string{"ListSMTPProviders"}) || len(f.writes()) != 0 {
		t.Fatalf("SMTP calls %v, writes %v; want only the list and no writes", got, f.writes())
	}
}

// A same-named project of another organization comes first in Zitadel's
// list (v4.22.1); the bootstrap must neither use nor change it.
func TestIgnoresSameNamedProjectInAnotherOrganisation(t *testing.T) {
	f := newFake()
	foreign := &Project{ID: "project-foreign", Name: ProjectName, OrgID: "org-foreign"}
	f.projects = append(f.projects, foreign)
	first, lines := mustRun(t, f, testInputs())
	if lines[0] != "project RdestStream: created" || first.ProjectID == foreign.ID {
		t.Fatalf("first line %q, project %s; want our project created", lines[0], first.ProjectID)
	}
	if len(f.roles[foreign.ID]) != 0 || len(f.apps[foreign.ID]) != 0 || foreign.RoleAssertion {
		t.Fatal("the foreign project was changed")
	}
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	second, lines := mustRun(t, f, in)
	if lines[0] != "project RdestStream: unchanged" || second != first || len(f.writes()) != 0 {
		t.Fatalf("second run: first line %q, writes %v; want unchanged and none", lines[0], f.writes())
	}
}

// A same-named project of another organization granted to ours is listed
// as a grant row with our organization as the granted one; it is not ours.
func TestIgnoresForeignProjectGrantedToOurOrganisation(t *testing.T) {
	f := newFake()
	foreign := &Project{ID: "project-foreign", Name: ProjectName, OrgID: "org-foreign"}
	f.projects = append(f.projects, foreign)
	f.grants[foreign.ID] = []string{f.orgID}
	first, lines := mustRun(t, f, testInputs())
	if lines[0] != "project RdestStream: created" || first.ProjectID == foreign.ID {
		t.Fatalf("first line %q, project %s; want our project created", lines[0], first.ProjectID)
	}
	if len(f.roles[foreign.ID]) != 0 || len(f.apps[foreign.ID]) != 0 || foreign.RoleAssertion {
		t.Fatal("the foreign project was changed")
	}
	if a := f.authorization("human-admin", first.ProjectID); a == nil || len(f.authz) != 1 {
		t.Fatal("want the one admin grant on our project")
	}
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	second, lines := mustRun(t, f, in)
	if lines[0] != "project RdestStream: unchanged" || second != first || len(f.writes()) != 0 {
		t.Fatalf("second run: first line %q, writes %v; want unchanged and none", lines[0], f.writes())
	}
}

// A grant of the project to another organization lists the project once
// more per grant.
func TestProjectGrantRowIsNotADuplicate(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	f.grants[first.ProjectID] = []string{"org-foreign", "org-other"}
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	if _, lines := mustRun(t, f, in); lines[0] != "project RdestStream: unchanged" || len(f.writes()) != 0 {
		t.Fatalf("first line %q, writes %v; want unchanged and none", lines[0], f.writes())
	}
}

func TestFailsOnDuplicateProjectInOwnOrganisation(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	f.projects = append(f.projects, &Project{ID: "project-twin", Name: ProjectName, OrgID: f.orgID})
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	_, _, err := runFake(t, f, in)
	if err == nil || !strings.HasPrefix(err.Error(), "project RdestStream: find: 2 projects named") {
		t.Fatalf("Run error %v, want the duplicate project named", err)
	}
	if w := f.writes(); len(w) != 0 {
		t.Fatalf("writes %v, want none", w)
	}
}

// Every other lookup ignores candidates that are not an exact match in the
// bootstrap organization or project, and fails on two exact matches.
func TestFindersAcceptOnlyExactMatchesInScope(t *testing.T) {
	cases := []struct {
		op, step      string
		outside, twin func(f *fakeZitadel, r config.BootstrapResult) any
	}{
		{
			op: "FindRoles", step: "role admin",
			outside: func(*fakeZitadel, config.BootstrapResult) any {
				return []Role{{Key: "admin2", DisplayName: "x"}, {Key: "Admin", DisplayName: "x"}}
			},
			twin: func(*fakeZitadel, config.BootstrapResult) any {
				return []Role{{Key: "admin", DisplayName: "Administrator"}}
			},
		},
		{
			op: "FindApps", step: "app RdestStream Web",
			outside: func(_ *fakeZitadel, r config.BootstrapResult) any {
				return []App{
					{ID: "app-x", ClientID: "c-x", Name: WebAppName, ProjectID: "project-foreign"},
					{ID: "app-y", ClientID: "c-y", Name: WebAppName + " (old)", ProjectID: r.ProjectID},
				}
			},
			twin: func(_ *fakeZitadel, r config.BootstrapResult) any {
				return []App{{ID: "app-z", ClientID: "c-z", Name: WebAppName, ProjectID: r.ProjectID}}
			},
		},
		{
			op: "FindMachineUsers", step: "machine user rdeststream-sync",
			outside: func(*fakeZitadel, config.BootstrapResult) any {
				return []MachineUser{{ID: "m-x", Username: SyncUserName, Name: syncUserDisplayName, OrgID: "org-foreign"}}
			},
			twin: func(f *fakeZitadel, _ config.BootstrapResult) any {
				return []MachineUser{{ID: "m-z", Username: SyncUserName, Name: syncUserDisplayName, OrgID: f.orgID}}
			},
		},
		{
			op: "FindOrgMembers", step: "org role ORG_USER_MANAGER",
			outside: func(f *fakeZitadel, _ config.BootstrapResult) any {
				id := f.machine(SyncUserName).ID
				return []OrgMember{{UserID: id, Roles: []string{"PROJECT_OWNER"}}, {UserID: id, OrgID: "org-foreign", Roles: []string{"ORG_OWNER"}}}
			},
			twin: func(f *fakeZitadel, _ config.BootstrapResult) any {
				return []OrgMember{{UserID: f.machine(SyncUserName).ID, OrgID: f.orgID, Roles: []string{syncUserRole}}}
			},
		},
		{
			op: "FindAuthorizations", step: "admin grant",
			outside: func(_ *fakeZitadel, r config.BootstrapResult) any {
				return []Authorization{
					// Through a project grant: owned by another organization.
					{ID: "z-x", UserID: "human-admin", ProjectID: r.ProjectID, OrgID: "org-foreign", RoleKeys: []string{"viewer"}},
					{ID: "z-y", UserID: "human-admin", ProjectID: "project-foreign", OrgID: "org-1"},
				}
			},
			twin: func(f *fakeZitadel, r config.BootstrapResult) any {
				return []Authorization{{ID: "z-z", UserID: "human-admin", ProjectID: r.ProjectID, OrgID: f.orgID, RoleKeys: []string{"admin"}, Active: true}}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.op+" ignores candidates outside the scope", func(t *testing.T) {
			f := newFake()
			first, _ := mustRun(t, f, testInputs())
			f.extra[tc.op] = tc.outside(f, first)
			f.resetCalls()
			in := testInputs()
			in.Previous = &first
			second, lines := mustRun(t, f, in)
			if !slices.Contains(lines, tc.step+": unchanged") || len(f.writes()) != 0 || second != first {
				t.Fatalf("lines %q, writes %v; want %s unchanged and no writes", lines, f.writes(), tc.step)
			}
		})
		t.Run(tc.op+" fails on two matches", func(t *testing.T) {
			f := newFake()
			first, _ := mustRun(t, f, testInputs())
			f.extra[tc.op] = tc.twin(f, first)
			f.resetCalls()
			in := testInputs()
			in.Previous = &first
			_, _, err := runFake(t, f, in)
			if err == nil || !strings.HasPrefix(err.Error(), tc.step+": find: 2 ") || !strings.Contains(err.Error(), "want at most one") {
				t.Fatalf("Run error %v, want %s to fail on two matches", err, tc.step)
			}
			if w := f.writes(); len(w) != 0 {
				t.Fatalf("writes %v, want none", w)
			}
		})
	}
}

func TestWebAppDriftIsCorrected(t *testing.T) {
	for name, drift := range map[string]func(c *OIDCConfig){
		"auth method":                 func(c *OIDCConfig) { c.AuthMethod = "OIDC_AUTH_METHOD_TYPE_BASIC" },
		"access token type":           func(c *OIDCConfig) { c.AccessTokenType = "OIDC_TOKEN_TYPE_BEARER" },
		"access token role assertion": func(c *OIDCConfig) { c.AccessTokenRoleAssertion = false },
		"development mode":            func(c *OIDCConfig) { c.DevelopmentMode = true },
		"post-logout URIs": func(c *OIDCConfig) {
			c.PostLogoutRedirectURIs = append(c.PostLogoutRedirectURIs, "https://elsewhere.example.test/")
		},
		"redirect URIs":  func(c *OIDCConfig) { c.RedirectURIs = []string{"https://elsewhere.example.test/auth/callback"} },
		"response types": func(c *OIDCConfig) { c.ResponseTypes = append(c.ResponseTypes, "OIDC_RESPONSE_TYPE_ID_TOKEN") },
		"app type":       func(c *OIDCConfig) { c.AppType = "OIDC_APP_TYPE_USER_AGENT" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			first, _ := mustRun(t, f, testInputs())
			drift(&f.app(first.ProjectID, WebAppName).OIDC)
			f.resetCalls()
			in := testInputs()
			in.Previous = &first
			_, lines := mustRun(t, f, in)
			if !slices.Contains(lines, "app RdestStream Web: updated") || !slices.Equal(f.writes(), []string{"UpdateApp"}) {
				t.Fatalf("lines %q, writes %v; want the web app updated once", lines, f.writes())
			}
			if got := f.app(first.ProjectID, WebAppName).OIDC; !oidcEqual(got, webAppConfig(testPanel)) {
				t.Fatalf("web app config %+v, want %+v", got, webAppConfig(testPanel))
			}
		})
	}
}
