package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

var recMediaStart = time.Date(2026, 12, 5, 8, 0, 0, 123456000, time.UTC)

// recMediaEnv is a server with a recordings dir of one synthetic segment of
// stream A (path s-aaa111) and a counting fake MediaMTX playback/API server.
type recMediaEnv struct {
	h       http.Handler
	srv     *server
	dir     string // stream directory
	file    string // segment file
	token   string
	url     string
	proxied atomic.Int64
	deletes atomic.Int64
	lists   atomic.Int64
}

func newRecMediaEnv(t *testing.T, withSegment bool) *recMediaEnv {
	t.Helper()
	e := &recMediaEnv{}
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/get":
			e.proxied.Add(1)
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("from-mediamtx"))
		case r.URL.Path == "/list":
			e.lists.Add(1)
			out := "[]"
			if _, err := os.Stat(e.file); e.file != "" && err == nil {
				out = `[{"start":"` + recMediaStart.Format(time.RFC3339Nano) + `","duration":3}]`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(out))
		case r.Method == http.MethodDelete:
			e.deletes.Add(1)
			// As MediaMTX: remove the file named after start.
			if ts, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("start")); err == nil {
				_ = os.Remove(filepath.Join(e.dir, recmuxtest.FileName(ts)))
			}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mtx.Close)

	cfg := testConfig()
	cfg.MediaMTXPlaybackURL = mtx.URL
	cfg.MediaMTXAPIURL = mtx.URL
	root := t.TempDir()
	cfg.RecordingsDir = root
	e.dir = filepath.Join(root, "s-aaa111")
	if withSegment {
		e.file = recmuxtest.WriteSegment(t, e.dir, recmuxtest.Segment{Start: recMediaStart, Parts: 3, Audio: true})
		// Closed long ago: not a recording in progress.
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(e.file, old, old); err != nil {
			t.Fatal(err)
		}
	}
	e.srv, e.h = newServer(cfg, teamsFixture(), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.token = auth.SignPlaybackToken("test-playback-secret", "s-aaa111", auth.PlaybackScopeAll, time.Now().Add(time.Hour))
	e.url = "/api/v1/streams/" + streamA + "/recordings/media?start=" +
		recMediaStart.Format(time.RFC3339Nano) + "&duration=3&token=" + e.token
	return e
}

func (e *recMediaEnv) get(t *testing.T, rng string) *httptest.ResponseRecorder {
	t.Helper()
	var hdr map[string]string
	if rng != "" {
		hdr = map[string]string{"Range": rng}
	}
	return doJSON(t, e.h, http.MethodGet, e.url, nil, hdr)
}

func TestRecordingMediaServesRange(t *testing.T) {
	e := newRecMediaEnv(t, true)
	full := e.get(t, "")
	if full.Code != http.StatusOK || full.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("full: status=%d ct=%q", full.Code, full.Header().Get("Content-Type"))
	}
	size := full.Body.Len()
	if cl := full.Header().Get("Content-Length"); cl != strconv.Itoa(size) || size < 300 {
		t.Fatalf("full Content-Length=%q body=%d", cl, size)
	}
	rec := e.get(t, "bytes=100-199")
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("range: status=%d", rec.Code)
	}
	if cr := rec.Header().Get("Content-Range"); cr != fmt.Sprintf("bytes 100-199/%d", size) {
		t.Fatalf("Content-Range = %q", cr)
	}
	if rec.Header().Get("Content-Length") != "100" || rec.Header().Get("Accept-Ranges") != "bytes" ||
		rec.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("headers: %v", rec.Header())
	}
	if !bytes.Equal(rec.Body.Bytes(), full.Body.Bytes()[100:200]) {
		t.Fatal("range body differs from the slice of the full response")
	}
	if n := e.proxied.Load(); n != 0 {
		t.Fatalf("MediaMTX got %d requests, want 0", n)
	}
}

