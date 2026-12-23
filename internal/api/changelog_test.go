package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/config"
)

func TestSanitizeChangelogOrdersAndDropsUnusableEntries(t *testing.T) {
	in := []changelogEntry{
		{Version: "1.4.1", VersionCode: 27, Notes: map[string][]string{"pl": {"a"}}},
		{Version: "1.4.3", VersionCode: 29, Notes: map[string][]string{"pl": {"c"}, "en": {"c"}}},
		{Version: "dupe", VersionCode: 29, Notes: map[string][]string{"pl": {"ignored"}}},
		{Version: "no-code", VersionCode: 0, Notes: map[string][]string{"pl": {"ignored"}}},
		{Version: "no-notes", VersionCode: 31, Notes: map[string][]string{"pl": {}}},
		{Version: "1.4.2", VersionCode: 28, Notes: map[string][]string{"en": {"b"}}},
	}

	got := sanitizeChangelog(in)

	if len(got) != 3 {
		t.Fatalf("want 3 usable entries, got %d: %+v", len(got), got)
	}
	wantOrder := []int{29, 28, 27}
	for i, code := range wantOrder {
		if got[i].VersionCode != code {
			t.Fatalf("entry %d: want version code %d, got %d", i, code, got[i].VersionCode)
		}
	}
	if got[0].Version != "1.4.3" {
		t.Fatalf("first duplicate must win, got %q", got[0].Version)
	}
	if _, ok := got[0].Notes["pl"]; !ok {
		t.Fatalf("notes lost: %+v", got[0].Notes)
	}
}

func TestSanitizeChangelogCapsTheList(t *testing.T) {
	in := make([]changelogEntry, 0, maxChangelogEntries+10)
	for i := 1; i <= maxChangelogEntries+10; i++ {
		in = append(in, changelogEntry{VersionCode: i, Notes: map[string][]string{"pl": {"x"}}})
	}

	got := sanitizeChangelog(in)

	if len(got) != maxChangelogEntries {
		t.Fatalf("want the list capped at %d, got %d", maxChangelogEntries, len(got))
	}
	// Capping must keep the NEWEST entries: a device three versions behind still
	// needs its three entries, nobody needs the oldest fifty.
	if got[0].VersionCode != maxChangelogEntries+10 {
		t.Fatalf("cap dropped the newest entry, first is %d", got[0].VersionCode)
	}
}

func writeChangelog(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "changelog.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func TestChangelogCacheServesParsedDocumentAndRefreshesOnNewFile(t *testing.T) {
	dir := t.TempDir()
	path := writeChangelog(t, dir, `{"entries":[{"version":"1.4.3","version_code":29,"notes":{"pl":["a"]}}]}`)

	now := time.Unix(1_700_000_000, 0)
	cache := &changelogCache{ttl: time.Minute, now: func() time.Time { return now }}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	doc := cache.load(path, fi)
	if doc == nil || len(doc.Entries) != 1 || doc.Entries[0].VersionCode != 29 {
		t.Fatalf("first load: %+v", doc)
	}

	// A new upload changes size and modtime, so it must be picked up at once,
	// inside the TTL: an operator who publishes a release expects it served now.
	path = writeChangelog(t, dir, `{"entries":[{"version":"1.5.0","version_code":30,"notes":{"pl":["b"]}},{"version":"1.4.3","version_code":29,"notes":{"pl":["a"]}}]}`)
	if err := os.Chtimes(path, now.Add(time.Second), now.Add(time.Second)); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	fi, err = os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	doc = cache.load(path, fi)
	if doc == nil || len(doc.Entries) != 2 || doc.Entries[0].VersionCode != 30 {
		t.Fatalf("after replacement: %+v", doc)
	}
}

func TestChangelogCacheKeepsTheLastGoodDocumentWhenTheFileBreaks(t *testing.T) {
	dir := t.TempDir()
	path := writeChangelog(t, dir, `{"entries":[{"version":"1.4.3","version_code":29,"notes":{"pl":["a"]}}]}`)

	now := time.Unix(1_700_000_000, 0)
	cache := &changelogCache{ttl: time.Minute, now: func() time.Time { return now }}
	fi, _ := os.Stat(path)
	if doc := cache.load(path, fi); doc == nil || len(doc.Entries) != 1 {
		t.Fatalf("seed load failed: %+v", doc)
	}

	// Half-written upload: serving the previous notes beats serving nothing, and
	// beats serving an empty list that reads as "this release changed nothing".
	path = writeChangelog(t, dir, `{"entries":[{"version":"1.5.0",`)
	if err := os.Chtimes(path, now.Add(time.Second), now.Add(time.Second)); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	fi, _ = os.Stat(path)
	doc := cache.load(path, fi)
	if doc == nil || len(doc.Entries) != 1 || doc.Entries[0].VersionCode != 29 {
		t.Fatalf("broken file must not replace good notes: %+v", doc)
	}
}

func TestChangelogPathDefaultsBesideTheAPK(t *testing.T) {
	// The operator uploads a release into one directory, so the notes are looked
	// for in that same directory rather than needing their own setting.
	s := &server{cfg: &config.Config{APKPath: "/apk/rdeststream.apk"}}
	if got, want := s.changelogPath(), filepath.Join("/apk", "changelog.json"); got != want {
		t.Fatalf("want %q beside the APK, got %q", want, got)
	}

	s = &server{cfg: &config.Config{APKPath: "/apk/rdeststream.apk", ChangelogPath: "/elsewhere/notes.json"}}
	if got := s.changelogPath(); got != "/elsewhere/notes.json" {
		t.Fatalf("explicit CHANGELOG_PATH must win, got %q", got)
	}

	// No APK configured means no release directory to look in; the handler turns
	// this into a 404 rather than statting the process working directory.
	s = &server{cfg: &config.Config{}}
	if got := s.changelogPath(); got != "" {
		t.Fatalf("want no path without an APK, got %q", got)
	}
}
