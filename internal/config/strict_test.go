package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setStrictEnv sets an environment that Load accepts with DEV_MODE unset:
// every secret MinSecretLen long, Zitadel fully configured, no ADMIN_TOKEN,
// no bootstrap file. No PG* variable and an empty HOME keep pgx's view of
// DB_URL independent of the runner's environment.
func setStrictEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "PG") {
			t.Setenv(k, "") // restores the runner's value after the test
			if err := os.Unsetenv(k); err != nil {
				t.Fatal(err)
			}
		}
	}
	for k, v := range map[string]string{
		"HOME":                  t.TempDir(),
		"DEV_MODE":              "",
		"BOOTSTRAP_FILE":        filepath.Join(t.TempDir(), "absent.json"),
		"BOOTSTRAP_REQUIRED":    "",
		"DB_URL":                "postgres://rdest:generated-db-password@postgres.example.test:5432/rdest?sslmode=disable",
		"PUBLIC_RTSP_HOST":      "rtsp.example.test",
		"MEDIAMTX_HOOK_SECRET":  "",
		"PLAYBACK_SECRET":       strings.Repeat("p", MinSecretLen),
		"ADMIN_TOKEN":           "",
		"ZITADEL_ISSUER":        "https://auth.example.test",
		"ZITADEL_CLIENT_ID":     "web-client",
		"ZITADEL_APP_CLIENT_ID": "",
		"ZITADEL_PROJECT_ID":    "project-1",
		"ZITADEL_PAT":           "",
	} {
		t.Setenv(k, v)
	}
}

func setEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
}

// violations returns the lines of a ValidateStrict error after its header.
func violations(t *testing.T, err error) []string {
	t.Helper()
	lines := strings.Split(err.Error(), "\n")
	if len(lines) < 2 {
		t.Fatalf("error %q has no violation lines", err)
	}
	return lines[1:]
}

