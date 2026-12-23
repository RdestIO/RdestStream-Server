package bootstrap

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func resetMFAInputs(t *testing.T, f *fakeZitadel) Inputs {
	t.Helper()
	in := afterFirstRun(t, f, func(string) {})
	in.ResetAdminMFA = true
	return in
}

// The admin's second factors and passkeys as a user who registered one of
// each would have them.
func giveAdminFactors(f *fakeZitadel) {
	id := defaultAdmin().ID
	f.factors = map[string][]AuthFactor{id: {
		{Kind: AuthFactorTOTP},
		{Kind: AuthFactorU2F, ID: "u2f-1"},
		{Kind: AuthFactorU2F, ID: "u2f-2"},
		{Kind: AuthFactorOTPSMS},
		{Kind: AuthFactorOTPEmail},
	}}
	f.passkeys = map[string][]string{id: {"passkey-1"}}
}

func mfaWrites(f *fakeZitadel) []string {
	var w []string
	for _, c := range f.writes() {
		if strings.HasPrefix(c, "Remove") {
			w = append(w, c)
		}
	}
	return w
}

// Without BOOTSTRAP_RESET_ADMIN_MFA the step reads and removes nothing.
func TestResetAdminMFASkippedByDefault(t *testing.T) {
	f := newFake()
	giveAdminFactors(f)
	in := afterFirstRun(t, f, func(string) {})
	_, lines := mustRun(t, f, in)
	if got := stepLine(lines, "admin second factors"); got != Skipped {
		t.Fatalf("admin second factors: %q, want %q", got, Skipped)
	}
	if f.count("ListAuthFactors")+f.count("ListPasskeys") != 0 || len(mfaWrites(f)) != 0 {
		t.Fatalf("calls %v, want no factor read or removal", f.calls)
	}
}

// The way back in for a first admin who lost its second factor while
// ZITADEL_FORCE_MFA (or a factor of its own) asks for one: every second
// factor and passkey of the first admin goes, and nothing of anybody else.
func TestResetAdminMFARemovesEveryFactorOfTheFirstAdmin(t *testing.T) {
	f := newFake()
	giveAdminFactors(f)
	f.factors["human-other"] = []AuthFactor{{Kind: AuthFactorTOTP}}
	_, lines := mustRun(t, f, resetMFAInputs(t, f))
	if got := stepLine(lines, "admin second factors"); got != Updated {
		t.Fatalf("admin second factors: %q, want %q", got, Updated)
	}
	want := []string{"RemoveAuthFactor otp", "RemoveAuthFactor u2f u2f-1", "RemoveAuthFactor u2f u2f-2",
		"RemoveAuthFactor otpSms", "RemoveAuthFactor otpEmail", "RemovePasskey passkey-1"}
	if w := mfaWrites(f); !slices.Equal(w, want) {
		t.Fatalf("removals %v, want %v", w, want)
	}
	if len(f.factors[defaultAdmin().ID]) != 0 || len(f.passkeys[defaultAdmin().ID]) != 0 || len(f.factors["human-other"]) != 1 {
		t.Fatalf("factors %v, passkeys %v; want the admin's gone and the other user's kept", f.factors, f.passkeys)
	}

	f.resetCalls()
	_, lines = mustRun(t, f, resetMFAInputs(t, f))
	if got := stepLine(lines, "admin second factors"); got != Unchanged || len(mfaWrites(f)) != 0 {
		t.Fatalf("second run: %q, removals %v; want unchanged and none", got, mfaWrites(f))
	}
}

// A factor that is gone by the time it is removed (a concurrent run, the
// user in the console) is no error.
func TestResetAdminMFAFactorAlreadyGone(t *testing.T) {
	f := newFake()
	giveAdminFactors(f)
	f.removeNotFound = true
	_, lines := mustRun(t, f, resetMFAInputs(t, f))
	if got := stepLine(lines, "admin second factors"); got != Updated {
		t.Fatalf("admin second factors: %q, want %q", got, Updated)
	}
}

