package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBitrateTracker(t *testing.T) {
	now := time.Date(2026, 7, 24, 12, 0, 0, 0, time.UTC)
	tr := newBitrateTracker()
	tr.now = func() time.Time { return now }

	// First sample: no previous point, no rate.
	if got := tr.sample("s-1", 1_000_000); got != nil {
		t.Fatalf("first sample: got %v, want nil", *got)
	}

	// +1 MB over 8 s = 1e6*8 bits / 1000 / 8 s = 1000 kbps.
	now = now.Add(8 * time.Second)
	got := tr.sample("s-1", 2_000_000)
	if got == nil {
		t.Fatal("second sample: got nil, want a rate")
	}
	if math.Abs(*got-1000) > 0.001 {
		t.Fatalf("second sample: got %v kbps, want 1000", *got)
	}

	// Independent per path.
	if got := tr.sample("s-2", 500); got != nil {
		t.Fatalf("other path first sample: got %v, want nil", *got)
	}

	// Counter reset (publisher reconnected) -> nil, then rates resume.
	now = now.Add(5 * time.Second)
	if got := tr.sample("s-1", 100); got != nil {
		t.Fatalf("counter reset: got %v, want nil", *got)
	}
	now = now.Add(4 * time.Second)
	got = tr.sample("s-1", 100_100)
	if got == nil {
		t.Fatal("after reset: got nil, want a rate")
	}
	if math.Abs(*got-200) > 0.001 { // 100000 B * 8 / 1000 / 4 s
		t.Fatalf("after reset: got %v kbps, want 200", *got)
	}

	// Non-advancing clock -> nil (no division by zero).
	if got := tr.sample("s-1", 200_000); got != nil {
		t.Fatalf("zero interval: got %v, want nil", *got)
	}

	// reset drops the sample: the next call behaves like the first.
	now = now.Add(5 * time.Second)
	tr.reset("s-1")
	if got := tr.sample("s-1", 300_000); got != nil {
		t.Fatalf("after reset(): got %v, want nil", *got)
	}
}

