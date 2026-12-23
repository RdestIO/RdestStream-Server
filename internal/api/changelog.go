package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// changelogCacheTTL mirrors hashCacheTTL: the (path, size, modtime) key catches
// every ordinary upload, and the TTL lets a same-size, same-modtime replacement
// heal by itself instead of needing a restart.
const changelogCacheTTL = 60 * time.Second

// maxChangelogEntries bounds what a device is made to download to answer "what
// changed since my version". The generator caps the file too; this is the
// server refusing to serve an unbounded list whatever lands in the directory.
const maxChangelogEntries = 50

// changelogEntry is one released version as the app reads it. notes is keyed by
// a lowercase language code ("pl", "en") - the app picks, falls back, and never
// assumes a key exists.
type changelogEntry struct {
	Version     string              `json:"version"`
	VersionCode int                 `json:"version_code"`
	Date        string              `json:"date,omitempty"`
	Notes       map[string][]string `json:"notes"`
}

type changelogDocument struct {
	Entries []changelogEntry `json:"entries"`
}

// changelogCache remembers the parsed changelog, keyed by the identity of the
// bytes it parsed. Parsing is cheap, but this also keeps a malformed file from
// being re-read on every request, and it is the same shape as fileHashCache so
// there is one cache idiom in this package rather than two.
type changelogCache struct {
	mu     sync.Mutex
	path   string
	size   int64
	mod    time.Time
	doc    *changelogDocument
	readAt time.Time

	// Test seams, left zero in production.
	ttl time.Duration
	now func() time.Time
}

// load returns the parsed changelog for the file at path; fi is the stat the
// caller already performed. Returns nil when the file cannot be read or does
// not parse, leaving any good cached entry untouched - a broken upload must not
// turn into an empty changelog that looks authoritative.
func (c *changelogCache) load(path string, fi os.FileInfo) *changelogDocument {
	c.mu.Lock()
	defer c.mu.Unlock()

	ttl := c.ttl
	if ttl <= 0 {
		ttl = changelogCacheTTL
	}
	now := time.Now
	if c.now != nil {
		now = c.now
	}

	age := now().Sub(c.readAt)
	if c.doc != nil && c.path == path && c.size == fi.Size() && c.mod.Equal(fi.ModTime()) && age >= 0 && age < ttl {
		return c.doc
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return c.doc
	}
	var doc changelogDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return c.doc
	}

	doc.Entries = sanitizeChangelog(doc.Entries)
	c.path, c.size, c.mod = path, fi.Size(), fi.ModTime()
	c.doc, c.readAt = &doc, now()
	return c.doc
}

// sanitizeChangelog drops entries the app could not use, collapses duplicate
// version codes (first wins) and orders newest first, so the client's only job
// is "keep what is above my version code".
func sanitizeChangelog(entries []changelogEntry) []changelogEntry {
	seen := make(map[int]bool, len(entries))
	kept := make([]changelogEntry, 0, len(entries))
	for _, e := range entries {
		if e.VersionCode <= 0 || seen[e.VersionCode] {
			continue
		}
		notes := make(map[string][]string, len(e.Notes))
		for lang, lines := range e.Notes {
			if len(lines) > 0 {
				notes[lang] = lines
			}
		}
		if len(notes) == 0 {
			continue
		}
		seen[e.VersionCode] = true
		e.Notes = notes
		kept = append(kept, e)
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].VersionCode > kept[j].VersionCode })
	if len(kept) > maxChangelogEntries {
		kept = kept[:maxChangelogEntries]
	}
	return kept
}

// changelogPath is where the release notes live: CHANGELOG_PATH when set,
// otherwise changelog.json beside the APK, because that whole directory is what
// an operator uploads a release into.
func (s *server) changelogPath() string {
	if s.cfg.ChangelogPath != "" {
		return s.cfg.ChangelogPath
	}
	if s.cfg.APKPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.cfg.APKPath), "changelog.json")
}

// handleAppChangelog serves the published release notes. Public for the same
// reason as GET /api/v1/app: the installed app reads it before deciding whether
// to update, and it may be unpaired at the time.
//
// A missing or unreadable file is a 404, not an empty list: "no notes were
// published" and "this server has none" are the same thing to the client, and
// an empty 200 would invite it to render an empty dialog as if that were the
// answer.
func (s *server) handleAppChangelog(w http.ResponseWriter, _ *http.Request) {
	path := s.changelogPath()
	if path == "" {
		writeError(w, http.StatusNotFound, "changelog_unavailable", "no changelog is configured")
		return
	}
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		writeError(w, http.StatusNotFound, "changelog_unavailable", "no changelog is available")
		return
	}
	doc := s.changelog.load(path, fi)
	if doc == nil || len(doc.Entries) == 0 {
		writeError(w, http.StatusNotFound, "changelog_unavailable", "no changelog is available")
		return
	}
	writeJSON(w, http.StatusOK, doc)
}