func TestRecordingMediaConcurrentRanges(t *testing.T) {
	e := newRecMediaEnv(t, true)
	full := e.get(t, "")
	if full.Code != http.StatusOK {
		t.Fatalf("full: status=%d", full.Code)
	}
	body := full.Body.Bytes()
	size := len(body)
	var wg sync.WaitGroup
	errs := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			a, b := i*size/8, (i+1)*size/8-1
			if i == 7 {
				b = size - 1 // includes the last byte
			}
			rec := e.get(t, fmt.Sprintf("bytes=%d-%d", a, b))
			if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), body[a:b+1]) {
				errs <- fmt.Sprintf("range %d-%d: status=%d len=%d", a, b, rec.Code, rec.Body.Len())
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for m := range errs {
		t.Error(m)
	}
	if n := e.srv.recLayouts.buildCount(); n != 1 {
		t.Fatalf("builds = %d, want 1", n)
	}
}

func TestRecordingMediaFallsBackWithoutFiles(t *testing.T) {
	e := newRecMediaEnv(t, false)
	rec := e.get(t, "")
	if rec.Code != http.StatusOK || rec.Body.String() != "from-mediamtx" ||
		rec.Header().Get("Content-Type") != "video/mp4" {
		t.Fatalf("status=%d body=%q ct=%q", rec.Code, rec.Body.String(), rec.Header().Get("Content-Type"))
	}
	if e.proxied.Load() != 1 {
		t.Fatalf("proxied = %d, want 1", e.proxied.Load())
	}
}

func TestRecordingMediaRebuildsAfterFileRemoved(t *testing.T) {
	e := newRecMediaEnv(t, true)
	if rec := e.get(t, ""); rec.Code != http.StatusOK || rec.Body.String() == "from-mediamtx" {
		t.Fatalf("first GET: status=%d", rec.Code)
	}
	if e.srv.recLayouts.len() != 1 {
		t.Fatalf("cache len = %d, want 1", e.srv.recLayouts.len())
	}
	if err := os.Remove(e.file); err != nil {
		t.Fatal(err)
	}
	rec := e.get(t, "")
	if rec.Body.String() != "from-mediamtx" || e.proxied.Load() != 1 {
		t.Fatalf("after removal: body=%q proxied=%d", rec.Body.String(), e.proxied.Load())
	}
	if e.srv.recLayouts.len() != 0 {
		t.Fatalf("cache len = %d, want 0", e.srv.recLayouts.len())
	}
	if n := e.srv.recLayouts.buildCount(); n != 2 { // initial build + the retry
		t.Fatalf("builds = %d, want 2", n)
	}
}

