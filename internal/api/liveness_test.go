package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

var livenessT0 = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

func livenessPath(ready bool, srcType, srcID string, bytesReceived int64) mtxPath {
	p := mtxPath{Ready: ready, BytesReceived: bytesReceived}
	p.Source.Type = srcType
	p.Source.ID = srcID
	return p
}

func TestLivenessSessionCounterKeepsStaticPathAlive(t *testing.T) {
	l := newLiveness(nil)
	paths := map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "a", 6340)}
	for i := 0; i <= 10; i++ {
		at := livenessT0.Add(time.Duration(i) * time.Second)
		l.observe(at, paths, map[string]int64{"a": 8195 + int64(i)*70})
		if !l.aliveAt(at)["s-1"] {
			t.Fatalf("t0+%ds: alive = false, want true (session counter advancing)", i)
		}
	}
}

func TestLivenessSilentAfterThreshold(t *testing.T) {
	l := newLiveness(nil)
	paths := map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "a", 6340)}
	sessions := map[string]int64{"a": 8195}

	l.observe(livenessT0, paths, sessions)
	at := livenessT0.Add(4900 * time.Millisecond)
	l.observe(at, paths, sessions)
	if !l.aliveAt(at)["s-1"] {
		t.Fatal("t0+4.9s: alive = false, want true")
	}
	at = livenessT0.Add(5 * time.Second)
	l.observe(at, paths, sessions)
	if l.aliveAt(at)["s-1"] {
		t.Fatal("t0+5s: alive = true, want false")
	}
}

func TestLivenessNewSourceCountsAsAdvance(t *testing.T) {
	l := newLiveness(nil)
	l.observe(livenessT0,
		map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "a", 6340)},
		map[string]int64{"a": 8195})
	at := livenessT0.Add(6 * time.Second)
	l.observe(at,
		map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "a", 6340)},
		map[string]int64{"a": 8195})
	if l.aliveAt(at)["s-1"] {
		t.Fatal("after 6 s of silence: alive = true, want false")
	}

	// A new publisher session with a lower counter: the source change alone
	// is the advance.
	l.observe(at,
		map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "b", 100)},
		map[string]int64{"b": 50})
	if !l.aliveAt(at)["s-1"] {
		t.Fatal("after source change: alive = false, want true")
	}
}

func TestLivenessNotReadyIsOffline(t *testing.T) {
	l := newLiveness(nil)
	for i := 0; i < 10; i++ {
		at := livenessT0.Add(time.Duration(i) * time.Second)
		l.observe(at,
			map[string]mtxPath{"s-1": livenessPath(false, "webRTCSession", "a", int64(100+i))},
			map[string]int64{"a": int64(8195 + i*70)})
		if l.aliveAt(at)["s-1"] {
			t.Fatalf("t0+%ds: not-ready path alive = true, want false", i)
		}
	}

	// Becoming ready counts as an advance even with an unchanged counter.
	at := livenessT0.Add(10 * time.Second)
	l.observe(at,
		map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "a", 109)},
		map[string]int64{"a": 8195 + 9*70})
	if !l.aliveAt(at)["s-1"] {
		t.Fatal("became ready: alive = false, want true")
	}

	// A path missing from the list is dropped.
	l.observe(at, map[string]mtxPath{}, map[string]int64{})
	if _, ok := l.aliveAt(at)["s-1"]; ok {
		t.Fatal("vanished path still reported")
	}
}

func TestLivenessFallsBackToPathBytes(t *testing.T) {
	l := newLiveness(nil)
	for i := 0; i <= 3; i++ {
		at := livenessT0.Add(time.Duration(i) * time.Second)
		l.observe(at,
			map[string]mtxPath{"s-1": livenessPath(true, "hlsSource", "x", int64(1000+i*500))},
			map[string]int64{})
		if !l.aliveAt(at)["s-1"] {
			t.Fatalf("t0+%ds: rising path bytes, alive = false, want true", i)
		}
	}

	// Path bytes frozen at 2500 from t0+3s. A session entry under the same id
	// must be ignored: hlsSource has no session list.
	var at time.Time
	for i := 4; i <= 8; i++ {
		at = livenessT0.Add(time.Duration(i) * time.Second)
		l.observe(at,
			map[string]mtxPath{"s-1": livenessPath(true, "hlsSource", "x", 2500)},
			map[string]int64{"x": int64(i * 100)})
	}
	if l.aliveAt(at)["s-1"] {
		t.Fatal("path bytes frozen for 5 s: alive = true, want false")
	}
}

// lastData is the sample that last saw the counter grow. First sight is not
// growth (after a restart a dead session's time is unknown), and the time
// outlives the path leaving the MediaMTX list.
func TestLivenessLastDataKeptAfterPathGone(t *testing.T) {
	l := newLiveness(nil)
	paths := map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "a", 6340)}
	l.observe(livenessT0, paths, map[string]int64{"a": 8195})
	l.observe(livenessT0.Add(time.Second), paths, map[string]int64{"a": 8195})
	if at, ok := l.lastData("s-1"); ok {
		t.Fatalf("no growth yet: lastData = %v, want unknown", at)
	}

	grew := livenessT0.Add(2 * time.Second)
	l.observe(grew, paths, map[string]int64{"a": 8265})
	for i := 3; i <= 10; i++ {
		l.observe(livenessT0.Add(time.Duration(i)*time.Second), paths, map[string]int64{"a": 8265})
	}
	if at, ok := l.lastData("s-1"); !ok || !at.Equal(grew) {
		t.Fatalf("silent since t0+2s: lastData = %v, %v; want %v", at, ok, grew)
	}

	l.observe(livenessT0.Add(11*time.Second), map[string]mtxPath{}, map[string]int64{})
	if _, ok := l.aliveAt(livenessT0.Add(11 * time.Second))["s-1"]; ok {
		t.Fatal("vanished path still in the observation")
	}
	if at, ok := l.lastData("s-1"); !ok || !at.Equal(grew) {
		t.Fatalf("path gone: lastData = %v, %v; want %v", at, ok, grew)
	}
}

