package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// loginWrites returns the login policy writes among f's calls.
func loginWrites(f *fakeZitadel) []string {
	var w []string
	for _, c := range f.writes() {
		if strings.Contains(c, "LoginPolicy") || strings.Contains(c, "SecondFactor") {
			w = append(w, c)
		}
	}
	return w
}

func forceMFAInputs() Inputs {
	in := testInputs()
	in.ForceMFA = true
	return in
}

// Without ZITADEL_FORCE_MFA the step writes only the default redirect URI
// (redirect_test.go): it offers no second factor, and forceMfa stays as it
// is in each policy, so MFA forced in the console stays forced.
func TestLoginPolicyMFALeftAloneByDefault(t *testing.T) {
	for _, forced := range []bool{false, true} {
		f := newFake()
		f.instanceLogin.ForceMFA = forced
		f.instanceLogin.SecondFactors = nil
		f.orgLogin = &LoginPolicy{ForceMFA: forced}
		mustRun(t, f, testInputs())
		if f.instanceLogin.ForceMFA != forced || f.orgLogin.ForceMFA != forced {
			t.Fatalf("forceMfa %v (instance) and %v (organization), want %v as it was", f.instanceLogin.ForceMFA, f.orgLogin.ForceMFA, forced)
		}
		if len(f.instanceLogin.SecondFactors) != 0 || len(f.orgLogin.SecondFactors) != 0 {
			t.Fatalf("second factors %v (instance) and %v (organization), want none offered", f.instanceLogin.SecondFactors, f.orgLogin.SecondFactors)
		}
		if w := loginWrites(f); !slices.Equal(w, []string{"UpdateInstanceLoginPolicy", "UpdateOrgLoginPolicy"}) {
			t.Fatalf("forceMfa %v: login writes %v, want one update of each policy", forced, w)
		}
	}
}

// Zitadel's default login policy offers second factors and forces none: the
// first run forces them in the instance's policy, the second changes
// nothing. The organization follows the instance's policy and is not
// written.
func TestLoginPolicyForcesMFAOnFreshInstance(t *testing.T) {
	f := newFake()
	first, lines := mustRun(t, f, forceMFAInputs())
	if got := stepLine(lines, "login policy"); got != Updated {
		t.Fatalf("login policy: %q, want %q", got, Updated)
	}
	if !f.instanceLogin.ForceMFA || !slices.Equal(f.instanceLogin.SecondFactors, defaultSecondFactors()) {
		t.Fatalf("instance policy %+v, want forced MFA with the default second factors", f.instanceLogin)
	}
	if w := loginWrites(f); !slices.Equal(w, []string{"UpdateInstanceLoginPolicy"}) {
		t.Fatalf("login writes %v, want one instance update", w)
	}

	f.resetCalls()
	in := forceMFAInputs()
	in.Previous = &first
	_, lines = mustRun(t, f, in)
	if got := stepLine(lines, "login policy"); got != Unchanged {
		t.Fatalf("second run login policy: %q, want %q", got, Unchanged)
	}
	if w := loginWrites(f); len(w) != 0 {
		t.Fatalf("second run login writes %v, want none", w)
	}
}

// A policy that offers no second factor gets the authenticator app first,
// so a user asked for a second factor has one to set up.
func TestLoginPolicyAddsOTPWhenNoSecondFactorIsOffered(t *testing.T) {
	f := newFake()
	f.instanceLogin.SecondFactors = nil
	_, lines := mustRun(t, f, forceMFAInputs())
	if got := stepLine(lines, "login policy"); got != Updated {
		t.Fatalf("login policy: %q, want %q", got, Updated)
	}
	if !slices.Equal(f.instanceLogin.SecondFactors, []string{SecondFactorOTP}) || !f.instanceLogin.ForceMFA {
		t.Fatalf("instance policy %+v, want OTP offered and MFA forced", f.instanceLogin)
	}
	if w := loginWrites(f); !slices.Equal(w, []string{"AddInstanceSecondFactor", "UpdateInstanceLoginPolicy"}) {
		t.Fatalf("login writes %v, want the factor added before MFA is forced", w)
	}
}

// An organization with a login policy of its own overrides the instance's
// for its users, so its policy is changed too.
func TestLoginPolicyOfTheOrganization(t *testing.T) {
	f := newFake()
	f.orgLogin = &LoginPolicy{}
	_, lines := mustRun(t, f, forceMFAInputs())
	if got := stepLine(lines, "login policy"); got != Updated {
		t.Fatalf("login policy: %q, want %q", got, Updated)
	}
	if !f.orgLogin.ForceMFA || !slices.Equal(f.orgLogin.SecondFactors, []string{SecondFactorOTP}) {
		t.Fatalf("organization policy %+v, want OTP offered and MFA forced", *f.orgLogin)
	}
	want := []string{"UpdateInstanceLoginPolicy", "AddOrgSecondFactor", "UpdateOrgLoginPolicy"}
	if w := loginWrites(f); !slices.Equal(w, want) {
		t.Fatalf("login writes %v, want %v", w, want)
	}
}

