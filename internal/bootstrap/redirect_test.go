package bootstrap

import (
	"context"
	"io"
	"slices"
	"testing"
)

// The login policy's default redirect URI is where Zitadel's login UI sends
// a user it holds no auth request for: after a password reset whose link was
// opened in another browser than the one that asked for it, or after an
// hour (login v4.23.2, resolveRedirectUri in apps/login/src/lib/server/
// next-url.ts). Bootstrap sets it to the panel's root on every run.

// A fresh instance's policy has none: the first run sets the panel's root
// and leaves MFA and the second factors as they were; the second run
// changes nothing.
func TestLoginPolicySetsThePanelAsDefaultRedirectURI(t *testing.T) {
	f := newFake()
	first, lines := mustRun(t, f, testInputs())
	if got := stepLine(lines, "login policy"); got != Updated {
		t.Fatalf("login policy: %q, want %q", got, Updated)
	}
	if got := f.instanceLogin.DefaultRedirectURI; got != testPanel+"/" {
		t.Fatalf("instance default redirect URI %q, want %q", got, testPanel+"/")
	}
	if f.instanceLogin.ForceMFA || !slices.Equal(f.instanceLogin.SecondFactors, defaultSecondFactors()) {
		t.Fatalf("instance policy %+v, want MFA not forced and the default second factors", f.instanceLogin)
	}
	if w := loginWrites(f); !slices.Equal(w, []string{"UpdateInstanceLoginPolicy"}) {
		t.Fatalf("login writes %v, want one instance update", w)
	}

	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	_, lines = mustRun(t, f, in)
	if got := stepLine(lines, "login policy"); got != Unchanged {
		t.Fatalf("second run login policy: %q, want %q", got, Unchanged)
	}
	if w := loginWrites(f); len(w) != 0 {
		t.Fatalf("second run login writes %v, want none", w)
	}
}

// Another value, set in the console or by a run with another PANEL_DOMAIN,
// is replaced, as bootstrap replaces forceMfa when it forces MFA.
func TestLoginPolicyReplacesAnotherDefaultRedirectURI(t *testing.T) {
	f := newFake()
	f.instanceLogin.DefaultRedirectURI = "https://portal.example.test/start"
	_, lines := mustRun(t, f, testInputs())
	if got := stepLine(lines, "login policy"); got != Updated {
		t.Fatalf("login policy: %q, want %q", got, Updated)
	}
	if got := f.instanceLogin.DefaultRedirectURI; got != testPanel+"/" {
		t.Fatalf("instance default redirect URI %q, want %q", got, testPanel+"/")
	}
}

// The login UI asks for the login settings of the user's organization,
// which are its own policy if it has one (query.LoginPolicyByID): the
// bootstrap organization's own policy gets the value too.
func TestLoginPolicyDefaultRedirectURIOfTheOrganization(t *testing.T) {
	f := newFake()
	f.orgLogin = &LoginPolicy{SecondFactors: []string{"SECOND_FACTOR_TYPE_U2F"}}
	_, lines := mustRun(t, f, testInputs())
	if got := stepLine(lines, "login policy"); got != Updated {
		t.Fatalf("login policy: %q, want %q", got, Updated)
	}
	if f.instanceLogin.DefaultRedirectURI != testPanel+"/" || f.orgLogin.DefaultRedirectURI != testPanel+"/" {
		t.Fatalf("default redirect URIs %q (instance) and %q (organization), want %q", f.instanceLogin.DefaultRedirectURI,
			f.orgLogin.DefaultRedirectURI, testPanel+"/")
	}
	if f.orgLogin.ForceMFA || !slices.Equal(f.orgLogin.SecondFactors, []string{"SECOND_FACTOR_TYPE_U2F"}) {
		t.Fatalf("organization policy %+v, want MFA not forced and its second factor kept", *f.orgLogin)
	}
	if w := loginWrites(f); !slices.Equal(w, []string{"UpdateInstanceLoginPolicy", "UpdateOrgLoginPolicy"}) {
		t.Fatalf("login writes %v, want one update of each policy", w)
	}
}

