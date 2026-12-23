package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

func deviceAuth() map[string]string {
	return map[string]string{"Authorization": "Bearer " + strings.Repeat("x", 48)}
}

func TestDeviceStoppedRecordsReason(t *testing.T) {
	fs := &fakeStore{stopFound: true}
	h := newTestServer(fs)

	before := time.Now()
	rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/me/stopped",
		map[string]any{"reason": "device_stop", "elapsed_ms": 1500}, deviceAuth())
	after := time.Now()
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body %q, want 204", rec.Code, rec.Body.String())
	}
	if len(fs.stopReports) != 1 {
		t.Fatalf("stopReports = %+v, want one report", fs.stopReports)
	}
	got := fs.stopReports[0]
	if got.reason != "device_stop" {
		t.Fatalf("reason = %q, want device_stop", got.reason)
	}
	if got.tokenHash != auth.HashToken(strings.Repeat("x", 48)) {
		t.Fatalf("tokenHash = %q, want the hash of the bearer token", got.tokenHash)
	}
	lo := before.Add(-1500*time.Millisecond - time.Second)
	hi := after.Add(-1500*time.Millisecond + time.Second)
	if got.stoppedAt.Before(lo) || got.stoppedAt.After(hi) {
		t.Fatalf("stoppedAt = %v, want within [%v, %v]", got.stoppedAt, lo, hi)
	}

	// elapsed_ms omitted counts as 0.
	before = time.Now()
	rec = doJSON(t, h, http.MethodPost, "/api/v1/devices/me/stopped",
		map[string]any{"reason": "usb_grabber_lost"}, deviceAuth())
	after = time.Now()
	if rec.Code != http.StatusNoContent || len(fs.stopReports) != 2 {
		t.Fatalf("no elapsed_ms: status = %d, reports = %+v, want 204 and a second report", rec.Code, fs.stopReports)
	}
	if at := fs.stopReports[1].stoppedAt; at.Before(before.Add(-time.Second)) || at.After(after.Add(time.Second)) {
		t.Fatalf("no elapsed_ms: stoppedAt = %v, want ~now", at)
	}
}

func TestDeviceStoppedValidation(t *testing.T) {
	cases := []struct {
		name    string
		body    any
		headers map[string]string
		found   bool
		status  int
		code    string
	}{
		{"unpaired is server-only", map[string]any{"reason": "unpaired", "elapsed_ms": 0}, deviceAuth(), true, 400, "invalid_reason"},
		{"no_signal is never stored", map[string]any{"reason": "no_signal", "elapsed_ms": 0}, deviceAuth(), true, 400, "invalid_reason"},
		{"missing reason", map[string]any{"elapsed_ms": 0}, deviceAuth(), true, 400, "invalid_reason"},
		{"negative elapsed", map[string]any{"reason": "device_stop", "elapsed_ms": -1}, deviceAuth(), true, 400, "invalid_elapsed"},
		{"fractional elapsed", map[string]any{"reason": "device_stop", "elapsed_ms": 1.5}, deviceAuth(), true, 400, "invalid_elapsed"},
		{"string elapsed", map[string]any{"reason": "device_stop", "elapsed_ms": "100"}, deviceAuth(), true, 400, "invalid_elapsed"},
		{"no token", map[string]any{"reason": "device_stop", "elapsed_ms": 0}, nil, true, 401, "invalid_token"},
		{"unknown token", map[string]any{"reason": "device_stop", "elapsed_ms": 0}, deviceAuth(), false, 401, "invalid_token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := &fakeStore{stopFound: tc.found}
			rec := doJSON(t, newTestServer(fs), http.MethodPost, "/api/v1/devices/me/stopped", tc.body, tc.headers)
			if rec.Code != tc.status || errCode(t, rec) != tc.code {
				t.Fatalf("status = %d, body %q, want %d %s", rec.Code, rec.Body.String(), tc.status, tc.code)
			}
			if len(fs.stopReports) != 0 {
				t.Fatalf("stopReports = %+v, want none", fs.stopReports)
			}
		})
	}

	t.Run("invalid json", func(t *testing.T) {
		fs := &fakeStore{stopFound: true}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/devices/me/stopped", strings.NewReader(`{"reason":`))
		req.Header.Set("Authorization", deviceAuth()["Authorization"])
		rec := httptest.NewRecorder()
		newTestServer(fs).ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_json" {
			t.Fatalf("status = %d, body %q, want 400 invalid_json", rec.Code, rec.Body.String())
		}
	})

	t.Run("older than 10 min is skipped", func(t *testing.T) {
		fs := &fakeStore{stopFound: true}
		rec := doJSON(t, newTestServer(fs), http.MethodPost, "/api/v1/devices/me/stopped",
			map[string]any{"reason": "device_stop", "elapsed_ms": 600001}, deviceAuth())
		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, body %q, want 204", rec.Code, rec.Body.String())
		}
		if len(fs.stopReports) != 0 {
			t.Fatalf("stopReports = %+v, want none", fs.stopReports)
		}
	})

	t.Run("exactly 10 min is recorded", func(t *testing.T) {
		fs := &fakeStore{stopFound: true}
		rec := doJSON(t, newTestServer(fs), http.MethodPost, "/api/v1/devices/me/stopped",
			map[string]any{"reason": "device_stop", "elapsed_ms": 600000}, deviceAuth())
		if rec.Code != http.StatusNoContent || len(fs.stopReports) != 1 {
			t.Fatalf("status = %d, reports = %+v, want 204 and one report", rec.Code, fs.stopReports)
		}
	})
}

