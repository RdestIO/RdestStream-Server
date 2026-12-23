package bootstrap

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

const userStateLocked = "USER_STATE_LOCKED"

// lockoutWrites returns the lockout policy updates among f's calls.
func lockoutWrites(f *fakeZitadel) []string {
	var w []string
	for _, c := range f.writes() {
		if strings.HasSuffix(c, "LockoutPolicy") {
			w = append(w, c)
		}
	}
	return w
}

// stepLine returns the result printed for step, "" when it is missing.
func stepLine(lines []string, step string) string {
	for _, l := range lines {
		if r, ok := strings.CutPrefix(l, step+": "); ok {
			return r
		}
	}
	return ""
}

// A fresh Zitadel locks nobody out (both counts 0): the first run sets the
// instance's default policy, the second changes nothing.
func TestLockoutPolicyEnabledOnFreshInstance(t *testing.T) {
	f := newFake()
	first, lines := mustRun(t, f, testInputs())
	if got := stepLine(lines, "lockout policy"); got != Updated {
		t.Fatalf("lockout policy: %q, want %q", got, Updated)
	}
	want := LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5, Default: true}
	if f.instanceLockout != want {
		t.Fatalf("instance policy %+v, want %+v", f.instanceLockout, want)
	}
	if w := lockoutWrites(f); !slices.Equal(w, []string{"UpdateInstanceLockoutPolicy"}) {
		t.Fatalf("lockout writes %v, want one instance update", w)
	}

	f.resetCalls()
	in := testInputs()
	in.Previous = &first
	_, lines = mustRun(t, f, in)
	if got := stepLine(lines, "lockout policy"); got != Unchanged {
		t.Fatalf("second run lockout policy: %q, want %q", got, Unchanged)
	}
	if w := lockoutWrites(f); len(w) != 0 {
		t.Fatalf("second run lockout writes %v, want none", w)
	}
}

// Per count: a policy that already locks out at or below the wanted count
// is the operator's and stays; one that locks out later, or never (0), is
// tightened to the wanted count.
func TestLockoutPolicyNeverLoosensAStricterPolicy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cur, set LockoutPolicy // set: the policy after the run
		result   string
	}{
		{"stricter on both", LockoutPolicy{MaxPasswordAttempts: 3, MaxOTPAttempts: 2}, LockoutPolicy{MaxPasswordAttempts: 3, MaxOTPAttempts: 2}, Unchanged},
		{"equal", LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5}, LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5}, Unchanged},
		{"stricter password, OTP off", LockoutPolicy{MaxPasswordAttempts: 3}, LockoutPolicy{MaxPasswordAttempts: 3, MaxOTPAttempts: 5}, Updated},
		{"looser on both", LockoutPolicy{MaxPasswordAttempts: 50, MaxOTPAttempts: 20}, LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5}, Updated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake()
			f.instanceLockout = tc.cur
			f.instanceLockout.Default = true
			_, lines := mustRun(t, f, testInputs())
			if got := stepLine(lines, "lockout policy"); got != tc.result {
				t.Fatalf("lockout policy: %q, want %q", got, tc.result)
			}
			want := tc.set
			want.Default = true
			if f.instanceLockout != want {
				t.Fatalf("instance policy %+v, want %+v", f.instanceLockout, want)
			}
			if n := len(lockoutWrites(f)); (n == 1) != (tc.result == Updated) || n > 1 {
				t.Fatalf("lockout writes %v for result %s", lockoutWrites(f), tc.result)
			}
		})
	}
}