func TestDeleteRecordingInvalidatesLayout(t *testing.T) {
	e := newRecMediaEnv(t, true)
	if rec := e.get(t, ""); rec.Code != http.StatusOK {
		t.Fatalf("GET: status=%d", rec.Code)
	}
	if e.srv.recLayouts.len() != 1 {
		t.Fatalf("cache len = %d, want 1", e.srv.recLayouts.len())
	}
	rec := doJSON(t, e.h, http.MethodDelete,
		"/api/v1/admin/streams/"+streamA+"/recordings?start="+recMediaStart.Format(time.RFC3339Nano),
		nil, map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusNoContent || e.deletes.Load() != 1 {
		t.Fatalf("DELETE: status=%d body=%q deletes=%d", rec.Code, rec.Body.String(), e.deletes.Load())
	}
	if e.srv.recLayouts.len() != 0 {
		t.Fatalf("cache len = %d, want 0", e.srv.recLayouts.len())
	}
}

func TestRecLayoutCacheEvictsByBytes(t *testing.T) {
	c := newRecLayoutCache()
	c.maxBytes = 100
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }
	sizes := map[*recmux.Layout]int64{}
	c.sizeOf = func(l *recmux.Layout) int64 { return sizes[l] }
	built := map[string]int{}
	get := func(key string, size int64) {
		t.Helper()
		_, err := c.get(context.Background(), key, key, func() (*recmux.Layout, error) {
			built[key]++
			l := &recmux.Layout{}
			sizes[l] = size
			return l, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range []string{"a", "b", "c"} {
		now = now.Add(time.Second)
		get(k, 40)
	}
	if c.len() != 2 { // 120 bytes > 100: a, the least recently used, evicted
		t.Fatalf("len = %d, want 2", c.len())
	}
	now = now.Add(time.Second)
	get("a", 40) // rebuilt; b is now the least recently used and goes
	get("c", 40)
	if built["a"] != 2 || built["c"] != 1 || c.len() != 2 {
		t.Fatalf("built = %v len = %d, want a twice, c once, 2 entries", built, c.len())
	}
	// TTL: unused for over 10 minutes -> rebuilt; used within -> kept.
	now = now.Add(9 * time.Minute)
	get("a", 40)
	now = now.Add(9 * time.Minute) // a: 9 min since use; c: 18 min
	get("a", 40)
	get("c", 40)
	if built["a"] != 2 || built["c"] != 2 {
		t.Fatalf("built = %v, want a twice and c twice", built)
	}
	// One layout above the limit stays cached alone.
	get("big", 150)
	get("big", 150)
	if built["big"] != 1 || c.len() != 1 {
		t.Fatalf("built = %v len = %d, want big once, 1 entry", built, c.len())
	}
}

func TestRecLayoutCacheOneBuildPerGroup(t *testing.T) {
	peak := func(keys, groups []string) int64 {
		t.Helper()
		c := newRecLayoutCache()
		var running, top atomic.Int64
		var wg sync.WaitGroup
		for i := range keys {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				_, err := c.get(context.Background(), keys[i], groups[i], func() (*recmux.Layout, error) {
					n := running.Add(1)
					for {
						p := top.Load()
						if n <= p || top.CompareAndSwap(p, n) {
							break
						}
					}
					time.Sleep(50 * time.Millisecond)
					running.Add(-1)
					return &recmux.Layout{}, nil
				})
				if err != nil {
					t.Error(err)
				}
			}(i)
		}
		wg.Wait()
		return top.Load()
	}
	if n := peak([]string{"k1", "k2"}, []string{"g", "g"}); n != 1 {
		t.Fatalf("one group: peak concurrent builds = %d, want 1", n)
	}
	if n := peak([]string{"k1", "k2"}, []string{"g1", "g2"}); n != 2 {
		t.Fatalf("two groups: peak concurrent builds = %d, want 2", n)
	}
}

// A failed build leaves no layout entry; its error answers the key only
// until recFailTTL (TestRecLayoutCacheFailuresExpire).
func TestRecLayoutCacheFailuresNotCached(t *testing.T) {
	c := newRecLayoutCache()
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }
	for i, build := range []func() (*recmux.Layout, error){
		func() (*recmux.Layout, error) { return nil, errors.New("boom") },
		func() (*recmux.Layout, error) { panic("corrupt") },
	} {
		now = now.Add(recFailTTL)
		if _, err := c.get(context.Background(), "k", "k", build); err == nil {
			t.Fatalf("case %d: want error", i)
		}
		if c.len() != 0 {
			t.Fatalf("case %d: failed build cached", i)
		}
	}
	now = now.Add(recFailTTL)
	if _, err := c.get(context.Background(), "k", "k", func() (*recmux.Layout, error) { return &recmux.Layout{}, nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(recLayoutKey("p", recMediaStart, 3*time.Second), "p|2026-12-05T08:00:00.123456Z|3s") {
		t.Fatal("key format")
	}
}

func TestRecLayoutCacheInvalidateKeepsNewerEntry(t *testing.T) {
	c := newRecLayoutCache()
	ctx := context.Background()
	stale := &recmux.Layout{}
	if _, err := c.get(ctx, "k", "k", func() (*recmux.Layout, error) { return stale, nil }); err != nil {
		t.Fatal(err)
	}
	c.invalidate("k", stale) // first failing request drops the stale layout
	if c.len() != 0 {
		t.Fatalf("len = %d, want 0", c.len())
	}
	started, release := make(chan struct{}), make(chan struct{})
	fresh := &recmux.Layout{}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = c.get(ctx, "k", "k", func() (*recmux.Layout, error) {
			close(started)
			<-release
			return fresh, nil
		})
	}()
	<-started
	c.invalidate("k", stale) // second failing request: must not touch the in-flight build
	var got *recmux.Layout
	wg.Add(1)
	go func() {
		defer wg.Done()
		got, _ = c.get(ctx, "k", "k", func() (*recmux.Layout, error) { t.Error("second build for the same key"); return nil, errors.New("x") })
	}()
	for c.len() != 1 {
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	if got != fresh || c.buildCount() != 2 { // 1 initial + 1 rebuild
		t.Fatalf("got fresh=%v builds=%d", got == fresh, c.buildCount())
	}
	c.invalidate("k", fresh)
	c.invalidate("k", stale)
	if c.len() != 0 {
		t.Fatalf("len = %d, want 0", c.len())
	}
}

func TestRecLayoutCacheLimitsConcurrentBuilds(t *testing.T) {
	c := newRecLayoutCache()
	var running, peak atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := c.get(context.Background(), fmt.Sprintf("k%d", i), fmt.Sprintf("k%d", i), func() (*recmux.Layout, error) {
				n := running.Add(1)
				for {
					p := peak.Load()
					if n <= p || peak.CompareAndSwap(p, n) {
						break
					}
				}
				time.Sleep(50 * time.Millisecond)
				running.Add(-1)
				return &recmux.Layout{}, nil
			})
			if err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatalf("peak concurrent builds = %d, want 2", peak.Load())
	}
}

func TestRecLayoutCacheBuildSlotWaitHonoursContext(t *testing.T) {
	c := newRecLayoutCache()
	for i := 0; i < recLayoutBuilds; i++ {
		c.sem <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.get(ctx, "k", "k", func() (*recmux.Layout, error) { t.Error("built"); return nil, nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if c.len() != 0 {
		t.Fatal("cancelled build cached")
	}
}

// TestRecordingMediaRejectsDurationBeyondRecording: a duration past the end
// of the recording never starts a build of its own. whole=1 refuses it (and
// a repeat within recFailTTL is answered from the failure cache); without
// whole=1 it is cut to the end of the publisher session, so it shares the
// layout of the exact duration. A range that ends after the server's clock
// (plus recFutureSlack) is refused either way, without /list or a build.
func TestRecordingMediaRejectsDurationBeyondRecording(t *testing.T) {
	e := newRecMediaEnv(t, true)
	base := "/api/v1/streams/" + streamA + "/recordings/media?start=" + recMediaStart.Format(time.RFC3339Nano) + "&token=" + e.token

	exact := doJSON(t, e.h, http.MethodGet, base+"&duration=3", nil, nil)
	if exact.Code != http.StatusOK {
		t.Fatalf("duration=3: status=%d", exact.Code)
	}
	future := time.Since(recMediaStart).Seconds() + 2*recFutureSlack.Seconds()
	lists := e.lists.Load()
	for _, q := range []string{"", "&whole=1"} {
		rec := doJSON(t, e.h, http.MethodGet, base+"&duration="+strconv.FormatFloat(future, 'f', 0, 64)+q, nil, nil)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
			t.Fatalf("range ending in the future%s: status=%d body=%q, want 404 recording_not_found", q, rec.Code, rec.Body.String())
		}
	}
	if d := e.lists.Load() - lists; d != 0 || e.srv.recLayouts.buildCount() != 1 {
		t.Fatalf("ranges ending in the future: %d /list calls, %d builds, want 0 and 1", d, e.srv.recLayouts.buildCount())
	}
	for _, d := range []string{"86400", "3.5"} {
		rec := doJSON(t, e.h, http.MethodGet, base+"&duration="+d, nil, nil)
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), exact.Body.Bytes()) {
			t.Fatalf("duration=%s: status=%d len=%d, want the duration=3 bytes (%d)", d, rec.Code, rec.Body.Len(), exact.Body.Len())
		}
	}
	if n := e.srv.recLayouts.buildCount(); n != 1 {
		t.Fatalf("builds = %d, want 1 (every over-long duration cut to the session)", n)
	}

	for i := 0; i < 2; i++ {
		rec := doJSON(t, e.h, http.MethodGet, base+"&duration=86400&whole=1", nil, nil)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "recording_not_found" {
			t.Fatalf("whole=1 duration=86400 #%d: status=%d body=%q, want 404 recording_not_found", i, rec.Code, rec.Body.String())
		}
	}
	if n := e.srv.recLayouts.buildCount(); n != 2 {
		t.Fatalf("builds = %d, want 2 (the refused whole=1 build cached as a failure)", n)
	}
	if e.proxied.Load() != 0 {
		t.Fatalf("proxied = %d, want 0", e.proxied.Load())
	}
}

// TestRecLayoutCacheFailuresExpire: a failed build is answered from the
// failure cache for recFailTTL, then rebuilt; a cancelled build is never
// cached.
func TestRecLayoutCacheFailuresExpire(t *testing.T) {
	c := newRecLayoutCache()
	now := time.Unix(1000, 0)
	c.now = func() time.Time { return now }
	calls := 0
	fail := func() (*recmux.Layout, error) { calls++; return nil, errors.New("boom") }
	for i := 0; i < 3; i++ {
		if _, err := c.get(context.Background(), "k", "k", fail); err == nil || err.Error() != "boom" {
			t.Fatalf("get #%d: err = %v", i, err)
		}
	}
	if calls != 1 {
		t.Fatalf("builds within the TTL = %d, want 1", calls)
	}
	now = now.Add(recFailTTL + time.Second)
	if _, err := c.get(context.Background(), "k", "k", func() (*recmux.Layout, error) { return &recmux.Layout{}, nil }); err != nil {
		t.Fatalf("after the TTL: %v", err)
	}
	cancelled := func() (*recmux.Layout, error) { calls++; return nil, fmt.Errorf("build: %w", context.Canceled) }
	_, _ = c.get(context.Background(), "c", "c", cancelled)
	_, _ = c.get(context.Background(), "c", "c", cancelled)
	if calls != 3 {
		t.Fatalf("cancelled builds = %d, want 2 (never cached)", calls-1)
	}
}

// A key in the failure cache is answered without asking MediaMTX /list
// again, under the duration asked for as well as under the one it was cut
// to, and so is a start that no session holds.
func TestRecordingMediaFailureSkipsList(t *testing.T) {
	e := newRecMediaEnv(t, true)
	old := time.Now().Add(-time.Hour)
	if err := os.WriteFile(e.file, []byte("not an mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(e.file, old, old); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/streams/" + streamA + "/recordings/media?start=" + recMediaStart.Format(time.RFC3339Nano) + "&token=" + e.token
	first := doJSON(t, e.h, http.MethodGet, base+"&duration=86400", nil, nil)
	for _, d := range []string{"86400", "86400", "3"} {
		rec := doJSON(t, e.h, http.MethodGet, base+"&duration="+d, nil, nil)
		if rec.Code != first.Code {
			t.Fatalf("duration=%s after a failed build: status=%d, want %d as the first answer", d, rec.Code, first.Code)
		}
	}
	if n, b := e.lists.Load(), e.srv.recLayouts.buildCount(); n != 1 || b != 1 {
		t.Fatalf("failed build asked four times: %d /list calls, %d builds, want 1 and 1", n, b)
	}

	gap := "/api/v1/streams/" + streamA + "/recordings/media?start=" + recMediaStart.Add(10*time.Second).Format(time.RFC3339Nano) + "&duration=1&token=" + e.token
	for range 2 {
		doJSON(t, e.h, http.MethodGet, gap, nil, nil)
	}
	if n := e.lists.Load(); n != 2 {
		t.Fatalf("start outside every session asked twice: %d /list calls in all, want 2", n)
	}
}

// One client key builds at most recLayoutBuildsPerCaller layouts at once,
// so it cannot hold every build slot; a request waiting for its caller's
// slot holds no group, so it delays no other caller's build of that group.
func TestRecLayoutBuildsPerCaller(t *testing.T) {
	c := newRecLayoutCache()
	release := make(chan struct{})
	started := make(chan string, 4)
	build := func(name string) func() (*recmux.Layout, error) {
		return func() (*recmux.Layout, error) {
			started <- name
			<-release
			return &recmux.Layout{}, nil
		}
	}
	var wg sync.WaitGroup
	get := func(caller, key, group string) {
		wg.Go(func() {
			if _, err := c.getFor(context.Background(), caller, key, group, build(key)); err != nil {
				t.Error(err)
			}
		})
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("build %s started, want %s", got, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("build %s did not start", want)
		}
	}
	const a, b = "203.0.113.0/24", "198.51.100.0/24"
	get(a, "a1", "g1")
	expect("a1")
	get(a, "a2", "g2")
	time.Sleep(50 * time.Millisecond)
	get(b, "b1", "g2")
	expect("b1")
	select {
	case got := <-started:
		t.Fatalf("build %s started while its caller's slot was taken", got)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	expect("a2")
	wg.Wait()
}

// A request waiting for its caller's build slot has not claimed its key:
// another caller asking for the same key builds it at once, and the waiting
// request then gets that layout without a second build.
func TestRecLayoutCallerWaitDoesNotHoldKey(t *testing.T) {
	c := newRecLayoutCache()
	release := make(chan struct{})
	started := make(chan string, 4)
	build := func(name string) func() (*recmux.Layout, error) {
		return func() (*recmux.Layout, error) {
			started <- name
			<-release
			return &recmux.Layout{}, nil
		}
	}
	const a, b = "203.0.113.0/24", "198.51.100.0/24"
	var wg sync.WaitGroup
	layouts := make(chan *recmux.Layout, 2)
	wg.Go(func() { _, _ = c.getFor(context.Background(), a, "a1", "g1", build("a1")) })
	if got := <-started; got != "a1" {
		t.Fatalf("build %s started, want a1", got)
	}
	wg.Go(func() {
		l, err := c.getFor(context.Background(), a, "k2", "g2", build("k2 by a"))
		if err != nil {
			t.Error(err)
		}
		layouts <- l
	})
	time.Sleep(50 * time.Millisecond)
	wg.Go(func() {
		l, err := c.getFor(context.Background(), b, "k2", "g2", build("k2 by b"))
		if err != nil {
			t.Error(err)
		}
		layouts <- l
	})
	select {
	case got := <-started:
		if got != "k2 by b" {
			t.Fatalf("build %q started, want k2 by b", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the other caller's build of k2 waited behind the first caller's slot")
	}
	close(release)
	wg.Wait()
	close(layouts)
	var got []*recmux.Layout
	for l := range layouts {
		got = append(got, l)
	}
	if len(got) != 2 || got[0] == nil || got[0] != got[1] {
		t.Fatalf("k2 layouts %v, want one layout shared by both requests", got)
	}
	if n := c.buildCount(); n != 2 {
		t.Fatalf("builds = %d, want 2 (a1 and one k2)", n)
	}
}
