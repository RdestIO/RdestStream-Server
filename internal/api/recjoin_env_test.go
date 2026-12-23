package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// recJoinEnv is a server with recording grouping on (RecordingJoinMaxGap
// 10m), a temporary recordings directory and a fake MediaMTX serving stream
// A (path s-aaa111): playback /list and /get, control API deletesegment and
// paths/list. The fake handler runs on its own goroutine: change list,
// deleteStatus, deleteVanishes, deleteAborts, listFail and publishing, and
// read deletes, under mu.
type recJoinEnv struct {
	h     http.Handler
	srv   *server
	fs    *fakeStore
	dir   string // stream A's directory; addPiece writes here
	token string // playback token of stream A, scope "all"

	mu sync.Mutex
	// list is what /list serves, in order: an entry is listed while its File
	// exists ("" = always), so deleting a piece's first file drops it.
	list []recJoinListEntry
	// deletes is the start of every deletesegment call (startKey form).
	deletes []string
	// deleteStatus forces the status of a deletesegment call by start
	// (startKey form); a forced call leaves the file unless deleteVanishes
	// has its start. Otherwise the call removes the file of that name, if
	// any, and answers 200.
	deleteStatus   map[string]int
	deleteVanishes map[string]bool
	// deleteAborts drops the connection of a deletesegment call by start
	// (startKey form) without an answer, after removing the file when
	// deleteVanishes has its start.
	deleteAborts map[string]bool
	// deleteReveals adds a /list entry when the call for its key deletes: a
	// session's next file that MediaMTX then lists as an entry of its own.
	// A deleting call also drops the entries without File at its start.
	deleteReveals map[string]recJoinListEntry
	// listFail makes /list answer 500.
	listFail bool
	// publishing makes /v3/paths/list report stream A ready (a publisher
	// session), with readyTime readyAt when that is set; otherwise the
	// control API answers 404 there. The server samples it every second, or
	// at once with srv.live.refresh.
	publishing bool
	readyAt    time.Time

	proxied atomic.Int64 // /get requests
}

// recJoinListEntry is one /list entry of the fake MediaMTX.
type recJoinListEntry struct {
	Start    time.Time
	Duration float64 // seconds
	File     string
}

// startKey is the form of a start time in recJoinEnv.deletes and
// deleteStatus.
func startKey(ts time.Time) string { return ts.UTC().Format(time.RFC3339Nano) }