func TestLoadStrictRejects(t *testing.T) {
	long := strings.Repeat("x", MinSecretLen)
	dir := t.TempDir()
	passfile := writePasswordFiles(t, dir)
	for _, tc := range []struct {
		name    string
		env     map[string]string
		wantVar string
		line    string // the exact violation line, when set
		leak    string // must not appear in the error, besides every env value
	}{
		{name: "PLAYBACK_SECRET shorter than MinSecretLen",
			env: map[string]string{"PLAYBACK_SECRET": long[:MinSecretLen-1]}, wantVar: "PLAYBACK_SECRET"},
		{name: "PLAYBACK_SECRET placeholder",
			env: map[string]string{"PLAYBACK_SECRET": "Change-Me-Playback-Secret" + long}, wantVar: "PLAYBACK_SECRET"},
		{name: "MEDIAMTX_HOOK_SECRET set but shorter than MinSecretLen",
			env: map[string]string{"MEDIAMTX_HOOK_SECRET": long[:MinSecretLen-1]}, wantVar: "MEDIAMTX_HOOK_SECRET"},
		{name: "MEDIAMTX_HOOK_SECRET placeholder",
			env: map[string]string{"MEDIAMTX_HOOK_SECRET": "CHANGE-ME" + long}, wantVar: "MEDIAMTX_HOOK_SECRET"},
		{name: "MEDIAMTX_HOOK_SECRET with a character other than letters and digits",
			env: map[string]string{"MEDIAMTX_HOOK_SECRET": long + "@x"}, wantVar: "MEDIAMTX_HOOK_SECRET"},
		{name: "ADMIN_TOKEN set but shorter than MinSecretLen",
			env: map[string]string{"ADMIN_TOKEN": long[:MinSecretLen-1]}, wantVar: "ADMIN_TOKEN"},
		{name: "ADMIN_TOKEN placeholder",
			env: map[string]string{"ADMIN_TOKEN": "change-me-ADMIN" + long}, wantVar: "ADMIN_TOKEN"},
		{name: "ZITADEL_ISSUER without ZITADEL_CLIENT_ID",
			env: map[string]string{"ZITADEL_CLIENT_ID": ""}, wantVar: "ZITADEL_CLIENT_ID"},
		{name: "ZITADEL_ISSUER without ZITADEL_PROJECT_ID",
			env: map[string]string{"ZITADEL_PROJECT_ID": ""}, wantVar: "ZITADEL_PROJECT_ID"},
		{name: "DB_URL placeholder password",
			env:  map[string]string{"DB_URL": "postgres://rdest:Change-Me-Db@postgres.example.test:5432/rdest"},
			line: "DB_URL: placeholder password", leak: "Change-Me-Db"},
		{name: "DB_URL placeholder password in the query",
			env:  map[string]string{"DB_URL": "postgres://rdest:generated-db-password@postgres.example.test:5432/rdest?password=change-me-db"},
			line: "DB_URL: placeholder password", leak: "change-me-db"},
		{name: "DB_URL repeated query password, placeholder last",
			env:  map[string]string{"DB_URL": "postgres://rdest:generated-db-password@postgres.example.test:5432/rdest?password=other-db-password&password=CHANGE-ME-db"},
			line: "DB_URL: placeholder password", leak: "CHANGE-ME-db"},
		{name: "DB_URL userinfo with ^, which net/url rejects",
			env:  map[string]string{"DB_URL": "postgres://rdest:CHANGE-ME-db^1@postgres.example.test:5432/rdest"},
			line: "DB_URL: placeholder password", leak: "CHANGE-ME-db^1"},
		{name: "DB_URL userinfo with |, which net/url rejects",
			env:  map[string]string{"DB_URL": "postgres://rdest:CHANGE-ME-db|1@postgres.example.test:5432/rdest"},
			line: "DB_URL: placeholder password", leak: "CHANGE-ME-db|1"},
		{name: "DB_URL keyword/value placeholder password",
			env:  map[string]string{"DB_URL": "host=postgres.example.test user=rdest password=change-me-db dbname=rdest"},
			line: "DB_URL: placeholder password", leak: "change-me-db"},
		{name: "DB_URL keyword/value quoted placeholder password",
			env:  map[string]string{"DB_URL": "host=postgres.example.test password='CHANGE-ME db' user=rdest"},
			line: "DB_URL: placeholder password", leak: "CHANGE-ME db"},
		// A service or passfile that DB_URL names itself is part of DB_URL.
		{name: "DB_URL names a service with a placeholder password",
			env: map[string]string{
				"DB_URL":        "postgres://rdest@postgres.example.test:5432/rdest?service=rdest",
				"PGSERVICEFILE": filepath.Join(dir, "pg_service.conf"),
			},
			line: "DB_URL: placeholder password", leak: "change-me-db"},
		{name: "DB_URL names a passfile with a placeholder password",
			env:  map[string]string{"DB_URL": "host=postgres.example.test user=rdest passfile=" + passfile},
			line: "DB_URL: placeholder password", leak: "change-me-db"},
		{name: "DB_URL URL that pgx cannot parse",
			env:  map[string]string{"DB_URL": "postgres://rdest:Zq-unparsed-secret@postgres.example.test:5432/rdest?sslmode"},
			line: "DB_URL: cannot be parsed", leak: "Zq-unparsed-secret"},
		{name: "DB_URL keyword/value that pgx cannot parse",
			env:  map[string]string{"DB_URL": "host=postgres.example.test password='Zq-unparsed-secret"},
			line: "DB_URL: cannot be parsed", leak: "Zq-unparsed-secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setStrictEnv(t)
			setEnv(t, tc.env)
			_, err := Load()
			if err == nil {
				t.Fatal("Load accepted the configuration")
			}
			got := violations(t, err)
			wantVar := tc.wantVar
			if tc.line != "" {
				wantVar, _, _ = strings.Cut(tc.line, ":")
			}
			if len(got) != 1 || !strings.HasPrefix(got[0], wantVar+": ") || tc.line != "" && got[0] != tc.line {
				t.Errorf("violations = %q, want one line naming %s", got, wantVar)
			}
			leaks := []string{tc.leak}
			for _, v := range tc.env {
				leaks = append(leaks, v)
			}
			for _, leak := range leaks {
				if leak != "" && strings.Contains(err.Error(), leak) {
					t.Errorf("the error quotes a value given for %s (%d characters)", wantVar, len(leak))
				}
			}
		})
	}
}