// An organization policy of its own overrides the instance's for the
// organization's users, all of whom sign in to the panel; it gets the same
// treatment. An organization following the instance is left alone.
func TestLockoutPolicyOfTheOrganization(t *testing.T) {
	t.Run("own policy, lockout off", func(t *testing.T) {
		f := newFake()
		f.orgLockout = &LockoutPolicy{}
		_, lines := mustRun(t, f, testInputs())
		if got := stepLine(lines, "lockout policy"); got != Updated {
			t.Fatalf("lockout policy: %q, want %q", got, Updated)
		}
		if want := (LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5}); *f.orgLockout != want {
			t.Fatalf("organization policy %+v, want %+v", *f.orgLockout, want)
		}
		if w := lockoutWrites(f); !slices.Equal(w, []string{"UpdateInstanceLockoutPolicy", "UpdateOrgLockoutPolicy"}) {
			t.Fatalf("lockout writes %v", w)
		}
	})
	t.Run("own stricter policy", func(t *testing.T) {
		f := newFake()
		f.instanceLockout = LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5, Default: true}
		f.orgLockout = &LockoutPolicy{MaxPasswordAttempts: 4, MaxOTPAttempts: 2}
		_, lines := mustRun(t, f, testInputs())
		if got := stepLine(lines, "lockout policy"); got != Unchanged {
			t.Fatalf("lockout policy: %q, want %q", got, Unchanged)
		}
		if w := lockoutWrites(f); len(w) != 0 {
			t.Fatalf("lockout writes %v, want none", w)
		}
	})
	t.Run("following the instance", func(t *testing.T) {
		f := newFake()
		mustRun(t, f, testInputs())
		if f.count("GetOrgLockoutPolicy") != 1 || f.count("UpdateOrgLockoutPolicy") != 0 || f.orgLockout != nil {
			t.Fatalf("calls %v; want the organization policy read and not written", f.calls)
		}
	})
}

// A wanted count of 0 leaves that count as it is; both 0 skips the step.
func TestLockoutPolicyZeroLeavesTheCountAlone(t *testing.T) {
	f := newFake()
	f.instanceLockout = LockoutPolicy{MaxOTPAttempts: 7, Default: true}
	in := testInputs()
	in.Lockout = LockoutPolicy{MaxPasswordAttempts: 8}
	_, lines := mustRun(t, f, in)
	if got := stepLine(lines, "lockout policy"); got != Updated {
		t.Fatalf("lockout policy: %q, want %q", got, Updated)
	}
	if want := (LockoutPolicy{MaxPasswordAttempts: 8, MaxOTPAttempts: 7, Default: true}); f.instanceLockout != want {
		t.Fatalf("instance policy %+v, want %+v", f.instanceLockout, want)
	}

	f = newFake()
	in.Lockout = LockoutPolicy{}
	_, lines = mustRun(t, f, in)
	if got := stepLine(lines, "lockout policy"); got != Skipped {
		t.Fatalf("lockout policy: %q, want %q", got, Skipped)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "Lockout") {
			t.Fatalf("calls %v; want no lockout policy call", f.calls)
		}
	}
}

// Zitadel answers an update that changes nothing with an error; the step
// counts it as unchanged.
func TestLockoutPolicyNoChangesAnswerIsUnchanged(t *testing.T) {
	f := newFake()
	f.lockoutNoChanges = true
	_, lines := mustRun(t, f, testInputs())
	if got := stepLine(lines, "lockout policy"); got != Unchanged {
		t.Fatalf("lockout policy: %q, want %q", got, Unchanged)
	}
}

// Anyone who knows the first admin's address can lock the account with
// wrong passwords. It stays the first admin: the run neither fails (the
// server waits for it) nor grants anything to anybody else, and it tells
// the operator how to unlock.
func TestLockedFirstAdminStaysTheFirstAdmin(t *testing.T) {
	f := newFake()
	in := afterFirstRun(t, f, func(string) { f.humans[0].State = userStateLocked })
	var warn bytes.Buffer
	in.Warn = &warn
	_, lines, err := runFake(t, f, in)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if stepLine(lines, "admin grant") != Unchanged || stepLine(lines, "admin unlock") != Unchanged {
		t.Fatalf("lines %q; want admin grant and admin unlock unchanged", lines)
	}
	if f.count("UnlockUser") != 0 || f.humans[0].State != userStateLocked {
		t.Fatal("the admin was unlocked without BOOTSTRAP_UNLOCK_ADMIN")
	}
	w := warn.String()
	if !strings.HasPrefix(w, "bootstrap: warning: admin unlock: ") || strings.Count(w, "\n") != 1 ||
		!strings.Contains(w, testAdminEmail) || !strings.Contains(w, "docker compose run --rm -e BOOTSTRAP_UNLOCK_ADMIN=true bootstrap") {
		t.Fatalf("warnings %q; want one line naming the admin and the unlock command", w)
	}
}

// A locked first admin on a fresh instance still gets the admin role.
func TestLockedFirstAdminIsGrantedOnFirstRun(t *testing.T) {
	f := newFake()
	f.humans[0].State = userStateLocked
	_, lines := mustRun(t, f, testInputs())
	if stepLine(lines, "admin grant") != Created {
		t.Fatalf("lines %q; want admin grant created", lines)
	}
}