// With ZITADEL_FORCE_MFA one update of each policy carries both: a second
// update built from the same read would undo the first, because Zitadel
// replaces every field of a login policy.
func TestLoginPolicyForcedMFAAndDefaultRedirectURIInOneUpdate(t *testing.T) {
	f := newFake()
	f.orgLogin = &LoginPolicy{}
	_, lines := mustRun(t, f, forceMFAInputs())
	if got := stepLine(lines, "login policy"); got != Updated {
		t.Fatalf("login policy: %q, want %q", got, Updated)
	}
	for name, p := range map[string]LoginPolicy{"instance": f.instanceLogin, "organization": *f.orgLogin} {
		if !p.ForceMFA || p.DefaultRedirectURI != testPanel+"/" {
			t.Errorf("%s policy %+v, want MFA forced and the default redirect URI %q", name, p, testPanel+"/")
		}
	}
	want := []string{"UpdateInstanceLoginPolicy", "AddOrgSecondFactor", "UpdateOrgLoginPolicy"}
	if w := loginWrites(f); !slices.Equal(w, want) {
		t.Fatalf("login writes %v, want %v", w, want)
	}
}

// The value is the panel's origin with "/", the web app's post-logout
// redirect URI: https, the host as PANEL_DOMAIN gives it, the port unless
// it is 443, an IPv6 address in brackets. It is not the Android app's
// redirect key, which drops the port and the case.
func TestDefaultRedirectURIIsThePanelRoot(t *testing.T) {
	want := map[string]string{
		"stream.example.com":       "https://stream.example.com/",
		"stream.example.com:443":   "https://stream.example.com/",
		"stream.example.com:8443":  "https://stream.example.com:8443/",
		"Stream.Example.COM.:8443": "https://Stream.Example.COM.:8443/",
		"192.0.2.10:8443":          "https://192.0.2.10:8443/",
		"[2001:db8::1]":            "https://[2001:db8::1]/",
		"[2001:db8::1]:443":        "https://[2001:db8::1]/",
		"[::1]:8443":               "https://[::1]:8443/",
	}
	domains := []string{"stream.example.com:443", "[2001:db8::1]:443"}
	for d, key := range panelHosts {
		if key != "" {
			domains = append(domains, d)
		}
	}
	for _, d := range domains {
		m := requiredEnv()
		m["PANEL_DOMAIN"] = d
		s, err := LoadSettings(env(m))
		if err != nil {
			t.Fatalf("PANEL_DOMAIN %q: %v", d, err)
		}
		f := newFake()
		in := testInputs()
		in.PanelOrigin = s.PanelOrigin()
		in.Warn = io.Discard
		mustRun(t, f, in)
		got := f.instanceLogin.DefaultRedirectURI
		if w, ok := want[d]; ok && got != w {
			t.Errorf("PANEL_DOMAIN %q: default redirect URI %q, want %q", d, got, w)
		}
		if logout := webAppConfig(s.PanelOrigin()).PostLogoutRedirectURIs; !slices.Equal(logout, []string{got}) {
			t.Errorf("PANEL_DOMAIN %q: default redirect URI %q, web app post-logout redirect URIs %q; want the same", d, got, logout)
		}
	}
}

// The client reads the value and sends the one it is given, keeping the
// other fields.
func TestLoginPolicyClientDefaultRedirectURI(t *testing.T) {
	ctx := context.Background()
	const answer = `{"policy":{"details":{"sequence":"20"},"allowUsernamePassword":true,"isDefault":true,
		"defaultRedirectUri":"https://portal.example.test/start","passwordCheckLifetime":"864000s"}}`
	srv, reqs := zitadelServer(t, 200, answer)
	c := testClient(t, srv)
	p, err := c.GetInstanceLoginPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.DefaultRedirectURI != "https://portal.example.test/start" {
		t.Fatalf("read default redirect URI %q, want https://portal.example.test/start", p.DefaultRedirectURI)
	}
	p.DefaultRedirectURI = "https://[2001:db8::1]:8443/"
	if err := c.UpdateInstanceLoginPolicy(ctx, p); err != nil {
		t.Fatal(err)
	}
	const want = `{"allowUsernamePassword":true,"defaultRedirectUri":"https://[2001:db8::1]:8443/","passwordCheckLifetime":"864000s","forceMfa":false}`
	if r := (*reqs)[1]; !sameJSON(t, r.body, want) {
		t.Errorf("update body\n  %s\nwant\n  %s", r.body, want)
	}
}