// MEDIAMTX_HOOK_SECRET goes unescaped into the userinfo of MediaMTX's
// authHTTPAddress: only letters and digits, MinSecretLen of them at least.
// A character Go's URL parser refuses there would make every hook call fail
// and MediaMTX log the whole URL, secret included; $ would be interpolated
// by Compose.
func TestStrictHookSecretLettersAndDigitsOnly(t *testing.T) {
	base := strings.Repeat("a1B2", MinSecretLen/4)
	for _, c := range []string{`"`, "<", ">", `\`, "^", "{", "|", "}", "`", "$", "-", "_", ".", "~", "+", "!", "'", "ä", ":", "@", "/", "?", "#", "%", "[", "]", " "} {
		setStrictEnv(t)
		setEnv(t, map[string]string{"MEDIAMTX_HOOK_SECRET": base + c})
		_, err := Load()
		if err == nil {
			t.Errorf("MEDIAMTX_HOOK_SECRET with %q accepted", c)
			continue
		}
		if got := violations(t, err); len(got) != 1 || got[0] != "MEDIAMTX_HOOK_SECRET: letters and digits only" {
			t.Errorf("MEDIAMTX_HOOK_SECRET with %q: violations = %q", c, got)
		}
	}
	setStrictEnv(t)
	setEnv(t, map[string]string{"MEDIAMTX_HOOK_SECRET": base})
	if _, err := Load(); err != nil {
		t.Errorf("MEDIAMTX_HOOK_SECRET of %d letters and digits: %v", len(base), err)
	}
}

func TestLoadStrictAccepts(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{"all values valid, ADMIN_TOKEN empty", nil},
		{"ADMIN_TOKEN of exactly MinSecretLen",
			map[string]string{"ADMIN_TOKEN": strings.Repeat("a", MinSecretLen)}},
		{"no Zitadel, ADMIN_TOKEN set",
			map[string]string{"ZITADEL_ISSUER": "", "ZITADEL_CLIENT_ID": "", "ZITADEL_PROJECT_ID": "", "ADMIN_TOKEN": strings.Repeat("a", 40)}},
		{"short DB_URL password",
			map[string]string{"DB_URL": "postgres://rdest:pw@db.example.test:5432/rdest"}},
		{"DB_URL keyword/value form",
			map[string]string{"DB_URL": "host=db.example.test user=rdest password='generated db password' dbname=rdest"}},
		{"DB_URL repeated query password, placeholder first",
			map[string]string{"DB_URL": "postgres://rdest@db.example.test:5432/rdest?password=CHANGE-ME-db&password=generated-db-password"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setStrictEnv(t)
			setEnv(t, tc.env)
			c, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.DevMode {
				t.Error("DevMode = true with DEV_MODE unset")
			}
		})
	}
}

var dbURLsWithoutPassword = []string{
	"postgres://rdest@postgres.example.test:5432/rdest?sslmode=verify-full",
	"postgres://rdest:@postgres.example.test:5432/rdest",
	"host=postgres.example.test user=rdest dbname=rdest",
	"host=postgres.example.test user=rdest password='' dbname=rdest",
}

// Certificate or trust auth needs no password.
func TestDBURLWithoutPasswordIsAccepted(t *testing.T) {
	for _, dbURL := range dbURLsWithoutPassword {
		t.Run(dbURL, func(t *testing.T) {
			setStrictEnv(t)
			t.Setenv("DB_URL", dbURL)
			if _, err := Load(); err != nil {
				t.Fatalf("Load: %v", err)
			}
		})
	}
}