func TestUnlockAdminUnlocksTheLockedFirstAdmin(t *testing.T) {
	f := newFake()
	in := afterFirstRun(t, f, func(string) { f.humans[0].State = userStateLocked })
	in.UnlockAdmin = true
	var warn bytes.Buffer
	in.Warn = &warn
	_, lines := mustRun(t, f, in)
	if got := stepLine(lines, "admin unlock"); got != Updated {
		t.Fatalf("admin unlock: %q, want %q", got, Updated)
	}
	if w := f.writes(); !slices.Equal(w, []string{"UnlockUser"}) || f.unlocked[0] != defaultAdmin().ID {
		t.Fatalf("writes %v, unlocked %v; want one UnlockUser of the first admin", w, f.unlocked)
	}
	if f.humans[0].State != UserStateActive || warn.Len() != 0 {
		t.Fatalf("state %s, warnings %q", f.humans[0].State, warn.String())
	}
}

func TestUnlockAdminLeavesAnUnlockedAdminAlone(t *testing.T) {
	f := newFake()
	in := afterFirstRun(t, f, func(string) {})
	in.UnlockAdmin = true
	_, lines := mustRun(t, f, in)
	if got := stepLine(lines, "admin unlock"); got != Unchanged || f.count("UnlockUser") != 0 {
		t.Fatalf("admin unlock: %q, UnlockUser %d; want unchanged and none", got, f.count("UnlockUser"))
	}
}

// Without a qualifying first admin there is nobody the step may unlock.
func TestUnlockAdminSkipsWithoutAFirstAdmin(t *testing.T) {
	f := newFake()
	in := afterFirstRun(t, f, func(pid string) {
		f.addAdmin("human-other", pid)
		f.humans[0].Username = "renamed"
		f.humans[0].State = userStateLocked
	})
	in.UnlockAdmin = true
	_, lines := mustRun(t, f, in)
	if stepLine(lines, "admin grant") != Skipped || stepLine(lines, "admin unlock") != Skipped || f.count("UnlockUser") != 0 {
		t.Fatalf("lines %q, UnlockUser %d; want both admin steps skipped and no unlock", lines, f.count("UnlockUser"))
	}
}

// A locked administrator other than the first admin is still an
// administrator of the instance.
func TestLockedOtherAdminCounts(t *testing.T) {
	f := newFake()
	in := afterFirstRun(t, f, func(pid string) {
		f.humans[0].State = "USER_STATE_INACTIVE"
		f.addAdmin("human-other", pid)
		f.humans[len(f.humans)-1].State = userStateLocked
	})
	_, lines := mustRun(t, f, in)
	if stepLine(lines, "admin grant") != Skipped {
		t.Fatalf("lines %q; want admin grant skipped", lines)
	}
}

func TestLoadSettingsLockout(t *testing.T) {
	s, err := LoadSettings(env(requiredEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if want := (LockoutPolicy{MaxPasswordAttempts: 10, MaxOTPAttempts: 5}); s.Lockout != want || s.UnlockAdmin {
		t.Fatalf("defaults: lockout %+v, unlock admin %v; want %+v and false", s.Lockout, s.UnlockAdmin, want)
	}
	m := requiredEnv()
	m["ZITADEL_LOCKOUT_PASSWORD_ATTEMPTS"], m["ZITADEL_LOCKOUT_OTP_ATTEMPTS"], m["BOOTSTRAP_UNLOCK_ADMIN"] = "0", "3", "true"
	if s, err = LoadSettings(env(m)); err != nil {
		t.Fatal(err)
	}
	if want := (LockoutPolicy{MaxOTPAttempts: 3}); s.Lockout != want || !s.UnlockAdmin {
		t.Fatalf("lockout %+v, unlock admin %v; want %+v and true", s.Lockout, s.UnlockAdmin, want)
	}
	m["ZITADEL_LOCKOUT_PASSWORD_ATTEMPTS"], m["ZITADEL_LOCKOUT_OTP_ATTEMPTS"], m["BOOTSTRAP_UNLOCK_ADMIN"] = "-1", "five", "maybe"
	_, err = LoadSettings(env(m))
	if err == nil {
		t.Fatal("LoadSettings accepted invalid values")
	}
	for _, name := range []string{"ZITADEL_LOCKOUT_PASSWORD_ATTEMPTS: ", "ZITADEL_LOCKOUT_OTP_ATTEMPTS: ", "BOOTSTRAP_UNLOCK_ADMIN: "} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
}