func TestParseVideoProbe(t *testing.T) {
	cases := []struct {
		name    string
		out     string
		want    videoProbe
		wantErr bool
	}{
		// Real outputs of the runtime image's ffprobe 9.1 against MediaMTX
		// 1.22.1 (ffmpeg testsrc). The variable-rate ones pass irregular
		// timestamps through at about 13 frames a second (40 packets in 3 s):
		// libx264 reports 60/1 and 30/1 on most runs, libvpx 30/1 and 0/0.
		{"real 720p30", `{
    "streams": [
        {
            "width": 1280,
            "height": 720,
            "r_frame_rate": "30/1",
            "avg_frame_rate": "30/1"
        }
    ]
}
`, videoProbe{1280, 720, 30}, false},
		{"real 1080p59.94", `{"streams":[{"width":1920,"height":1080,"r_frame_rate":"60000/1001","avg_frame_rate":"60000/1001"}]}`,
			videoProbe{1920, 1080, 60000.0 / 1001}, false},
		{"real variable rate, libx264", `{"streams":[{"width":756,"height":378,"r_frame_rate":"60/1","avg_frame_rate":"30/1"}]}`,
			videoProbe{756, 378, 30}, false},
		{"real variable rate, libvpx", `{"streams":[{"width":756,"height":378,"r_frame_rate":"30/1","avg_frame_rate":"0/0"}]}`,
			videoProbe{756, 378, 30}, false},

		{"avg_frame_rate before r_frame_rate", `{"streams":[{"width":1920,"height":1080,"r_frame_rate":"30/1","avg_frame_rate":"2997/100"}]}`,
			videoProbe{1920, 1080, 29.97}, false},
		{"r_frame_rate is the time base", `{"streams":[{"width":1280,"height":720,"r_frame_rate":"90000/1","avg_frame_rate":"30/1"}]}`,
			videoProbe{1280, 720, 30}, false},
		{"avg_frame_rate is the time base", `{"streams":[{"width":1280,"height":720,"r_frame_rate":"25/1","avg_frame_rate":"90000/1"}]}`,
			videoProbe{1280, 720, 25}, false},
		{"both 0/0", `{"streams":[{"width":1280,"height":720,"r_frame_rate":"0/0","avg_frame_rate":"0/0"}]}`,
			videoProbe{1280, 720, 0}, false},
		{"both out of range", `{"streams":[{"width":1280,"height":720,"r_frame_rate":"1000/1","avg_frame_rate":"1/2"}]}`,
			videoProbe{1280, 720, 0}, false},
		{"bounds are inclusive: 120", `{"streams":[{"width":640,"height":480,"r_frame_rate":"30/1","avg_frame_rate":"120/1"}]}`,
			videoProbe{640, 480, 120}, false},
		{"bounds are inclusive: 1", `{"streams":[{"width":640,"height":480,"r_frame_rate":"1/1","avg_frame_rate":"121/1"}]}`,
			videoProbe{640, 480, 1}, false},
		{"zero denominator, text", `{"streams":[{"width":640,"height":480,"r_frame_rate":"30/0","avg_frame_rate":"N/A"}]}`,
			videoProbe{640, 480, 0}, false},
		{"negative rates", `{"streams":[{"width":640,"height":480,"r_frame_rate":"-30/1","avg_frame_rate":"30/-1"}]}`,
			videoProbe{640, 480, 0}, false},
		{"rate without a slash", `{"streams":[{"width":640,"height":480,"r_frame_rate":"30","avg_frame_rate":""}]}`,
			videoProbe{640, 480, 0}, false},
		{"rates missing", `{"streams":[{"width":640,"height":480}]}`,
			videoProbe{640, 480, 0}, false},
		{"odd size", `{"streams":[{"width":1079,"height":1917,"r_frame_rate":"15/1","avg_frame_rate":"15/1"}]}`,
			videoProbe{1079, 1917, 15}, false},
		// Rotation (display matrix or the rotate tag) is ignored: the size before
		// rotation is kept, as the resolution field always reported it.
		{"rotation metadata", `{"programs":[],"stream_groups":[],"streams":[{"width":1080,"height":1920,"r_frame_rate":"30/1","avg_frame_rate":"30/1",
			"tags":{"rotate":"90"},"side_data_list":[{"side_data_type":"Display Matrix","rotation":-90}]}]}`,
			videoProbe{1080, 1920, 30}, false},
		{"only the first stream", `{"streams":[{"width":1280,"height":720,"r_frame_rate":"25/1"},{"width":320,"height":240,"r_frame_rate":"5/1"}]}`,
			videoProbe{1280, 720, 25}, false},

		{"height missing", `{"streams":[{"width":1920,"r_frame_rate":"30/1"}]}`, videoProbe{}, true},
		{"width missing", `{"streams":[{"height":1080,"r_frame_rate":"30/1"}]}`, videoProbe{}, true},
		{"zero size", `{"streams":[{"width":0,"height":0,"r_frame_rate":"30/1"}]}`, videoProbe{}, true},
		{"negative size", `{"streams":[{"width":-1280,"height":720,"r_frame_rate":"30/1"}]}`, videoProbe{}, true},
		{"no video stream", `{"streams":[]}`, videoProbe{}, true},
		{"empty object", `{}`, videoProbe{}, true},
		{"empty output", ``, videoProbe{}, true},
		{"old csv output", "1280,720\n", videoProbe{}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := parseVideoProbe([]byte(c.out))
			if c.wantErr {
				if err == nil {
					t.Fatalf("got %+v, want an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("error %v, want %+v", err, c.want)
			}
			if got.Width != c.want.Width || got.Height != c.want.Height || math.Abs(got.Fps-c.want.Fps) > 0.01 {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// probeSettled reports whether the cache holds a finished probe of path.
// fixedSource is a getAsync source that always gives u.
func fixedSource(u string) func() string { return func() string { return u } }

func probeSettled(c *probeCache, path string) bool {
	c.mu.Lock()
	e := c.entries[path]
	c.mu.Unlock()
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.at.IsZero() && !e.probing
}

func TestProbeCacheKeepsSizeAndFrameRate(t *testing.T) {
	want := videoProbe{Width: 1920, Height: 1080, Fps: 30}
	c := newProbeCache()
	c.probe = func(string) (videoProbe, error) { return want, nil }
	if got := c.getAsync("s-1", fixedSource("rtsp://mediamtx:8554/s-1")); got != (videoProbe{}) {
		t.Fatalf("first read = %+v, want zero (nothing probed yet)", got)
	}
	waitUntil(t, "probe result cached", func() bool { return c.getAsync("s-1", fixedSource("rtsp://mediamtx:8554/s-1")) == want })

	failing := newProbeCache()
	failing.probe = func(string) (videoProbe, error) { return videoProbe{}, errors.New("ffprobe: exit status 1") }
	failing.getAsync("s-1", fixedSource("rtsp://mediamtx:8554/s-1"))
	waitUntil(t, "failed probe settled", func() bool { return probeSettled(failing, "s-1") })
	if got := failing.getAsync("s-1", fixedSource("rtsp://mediamtx:8554/s-1")); got != (videoProbe{}) {
		t.Fatalf("after a failed probe = %+v, want zero", got)
	}
}

// TestProbeCacheStartsOneProbePerStream: concurrent reads of the same streams
// return at once, while the probes run, and start one probe per stream; reads
// within the cache period start none.
func TestProbeCacheStartsOneProbePerStream(t *testing.T) {
	const readers, streams = 30, probeMaxConcurrent + 2
	var mu sync.Mutex
	calls := map[string]int{}
	release := make(chan struct{})
	c := newProbeCache()
	c.probe = func(u string) (videoProbe, error) {
		mu.Lock()
		calls[u]++
		mu.Unlock()
		<-release
		return videoProbe{Width: 1280, Height: 720, Fps: 30}, nil
	}
	url := func(j int) string { return fmt.Sprintf("rtsp://mediamtx:8554/s-%d", j) }

	var wg sync.WaitGroup
	for range readers {
		for j := range streams {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if got := c.getAsync(fmt.Sprintf("s-%d", j), fixedSource(url(j))); got != (videoProbe{}) {
					t.Errorf("read while probing = %+v, want zero", got)
				}
			}()
		}
	}
	wg.Wait() // every read returned with every probe still blocked
	close(release)
	for j := range streams {
		waitUntil(t, "probe of "+url(j), func() bool { return probeSettled(c, fmt.Sprintf("s-%d", j)) })
	}
	for j := range streams {
		if got := c.getAsync(fmt.Sprintf("s-%d", j), fixedSource(url(j))); got.Width != 1280 {
			t.Fatalf("s-%d after the probe = %+v", j, got)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != streams {
		t.Fatalf("probed %d streams, want %d: %v", len(calls), streams, calls)
	}
	for u, n := range calls {
		if n != 1 {
			t.Fatalf("%s probed %d times, want once", u, n)
		}
	}
}

// TestProbeCacheBoundsConcurrentProbes: at most probeMaxConcurrent ffprobe
// runs at a time; the rest wait for a slot and run afterwards.
func TestProbeCacheBoundsConcurrentProbes(t *testing.T) {
	const streams = probeMaxConcurrent * 3
	var inFlight, peak atomic.Int32
	started := make(chan struct{}, streams)
	release := make(chan struct{})
	c := newProbeCache()
	c.probe = func(string) (videoProbe, error) {
		n := inFlight.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		started <- struct{}{}
		<-release
		inFlight.Add(-1)
		return videoProbe{Width: 640, Height: 480, Fps: 25}, nil
	}
	for j := range streams {
		c.getAsync(fmt.Sprintf("s-%d", j), fixedSource(fmt.Sprintf("rtsp://mediamtx:8554/s-%d", j)))
	}
	for i := range probeMaxConcurrent {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("%d probes started, want %d", i, probeMaxConcurrent)
		}
	}
	select {
	case <-started:
		t.Fatalf("probe %d started while %d were running", probeMaxConcurrent+1, probeMaxConcurrent)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	for j := range streams {
		waitUntil(t, fmt.Sprintf("probe of s-%d", j), func() bool { return probeSettled(c, fmt.Sprintf("s-%d", j)) })
	}
	if p := peak.Load(); p != probeMaxConcurrent {
		t.Fatalf("peak concurrent probes = %d, want %d", p, probeMaxConcurrent)
	}
}

func TestVideoFieldsOnlyForALiveAccessibleStream(t *testing.T) {
	known := videoProbe{Width: 1920, Height: 1080, Fps: 30}
	w, h, fps := videoFields(true, true, known)
	if w == nil || h == nil || fps == nil || *w != 1920 || *h != 1080 || *fps != 30 {
		t.Fatalf("live, accessible, known = %v %v %v", w, h, fps)
	}
	// Size known, frame rate not.
	w, h, fps = videoFields(true, true, videoProbe{Width: 756, Height: 378})
	if w == nil || h == nil || *w != 756 || *h != 378 || fps != nil {
		t.Fatalf("live, accessible, size only = %v %v %v", w, h, fps)
	}
	for _, c := range []struct {
		name               string
		online, accessible bool
		v                  videoProbe
	}{
		{"live, accessible, not probed", true, true, videoProbe{}},
		{"offline", false, true, known},
		{"not accessible", true, false, known},
		{"offline, not accessible", false, false, known},
	} {
		if w, h, fps := videoFields(c.online, c.accessible, c.v); w != nil || h != nil || fps != nil {
			t.Fatalf("%s = %v %v %v, want three nil", c.name, w, h, fps)
		}
	}
}

// TestStreamStatsBodyKeepsShape: the stats body keeps its keys, their order
// and the resolution string; fps comes last.
func TestStreamStatsBodyKeepsShape(t *testing.T) {
	s := &server{cfg: testConfig(), bitrate: newBitrateTracker(), probes: newProbeCache()}
	tick := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	s.bitrate.now = func() time.Time { tick = tick.Add(time.Second); return tick }
	s.probes.probe = func(string) (videoProbe, error) { return videoProbe{Width: 1280, Height: 720, Fps: 30}, nil }
	p := mtxPath{Ready: true, Tracks: []string{"H264"}}
	s.streamStatsBody("s-1", p, true, true)
	waitUntil(t, "probe cached", func() bool { return probeSettled(s.probes, "s-1") })

	b, err := json.Marshal(s.streamStatsBody("s-1", p, true, true))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"online":true,"uptime_seconds":null,"bitrate_kbps":0,"resolution":"1280x720","viewers":0,"tracks":["H264"],"fps":30}`
	if string(b) != want {
		t.Fatalf("body = %s\nwant   %s", b, want)
	}

	s.probes.probe = func(string) (videoProbe, error) { return videoProbe{Width: 1280, Height: 720}, nil }
	s.streamStatsBody("s-2", p, true, true)
	waitUntil(t, "probe cached", func() bool { return probeSettled(s.probes, "s-2") })
	b, _ = json.Marshal(s.streamStatsBody("s-2", p, true, true))
	if !strings.Contains(string(b), `"resolution":"1280x720","viewers":0,"tracks":["H264"],"fps":null}`) {
		t.Fatalf("body without a frame rate = %s", b)
	}
	b, _ = json.Marshal(s.streamStatsBody("s-3", p, true, false))
	if string(b) != `{"online":false,"uptime_seconds":null,"bitrate_kbps":null,"resolution":null,"viewers":null,"tracks":null,"fps":null}` {
		t.Fatalf("offline body = %s", b)
	}
	if probeRequested(s.probes, "s-3") {
		t.Fatal("offline stream was probed")
	}
}

// probeIdle reports whether the cache has an entry for path with no probe in
// flight or queued.
func probeIdle(c *probeCache, path string) bool {
	c.mu.Lock()
	e := c.entries[path]
	c.mu.Unlock()
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return !e.probing
}

// TestProbeCacheSkipsAStreamNoLongerLive: a probe that waited for a slot does
// not run when its stream is no longer live and caches nothing; the next read
// while the stream is live probes it.
func TestProbeCacheSkipsAStreamNoLongerLive(t *testing.T) {
	var mu sync.Mutex
	live := map[string]bool{}
	calls := map[string]int{}
	setLive := func(path string, v bool) { mu.Lock(); live[path] = v; mu.Unlock() }
	started := make(chan struct{}, probeMaxConcurrent+1)
	release := make(chan struct{})
	c := newProbeCache()
	c.session = func(path string) (time.Time, bool) { mu.Lock(); defer mu.Unlock(); return time.Time{}, live[path] }
	c.probe = func(u string) (videoProbe, error) {
		mu.Lock()
		calls[u]++
		mu.Unlock()
		started <- struct{}{}
		<-release
		return videoProbe{Width: 640, Height: 480, Fps: 25}, nil
	}
	url := func(path string) string { return "rtsp://mediamtx:8554/" + path }

	for j := range probeMaxConcurrent {
		p := fmt.Sprintf("s-%d", j)
		setLive(p, true)
		c.getAsync(p, fixedSource(url(p)))
	}
	for i := range probeMaxConcurrent {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("%d probes started, want %d", i, probeMaxConcurrent)
		}
	}
	setLive("s-late", true)
	c.getAsync("s-late", fixedSource(url("s-late"))) // queued behind the busy slots
	setLive("s-late", false)
	close(release)

	for j := range probeMaxConcurrent {
		waitUntil(t, fmt.Sprintf("probe of s-%d", j), func() bool { return probeSettled(c, fmt.Sprintf("s-%d", j)) })
	}
	waitUntil(t, "queued probe of s-late given up", func() bool { return probeIdle(c, "s-late") })
	mu.Lock()
	n := calls[url("s-late")]
	mu.Unlock()
	if n != 0 {
		t.Fatalf("s-late probed %d times after it went offline, want 0", n)
	}
	c.mu.Lock()
	e := c.entries["s-late"]
	c.mu.Unlock()
	e.mu.Lock()
	cached, at := e.v, e.at
	e.mu.Unlock()
	if cached != (videoProbe{}) || !at.IsZero() {
		t.Fatalf("skipped probe cached %+v at %v, want nothing", cached, at)
	}

	setLive("s-late", true)
	c.getAsync("s-late", fixedSource(url("s-late")))
	waitUntil(t, "probe of s-late once live", func() bool { return probeSettled(c, "s-late") })
	if got := c.getAsync("s-late", fixedSource(url("s-late"))); got != (videoProbe{Width: 640, Height: 480, Fps: 25}) {
		t.Fatalf("s-late after the probe = %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls[url("s-late")] != 1 {
		t.Fatalf("s-late probed %d times, want once", calls[url("s-late")])
	}
}

// TestProbeCacheDropsAnEarlierPublishersProbe: once the publisher session of
// a path changes, its cached probe no longer counts: the stats show null and
// one new probe runs; the next stats carry its values.
func TestProbeCacheDropsAnEarlierPublishersProbe(t *testing.T) {
	var mu sync.Mutex
	session := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	answer := videoProbe{Width: 756, Height: 378, Fps: 15}
	calls := 0
	s := &server{cfg: testConfig(), bitrate: newBitrateTracker(), probes: newProbeCache()}
	s.probes.session = func(string) (time.Time, bool) { mu.Lock(); defer mu.Unlock(); return session, true }
	s.probes.probe = func(string) (videoProbe, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return answer, nil
	}
	p := mtxPath{Ready: true, Tracks: []string{"H264"}}
	stats := func() string {
		t.Helper()
		b, err := json.Marshal(s.streamStatsBody("s-x", p, true, true))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return "resolution=" + string(m["resolution"]) + " fps=" + string(m["fps"])
	}

	stats()
	waitUntil(t, "first probe", func() bool { return probeSettled(s.probes, "s-x") })
	if got := stats(); got != `resolution="756x378" fps=15` {
		t.Fatalf("first session: %s", got)
	}

	mu.Lock()
	session = session.Add(40 * time.Second) // reconnect within probeOKTTL
	answer = videoProbe{Width: 1920, Height: 1080, Fps: 60}
	mu.Unlock()
	if got := stats(); got != "resolution=null fps=null" {
		t.Fatalf("after the reconnect: %s, want nulls", got)
	}
	waitUntil(t, "probe of the new session", func() bool { return probeSettled(s.probes, "s-x") })
	if got := stats(); got != `resolution="1920x1080" fps=60` {
		t.Fatalf("new session: %s", got)
	}
	stats()
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("probes = %d, want 2 (one per session)", calls)
	}
}