// writePasswordFiles writes, in dir, a passfile and a service file for
// service "rdest" that both hold a placeholder password, and returns the
// passfile's path.
func writePasswordFiles(t *testing.T, dir string) string {
	t.Helper()
	passfile := filepath.Join(dir, "pgpass")
	for path, content := range map[string]string{
		passfile:                              "*:*:*:*:change-me-db\n",
		filepath.Join(dir, "pg_service.conf"): "[rdest]\npassword=change-me-db\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return passfile
}

// When DB_URL has no password pgx falls back to PGPASSWORD, a PGSERVICE
// entry and the passfile (PGPASSFILE, default ~/.pgpass). Those passwords
// are not in DB_URL, so no DB_URL violation is reported.
func TestDBURLPlaceholderIgnoresPgxFallbacks(t *testing.T) {
	dir := t.TempDir()
	passfile := writePasswordFiles(t, dir)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, ".pgpass"), []byte("*:*:*:*:change-me-db\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, fb := range []struct {
		name string
		env  map[string]string
	}{
		{"PGPASSWORD and PGPASSFILE", map[string]string{"PGPASSWORD": "change-me-db", "PGPASSFILE": passfile}},
		{"PGPASSFILE", map[string]string{"PGPASSFILE": passfile}},
		{"default passfile", map[string]string{"HOME": home}},
		{"PGSERVICE", map[string]string{"PGSERVICE": "rdest", "PGSERVICEFILE": filepath.Join(dir, "pg_service.conf")}},
	} {
		for _, dbURL := range dbURLsWithoutPassword {
			t.Run(fb.name+" "+dbURL, func(t *testing.T) {
				setStrictEnv(t)
				setEnv(t, fb.env)
				t.Setenv("DB_URL", dbURL)
				if _, err := Load(); err != nil {
					t.Fatalf("Load: %v", err)
				}
			})
		}
	}
	// The variables are back after the check.
	setStrictEnv(t)
	setEnv(t, map[string]string{"PGPASSWORD": "change-me-db", "PGPASSFILE": passfile})
	if _, err := Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if os.Getenv("PGPASSWORD") != "change-me-db" || os.Getenv("PGPASSFILE") != passfile {
		t.Error("PGPASSWORD or PGPASSFILE was not restored")
	}
	if _, ok := os.LookupEnv("PGSERVICE"); ok {
		t.Error("PGSERVICE is set after the check, though it was unset before")
	}
}

// The example values of .env.example: every rule fires once, one line per
// variable in a fixed order, even where a value is both short and a
// placeholder; DEV_MODE=true accepts the same values.
func TestLoadStrictExampleValues(t *testing.T) {
	example := map[string]string{
		"DB_URL":             "postgres://rdeststream:change-me-db@postgres:5432/rdeststream?sslmode=disable",
		"ADMIN_TOKEN":        "change-me-admin",
		"PLAYBACK_SECRET":    "change-me-playback-secret",
		"ZITADEL_ISSUER":     "https://auth.example.com",
		"ZITADEL_CLIENT_ID":  "",
		"ZITADEL_PROJECT_ID": "",
	}

	t.Run("strict", func(t *testing.T) {
		setStrictEnv(t)
		setEnv(t, example)
		_, err := Load()
		if err == nil {
			t.Fatal("Load accepted the example values")
		}
		got := violations(t, err)
		want := []string{"DB_URL", "ADMIN_TOKEN", "ZITADEL_CLIENT_ID", "ZITADEL_PROJECT_ID", "PLAYBACK_SECRET"}
		if len(got) != len(want) {
			t.Fatalf("violations = %q, want one per %v", got, want)
		}
		for i, name := range want {
			if !strings.HasPrefix(got[i], name+": ") {
				t.Errorf("violation %d = %q, want %s", i, got[i], name)
			}
		}
		if strings.Contains(strings.ToLower(err.Error()), "change-me") {
			t.Errorf("error %q quotes a value", err)
		}
	})

	t.Run("DEV_MODE=true", func(t *testing.T) {
		setStrictEnv(t)
		setEnv(t, example)
		t.Setenv("DEV_MODE", "true")
		c, err := Load()
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if !c.DevMode {
			t.Error("DevMode = false with DEV_MODE=true")
		}
	})
}