func TestMediaMTXPublishMarksPublished(t *testing.T) {
	const path = "s-abc123"
	newFS := func() *fakeStore {
		return &fakeStore{streamByPath: map[string]store.Stream{
			path: {ID: "id1", Path: path, PublishUser: path, PublishPass: "pubsecret"},
		}}
	}
	hook := func(fs *fakeStore, pass string) int {
		rec := doJSON(t, newTestServer(fs), http.MethodPost, "/api/v1/mediamtx/auth", map[string]any{
			"user": path, "password": pass, "action": "publish", "path": path, "protocol": "webrtc",
		}, nil)
		return rec.Code
	}

	fs := newFS()
	if code := hook(fs, "pubsecret"); code != http.StatusOK {
		t.Fatalf("valid publish: status = %d, want 200", code)
	}
	if !reflect.DeepEqual(fs.published, []string{path}) {
		t.Fatalf("published = %v, want [%s]", fs.published, path)
	}

	fs = newFS()
	if code := hook(fs, "wrong"); code == http.StatusOK {
		t.Fatal("wrong password: status = 200, want a denial")
	}
	if len(fs.published) != 0 {
		t.Fatalf("wrong password: published = %v, want none", fs.published)
	}
}

// MarkPublished runs detached from the hook request (MediaMTX hanging up
// must not abort it) but bounded, so a slow database cannot hold the
// publish hook open.
func TestMediaMTXPublishMarkPublishedDeadline(t *testing.T) {
	const path = "s-abc123"
	fs := &fakeStore{streamByPath: map[string]store.Stream{
		path: {ID: "id1", Path: path, PublishUser: path, PublishPass: "pubsecret"},
	}}
	b, _ := json.Marshal(map[string]any{
		"user": path, "password": "pubsecret", "action": "publish", "path": path, "protocol": "webrtc",
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // MediaMTX already hung up
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mediamtx/auth", strings.NewReader(string(b))).WithContext(ctx)
	rec := httptest.NewRecorder()
	newTestServer(fs).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if len(fs.published) != 1 {
		t.Fatalf("published = %v, want one call", fs.published)
	}
	if fs.publishedCtxErr != nil {
		t.Fatalf("MarkPublished ctx err = %v, want nil (detached from the request)", fs.publishedCtxErr)
	}
	if !fs.publishedHasDeadline {
		t.Fatal("MarkPublished ctx has no deadline, want ≤ 2 s")
	}
	if d := fs.publishedDeadline.Sub(fs.publishedAt); d <= 0 || d > 2*time.Second {
		t.Fatalf("MarkPublished deadline %v after the call, want ≤ 2 s", d)
	}
}

// TestUnpairDeviceSetsReasonBeforeKick guards the order in handleDeleteDevice:
// UnpairDevice writes `unpaired` in its transaction, so it must run before the
// kick ends the viewers' session.
func TestUnpairDeviceSetsReasonBeforeKick(t *testing.T) {
	const path = "s-abc123"
	fs := &fakeStore{deleteFound: true, unpairPath: path}
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v3/paths/get/"+path:
			_, _ = w.Write([]byte(`{"name":"` + path + `","ready":true,"source":{"type":"webRTCSession","id":"sess-1"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v3/webrtcsessions/get/sess-1":
			_, _ = w.Write([]byte(`{"id":"sess-1","created":"` + time.Now().Add(-time.Minute).Format(time.RFC3339Nano) + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v3/webrtcsessions/kick/sess-1":
			fs.recordCall("kick")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mtx.Close)
	cfg := testConfig()
	cfg.MediaMTXAPIURL = mtx.URL
	_, h := newKickServer(t, cfg, fs, nil)

	rec := doJSON(t, h, http.MethodDelete, "/api/v1/admin/devices/"+streamA, nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body %q, want 204", rec.Code, rec.Body.String())
	}
	// The kick runs in the background (kickStalePublisher).
	deadline := time.Now().Add(3 * time.Second)
	for len(fs.callLog()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := fs.callLog(); !reflect.DeepEqual(got, []string{"UnpairDevice", "kick"}) {
		t.Fatalf("calls = %v, want [UnpairDevice kick]", got)
	}
}

// warmLiveness returns once the server holds a liveness sample: the route
// reads alivePaths, which waits for the background loop's first sample. A
// failed sample answers 503 mtx_unavailable.
func warmLiveness(t *testing.T, h http.Handler, wantCode int) {
	t.Helper()
	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams/stats", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != wantCode {
		t.Fatalf("warm-up stats: status = %d, body %q, want %d", rec.Code, rec.Body.String(), wantCode)
	}
}

func TestPairWhileLiveMarksUnpaired(t *testing.T) {
	// pair pairs a stream at path against a fake MediaMTX where s-aaaaaa is
	// live and s-bbbbbb offline, starting from the stored reasons in stored.
	pair := func(t *testing.T, path string, stored map[string]string) *fakeStore {
		t.Helper()
		_, mtx := newFakeLivenessMTX(t, livenessRoutePathsBody,
			`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":8195}]}`)
		fs := &fakeStore{
			redeemStream: store.Stream{ID: streamA, Name: "A", Path: path, PublishUser: path, PublishPass: "PW"},
			stopReasons:  stored,
		}
		cfg := testConfig()
		cfg.MediaMTXAPIURL = mtx.URL
		_, h := newKickServer(t, cfg, fs, nil)
		warmLiveness(t, h, http.StatusOK)
		rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair",
			map[string]any{"pin": "483920", "device_name": "Pixel 8"}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("pair: status = %d, body %q, want 200", rec.Code, rec.Body.String())
		}
		return fs
	}

	t.Run("live", func(t *testing.T) {
		fs := pair(t, "s-aaaaaa", nil)
		if got := fs.stopReasons[streamA]; got != "unpaired" {
			t.Fatalf("stopReasons[%s] = %q, want unpaired", streamA, got)
		}
		if len(fs.stopClears) != 0 {
			t.Fatalf("stopClears = %v, want none", fs.stopClears)
		}
	})

	t.Run("offline clears a stored unpaired", func(t *testing.T) {
		fs := pair(t, "s-bbbbbb", map[string]string{streamA: "unpaired"})
		if got, ok := fs.stopReasons[streamA]; ok {
			t.Fatalf("stopReasons[%s] = %q, want cleared", streamA, got)
		}
		if want := []string{streamA + ":unpaired"}; !reflect.DeepEqual(fs.stopClears, want) {
			t.Fatalf("stopClears = %v, want %v", fs.stopClears, want)
		}
	})

	t.Run("offline keeps another reason", func(t *testing.T) {
		fs := pair(t, "s-bbbbbb", map[string]string{streamA: "device_stop"})
		if got := fs.stopReasons[streamA]; got != "device_stop" {
			t.Fatalf("stopReasons[%s] = %q, want device_stop", streamA, got)
		}
	})

	t.Run("mediamtx down", func(t *testing.T) {
		fs := &fakeStore{
			redeemStream: store.Stream{ID: streamA, Path: "s-aaaaaa", PublishUser: "s-aaaaaa", PublishPass: "PW"},
			stopReasons:  map[string]string{streamA: "unpaired"},
		}
		h := newTestServer(fs)
		warmLiveness(t, h, http.StatusServiceUnavailable)
		rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair",
			map[string]any{"pin": "483920"}, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("pair: status = %d, body %q, want 200", rec.Code, rec.Body.String())
		}
		if got := fs.stopReasons[streamA]; got != "unpaired" || len(fs.stopReasons) != 1 {
			t.Fatalf("stopReasons = %v, want only the stored unpaired", fs.stopReasons)
		}
		if len(fs.stopClears) != 0 {
			t.Fatalf("stopClears = %v, want none", fs.stopClears)
		}
	})
}

// Pairing reads the liveness snapshot without waiting on a MediaMTX fetch:
// with MediaMTX hung there is no fresh sample, so the stop reason is left
// alone and the pairing answers at once.
func TestPairDoesNotWaitOnLiveness(t *testing.T) {
	release := make(chan struct{})
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(mtx.Close)
	t.Cleanup(func() { close(release) }) // runs first: unblocks the handlers Close waits for
	fs := &fakeStore{
		redeemStream: store.Stream{ID: streamA, Path: "s-aaaaaa", PublishUser: "s-aaaaaa", PublishPass: "PW"},
		stopReasons:  map[string]string{streamA: "unpaired"},
	}
	cfg := testConfig()
	cfg.MediaMTXAPIURL = mtx.URL
	_, h := newKickServer(t, cfg, fs, nil)

	start := time.Now()
	rec := doJSON(t, h, http.MethodPost, "/api/v1/devices/pair",
		map[string]any{"pin": "483920"}, nil)
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("pair took %v with MediaMTX hung, want ≤ 500 ms", elapsed)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("pair: status = %d, body %q, want 200", rec.Code, rec.Body.String())
	}
	if got := fs.stopReasons[streamA]; got != "unpaired" || len(fs.stopClears) != 0 {
		t.Fatalf("stopReasons = %v, stopClears = %v; want the stored unpaired untouched", fs.stopReasons, fs.stopClears)
	}
}

// --- stop_reason / stop_reason_at in viewer responses ---

// stopAt is a stored stop_reason_at outside UTC; responses carry it as stopAtJSON.
var stopAt = time.Date(2026, 11, 25, 12, 0, 0, 0, time.FixedZone("CET", 3600))

const stopAtJSON = `"2026-11-25T11:00:00Z"`

// emptyMTXBody is a MediaMTX list with no items.
const emptyMTXBody = `{"itemCount":0,"pageCount":1,"items":[]}`

func deviceStopState() store.StopState {
	reason, at, published := "device_stop", stopAt, stopAt.Add(-time.Hour)
	return store.StopState{Reason: &reason, ReasonAt: &at, LastPublishAt: &published}
}

func TestStopFieldsDerivation(t *testing.T) {
	now := stopAt
	published := now.Add(-time.Hour)
	published3s := now.Add(-3 * time.Second)
	published11s := now.Add(-11 * time.Second)
	lastData := now.Add(-30 * time.Second) // outside UTC, like stopAt
	lastDataAtPublish := published
	cases := []struct {
		name     string
		online   bool
		st       store.StopState
		mtxOK    bool
		lastData *time.Time
		reason   string // "" = nil
		at       *time.Time
	}{
		{"online", true, deviceStopState(), true, &lastData, "", nil},
		{"online, no reason", true, store.StopState{LastPublishAt: &published}, true, &lastData, "", nil},
		{"mediamtx down", false, deviceStopState(), false, nil, "", nil},
		{"mediamtx down, no reason", false, store.StopState{LastPublishAt: &published}, false, &lastData, "", nil},
		{"stored reason", false, deviceStopState(), true, nil, "device_stop", &stopAt},
		{"stored reason, last data known", false, deviceStopState(), true, &lastData, "device_stop", &stopAt},
		{"stored reason, published 3 s ago", false, store.StopState{Reason: deviceStopState().Reason, ReasonAt: &stopAt, LastPublishAt: &published3s}, true, nil, "device_stop", &stopAt},
		{"published, no reason", false, store.StopState{LastPublishAt: &published}, true, nil, "no_signal", nil},
		{"published, no reason, last data known", false, store.StopState{LastPublishAt: &published}, true, &lastData, "no_signal", &lastData},
		{"published 3 s ago, no reason", false, store.StopState{LastPublishAt: &published3s}, true, nil, "", nil},
		{"published 3 s ago, no reason, last data known", false, store.StopState{LastPublishAt: &published3s}, true, &lastData, "", nil},
		{"published 11 s ago, no reason", false, store.StopState{LastPublishAt: &published11s}, true, nil, "no_signal", nil},
		{"published 11 s ago, no reason, last data from before the publish", false, store.StopState{LastPublishAt: &published11s}, true, &lastData, "no_signal", nil},
		{"published, no reason, last data at the publish", false, store.StopState{LastPublishAt: &published}, true, &lastDataAtPublish, "no_signal", &lastDataAtPublish},
		{"never published", false, store.StopState{}, true, nil, "", nil},
		{"never published, last data known", false, store.StopState{}, true, &lastData, "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var in time.Time
			if tc.lastData != nil {
				in = *tc.lastData
			}
			reason, at := stopFields(tc.online, tc.st, tc.mtxOK, now, tc.lastData)
			if tc.lastData != nil && (!tc.lastData.Equal(in) || tc.lastData.Location() != in.Location()) {
				t.Fatalf("lastData modified to %v, want %v", *tc.lastData, in)
			}
			if at != nil && at == tc.lastData {
				t.Fatal("at aliases the caller's lastData, want a copy")
			}
			got := ""
			if reason != nil {
				if got = *reason; got == "" {
					t.Fatal("reason = empty string, want nil or a code")
				}
			}
			if got != tc.reason {
				t.Fatalf("reason = %q, want %q (\"\" = nil)", got, tc.reason)
			}
			switch {
			case tc.at == nil && at != nil:
				t.Fatalf("at = %v, want nil", *at)
			case tc.at != nil && at == nil:
				t.Fatalf("at = nil, want %v", *tc.at)
			case tc.at != nil && (!at.Equal(*tc.at) || at.Location() != time.UTC):
				t.Fatalf("at = %v, want %v in UTC", *at, tc.at.UTC())
			}
		})
	}
}

