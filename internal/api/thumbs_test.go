package api

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
)

func TestScrubURL(t *testing.T) {
	const raw = "rtsps://viewer:S3cr3t@h:8322/p"
	got := scrubURL("Error opening input file "+raw+".", raw)
	if want := "Error opening input file rtsps://viewer:xxxxx@h:8322/p."; got != want {
		t.Errorf("URL: got %q, want %q", got, want)
	}
	if got := scrubURL("tcp://h:8322 S3cr3t refused", raw); got != "tcp://h:8322 xxxxx refused" {
		t.Errorf("bare password: got %q", got)
	}

	// A password with characters that URLs escape, quoted escaped.
	escaped := (&url.URL{Scheme: "rtsps", User: url.UserPassword("viewer", "p@ss/w rd"), Host: "h:8322", Path: "/p"}).String()
	for _, msg := range []string{"input " + escaped, "x p@ss/w rd y", "x " + url.PathEscape("p@ss/w rd") + " y"} {
		if got := scrubURL(msg, escaped); strings.Contains(got, "p@ss") || strings.Contains(got, "w rd") || strings.Contains(got, "w%20rd") {
			t.Errorf("scrubURL(%q) = %q, still carries the password", msg, got)
		}
	}

	if got := scrubURL("connection refused", "rtsps://h:8322/p"); got != "connection refused" {
		t.Errorf("URL without password: got %q", got)
	}
}

// ffmpeg prints the input URL, the playback token included, when it cannot
// open it; the error that reaches the server log must not carry the password.
func TestCaptureFrameErrorHasNoPassword(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	_, err := captureFrame("rtsp://viewer:S3cr3t@127.0.0.1:1/p")
	if err == nil {
		t.Fatal("captureFrame from a refused port succeeded")
	}
	if strings.Contains(err.Error(), "S3cr3t") {
		t.Fatalf("error carries the password: %v", err)
	}
}

// The internal reader is a playback token minted for the one path, never a
// static credential.
func TestInternalRTSPURLCarriesPathToken(t *testing.T) {
	s := &server{cfg: testConfig()}
	s.cfg.MediaMTXRTSPURL = "rtsps://rtc.example.com:8322"
	raw := s.internalRTSPURL("s-a1b2c3")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "rtsps" || u.Host != "rtc.example.com:8322" || u.Path != "/s-a1b2c3" {
		t.Fatalf("URL = %s", u.Redacted())
	}
	pass, _ := u.User.Password()
	if u.User.Username() != auth.PlaybackUser {
		t.Fatalf("user = %q, want %q", u.User.Username(), auth.PlaybackUser)
	}
	now := time.Now()
	if !auth.VerifyPlaybackToken(s.cfg.PlaybackSecret, "s-a1b2c3", auth.PlaybackScopeLive, pass, now) {
		t.Fatal("token does not verify for its path")
	}
	if auth.VerifyPlaybackToken(s.cfg.PlaybackSecret, "s-d4e5f6", auth.PlaybackScopeLive, pass, now) {
		t.Fatal("token verifies for another path")
	}
	if auth.VerifyPlaybackToken(s.cfg.PlaybackSecret, "s-a1b2c3", auth.PlaybackScopeLive, pass, now.Add(2*time.Minute)) {
		t.Fatal("token still valid after two minutes")
	}
}

// ffmpeg and ffprobe decode media a publisher controls; neither gets the
// server's environment.
func TestMediaToolsEnvIsMinimal(t *testing.T) {
	dir := t.TempDir()
	envOut := filepath.Join(dir, "env")
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		script := "#!/bin/sh\nexport -p > " + envOut + "." + tool + "\nexit 1\n"
		if err := os.WriteFile(filepath.Join(dir, tool), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("DB_URL", "postgres://canary-db-url")
	t.Setenv("PLAYBACK_SECRET", "canary-playback-secret")
	t.Setenv("SSL_CERT_FILE", "/local-ca/ca-bundle.crt")

	_, _ = captureFrame("rtsp://127.0.0.1:1/p")
	_, _ = probeVideo("rtsp://127.0.0.1:1/p")
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		env, err := os.ReadFile(envOut + "." + tool)
		if err != nil {
			t.Fatalf("%s stub did not run: %v", tool, err)
		}
		if strings.Contains(string(env), "canary") {
			t.Fatalf("%s environment carries server variables:\n%s", tool, env)
		}
		if !strings.Contains(string(env), "SSL_CERT_FILE") {
			t.Fatalf("%s environment lacks SSL_CERT_FILE (rtsps:// with a local CA):\n%s", tool, env)
		}
	}
}

