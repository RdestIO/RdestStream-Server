package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/config"
)

const (
	testPanel      = "https://panel.example.test"
	testAuth       = "https://auth.example.test"
	testAdminEmail = "admin@example.test"
)

func testInputs() Inputs {
	return Inputs{PanelOrigin: testPanel, AuthOrigin: testAuth, AdminEmail: testAdminEmail,
		Lockout: LockoutPolicy{MaxPasswordAttempts: defaultLockoutPasswordAttempts, MaxOTPAttempts: defaultLockoutOTPAttempts}}
}

func testSMTP() *SMTPSettings {
	return &SMTPSettings{Host: "smtp.example.test", Port: "587", User: "mailer", Password: "smtp-test-password-1", From: "noreply@example.test", FromName: "RdestStream", TLS: true}
}

// runFake runs Run against f and returns the result and the printed lines.
func runFake(t *testing.T, f *fakeZitadel, in Inputs) (config.BootstrapResult, []string, error) {
	t.Helper()
	var log bytes.Buffer
	in.Log = &log
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := Run(ctx, f, in)
	return res, splitLines(log.String()), err
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// mustRun is runFake that fails the test on an error.
func mustRun(t *testing.T, f *fakeZitadel, in Inputs) (config.BootstrapResult, []string) {
	t.Helper()
	res, lines, err := runFake(t, f, in)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	return res, lines
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("step lines:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// ownProjects returns the projects of the bootstrap organization.
func (f *fakeZitadel) ownProjects() []*Project {
	var ps []*Project
	for _, p := range f.projects {
		if p.OrgID == f.orgID {
			ps = append(ps, p)
		}
	}
	return ps
}

// checkResult compares the result's fields without printing the PAT.
func checkResult(t *testing.T, f *fakeZitadel, res config.BootstrapResult) {
	t.Helper()
	own := f.ownProjects()
	if len(own) != 1 {
		t.Fatalf("%d projects in the organization", len(own))
	}
	pid := own[0].ID
	web, native := f.app(pid, WebAppName), f.app(pid, NativeAppName)
	if web == nil || native == nil {
		t.Fatal("an app is missing")
	}
	if res.Issuer != testAuth || res.ProjectID != pid || res.ClientID != web.ClientID || res.AppClientID != native.ClientID {
		t.Fatalf("result issuer %q project %q client %q app client %q; want %q %q %q %q",
			res.Issuer, res.ProjectID, res.ClientID, res.AppClientID, testAuth, pid, web.ClientID, native.ClientID)
	}
	sync := f.machine(SyncUserName)
	if sync == nil || res.SyncPAT == "" || f.pats[res.SyncPAT].userID != sync.ID || f.pats[res.SyncPAT].id != res.SyncPATID {
		t.Fatal("the result's sync PAT does not authenticate the sync user, or its ID is not the recorded one")
	}
}

var firstRunLines = []string{
	"project RdestStream: created",
	"role admin: created",
	"app RdestStream Web: created",
	"app RdestStream Android: created",
	"machine user rdeststream-sync: created",
	"org role ORG_USER_MANAGER: created",
	"admin grant: created",
	"admin unlock: unchanged",
	"admin second factors: skipped",
	"lockout policy: updated",
	"login policy: updated",
	"smtp provider: created",
	"smtp password: skipped",
	"sync PAT: created",
}

var secondRunLines = []string{
	"project RdestStream: unchanged",
	"role admin: unchanged",
	"app RdestStream Web: unchanged",
	"app RdestStream Android: unchanged",
	"machine user rdeststream-sync: unchanged",
	"org role ORG_USER_MANAGER: unchanged",
	"admin grant: unchanged",
	"admin unlock: unchanged",
	"admin second factors: skipped",
	"lockout policy: unchanged",
	"login policy: unchanged",
	"smtp provider: unchanged",
	"smtp password: updated",
	"sync PAT: unchanged",
}

func TestFirstRunCreatesEverythingOnce(t *testing.T) {
	f := newFake()
	in := testInputs()
	in.SMTP = testSMTP()
	res, lines := mustRun(t, f, in)

	wantLines(t, lines, firstRunLines...)
	for _, op := range []string{"CreateProject", "AddRole", "CreateMachineUser", "IssuePAT", "CreateOrgMember", "CreateAuthorization", "CreateSMTPProvider", "ActivateSMTPProvider"} {
		if n := f.count(op); n != 1 {
			t.Errorf("%s called %d times, want 1", op, n)
		}
	}
	if n := f.count("CreateApp"); n != 2 {
		t.Errorf("CreateApp called %d times, want 2", n)
	}
	if n := len(f.writes()); n != 12 || f.count("UpdateInstanceLockoutPolicy") != 1 || f.count("UpdateInstanceLoginPolicy") != 1 {
		t.Errorf("writes %v, want only the 10 creates, the lockout policy and the login policy", f.writes())
	}
	checkResult(t, f, res)

	p := f.projects[0]
	if !p.RoleAssertion {
		t.Error("project created without role assertion")
	}
	if r := f.roles[p.ID]; len(r) != 1 || r[0].Key != "admin" || r[0].DisplayName != "Administrator" {
		t.Errorf("project roles %v, want admin/Administrator", r)
	}
	sync := f.machine(SyncUserName)
	if sync.Name != "RdestStream user sync" {
		t.Errorf("sync user name %q", sync.Name)
	}
	if got := f.members[sync.ID]; !slices.Equal(got, []string{"ORG_USER_MANAGER"}) {
		t.Errorf("sync user org roles %v, want exactly ORG_USER_MANAGER", got)
	}
	if len(f.smtp) != 1 || !f.smtp[0].Active || f.smtp[0].password != testSMTP().Password {
		t.Error("want one active SMTP provider created with the password")
	}
}

func TestSecondRunCreatesNothing(t *testing.T) {
	f := newFake()
	in := testInputs()
	in.SMTP = testSMTP()
	first, _ := mustRun(t, f, in)
	f.resetCalls()

	in.Previous = &first
	second, lines := mustRun(t, f, in)

	wantLines(t, lines, secondRunLines...)
	// The SMTP password cannot be read back, so it is set on every run.
	if w := f.writes(); !slices.Equal(w, []string{"SetSMTPPassword"}) {
		t.Fatalf("second run writes %v, want only SetSMTPPassword", w)
	}
	if second != first {
		t.Fatal("second run returned a different result")
	}
}

func TestSecondRunWithoutSMTPReportsOnlyUnchangedOrSkipped(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	second, lines := mustRun(t, f, in)
	wantLines(t, lines,
		"project RdestStream: unchanged",
		"role admin: unchanged",
		"app RdestStream Web: unchanged",
		"app RdestStream Android: unchanged",
		"machine user rdeststream-sync: unchanged",
		"org role ORG_USER_MANAGER: unchanged",
		"admin grant: unchanged",
		"admin unlock: unchanged",
		"admin second factors: skipped",
		"lockout policy: unchanged",
		"login policy: unchanged",
		"smtp provider: skipped",
		"smtp password: skipped",
		"sync PAT: unchanged",
	)
	if w := f.writes(); len(w) != 0 || second != first {
		t.Fatalf("writes %v, same result %v; want none and true", w, second == first)
	}
}

// executeFake runs the bootstrap subcommand against f with settings s and
// returns the exit code and the stdout lines.
func executeFake(t *testing.T, s Settings, f *fakeZitadel) (int, []string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := execute(context.Background(), s, f, &stdout, &stderr)
	return code, splitLines(stdout.String()), stderr.String()
}

// The whole subcommand, so that the PATs a failed run left behind are
// counted after the cleanup of the next successful run.
func TestRunTwiceAfterPartialFailureCreatesNothingTwice(t *testing.T) {
	s := testSettings(t)
	s.SMTP = testSMTP()
	clean := newFake()
	if code, _, stderr := executeFake(t, s, clean); code != 0 {
		t.Fatalf("clean run: exit %d, stderr %q", code, stderr)
	}
	total := clean.n

	for _, after := range []bool{false, true} {
		for i := 1; i <= total; i++ {
			s := testSettings(t)
			s.SMTP = testSMTP()
			f := newFake()
			f.failAt, f.failAfter = i, after
			code, lines, _ := executeFake(t, s, f)
			failed := f.calls[i-1]
			// On a first run, ListPATs belongs only to the cleanup after the
			// write, which warns instead of failing.
			if failed == "ListPATs" {
				if code != 0 || lines[len(lines)-1] != "sync PAT cleanup: failed" {
					t.Fatalf("call %d (%s, after effect %v): exit %d, last line %q; want 0 and the cleanup failure", i, failed, after, code, lines[len(lines)-1])
				}
			} else if code != 1 {
				t.Fatalf("call %d (%s, after effect %v): exit %d, want 1", i, failed, after, code)
			}
			f.failAt = 0
			if code, _, stderr := executeFake(t, s, f); code != 0 {
				t.Fatalf("clean run after a failure at call %d (%s, after effect %v): exit %d, stderr %q", i, failed, after, code, stderr)
			}
			res, ok, err := config.ReadBootstrapFile(s.BootstrapFile)
			if !ok || err != nil {
				t.Fatalf("failure at call %d (%s): no bootstrap file after the clean run: %v", i, failed, err)
			}
			pid := f.projects[0].ID
			nApps, nRoles := len(f.apps[pid]), len(f.roles[pid])
			if len(f.projects) != 1 || nRoles != 1 || nApps != 2 || len(f.machines) != 1 {
				t.Fatalf("failure at call %d (%s, after effect %v): projects/roles/apps/machine users = %d/%d/%d/%d, want 1/1/2/1",
					i, failed, after, len(f.projects), nRoles, nApps, len(f.machines))
			}
			if len(f.members) != 1 || len(f.authz) != 1 || len(f.smtp) != 1 || !f.smtp[0].Active {
				t.Fatalf("failure at call %d (%s, after effect %v): org members %d, authorizations %d, SMTP providers %d",
					i, failed, after, len(f.members), len(f.authz), len(f.smtp))
			}
			if pats := f.patsOf(f.machines[0].ID); !slices.Equal(pats, []string{res.SyncPATID}) {
				t.Fatalf("failure at call %d (%s, after effect %v): sync user PATs %v, want only the recorded %s", i, failed, after, pats, res.SyncPATID)
			}
			checkResult(t, f, res)

			f.resetCalls()
			_, lines, _ = executeFake(t, s, f)
			wantLines(t, lines, append(slices.Clone(secondRunLines),
				"bootstrap file "+s.BootstrapFile+": unchanged", "sync PAT cleanup: unchanged")...)
		}
	}
}

func TestReusesSyncPATWhenStillValid(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	second, lines := mustRun(t, f, in)
	if f.count("IssuePAT") != 0 || second.SyncPAT != first.SyncPAT {
		t.Fatalf("IssuePAT called %d times, PAT kept %v; want 0 and true", f.count("IssuePAT"), second.SyncPAT == first.SyncPAT)
	}
	if !slices.Contains(lines, "sync PAT: unchanged") {
		t.Fatalf("lines %q lack sync PAT: unchanged", lines)
	}
}

func TestIssuesNewSyncPATWhenPreviousIsRejected(t *testing.T) {
	for name, spoil := range map[string]func(f *fakeZitadel, pat string){
		"revoked":            func(f *fakeZitadel, pat string) { delete(f.pats, pat) },
		"another user's PAT": func(f *fakeZitadel, pat string) { f.pats[pat] = fakePAT{f.pats[pat].id, "human-admin"} },
		// The cleanup would revoke the token the file holds.
		"recorded ID is not the sync user's": func(f *fakeZitadel, pat string) { f.pats[pat] = fakePAT{"pat-elsewhere", f.pats[pat].userID} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			first, _ := mustRun(t, f, testInputs())
			spoil(f, first.SyncPAT)
			f.resetCalls()
			in := testInputs()
			in.Previous = &first
			second, lines := mustRun(t, f, in)
			if f.count("IssuePAT") != 1 || second.SyncPAT == first.SyncPAT || second.SyncPATID == first.SyncPATID {
				t.Fatalf("IssuePAT called %d times, PAT replaced %v; want 1 and true", f.count("IssuePAT"), second.SyncPAT != first.SyncPAT)
			}
			if !slices.Contains(lines, "sync PAT: created") {
				t.Fatalf("lines %q lack sync PAT: created", lines)
			}
			checkResult(t, f, second)
		})
	}
}

// A failed validity check (network, 5xx) must not issue a PAT on every
// transient error.
func TestSyncPATCheckErrorFailsWithoutIssuing(t *testing.T) {
	f := newFake()
	first, _ := mustRun(t, f, testInputs())
	f.resetCalls()
	f.patOwnerErr = errors.New("HTTP 503")
	in := testInputs()
	in.Previous = &first
	_, _, err := runFake(t, f, in)
	if err == nil || !strings.HasPrefix(err.Error(), "sync PAT: ") || f.count("IssuePAT") != 0 {
		t.Fatalf("Run error %v, IssuePAT called %d times; want a sync PAT error and 0", err, f.count("IssuePAT"))
	}
}

// The PAT is issued last: a failure in any earlier step leaves no fresh PAT
// that no result file records.
func TestFailureBeforeThePATStepIssuesNoPAT(t *testing.T) {
	f := newFake()
	f.humans = nil
	if _, _, err := runFake(t, f, testInputs()); err == nil {
		t.Fatal("Run succeeded without an admin user")
	}
	if n := f.count("IssuePAT"); n != 0 {
		t.Fatalf("IssuePAT called %d times, want 0", n)
	}
}

func TestWaitsForReadinessUpToTimeout(t *testing.T) {
	t.Run("ready after three refusals", func(t *testing.T) {
		f := newFake()
		f.notReady = 3
		if _, _, err := runFake(t, f, testInputs()); err != nil {
			t.Fatal(err)
		}
		if f.readyCalls != 4 {
			t.Fatalf("Ready called %d times, want 4", f.readyCalls)
		}
	})
	t.Run("API unavailable for a moment after the probe succeeds", func(t *testing.T) {
		f := newFake()
		f.orgUnavailable = 2
		if _, _, err := runFake(t, f, testInputs()); err != nil {
			t.Fatal(err)
		}
		if n := f.count("OrgID"); n != 3 {
			t.Fatalf("OrgID called %d times, want 3", n)
		}
	})
	t.Run("API error other than unavailable fails at once", func(t *testing.T) {
		f := newFake()
		f.failAt = 1 // OrgID
		_, _, err := runFake(t, f, testInputs())
		if err == nil || !strings.HasPrefix(err.Error(), "organization: ") || f.count("OrgID") != 1 {
			t.Fatalf("Run error %v after %d OrgID calls; want an organization error after 1", err, f.count("OrgID"))
		}
	})
	t.Run("never ready", func(t *testing.T) {
		f := newFake()
		f.notReady = 1 << 30
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := Run(ctx, f, testInputs())
		// The cause is the last answer, not the deadline that ended the wait.
		if err == nil || !strings.Contains(err.Error(), "ZITADEL_INTERNAL_URL") || !strings.HasSuffix(err.Error(), ": connection refused") {
			t.Fatalf("Run error %v, want one naming ZITADEL_INTERNAL_URL and the last refusal", err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("Run returned after %v, want it at the timeout", d)
		}
		if f.readyCalls < 2 || len(f.calls) != 0 {
			t.Fatalf("Ready called %d times, other calls %v; want retries and nothing else", f.readyCalls, f.calls)
		}
	})
	t.Run("deadline inside a probe reports the answer before it", func(t *testing.T) {
		f := newFake()
		f.notReady, f.readyHangsAfter = 1<<30, 2
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		_, err := Run(ctx, f, testInputs())
		if err == nil || !strings.HasSuffix(err.Error(), ": connection refused") || f.readyCalls != 3 {
			t.Fatalf("Run error %v after %d probes; want the refusal of probe 2 after 3 probes", err, f.readyCalls)
		}
	})
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func requiredEnv() map[string]string {
	return map[string]string{
		"AUTH_DOMAIN":  "auth.example.test",
		"PANEL_DOMAIN": "panel.example.test",
		"ADMIN_EMAIL":  testAdminEmail,
	}
}

func TestLoadSettingsDefaults(t *testing.T) {
	s, err := LoadSettings(env(requiredEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if s.InternalURL != "http://zitadel:8080" || s.AdminPATFile != "/zitadel-admin-pat/admin.pat" ||
		s.BootstrapFile != "/bootstrap/rdeststream.json" || s.Timeout != 5*time.Minute || s.SMTP != nil {
		t.Fatalf("defaults: internal URL %q, PAT file %q, bootstrap file %q, timeout %v, SMTP set %v",
			s.InternalURL, s.AdminPATFile, s.BootstrapFile, s.Timeout, s.SMTP != nil)
	}
	if s.AuthOrigin() != "https://auth.example.test" || s.PanelOrigin() != "https://panel.example.test" {
		t.Fatalf("origins %q %q", s.AuthOrigin(), s.PanelOrigin())
	}
}

func TestOriginsKeepOnlyANon443Port(t *testing.T) {
	for domain, want := range map[string]string{
		"auth.example.test":       "https://auth.example.test",
		"auth.example.test:443":   "https://auth.example.test",
		"auth.example.test:18443": "https://auth.example.test:18443",
	} {
		m := requiredEnv()
		m["AUTH_DOMAIN"] = domain
		s, err := LoadSettings(env(m))
		if err != nil {
			t.Fatal(err)
		}
		if got := s.AuthOrigin(); got != want {
			t.Errorf("AUTH_DOMAIN %q: origin %q, want %q", domain, got, want)
		}
	}
}

func TestLoadSettingsSMTP(t *testing.T) {
	m := requiredEnv()
	m["SMTP_HOST"] = "smtp.example.test"
	m["SMTP_PORT"] = "587"
	m["SMTP_FROM"] = "noreply@example.test"
	s, err := LoadSettings(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if s.SMTP == nil || s.SMTP.Host != "smtp.example.test" || s.SMTP.Port != "587" || s.SMTP.From != "noreply@example.test" ||
		s.SMTP.FromName != "RdestStream" || !s.SMTP.TLS || s.SMTP.User != "" {
		t.Fatal("SMTP settings: want the host, port and sender, FromName RdestStream, TLS on, no user")
	}

	m["SMTP_USER"], m["SMTP_PASSWORD"], m["SMTP_TLS"], m["SMTP_FROM_NAME"] = "mailer", "pw", "false", "Streams"
	s, err = LoadSettings(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if s.SMTP.User != "mailer" || s.SMTP.Password != "pw" || s.SMTP.TLS || s.SMTP.FromName != "Streams" {
		t.Fatal("SMTP settings: want the user, the password, TLS off and the sender name")
	}
}

func TestLoadSettingsNamesEveryInvalidVariable(t *testing.T) {
	_, err := LoadSettings(env(map[string]string{
		"ZITADEL_INTERNAL_URL": "zitadel:8080",
		"PANEL_DOMAIN":         "https://panel.example.test",
		"BOOTSTRAP_TIMEOUT":    "soon",
		"SMTP_HOST":            "smtp.example.test:587",
		"SMTP_TLS":             "maybe",
		"SMTP_USER":            "mailer",
		"SMTP_PASSWORD":        "",
	}))
	if err == nil {
		t.Fatal("LoadSettings succeeded")
	}
	var vars []string
	for _, l := range strings.Split(err.Error(), "\n") {
		name, _, _ := strings.Cut(l, ": ")
		vars = append(vars, name)
	}
	slices.Sort(vars)
	want := "ADMIN_EMAIL AUTH_DOMAIN BOOTSTRAP_TIMEOUT PANEL_DOMAIN SMTP_FROM SMTP_HOST SMTP_PASSWORD SMTP_PORT SMTP_TLS ZITADEL_INTERNAL_URL"
	if strings.Join(vars, " ") != want {
		t.Fatalf("error lines name %v, want %s", vars, want)
	}
}

// The Android app's login redirect URI carries PANEL_DOMAIN's host as an
// A-label; the server does not convert a U-label.
func TestLoadSettingsRefusesANonASCIIPanelDomain(t *testing.T) {
	for _, d := range []string{"bücher.example", "stream.bücher.example:8443", "straße.example", "\u0130example.com", "\u212Aexample.com"} {
		m := requiredEnv()
		m["PANEL_DOMAIN"] = d
		_, err := LoadSettings(env(m))
		if err == nil || strings.Count(err.Error(), "\n") != 0 || !strings.HasPrefix(err.Error(), "PANEL_DOMAIN: ") ||
			!strings.Contains(err.Error(), "A-label") || !strings.Contains(err.Error(), "xn--") {
			t.Errorf("PANEL_DOMAIN %q: error %v, want one PANEL_DOMAIN line naming the A-label (xn--) form", d, err)
		}
	}
	for d, origin := range map[string]string{
		"xn--bcher-kva.example": "https://xn--bcher-kva.example",
		"[2001:db8::1]":         "https://[2001:db8::1]",
		"[2001:db8::1]:8443":    "https://[2001:db8::1]:8443",
	} {
		m := requiredEnv()
		m["PANEL_DOMAIN"] = d
		s, err := LoadSettings(env(m))
		if err != nil || s.PanelOrigin() != origin {
			t.Errorf("PANEL_DOMAIN %q: origin %q, error %v; want %q, no error", d, s.PanelOrigin(), err, origin)
		}
	}
}

// The config check and the redirect key share one rule: PANEL_DOMAIN is a
// host the Android app logs in to, or an IPv6 literal (no app login, see
// nativeApp); anything else is refused in one PANEL_DOMAIN line.
func TestLoadSettingsAcceptsOnlyPanelDomainsTheAppLogsInTo(t *testing.T) {
	for d, key := range panelHosts {
		m := requiredEnv()
		m["PANEL_DOMAIN"] = d
		s, err := LoadSettings(env(m))
		if key == "" {
			if err == nil || strings.Count(err.Error(), "\n") != 0 || !strings.HasPrefix(err.Error(), "PANEL_DOMAIN: ") {
				t.Errorf("PANEL_DOMAIN %q: error %v, want one PANEL_DOMAIN line", d, err)
			}
			continue
		}
		if err != nil || s.PanelOrigin() != origin(d) {
			t.Errorf("PANEL_DOMAIN %q: origin %q, error %v; want %q, no error", d, s.PanelOrigin(), err, origin(d))
		}
	}
}

func TestSMTPPasswordNeverInLoadErrors(t *testing.T) {
	m := requiredEnv()
	m["SMTP_HOST"], m["SMTP_PASSWORD"], m["SMTP_USER"] = "smtp.example.test", testSMTPPass, "mailer"
	_, err := LoadSettings(env(m))
	if err == nil || strings.Contains(err.Error(), testSMTPPass) {
		t.Fatalf("want an error without the password, got %v", err == nil)
	}
}

func testSettings(t *testing.T) Settings {
	t.Helper()
	s, err := LoadSettings(env(requiredEnv()))
	if err != nil {
		t.Fatal(err)
	}
	s.BootstrapFile = filepath.Join(t.TempDir(), "rdeststream.json")
	s.Timeout = 10 * time.Second
	return s
}

func TestSuccessfulRunWritesTheFile(t *testing.T) {
	s := testSettings(t)
	f := newFake()
	var stdout, stderr bytes.Buffer
	if code := execute(context.Background(), s, f, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if l := splitLines(stdout.String()); !slices.Equal(l[len(l)-2:], []string{"bootstrap file " + s.BootstrapFile + ": created", "sync PAT cleanup: unchanged"}) {
		t.Fatalf("last lines %q", l[len(l)-2:])
	}
	first, err := os.ReadFile(s.BootstrapFile)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(s.BootstrapFile)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	var fields map[string]string
	if err := json.Unmarshal(first, &fields); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"issuer", "client_id", "app_client_id", "project_id", "sync_pat", "sync_pat_id"} {
		if fields[k] == "" {
			t.Errorf("field %s empty", k)
		}
	}

	stdout.Reset()
	if code := execute(context.Background(), s, f, &stdout, &stderr); code != 0 {
		t.Fatalf("second run: exit %d, stderr %q", code, stderr.String())
	}
	second, _ := os.ReadFile(s.BootstrapFile)
	if !bytes.Equal(first, second) {
		t.Fatal("second run changed the file")
	}
	for _, l := range splitLines(stdout.String()) {
		if !strings.HasSuffix(l, ": unchanged") && !strings.HasSuffix(l, ": skipped") {
			t.Errorf("second run line %q", l)
		}
	}
}

func TestFailedRunLeavesThePreviousFileUntouched(t *testing.T) {
	s := testSettings(t)
	f := newFake()
	var stdout, stderr bytes.Buffer
	if code := execute(context.Background(), s, f, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	before, _ := os.ReadFile(s.BootstrapFile)

	// Changed panel domain, but the app update fails.
	s.PanelDomain = "panel2.example.test"
	f.resetCalls()
	f.failAt = 5 // OrgID, FindProjects, FindRoles, FindApps, UpdateApp
	stderr.Reset()
	code := execute(context.Background(), s, f, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if msg := stderr.String(); !strings.HasPrefix(msg, "bootstrap: app RdestStream Web: ") || strings.Count(msg, "\n") != 1 {
		t.Fatalf("stderr %q; want one line naming the step", msg)
	}
	after, _ := os.ReadFile(s.BootstrapFile)
	if !bytes.Equal(before, after) {
		t.Fatal("a failed run changed the file")
	}
	if entries, _ := os.ReadDir(filepath.Dir(s.BootstrapFile)); len(entries) != 1 {
		t.Fatalf("%d files in the bootstrap directory, want 1", len(entries))
	}
}

func TestUnreadablePreviousFileIsReplaced(t *testing.T) {
	s := testSettings(t)
	if err := os.WriteFile(s.BootstrapFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := execute(context.Background(), s, newFake(), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), s.BootstrapFile) {
		t.Fatalf("stderr %q; want a warning naming the file", stderr.String())
	}
	if _, ok, err := config.ReadBootstrapFile(s.BootstrapFile); !ok || err != nil {
		t.Fatalf("file not replaced: %v", err)
	}
}

// The unreadable file recorded the PAT the server may hold, but nothing
// tells which one it was: a new PAT is issued, recorded, and only then are
// the others revoked.
func TestUnreadablePreviousFileRevokesOtherPATsAfterWrite(t *testing.T) {
	s := testSettings(t)
	f := newFake()
	if code, _, stderr := executeFake(t, s, f); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	old, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
	if err := os.WriteFile(s.BootstrapFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var fileAtRevoke []string
	f.onRevoke = func(string) {
		r, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
		fileAtRevoke = append(fileAtRevoke, r.SyncPATID)
	}
	f.resetCalls()
	code, lines, stderr := executeFake(t, s, f)
	if code != 0 || !strings.HasPrefix(stderr, "bootstrap: ignoring the previous result: ") {
		t.Fatalf("exit %d, stderr %q; want 0 and the warning about the file", code, stderr)
	}
	cur, ok, err := config.ReadBootstrapFile(s.BootstrapFile)
	if !ok || err != nil || cur.SyncPATID == old.SyncPATID {
		t.Fatalf("file read %v, error %v, new PAT ID %v; want the file replaced with a new PAT", ok, err, cur.SyncPATID != old.SyncPATID)
	}
	if !slices.Equal(fileAtRevoke, []string{cur.SyncPATID}) {
		t.Fatalf("revocations saw recorded IDs %v, want one revocation after the new file %s was written", fileAtRevoke, cur.SyncPATID)
	}
	if pats := f.patsOf(syncUserID(t, f)); !slices.Equal(pats, []string{cur.SyncPATID}) {
		t.Fatalf("sync user PATs %v, want only %s", pats, cur.SyncPATID)
	}
	wantTail := []string{"sync PAT: created", "bootstrap file " + s.BootstrapFile + ": created", "sync PAT cleanup: updated"}
	if len(lines) < 3 || !slices.Equal(lines[len(lines)-3:], wantTail) {
		t.Fatalf("lines %q; want them to end with %q", lines, wantTail)
	}
}

func TestDomainIsQuotedAtMostAsHostName(t *testing.T) {
	for _, raw := range []string{
		"operator:hunter2-secret@auth.example.test",
		"operator@auth.example.test",
		"https://auth.example.test/hunter2-path",
		"auth.example.test/hunter2-path",
		"auth.example.test:hunter2",
		"auth.example.test:99999",
	} {
		for _, name := range []string{"AUTH_DOMAIN", "PANEL_DOMAIN"} {
			m := requiredEnv()
			m[name] = raw
			_, err := LoadSettings(env(m))
			if err == nil || !strings.HasPrefix(err.Error(), name+": ") {
				t.Errorf("%s of %d bytes: error %v, want one naming %s", name, len(raw), err, name)
				continue
			}
			for _, leak := range []string{"hunter2", "operator", "https", "99999"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error %q quotes more than the host name", err)
				}
			}
			if strings.Contains(raw, "@") && !strings.Contains(err.Error(), "must not contain user information") {
				t.Errorf("error %q does not say that user information is not allowed", err)
			}
		}
	}
}

func TestMainExits2OnInvalidEnvironment(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Main(context.Background(), env(map[string]string{}), &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "AUTH_DOMAIN") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 2, nothing, AUTH_DOMAIN named", code, stdout.String(), stderr.String())
	}
	if msg := stderr.String(); !strings.HasSuffix(msg, "\n") || strings.HasSuffix(msg, "\n\n") {
		t.Fatalf("stderr %q; want it to end in exactly one newline", msg)
	}
}

func TestInternalURLIsQuotedAtMostAsSchemeAndHost(t *testing.T) {
	for _, raw := range []string{
		"http://operator:hunter2-secret@zitadel:8080",
		"http://zitadel:8080/prefix?token=hunter2-secret",
		"zitadel:hunter2-secret",
		"http://zitadel:8080#hunter2-secret",
	} {
		m := requiredEnv()
		m["ZITADEL_INTERNAL_URL"] = raw
		_, err := LoadSettings(env(m))
		if err == nil || !strings.HasPrefix(err.Error(), "ZITADEL_INTERNAL_URL: ") {
			t.Errorf("%d-byte URL: error %v, want one naming ZITADEL_INTERNAL_URL", len(raw), err)
			continue
		}
		for _, leak := range []string{"hunter2", "operator", "prefix", "token"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("error %q quotes more than scheme and host", err)
			}
		}
	}
	var stdout, stderr bytes.Buffer
	m := requiredEnv()
	m["ZITADEL_INTERNAL_URL"] = "http://operator:hunter2-secret@zitadel:8080"
	if code := Main(context.Background(), env(m), &stdout, &stderr); code != 2 || strings.Contains(stderr.String(), "hunter2") {
		t.Fatalf("exit %d, secret in stderr %v; want 2 and none", code, strings.Contains(stderr.String(), "hunter2"))
	}
}

// sync user of the bootstrap organization in f.
func syncUserID(t *testing.T, f *fakeZitadel) string {
	t.Helper()
	u := f.machine(SyncUserName)
	if u == nil {
		t.Fatal("no sync user")
	}
	return u.ID
}

// After the file is lost (or deleted to rotate the PAT), the next run
// issues a PAT, writes the file and only then revokes the old PAT.
func TestRevokesOtherSyncPATsAfterWrite(t *testing.T) {
	s := testSettings(t)
	f := newFake()
	if code, _, stderr := executeFake(t, s, f); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	old, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
	if err := os.Remove(s.BootstrapFile); err != nil {
		t.Fatal(err)
	}
	var fileAtRevoke []string
	f.onRevoke = func(string) {
		r, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
		fileAtRevoke = append(fileAtRevoke, r.SyncPATID)
	}
	f.resetCalls()
	code, lines, stderr := executeFake(t, s, f)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	cur, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
	if cur.SyncPATID == old.SyncPATID || cur.SyncPAT == old.SyncPAT {
		t.Fatal("no new PAT recorded")
	}
	if !slices.Equal(fileAtRevoke, []string{cur.SyncPATID}) {
		t.Fatalf("revocations saw recorded IDs %v, want one revocation after the new file %s was written", fileAtRevoke, cur.SyncPATID)
	}
	if _, valid := f.pats[old.SyncPAT]; valid {
		t.Fatal("the old PAT still authenticates")
	}
	if pats := f.patsOf(syncUserID(t, f)); !slices.Equal(pats, []string{cur.SyncPATID}) {
		t.Fatalf("sync user PATs %v, want only %s", pats, cur.SyncPATID)
	}
	if !slices.Contains(lines, "sync PAT: created") || lines[len(lines)-1] != "sync PAT cleanup: updated" {
		t.Fatalf("lines %q; want the PAT created and the cleanup updated", lines)
	}
}

func TestDoesNotRevokeWhenWriteFails(t *testing.T) {
	s := testSettings(t)
	f := newFake()
	if code, _, stderr := executeFake(t, s, f); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	old, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
	s.BootstrapFile = filepath.Join(t.TempDir(), "absent-dir", "rdeststream.json")
	f.resetCalls()
	code, lines, stderr := executeFake(t, s, f)
	if code != 1 || !strings.Contains(stderr, "write bootstrap file") {
		t.Fatalf("exit %d, stderr %q; want 1 and the write error", code, stderr)
	}
	if n := f.count("RevokePAT") + f.count("ListPATs"); n != 0 {
		t.Fatalf("%d cleanup calls after a failed write, want none", n)
	}
	if _, valid := f.pats[old.SyncPAT]; !valid {
		t.Fatal("the PAT the server holds was revoked")
	}
	for _, l := range lines {
		if strings.HasPrefix(l, "bootstrap file") || strings.HasPrefix(l, "sync PAT cleanup") {
			t.Fatalf("line %q after a failed write", l)
		}
	}
}

func TestKeepsRecordedPAT(t *testing.T) {
	s := testSettings(t)
	f := newFake()
	if code, _, stderr := executeFake(t, s, f); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	before, _ := os.ReadFile(s.BootstrapFile)
	rec, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
	// PATs no file records: lost IssuePAT answers, or issued by hand.
	f.addPAT(syncUserID(t, f))
	f.addPAT(syncUserID(t, f))
	f.resetCalls()
	code, lines, stderr := executeFake(t, s, f)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	after, _ := os.ReadFile(s.BootstrapFile)
	if !bytes.Equal(before, after) || f.count("IssuePAT") != 0 {
		t.Fatalf("file changed %v, IssuePAT called %d times; want neither", !bytes.Equal(before, after), f.count("IssuePAT"))
	}
	if _, valid := f.pats[rec.SyncPAT]; !valid {
		t.Fatal("the recorded PAT was revoked")
	}
	if pats := f.patsOf(syncUserID(t, f)); !slices.Equal(pats, []string{rec.SyncPATID}) || f.count("RevokePAT") != 2 {
		t.Fatalf("sync user PATs %v after %d revocations, want only %s after 2", pats, f.count("RevokePAT"), rec.SyncPATID)
	}
	if !slices.Contains(lines, "sync PAT: unchanged") || lines[len(lines)-1] != "sync PAT cleanup: updated" {
		t.Fatalf("lines %q", lines)
	}

	f.resetCalls()
	if _, lines, _ := executeFake(t, s, f); lines[len(lines)-1] != "sync PAT cleanup: unchanged" || f.count("RevokePAT") != 0 {
		t.Fatalf("third run: last line %q, %d revocations; want unchanged and none", lines[len(lines)-1], f.count("RevokePAT"))
	}
}

// A file written before sync_pat_id existed gets a new PAT, because only a
// recorded ID tells the cleanup which PAT to keep.
func TestFileWithoutPATIDGetsANewPAT(t *testing.T) {
	s := testSettings(t)
	f := newFake()
	if code, _, stderr := executeFake(t, s, f); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	old, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
	legacy := old
	legacy.SyncPATID = ""
	if err := config.WriteBootstrapFile(s.BootstrapFile, legacy); err != nil {
		t.Fatal(err)
	}
	code, lines, stderr := executeFake(t, s, f)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	cur, _, _ := config.ReadBootstrapFile(s.BootstrapFile)
	if cur.SyncPATID == "" || cur.SyncPAT == old.SyncPAT {
		t.Fatal("no new PAT with an ID recorded")
	}
	if _, valid := f.pats[old.SyncPAT]; valid {
		t.Fatal("the unrecorded old PAT still authenticates")
	}
	for _, want := range []string{"sync PAT: created", "bootstrap file " + s.BootstrapFile + ": updated", "sync PAT cleanup: updated"} {
		if !slices.Contains(lines, want) {
			t.Fatalf("lines %q lack %q", lines, want)
		}
	}
}

func TestCleanupFailureWarnsWithoutFailing(t *testing.T) {
	s := testSettings(t)
	f := newFake()
	if code, _, stderr := executeFake(t, s, f); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	f.addPAT(syncUserID(t, f))
	f.resetCalls()
	f.failAt = len(secondRunCallsWithoutSMTP) + 2 // the first RevokePAT
	code, lines, stderr := executeFake(t, s, f)
	if f.calls[f.failAt-1] != "RevokePAT" {
		t.Fatalf("call %d is %s, want RevokePAT; calls %v", f.failAt, f.calls[f.failAt-1], f.calls)
	}
	if code != 0 || lines[len(lines)-1] != "sync PAT cleanup: failed" || !strings.HasPrefix(stderr, "bootstrap: warning: sync PAT cleanup: ") ||
		strings.Count(stderr, "\n") != 1 {
		t.Fatalf("exit %d, last line %q, stderr %q; want 0, the failure line and a one-line warning", code, lines[len(lines)-1], stderr)
	}
}

// secondRunCallsWithoutSMTP are the calls of an unchanged run without
// SMTP, up to the PAT check.
var secondRunCallsWithoutSMTP = []string{
	"OrgID", "FindProjects", "FindRoles", "FindApps", "FindApps", "FindMachineUsers", "FindOrgMembers",
	"FindHumansByEmail", "FindAuthorizations", "GetInstanceLockoutPolicy", "GetOrgLockoutPolicy", "GetInstanceLoginPolicy", "GetOrgLoginPolicy",
	"PATOwner", "ListPATs",
}