// newStopReasonServer is newZitadelTestServer against the given MediaMTX API.
func newStopReasonServer(t *testing.T, fs *fakeStore, mtxURL string) (http.Handler, *authtest.Issuer) {
	t.Helper()
	iss := authtest.NewIssuer(t)
	cfg := testConfig()
	cfg.ZitadelIssuer = iss.URL()
	cfg.ZitadelClientID = ""
	cfg.MediaMTXAPIURL = mtxURL
	v, err := auth.NewVerifier(context.Background(), iss.URL(), "", "")
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	_, h := newKickServer(t, cfg, fs, v)
	return h, iss
}

// decodeObjects unmarshals rec's body and returns the objects under key
// (or the body itself when key is ""), indexed by their field.
func decodeObjects(t *testing.T, rec *httptest.ResponseRecorder, key, field string) map[string]map[string]json.RawMessage {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q, want 200", rec.Code, rec.Body.String())
	}
	var items []map[string]json.RawMessage
	if key == "" {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &obj); err != nil {
			t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
		}
		items = append(items, obj)
	} else {
		var body map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal %q: %v", rec.Body.String(), err)
		}
		if err := json.Unmarshal(body[key], &items); err != nil {
			t.Fatalf("unmarshal %s of %q: %v", key, rec.Body.String(), err)
		}
	}
	out := map[string]map[string]json.RawMessage{}
	for _, it := range items {
		var id string
		if err := json.Unmarshal(it[field], &id); err != nil {
			t.Fatalf("%s of %v: %v", field, it, err)
		}
		out[id] = it
	}
	return out
}