// At most cap captures run at once across streams; a request that finds
// every slot busy past the wait gets the last frame of its stream, or
// errThumbBusy without one, and never starts a capture of its own. The busy
// answer is kept for failTTL: a repeat answers at once.
func TestThumbConcurrencyCap(t *testing.T) {
	const capN = 3
	var inFlight, peak, calls atomic.Int32
	release := make(chan struct{})
	c := newThumbCache(capN)
	c.slotWait = 200 * time.Millisecond
	c.capture = func(string) ([]byte, error) {
		calls.Add(1)
		n := inFlight.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		<-release
		inFlight.Add(-1)
		return []byte("jpeg"), nil
	}
	ctx := context.Background()
	src := func(p string) func() string { return func() string { return "rtsp://mediamtx:8554/" + p } }

	// A stream with an older frame in the cache.
	c.entries["s-old"] = &thumbEntry{data: []byte("old"), at: time.Now().Add(-30 * time.Second)}

	var wg sync.WaitGroup
	for j := range capN {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = c.get(ctx, fmt.Sprintf("s-%d", j), src(fmt.Sprintf("s-%d", j))) }()
	}
	waitUntil(t, "every slot busy", func() bool { return inFlight.Load() == capN })

	if _, err := c.get(ctx, "s-new", src("s-new")); !errors.Is(err, errThumbBusy) {
		t.Fatalf("get with every slot busy and no frame: err = %v, want errThumbBusy", err)
	}
	start := time.Now()
	if _, err := c.get(ctx, "s-new", src("s-new")); !errors.Is(err, errThumbBusy) || time.Since(start) > c.slotWait/2 {
		t.Fatalf("repeat within failTTL: err = %v after %v, want errThumbBusy at once", err, time.Since(start))
	}
	if data, err := c.get(ctx, "s-old", src("s-old")); err != nil || string(data) != "old" {
		t.Fatalf("get with every slot busy and an older frame = %q, %v; want the older frame", data, err)
	}
	close(release)
	wg.Wait()
	if p := peak.Load(); p != capN {
		t.Fatalf("peak concurrent captures = %d, want %d", p, capN)
	}
	if n := calls.Load(); n != capN {
		t.Fatalf("captures = %d, want %d (busy requests start none)", n, capN)
	}
	c.mu.Lock()
	c.entries["s-new"].failAt = time.Time{} // failTTL over
	c.mu.Unlock()
	if data, err := c.get(ctx, "s-new", src("s-new")); err != nil || string(data) != "jpeg" {
		t.Fatalf("get once a slot is free = %q, %v", data, err)
	}
}

// Concurrent requests for one path share one capture; a failed capture is
// kept for failTTL and reported once, not repeated per request.
func TestThumbSingleflightAndFailureCache(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	c := newThumbCache(4)
	var reported atomic.Int32
	c.onFailure = func(string, error) { reported.Add(1) }
	c.capture = func(string) ([]byte, error) {
		calls.Add(1)
		<-release
		return nil, errors.New("no frame")
	}
	ctx := context.Background()
	src := func() string { return "rtsp://mediamtx:8554/s-1" }
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := c.get(ctx, "s-1", src); errs <- err }()
	}
	waitUntil(t, "one capture running", func() bool { return calls.Load() == 1 })
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err == nil || err.Error() != "no frame" {
			t.Fatalf("shared result: err = %v, want the capture's error", err)
		}
	}
	if _, err := c.get(ctx, "s-1", src); err == nil || err.Error() != "no frame" {
		t.Fatalf("repeat within failTTL: err = %v, want the cached error", err)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("captures = %d, want 1", n)
	}
	if n := reported.Load(); n != 1 {
		t.Fatalf("failures reported = %d, want 1", n)
	}
}

