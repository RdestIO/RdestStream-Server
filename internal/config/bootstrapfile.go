package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// BootstrapResult is what the bootstrap service provisioned in Zitadel. It
// writes it to BOOTSTRAP_FILE; the server reads it at startup.
type BootstrapResult struct {
	Issuer      string `json:"issuer"`
	ClientID    string `json:"client_id"`
	AppClientID string `json:"app_client_id"`
	ProjectID   string `json:"project_id"`
	SyncPAT     string `json:"sync_pat"`
	// SyncPATID is SyncPAT's ID in Zitadel; the bootstrap revokes the sync
	// user's other PATs. Files written before it existed lack it.
	SyncPATID string `json:"sync_pat_id,omitempty"`
}

// ReadBootstrapFile reads the file WriteBootstrapFile wrote at path; false
// and no error when it does not exist. Errors name the path but never quote
// the contents, which include the sync PAT.
func ReadBootstrapFile(path string) (BootstrapResult, bool, error) {
	var r BootstrapResult
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return r, false, nil
	}
	if err != nil {
		return r, false, fmt.Errorf("bootstrap file: %w", err) // *fs.PathError names the path
	}
	if err := json.Unmarshal(data, &r); err != nil {
		// encoding/json errors quote input characters and numbers.
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return BootstrapResult{}, false, fmt.Errorf("bootstrap file %s: malformed JSON at byte %d", path, syntax.Offset)
		}
		return BootstrapResult{}, false, fmt.Errorf("bootstrap file %s: not a JSON object of string fields", path)
	}
	return r, true, nil
}

// WriteBootstrapFile replaces the file at path with r atomically: a
// temporary file in the same directory (os.CreateTemp creates it with mode
// 0600) is synced, then renamed over path.
func WriteBootstrapFile(path string, r BootstrapResult) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("write bootstrap file: %w", err)
	}
	tmp := f.Name()
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write bootstrap file: %w", err)
	}
	return nil
}

// mergeBootstrap fills the Zitadel settings the environment left empty. A
// file written for another issuer than ZITADEL_ISSUER is ignored as a whole:
// its IDs and sync PAT belong to that issuer.
func (c *Config) mergeBootstrap(r BootstrapResult) {
	if c.ZitadelIssuer != "" && strings.TrimSuffix(c.ZitadelIssuer, "/") != strings.TrimSuffix(r.Issuer, "/") {
		return
	}
	for _, f := range []struct {
		dst *string
		val string
	}{
		{&c.ZitadelIssuer, r.Issuer},
		{&c.ZitadelClientID, r.ClientID},
		{&c.ZitadelAppClientID, r.AppClientID},
		{&c.ZitadelProjectID, r.ProjectID},
		{&c.ZitadelPAT, r.SyncPAT},
	} {
		if *f.dst == "" {
			*f.dst = f.val
		}
	}
}
