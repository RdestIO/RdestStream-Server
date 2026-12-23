package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/config"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/usage"
)

const (
	usageInstall = "0f1e2d3c-4b5a-4697-8877-665544332211"
	usageTeam    = "22222222-2222-2222-2222-222222222222"
)

func warsawLocation(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Warsaw")
	if err != nil {
		t.Fatalf("load Europe/Warsaw: %v", err)
	}
	return loc
}

// newUsageServer builds a server with statistics on (STATS_TZ
// Europe/Warsaw). Fill fs before calling it: the server's goroutines share it.
func newUsageServer(t *testing.T, fs *fakeStore, opts ...func(*config.Config)) (*server, http.Handler) {
	t.Helper()
	cfg := testConfig()
	cfg.StatsLocation = warsawLocation(t)
	for _, o := range opts {
		o(cfg)
	}
	s, h := newServer(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { s.stopKicks(context.Background()) })
	return s, h
}

// withAPK serves apk as version 1.2.3 (the file has no manifest, so code 0).
func withAPK(apk string) func(*config.Config) {
	return func(c *config.Config) {
		c.APKPath = apk
		c.AppVersion = "1.2.3"
	}
}

func writeTestAPK(t *testing.T) string {
	t.Helper()
	apk := t.TempDir() + "/app.apk"
	if err := os.WriteFile(apk, []byte("PK\x03\x04dummy-apk-bytes"), 0o644); err != nil {
		t.Fatalf("write apk: %v", err)
	}
	return apk
}

// writeManifestAPK writes an APK whose manifest declares versionName name and
// versionCode code.
func writeManifestAPK(t *testing.T, name string, code uint32) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("AndroidManifest.xml")
	if err != nil {
		t.Fatalf("zip: %v", err)
	}
	if _, err := f.Write(buildAXML("manifest", []fixtureAttr{
		intAttr("versionCode", axmlAttrTypeIntDec, code),
		strAttr("versionName", name),
	})); err != nil {
		t.Fatalf("zip: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip: %v", err)
	}
	apk := t.TempDir() + "/app.apk"
	if err := os.WriteFile(apk, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write apk: %v", err)
	}
	return apk
}

// appHeaders are the six identification headers of app 1.11.0.
func appHeaders(installID string) map[string]string {
	return map[string]string{
		"X-Rdest-App-Version":      "1.11.0",
		"X-Rdest-App-Version-Code": "41",
		"X-Rdest-Install-Id":       installID,
		"X-Rdest-Android-Sdk":      "30",
		"X-Rdest-Android-Release":  "11",
		"X-Rdest-Device-Model":     "Cat S62 Pro",
	}
}

// appInfo is what appHeaders(installID) parses to.
func appInfo(installID string) usage.AppInfo {
	return usage.AppInfo{
		InstallID: installID, AppVersion: "1.11.0", AppVersionCode: 41,
		AndroidSDK: 30, AndroidRelease: "11", DeviceModel: "Cat S62 Pro",
	}
}

func withBearer(headers map[string]string, token string) map[string]string {
	out := maps.Clone(headers)
	if out == nil {
		out = map[string]string{}
	}
	out["Authorization"] = "Bearer " + token
	return out
}

// waitUsage queues a marker on the server's usage writer and waits up to
// 2 s for it to run; jobs run one at a time in order, so every job queued
// before it has finished.
func waitUsage(t *testing.T, srv *server) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	done := make(chan struct{})
	marker := func(context.Context) error { close(done); return nil }
	for !srv.usageWriter.submit("test marker", marker) {
		if time.Now().After(deadline) {
			t.Fatal("usage queue still full after 2 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case <-done:
	case <-time.After(time.Until(deadline)):
		t.Fatal("queued usage writes did not finish within 2 s")
	}
}

// checkToday fails unless day is the Warsaw date at some point between
// before and now.
func checkToday(t *testing.T, day, before time.Time) {
	t.Helper()
	loc := warsawLocation(t)
	if from, to := usage.DayOf(before, loc), usage.DayOf(time.Now(), loc); !day.Equal(from) && !day.Equal(to) {
		t.Fatalf("Day = %v, want %v (Warsaw today)", day, to)
	}
}

func TestAppUsageRecordsActivity(t *testing.T) {
	fs := &fakeStore{}
	srv, h := newUsageServer(t, fs)
	before := time.Now()

	for i := 1; i <= 2; i++ {
		rec := doJSON(t, h, http.MethodGet, "/api/v1/app", nil, appHeaders(usageInstall))
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200", i, rec.Code)
		}
		waitUsage(t, srv)
		u := fs.usageSnapshot()
		if u.activityCalls != 1 || len(u.activity) != 1 {
			t.Fatalf("request %d: %d UpsertAppActivity calls, %d rows; want 1 and 1", i, u.activityCalls, len(u.activity))
		}
		got := u.activity[0]
		checkToday(t, got.Day, before)
		if got.Info != appInfo(usageInstall) || got.Paired || got.TeamID != "" {
			t.Fatalf("activity = %+v, want header fields, unpaired, no team", got)
		}
		if u.deviceInfoCalls != 0 {
			t.Fatalf("SetDeviceAppInfo calls = %d without a device token, want 0", u.deviceInfoCalls)
		}
	}
}

func TestAppUsageNeedsInstallID(t *testing.T) {
	fs := &fakeStore{stateFound: true, stateRef: store.DeviceRef{StreamPath: "s-aaa111", TeamID: strPtr(usageTeam)}}
	srv, h := newUsageServer(t, fs)
	headers := appHeaders(usageInstall)
	delete(headers, "X-Rdest-Install-Id")

	if rec := doJSON(t, h, http.MethodGet, "/api/v1/app", nil, headers); rec.Code != http.StatusOK {
		t.Fatalf("app: status = %d, want 200", rec.Code)
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil, withBearer(headers, strings.Repeat("a", 48))); rec.Code != http.StatusOK {
		t.Fatalf("state: status = %d, want 200", rec.Code)
	}
	waitUsage(t, srv)
	if u := fs.usageSnapshot(); u.calls() != 0 {
		t.Fatalf("statistics calls = %d (%+v), want none without an install id", u.calls(), u)
	}
}

func TestAppUsagePairedAndTeam(t *testing.T) {
	tok := strings.Repeat("a", 48)
	fs := &fakeStore{stateFound: true, stateRef: store.DeviceRef{StreamPath: "s-aaa111", TeamID: strPtr(usageTeam)}}
	srv, h := newUsageServer(t, fs)

	for i := 1; i <= 2; i++ {
		rec := doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil, withBearer(appHeaders(usageInstall), tok))
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: status = %d, want 200", i, rec.Code)
		}
		waitUsage(t, srv)
		u := fs.usageSnapshot()
		if u.activityCalls != 1 || len(u.activity) != 1 {
			t.Fatalf("request %d: %d UpsertAppActivity calls, %d rows; want 1 and 1", i, u.activityCalls, len(u.activity))
		}
		if a := u.activity[0]; !a.Paired || a.TeamID != usageTeam || a.Info != appInfo(usageInstall) {
			t.Fatalf("activity = %+v, want paired, team %s, header fields", a, usageTeam)
		}
		if u.deviceInfoCalls != 1 || u.deviceInfos[auth.HashToken(tok)] != appInfo(usageInstall) {
			t.Fatalf("request %d: %d SetDeviceAppInfo calls, infos %+v; want 1 call with the header fields under the token hash",
				i, u.deviceInfoCalls, u.deviceInfos)
		}
	}
}