// wantStopFields checks the raw JSON of online, stop_reason and
// stop_reason_at in obj; both stop keys must be present.
func wantStopFields(t *testing.T, label string, obj map[string]json.RawMessage, online, reason, at string) {
	t.Helper()
	if obj == nil {
		t.Fatalf("%s: missing from the response", label)
	}
	gotReason, okR := obj["stop_reason"]
	gotAt, okA := obj["stop_reason_at"]
	if !okR || !okA {
		t.Fatalf("%s: stop_reason present = %v, stop_reason_at present = %v, want both (object %v)", label, okR, okA, obj)
	}
	if string(obj["online"]) != online || string(gotReason) != reason || string(gotAt) != at {
		t.Fatalf("%s: online = %s, stop_reason = %s, stop_reason_at = %s; want %s, %s, %s",
			label, obj["online"], gotReason, gotAt, online, reason, at)
	}
}

func TestViewerStreamsCarryStopFields(t *testing.T) {
	_, mtx := newFakeLivenessMTX(t, emptyMTXBody, emptyMTXBody)
	published := stopAt.Add(-time.Hour)
	fs := &fakeStore{
		streams: []store.StreamWithDevice{
			{Stream: store.Stream{ID: streamA, Name: "A", Path: "s-aaaaaa"}},
			{Stream: store.Stream{ID: streamB, Name: "B", Path: "s-bbbbbb"}},
			{Stream: store.Stream{ID: streamNT, Name: "C", Path: "s-cccccc"}},
		},
		stopStates: map[string]store.StopState{
			"s-aaaaaa": deviceStopState(),
			"s-bbbbbb": {LastPublishAt: &published},
		},
	}
	h, _ := newStopReasonServer(t, fs, mtx.URL)
	admin := map[string]string{"Authorization": "Bearer test-admin-token"}

	got := decodeObjects(t, doJSON(t, h, http.MethodGet, "/api/v1/streams", nil, admin), "streams", "path")
	wantStopFields(t, "s-aaaaaa (device_stop)", got["s-aaaaaa"], "false", `"device_stop"`, stopAtJSON)
	wantStopFields(t, "s-bbbbbb (published, no reason)", got["s-bbbbbb"], "false", `"no_signal"`, "null")
	wantStopFields(t, "s-cccccc (never published)", got["s-cccccc"], "false", "null", "null")

	fs.stopStatesErr = errors.New("boom")
	if rec := doJSON(t, h, http.MethodGet, "/api/v1/streams", nil, admin); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GetStopStates error: status = %d, body %q, want 500", rec.Code, rec.Body.String())
	}
}