// Policies that already force MFA, offer a second factor and redirect to
// the panel stay as they are.
func TestLoginPolicyAlreadyForcedIsUnchanged(t *testing.T) {
	f := newFake()
	f.instanceLogin.ForceMFA, f.instanceLogin.DefaultRedirectURI = true, testPanel+"/"
	f.orgLogin = &LoginPolicy{ForceMFA: true, SecondFactors: []string{"SECOND_FACTOR_TYPE_U2F"}, DefaultRedirectURI: testPanel + "/"}
	_, lines := mustRun(t, f, forceMFAInputs())
	if got := stepLine(lines, "login policy"); got != Unchanged {
		t.Fatalf("login policy: %q, want %q", got, Unchanged)
	}
	if w := loginWrites(f); len(w) != 0 {
		t.Fatalf("login writes %v, want none", w)
	}
}

// Zitadel's answers to a write that changes nothing (the policy unchanged,
// the factor already offered) count as unchanged.
func TestLoginPolicyNoChangesAnswerIsUnchanged(t *testing.T) {
	f := newFake()
	f.instanceLogin.SecondFactors = nil
	f.loginNoChanges = true
	_, lines := mustRun(t, f, forceMFAInputs())
	if got := stepLine(lines, "login policy"); got != Unchanged {
		t.Fatalf("login policy: %q, want %q", got, Unchanged)
	}
}

func TestLoadSettingsForceMFA(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
		err   bool
	}{{"", false, false}, {"false", false, false}, {"true", true, false}, {"1", true, false}, {"yes", false, true}} {
		m := requiredEnv()
		m["ZITADEL_FORCE_MFA"] = tc.value
		s, err := LoadSettings(env(m))
		if tc.err {
			if err == nil || !strings.Contains(err.Error(), "ZITADEL_FORCE_MFA: ") {
				t.Errorf("ZITADEL_FORCE_MFA=%q: error %v, want one naming the variable", tc.value, err)
			}
			continue
		}
		if err != nil || s.ForceMFA != tc.want {
			t.Errorf("ZITADEL_FORCE_MFA=%q: ForceMFA %v, error %v; want %v, nil", tc.value, s.ForceMFA, err, tc.want)
		}
	}
}

// loginPolicyAnswer is Zitadel v4.22.1's default login policy as GET
// /admin/v1/policies/login returns it on a fresh instance.
const loginPolicyAnswer = `{"policy":{"details":{"sequence":"19","creationDate":"2026-12-20T18:37:35.491363Z","changeDate":"2026-12-20T18:37:35.491363Z","resourceOwner":"i1"},
	"allowUsernamePassword":true,"allowExternalIdp":true,"passwordlessType":"PASSWORDLESS_TYPE_ALLOWED","isDefault":true,
	"passwordCheckLifetime":"864000s","externalLoginCheckLifetime":"864000s","mfaInitSkipLifetime":"2592000s",
	"secondFactorCheckLifetime":"64800s","multiFactorCheckLifetime":"43200s",
	"secondFactors":["SECOND_FACTOR_TYPE_OTP","SECOND_FACTOR_TYPE_U2F"],"multiFactors":["MULTI_FACTOR_TYPE_U2F_WITH_VERIFICATION"],
	"allowDomainDiscovery":true}}`

// The update sends back every field of the policy as read, except the
// read-only ones, with forceMfa and defaultRedirectUri set: Zitadel resets
// every field an update omits, so the policy must not lose
// allowUsernamePassword and the rest.
func TestLoginPolicyUpdateKeepsTheOtherFields(t *testing.T) {
	ctx := context.Background()
	const want = `{"allowUsernamePassword":true,"allowExternalIdp":true,"passwordlessType":"PASSWORDLESS_TYPE_ALLOWED",
		"passwordCheckLifetime":"864000s","externalLoginCheckLifetime":"864000s","mfaInitSkipLifetime":"2592000s",
		"secondFactorCheckLifetime":"64800s","multiFactorCheckLifetime":"43200s","allowDomainDiscovery":true,"forceMfa":true,
		"defaultRedirectUri":"https://panel.example.test/"}`
	for _, tc := range []struct {
		name, path, org string
		get             func(c *Client) (LoginPolicy, error)
		update          func(c *Client, p LoginPolicy) error
	}{
		{"instance", "/admin/v1/policies/login", "",
			func(c *Client) (LoginPolicy, error) { return c.GetInstanceLoginPolicy(ctx) },
			func(c *Client, p LoginPolicy) error { return c.UpdateInstanceLoginPolicy(ctx, p) }},
		{"organization", "/management/v1/policies/login", "org-1",
			func(c *Client) (LoginPolicy, error) { return c.GetOrgLoginPolicy(ctx, "org-1") },
			func(c *Client, p LoginPolicy) error { return c.UpdateOrgLoginPolicy(ctx, "org-1", p) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, reqs := zitadelServer(t, http.StatusOK, loginPolicyAnswer)
			c := testClient(t, srv)
			p, err := tc.get(c)
			if err != nil {
				t.Fatal(err)
			}
			if p.ForceMFA || !p.Default || !slices.Equal(p.SecondFactors, defaultSecondFactors()) {
				t.Fatalf("read %+v, want MFA not forced, default, OTP and U2F", p)
			}
			p.ForceMFA, p.DefaultRedirectURI = true, "https://panel.example.test/"
			if err := tc.update(c, p); err != nil {
				t.Fatal(err)
			}
			if len(*reqs) != 2 {
				t.Fatalf("%d requests, want 2", len(*reqs))
			}
			for i, m := range []string{"GET", "PUT"} {
				r := (*reqs)[i]
				if r.method != m || r.path != tc.path || r.org != tc.org {
					t.Errorf("request %d: %s %s (org %q), want %s %s (org %q)", i, r.method, r.path, r.org, m, tc.path, tc.org)
				}
			}
			if r := (*reqs)[1]; !sameJSON(t, r.body, want) {
				t.Errorf("update body\n  %s\nwant\n  %s", r.body, want)
			}
		})
	}
}