// Only a ready path whose counter grew records data: rising bytes on a
// not-ready path do not. (A sample whose session list failed is not folded:
// TestAlivePathsSessionListErrorFailsSample.)
func TestLivenessLastDataNeedsReadyGrowth(t *testing.T) {
	l := newLiveness(nil)
	for i := 0; i < 3; i++ {
		l.observe(livenessT0.Add(time.Duration(i)*time.Second),
			map[string]mtxPath{"s-1": livenessPath(false, "webRTCSession", "a", int64(100+i))},
			map[string]int64{"a": int64(8195 + i*70)})
	}
	if at, ok := l.lastData("s-1"); ok {
		t.Fatalf("not ready: lastData = %v, want unknown", at)
	}

	paths := map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "a", 6340)}
	l.observe(livenessT0.Add(3*time.Second), paths, map[string]int64{"a": 8400})
	grew := livenessT0.Add(4 * time.Second)
	l.observe(grew, paths, map[string]int64{"a": 8470})
	if at, ok := l.lastData("s-1"); !ok || !at.Equal(grew) {
		t.Fatalf("ready and grew: lastData = %v, %v; want %v", at, ok, grew)
	}
}

// Entries older than 24 h go, whether the path left the list or is still
// listed but silent.
func TestLivenessLastDataPrunedAfter24h(t *testing.T) {
	l := newLiveness(nil)
	both := map[string]mtxPath{
		"s-1": livenessPath(true, "webRTCSession", "a", 6340),
		"s-2": livenessPath(true, "webRTCSession", "b", 6340),
	}
	silent := map[string]int64{"a": 8265, "b": 8265}
	l.observe(livenessT0, both, map[string]int64{"a": 8195, "b": 8195})
	grew := livenessT0.Add(time.Second)
	l.observe(grew, both, silent)
	onlyS2 := map[string]mtxPath{"s-2": both["s-2"]}
	l.observe(grew.Add(time.Second), onlyS2, silent)

	l.observe(grew.Add(24*time.Hour), onlyS2, silent)
	for _, p := range []string{"s-1", "s-2"} {
		if _, ok := l.lastData(p); !ok {
			t.Fatalf("%s exactly 24 h old: lastData unknown, want kept", p)
		}
	}
	l.observe(grew.Add(24*time.Hour+time.Millisecond), onlyS2, silent)
	for _, p := range []string{"s-1", "s-2"} {
		if at, ok := l.lastData(p); ok {
			t.Fatalf("%s older than 24 h: lastData = %v, want pruned", p, at)
		}
	}
}

// lastData never waits on a fetch in flight.
func TestLivenessLastDataDoesNotWaitOnFetch(t *testing.T) {
	l := newLiveness(nil)
	l.fetchMu.Lock()
	defer l.fetchMu.Unlock()
	done := make(chan struct{})
	go func() {
		l.lastData("s-1")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("lastData blocked on fetchMu")
	}
}

// fakeLivenessMTX serves /v3/paths/list, /v3/webrtcsessions/list and
// /v3/paths/get/{name} (the matching item of the paths list), counting
// requests per list URL path; anything else is a 404.
type fakeLivenessMTX struct {
	paths      string
	sessions   atomic.Value // string body of /v3/webrtcsessions/list
	failPaths  atomic.Bool
	failWebRTC atomic.Bool
	failGet    atomic.Bool // /v3/paths/get/{name}
	hits       map[string]*atomic.Int32
}