// A ready path whose publisher counter stopped growing is no_signal timed by
// the sample that last saw it grow. Real clock: about 6 s.
func TestViewerStreamsNoSignalCarriesLastDataTime(t *testing.T) {
	f, mtx := newFakeLivenessMTX(t, livenessRoutePathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":8195}]}`)
	published := time.Now().Add(-time.Hour)
	fs := &fakeStore{
		streams:    []store.StreamWithDevice{{Stream: store.Stream{ID: streamA, Name: "A", Path: "s-aaaaaa"}}},
		stopStates: map[string]store.StopState{"s-aaaaaa": {LastPublishAt: &published}},
	}
	h, _ := newStopReasonServer(t, fs, mtx.URL)
	get := func() map[string]json.RawMessage {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, "/api/v1/streams", nil, map[string]string{"Authorization": "Bearer test-admin-token"})
		return decodeObjects(t, rec, "streams", "path")["s-aaaaaa"]
	}

	// The path is now known at 8195; the counter grows once, then stops.
	if got := get(); string(got["online"]) != "true" {
		t.Fatalf("first sample: online = %s, want true", got["online"])
	}
	lo := time.Now()
	f.sessions.Store(`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":8265}]}`)

	var got map[string]json.RawMessage
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		if got = get(); string(got["online"]) == "false" || time.Now().After(deadline) {
			break
		}
	}
	if string(got["online"]) != "false" || string(got["stop_reason"]) != `"no_signal"` {
		t.Fatalf("silent path: online = %s, stop_reason = %s; want false, \"no_signal\"", got["online"], got["stop_reason"])
	}
	var at time.Time
	if err := json.Unmarshal(got["stop_reason_at"], &at); err != nil || at.IsZero() {
		t.Fatalf("stop_reason_at = %s (err %v), want the time of the last growth", got["stop_reason_at"], err)
	}
	if hi := lo.Add(3 * time.Second); at.Before(lo) || at.After(hi) {
		t.Fatalf("stop_reason_at = %v, want within [%v, %v]", at, lo, hi)
	}
}