// A policy the client did not read would reset every field the update
// omits: it is refused without a request.
func TestLoginPolicyUpdateRefusesAPolicyNotRead(t *testing.T) {
	srv, reqs := zitadelServer(t, http.StatusOK, `{}`)
	err := testClient(t, srv).UpdateInstanceLoginPolicy(context.Background(), LoginPolicy{ForceMFA: true})
	if err == nil || len(*reqs) != 0 {
		t.Fatalf("error %v after %d requests, want an error and none", err, len(*reqs))
	}
}

func TestAddSecondFactor(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, path, org string
		call            func(c *Client) error
	}{
		{"instance", "/admin/v1/policies/login/second_factors", "", func(c *Client) error { return c.AddInstanceSecondFactor(ctx, SecondFactorOTP) }},
		{"organization", "/management/v1/policies/login/second_factors", "org-1", func(c *Client) error { return c.AddOrgSecondFactor(ctx, "org-1", SecondFactorOTP) }},
	} {
		srv, reqs := zitadelServer(t, http.StatusOK, `{"details":{"sequence":"112"}}`)
		if err := tc.call(testClient(t, srv)); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		r := (*reqs)[0]
		if r.method != "POST" || r.path != tc.path || r.org != tc.org || !sameJSON(t, r.body, `{"type":"SECOND_FACTOR_TYPE_OTP"}`) {
			t.Errorf("%s: request %s %s (org %q) %s", tc.name, r.method, r.path, r.org, r.body)
		}
	}
}

// Zitadel v4.22.1's answers to a login policy update that changes nothing
// and to a second factor already offered.
func TestLoginPolicyNoChangeAnswers(t *testing.T) {
	ctx := context.Background()
	read := LoginPolicy{raw: map[string]json.RawMessage{"allowUsernamePassword": json.RawMessage("true")}}
	for _, tc := range []struct {
		name, body string
		status     int
		call       func(c *Client) error
		want       error
	}{
		{"instance", `{"code":9, "message":"Default Login Policy has not been changed (INSTANCE-5M9vdd)", "details":[{"@type":"type.googleapis.com/zitadel.v1.ErrorDetail", "id":"INSTANCE-5M9vdd", "message":"Default Login Policy has not been changed"}]}`,
			http.StatusBadRequest, func(c *Client) error { return c.UpdateInstanceLoginPolicy(ctx, read) }, ErrNoChanges},
		{"organization", `{"code":9, "message":"Errors.Org.LoginPolicy.NotChanged (Org-5M9vdd)", "details":[{"@type":"type.googleapis.com/zitadel.v1.ErrorDetail", "id":"Org-5M9vdd", "message":"Errors.Org.LoginPolicy.NotChanged"}]}`,
			http.StatusBadRequest, func(c *Client) error { return c.UpdateOrgLoginPolicy(ctx, "org-1", read) }, ErrNoChanges},
		{"second factor", `{"code":6, "message":"Errors.Instance.MFA.AlreadyExists (INSTANCE-2B0ps)", "details":[{"@type":"type.googleapis.com/zitadel.v1.ErrorDetail", "id":"INSTANCE-2B0ps", "message":"Errors.Instance.MFA.AlreadyExists"}]}`,
			http.StatusConflict, func(c *Client) error { return c.AddInstanceSecondFactor(ctx, SecondFactorOTP) }, ErrAlreadyExists},
	} {
		srv, _ := zitadelServer(t, tc.status, tc.body)
		if err := tc.call(testClient(t, srv)); !errors.Is(err, tc.want) {
			t.Errorf("%s: error %v, want %v", tc.name, err, tc.want)
		}
	}
}