// Each handler that resolves a device token marks the request as paired,
// with the team of the token's stream; a request whose token is not
// resolved is recorded unpaired.
func TestAppUsageDeviceMarks(t *testing.T) {
	tok := strings.Repeat("m", 48)
	stream := store.Stream{ID: "id-m", Name: "Desk 1", Path: "s-mmm111", PublishUser: "s-mmm111", PublishPass: "PW", TeamID: strPtr(usageTeam)}
	cases := []struct {
		name, method, path string
		body               any
		edit               func(*fakeStore)
		status             int
		paired             bool
	}{
		{"config", http.MethodGet, "/api/v1/devices/me/config", nil, nil, http.StatusOK, true},
		{"stopped", http.MethodPost, "/api/v1/devices/me/stopped",
			map[string]any{"reason": "device_stop", "elapsed_ms": 0}, nil, http.StatusNoContent, true},
		// deviceFromToken; the request stops at validation, so the fake's
		// stream maps (read by the reconciler goroutine) are not written.
		{"recording without enabled", http.MethodPut, "/api/v1/devices/me/recording",
			map[string]any{}, nil, http.StatusBadRequest, true},
		{"stopped, report too old for a token lookup", http.MethodPost, "/api/v1/devices/me/stopped",
			map[string]any{"reason": "device_stop", "elapsed_ms": 600001}, nil, http.StatusNoContent, false},
		{"state, unknown token", http.MethodGet, "/api/v1/devices/me/state", nil,
			func(f *fakeStore) { f.stateFound = false }, http.StatusUnauthorized, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeStore{
				touchStream:   stream,
				touchFound:    true,
				stateFound:    true,
				stateRef:      store.DeviceRef{StreamPath: stream.Path, TeamID: stream.TeamID},
				stopFound:     true,
				stopRef:       store.DeviceRef{StreamPath: stream.Path, TeamID: stream.TeamID},
				devicesByHash: map[string]store.DeviceAuth{auth.HashToken(tok): {DeviceID: "dev-m", DeviceName: "Pixel", Stream: stream}},
				streamByPath:  map[string]store.Stream{stream.Path: stream},
			}
			if tc.edit != nil {
				tc.edit(fs)
			}
			srv, h := newUsageServer(t, fs)
			rec := doJSON(t, h, tc.method, tc.path, tc.body, withBearer(appHeaders(usageInstall), tok))
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.status, rec.Body.String())
			}
			waitUsage(t, srv)
			u := fs.usageSnapshot()
			if len(u.activity) != 1 {
				t.Fatalf("activity rows = %d, want 1", len(u.activity))
			}
			a := u.activity[0]
			if tc.paired {
				if !a.Paired || a.TeamID != usageTeam {
					t.Fatalf("activity = %+v, want paired with team %s", a, usageTeam)
				}
				if u.deviceInfoCalls != 1 || u.deviceInfos[auth.HashToken(tok)] != appInfo(usageInstall) {
					t.Fatalf("%d SetDeviceAppInfo calls, infos %+v; want 1 under the token hash", u.deviceInfoCalls, u.deviceInfos)
				}
				return
			}
			if a.Paired || a.TeamID != "" {
				t.Fatalf("activity = %+v, want unpaired without a team", a)
			}
			if u.deviceInfoCalls != 0 {
				t.Fatalf("SetDeviceAppInfo calls = %d, want 0", u.deviceInfoCalls)
			}
		})
	}
}

