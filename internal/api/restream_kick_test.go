package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// fakeReaderMTX is a MediaMTX API whose path has readers, each a session
// with a user and a creation time; kicks are recorded and drop the reader.
type fakeReaderMTX struct {
	mu      sync.Mutex
	path    string
	readers map[string]fakeReader // by session id
	kicked  []string
}

type fakeReader struct {
	typ, collection, user string
	created               time.Time
}

func newFakeReaderMTX(t *testing.T, path string, readers map[string]fakeReader) (*fakeReaderMTX, *httptest.Server) {
	t.Helper()
	f := &fakeReaderMTX{path: path, readers: readers}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/v3/paths/get/"+f.path {
			type ref struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			}
			body := struct {
				Name    string `json:"name"`
				Ready   bool   `json:"ready"`
				Source  ref    `json:"source"`
				Readers []ref  `json:"readers"`
			}{Name: f.path, Ready: true, Source: ref{"rtspSession", "publisher"}, Readers: []ref{}}
			for id, rd := range f.readers {
				body.Readers = append(body.Readers, ref{rd.typ, id})
			}
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		for id, rd := range f.readers {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v3/"+rd.collection+"/get/"+id:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": id, "created": rd.created.Format(time.RFC3339Nano), "state": "read", "path": f.path, "user": rd.user,
				})
				return
			case r.Method == http.MethodPost && r.URL.Path == "/v3/"+rd.collection+"/kick/"+id:
				f.kicked = append(f.kicked, id)
				delete(f.readers, id)
				return
			}
		}
		if strings.HasSuffix(r.URL.Path, "/list") {
			_, _ = w.Write([]byte(`{"itemCount":0,"pageCount":1,"items":[]}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeReaderMTX) kicks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.kicked...)
	slices.Sort(out)
	return out
}

func (f *fakeReaderMTX) add(id string, rd fakeReader) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readers[id] = rd
}

// Rotating or disabling the restream key ends the sessions that read with
// the old key or an embed token signed with it, over RTSP, SRT, RTMP and
// WebRTC (HLS is off); panel viewers, the server's own reads and readers
// that joined with the new key stay.
func TestRestreamKeyChangeKicksOldReaders(t *testing.T) {
	for _, tc := range []struct {
		name string
		call func(h http.Handler) *httptest.ResponseRecorder
	}{
		{"rotate", func(h http.Handler) *httptest.ResponseRecorder {
			return doJSON(t, h, http.MethodPost, "/api/v1/admin/streams/"+streamA+"/restream/rotate", nil,
				map[string]string{"Authorization": "Bearer test-admin-token"})
		}},
		{"disable", func(h http.Handler) *httptest.ResponseRecorder {
			return doJSON(t, h, http.MethodPut, "/api/v1/admin/streams/"+streamA+"/restream", map[string]bool{"enabled": false},
				map[string]string{"Authorization": "Bearer test-admin-token"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := time.Now().Add(-time.Minute)
			mtx, srv := newFakeReaderMTX(t, "s-aaa111", map[string]fakeReader{
				"vlc":     {"rtspSession", "rtspsessions", auth.RestreamUser, old},
				"obs":     {"srtConn", "srtconns", auth.RestreamUser, old},
				"rtmp":    {"rtmpConn", "rtmpconns", auth.RestreamUser, old},
				"embed":   {"webRTCSession", "webrtcsessions", auth.EmbedUser, old},
				"panel":   {"webRTCSession", "webrtcsessions", auth.PlaybackUser, old},
				"android": {"rtspSession", "rtspsessions", auth.PlaybackUser, old},
			})
			cfg := testConfig()
			cfg.MediaMTXAPIURL = srv.URL
			_, h := newKickServer(t, cfg, restreamFixture(), nil)

			if rec := tc.call(h); rec.Code != http.StatusOK {
				t.Fatalf("status = %d body %q", rec.Code, rec.Body.String())
			}
			// A reader of the new key joining after the change stays; one that
			// authenticated with the old key just before it but joined the path
			// only afterwards is caught by a later round.
			time.Sleep(200 * time.Millisecond)
			mtx.add("new-key", fakeReader{"rtspSession", "rtspsessions", auth.RestreamUser, time.Now()})
			mtx.add("late", fakeReader{"webRTCSession", "webrtcsessions", auth.EmbedUser, time.Now().Add(-300 * time.Millisecond)})

			want := []string{"embed", "late", "obs", "rtmp", "vlc"}
			deadline := time.Now().Add(staleKickIdlePause + 3*time.Second)
			for !slices.Equal(mtx.kicks(), want) && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if got := mtx.kicks(); !slices.Equal(got, want) {
				t.Fatalf("kicked %v, want %v", got, want)
			}
		})
	}
}

// keyWriteHookStore runs during inside SetRestreamKey, before the write.
type keyWriteHookStore struct {
	Store
	during func()
}

func (s *keyWriteHookStore) SetRestreamKey(ctx context.Context, streamID, key string) (store.Stream, bool, error) {
	s.during()
	return s.Store.SetRestreamKey(ctx, streamID, key)
}

// A reader that authenticates with the old key while the new one is being
// written (its session created during the write) is ended too: the kick's
// cutoff is taken after the write, when no hook call can see the old key.
func TestRestreamKeyChangeKicksReaderDuringWrite(t *testing.T) {
	mtx, srv := newFakeReaderMTX(t, "s-aaa111", map[string]fakeReader{})
	cfg := testConfig()
	cfg.MediaMTXAPIURL = srv.URL
	st := &keyWriteHookStore{Store: restreamFixture(), during: func() {
		time.Sleep(5 * time.Millisecond)
		mtx.add("racer", fakeReader{"rtspSession", "rtspsessions", auth.RestreamUser, time.Now()})
		time.Sleep(5 * time.Millisecond)
	}}
	_, h := newKickServer(t, cfg, st, nil)
	rec := doJSON(t, h, http.MethodPost, "/api/v1/admin/streams/"+streamA+"/restream/rotate", nil,
		map[string]string{"Authorization": "Bearer test-admin-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %q", rec.Code, rec.Body.String())
	}
	deadline := time.Now().Add(time.Second)
	for len(mtx.kicks()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := mtx.kicks(); !slices.Equal(got, []string{"racer"}) {
		t.Fatalf("kicked %v, want [racer]", got)
	}
}

// Embed tokens are accepted only under the embed user, so a key change can
// tell embed viewers from panel viewers.
func TestEmbedTokenNeedsEmbedUser(t *testing.T) {
	h := newTestServer(restreamFixture())
	tok := auth.SignPlaybackToken(auth.RestreamPlaybackSecret("test-playback-secret", testRestreamKey), "s-aaa111", auth.PlaybackScopeLive, time.Now().Add(time.Minute))
	for user, want := range map[string]int{auth.EmbedUser: http.StatusOK, auth.PlaybackUser: http.StatusUnauthorized, auth.RestreamUser: http.StatusUnauthorized} {
		rec := doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth",
			map[string]string{"action": "read", "path": "s-aaa111", "user": user, "password": tok, "protocol": "webrtc"}, nil)
		if rec.Code != want {
			t.Errorf("embed token as %q: status %d, want %d", user, rec.Code, want)
		}
	}
	panel := auth.SignPlaybackToken("test-playback-secret", "s-aaa111", auth.PlaybackScopeLive, time.Now().Add(time.Minute))
	rec := doJSON(t, h, http.MethodPost, "/api/v1/mediamtx/auth",
		map[string]string{"action": "read", "path": "s-aaa111", "user": auth.EmbedUser, "password": panel, "protocol": "webrtc"}, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("panel token as %q: status %d, want 401", auth.EmbedUser, rec.Code)
	}
}