func TestViewerStreamsOnlineHidesStopReason(t *testing.T) {
	// s-aaaaaa is live; its stored reason predates the current session.
	_, mtx := newFakeLivenessMTX(t, livenessRoutePathsBody,
		`{"itemCount":1,"pageCount":1,"items":[{"id":"a","bytesReceived":8195}]}`)
	fs := &fakeStore{
		streams:    []store.StreamWithDevice{{Stream: store.Stream{ID: streamA, Name: "A", Path: "s-aaaaaa"}}},
		stopStates: map[string]store.StopState{"s-aaaaaa": deviceStopState()},
	}
	h, _ := newStopReasonServer(t, fs, mtx.URL)
	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams", nil, map[string]string{"Authorization": "Bearer test-admin-token"})
	got := decodeObjects(t, rec, "streams", "path")
	wantStopFields(t, "s-aaaaaa (live)", got["s-aaaaaa"], "true", "null", "null")
}

func TestStopFieldsWhenMediaMTXDown(t *testing.T) {
	published := stopAt.Add(-time.Hour)
	fs := &fakeStore{
		streams: []store.StreamWithDevice{
			{Stream: store.Stream{ID: streamA, Name: "A", Path: "s-aaaaaa"}},
			{Stream: store.Stream{ID: streamB, Name: "B", Path: "s-bbbbbb"}},
		},
		stopStates: map[string]store.StopState{
			"s-aaaaaa": {LastPublishAt: &published},
			"s-bbbbbb": deviceStopState(),
		},
	}
	rec := doJSON(t, newTestServer(fs), http.MethodGet, "/api/v1/streams", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	got := decodeObjects(t, rec, "streams", "path")
	wantStopFields(t, "s-aaaaaa (published, no reason)", got["s-aaaaaa"], "false", "null", "null")
	wantStopFields(t, "s-bbbbbb (device_stop)", got["s-bbbbbb"], "false", "null", "null")
}

// crossTeamStopStates puts a device_stop on streamA (team A) and streamB
// (team B) of teamsFixture.
func crossTeamStopStates() map[string]store.StopState {
	return map[string]store.StopState{"s-aaa111": deviceStopState(), "s-bbb222": deviceStopState()}
}

func TestViewCarriesStopFields(t *testing.T) {
	_, mtx := newFakeLivenessMTX(t, emptyMTXBody, emptyMTXBody)
	fs := leadFixture()
	fs.stopStates = crossTeamStopStates()
	h, iss := newStopReasonServer(t, fs, mtx.URL)
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})

	// streamB belongs to a team lead-1 is not in: inaccessible to them.
	v := createView(t, h, admin, "Mixed", []string{streamA, streamB})
	retargetViewOwner(fs, v.ID, "lead-1")

	got := decodeObjects(t, viewsRequest(t, h, lead1, http.MethodGet, "/api/v1/views/"+v.ID, nil), "streams", "id")
	wantStopFields(t, "streamA (accessible)", got[streamA], "false", `"device_stop"`, stopAtJSON)
	wantStopFields(t, "streamB (inaccessible)", got[streamB], "false", "null", "null")

	fs.stopStatesErr = errors.New("boom")
	if rec := viewsRequest(t, h, lead1, http.MethodGet, "/api/v1/views/"+v.ID, nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GetStopStates error: status = %d, body %q, want 500", rec.Code, rec.Body.String())
	}
}