func newFakeLivenessMTX(t *testing.T, paths, sessions string) (*fakeLivenessMTX, *httptest.Server) {
	t.Helper()
	f := &fakeLivenessMTX{paths: paths, hits: map[string]*atomic.Int32{}}
	f.sessions.Store(sessions)
	for _, p := range []string{"/v3/paths/list", "/v3/webrtcsessions/list", "/v3/rtspsessions/list"} {
		f.hits[p] = &atomic.Int32{}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, ok := f.hits[r.URL.Path]; ok {
			c.Add(1)
		}
		switch {
		case r.URL.Path == "/v3/paths/list" && r.URL.Query().Get("itemsPerPage") == "500":
			if f.failPaths.Load() {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(f.paths))
		case r.URL.Path == "/v3/webrtcsessions/list" && r.URL.Query().Get("itemsPerPage") == "500":
			if f.failWebRTC.Load() {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(f.sessions.Load().(string)))
		case strings.HasPrefix(r.URL.Path, "/v3/paths/get/"):
			if f.failGet.Load() {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			var list struct {
				Items []json.RawMessage `json:"items"`
			}
			_ = json.Unmarshal([]byte(f.paths), &list)
			name := strings.TrimPrefix(r.URL.Path, "/v3/paths/get/")
			for _, raw := range list.Items {
				var it struct {
					Name string `json:"name"`
				}
				if json.Unmarshal(raw, &it) == nil && it.Name == name {
					_, _ = w.Write(raw)
					return
				}
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeLivenessMTX) count(path string) int32 { return f.hits[path].Load() }

const livenessPathsBody = `{"itemCount":2,"pageCount":1,"items":[
	{"name":"s-1","ready":true,"bytesReceived":6340,"source":{"type":"webRTCSession","id":"a"}},
	{"name":"s-2","ready":false,"bytesReceived":0,"source":{"type":"rtspSession","id":"r"}}
]}`

func TestAlivePathsFetchesOnlyNeededCollectionsAndCaches(t *testing.T) {
	f, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	l := newLiveness(newMTXClient(srv.URL, ""))
	now := livenessT0
	l.now = func() time.Time { return now }
	ctx := context.Background()

	alive, err := l.alivePaths(ctx)
	if err != nil {
		t.Fatalf("alivePaths: %v", err)
	}
	if !alive["s-1"] || alive["s-2"] {
		t.Fatalf("alive = %v, want s-1 true, s-2 false", alive)
	}

	// The background loop keeps the snapshot fresh; a request fetches on
	// its own only once the snapshot is livenessStaleAfter old.
	now = livenessT0.Add(2900 * time.Millisecond)
	if _, err := l.alivePaths(ctx); err != nil {
		t.Fatalf("alivePaths (snapshot): %v", err)
	}
	if got := f.count("/v3/paths/list"); got != 1 {
		t.Fatalf("paths list fetched %d times with a 2.9 s old snapshot, want 1", got)
	}
	if got := f.count("/v3/webrtcsessions/list"); got != 1 {
		t.Fatalf("webrtcsessions list fetched %d times with a 2.9 s old snapshot, want 1", got)
	}
	if got := f.count("/v3/rtspsessions/list"); got != 0 {
		t.Fatalf("rtspsessions list fetched %d times, want 0", got)
	}

	now = livenessT0.Add(3 * time.Second) // snapshot stale: fetch on demand
	if _, err := l.alivePaths(ctx); err != nil {
		t.Fatalf("alivePaths (stale snapshot): %v", err)
	}
	if got := f.count("/v3/paths/list"); got != 2 {
		t.Fatalf("paths list fetched %d times with a stale snapshot, want 2", got)
	}
	if got := f.count("/v3/webrtcsessions/list"); got != 2 {
		t.Fatalf("webrtcsessions list fetched %d times with a stale snapshot, want 2", got)
	}
}

// A sample whose session list fails fails as a whole, like one whose paths
// list fails: nothing is folded, the last good sample is served while it is
// at most livenessStaleAfter old, and then alivePaths returns the error. Once
// the list is back, the counter is compared with the last good sample.
func TestAlivePathsSessionListErrorFailsSample(t *testing.T) {
	f, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	l := newLiveness(newMTXClient(srv.URL, ""))
	now := livenessT0
	l.now = func() time.Time { return now }
	ctx := context.Background()
	tick := func(at time.Duration) {
		now = livenessT0.Add(at)
		l.refresh(ctx)
	}

	tick(0)
	f.sessions.Store(`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":20}]}`)
	grew := livenessT0.Add(time.Second)
	tick(time.Second) // last good sample, counter grew
	f.failWebRTC.Store(true)
	for i := 2; i <= 4; i++ {
		tick(time.Duration(i) * time.Second) // paths list fine, session list down
	}

	now = grew.Add(livenessStaleAfter)
	if alive, err := l.alivePaths(ctx); err != nil || !alive["s-1"] {
		t.Fatalf("t0+4s (good sample exactly 3 s old): alive = %v, err = %v; want s-1 true", alive, err)
	}
	now = grew.Add(livenessStaleAfter + time.Millisecond)
	if alive, err := l.alivePaths(ctx); err == nil {
		t.Fatalf("t0+4.001s (session list down, good sample older than 3 s): alive = %v, err = nil; want the sample error", alive)
	}
	if got := f.count("/v3/paths/list"); got != 5 {
		t.Fatalf("paths list fetched %d times, want 5 (loop samples only)", got)
	}
	if at, ok := l.lastData("s-1"); !ok || !at.Equal(grew) {
		t.Fatalf("session list down: lastData = %v, %v; want %v", at, ok, grew)
	}

	// Back with the same counter: still silent since t0+1s, no fake advance.
	f.failWebRTC.Store(false)
	tick(7 * time.Second)
	if alive, err := l.alivePaths(ctx); err != nil || alive["s-1"] {
		t.Fatalf("t0+7s session list back, same counter: alive = %v, err = %v; want s-1 false", alive, err)
	}
	if at, ok := l.lastData("s-1"); !ok || !at.Equal(grew) {
		t.Fatalf("t0+7s same counter: lastData = %v, %v; want %v", at, ok, grew)
	}

	// The counter moves again: alive, with a new lastData.
	f.sessions.Store(`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":80}]}`)
	tick(8 * time.Second)
	if alive, err := l.alivePaths(ctx); err != nil || !alive["s-1"] {
		t.Fatalf("t0+8s counter advanced: alive = %v, err = %v; want s-1 true", alive, err)
	}
	if at, ok := l.lastData("s-1"); !ok || !at.Equal(livenessT0.Add(8*time.Second)) {
		t.Fatalf("t0+8s counter advanced: lastData = %v, %v; want t0+8s", at, ok)
	}
}

func TestAlivePathsListErrorIsCachedUntilStale(t *testing.T) {
	f, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	f.failPaths.Store(true)
	l := newLiveness(newMTXClient(srv.URL, ""))
	now := livenessT0
	l.now = func() time.Time { return now }
	ctx := context.Background()

	if _, err := l.alivePaths(ctx); err == nil {
		t.Fatal("paths list down: err = nil, want error")
	}
	now = livenessT0.Add(2900 * time.Millisecond)
	if _, err := l.alivePaths(ctx); err == nil {
		t.Fatal("paths list down (cached): err = nil, want error")
	}
	if got := f.count("/v3/paths/list"); got != 1 {
		t.Fatalf("paths list fetched %d times within 2.9 s after an error, want 1", got)
	}

	f.failPaths.Store(false)
	now = livenessT0.Add(3 * time.Second)
	alive, err := l.alivePaths(ctx)
	if err != nil || !alive["s-1"] {
		t.Fatalf("recovered: alive = %v, err = %v; want s-1 true", alive, err)
	}
	if got := f.count("/v3/paths/list"); got != 2 {
		t.Fatalf("paths list fetched %d times once stale, want 2", got)
	}
}

// A failed sample does not throw away the last good one: requests keep
// reading it while it is at most livenessStaleAfter old, and only then get
// the error.
func TestAlivePathsKeepsLastGoodSampleAfterFailure(t *testing.T) {
	f, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	l := newLiveness(newMTXClient(srv.URL, ""))
	now := livenessT0
	l.now = func() time.Time { return now }
	ctx := context.Background()

	l.refresh(ctx) // good sample at t0
	f.failPaths.Store(true)
	now = livenessT0.Add(time.Second)
	l.refresh(ctx) // failed sample at t0+1s

	now = livenessT0.Add(1500 * time.Millisecond)
	if alive, err := l.alivePaths(ctx); err != nil || !alive["s-1"] {
		t.Fatalf("t0+1.5s (good sample 1.5 s old): alive = %v, err = %v; want s-1 true", alive, err)
	}
	now = livenessT0.Add(livenessStaleAfter)
	if alive, err := l.alivePaths(ctx); err != nil || !alive["s-1"] {
		t.Fatalf("t0+3s (good sample exactly 3 s old): alive = %v, err = %v; want s-1 true", alive, err)
	}
	now = livenessT0.Add(livenessStaleAfter + time.Millisecond)
	if alive, err := l.alivePaths(ctx); err == nil {
		t.Fatalf("t0+3.001s (good sample older than 3 s): alive = %v, err = nil; want the sample error", alive)
	}
	// Served from the failed sample (2.001 s old), not re-fetched.
	if got := f.count("/v3/paths/list"); got != 2 {
		t.Fatalf("paths list fetched %d times, want 2 (loop samples only)", got)
	}
}

// recordHandler keeps every slog record it handles.
type recordHandler struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (h *recordHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordHandler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *recordHandler) WithGroup(string) slog.Handler            { return h }
func (h *recordHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recs = append(h.recs, r.Clone())
	return nil
}

// take returns "LEVEL message key=value ..." per record since the last call.
func (h *recordHandler) take() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.recs))
	for _, r := range h.recs {
		line := r.Level.String() + " " + r.Message
		r.Attrs(func(a slog.Attr) bool {
			line += " " + a.String()
			return true
		})
		out = append(out, line)
	}
	h.recs = nil
	return out
}

// Sampling failures are logged on transitions only: one Warn naming the
// failing list at the first failed sample, one Info with the outage length
// at the first good one.
func TestLivenessLogsSamplingFailureTransitions(t *testing.T) {
	f, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	l := newLiveness(newMTXClient(srv.URL, ""))
	rec := &recordHandler{}
	l.log = slog.New(rec)
	now := livenessT0
	l.now = func() time.Time { return now }
	tick := func(at time.Duration) {
		now = livenessT0.Add(at)
		l.refresh(context.Background())
	}
	expect := func(when string, want ...string) {
		t.Helper()
		got := rec.take()
		if len(got) != len(want) {
			t.Fatalf("%s: logs = %q, want %d line(s) %q", when, got, len(want), want)
		}
		for i := range want {
			if !strings.HasPrefix(got[i], want[i]) {
				t.Fatalf("%s: log %d = %q, want prefix %q", when, i, got[i], want[i])
			}
		}
	}

	tick(0)
	expect("good sample")

	f.failPaths.Store(true)
	tick(time.Second)
	expect("paths list down", "WARN mediamtx liveness sampling failed list=paths err=")
	tick(2 * time.Second)
	f.failPaths.Store(false)
	f.failWebRTC.Store(true) // the outage goes on through a session list
	tick(3 * time.Second)
	expect("still failing")

	f.failWebRTC.Store(false)
	tick(4500 * time.Millisecond)
	expect("recovered", "INFO mediamtx liveness sampling recovered outage=3.5s")
	tick(5500 * time.Millisecond)
	expect("good again")

	f.failWebRTC.Store(true)
	tick(6500 * time.Millisecond)
	expect("session list down", "WARN mediamtx liveness sampling failed list=webrtcsessions err=")
}

// snapshot never waits on a fetch in flight and is fresh only while the last
// good sample is at most livenessStaleAfter old.
func TestLivenessSnapshot(t *testing.T) {
	l := newLiveness(nil)
	now := livenessT0
	l.now = func() time.Time { return now }
	if _, fresh := l.snapshot(); fresh {
		t.Fatal("before any sample: fresh = true, want false")
	}
	l.observe(livenessT0,
		map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "a", 6340)},
		map[string]int64{"a": 8195})

	l.fetchMu.Lock() // a fetch in flight
	done := make(chan struct{})
	var (
		alive map[string]bool
		fresh bool
	)
	go func() {
		alive, fresh = l.snapshot()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("snapshot blocked on fetchMu")
	}
	l.fetchMu.Unlock()
	if !fresh || !alive["s-1"] {
		t.Fatalf("t0: alive = %v, fresh = %v; want s-1 true, fresh", alive, fresh)
	}

	now = livenessT0.Add(livenessStaleAfter)
	if _, fresh := l.snapshot(); !fresh {
		t.Fatal("sample exactly 3 s old: fresh = false, want true")
	}
	now = livenessT0.Add(livenessStaleAfter + time.Millisecond)
	if _, fresh := l.snapshot(); fresh {
		t.Fatal("sample older than 3 s: fresh = true, want false")
	}
}

