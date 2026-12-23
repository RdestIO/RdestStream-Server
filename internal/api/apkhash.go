package api

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sync"
	"time"
)

// hashCacheTTL bounds how long a cached digest is served without re-reading
// the file. The (path, size, modtime) key already catches every ordinary
// rebuild, but a replacement that keeps the size and restores the modtime is
// invisible to it, and a wrong sha256 makes every client fail its checksum.
// Re-hashing once a minute costs one read of the APK and lets that heal by
// itself instead of needing a restart.
const hashCacheTTL = 60 * time.Second

// fileHashCache remembers one file's sha256, keyed by the identity of the
// bytes it hashed: path, size and modtime, and trusted for hashCacheTTL. The
// ~38 MB APK is then read at most once a minute instead of on every
// GET /api/v1/app, re-read as soon as the operator drops in a new build, and
// re-read within a minute even when the new build is size- and
// modtime-identical. Safe for concurrent handlers.
type fileHashCache struct {
	mu       sync.Mutex
	path     string
	size     int64
	mod      time.Time
	digest   string
	hashedAt time.Time

	// Test seams, left zero in production: ttl overrides hashCacheTTL and now
	// overrides time.Now. Read under mu, so set them before first use.
	ttl time.Duration
	now func() time.Time
}

// sum returns the lowercase hex sha256 of the file at path; fi is the stat the
// caller already performed. Returns "" when the file cannot be read, leaving
// any good cached entry untouched.
//
// The hash runs with the mutex held on purpose: concurrent callers wait for
// the one in-flight read instead of each streaming the whole APK.
func (c *fileHashCache) sum(path string, fi os.FileInfo) string {
	c.mu.Lock()
	defer c.mu.Unlock()

	ttl := c.ttl
	if ttl <= 0 {
		ttl = hashCacheTTL
	}
	now := time.Now
	if c.now != nil {
		now = c.now
	}

	// Fast path: same bytes by (path, size, modtime) and hashed recently. A
	// clock that jumped backwards gives a negative age and re-hashes.
	if c.digest != "" && c.path == path && c.size == fi.Size() && c.mod.Equal(fi.ModTime()) {
		if age := now().Sub(c.hashedAt); age >= 0 && age < ttl {
			return c.digest
		}
	}

	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}

	c.path, c.size, c.mod = path, fi.Size(), fi.ModTime()
	c.digest = hex.EncodeToString(h.Sum(nil))
	c.hashedAt = now()
	return c.digest
}
