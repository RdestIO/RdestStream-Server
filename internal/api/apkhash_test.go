package api

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func writeFile(t *testing.T, path, content string) os.FileInfo {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return fi
}

func hexSHA(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// rewriteInvisibly replaces the file's bytes with content of the same length
// and restores its modtime, so the (path, size, modtime) cache key cannot tell
// the difference. Returns the fresh stat, which is identical to the old one.
func rewriteInvisibly(t *testing.T, path, content string, mod time.Time) os.FileInfo {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("rewrite %s: %v", path, err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatalf("chtimes %s: %v", path, err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return fi
}

// newTestCache returns a cache on a fake clock plus a func to advance it, so
// the TTL can be crossed without sleeping.
func newTestCache(ttl time.Duration) (*fileHashCache, func(time.Duration)) {
	var mu sync.Mutex
	now := time.Now()
	c := &fileHashCache{ttl: ttl}
	c.now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	return c, func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
}

// The contract: within the TTL the digest is served from the cache, and once
// the TTL lapses it is recomputed — so a size- and modtime-identical
// replacement (invisible to the cache key) heals by itself instead of serving
// a wrong sha256 until the process restarts.
func TestFileHashCacheServesWithinTTLThenRehashes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.apk")
	fi := writeFile(t, path, "first-build-bytes")

	c, advance := newTestCache(10 * time.Second)
	first := c.sum(path, fi)
	if want := hexSHA("first-build-bytes"); first != want {
		t.Fatalf("sum = %q, want %q", first, want)
	}
	if len(first) != 64 {
		t.Fatalf("digest length = %d, want 64 hex chars", len(first))
	}
	if again := c.sum(path, fi); again != first {
		t.Fatalf("second sum = %q, want the cached %q", again, first)
	}

	// Same size, same modtime, different bytes: the cache key cannot see it.
	stale := rewriteInvisibly(t, path, "second-buildbytes", fi.ModTime())
	if got := c.sum(path, stale); got != first {
		t.Fatalf("sum right after an invisible rewrite = %q, want the cached %q", got, first)
	}
	advance(9 * time.Second) // still inside the TTL
	if got := c.sum(path, stale); got != first {
		t.Fatalf("sum inside the TTL = %q, want the cached %q", got, first)
	}

	advance(2 * time.Second) // 11s > 10s TTL
	want := hexSHA("second-buildbytes")
	if got := c.sum(path, stale); got != want {
		t.Fatalf("sum after the TTL lapsed = %q, want the recomputed %q", got, want)
	}

	// The re-hash refreshed the entry: it is cached again for a new TTL.
	newer := rewriteInvisibly(t, path, "third-buildzbytes", fi.ModTime())
	advance(time.Second)
	if got := c.sum(path, newer); got != want {
		t.Fatalf("sum inside the refreshed TTL = %q, want the cached %q", got, want)
	}
	advance(10 * time.Second)
	if got, want := c.sum(path, newer), hexSHA("third-buildzbytes"); got != want {
		t.Fatalf("sum after the second TTL lapsed = %q, want %q", got, want)
	}
}

// A size or modtime change is the fast path: recomputed at once, without
// waiting for the TTL. Uses the default TTL and the real clock, so it also
// covers the production zero-value cache.
func TestFileHashCacheRecomputes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.apk")
	fi := writeFile(t, path, "first-build-bytes")

	var c fileHashCache
	first := c.sum(path, fi)
	if want := hexSHA("first-build-bytes"); first != want {
		t.Fatalf("sum = %q, want %q", first, want)
	}
	if again := c.sum(path, fi); again != first {
		t.Fatalf("second sum = %q, want the cached %q", again, first)
	}

	// A newer modtime at the same size (an operator dropping in a rebuild).
	later := fi.ModTime().Add(2 * time.Second)
	fi2 := rewriteInvisibly(t, path, "third-buildzbytes", later)
	got := c.sum(path, fi2)
	if want := hexSHA("third-buildzbytes"); got != want {
		t.Fatalf("sum after a modtime change = %q, want %q", got, want)
	}
	if got == first {
		t.Fatal("digest did not change after the file changed")
	}

	// A different size at the same modtime.
	fi3 := rewriteInvisibly(t, path, "a much longer fourth build of the app", later)
	if got, want := c.sum(path, fi3), hexSHA("a much longer fourth build of the app"); got != want {
		t.Fatalf("sum after a size change = %q, want %q", got, want)
	}

	// A different path with different bytes, same cache.
	other := filepath.Join(dir, "other.apk")
	ofi := writeFile(t, other, "other-apk")
	if got, want := c.sum(other, ofi), hexSHA("other-apk"); got != want {
		t.Fatalf("sum of another path = %q, want %q", got, want)
	}
}

// A read that fails returns "" — never another file's digest — and leaves the
// good entry in place.
func TestFileHashCacheFailedReadKeepsGoodEntry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.apk")
	fi := writeFile(t, path, "good-build-bytes")

	c, advance := newTestCache(10 * time.Second)
	good := c.sum(path, fi)
	if want := hexSHA("good-build-bytes"); good != want {
		t.Fatalf("sum = %q, want %q", good, want)
	}

	if got := c.sum(filepath.Join(dir, "missing.apk"), fi); got != "" {
		t.Fatalf("sum of a missing file = %q, want \"\"", got)
	}

	// Same bytes, so an invisible rewrite proves the answer came from the
	// cache: the failed read did not clear path/size/modtime/digest.
	stale := rewriteInvisibly(t, path, "othr-build-bytes", fi.ModTime())
	advance(time.Second)
	if got := c.sum(path, stale); got != good {
		t.Fatalf("sum after a failed read = %q, want the cached %q", got, good)
	}

	// And a failed read after the TTL lapsed still does not resurrect it.
	advance(10 * time.Second)
	if got := c.sum(filepath.Join(dir, "missing.apk"), fi); got != "" {
		t.Fatalf("sum of a missing file after the TTL = %q, want \"\"", got)
	}
}

func TestFileHashCacheConcurrent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.apk")
	fi := writeFile(t, path, "concurrent-build-bytes")

	c, advance := newTestCache(10 * time.Millisecond)
	want := hexSHA("concurrent-build-bytes")

	var wg sync.WaitGroup
	got := make([]string, 32)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Half the callers also cross the TTL, mixing cache hits with
			// re-hashes under the same lock.
			if i%2 == 0 {
				advance(20 * time.Millisecond)
			}
			got[i] = c.sum(path, fi)
		}(i)
	}
	wg.Wait()
	for i, g := range got {
		if g != want {
			t.Fatalf("goroutine %d got %q, want %q", i, g, want)
		}
	}
}