// The background loop samples every second, so silence is measured from the
// first sample that saw the counter stop, not from whenever a request first
// asks: a counter that last grew at t0+1s reads silent at t0+6s even though
// no request came before t0+5.5s.
func TestLivenessSilentFiveSecondsAfterLastGrowth(t *testing.T) {
	f, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	l := newLiveness(newMTXClient(srv.URL, ""))
	now := livenessT0
	l.now = func() time.Time { return now }
	ctx := context.Background()

	tick := func(at time.Duration) {
		now = livenessT0.Add(at)
		l.refresh(ctx)
	}
	tick(0)
	f.sessions.Store(`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":20}]}`)
	tick(time.Second) // last growth
	for i := 2; i <= 5; i++ {
		tick(time.Duration(i) * time.Second)
	}

	now = livenessT0.Add(5500 * time.Millisecond)
	if alive, err := l.alivePaths(ctx); err != nil || !alive["s-1"] {
		t.Fatalf("t0+5.5s (4.5 s after the last growth): alive = %v, err = %v; want s-1 true", alive, err)
	}
	tick(6 * time.Second)
	if alive, err := l.alivePaths(ctx); err != nil || alive["s-1"] {
		t.Fatalf("t0+6s (5 s after the last growth): alive = %v, err = %v; want s-1 false", alive, err)
	}
	if got := f.count("/v3/paths/list"); got != 7 {
		t.Fatalf("paths list fetched %d times, want 7 (loop samples only)", got)
	}
}

