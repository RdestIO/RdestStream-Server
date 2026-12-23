package api

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestRedactPath(t *testing.T) {
	const tok = "AAAAAAbbbbbbccccccddddddeeeeeeffffffggggggh" // 43 chars
	cases := []struct{ in, want string }{
		{"/api/v1/public/invites/" + tok, "/api/v1/public/invites/AAAAAA…"},
		{"/api/v1/public/invites/" + tok + "/register", "/api/v1/public/invites/AAAAAA…/register"},
		{"/invite/" + tok, "/invite/AAAAAA…"},
		{"/api/v1/public/invites/abc", "/api/v1/public/invites/abc"},
		{"/invite/abc/", "/invite/abc/"},
		{"/api/v1/admin/invites/11111111-2222-3333-4444-555555555555", "/api/v1/admin/invites/11111111-2222-3333-4444-555555555555"},
		{"/p/some-slug", "/p/some-slug"},
		{"/", "/"},
	}
	for _, c := range cases {
		if got := redactPath(c.in); got != c.want {
			t.Errorf("redactPath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// lockedBuffer is a bytes.Buffer safe for the server's background loggers
// (reconciler, user sync) writing while the test reads.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestAccessLogNeverRecordsRestreamKey pins that the request logger writes
// the URL path only: the restream key rides in ?key= on the SPA
// route /embed/{path} and in the JSON body of the public playback endpoint,
// and neither may reach the access log.
func TestAccessLogNeverRecordsRestreamKey(t *testing.T) {
	var buf lockedBuffer
	h := New(testConfig(), restreamFixture(), nil, nil, slog.New(slog.NewTextHandler(&buf, nil)))

	doJSON(t, h, http.MethodGet, "/embed/s-aaa111?key="+testRestreamKey, nil, nil)
	doJSON(t, h, http.MethodPost, "/api/v1/public/restream/s-aaa111/playback", map[string]string{"key": testRestreamKey}, nil)

	logged := buf.String()
	for _, want := range []string{"path=/embed/s-aaa111", "path=/api/v1/public/restream/s-aaa111/playback"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("access log missing %q:\n%s", want, logged)
		}
	}
	if strings.Contains(logged, testRestreamKey) {
		t.Fatalf("access log leaked the restream key:\n%s", logged)
	}
}
