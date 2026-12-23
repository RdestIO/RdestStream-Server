package api

// Nameable recordings: admin-set labels of recorded segments
// (PUT /admin/streams/{id}/recordings/label + merge into the list).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth/authtest"
)

const labelURL = "/api/v1/admin/streams/"

func labelOf(t *testing.T, fs *fakeStore, streamID, start string) (string, bool) {
	t.Helper()
	ts, err := time.Parse(time.RFC3339Nano, start)
	if err != nil {
		t.Fatalf("parse start %q: %v", start, err)
	}
	name, ok := fs.recLabels[streamID][ts.UnixNano()]
	return name, ok
}

func TestRecordingLabelPut(t *testing.T) {
	fs := teamsFixture()
	h := newTestServer(fs)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}
	const start = "2026-07-23T06:00:00.123456Z"
	put := func(body map[string]any) *httptest.ResponseRecorder {
		return doJSON(t, h, http.MethodPut, labelURL+streamA+"/recordings/label", body, adm)
	}

	// Set.
	rec := put(map[string]any{"start": start, "name": "Morning test"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("set: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if name, ok := labelOf(t, fs, streamA, start); !ok || name != "Morning test" {
		t.Fatalf("label after set = %q (present=%v)", name, ok)
	}

	// Overwrite (whitespace around the name is trimmed).
	rec = put(map[string]any{"start": start, "name": "  Night shift "})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("overwrite: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if name, _ := labelOf(t, fs, streamA, start); name != "Night shift" {
		t.Fatalf("label after overwrite = %q", name)
	}

	// Clear with an empty name; whitespace-only counts as empty too.
	for _, empty := range []string{"", "   "} {
		rec = put(map[string]any{"start": start, "name": "back"})
		if rec.Code != http.StatusNoContent {
			t.Fatalf("re-set: status=%d", rec.Code)
		}
		rec = put(map[string]any{"start": start, "name": empty})
		if rec.Code != http.StatusNoContent {
			t.Fatalf("clear %q: status=%d body=%q", empty, rec.Code, rec.Body.String())
		}
		if name, ok := labelOf(t, fs, streamA, start); ok {
			t.Fatalf("label survived clear %q: %q", empty, name)
		}
	}

	// Invalid start → 400.
	rec = put(map[string]any{"start": "not-a-time", "name": "x"})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_start" {
		t.Fatalf("bad start: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Unknown stream and malformed id → 404.
	for _, id := range []string{"44444444-4444-4444-4444-444444444444", "not-a-uuid"} {
		rec = doJSON(t, h, http.MethodPut, labelURL+id+"/recordings/label",
			map[string]any{"start": start, "name": "x"}, adm)
		if rec.Code != http.StatusNotFound || errCode(t, rec) != "stream_not_found" {
			t.Fatalf("id %q: status=%d body=%q, want 404 stream_not_found", id, rec.Code, rec.Body.String())
		}
	}
}

func TestRecordingLabelAdminOnly(t *testing.T) {
	fs := teamsFixture()
	h, iss := newStage5Server(t, fs, "")
	body := map[string]any{"start": "2026-07-23T06:00:00Z", "name": "x"}
	url := labelURL + streamA + "/recordings/label"

	// No token / garbage token → 401.
	for name, hdr := range map[string]map[string]string{
		"no token":  nil,
		"bad token": {"Authorization": "Bearer garbage"},
	} {
		rec := doJSON(t, h, http.MethodPut, url, body, hdr)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status=%d, want 401", name, rec.Code)
		}
	}

	// Valid JWT without the admin role → 403 (even a team member of the stream).
	member := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})}
	rec := doJSON(t, h, http.MethodPut, url, body, member)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin: status=%d body=%q, want 403", rec.Code, rec.Body.String())
	}
	if len(fs.recLabels[streamA]) != 0 {
		t.Fatalf("denied requests must not write labels: %v", fs.recLabels)
	}

	// Admin JWT works.
	admin := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "boss", Roles: []string{"admin"}})}
	rec = doJSON(t, h, http.MethodPut, url, body, admin)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("admin jwt: status=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestRecordingsListMergesLabels(t *testing.T) {
	// Use relative timestamps to ensure the test remains valid over time.
	// Segments must be recent enough to avoid the 31-day prune window.
	// Assign deterministic fractional seconds so server's time.RFC3339Nano formatting
	// (which trims trailing zeros) produces predictable output that matches expected strings.
	now := time.Now()
	olderUTC := now.Add(-6 * time.Hour).Truncate(time.Second).Add(123456 * time.Microsecond).UTC()
	newerUTC := now.Add(-2 * time.Hour).Truncate(time.Second).UTC() // whole second, no fraction

	// Format using time.RFC3339Nano, which the server uses. This trims trailing zeros,
	// so .123456000 becomes .123456 and whole seconds remain whole (.000000 becomes no fraction).
	olderUTCStr := olderUTC.Format(time.RFC3339Nano)
	newerUTCStr := newerUTC.Format(time.RFC3339Nano)

	// Older segment in the playback response: same moment but displayed with +02:00 offset.
	// This tests that the handler correctly normalizes timestamps to UTC regardless of input offset.
	// Use time.RFC3339Nano here too for consistency.
	loc02 := time.FixedZone("", 2*3600) // +02:00 offset
	olderIn02 := olderUTC.In(loc02)
	olderWithOffset := olderIn02.Format(time.RFC3339Nano)

	playback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := fmt.Sprintf(`[
			{"start": "%s", "duration": 61.5, "url": "ignored"},
			{"start": "%s", "duration": 12, "url": "ignored"}
		]`, olderWithOffset, newerUTCStr)
		_, _ = w.Write([]byte(body))
	}))
	defer playback.Close()

	fs := teamsFixture()
	h, iss := newStage5Server(t, fs, playback.URL)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	// Label the older segment by its normalized UTC start; also plant a
	// label at a start with no matching segment — it must not surface.
	rec := doJSON(t, h, http.MethodPut, labelURL+streamA+"/recordings/label",
		map[string]any{"start": olderUTCStr, "name": "Morning test"}, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("label put: status=%d body=%q", rec.Code, rec.Body.String())
	}

	// Plant an orphan label (no matching segment).
	orphanTime := now.Add(-4 * time.Hour).UTC()
	orphanStart := orphanTime.Format(time.RFC3339Nano)
	rec = doJSON(t, h, http.MethodPut, labelURL+streamA+"/recordings/label",
		map[string]any{"start": orphanStart, "name": "Phantom"}, adm)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("orphan label put: status=%d", rec.Code)
	}

	// Viewers see the labels (team member, not admin).
	member := map[string]string{"Authorization": "Bearer " + iss.Mint(t, authtest.TokenOpts{Subject: "member-1"})}
	rec = doJSON(t, h, http.MethodGet, "/api/v1/streams/"+streamA+"/recordings", nil, member)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status=%d body=%q", rec.Code, rec.Body.String())
	}
	var resp struct {
		Recordings []struct {
			Start string  `json:"start"`
			Name  *string `json:"name"`
		} `json:"recordings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Recordings) != 2 {
		t.Fatalf("recordings = %+v", resp.Recordings)
	}
	// Newest first: [0] unlabeled → name null, [1] labeled.
	if resp.Recordings[0].Start != newerUTCStr || resp.Recordings[0].Name != nil {
		t.Fatalf("recordings[0] = %+v", resp.Recordings[0])
	}
	if resp.Recordings[1].Start != olderUTCStr ||
		resp.Recordings[1].Name == nil || *resp.Recordings[1].Name != "Morning test" {
		t.Fatalf("recordings[1] = %+v", resp.Recordings[1])
	}
}

func TestRecordingsListPrunesOldLabels(t *testing.T) {
	playback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer playback.Close()

	fs := teamsFixture()
	h, _ := newStage5Server(t, fs, playback.URL)
	adm := map[string]string{"Authorization": "Bearer test-admin-token"}

	oldStart := time.Now().Add(-32 * 24 * time.Hour).UTC().Format(time.RFC3339Nano)
	freshStart := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	for _, c := range []struct{ start, name string }{
		{oldStart, "Old"}, {freshStart, "Fresh"},
	} {
		rec := doJSON(t, h, http.MethodPut, labelURL+streamA+"/recordings/label",
			map[string]any{"start": c.start, "name": c.name}, adm)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("put %q: status=%d", c.name, rec.Code)
		}
	}

	// Listing prunes labels older than 31 days, keeps fresh ones.
	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams/"+streamA+"/recordings", nil, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status=%d body=%q", rec.Code, rec.Body.String())
	}
	if _, ok := labelOf(t, fs, streamA, oldStart); ok {
		t.Fatalf("old label survived the opportunistic prune")
	}
	if name, ok := labelOf(t, fs, streamA, freshStart); !ok || name != "Fresh" {
		t.Fatalf("fresh label lost: %q present=%v", name, ok)
	}
}

func TestRecordingsListPrunesRecordChanges(t *testing.T) {
	playback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer playback.Close()

	fs := teamsFixture()
	h, _ := newStage5Server(t, fs, playback.URL)
	rec := doJSON(t, h, http.MethodGet, "/api/v1/streams/"+streamA+"/recordings", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status=%d body=%q", rec.Code, rec.Body.String())
	}
	want := time.Now().Add(-720 * time.Hour)
	if got := fs.recordChangesPrunedBefore; got.Before(want.Add(-time.Minute)) || got.After(want.Add(time.Minute)) {
		t.Fatalf("record changes pruned before %v, want %v ± 1 min", got, want)
	}
}