func TestLivenessRunSamplesAtStartAndStops(t *testing.T) {
	f, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	l := newLiveness(newMTXClient(srv.URL, ""))
	now := livenessT0
	l.now = func() time.Time { return now }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	l.run(ctx) // samples once, then returns on the cancelled context
	if got := f.count("/v3/paths/list"); got != 1 {
		t.Fatalf("paths list fetched %d times by run, want 1", got)
	}
	if alive, err := l.alivePaths(context.Background()); err != nil || !alive["s-1"] {
		t.Fatalf("after run: alive = %v, err = %v; want s-1 true", alive, err)
	}
	if got := f.count("/v3/paths/list"); got != 1 {
		t.Fatalf("paths list fetched %d times after run, want 1 (served from the snapshot)", got)
	}
}

func TestSessionBytesPagesThroughList(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		q := r.URL.Query()
		if r.URL.Path != "/v3/webrtcsessions/list" || q.Get("itemsPerPage") != "500" {
			http.NotFound(w, r)
			return
		}
		switch q.Get("page") {
		case "", "0":
			_, _ = w.Write([]byte(`{"itemCount":2,"pageCount":2,"items":[{"id":"viewer-1","bytesReceived":1}]}`))
		case "1":
			_, _ = w.Write([]byte(`{"itemCount":2,"pageCount":2,"items":[{"id":"a","bytesReceived":10}]}`))
		default:
			http.Error(w, "page out of range", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	got, err := newMTXClient(srv.URL, "").sessionBytes(context.Background(), "webrtcsessions")
	if err != nil {
		t.Fatalf("sessionBytes: %v", err)
	}
	if got["a"] != 10 || got["viewer-1"] != 1 || len(got) != 2 {
		t.Fatalf("sessionBytes = %v, want viewer-1:1 and a:10", got)
	}
	if n := requests.Load(); n != 2 {
		t.Fatalf("requests = %d, want 2 (one per page)", n)
	}
}

// livenessRoutePathsBody: s-aaaaaa published over WHIP (session "a"),
// s-bbbbbb known to MediaMTX but not ready.
const livenessRoutePathsBody = `{"itemCount":2,"pageCount":1,"items":[
	{"name":"s-aaaaaa","ready":true,"bytesReceived":6340,"source":{"type":"webRTCSession","id":"a"}},
	{"name":"s-bbbbbb","ready":false,"bytesReceived":0,"source":null}
]}`

// newLivenessRouteServer builds a server against a fresh fake MediaMTX, so
// each route starts with an empty liveness sample. setup runs on the fake
// before the server (and its sampling loop) starts.
func newLivenessRouteServer(t *testing.T, setup ...func(*fakeLivenessMTX)) (*fakeLivenessMTX, http.Handler) {
	t.Helper()
	f, srv := newFakeLivenessMTX(t, livenessRoutePathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":8195}]}`)
	for _, fn := range setup {
		fn(f)
	}
	a := store.Stream{ID: streamA, Name: "A", Path: "s-aaaaaa"}
	b := store.Stream{ID: streamB, Name: "B", Path: "s-bbbbbb"}
	fs := &fakeStore{
		streams:      []store.StreamWithDevice{{Stream: a}, {Stream: b}},
		streamByPath: map[string]store.Stream{a.Path: a, b.Path: b},
	}
	cfg := testConfig()
	cfg.MediaMTXAPIURL = srv.URL
	return f, New(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// TestStreamsStatsUsesLiveness checks that every route reporting `online`
// reads it from the liveness sample, which is the only caller of the
// publisher session list.
func TestStreamsStatsUsesLiveness(t *testing.T) {
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}
	get := func(t *testing.T, h http.Handler, url string, out any) {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, url, nil, admin)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status = %d, body %q", url, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("GET %s: unmarshal %q: %v", url, rec.Body.String(), err)
		}
	}
	sampled := func(t *testing.T, f *fakeLivenessMTX) {
		t.Helper()
		if f.count("/v3/webrtcsessions/list") == 0 {
			t.Fatal("route never sampled liveness (no webrtcsessions/list request)")
		}
	}

	t.Run("streams/stats", func(t *testing.T) {
		f, h := newLivenessRouteServer(t)
		var resp struct {
			Stats map[string]struct {
				Online bool `json:"online"`
			} `json:"stats"`
		}
		get(t, h, "/api/v1/streams/stats", &resp)
		if !resp.Stats[streamA].Online || resp.Stats[streamB].Online {
			t.Fatalf("stats = %+v, want s-aaaaaa online, s-bbbbbb offline", resp.Stats)
		}
		sampled(t, f)
	})

	t.Run("streams", func(t *testing.T) {
		f, h := newLivenessRouteServer(t)
		var resp struct {
			Streams []struct {
				Path   string `json:"path"`
				Online bool   `json:"online"`
			} `json:"streams"`
		}
		get(t, h, "/api/v1/streams", &resp)
		online := map[string]bool{}
		for _, s := range resp.Streams {
			online[s.Path] = s.Online
		}
		if len(online) != 2 || !online["s-aaaaaa"] || online["s-bbbbbb"] {
			t.Fatalf("online = %v, want s-aaaaaa true, s-bbbbbb false", online)
		}
		sampled(t, f)
	})

	t.Run("streams/{id}/stats", func(t *testing.T) {
		f, h := newLivenessRouteServer(t)
		for id, want := range map[string]bool{streamA: true, streamB: false} {
			var resp struct {
				Online bool `json:"online"`
			}
			get(t, h, "/api/v1/streams/"+id+"/stats", &resp)
			if resp.Online != want {
				t.Fatalf("stream %s: online = %v, want %v", id, resp.Online, want)
			}
		}
		sampled(t, f)
	})

	t.Run("admin/stats", func(t *testing.T) {
		f, h := newLivenessRouteServer(t)
		var resp struct {
			Streams struct {
				Paths  int `json:"paths"`
				Online int `json:"online"`
			} `json:"streams"`
		}
		get(t, h, "/api/v1/admin/stats", &resp)
		if resp.Streams.Paths != 2 || resp.Streams.Online != 1 {
			t.Fatalf("streams = %+v, want paths 2, online 1", resp.Streams)
		}
		sampled(t, f)
	})
}

// statsEntry is the stats body with every detail field kept as raw JSON, so a
// test can tell null from a zero value.
type statsEntry struct {
	Online        bool            `json:"online"`
	UptimeSeconds json.RawMessage `json:"uptime_seconds"`
	BitrateKbps   json.RawMessage `json:"bitrate_kbps"`
	Resolution    json.RawMessage `json:"resolution"`
	Viewers       json.RawMessage `json:"viewers"`
	Tracks        json.RawMessage `json:"tracks"`
}

func (e statsEntry) detailsNull() bool {
	for _, f := range []json.RawMessage{e.UptimeSeconds, e.BitrateKbps, e.Resolution, e.Viewers, e.Tracks} {
		if string(f) != "null" {
			return false
		}
	}
	return true
}

// TestStatsOnlineIgnoresPathDetailFailure: `online` comes from the liveness
// snapshot alone; a failing path lookup only nulls the detail fields.
func TestStatsOnlineIgnoresPathDetailFailure(t *testing.T) {
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}
	get := func(t *testing.T, h http.Handler, url string, out any) {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, url, nil, admin)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status = %d, body %q", url, rec.Code, rec.Body.String())
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("GET %s: unmarshal %q: %v", url, rec.Body.String(), err)
		}
	}

	t.Run("streams/{id}/stats with paths/get failing", func(t *testing.T) {
		f, h := newLivenessRouteServer(t)
		f.failGet.Store(true)
		var resp statsEntry
		get(t, h, "/api/v1/streams/"+streamA+"/stats", &resp)
		if !resp.Online || !resp.detailsNull() {
			t.Fatalf("stats = %+v, want online true with null details", resp)
		}
	})

	t.Run("streams/stats with paths/list failing after a good sample", func(t *testing.T) {
		f, h := newLivenessRouteServer(t)
		var warm struct {
			Stats map[string]statsEntry `json:"stats"`
		}
		get(t, h, "/api/v1/streams/stats", &warm)
		if !warm.Stats[streamA].Online {
			t.Fatalf("warm-up stats = %+v, want s-aaaaaa online", warm.Stats)
		}
		// The last good liveness sample stays valid for livenessStaleAfter;
		// the route's own path list now fails.
		f.failPaths.Store(true)
		var resp struct {
			Stats map[string]statsEntry `json:"stats"`
		}
		get(t, h, "/api/v1/streams/stats", &resp)
		a, b := resp.Stats[streamA], resp.Stats[streamB]
		if !a.Online || !a.detailsNull() || b.Online {
			t.Fatalf("stats = %+v, want s-aaaaaa online with null details, s-bbbbbb offline", resp.Stats)
		}
	})
}