func TestAppUsagePairBindsDevice(t *testing.T) {
	fs := &fakeStore{redeemStream: store.Stream{ID: "id1", Name: "Desk 1", Path: "s-ppp111", PublishUser: "s-ppp111", PublishPass: "PW"}}
	srv, h := newUsageServer(t, fs)

	rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair",
		map[string]string{"pin": "483920", "device_name": "Pixel"}, appHeaders(usageInstall))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", rec.Code, rec.Body.String())
	}
	var resp struct {
		DeviceToken string `json:"device_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.DeviceToken == "" {
		t.Fatalf("pair response %q: err=%v", rec.Body.String(), err)
	}
	waitUsage(t, srv)
	u := fs.usageSnapshot()
	if u.deviceInfoCalls != 1 || u.deviceInfos[auth.HashToken(resp.DeviceToken)] != appInfo(usageInstall) {
		t.Fatalf("%d SetDeviceAppInfo calls, infos %+v; want 1 under the new token's hash", u.deviceInfoCalls, u.deviceInfos)
	}
	if len(u.activity) != 1 || u.activity[0].Paired || u.activity[0].TeamID != "" {
		t.Fatalf("activity = %+v, want one unpaired row without a team", u.activity)
	}
}

func TestAppUsageInvalidHeaderSkipped(t *testing.T) {
	fs := &fakeStore{}
	srv, h := newUsageServer(t, fs)
	headers := appHeaders(usageInstall)
	headers["X-Rdest-Device-Model"] = strings.Repeat("M", 65)

	if rec := doJSON(t, h, http.MethodGet, "/api/v1/app", nil, headers); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	waitUsage(t, srv)
	u := fs.usageSnapshot()
	want := appInfo(usageInstall)
	want.DeviceModel = ""
	if len(u.activity) != 1 || u.activity[0].Info != want {
		t.Fatalf("activity = %+v, want one row with %+v", u.activity, want)
	}
}

// A failing statistics write leaves the answer as it is without statistics
// and releases the throttle, so the next request tries again.
func TestAppUsageWriteErrorIgnored(t *testing.T) {
	tok := strings.Repeat("e", 48)
	newFS := func(err error) *fakeStore {
		return &fakeStore{
			stateFound: true,
			stateRef:   store.DeviceRef{StreamPath: "s-eee111", TeamID: strPtr(usageTeam)},
			usageErr:   err,
		}
	}
	headers := withBearer(appHeaders(usageInstall), tok)
	plain := doJSON(t, newTestServer(newFS(nil)), http.MethodGet, "/api/v1/devices/me/state", nil, headers)

	fs := newFS(errors.New("database is down"))
	srv, h := newUsageServer(t, fs)
	for i := 1; i <= 2; i++ {
		rec := doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil, headers)
		if rec.Code != http.StatusOK || rec.Body.String() != plain.Body.String() || !reflect.DeepEqual(rec.Header(), plain.Header()) {
			t.Fatalf("request %d: %d %v %q, want %d %v %q", i, rec.Code, rec.Header(), rec.Body.String(),
				plain.Code, plain.Header(), plain.Body.String())
		}
		waitUsage(t, srv)
		u := fs.usageSnapshot()
		if u.activityCalls != i || u.deviceInfoCalls != i {
			t.Fatalf("request %d: UpsertAppActivity calls = %d, SetDeviceAppInfo calls = %d; want %d each",
				i, u.activityCalls, u.deviceInfoCalls, i)
		}
	}
}

// A write dropped for a full queue releases the throttle like a failed one.
func TestAppUsageDroppedWriteRetried(t *testing.T) {
	tok := strings.Repeat("d", 48)
	fs := &fakeStore{stateFound: true, stateRef: store.DeviceRef{StreamPath: "s-ddd111", TeamID: strPtr(usageTeam)}}
	srv, h := newUsageServer(t, fs)
	srv.usageWriter = newAsyncWriter(slog.New(slog.NewTextHandler(io.Discard, nil)), 1)
	if !srv.usageWriter.submit("filler", func(context.Context) error { return nil }) {
		t.Fatal("filler did not fit")
	}
	headers := withBearer(appHeaders(usageInstall), tok)
	if rec := serveWithin(t, h, buildRequest(t, http.MethodGet, "/api/v1/devices/me/state", nil, headers)); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.usageWriter.run(ctx)
	waitUsage(t, srv)
	if u := fs.usageSnapshot(); u.calls() != 0 {
		t.Fatalf("statistics calls = %d from a full queue, want 0", u.calls())
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/devices/me/state", nil, headers); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	waitUsage(t, srv)
	if u := fs.usageSnapshot(); u.activityCalls != 1 || u.deviceInfoCalls != 1 {
		t.Fatalf("after the queue drained: UpsertAppActivity calls = %d, SetDeviceAppInfo calls = %d; want 1 each",
			u.activityCalls, u.deviceInfoCalls)
	}
}

// buildRequest is doJSON's request, built on the test goroutine so it can
// be served on another.
func buildRequest(t *testing.T, method, path string, body any, headers map[string]string) *http.Request {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

// serveWithin serves req on another goroutine and fails the test when the
// answer does not come within 1 s.
func serveWithin(t *testing.T, h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		done <- rec
	}()
	select {
	case rec := <-done:
		return rec
	case <-time.After(time.Second):
		t.Fatalf("%s %s: no answer within 1 s", req.Method, req.URL.Path)
		return nil
	}
}

// With the store hanging and the queue full, every device API answer and
// download comes back at once and unchanged; writes that do not fit are
// dropped.
func TestAppUsageNeverDelaysResponses(t *testing.T) {
	apk := writeTestAPK(t)
	tok := strings.Repeat("n", 48)
	newFS := func() *fakeStore {
		return &fakeStore{
			stateFound:  true,
			stateRef:    store.DeviceRef{StreamPath: "s-nnn111", TeamID: strPtr(usageTeam)},
			touchFound:  true,
			touchStream: store.Stream{ID: "id-n", Name: "Desk 1", Path: "s-nnn111", PublishUser: "s-nnn111", PublishPass: "PW", TeamID: strPtr(usageTeam)},
			stopFound:   true,
			stopRef:     store.DeviceRef{StreamPath: "s-nnn111", TeamID: strPtr(usageTeam)},
		}
	}
	refCfg := testConfig()
	withAPK(apk)(refCfg)
	ref := New(refCfg, newFS(), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	fs := newFS()
	block := make(chan struct{})
	fs.usageBlock = block
	var once sync.Once
	release := func() { once.Do(func() { close(block) }) }
	t.Cleanup(release)
	srv, h := newUsageServer(t, fs, withAPK(apk))
	var logs lockedBuffer
	srv.usageWriter = newAsyncWriter(slog.New(slog.NewTextHandler(&logs, nil)), 2)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go srv.usageWriter.run(ctx)

	calls := []struct {
		method, path string
		body         any
		status       int
	}{
		{http.MethodGet, "/api/v1/app", nil, http.StatusOK},
		{http.MethodGet, "/api/v1/devices/me/state", nil, http.StatusOK},
		{http.MethodGet, "/api/v1/devices/me/config", nil, http.StatusOK},
		{http.MethodPost, "/api/v1/devices/me/stopped", map[string]any{"reason": "device_stop", "elapsed_ms": 0}, http.StatusNoContent},
		{http.MethodGet, "/api/v1/app/download", nil, http.StatusOK},
	}
	const requests = 20
	for i := range requests {
		c := calls[i%len(calls)]
		headers := withBearer(appHeaders(fmt.Sprintf("00000000-0000-4000-8000-%012d", i)), tok)
		want := httptest.NewRecorder()
		ref.ServeHTTP(want, buildRequest(t, c.method, c.path, c.body, headers))
		rec := serveWithin(t, h, buildRequest(t, c.method, c.path, c.body, headers))
		if rec.Code != c.status || rec.Code != want.Code || rec.Body.String() != want.Body.String() {
			t.Fatalf("request %d %s %s: %d %q, want %d %q", i, c.method, c.path,
				rec.Code, rec.Body.String(), want.Code, want.Body.String())
		}
	}

	// The writer is stuck in exactly one store call; the rest was queued or
	// dropped.
	deadline := time.Now().Add(2 * time.Second)
	for fs.usageSnapshot().calls() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := fs.usageSnapshot().calls(); n != 1 {
		t.Fatalf("statistics calls while the store hangs = %d, want 1", n)
	}
	if !strings.Contains(logs.String(), "usage write dropped") {
		t.Fatalf("log has no dropped-write warning:\n%s", logs.String())
	}

	release()
	waitUsage(t, srv)
	if u := fs.usageSnapshot(); u.calls() > 3 {
		t.Fatalf("statistics calls after release = %d, want at most 3 (one running, two queued)", u.calls())
	}
}

func TestAppDownloadCounting(t *testing.T) {
	fs := &fakeStore{}
	apk := writeManifestAPK(t, "1.12.3", 43)
	srv, h := newUsageServer(t, fs, func(c *config.Config) { c.APKPath = apk })
	before := time.Now()
	future := time.Now().Add(24 * time.Hour).UTC().Format(http.TimeFormat)

	// The download is counted for the version GET /app reports.
	var info struct {
		Version     string `json:"version"`
		VersionCode int    `json:"version_code"`
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/app", nil, nil); rec.Code != http.StatusOK ||
		json.Unmarshal(rec.Body.Bytes(), &info) != nil || info.Version != "1.12.3" || info.VersionCode != 43 {
		t.Fatalf("GET /app: %d %s, want version 1.12.3, code 43", rec.Code, rec.Body.String())
	}

	cases := []struct {
		name    string
		headers map[string]string
		status  int
		client  string // "" = not counted
	}{
		{"whole file, no app headers", nil, http.StatusOK, "other"},
		{"whole file from the app", appHeaders(usageInstall), http.StatusOK, "app"},
		{"range from byte 0", map[string]string{"Range": "bytes=0-9"}, http.StatusPartialContent, "other"},
		{"later range", map[string]string{"Range": "bytes=5-9"}, http.StatusPartialContent, ""},
		{"unsatisfiable range", map[string]string{"Range": "bytes=999999-"}, http.StatusRequestedRangeNotSatisfiable, ""},
		{"not modified", map[string]string{"If-Modified-Since": future}, http.StatusNotModified, ""},
	}
	counted := 0
	for _, tc := range cases {
		rec := doJSON(t, h, http.MethodGet, "/api/v1/app/download", nil, tc.headers)
		if rec.Code != tc.status {
			t.Fatalf("%s: status = %d, want %d", tc.name, rec.Code, tc.status)
		}
		waitUsage(t, srv)
		if tc.client != "" {
			counted++
		}
		u := fs.usageSnapshot()
		if len(u.downloads) != counted {
			t.Fatalf("%s: %d downloads counted, want %d", tc.name, len(u.downloads), counted)
		}
		if tc.client == "" {
			continue
		}
		got := u.downloads[counted-1]
		checkToday(t, got.day, before)
		if got.version != info.Version || got.code != info.VersionCode || got.client != tc.client {
			t.Fatalf("%s: download = %+v, want version %s, code %d, client %s", tc.name, got, info.Version, info.VersionCode, tc.client)
		}
	}
}

// advanceOnWrite runs advance once, when the response starts.
type advanceOnWrite struct {
	*httptest.ResponseRecorder
	once    sync.Once
	advance func()
}

func (w *advanceOnWrite) WriteHeader(code int) {
	w.once.Do(w.advance)
	w.ResponseRecorder.WriteHeader(code)
}

func (w *advanceOnWrite) Write(b []byte) (int, error) {
	w.once.Do(w.advance)
	return w.ResponseRecorder.Write(b)
}

// A download counts on the day it started, also when the transfer ends after
// midnight.
func TestAppDownloadCountsStartDay(t *testing.T) {
	fs := &fakeStore{}
	srv, h := newUsageServer(t, fs, withAPK(writeTestAPK(t)))
	now := time.Date(2026, 11, 2, 22, 59, 59, 0, time.UTC) // 23:59:59 in Warsaw
	srv.usageNow = func() time.Time { return now }
	w := &advanceOnWrite{ResponseRecorder: httptest.NewRecorder(), advance: func() { now = now.Add(2 * time.Second) }}

	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/app/download", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	waitUsage(t, srv)
	want := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	if u := fs.usageSnapshot(); len(u.downloads) != 1 || !u.downloads[0].day.Equal(want) {
		t.Fatalf("downloads = %+v, want one on 2026-11-02", u.downloads)
	}
}

// GET /app and the download read the APK's manifest once, then serve the
// cached version until the file changes.
func TestAppVersionReadOnce(t *testing.T) {
	apk := writeManifestAPK(t, "1.12.3", 43)
	srv, h := newUsageServer(t, &fakeStore{}, func(c *config.Config) { c.APKPath = apk })
	reads := 0
	srv.apkVersion.read = func(path string) (string, int) {
		reads++
		return apkVersionInfo(path)
	}
	for _, path := range []string{"/api/v1/app", "/api/v1/app/download", "/api/v1/app", "/api/v1/app/download"} {
		if rec := doJSON(t, h, http.MethodGet, path, nil, nil); rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", path, rec.Code)
		}
	}
	if reads != 1 {
		t.Fatalf("manifest reads = %d, want 1", reads)
	}
	waitUsage(t, srv)
}

// Without StatsLocation (test configs) nothing is collected.
func TestAppUsageOffWithoutStatsLocation(t *testing.T) {
	fs := &fakeStore{stateFound: true}
	cfg := testConfig()
	withAPK(writeTestAPK(t))(cfg)
	srv, h := newServer(cfg, fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if srv.usageWriter != nil || srv.activity != nil || srv.activityCap != nil || srv.deviceInfo != nil || srv.usageLoc != nil {
		t.Fatal("statistics state created without StatsLocation")
	}
	headers := withBearer(appHeaders(usageInstall), strings.Repeat("o", 48))
	for _, path := range []string{"/api/v1/app", "/api/v1/app/download", "/api/v1/devices/me/state"} {
		if rec := doJSON(t, h, http.MethodGet, path, nil, headers); rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", path, rec.Code)
		}
	}
	if u := fs.usageSnapshot(); u.calls() != 0 {
		t.Fatalf("statistics calls = %d, want 0", u.calls())
	}
}

func TestAppUsageWriterQueue(t *testing.T) {
	var logs lockedBuffer
	w := newAsyncWriter(slog.New(slog.NewTextHandler(&logs, nil)), 1)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return now }
	warnings := func() int { return strings.Count(logs.String(), `msg="usage write dropped"`) }
	submit := func(name string) bool {
		t.Helper()
		res := make(chan bool, 1)
		go func() { res <- w.submit(name, func(context.Context) error { return nil }) }()
		select {
		case ok := <-res:
			return ok
		case <-time.After(time.Second):
			t.Fatalf("submit(%s) blocked", name)
			return false
		}
	}

	if !submit("first") {
		t.Fatal("submit to an empty queue = false")
	}
	if submit("second") {
		t.Fatal("submit to a full queue = true")
	}
	if warnings() != 1 || !strings.Contains(logs.String(), "dropped=1") {
		t.Fatalf("after the first drop:\n%s", logs.String())
	}
	now = now.Add(59 * time.Second)
	if submit("third") {
		t.Fatal("submit to a full queue = true")
	}
	if warnings() != 1 {
		t.Fatalf("second warning within a minute:\n%s", logs.String())
	}
	now = now.Add(time.Second)
	if submit("fourth") {
		t.Fatal("submit to a full queue = true")
	}
	if warnings() != 2 || !strings.Contains(logs.String(), "dropped=2") {
		t.Fatalf("a minute after the first warning, want one more with dropped=2:\n%s", logs.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.run(ctx)
	left := make(chan time.Duration, 1)
	failing := func(ctx context.Context) error {
		d, ok := ctx.Deadline()
		if !ok {
			left <- 0
		} else {
			left <- time.Until(d)
		}
		return errors.New("boom")
	}
	for !w.submit("failing", failing) {
		time.Sleep(time.Millisecond)
	}
	if d := <-left; d <= 4*time.Second || d > usageWriteTimeout {
		t.Fatalf("job context deadline in %v, want about %v", d, usageWriteTimeout)
	}
	done := make(chan struct{})
	for !w.submit("marker", func(context.Context) error { close(done); return nil }) {
		time.Sleep(time.Millisecond)
	}
	<-done
	if !strings.Contains(logs.String(), `msg="usage write failed" write=failing err=boom`) {
		t.Fatalf("no failure warning naming the write:\n%s", logs.String())
	}
}

// writerClock is a fake clock for an asyncWriter whose run goroutine reads it.
type writerClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *writerClock) get() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *writerClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// A panicking write is a failed one and the writer goes on. Failures are
// logged like drops: the first at once, then one line a minute with their
// number. The worker logs the last batch.
func TestAppUsageWriterWarnings(t *testing.T) {
	t.Run("failures and panics", func(t *testing.T) {
		var logs lockedBuffer
		w := newAsyncWriter(slog.New(slog.NewTextHandler(&logs, nil)), 4)
		clock := &writerClock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
		w.now = clock.get
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go w.run(ctx)
		runJob := func(name string, fn func(context.Context) error) {
			t.Helper()
			done := make(chan struct{})
			if !w.submit(name, fn) || !w.submit("marker", func(context.Context) error { close(done); return nil }) {
				t.Fatalf("submit %s: queue full", name)
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("%s: the writer did not go on within 2 s", name)
			}
		}

		runJob("panicking", func(context.Context) error { panic("boom") })
		if !strings.Contains(logs.String(), `msg="usage write failed" write=panicking err="panic: boom" failed=1`) {
			t.Fatalf("no failure line for the panic:\n%s", logs.String())
		}
		clock.advance(10 * time.Second)
		runJob("failing", func(context.Context) error { return errors.New("database is down") })
		runJob("failing", func(context.Context) error { return errors.New("database is down") })
		if n := strings.Count(logs.String(), `msg="usage write failed"`); n != 1 {
			t.Fatalf("failure lines within a minute = %d, want 1:\n%s", n, logs.String())
		}
		clock.advance(49 * time.Second)
		w.logHeldWarnings()
		if n := strings.Count(logs.String(), `msg="usage write failed"`); n != 1 {
			t.Fatalf("held failures logged before the minute is over:\n%s", logs.String())
		}
		clock.advance(time.Second)
		w.logHeldWarnings()
		if !strings.Contains(logs.String(), `msg="usage write failed" write=failing err="database is down" failed=2`) {
			t.Fatalf("no line for the two held failures:\n%s", logs.String())
		}
	})

	t.Run("last batch of drops", func(t *testing.T) {
		var logs lockedBuffer
		w := newAsyncWriter(slog.New(slog.NewTextHandler(&logs, nil)), 1)
		clock := &writerClock{now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
		w.now = clock.get
		w.warnEvery = time.Millisecond
		nop := func(context.Context) error { return nil }
		w.submit("filler", nop)
		w.submit("first", nop)
		clock.advance(10 * time.Second)
		w.submit("second", nop)
		w.submit("third", nop)
		if n := strings.Count(logs.String(), `msg="usage write dropped"`); n != 1 {
			t.Fatalf("drop lines = %d, want 1:\n%s", n, logs.String())
		}

		clock.advance(50 * time.Second)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go w.run(ctx)
		deadline := time.Now().Add(2 * time.Second)
		for !strings.Contains(logs.String(), `msg="usage write dropped" write=third dropped=2 queue=1`) {
			if time.Now().After(deadline) {
				t.Fatalf("no line for the last two drops within 2 s:\n%s", logs.String())
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
}

// Requests without a valid device token record at most
// usage.UnpairedActivityLimit installations a day; further new ones that day
// are dropped with one warning. Counted installations keep writing, requests
// with a valid device token are never capped, and the next day counts anew.
func TestAppUsageUnpairedCap(t *testing.T) {
	logs := &recordHandler{}
	fs := &fakeStore{}
	cfg := testConfig()
	cfg.StatsLocation = warsawLocation(t)
	srv, _ := newServer(cfg, fs, nil, nil, slog.New(logs))
	day := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	// newServer seeded the cap with the real current day, which refuses the
	// earlier test day; the count starts from zero on the test day instead.
	srv.activityCap = usage.NewActivityCap(usage.UnpairedActivityLimit)
	id := func(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }
	team := usageTeam
	paired := usageDevice{TokenHash: auth.HashToken(strings.Repeat("c", 48)), TeamID: &team, Paired: true}
	rows := func(want int, when string) {
		t.Helper()
		waitUsage(t, srv)
		if n := len(fs.usageSnapshot().activity); n != want {
			t.Fatalf("%s: activity rows = %d, want %d", when, n, want)
		}
	}
	capWarnings := func() int {
		n := 0
		for _, l := range logs.take() {
			if strings.HasPrefix(l, "WARN app activity cap reached") {
				n++
			}
		}
		return n
	}

	limit := usage.UnpairedActivityLimit
	for i := range limit {
		srv.queueAppUsage(appInfo(id(i)), usageDevice{}, day)
		if i%500 == 499 {
			waitUsage(t, srv) // stay below the queue size
		}
	}
	rows(limit, "at the limit")

	srv.queueAppUsage(appInfo(id(limit)), usageDevice{}, day.Add(time.Minute))
	srv.queueAppUsage(appInfo(id(limit+1)), usageDevice{}, day.Add(time.Minute))
	rows(limit, "two more installations")
	if n := capWarnings(); n != 1 {
		t.Fatalf("cap warnings = %d, want 1", n)
	}
	if n := srv.activity.Len(); n != limit {
		t.Fatalf("throttle entries = %d, want %d (refused installations are not remembered)", n, limit)
	}

	newer := appInfo(id(0))
	newer.AppVersion = "1.12.0"
	srv.queueAppUsage(newer, usageDevice{}, day.Add(2*time.Minute))
	rows(limit+1, "a counted installation's new version")

	srv.queueAppUsage(appInfo(id(limit+2)), paired, day.Add(3*time.Minute))
	rows(limit+2, "a new installation with a device token")
	srv.queueAppUsage(appInfo(id(limit)), paired, day.Add(4*time.Minute))
	rows(limit+3, "a capped installation with a device token")
	if a := fs.usageSnapshot().activity[limit+2]; a.Info.InstallID != id(limit) || !a.Paired || a.TeamID != usageTeam {
		t.Fatalf("activity = %+v, want %s paired with team %s", a, id(limit), usageTeam)
	}

	srv.queueAppUsage(appInfo(id(limit+1)), usageDevice{}, day.Add(24*time.Hour))
	rows(limit+4, "next day")
	if n := capWarnings(); n != 0 {
		t.Fatalf("cap warnings after the first = %d, want 0", n)
	}
}

// At start the cap counts the day's unpaired activity rows already in the
// store, so a restart does not let the day record more than
// usage.UnpairedActivityLimit installations; the seeded ones keep writing. A
// failed read leaves the count at zero.
func TestAppUsageCapSeededAtStart(t *testing.T) {
	id := func(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }
	limit := usage.UnpairedActivityLimit
	start := func(t *testing.T, fs *fakeStore) (*server, *recordHandler, time.Time) {
		t.Helper()
		logs := &recordHandler{}
		cfg := testConfig()
		cfg.StatsLocation = warsawLocation(t)
		before := time.Now()
		srv, _ := newServer(cfg, fs, nil, nil, slog.New(logs))
		days := fs.usageStartSnapshot()
		if len(days) != 1 || !days[0].Equal(usage.DayOf(before, cfg.StatsLocation)) {
			t.Fatalf("UnpairedActivityInstalls days = %v, want [%s]", days, usage.FormatDay(usage.DayOf(before, cfg.StatsLocation)))
		}
		return srv, logs, before
	}
	installs := func(fs *fakeStore) []string {
		var out []string
		for _, a := range fs.usageSnapshot().activity {
			out = append(out, a.Info.InstallID)
		}
		return out
	}

	t.Run("seeded", func(t *testing.T) {
		fs := &fakeStore{}
		for i := range limit - 1 {
			fs.unpairedInstalls = append(fs.unpairedInstalls, id(i))
		}
		srv, logs, now := start(t, fs)
		if !slices.ContainsFunc(logs.take(), func(l string) bool {
			return strings.HasPrefix(l, fmt.Sprintf("INFO app activity cap resumed count=%d", limit-1))
		}) {
			t.Fatal("no resume line with the seeded count")
		}
		srv.queueAppUsage(appInfo(id(limit-1)), usageDevice{}, now)
		srv.queueAppUsage(appInfo(id(limit)), usageDevice{}, now)
		srv.queueAppUsage(appInfo(id(0)), usageDevice{}, now)
		waitUsage(t, srv)
		if got, want := installs(fs), []string{id(limit - 1), id(0)}; !reflect.DeepEqual(got, want) {
			t.Fatalf("activity of %v, want %v (the last free place, then a seeded installation)", got, want)
		}
	})

	t.Run("read fails", func(t *testing.T) {
		fs := &fakeStore{unpairedErr: errors.New("database is down")}
		srv, logs, now := start(t, fs)
		if !slices.ContainsFunc(logs.take(), func(l string) bool {
			return strings.HasPrefix(l, "WARN app activity cap: today's installations not read; counting from zero")
		}) {
			t.Fatal("no warning for the failed read")
		}
		srv.queueAppUsage(appInfo(id(0)), usageDevice{}, now)
		waitUsage(t, srv)
		if got := installs(fs); !reflect.DeepEqual(got, []string{id(0)}) {
			t.Fatalf("activity of %v, want [%s]", got, id(0))
		}
	})
}

// startAsync runs fn on another goroutine. wait returns its result and fails
// the test when fn has not returned within 2 s.
func startAsync[T any](t *testing.T, what string, fn func() T) (wait func() T) {
	res := make(chan T, 1)
	go func() { res <- fn() }()
	return func() T {
		t.Helper()
		select {
		case v := <-res:
			return v
		case <-time.After(2 * time.Second):
			t.Fatalf("%s did not return within 2 s", what)
			var zero T
			return zero
		}
	}
}

// noBlock fails the test when fn does not return within 2 s.
func noBlock(t *testing.T, what string, fn func()) {
	t.Helper()
	startAsync(t, what, func() struct{} { fn(); return struct{}{} })()
}

// waitClosed fails the test unless ch is closed within 2 s.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: not within 2 s", what)
	}
}

// runWriter starts w.run(ctx); the channel closes when run returns.
func runWriter(w *asyncWriter, ctx context.Context) <-chan struct{} {
	stopped := make(chan struct{})
	go func() {
		w.run(ctx)
		close(stopped)
	}()
	return stopped
}

func nopJob(context.Context) error { return nil }

// hangingJob signals started, then waits for its context and returns its
// error.
func hangingJob(started chan<- struct{}) func(context.Context) error {
	return func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
}

// drain runs every queued write in order on the worker, which then returns.
func TestAsyncWriterDrainWritesQueued(t *testing.T) {
	w := newAsyncWriter(slog.New(slog.NewTextHandler(io.Discard, nil)), 8)
	var mu sync.Mutex
	var order []string
	for _, name := range []string{"a", "b", "c"} {
		w.submit(name, func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, name)
			return nil
		})
	}
	runCtx, stopRun := context.WithCancel(context.Background())
	t.Cleanup(stopRun)
	stopped := runWriter(w, runCtx)

	if n := startAsync(t, "drain", func() int { return w.drain(context.Background()) })(); n != 0 {
		t.Fatalf("dropped = %d, want 0", n)
	}
	waitClosed(t, stopped, "worker returns after the drain")
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(order, []string{"a", "b", "c"}) {
		t.Fatalf("writes ran %v, want [a b c]", order)
	}
}

// A hanging write keeps the worker from taking the drain: drain returns when
// its context ends and counts the write in progress and the queued ones. When
// the worker's own context ends, the cut write logs nothing.
func TestAsyncWriterDrainHangingStore(t *testing.T) {
	var logs lockedBuffer
	w := newAsyncWriter(slog.New(slog.NewTextHandler(&logs, nil)), 8)
	started := make(chan struct{})
	w.submit("hanging", hangingJob(started))
	w.submit("second", nopJob)
	w.submit("third", nopJob)
	runCtx, stopRun := context.WithCancel(context.Background())
	t.Cleanup(stopRun)
	stopped := runWriter(w, runCtx)
	waitClosed(t, started, "the hanging write starts")

	ctx, cancel := context.WithCancel(context.Background())
	wait := startAsync(t, "drain", func() int { return w.drain(ctx) })
	cancel()
	if n := wait(); n != 3 {
		t.Fatalf("dropped = %d, want 3 (one in progress, two queued)", n)
	}
	stopRun()
	waitClosed(t, stopped, "worker returns once its context ends")
	if strings.Contains(logs.String(), "usage write failed") {
		t.Fatalf("a write cut by the worker's end was logged:\n%s", logs.String())
	}
}

// Without a worker, drain counts the queue once its context ends.
func TestAsyncWriterDrainNoRun(t *testing.T) {
	w := newAsyncWriter(slog.New(slog.NewTextHandler(io.Discard, nil)), 8)
	for range 3 {
		w.submit("write", nopJob)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if n := startAsync(t, "drain", func() int { return w.drain(ctx) })(); n != 3 {
		t.Fatalf("dropped = %d, want 3", n)
	}
}

func TestAsyncWriterDrainNow(t *testing.T) {
	// A write that fails or panics is counted, without a line of its own;
	// the writes after it run.
	t.Run("failed writes", func(t *testing.T) {
		var logs lockedBuffer
		w := newAsyncWriter(slog.New(slog.NewTextHandler(&logs, nil)), 8)
		ran := 0
		count := func(context.Context) error { ran++; return nil }
		w.submit("first", count)
		w.submit("failing", func(context.Context) error { return errors.New("database is down") })
		w.submit("panicking", func(context.Context) error { panic("boom") })
		w.submit("last", count)
		if n := w.drainNow(context.Background()); n != 2 || ran != 2 {
			t.Fatalf("dropped = %d, writes after the failures = %d; want 2 and 2", n, ran)
		}
		if strings.Contains(logs.String(), "usage write failed") {
			t.Fatalf("a failed write was logged on its own:\n%s", logs.String())
		}
	})

	// A write cut short by the context is counted without a failure line,
	// and drainNow takes no further write; drain then counts the cut write
	// and the queue.
	t.Run("cut by the context", func(t *testing.T) {
		var logs lockedBuffer
		w := newAsyncWriter(slog.New(slog.NewTextHandler(&logs, nil)), 8)
		started := make(chan struct{})
		w.submit("hanging", hangingJob(started))
		w.submit("second", nopJob)
		w.submit("third", nopJob)
		ctx, cancel := context.WithCancel(context.Background())
		wait := startAsync(t, "drainNow", func() int { return w.drainNow(ctx) })
		waitClosed(t, started, "the hanging write starts")
		cancel()
		if n := wait(); n != 1 {
			t.Fatalf("dropped = %d, want 1", n)
		}
		if strings.Contains(logs.String(), "usage write failed") {
			t.Fatalf("the cut write was logged as failed:\n%s", logs.String())
		}
		if n := len(w.jobs); n != 2 {
			t.Fatalf("queue holds %d writes, want 2", n)
		}
		if n := w.drain(ctx); n != 3 {
			t.Fatalf("drain without a worker after it: dropped = %d, want 3", n)
		}
	})
}

// Writes queued while a drain is under way are written when the drain gets
// to them, or counted when it ends first; submit never waits.
func TestAsyncWriterDrainSubmitDuring(t *testing.T) {
	t.Run("written", func(t *testing.T) {
		w := newAsyncWriter(slog.New(slog.NewTextHandler(io.Discard, nil)), 8)
		started, release := make(chan struct{}), make(chan struct{})
		w.submit("held", func(context.Context) error {
			close(started)
			<-release
			return nil
		})
		runCtx, stopRun := context.WithCancel(context.Background())
		t.Cleanup(stopRun)
		runWriter(w, runCtx)
		waitClosed(t, started, "the held write starts")
		wait := startAsync(t, "drain", func() int { return w.drain(context.Background()) })
		var mu sync.Mutex
		var late []string
		for _, name := range []string{"late 1", "late 2"} {
			noBlock(t, "submit", func() {
				w.submit(name, func(context.Context) error {
					mu.Lock()
					defer mu.Unlock()
					late = append(late, name)
					return nil
				})
			})
		}
		close(release)
		if n := wait(); n != 0 {
			t.Fatalf("dropped = %d, want 0", n)
		}
		mu.Lock()
		defer mu.Unlock()
		if !reflect.DeepEqual(late, []string{"late 1", "late 2"}) {
			t.Fatalf("writes queued during the drain ran %v, want both", late)
		}
	})

	t.Run("counted", func(t *testing.T) {
		w := newAsyncWriter(slog.New(slog.NewTextHandler(io.Discard, nil)), 8)
		started := make(chan struct{})
		w.submit("hanging", hangingJob(started))
		runCtx, stopRun := context.WithCancel(context.Background())
		t.Cleanup(stopRun)
		runWriter(w, runCtx)
		waitClosed(t, started, "the hanging write starts")
		ctx, cancel := context.WithCancel(context.Background())
		wait := startAsync(t, "drain", func() int { return w.drain(ctx) })
		for range 2 {
			noBlock(t, "submit", func() { w.submit("late", nopJob) })
		}
		cancel()
		if n := wait(); n != 3 {
			t.Fatalf("dropped = %d, want 3 (one in progress, two queued during the drain)", n)
		}
	})
}

// flushServer is a server with statistics on whose workers run on the
// statistics context, as NewWithFlush starts them, and log to logs (as does
// the server). The writer is one of the test's, so the end of both workers
// can be seen; the one newServer started idles on its own queue.
type flushServer struct {
	srv                            *server
	h                              http.Handler
	logs                           *lockedBuffer
	writerStopped, recorderStopped <-chan struct{}
}

func newFlushServer(t *testing.T, st Store, opts ...func(*config.Config)) *flushServer {
	t.Helper()
	cfg := testConfig()
	cfg.StatsLocation = warsawLocation(t)
	for _, o := range opts {
		o(cfg)
	}
	srv, h := newServer(cfg, st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(srv.statsStop)
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	srv.log = logger
	srv.sessions.log = logger
	srv.sessions.now = func() time.Time { return sessT0 }
	srv.usageWriter = newAsyncWriter(logger, usageQueueSize)
	recorderStopped := make(chan struct{})
	go func() {
		srv.sessions.run(srv.statsCtx)
		close(recorderStopped)
	}()
	return &flushServer{srv: srv, h: h, logs: logs,
		writerStopped: runWriter(srv.usageWriter, srv.statsCtx), recorderStopped: recorderStopped}
}

// appRequest is GET /api/v1/app from installation id, answered at once.
func (f *flushServer) appRequest(t *testing.T, id string) {
	t.Helper()
	if rec := serveWithin(t, f.h, buildRequest(t, http.MethodGet, "/api/v1/app", nil, appHeaders(id))); rec.Code != http.StatusOK {
		t.Fatalf("GET /app: status = %d, want 200", rec.Code)
	}
}

// flush runs flushStatistics(ctx), failing the test when it has not
// returned within 2 s of cancel.
func (f *flushServer) flush(t *testing.T, ctx context.Context) (wait func()) {
	w := startAsync(t, "flushStatistics", func() struct{} { f.srv.flushStatistics(ctx); return struct{}{} })
	return func() { t.Helper(); w() }
}

// warnings are the WARN lines logged so far.
func (f *flushServer) warnings() []string {
	var out []string
	for _, l := range strings.Split(f.logs.String(), "\n") {
		if strings.Contains(l, "level=WARN") {
			out = append(out, l)
		}
	}
	return out
}

// waitActivityCalls waits up to 2 s for the store's n-th activity write.
func waitActivityCalls(t *testing.T, fs *fakeStore, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for fs.usageSnapshot().activityCalls < n {
		if time.Now().After(deadline) {
			t.Fatalf("activity writes = %d, want %d within 2 s", fs.usageSnapshot().activityCalls, n)
		}
		time.Sleep(time.Millisecond)
	}
}

func installID(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

// flushKey marks the flush's context in TestFlushStatisticsWritesQueued.
type flushKey struct{}

// drainedWrites is a fakeStore noting, per activity and download write in
// call order, whether it ran under the flush's context (flushKey).
type drainedWrites struct {
	*fakeStore
	mu      sync.Mutex
	drained []bool
}

func (s *drainedWrites) note(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drained = append(s.drained, ctx.Value(flushKey{}) != nil)
}

func (s *drainedWrites) UpsertAppActivity(ctx context.Context, a usage.Activity, at time.Time) error {
	s.note(ctx)
	return s.fakeStore.UpsertAppActivity(ctx, a, at)
}

func (s *drainedWrites) AddAppDownload(ctx context.Context, day time.Time, version string, versionCode int, client string) error {
	s.note(ctx)
	return s.fakeStore.AddAppDownload(ctx, day, version, versionCode, client)
}

// The flush writes the queued activity and download writes before it
// returns, logs that all went in, and the writer stops. The store is released
// only once the drain request is pending, so the writes after the one in
// flight run in the drain, under the flush's context.
func TestFlushStatisticsWritesQueued(t *testing.T) {
	fs := &fakeStore{}
	st := &drainedWrites{fakeStore: fs}
	f := newFlushServer(t, st, withAPK(writeTestAPK(t)))
	release := blockStore(fs)
	t.Cleanup(release)
	f.appRequest(t, installID(1))
	f.appRequest(t, installID(2))
	if rec := serveWithin(t, f.h, buildRequest(t, http.MethodGet, "/api/v1/app/download", nil, nil)); rec.Code != http.StatusOK {
		t.Fatalf("download: status = %d, want 200", rec.Code)
	}
	waitActivityCalls(t, fs, 1)

	wait := f.flush(t, context.WithValue(context.Background(), flushKey{}, true))
	waitUntil(t, "the writer's drain request is pending", func() bool { return len(f.srv.usageWriter.drainReq) == 1 })
	release()
	wait()
	if u := fs.usageSnapshot(); len(u.activity) != 2 || len(u.downloads) != 1 {
		t.Fatalf("after the flush: %d activity rows, %d downloads; want 2 and 1", len(u.activity), len(u.downloads))
	}
	st.mu.Lock()
	drained := slices.Clone(st.drained)
	st.mu.Unlock()
	if !reflect.DeepEqual(drained, []bool{false, true, true}) {
		t.Fatalf("writes under the flush's context: %v, want [false true true] (the one in flight, then the drain)", drained)
	}
	if !strings.Contains(f.logs.String(), `level=INFO msg="statistics flushed"`) || len(f.warnings()) != 0 {
		t.Fatalf("logs:\n%s\nwant statistics flushed and no warning", f.logs.String())
	}
	waitClosed(t, f.writerStopped, "writer stops after the flush")
	waitClosed(t, f.recorderStopped, "recorder stops after the flush")
}

// With the store hanging, the flush ends with its context: one warning gives
// the number of statistics that did not reach the store, nothing else warns,
// and both workers stop.
func TestFlushStatisticsHangingStore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session bool // also a session closed by a stop report whose save hangs
		want    string
	}{
		{"writes", false, `level=WARN msg="statistics flush abandoned" dropped=3`},
		{"writes and a session", true, `level=WARN msg="statistics flush abandoned" dropped=4`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeStore{sessionStreams: map[string]usage.SessionStream{sessPathA: sessStreamA}}
			f := newFlushServer(t, fs)
			if tc.session {
				f.openSession(t, fs)
			}
			sessionCalls := fs.sessionSnapshot().calls
			t.Cleanup(blockStore(fs))
			for i := range 3 {
				f.appRequest(t, installID(i))
			}
			waitActivityCalls(t, fs, 1)
			if tc.session {
				f.srv.sessionStopped(sessPathA, "device_stop", sessAt(21*time.Second))
				waitSessionCalls(t, fs, sessionCalls+1)
			}

			ctx, cancel := context.WithCancel(context.Background())
			wait := f.flush(t, ctx)
			cancel()
			wait()
			waitClosed(t, f.writerStopped, "writer stops after the flush")
			waitClosed(t, f.recorderStopped, "recorder stops after the flush")
			if w := f.warnings(); len(w) != 1 || !strings.HasSuffix(w[0], tc.want) {
				t.Fatalf("warnings %q, want exactly one ending %q", w, tc.want)
			}
		})
	}
}

// Without statistics, NewWithFlush's Begin and Flush return at once and log
// nothing; with them, NewWithFlush starts both workers and Flush stops them.
func TestFlushStatisticsOffWithoutStats(t *testing.T) {
	var logs lockedBuffer
	_, stats := NewWithFlush(testConfig(), &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	noBlock(t, "begin and flush without statistics", func() {
		stats.Begin()
		stats.Flush(context.Background())
	})
	if strings.Contains(logs.String(), "statistics flush") {
		t.Fatalf("logs:\n%s\nwant no flush line", logs.String())
	}

	cfg := testConfig()
	cfg.StatsLocation = warsawLocation(t)
	_, stats = NewWithFlush(cfg, &fakeStore{}, nil, nil, slog.New(slog.NewTextHandler(&logs, nil)))
	noBlock(t, "flush with statistics", func() { stats.Flush(context.Background()) })
	if !strings.Contains(logs.String(), `msg="statistics flushed"`) {
		t.Fatalf("logs:\n%s\nwant statistics flushed", logs.String())
	}
}

// Only the first flush does anything: one after it or alongside it returns
// at once, logs nothing and leaves the store alone.
func TestFlushStatisticsOnce(t *testing.T) {
	t.Run("after", func(t *testing.T) {
		fs := &fakeStore{}
		f := newFlushServer(t, fs)
		f.appRequest(t, installID(1))
		f.flush(t, context.Background())()
		calls := fs.usageSnapshot().calls()
		f.flush(t, context.Background())()
		if n := strings.Count(f.logs.String(), `msg="statistics flushed"`); n != 1 || fs.usageSnapshot().calls() != calls {
			t.Fatalf("flush lines = %d, store calls %d → %d; want 1 line, no new call", n, calls, fs.usageSnapshot().calls())
		}
	})

	t.Run("alongside", func(t *testing.T) {
		fs := &fakeStore{}
		f := newFlushServer(t, fs)
		t.Cleanup(blockStore(fs))
		f.appRequest(t, installID(1))
		waitActivityCalls(t, fs, 1)
		ctx, cancel := context.WithCancel(context.Background())
		first, second := f.flush(t, ctx), f.flush(t, ctx)
		cancel()
		first()
		second()
		if w := f.warnings(); len(w) != 1 || !strings.HasSuffix(w[0], `msg="statistics flush abandoned" dropped=1`) {
			t.Fatalf("warnings %q, want one flush line with dropped=1", w)
		}
	})
}

// Requests, handler events and liveness samples during a hanging flush only
// queue and answer at once. They come after the recorder answered its drain
// (it has nothing to do) and while the writer's drain waits: the flush counts
// the writes and the event, not the sample. After the flush they still only
// queue: no store call.
func TestFlushStatisticsArrivals(t *testing.T) {
	fs := &fakeStore{}
	f := newFlushServer(t, fs)
	t.Cleanup(blockStore(fs))
	produce := func(i int) {
		t.Helper()
		f.appRequest(t, installID(i))
		noBlock(t, "stop event", func() { f.srv.sessionStopped(sessPathA, "device_stop", sessT0) })
		noBlock(t, "sample", func() {
			f.srv.sessions.sample(sessT0, []usage.PathObservation{sessGrew(sessPathA, "src1")})
		})
	}
	f.appRequest(t, installID(0))
	waitActivityCalls(t, fs, 1)

	ctx, cancel := context.WithCancel(context.Background())
	wait := f.flush(t, ctx)
	waitClosed(t, f.recorderStopped, "recorder answers its drain")
	produce(1)
	cancel()
	wait()
	waitClosed(t, f.writerStopped, "writer stops after the flush")
	want := `level=WARN msg="statistics flush abandoned" dropped=3` // the hanging write, the write and the event queued during the flush
	if w := f.warnings(); len(w) != 1 || !strings.HasSuffix(w[0], want) {
		t.Fatalf("warnings %q, want exactly one ending %q", w, want)
	}

	before, sessions := fs.usageSnapshot().calls(), fs.sessionSnapshot().calls
	produce(2)
	if after := fs.usageSnapshot().calls(); after != before || fs.sessionSnapshot().calls != sessions {
		t.Fatalf("store calls after the flush: %d → %d, want none", before, after)
	}
}

// waitUntil polls cond every millisecond and fails the test when it does not
// hold within 2 s.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 2 s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// A write already running when the drain begins that then fails by itself
// (its own timeout) is counted, without a failure line.
func TestAsyncWriterDrainCountsOwnFailure(t *testing.T) {
	var logs lockedBuffer
	w := newAsyncWriter(slog.New(slog.NewTextHandler(&logs, nil)), 8)
	started, release := make(chan struct{}), make(chan struct{})
	w.submit("in flight", func(context.Context) error {
		close(started)
		<-release
		return context.DeadlineExceeded
	})
	runCtx, stopRun := context.WithCancel(context.Background())
	t.Cleanup(stopRun)
	stopped := runWriter(w, runCtx)
	waitClosed(t, started, "the write starts")

	wait := startAsync(t, "drain", func() int { return w.drain(context.Background()) })
	waitUntil(t, "the drain request is pending", func() bool { return len(w.drainReq) == 1 })
	close(release)
	if n := wait(); n != 1 {
		t.Fatalf("dropped = %d, want 1 (the write that failed)", n)
	}
	waitClosed(t, stopped, "worker returns after the drain")
	if strings.Contains(logs.String(), "usage write failed") {
		t.Fatalf("the failed write was logged on its own:\n%s", logs.String())
	}
}

// Once drain has answered for the worker, the worker's late last round takes
// nothing more off the queue: a write queued afterwards stays there for the
// flush's own count.
func TestAsyncWriterDrainLeavesLateArrivals(t *testing.T) {
	w := newAsyncWriter(slog.New(slog.NewTextHandler(io.Discard, nil)), 8)
	started, release := make(chan struct{}), make(chan struct{})
	w.submit("held", func(context.Context) error { // ignores its context
		close(started)
		<-release
		return nil
	})
	w.submit("queued", nopJob)
	ctx, cancel := context.WithCancel(context.Background())
	wait := startAsync(t, "drain", func() int { return w.drain(ctx) })
	waitUntil(t, "the drain request is pending", func() bool { return len(w.drainReq) == 1 })
	runCtx, stopRun := context.WithCancel(context.Background())
	t.Cleanup(stopRun)
	stopped := runWriter(w, runCtx)
	waitClosed(t, started, "the drain runs the held write")

	cancel()
	if n := wait(); n != 2 {
		t.Fatalf("dropped = %d, want 2 (the held write, the queued one)", n)
	}
	noBlock(t, "submit", func() { w.submit("late", nopJob) })
	close(release)
	waitClosed(t, stopped, "worker returns after its last round")
	if n := len(w.jobs); n != 1 {
		t.Fatalf("queue holds %d writes, want 1 (the late one)", n)
	}
}

// On a store that fails during the flush, by its own timeout or at once,
// every write it did not take in is counted in the one warning.
func TestFlushStatisticsFailingStore(t *testing.T) {
	fs := &fakeStore{}
	f := newFlushServer(t, fs)
	release := blockStore(fs)
	t.Cleanup(release)
	for i := range 3 {
		f.appRequest(t, installID(i))
	}
	waitActivityCalls(t, fs, 1)

	wait := f.flush(t, context.Background())
	waitUntil(t, "the writer's drain request is pending", func() bool { return len(f.srv.usageWriter.drainReq) == 1 })
	fs.usageMu.Lock()
	fs.usageErr = context.DeadlineExceeded
	fs.usageMu.Unlock()
	release()
	wait()
	waitClosed(t, f.writerStopped, "writer stops after the flush")
	waitClosed(t, f.recorderStopped, "recorder stops after the flush")
	want := `level=WARN msg="statistics flush abandoned" dropped=3`
	if w := f.warnings(); len(w) != 1 || !strings.HasSuffix(w[0], want) {
		t.Fatalf("warnings %q, want exactly one ending %q", w, want)
	}
}

// What fails to reach the store after the shutdown began, while the HTTP
// server still waits for running requests and before the drain, is counted
// in the flush's one line, not logged on its own: a write the worker runs
// (the one in flight on its own timeout, the next ones at once), and an
// event dropped because the first load of the open sessions failed.
func TestFlushStatisticsCountsFailuresAfterBegin(t *testing.T) {
	failHanging := func(fs *fakeStore, release func()) {
		fs.usageMu.Lock()
		fs.usageErr = context.DeadlineExceeded
		fs.usageMu.Unlock()
		release()
	}

	t.Run("writes", func(t *testing.T) {
		fs := &fakeStore{}
		f := newFlushServer(t, fs)
		release := blockStore(fs)
		t.Cleanup(release)
		for i := range 3 {
			f.appRequest(t, installID(i))
		}
		waitActivityCalls(t, fs, 1)
		f.srv.beginStatsShutdown()
		failHanging(fs, release)
		waitActivityCalls(t, fs, 3) // all three fail in the worker's own loop

		f.flush(t, context.Background())()
		want := `level=WARN msg="statistics flush abandoned" dropped=3`
		if w := f.warnings(); len(w) != 1 || !strings.HasSuffix(w[0], want) {
			t.Fatalf("warnings %q, want exactly one ending %q", w, want)
		}
	})

	t.Run("event", func(t *testing.T) {
		fs := &fakeStore{}
		f := newFlushServer(t, fs)
		release := blockStore(fs)
		t.Cleanup(release)
		f.srv.sessionStopped(sessPathA, "device_stop", sessT0)
		waitSessionCalls(t, fs, 1) // the first load hangs, the event in hand
		f.srv.beginStatsShutdown()
		failHanging(fs, release)
		waitUntil(t, "the event is handled", func() bool { return f.srv.sessions.pending.Load() == 0 })

		f.flush(t, context.Background())()
		want := `level=WARN msg="statistics flush abandoned" dropped=1`
		if w := f.warnings(); len(w) != 1 || !strings.HasSuffix(w[0], want) {
			t.Fatalf("warnings %q, want exactly one ending %q", w, want)
		}
	})
}
