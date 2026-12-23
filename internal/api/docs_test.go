package api

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
)

func TestDocsIntegrationHTML(t *testing.T) {
	h := newTestServer(&fakeStore{})
	rec := doJSON(t, h, http.MethodGet, "/docs/integration", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=300" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	body := rec.Body.String()
	for _, want := range []string{"<h1", "Integrating with RdestStream", "rdeststream://pair?server=", "<title>Integrating with RdestStream</title>", `<html lang="en">`} {
		if !strings.Contains(body, want) {
			t.Fatalf("body missing %q", want)
		}
	}
	if !strings.Contains(strings.ToLower(body), "<!doctype html>") {
		t.Fatalf("body missing <!doctype html>")
	}
	if strings.Contains(strings.ToLower(body), "<script") {
		t.Fatalf("body must not contain <script")
	}
}

func TestDocsIntegrationMarkdown(t *testing.T) {
	h := newTestServer(&fakeStore{})
	rec := doJSON(t, h, http.MethodGet, "/docs/integration.md", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
		t.Fatalf("Content-Type = %q, want text/markdown", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=300" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if !strings.HasPrefix(rec.Body.String(), "# Integrating with RdestStream") {
		t.Fatalf("body does not start with the H1: %q", rec.Body.String()[:min(60, rec.Body.Len())])
	}
}

func TestDocsIntegrationPostNotAllowed(t *testing.T) {
	h := newTestServer(&fakeStore{})
	rec := doJSON(t, h, http.MethodPost, "/docs/integration", nil, nil)
	if rec.Code == http.StatusOK {
		t.Fatalf("POST /docs/integration = 200, want 404/405")
	}
}

func TestGitHubIDs(t *testing.T) {
	ids := newGitHubIDs()
	cases := []struct{ in, want string }{
		{"Compatibility and versioning", "compatibility-and-versioning"},
		{"Handling 401 invalid_token", "handling-401-invalid_token"},
		{"Step 3: pairing — POST /api/v1/devices/pair", "step-3-pairing--post-apiv1devicespair"},
		{"Compatibility and versioning", "compatibility-and-versioning-1"},
		{"Compatibility and versioning", "compatibility-and-versioning-2"},
		{"Façade für Übergänge", "façade-für-übergänge"},
		{"!!!", "heading"},
	}
	for _, c := range cases {
		if got := string(ids.Generate([]byte(c.in), ast.KindHeading)); got != c.want {
			t.Errorf("Generate(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	ids.Put([]byte("custom"))
	if got := string(ids.Generate([]byte("Custom"), ast.KindHeading)); got != "custom-1" {
		t.Errorf("Generate after Put = %q, want custom-1", got)
	}
}

func TestDocsIntegrationInternalLinksResolve(t *testing.T) {
	h := newTestServer(&fakeStore{})
	rec := doJSON(t, h, http.MethodGet, "/docs/integration", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()

	// goldmark percent-encodes non-ASCII in link hrefs (browsers decode the
	// fragment before matching an id), so compare decoded values.
	decode := func(s string) string {
		s = html.UnescapeString(s)
		if d, err := url.PathUnescape(s); err == nil {
			return d
		}
		return s
	}
	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(`id="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		ids[decode(m[1])] = true
	}
	hrefs := regexp.MustCompile(`href="#([^"]+)"`).FindAllStringSubmatch(body, -1)
	if len(hrefs) == 0 {
		t.Fatalf("no internal links found in rendered doc")
	}
	var missing []string
	for _, m := range hrefs {
		target := decode(m[1])
		t.Logf("href #%s", target)
		if !ids[target] {
			missing = append(missing, target)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("internal links without a matching id: %v", missing)
	}
}
