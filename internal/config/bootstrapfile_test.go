package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMissingBootstrapFileIsNotAnError(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{
		filepath.Join(dir, "rdeststream.json"),
		filepath.Join(dir, "absent-dir", "rdeststream.json"),
	} {
		r, ok, err := ReadBootstrapFile(path)
		if err != nil || ok || r != (BootstrapResult{}) {
			t.Errorf("ReadBootstrapFile(%s) = %+v, %v, %v; want zero, false, nil", path, r, ok, err)
		}
	}

	// External Zitadel: everything comes from the environment.
	setStrictEnv(t)
	t.Setenv("BOOTSTRAP_FILE", filepath.Join(dir, "rdeststream.json"))
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.ZitadelIssuer != "https://auth.example.test" || c.ZitadelClientID != "web-client" || c.ZitadelProjectID != "project-1" {
		t.Errorf("Zitadel = %q, %q, %q; want the environment's", c.ZitadelIssuer, c.ZitadelClientID, c.ZitadelProjectID)
	}
}

// The file fills what the environment leaves empty; strict mode and the
// "no authentication configured" check see the merged values.
func TestEnvOverridesBootstrapFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rdeststream.json")
	writeFile(t, path, bundledBootstrapFile)

	setStrictEnv(t)
	setEnv(t, map[string]string{
		"BOOTSTRAP_FILE":        path,
		"ADMIN_TOKEN":           "",
		"ZITADEL_ISSUER":        "",
		"ZITADEL_CLIENT_ID":     "env-web",
		"ZITADEL_APP_CLIENT_ID": "",
		"ZITADEL_PROJECT_ID":    "",
		"ZITADEL_PAT":           "",
	})
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, f := range []struct{ name, got, want string }{
		{"ZitadelIssuer", c.ZitadelIssuer, "https://auth.example.test"},
		{"ZitadelClientID", c.ZitadelClientID, "env-web"},
		{"ZitadelAppClientID", c.ZitadelAppClientID, "file-app"},
		{"ZitadelProjectID", c.ZitadelProjectID, "file-project"},
		{"ZitadelPAT", c.ZitadelPAT, "file-pat"},
	} {
		if f.got != f.want {
			t.Errorf("%s = %q, want %q", f.name, f.got, f.want)
		}
	}
}

const bundledBootstrapFile = `{"issuer":"https://auth.example.test","client_id":"file-web","app_client_id":"file-app","project_id":"file-project","sync_pat":"file-pat"}`

// A file written before sync_pat_id existed still reads, without the ID.
func TestFileWithoutSyncPATIDIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rdeststream.json")
	writeFile(t, path, bundledBootstrapFile)
	r, ok, err := ReadBootstrapFile(path)
	if err != nil || !ok || r.SyncPAT != "file-pat" || r.ProjectID != "file-project" || r.SyncPATID != "" {
		t.Fatalf("ReadBootstrapFile: ok %v, err %v, sync PAT read %v, project %q, PAT ID %q; want the fields and no ID",
			ok, err, r.SyncPAT == "file-pat", r.ProjectID, r.SyncPATID)
	}
}

// After a move to another Zitadel, a leftover file must not fill anything,
// least of all the old sync PAT.
func TestBootstrapFileIsIgnoredWhenEnvIssuerDiffers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rdeststream.json")
	writeFile(t, path, bundledBootstrapFile)

	setStrictEnv(t)
	setEnv(t, map[string]string{
		"BOOTSTRAP_FILE":        path,
		"ZITADEL_ISSUER":        "https://external.example.test",
		"ZITADEL_CLIENT_ID":     "env-web",
		"ZITADEL_APP_CLIENT_ID": "",
		"ZITADEL_PROJECT_ID":    "env-project",
		"ZITADEL_PAT":           "",
	})
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.ZitadelPAT != "" {
		t.Error("ZitadelPAT was filled from a bootstrap file of another issuer")
	}
	if c.ZitadelAppClientID != "" {
		t.Errorf("ZitadelAppClientID = %q, want empty", c.ZitadelAppClientID)
	}
	if c.ZitadelIssuer != "https://external.example.test" || c.ZitadelClientID != "env-web" || c.ZitadelProjectID != "env-project" {
		t.Errorf("Zitadel = %q, %q, %q; want the environment's", c.ZitadelIssuer, c.ZitadelClientID, c.ZitadelProjectID)
	}
}