// A removal that answers not-found but leaves the factor in place (a wrong
// ID or path) is caught by the second listing: the step fails instead of
// reporting a reset that did not happen.
func TestResetAdminMFAFailsWhenAFactorStays(t *testing.T) {
	for _, kind := range []string{"factor", "passkey"} {
		f := newFake()
		giveAdminFactors(f)
		f.removeIgnored = kind
		in := resetMFAInputs(t, f)
		_, _, err := runFake(t, f, in)
		if err == nil || !strings.Contains(err.Error(), "admin second factors") || !strings.Contains(err.Error(), "still has") {
			t.Fatalf("%s left in place: error %v, want the step to fail naming what is left", kind, err)
		}
	}
}

// A second factor of a kind this package does not know (one a later
// Zitadel adds) is neither dropped nor counted as removed: the known ones
// go, and the step fails naming the kind that is left.
func TestResetAdminMFAFailsOnAnUnknownFactorKind(t *testing.T) {
	f := newFake()
	giveAdminFactors(f)
	id := defaultAdmin().ID
	f.factors[id] = append([]AuthFactor{{Kind: "recoveryCodes"}}, f.factors[id]...)
	_, _, err := runFake(t, f, resetMFAInputs(t, f))
	if err == nil || !strings.Contains(err.Error(), "admin second factors") || !strings.Contains(err.Error(), `"recoveryCodes"`) {
		t.Fatalf("error %v, want the step to fail naming the kind recoveryCodes", err)
	}
	if !slices.Equal(f.factors[id], []AuthFactor{{Kind: "recoveryCodes"}}) || len(f.passkeys[id]) != 0 {
		t.Fatalf("factors %v, passkeys %v; want only the unknown factor left", f.factors[id], f.passkeys[id])
	}
}

func TestResetAdminMFASkipsWithoutAFirstAdmin(t *testing.T) {
	f := newFake()
	giveAdminFactors(f)
	in := afterFirstRun(t, f, func(pid string) {
		f.addAdmin("human-other", pid)
		f.humans[0].Username = "renamed"
	})
	in.ResetAdminMFA = true
	_, lines := mustRun(t, f, in)
	if got := stepLine(lines, "admin second factors"); got != Skipped || len(mfaWrites(f)) != 0 {
		t.Fatalf("admin second factors: %q, removals %v; want skipped and none", got, mfaWrites(f))
	}
}

func TestLoadSettingsResetAdminMFA(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
		err   bool
	}{{"", false, false}, {"false", false, false}, {"true", true, false}, {"yes", false, true}} {
		m := requiredEnv()
		m["BOOTSTRAP_RESET_ADMIN_MFA"] = tc.value
		s, err := LoadSettings(env(m))
		if tc.err {
			if err == nil || !strings.Contains(err.Error(), "BOOTSTRAP_RESET_ADMIN_MFA: ") {
				t.Errorf("BOOTSTRAP_RESET_ADMIN_MFA=%q: error %v, want one naming the variable", tc.value, err)
			}
			continue
		}
		if err != nil || s.ResetAdminMFA != tc.want {
			t.Errorf("BOOTSTRAP_RESET_ADMIN_MFA=%q: ResetAdminMFA %v, error %v; want %v, nil", tc.value, s.ResetAdminMFA, err, tc.want)
		}
	}
}

// The management API's list of a user's second factors, as Zitadel v4.22.1
// answers it for a user with an authenticator app (the U2F and OTP entries
// follow its API reference).
func TestListAuthFactors(t *testing.T) {
	srv, reqs := zitadelServer(t, http.StatusOK,
		`{"result":[{"state":"AUTH_FACTOR_STATE_READY","otp":{}},{"state":"AUTH_FACTOR_STATE_READY","u2f":{"id":"u1","name":"key"}},{"otpSms":{}},{"otpEmail":{}}]}`)
	got, err := testClient(t, srv).ListAuthFactors(context.Background(), "org-1", "user-1")
	if err != nil {
		t.Fatal(err)
	}
	want := []AuthFactor{{Kind: AuthFactorTOTP}, {Kind: AuthFactorU2F, ID: "u1"}, {Kind: AuthFactorOTPSMS}, {Kind: AuthFactorOTPEmail}}
	if !slices.Equal(got, want) {
		t.Fatalf("factors %v, want %v", got, want)
	}
	r := (*reqs)[0]
	if r.method != "POST" || r.path != "/management/v1/users/user-1/auth_factors/_search" || r.org != "org-1" {
		t.Fatalf("request %s %s (org %q)", r.method, r.path, r.org)
	}
	// An entry of a kind not known here keeps its key as the kind, so that
	// it is counted; one without any kind is listed too.
	srv, _ = zitadelServer(t, http.StatusOK,
		`{"result":[{"state":"AUTH_FACTOR_STATE_READY","recoveryCodes":{}},{"state":"AUTH_FACTOR_STATE_READY"},{"otp":{}}]}`)
	got, err = testClient(t, srv).ListAuthFactors(context.Background(), "org-1", "user-1")
	want = []AuthFactor{{Kind: "recoveryCodes"}, {Kind: ""}, {Kind: AuthFactorTOTP}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("factors %v, error %v; want %v", got, err, want)
	}
}