// TestStatsLivenessUnavailable: without a usable liveness sample, whether the
// paths list or a session list it needs fails, both stats routes answer 503
// mtx_unavailable instead of reporting streams offline, and the stream list
// reports them offline without a stop reason.
func TestStatsLivenessUnavailable(t *testing.T) {
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}
	failures := map[string]func(*fakeLivenessMTX){
		"paths list":   func(f *fakeLivenessMTX) { f.failPaths.Store(true) },
		"session list": func(f *fakeLivenessMTX) { f.failWebRTC.Store(true) },
	}
	for failing, fail := range failures {
		for _, url := range []string{"/api/v1/streams/" + streamA + "/stats", "/api/v1/streams/stats"} {
			t.Run(failing+" "+url, func(t *testing.T) {
				_, h := newLivenessRouteServer(t, fail)
				rec := doJSON(t, h, http.MethodGet, url, nil, admin)
				var body struct {
					Error string `json:"error"`
				}
				_ = json.Unmarshal(rec.Body.Bytes(), &body)
				if rec.Code != http.StatusServiceUnavailable || body.Error != "mtx_unavailable" {
					t.Fatalf("status = %d, body %q; want 503 mtx_unavailable", rec.Code, rec.Body.String())
				}
			})
		}
		t.Run(failing+" /api/v1/streams", func(t *testing.T) {
			_, h := newLivenessRouteServer(t, fail)
			rec := doJSON(t, h, http.MethodGet, "/api/v1/streams", nil, admin)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body %q; want 200", rec.Code, rec.Body.String())
			}
			var resp struct {
				Streams []struct {
					Path       string          `json:"path"`
					Online     bool            `json:"online"`
					StopReason json.RawMessage `json:"stop_reason"`
				} `json:"streams"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
			}
			if len(resp.Streams) != 2 {
				t.Fatalf("streams = %+v, want 2", resp.Streams)
			}
			for _, s := range resp.Streams {
				if s.Online || string(s.StopReason) != "null" {
					t.Fatalf("%s: online = %v, stop_reason = %s; want false, null", s.Path, s.Online, s.StopReason)
				}
			}
		})
	}
}

// byPath indexes a sample's observations, failing on a path seen twice.
func byPath(t *testing.T, obs []usage.PathObservation) map[string]usage.PathObservation {
	t.Helper()
	out := make(map[string]usage.PathObservation, len(obs))
	for _, o := range obs {
		if _, dup := out[o.Path]; dup {
			t.Fatalf("path %s observed twice in %+v", o.Path, obs)
		}
		out[o.Path] = o
	}
	return out
}

// Every successful sample hands the observer one observation per listed
// path: Alive is the liveness verdict after the sample, Grew the lastData
// rule (ready, known from the previous sample, counter grew).
func TestLivenessObservations(t *testing.T) {
	f, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	l := newLiveness(newMTXClient(srv.URL, ""))
	now := livenessT0
	l.now = func() time.Time { return now }
	var (
		calls int
		gotAt time.Time
		got   []usage.PathObservation
	)
	l.onSample = func(at time.Time, obs []usage.PathObservation) {
		calls++
		gotAt, got = at, obs
	}
	tick := func(at time.Duration) map[string]usage.PathObservation {
		t.Helper()
		now = livenessT0.Add(at)
		calls = 0
		l.refresh(context.Background())
		if calls != 1 || !gotAt.Equal(now) || len(got) != 2 {
			t.Fatalf("t0+%v: %d onSample calls at %v with %+v; want 1 at %v with 2 paths", at, calls, gotAt, got, now)
		}
		return byPath(t, got)
	}
	notReady := usage.PathObservation{Path: "s-2", SourceType: "rtspSession", SourceID: "r"}
	check := func(when string, obs map[string]usage.PathObservation, s1 usage.PathObservation) {
		t.Helper()
		if obs["s-1"] != s1 || obs["s-2"] != notReady {
			t.Fatalf("%s: observations = %+v, want s-1 %+v and s-2 %+v", when, obs, s1, notReady)
		}
	}
	s1 := usage.PathObservation{Path: "s-1", SourceType: "webRTCSession", SourceID: "a", Alive: true}

	check("first sample", tick(0), s1)
	f.sessions.Store(`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":20}]}`)
	grown := s1
	grown.Grew = true
	check("counter grew", tick(time.Second), grown)
	check("counter unchanged", tick(2*time.Second), s1)

	// The rule straight on observe: a not-ready path's counter rising is no
	// growth, and a newly seen path or a new publisher is not either; a ready
	// path silent for livenessSilence is not alive.
	l2 := newLiveness(nil)
	path := func(ready bool, id string, b int64) map[string]mtxPath {
		return map[string]mtxPath{"p": livenessPath(ready, "hlsSource", id, b)}
	}
	steps := []struct {
		at          time.Duration
		paths       map[string]mtxPath
		alive, grew bool
	}{
		{0, path(false, "x", 100), false, false},
		{time.Second, path(false, "x", 200), false, false},
		{2 * time.Second, path(true, "x", 300), true, true},
		{3 * time.Second, path(true, "x", 300), true, false},
		{4 * time.Second, path(true, "y", 50), true, false},
		{5 * time.Second, path(true, "y", 60), true, true},
		{9 * time.Second, path(true, "y", 60), true, false},
		{10 * time.Second, path(true, "y", 60), false, false},
	}
	for i, st := range steps {
		obs := byPath(t, l2.observe(livenessT0.Add(st.at), st.paths, map[string]int64{}))
		if o := obs["p"]; len(obs) != 1 || o.Alive != st.alive || o.Grew != st.grew || o.SourceID != st.paths["p"].Source.ID {
			t.Fatalf("step %d (t0+%v): observations = %+v, want p alive=%v grew=%v", i, st.at, obs, st.alive, st.grew)
		}
	}
}

// A failed sample, whether the paths list or a session list fails, calls
// onFailure once and onSample never.
func TestLivenessFailureCallsOnFailure(t *testing.T) {
	f, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	l := newLiveness(newMTXClient(srv.URL, ""))
	var samples, failures int
	l.onSample = func(time.Time, []usage.PathObservation) { samples++ }
	l.onFailure = func() { failures++ }
	refresh := func(when string, wantSamples, wantFailures int) {
		t.Helper()
		l.refresh(context.Background())
		if samples != wantSamples || failures != wantFailures {
			t.Fatalf("%s: onSample %d, onFailure %d; want %d, %d", when, samples, failures, wantSamples, wantFailures)
		}
	}

	f.failPaths.Store(true)
	for i := 1; i <= 3; i++ {
		refresh(fmt.Sprintf("paths list down, sample %d", i), 0, i)
	}
	f.failPaths.Store(false)
	f.failWebRTC.Store(true)
	refresh("session list down", 0, 4)
	f.failWebRTC.Store(false)
	refresh("recovered", 1, 4)
}

// The session recorder never holds up the sampling loop: with its store
// hanging and its queue full, 400 samples take well under 10 ms each, and the
// dropped ones are remembered as a gap.
func TestLivenessObserverNeverBlocks(t *testing.T) {
	_, srv := newFakeLivenessMTX(t, livenessPathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":10}]}`)
	l := newLiveness(newMTXClient(srv.URL, ""))
	block := make(chan struct{})
	fs := &fakeStore{usageBlock: block}
	rec := newSessionRecorder(fs, slog.New(slog.DiscardHandler))
	l.onSample, l.onFailure = rec.sample, rec.failed
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		close(block)
		cancel()
	})
	go rec.run(ctx)

	start := time.Now()
	for range 400 {
		l.refresh(context.Background())
	}
	if d := time.Since(start); d >= 4*time.Second {
		t.Fatalf("400 samples took %v with the recorder's store hanging, want < 4 s", d)
	}
	if !rec.missed.Load() {
		t.Fatal("missed = false after overflowing the queue, want true")
	}
	deadline := time.Now().Add(time.Second)
	for fs.sessionSnapshot().calls == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := fs.sessionSnapshot().calls; n != 1 {
		t.Fatalf("session store calls = %d, want 1 (the worker hangs in the first)", n)
	}
}

// TestLivenessPublisherSession: publisherSession gives the sample that first
// saw the path's current publisher, and live only from a fresh snapshot.
func TestLivenessPublisherSession(t *testing.T) {
	now := livenessT0
	l := newLiveness(nil)
	l.now = func() time.Time { return now }
	observe := func(at time.Time, p mtxPath, counter int64) {
		now = at
		l.observe(at, map[string]mtxPath{"s-1": p}, map[string]int64{p.Source.ID: counter})
	}
	check := func(what string, wantStart time.Time, wantLive bool) {
		t.Helper()
		start, live := l.publisherSession("s-1")
		if !start.Equal(wantStart) || live != wantLive {
			t.Fatalf("%s: session = %v live=%v, want %v live=%v", what, start, live, wantStart, wantLive)
		}
	}

	if start, live := l.publisherSession("s-1"); !start.IsZero() || live {
		t.Fatalf("unknown path: session = %v live=%v, want zero, false", start, live)
	}
	observe(livenessT0, livenessPath(true, "webRTCSession", "a", 0), 100)
	check("first publisher", livenessT0, true)
	observe(livenessT0.Add(time.Second), livenessPath(true, "webRTCSession", "a", 0), 200)
	check("same publisher", livenessT0, true)

	// Alive by its counter (3.5 s < livenessSilence) but the snapshot is older
	// than livenessStaleAfter.
	now = livenessT0.Add(4500 * time.Millisecond)
	check("stale snapshot", livenessT0, false)

	observe(livenessT0.Add(5*time.Second), livenessPath(true, "webRTCSession", "b", 0), 50)
	check("new publisher id", livenessT0.Add(5*time.Second), true)
	observe(livenessT0.Add(6*time.Second), livenessPath(false, "", "", 0), 0)
	observe(livenessT0.Add(7*time.Second), livenessPath(true, "webRTCSession", "b", 0), 60)
	check("ready again", livenessT0.Add(7*time.Second), true)
}

// A publisher whose session exists but sends nothing (a stalled weak source)
// is still publishing: the path is ready in a fresh sample, alive or not.
func TestLivenessPublishing(t *testing.T) {
	now := livenessT0
	l := newLiveness(nil)
	l.now = func() time.Time { return now }
	paths := map[string]mtxPath{"s-1": livenessPath(true, "webRTCSession", "a", 6340)}
	sessions := map[string]int64{"a": 8195}

	l.observe(livenessT0, paths, sessions)
	now = livenessT0.Add(10 * time.Second) // counter frozen for 10 s
	l.observe(now, paths, sessions)
	if l.aliveAt(now)["s-1"] {
		t.Fatal("frozen counter: alive = true, want false")
	}
	if !l.publishing("s-1") {
		t.Fatal("ready path in a fresh sample: publishing = false, want true")
	}
	if l.publishing("s-2") {
		t.Fatal("unknown path: publishing = true, want false")
	}

	sampled := now
	now = sampled.Add(livenessStaleAfter + time.Millisecond)
	if l.publishing("s-1") {
		t.Fatal("stale sample: publishing = true, want false")
	}

	now = sampled.Add(time.Second)
	l.observe(now, map[string]mtxPath{"s-1": livenessPath(false, "", "", 0)}, map[string]int64{})
	if l.publishing("s-1") {
		t.Fatal("path not ready: publishing = true, want false")
	}
}

// publisherSince gives the session start of a publishing path: MediaMTX's
// readyTime, else the sample that first saw the publisher.
func TestLivenessPublisherSince(t *testing.T) {
	now := livenessT0
	l := newLiveness(nil)
	l.now = func() time.Time { return now }
	ready := livenessT0.Add(-90 * time.Second)
	withReady := livenessPath(true, "rtspSession", "", 100)
	rt := ready.Format(time.RFC3339Nano)
	withReady.ReadyTime = &rt

	l.observe(livenessT0, map[string]mtxPath{"s-1": withReady, "s-2": livenessPath(true, "rtspSession", "", 5)}, map[string]int64{})
	if since, ok, _ := l.publisherSince("s-1"); !ok || !since.Equal(ready) {
		t.Fatalf("readyTime: since %v publishing %v, want %v, true", since, ok, ready)
	}
	if since, ok, _ := l.publisherSince("s-2"); !ok || !since.Equal(livenessT0) {
		t.Fatalf("no readyTime: since %v publishing %v, want %v, true", since, ok, livenessT0)
	}
	if _, ok, fresh := l.publisherSince("s-3"); ok || !fresh {
		t.Fatalf("unknown path: publishing %v fresh %v, want false, true", ok, fresh)
	}
	now = livenessT0.Add(livenessStaleAfter + time.Millisecond)
	if _, ok, fresh := l.publisherSince("s-1"); ok || fresh {
		t.Fatalf("stale sample: publishing %v fresh %v, want false, false", ok, fresh)
	}
}