func TestPublicViewCarriesStopFields(t *testing.T) {
	_, mtx := newFakeLivenessMTX(t, emptyMTXBody, emptyMTXBody)
	fs := leadFixture()
	fs.stopStates = crossTeamStopStates()
	h, iss := newStopReasonServer(t, fs, mtx.URL)
	admin := iss.Mint(t, authtest.TokenOpts{Subject: "admin-1", Roles: []string{"admin"}})
	lead1 := iss.Mint(t, authtest.TokenOpts{Subject: "lead-1"})

	v := createView(t, h, admin, "Public", []string{streamA, streamB})
	retargetViewOwner(fs, v.ID, "lead-1")
	slug := publishView(t, h, lead1, v.ID, "correct-password")
	rec := publicSessionRequest(t, h, slug, map[string]any{"password": "correct-password"})
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "pv_session_"+slug {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("session: status = %d, no pv_session cookie", rec.Code)
	}

	got := decodeObjects(t, publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie), "streams", "id")
	wantStopFields(t, "streamA (accessible)", got[streamA], "false", `"device_stop"`, stopAtJSON)
	wantStopFields(t, "streamB (inaccessible)", got[streamB], "false", "null", "null")

	fs.stopStatesErr = errors.New("boom")
	if rec := publicViewRequest(t, h, http.MethodGet, "/api/v1/public/views/"+slug, cookie); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GetStopStates error: status = %d, body %q, want 500", rec.Code, rec.Body.String())
	}
}

func TestRestreamPlaybackCarriesStopFields(t *testing.T) {
	_, mtx := newFakeLivenessMTX(t, emptyMTXBody, emptyMTXBody)
	fs := restreamFixture()
	fs.stopStates = map[string]store.StopState{"s-aaa111": deviceStopState()}
	h, _ := newStopReasonServer(t, fs, mtx.URL)

	got := decodeObjects(t, postRestreamFrom(t, h, "203.0.113.1", "s-aaa111", keyBody(testRestreamKey)), "", "name")
	wantStopFields(t, "s-aaa111", got["Desk 1"], "false", `"device_stop"`, stopAtJSON)

	fs.stopStatesErr = errors.New("boom")
	if rec := postRestreamFrom(t, h, "203.0.113.1", "s-aaa111", keyBody(testRestreamKey)); rec.Code != http.StatusInternalServerError {
		t.Fatalf("GetStopStates error: status = %d, body %q, want 500", rec.Code, rec.Body.String())
	}
}