// Under saturated slots, a burst of requests for many paths whose clients
// disconnect leaves no goroutine behind: waits end with the request
// context, waiters beyond the bound answer at once, and the captures
// waiting for a slot (one per path) end after slotWait.
func TestThumbBurstLeavesNoGoroutines(t *testing.T) {
	const capN, paths, perPath = 2, 40, 6
	c := newThumbCache(capN)
	c.slotWait = 300 * time.Millisecond
	c.maxWaiting = 50
	var calls atomic.Int32
	c.capture = func(string) ([]byte, error) { calls.Add(1); return []byte("jpeg"), nil }
	for range capN {
		c.slots <- struct{}{} // every slot held by captures that do not end
	}
	before := runtime.NumGoroutine()

	var wg sync.WaitGroup
	var canceled, busy, slow atomic.Int32
	for i := range paths * perPath {
		path := fmt.Sprintf("s-%d", i%paths)
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, err := c.get(ctx, path, func() string { return "rtsp://mediamtx:8554/" + path })
			if time.Since(start) > 200*time.Millisecond {
				slow.Add(1)
			}
			switch {
			case errors.Is(err, context.DeadlineExceeded):
				canceled.Add(1)
			case errors.Is(err, errThumbBusy):
				busy.Add(1)
			default:
				t.Errorf("get: %v, want the context's error or errThumbBusy", err)
			}
		}()
	}
	wg.Wait()
	if n := slow.Load(); n != 0 {
		t.Fatalf("%d requests outlived their client by more than 170 ms", n)
	}
	if n := canceled.Load(); n > int32(c.maxWaiting) {
		t.Fatalf("%d requests waited, want at most maxWaiting %d", n, c.maxWaiting)
	}
	if busy.Load() == 0 {
		t.Fatal("no request beyond the waiting bound was answered at once")
	}
	waitUntil(t, "goroutines back to the level before the burst", func() bool { return runtime.NumGoroutine() <= before+2 })
	if n := calls.Load(); n != 0 {
		t.Fatalf("captures = %d, want 0 (no slot ever freed)", n)
	}
	// The busy answers are kept: a saturated server answers at once.
	start := time.Now()
	if _, err := c.get(context.Background(), "s-0", func() string { return "" }); !errors.Is(err, errThumbBusy) || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("after the burst: %v after %v, want errThumbBusy at once", err, time.Since(start))
	}
}

// The cache drops the entry, frame included, of a path nobody asked for
// within thumbIdleMax; an entry whose capture runs stays, as does one asked
// for since.
func TestThumbCacheSweepDropsIdlePaths(t *testing.T) {
	c := newThumbCache(2)
	release := make(chan struct{})
	started := make(chan struct{})
	c.capture = func(src string) ([]byte, error) {
		if src == "busy" {
			close(started)
			<-release
		}
		return []byte("jpeg " + src), nil
	}
	ctx := context.Background()
	for _, p := range []string{"idle", "used"} {
		if _, err := c.get(ctx, p, func() string { return p }); err != nil {
			t.Fatalf("get %s: %v", p, err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := c.get(ctx, "busy", func() string { return "busy" })
		done <- err
	}()
	<-started
	later := time.Now().Add(thumbIdleMax + time.Second)
	c.mu.Lock()
	c.entries["used"].used = later
	c.mu.Unlock()

	c.sweep(later)

	c.mu.Lock()
	_, idle := c.entries["idle"]
	_, used := c.entries["used"]
	_, busy := c.entries["busy"]
	n := len(c.entries)
	c.mu.Unlock()
	if idle || !used || !busy || n != 2 {
		t.Fatalf("after the sweep: idle %v, used %v, busy %v, %d entries; want only used and busy", idle, used, busy, n)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("the capture that ran during the sweep: %v", err)
	}
}