// newRecJoinEnv builds the env; prep changes the store fixture before the
// server starts its background loops, which read the store.
func newRecJoinEnv(t *testing.T, prep ...func(*fakeStore)) *recJoinEnv {
	t.Helper()
	e := &recJoinEnv{deleteStatus: map[string]int{}, deleteVanishes: map[string]bool{}, deleteAborts: map[string]bool{},
		deleteReveals: map[string]recJoinListEntry{}}
	mtx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/list":
			e.mu.Lock()
			fail, entries := e.listFail, slices.Clone(e.list)
			e.mu.Unlock()
			if fail {
				http.Error(w, "list failed", http.StatusInternalServerError)
				return
			}
			out := []recordingSegment{}
			if r.URL.Query().Get("path") == "s-aaa111" {
				for _, en := range entries {
					if en.File != "" {
						if _, err := os.Stat(en.File); err != nil {
							continue
						}
					}
					out = append(out, recordingSegment{Start: en.Start.UTC().Format(time.RFC3339Nano), Duration: en.Duration})
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(out)
		case r.URL.Path == "/get":
			e.proxied.Add(1)
			w.Header().Set("Content-Type", "video/mp4")
			_, _ = w.Write([]byte("from-mediamtx"))
		case r.Method == http.MethodDelete && r.URL.Path == "/v3/recordings/deletesegment":
			ts, err := time.Parse(time.RFC3339Nano, r.URL.Query().Get("start"))
			if err != nil || r.URL.Query().Get("path") != "s-aaa111" {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			e.mu.Lock()
			e.deletes = append(e.deletes, startKey(ts))
			code, forced := e.deleteStatus[startKey(ts)]
			vanishes, aborts := e.deleteVanishes[startKey(ts)], e.deleteAborts[startKey(ts)]
			e.mu.Unlock()
			if aborts {
				if vanishes {
					_ = os.Remove(filepath.Join(e.dir, recmuxtest.FileName(ts)))
				}
				panic(http.ErrAbortHandler)
			}
			if !forced {
				code = http.StatusOK
			}
			if !forced || vanishes {
				_ = os.Remove(filepath.Join(e.dir, recmuxtest.FileName(ts)))
			}
			if !forced {
				e.mu.Lock()
				e.list = slices.DeleteFunc(e.list, func(en recJoinListEntry) bool { return en.File == "" && en.Start.Equal(ts) })
				if en, ok := e.deleteReveals[startKey(ts)]; ok {
					e.list = append(e.list, en)
				}
				e.mu.Unlock()
			}
			w.WriteHeader(code)
		case r.URL.Path == "/v3/paths/list":
			e.mu.Lock()
			publishing, readyAt := e.publishing, e.readyAt
			e.mu.Unlock()
			if !publishing {
				http.NotFound(w, r)
				return
			}
			item := mtxPath{Name: "s-aaa111", Ready: true}
			item.Source.Type = "rtspSession"
			if !readyAt.IsZero() {
				rt := readyAt.UTC().Format(time.RFC3339Nano)
				item.ReadyTime = &rt
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []mtxPath{item}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(mtx.Close)

	cfg := testConfig()
	cfg.MediaMTXPlaybackURL = mtx.URL
	cfg.MediaMTXAPIURL = mtx.URL
	cfg.RecordingJoinMaxGap = 10 * time.Minute
	root := t.TempDir()
	cfg.RecordingsDir = root
	e.dir = filepath.Join(root, "s-aaa111")
	if err := os.MkdirAll(e.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	e.fs = teamsFixture()
	for _, f := range prep {
		f(e.fs)
	}
	e.srv, e.h = newServer(cfg, e.fs, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.token = auth.SignPlaybackToken("test-playback-secret", "s-aaa111", auth.PlaybackScopeAll, time.Now().Add(time.Hour))
	return e
}

// addPiece writes the files of one publisher session (modification time an
// hour ago) and lists it: start of the first file, wall duration up to the
// end of the last. It returns the first segment.
func (e *recJoinEnv) addPiece(t *testing.T, segs ...recmuxtest.Segment) recmuxtest.Segment {
	t.Helper()
	if len(segs) == 0 {
		t.Fatal("addPiece without segments")
	}
	var first string
	for i, seg := range segs {
		p := recmuxtest.WriteSegment(t, e.dir, seg)
		e.touch(t, seg, time.Now().Add(-time.Hour))
		if i == 0 {
			first = p
		}
	}
	last := segs[len(segs)-1]
	wall := last.Start.Sub(segs[0].Start).Seconds() + float64(last.Parts)
	e.mu.Lock()
	e.list = append(e.list, recJoinListEntry{Start: segs[0].Start, Duration: wall, File: first})
	e.mu.Unlock()
	return segs[0]
}

// touch sets the modification time of seg's file.
func (e *recJoinEnv) touch(t *testing.T, seg recmuxtest.Segment, at time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(e.dir, recmuxtest.FileName(seg.Start)), at, at); err != nil {
		t.Fatal(err)
	}
}

// mediaURL is the recordings media URL of stream A with the env's token.
func (e *recJoinEnv) mediaURL(start time.Time, dur float64, whole bool) string {
	q := url.Values{}
	q.Set("start", start.UTC().Format(time.RFC3339Nano))
	q.Set("duration", strconv.FormatFloat(dur, 'f', -1, 64))
	q.Set("token", e.token)
	if whole {
		q.Set("whole", "1")
	}
	return "/api/v1/streams/" + streamA + "/recordings/media?" + q.Encode()
}

// publish makes stream A's publisher session ready since readyAt and has
// the server sample it.
func (e *recJoinEnv) publish(t *testing.T, readyAt time.Time) {
	t.Helper()
	e.mu.Lock()
	e.publishing, e.readyAt = true, readyAt
	e.mu.Unlock()
	e.srv.live.refresh(context.Background())
	if _, ok, _ := e.srv.live.publisherSince("s-aaa111"); !ok {
		t.Fatal("liveness does not see the publisher")
	}
}

// recordOn is a newRecJoinEnv prep that turns recording of stream A on,
// logged as switched on three hours ago (before the files tests write).
func recordOn(t *testing.T) func(*fakeStore) {
	return func(fs *fakeStore) {
		if _, _, found, err := fs.SetStreamRecordEnabled(context.Background(), streamA, true); err != nil || !found {
			t.Fatalf("record_enabled: found=%v err=%v", found, err)
		}
		fs.recordChanges[streamA] = []store.RecordChange{{At: time.Now().Add(-3 * time.Hour), Enabled: true}}
	}
}

// deleted returns the starts of the deletesegment calls so far.
func (e *recJoinEnv) deleted() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.deletes)
}

// del deletes the recording of stream A starting at start through the admin
// API.
func (e *recJoinEnv) del(t *testing.T, start time.Time) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, e.h, http.MethodDelete,
		"/api/v1/admin/streams/"+streamA+"/recordings?start="+url.QueryEscape(startKey(start)), nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
}

// delSeen deletes the recording of stream A starting at start as the panel
// does, with the end the list showed (passed verbatim).
func (e *recJoinEnv) delSeen(t *testing.T, start time.Time, end string) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, e.h, http.MethodDelete,
		"/api/v1/admin/streams/"+streamA+"/recordings?start="+url.QueryEscape(startKey(start))+"&end="+url.QueryEscape(end), nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
}

// groups returns serverRecordings of stream A.
func (e *recJoinEnv) groups(t *testing.T) []recGroup {
	t.Helper()
	ctx := context.Background()
	st, found, err := e.fs.GetStreamByID(ctx, streamA)
	if err != nil || !found {
		t.Fatalf("stream A: found=%v err=%v", found, err)
	}
	groups, err := e.srv.serverRecordings(ctx, st)
	if err != nil {
		t.Fatalf("serverRecordings: %v", err)
	}
	return groups
}
