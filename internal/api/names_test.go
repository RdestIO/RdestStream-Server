package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
)

// TestNamesRejectedAbove100Runes: every user-chosen name (stream, view,
// team, recording label, app recording label) is refused above 100 runes
// with 400 invalid_name; exactly 100 multi-byte runes are accepted.
func TestNamesRejectedAbove100Runes(t *testing.T) {
	long := strings.Repeat("ż", 101)
	ok := strings.Repeat("ż", 100)

	fs := leadFixture()
	h, iss := newWriteZitadelTestServerCfg(t, testConfig(), fs, &fakeDir{})
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}
	lead := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})}

	rec := doJSON(t, h, http.MethodPost, "/api/v1/views", map[string]any{"name": "View", "stream_ids": []string{streamA}}, lead)
	if rec.Code != http.StatusCreated {
		t.Fatalf("seed view: %d %q", rec.Code, rec.Body.String())
	}
	var view struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}

	type call struct {
		name, method, url string
		body              func(name string) map[string]any
		hdr               map[string]string
		okCode            int
	}
	calls := []call{
		{"admin stream", http.MethodPost, "/api/v1/admin/streams", func(n string) map[string]any { return map[string]any{"name": n} }, admin, http.StatusCreated},
		{"lead stream", http.MethodPost, "/api/v1/teams/" + teamAID + "/streams", func(n string) map[string]any { return map[string]any{"name": n} }, lead, http.StatusCreated},
		{"view create", http.MethodPost, "/api/v1/views", func(n string) map[string]any { return map[string]any{"name": n, "stream_ids": []string{streamA}} }, lead, http.StatusCreated},
		{"view update", http.MethodPut, "/api/v1/views/" + view.ID, func(n string) map[string]any { return map[string]any{"name": n} }, lead, http.StatusOK},
		{"team create", http.MethodPost, "/api/v1/admin/teams", func(n string) map[string]any { return map[string]any{"name": n} }, admin, http.StatusCreated},
		{"team rename", http.MethodPatch, "/api/v1/admin/teams/" + teamBID, func(n string) map[string]any { return map[string]any{"name": strings.ReplaceAll(n, "ż", "ó")} }, admin, http.StatusOK},
		{"recording label", http.MethodPut, "/api/v1/admin/streams/" + streamA + "/recordings/label", func(n string) map[string]any {
			return map[string]any{"start": "2026-07-23T06:00:00.123456Z", "name": n}
		}, admin, http.StatusNoContent},
	}
	for _, c := range calls {
		rec := doJSON(t, h, c.method, c.url, c.body(long), c.hdr)
		if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_name" {
			t.Errorf("%s, 101 runes: %d %q", c.name, rec.Code, rec.Body.String())
		}
		rec = doJSON(t, h, c.method, c.url, c.body(ok), c.hdr)
		if rec.Code != c.okCode {
			t.Errorf("%s, 100 runes: %d %q", c.name, rec.Code, rec.Body.String())
		}
	}

	e := newAppRecEnv(t)
	url := "/api/v1/admin/streams/" + streamA + "/uploads/" + appRecComplete + "/label"
	if rec := doJSON(t, e.h, http.MethodPut, url, map[string]any{"name": long}, e.admin); rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_name" {
		t.Errorf("upload label, 101 runes: %d %q", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, e.h, http.MethodPut, url, map[string]any{"name": ok}, e.admin); rec.Code != http.StatusNoContent {
		t.Errorf("upload label, 100 runes: %d %q", rec.Code, rec.Body.String())
	}
}
