package config

import (
	"os"
	"strings"
	"testing"
)

// TestLoadTrustedProxiesDefault: unset trusts the compose service caddy,
// set but empty trusts nobody, anything else is taken as given.
func TestLoadTrustedProxiesDefault(t *testing.T) {
	setStrictEnv(t)
	t.Setenv("TRUSTED_PROXIES", "")
	if err := os.Unsetenv("TRUSTED_PROXIES"); err != nil {
		t.Fatal(err)
	}
	c, err := Load()
	if err != nil {
		t.Fatalf("Load, unset: %v", err)
	}
	if c.TrustedProxies != "caddy" {
		t.Fatalf("unset: TrustedProxies = %q, want caddy", c.TrustedProxies)
	}
	for _, v := range []string{"", "10.0.0.1, caddy"} {
		t.Setenv("TRUSTED_PROXIES", v)
		c, err := Load()
		if err != nil {
			t.Fatalf("Load, %q: %v", v, err)
		}
		if c.TrustedProxies != v {
			t.Fatalf("TrustedProxies = %q, want %q", c.TrustedProxies, v)
		}
	}
}

// TestLoadStrictRejectsInvalidTrustedProxies: an invalid entry stops the
// start, without the value in the message; a name that does not resolve is
// valid.
func TestLoadStrictRejectsInvalidTrustedProxies(t *testing.T) {
	setStrictEnv(t)
	for _, bad := range []string{"300.1.1.1", "caddy, 10.0.0.0/33", "bad host!", "-caddy", "a..b"} {
		t.Setenv("TRUSTED_PROXIES", bad)
		_, err := Load()
		if err == nil {
			t.Fatalf("%q: Load accepted it", bad)
		}
		v := violations(t, err)
		if len(v) != 1 || !strings.HasPrefix(v[0], "TRUSTED_PROXIES: ") {
			t.Fatalf("%q: violations = %q", bad, v)
		}
		for _, part := range strings.Split(bad, ",") {
			if p := strings.TrimSpace(part); p != "caddy" && strings.Contains(err.Error(), p) {
				t.Fatalf("%q: error quotes the value: %v", bad, err)
			}
		}
	}
	for _, good := range []string{"no-such-host.invalid", "caddy", "", " 172.30.0.0/24 , 2001:db8::1 "} {
		t.Setenv("TRUSTED_PROXIES", good)
		if _, err := Load(); err != nil {
			t.Fatalf("%q: %v", good, err)
		}
	}
}

func TestParseTrustedProxiesEntries(t *testing.T) {
	prefixes, hosts, err := ParseTrustedProxies(" caddy. , 172.30.0.5/24,2001:db8::1 ,, ")
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 || hosts[0] != "caddy" {
		t.Fatalf("hosts = %v", hosts)
	}
	if len(prefixes) != 2 || prefixes[0].String() != "172.30.0.0/24" || prefixes[1].String() != "2001:db8::1/128" {
		t.Fatalf("prefixes = %v", prefixes)
	}
}

// TestLoadQuotas: defaults, explicit values (0 = no limit) and refusal of a
// value that is not a whole number of 0 or more.
func TestLoadQuotas(t *testing.T) {
	setStrictEnv(t)
	keys := []string{"LEAD_MAX_STREAMS_PER_TEAM", "LEAD_MAX_RECORDING_STREAMS_PER_TEAM", "LEAD_INVITES_PER_DAY", "RECORDINGS_MIN_FREE_MB", "RETENTION_DAYS"}
	for _, k := range keys {
		t.Setenv(k, "")
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.LeadMaxStreamsPerTeam != 50 || c.LeadMaxRecordingStreamsPerTeam != 50 || c.LeadInvitesPerDay != 100 || c.RecordingsMinFreeMB != 1024 || c.RetentionDays != 0 {
		t.Fatalf("defaults = %d %d %d %d", c.LeadMaxStreamsPerTeam, c.LeadMaxRecordingStreamsPerTeam, c.LeadInvitesPerDay, c.RecordingsMinFreeMB)
	}
	for _, k := range keys {
		t.Setenv(k, "0")
	}
	if c, err = Load(); err != nil || c.LeadMaxStreamsPerTeam != 0 || c.LeadInvitesPerDay != 0 || c.RecordingsMinFreeMB != 0 {
		t.Fatalf("zeros: %+v %v", c, err)
	}
	for _, k := range keys {
		for _, bad := range []string{"-1", "x", "1.5"} {
			t.Setenv(k, bad)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), k) {
				t.Fatalf("%s=%s: err = %v", k, bad, err)
			}
		}
		t.Setenv(k, "0")
	}
}

// TestLoadDevModeRejectsInvalidTrustedProxies: DEV_MODE skips the secret
// checks but not this one; an invalid entry stops the start in any mode.
func TestLoadDevModeRejectsInvalidTrustedProxies(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("TRUSTED_PROXIES", "caddy, 10.0.0.0/33")
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES") {
		t.Fatalf("DEV_MODE Load = %v, want a TRUSTED_PROXIES error", err)
	}
	if strings.Contains(err.Error(), "10.0.0.0/33") {
		t.Fatalf("error quotes the value: %v", err)
	}
	t.Setenv("TRUSTED_PROXIES", "caddy")
	if _, err := Load(); err != nil {
		t.Fatalf("DEV_MODE Load, valid value: %v", err)
	}
}