func TestBootstrapFileUsedWhenEnvIssuerMatches(t *testing.T) {
	for _, tc := range []struct{ envIssuer, fileIssuer string }{
		{"https://auth.example.test", "https://auth.example.test"},
		{"https://auth.example.test/", "https://auth.example.test"},
		{"https://auth.example.test", "https://auth.example.test/"},
	} {
		t.Run(tc.envIssuer+" vs "+tc.fileIssuer, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rdeststream.json")
			writeFile(t, path, strings.Replace(bundledBootstrapFile, `"https://auth.example.test"`, `"`+tc.fileIssuer+`"`, 1))

			setStrictEnv(t)
			setEnv(t, map[string]string{
				"BOOTSTRAP_FILE":        path,
				"ZITADEL_ISSUER":        tc.envIssuer,
				"ZITADEL_CLIENT_ID":     "",
				"ZITADEL_APP_CLIENT_ID": "",
				"ZITADEL_PROJECT_ID":    "",
				"ZITADEL_PAT":           "",
			})
			c, err := Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			for _, f := range []struct{ name, got, want string }{
				{"ZitadelIssuer", c.ZitadelIssuer, tc.envIssuer},
				{"ZitadelClientID", c.ZitadelClientID, "file-web"},
				{"ZitadelAppClientID", c.ZitadelAppClientID, "file-app"},
				{"ZitadelProjectID", c.ZitadelProjectID, "file-project"},
				{"ZitadelPAT", c.ZitadelPAT, "file-pat"},
			} {
				if f.got != f.want {
					t.Errorf("%s = %q, want %q", f.name, f.got, f.want)
				}
			}
		})
	}
}

// BOOTSTRAP_REQUIRED (compose.yaml sets it with AUTH_DOMAIN): without an
// issuer in the environment the server needs the bootstrap file, also when
// ADMIN_TOKEN is set, and points at the bootstrap log.
func TestBootstrapRequiredWithoutFileIsAnError(t *testing.T) {
	dir := t.TempDir()
	malformed := filepath.Join(dir, "malformed.json")
	writeFile(t, malformed, "{")
	for _, tc := range []struct{ name, file, adminToken string }{
		{"missing", filepath.Join(dir, "absent.json"), ""},
		{"missing, ADMIN_TOKEN set", filepath.Join(dir, "absent.json"), strings.Repeat("a", MinSecretLen)},
		{"malformed", malformed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setStrictEnv(t)
			setEnv(t, map[string]string{
				"BOOTSTRAP_REQUIRED": "true",
				"BOOTSTRAP_FILE":     tc.file,
				"ADMIN_TOKEN":        tc.adminToken,
				"ZITADEL_ISSUER":     "",
				"ZITADEL_CLIENT_ID":  "",
				"ZITADEL_PROJECT_ID": "",
			})
			_, err := Load()
			if err == nil {
				t.Fatal("Load succeeded, want an error")
			}
			for _, want := range []string{tc.file, `"docker compose logs bootstrap"`} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not name %s", err, want)
				}
			}
			if strings.Contains(err.Error(), "no authentication configured") {
				t.Errorf("error %q suggests ADMIN_TOKEN", err)
			}
		})
	}
}

func TestBootstrapRequiredWithFileLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rdeststream.json")
	writeFile(t, path, bundledBootstrapFile)
	setStrictEnv(t)
	setEnv(t, map[string]string{
		"BOOTSTRAP_REQUIRED": "true",
		"BOOTSTRAP_FILE":     path,
		"ZITADEL_ISSUER":     "",
		"ZITADEL_CLIENT_ID":  "",
		"ZITADEL_PROJECT_ID": "",
	})
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.ZitadelIssuer != "https://auth.example.test" || c.ZitadelClientID != "file-web" {
		t.Errorf("Zitadel = %q, %q; want the file's", c.ZitadelIssuer, c.ZitadelClientID)
	}
}

// Without BOOTSTRAP_REQUIRED (external Zitadel, ADMIN_TOKEN only) a missing
// file leaves the message about the authentication sources.
func TestBootstrapNotRequiredWithoutFileKeepsMessage(t *testing.T) {
	setStrictEnv(t)
	setEnv(t, map[string]string{
		"BOOTSTRAP_REQUIRED": "",
		"ZITADEL_ISSUER":     "",
		"ZITADEL_CLIENT_ID":  "",
		"ZITADEL_PROJECT_ID": "",
	})
	_, err := Load()
	if err == nil || err.Error() != "no authentication configured: set ZITADEL_ISSUER (recommended) and/or ADMIN_TOKEN" {
		t.Fatalf("Load error = %v, want the no-authentication message", err)
	}
}

func TestStrictChecksIssuerFromBootstrapFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rdeststream.json")
	writeFile(t, path, `{"issuer":"https://auth.example.test"}`)

	setStrictEnv(t)
	setEnv(t, map[string]string{
		"BOOTSTRAP_FILE":     path,
		"ZITADEL_ISSUER":     "",
		"ZITADEL_CLIENT_ID":  "",
		"ZITADEL_PROJECT_ID": "",
	})
	_, err := Load()
	if err == nil {
		t.Fatal("Load accepted an issuer without client and project IDs")
	}
	for _, name := range []string{"ZITADEL_CLIENT_ID", "ZITADEL_PROJECT_ID"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
}

func TestMalformedFileIsAnError(t *testing.T) {
	const secret = "Qsecret-pat-value"
	for _, tc := range []struct{ name, content string }{
		{"syntax", `{"issuer":"https://auth.example.test","sync_pat":` + secret + `}`},
		{"empty", ""},
		{"truncated", `{"sync_pat":"` + secret},
		{"wrong type", `{"issuer":"https://auth.example.test","sync_pat":12345678}`},
		{"not an object", `["` + secret + `"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "rdeststream.json")
			writeFile(t, path, tc.content)
			checkBootstrapFileError(t, path, secret)
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		// Tests run as root, so a directory stands in for a file without
		// read permission.
		path := filepath.Join(t.TempDir(), "rdeststream.json")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		checkBootstrapFileError(t, path, secret)
	})
}

func checkBootstrapFileError(t *testing.T, path, secret string) {
	t.Helper()
	_, ok, err := ReadBootstrapFile(path)
	if err == nil || ok {
		t.Fatalf("ReadBootstrapFile = %v, %v; want an error", ok, err)
	}
	msg := err.Error()
	if !strings.Contains(msg, path) {
		t.Errorf("error %q does not name %s", msg, path)
	}
	for _, leak := range []string{secret, "'Q'", "12345678"} {
		if strings.Contains(msg, leak) {
			t.Errorf("error %q quotes the file's contents (%q)", msg, leak)
		}
	}

	setStrictEnv(t)
	t.Setenv("BOOTSTRAP_FILE", path)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("Load error = %v, want one naming %s", err, path)
	}
}

func TestWriteIsAtomicAndMode0600(t *testing.T) {
	want := BootstrapResult{
		Issuer:      "https://auth.example.test",
		ClientID:    "web",
		AppClientID: "app",
		ProjectID:   "project",
		SyncPAT:     "pat",
		SyncPATID:   "pat-id",
	}

	t.Run("replaces an existing file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "rdeststream.json")
		writeFile(t, path, `{"issuer":"https://old.example.test"}`)
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}

		if err := WriteBootstrapFile(path, want); err != nil {
			t.Fatalf("WriteBootstrapFile: %v", err)
		}

		after, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if os.SameFile(before, after) {
			t.Error("the file was rewritten in place, not replaced by a rename")
		}
		if mode := after.Mode().Perm(); mode != 0o600 {
			t.Errorf("mode = %o, want 600", mode)
		}
		assertOnlyEntry(t, dir, "rdeststream.json")

		got, ok, err := ReadBootstrapFile(path)
		if err != nil || !ok || got != want {
			t.Errorf("ReadBootstrapFile = %+v, %v, %v; want %+v, true, nil", got, ok, err, want)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]string
		if err := json.Unmarshal(data, &keys); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"issuer", "client_id", "app_client_id", "project_id", "sync_pat", "sync_pat_id"} {
			if _, ok := keys[k]; !ok {
				t.Errorf("JSON has no %q key", k)
			}
		}
		if len(keys) != 6 {
			t.Errorf("JSON has %d keys, want 6", len(keys))
		}
	})

	t.Run("failed rename leaves no temporary file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "rdeststream.json")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(path, "keep"), "")
		if err := WriteBootstrapFile(path, want); err == nil {
			t.Fatal("WriteBootstrapFile over a non-empty directory succeeded")
		}
		assertOnlyEntry(t, dir, "rdeststream.json")
	})

	t.Run("missing directory", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "absent-dir", "rdeststream.json")
		if err := WriteBootstrapFile(path, want); err == nil {
			t.Fatal("WriteBootstrapFile into a missing directory succeeded")
		}
	})
}

func assertOnlyEntry(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != name {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("%s holds %q, want only %s", dir, names, name)
	}
}