func TestListPasskeys(t *testing.T) {
	srv, reqs := zitadelServer(t, http.StatusOK, `{"details":{"totalResult":"1"},"result":[{"id":"p1","state":"AUTH_FACTOR_STATE_READY","name":"phone"}]}`)
	got, err := testClient(t, srv).ListPasskeys(context.Background(), "user-1")
	if err != nil || !slices.Equal(got, []string{"p1"}) {
		t.Fatalf("passkeys %v, error %v; want [p1]", got, err)
	}
	if r := (*reqs)[0]; r.method != "POST" || r.path != "/v2/users/user-1/passkeys/_search" {
		t.Fatalf("request %s %s", r.method, r.path)
	}
	// A user without passkeys: Zitadel v4.22.1 answers without "result".
	srv, _ = zitadelServer(t, http.StatusOK, `{"details":{"timestamp":"0001-01-01T00:00:00Z"}}`)
	if got, err := testClient(t, srv).ListPasskeys(context.Background(), "user-1"); err != nil || len(got) != 0 {
		t.Fatalf("passkeys %v, error %v; want none", got, err)
	}
}

func TestRemoveAuthFactorAndPasskey(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		path string
		call func(c *Client) error
	}{
		{"/v2/users/user-1/totp", func(c *Client) error {
			return c.RemoveAuthFactor(ctx, "org-1", "user-1", AuthFactor{Kind: AuthFactorTOTP})
		}},
		{"/v2/users/user-1/u2f/u1", func(c *Client) error {
			return c.RemoveAuthFactor(ctx, "org-1", "user-1", AuthFactor{Kind: AuthFactorU2F, ID: "u1"})
		}},
		{"/v2/users/user-1/otp_sms", func(c *Client) error {
			return c.RemoveAuthFactor(ctx, "org-1", "user-1", AuthFactor{Kind: AuthFactorOTPSMS})
		}},
		{"/v2/users/user-1/otp_email", func(c *Client) error {
			return c.RemoveAuthFactor(ctx, "org-1", "user-1", AuthFactor{Kind: AuthFactorOTPEmail})
		}},
		{"/v2/users/user-1/passkeys/p1", func(c *Client) error { return c.RemovePasskey(ctx, "user-1", "p1") }},
	} {
		srv, reqs := zitadelServer(t, http.StatusOK, `{"details":{"sequence":"9"}}`)
		if err := tc.call(testClient(t, srv)); err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		if r := (*reqs)[0]; r.method != "DELETE" || r.path != tc.path {
			t.Errorf("request %s %s, want DELETE %s", r.method, r.path, tc.path)
		}
	}
	// Zitadel v4.22.1's answer for a factor the user does not have.
	srv, _ := zitadelServer(t, http.StatusNotFound,
		`{"code":5,"message":"Multifactor OTP (OneTimePassword) doesn't exist (COMMAND-Hd9sd)"}`)
	err := testClient(t, srv).RemoveAuthFactor(ctx, "org-1", "user-1", AuthFactor{Kind: AuthFactorTOTP})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("error %v, want ErrNotFound", err)
	}
	if err := testClient(t, srv).RemoveAuthFactor(ctx, "org-1", "user-1", AuthFactor{Kind: "carrier-pigeon"}); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown kind: error %v, want a refusal", err)
	}
}
