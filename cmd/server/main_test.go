package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/api"
	"github.com/RdestIO/RdestStream-Server/internal/config"
)

func waitFor[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: not within 2 s", what)
		var zero T
		return zero
	}
}

type flushCall struct {
	left    time.Duration // to the context's deadline; 0 = none
	handled bool          // the request in progress had been answered
}

// On the first signal serve begins the statistics' shutdown, shuts the
// server down, letting the request in progress finish, then flushes the
// statistics within api.StatsFlushBound and returns once the flush has. The
// second signal is not read.
func TestServeShutsDownThenFlushes(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var handled atomic.Bool
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		handled.Store(true)
		w.WriteHeader(http.StatusNoContent)
	})}
	var begins atomic.Int32
	var begunFirst atomic.Bool // Begin came before the HTTP shutdown began
	shutdownBegan := make(chan struct{})
	srv.RegisterOnShutdown(func() {
		begunFirst.Store(begins.Load() == 1)
		close(shutdownBegan)
	})
	flushes := make(chan flushCall, 2)
	flushRelease := make(chan struct{})
	flush := func(ctx context.Context) {
		var c flushCall
		if d, ok := ctx.Deadline(); ok {
			c.left = time.Until(d)
		}
		c.handled = handled.Load()
		flushes <- c
		<-flushRelease
	}
	sig := make(chan os.Signal, 2)
	served := make(chan error, 1)
	go func() {
		stats := api.StatsShutdown{Begin: func() { begins.Add(1) }, Flush: flush}
		served <- serve(srv, func() error { return srv.Serve(ln) }, sig, stats, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()

	answered := make(chan int, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/")
		if err != nil {
			answered <- 0
			return
		}
		resp.Body.Close()
		answered <- resp.StatusCode
	}()
	waitFor(t, entered, "request reaches the handler")
	sig <- syscall.SIGTERM
	sig <- syscall.SIGTERM
	waitFor(t, shutdownBegan, "shutdown begins")
	if !begunFirst.Load() {
		t.Fatal("the HTTP shutdown began before the statistics' shutdown")
	}
	select {
	case c := <-flushes:
		t.Fatalf("flush started while a request was running: %+v", c)
	default:
	}

	close(release)
	if code := waitFor(t, answered, "the running request's answer"); code != http.StatusNoContent {
		t.Fatalf("running request: status %d, want 204", code)
	}
	c := waitFor(t, flushes, "flush starts")
	if !c.handled {
		t.Fatal("flush started before the running request was answered")
	}
	if c.left <= api.StatsFlushBound-time.Second || c.left > api.StatsFlushBound {
		t.Fatalf("flush deadline in %v, want about %v", c.left, api.StatsFlushBound)
	}
	select {
	case err := <-served:
		t.Fatalf("serve returned %v before the flush did", err)
	default:
	}
	close(flushRelease)
	if err := waitFor(t, served, "serve returns"); err != nil {
		t.Fatalf("serve = %v, want nil", err)
	}
	if len(flushes) != 0 || len(sig) != 1 || begins.Load() != 1 {
		t.Fatalf("flushes after the first = %d, unread signals = %d, begins = %d; want 0, 1 and 1", len(flushes), len(sig), begins.Load())
	}
}

// A listen error comes back at once; the statistics are left alone.
func TestServeListenError(t *testing.T) {
	boom := errors.New("address already in use")
	calls := make(chan string, 2)
	stats := api.StatsShutdown{Begin: func() { calls <- "begin" }, Flush: func(context.Context) { calls <- "flush" }}
	err := serve(&http.Server{}, func() error { return boom }, make(chan os.Signal), stats, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !errors.Is(err, boom) || len(calls) != 0 {
		t.Fatalf("serve = %v, statistics calls %d; want %v and none", err, len(calls), boom)
	}
}

// blockingCloser is a store whose Close waits for release.
type blockingCloser struct {
	release chan struct{}
	closed  atomic.Bool
}

func (c *blockingCloser) Close() {
	<-c.release
	c.closed.Store(true)
}

// lockedLog is a bytes buffer for a logger, safe to read while written.
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// closeStore returns once the store has closed or, when the close still
// waits as ctx ends (a hung database), at once with one warning.
func TestCloseStoreBounded(t *testing.T) {
	t.Run("closes", func(t *testing.T) {
		var logs lockedLog
		c := &blockingCloser{release: make(chan struct{})}
		close(c.release)
		done := make(chan struct{})
		go func() {
			closeStore(context.Background(), c, slog.New(slog.NewTextHandler(&logs, nil)))
			close(done)
		}()
		waitFor(t, done, "closeStore returns")
		if !c.closed.Load() || logs.String() != "" {
			t.Fatalf("closed = %v, logs %q; want true and none", c.closed.Load(), logs.String())
		}
	})

	t.Run("hung", func(t *testing.T) {
		var logs lockedLog
		c := &blockingCloser{release: make(chan struct{})}
		t.Cleanup(func() { close(c.release) })
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			closeStore(ctx, c, slog.New(slog.NewTextHandler(&logs, nil)))
			close(done)
		}()
		cancel()
		waitFor(t, done, "closeStore returns once its context ends")
		if c.closed.Load() || !strings.Contains(logs.String(), `level=WARN msg="store close abandoned"`) {
			t.Fatalf("closed = %v, logs %q; want false and one store close abandoned line", c.closed.Load(), logs.String())
		}
	})
}

// The whole shutdown (running requests, the statistics flush, the store
// close) ends at least 2 s before the stop grace period of the server
// service in both compose files.
func TestShutdownBudgetFitsGracePeriod(t *testing.T) {
	budget := shutdownTimeout + api.StatsFlushBound + storeCloseBound
	re := regexp.MustCompile(`(?m)^\s*stop_grace_period:\s*(\d+)s\s*$`)
	for _, name := range []string{"../../compose.dev.yaml", "../../compose.yaml"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		m := re.FindAllStringSubmatch(string(b), -1)
		if len(m) != 1 {
			t.Fatalf("%s: %d stop_grace_period lines, want 1 (server)", name, len(m))
		}
		grace, err := time.ParseDuration(m[0][1] + "s")
		if err != nil {
			t.Fatal(err)
		}
		if budget+2*time.Second > grace {
			t.Fatalf("%s: shutdown budget %v + 2 s margin exceeds stop_grace_period %v", name, budget, grace)
		}
	}
}

// An unset APP_DOMAIN takes the Caddyfile default, a snippet name, so the
// download site does not exist. Caddy reads an empty value as an empty site
// address and refuses the whole file, so compose maps empty to the same default.
func TestAppDomainDefaultIsSharedSnippetName(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	site := regexp.MustCompile(`(?m)^\{\$APP_DOMAIN:(\([a-z_]+\))\} \{$`).FindAllStringSubmatch(read("../../deploy/Caddyfile"), -1)
	env := regexp.MustCompile(`(?m)^ {6}APP_DOMAIN: \$\{APP_DOMAIN:-(\([a-z_]+\))\}$`).FindAllStringSubmatch(read("../../compose.yaml"), -1)
	if len(site) != 1 || len(env) != 1 {
		t.Fatalf("deploy/Caddyfile: %d {$APP_DOMAIN:(…)} site lines, compose.yaml: %d APP_DOMAIN: ${APP_DOMAIN:-(…)} lines; want 1 each", len(site), len(env))
	}
	if site[0][1] != env[0][1] {
		t.Fatalf("Caddyfile default %s, compose default %s; want the same", site[0][1], env[0][1])
	}
	if strings.Contains(read("../../deploy/Caddyfile"), "import "+site[0][1][1:len(site[0][1])-1]) {
		t.Fatalf("Caddyfile imports the APP_DOMAIN default snippet %s", site[0][1])
	}
	if !regexp.MustCompile(`(?m)^APP_DOMAIN=`).MatchString(read("../../.env.example")) {
		t.Fatal(".env.example has no APP_DOMAIN= line")
	}
}

const usageLine = "usage: server [gen-env [--new] | bootstrap | certsync | check-config]"

func TestUnknownSubcommandExits2(t *testing.T) {
	for _, args := range [][]string{{"serve"}, {"--help"}, {"gen-env", ".env"}} {
		var stdout, stderr bytes.Buffer
		code := run(args, strings.NewReader(""), &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), usageLine) {
			t.Errorf("run(%q) = %d, stdout %q, stderr %q; want 2, nothing and the usage", args, code, stdout.String(), stderr.String())
		}
	}
}

// bootstrap takes no argument, and an invalid environment exits 2 naming
// the variable before any request.
func TestBootstrapUsageAndEnvironmentErrorsExit2(t *testing.T) {
	for _, k := range []string{"AUTH_DOMAIN", "PANEL_DOMAIN", "ADMIN_EMAIL", "SMTP_HOST"} {
		t.Setenv(k, "")
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"bootstrap", "now"}, usageLine},
		{[]string{"bootstrap"}, "AUTH_DOMAIN"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(tc.args, strings.NewReader(""), &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("run(%q) = %d, stdout %q, stderr %q; want 2, nothing and %q", tc.args, code, stdout.String(), stderr.String(), tc.want)
		}
	}
}

// gen-env runs where config.Load fails: no required variable is set and the
// bootstrap file is malformed.
func TestGenEnvDoesNotRequireConfig(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "rdeststream.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BOOTSTRAP_FILE", bad)
	for _, k := range []string{"DB_URL", "PUBLIC_RTSP_HOST", "PLAYBACK_SECRET", "ADMIN_TOKEN", "ZITADEL_ISSUER"} {
		t.Setenv(k, "")
	}
	if _, err := config.Load(); err == nil {
		t.Fatal("config.Load succeeded; the test environment must make it fail")
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"gen-env"}, strings.NewReader("PLAYBACK_SECRET=x\n"), &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 {
		t.Fatalf("run(gen-env) = %d, stderr %q; want 0 and nothing", code, stderr.String())
	}
	wantGenEnvKeys(t, stdout.String(), "POSTGRES_PASSWORD ZITADEL_DB_PASSWORD MEDIAMTX_HOOK_SECRET ZITADEL_LOGIN_COOKIE_SECRET ZITADEL_MASTERKEY ADMIN_INITIAL_PASSWORD")
}

// wantGenEnvKeys fails the test unless out is the gen-env comment line
// followed by KEY=value lines for want (space-separated), in order.
func wantGenEnvKeys(t *testing.T, out, want string) {
	t.Helper()
	var keys []string
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n")[1:] {
		k, _, _ := strings.Cut(line, "=")
		keys = append(keys, k)
	}
	if !strings.HasPrefix(out, "# Generated by gen-env\n") || strings.Join(keys, " ") != want {
		t.Fatalf("stdout keys %v (%d bytes); want the comment line, then %s", keys, len(out), want)
	}
}

const emptyStdinMsg = "gen-env: no .env content on stdin. Run: docker run --rm -i <image> gen-env < .env >> .env  (use --new to generate a full set without an existing file)\n"

// Without -i, docker run gives the container an empty stdin; generating a
// full set then would replace every existing secret.
func TestGenEnvWithEmptyStdinExits2AndWritesNothing(t *testing.T) {
	for _, in := range []string{"", " \n\r\n\t"} {
		var stdout, stderr bytes.Buffer
		code := run([]string{"gen-env"}, strings.NewReader(in), &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || stderr.String() != emptyStdinMsg {
			t.Errorf("stdin %q: run(gen-env) = %d, stdout %d bytes, stderr %q; want 2, nothing and %q", in, code, stdout.Len(), stderr.String(), emptyStdinMsg)
		}
	}
}

// A .env that genenv.Generate refuses gives a non-zero exit and no output to
// append.
func TestGenEnvRefusalExitsNonZeroAndWritesNothing(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"gen-env"}, strings.NewReader("PANEL_DOMAIN=stream.example.com\nFOO=\"open\n"), &stdout, &stderr)
	if code == 0 || stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), "gen-env: line 2: ") {
		t.Fatalf("run(gen-env) = %d, stdout %d bytes, stderr %q; want non-zero, nothing and the refused line", code, stdout.Len(), stderr.String())
	}
}

// readRecorder is a stdin that records whether it was read.
type readRecorder struct{ read bool }

func (r *readRecorder) Read([]byte) (int, error) {
	r.read = true
	return 0, io.EOF
}

func TestGenEnvNewGeneratesAllKeys(t *testing.T) {
	stdin := &readRecorder{}
	var stdout, stderr bytes.Buffer
	code := run([]string{"gen-env", "--new"}, stdin, &stdout, &stderr)
	if code != 0 || stderr.Len() != 0 || stdin.read {
		t.Fatalf("run(gen-env --new) = %d, stderr %q, stdin read %v; want 0, nothing and false", code, stderr.String(), stdin.read)
	}
	wantGenEnvKeys(t, stdout.String(), "POSTGRES_PASSWORD ZITADEL_DB_PASSWORD PLAYBACK_SECRET MEDIAMTX_HOOK_SECRET ZITADEL_LOGIN_COOKIE_SECRET ZITADEL_MASTERKEY ADMIN_INITIAL_PASSWORD")
}

func TestGenEnvNewWithExtraArgumentExits2(t *testing.T) {
	for _, args := range [][]string{{"gen-env", "--new", ".env"}, {"gen-env", "--new", "--new"}, {"gen-env", ".env", "--new"}} {
		var stdout, stderr bytes.Buffer
		code := run(args, strings.NewReader("FOO=bar\n"), &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), usageLine) {
			t.Errorf("run(%q) = %d, stdout %d bytes, stderr %q; want 2, nothing and the usage", args, code, stdout.Len(), stderr.String())
		}
	}
}

// A configuration error reaches stderr verbatim, one violation per line, not
// through the logger, which would escape the newlines.
func TestConfigErrorIsPrintedOneViolationPerLine(t *testing.T) {
	for k, v := range map[string]string{
		"BOOTSTRAP_FILE":       filepath.Join(t.TempDir(), "absent.json"),
		"DEV_MODE":             "",
		"DB_URL":               "postgres://rdeststream:pw@postgres:5432/rdeststream",
		"PUBLIC_RTSP_HOST":     "rtc.example.com",
		"MEDIAMTX_HOOK_SECRET": "short",
		"PLAYBACK_SECRET":      "change-me-playback-secret",
		"ADMIN_TOKEN":          "short",
		"ZITADEL_ISSUER":       "",
	} {
		t.Setenv(k, v)
	}
	_, err := config.Load()
	if err == nil {
		t.Fatal("config.Load succeeded; the test environment must make it fail")
	}

	var stdout, stderr bytes.Buffer
	code := run(nil, strings.NewReader(""), &stdout, &stderr)
	if code != 1 || stdout.Len() != 0 {
		t.Fatalf("run() = %d, stdout %q; want 1 and nothing", code, stdout.String())
	}
	if stderr.String() != err.Error()+"\n" {
		t.Fatalf("stderr %q, want %q", stderr.String(), err.Error()+"\n")
	}
	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	var vars []string
	for _, l := range lines[1:] {
		name, _, _ := strings.Cut(l, ": ")
		vars = append(vars, name)
	}
	slices.Sort(vars)
	if lines[0] != "unsafe configuration:" || strings.Join(vars, " ") != "ADMIN_TOKEN MEDIAMTX_HOOK_SECRET PLAYBACK_SECRET" {
		t.Fatalf("stderr lines %q; want the heading, then one line each for ADMIN_TOKEN, MEDIAMTX_HOOK_SECRET, PLAYBACK_SECRET", lines)
	}
}

// check-config runs the server's configuration checks and nothing else:
// exit 0 and one line on stdout when the server would start, exit 1 and the
// error on stderr, one violation per line, when it would refuse. It does not
// connect to the database.
func TestCheckConfig(t *testing.T) {
	base := map[string]string{
		"BOOTSTRAP_FILE":       filepath.Join(t.TempDir(), "absent.json"),
		"BOOTSTRAP_REQUIRED":   "",
		"DEV_MODE":             "",
		"DB_URL":               "postgres://rdeststream:not-a-placeholder@192.0.2.1:5432/rdeststream?connect_timeout=1",
		"PUBLIC_RTSP_HOST":     "rtc.example.com",
		"MEDIAMTX_HOOK_SECRET": "",
		"PLAYBACK_SECRET":      strings.Repeat("p", 32),
		"ADMIN_TOKEN":          strings.Repeat("a", 32),
		"ZITADEL_ISSUER":       "",
		"TRUSTED_PROXIES":      "caddy",
		"EMAIL_ENABLED":        "",
	}
	for k, v := range base {
		t.Setenv(k, v)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"check-config"}, strings.NewReader(""), &stdout, &stderr); code != 0 || stdout.String() != "check-config: ok\n" || stderr.Len() != 0 {
		t.Fatalf("valid configuration: exit %d, stdout %q, stderr %q; want 0, \"check-config: ok\"", code, stdout.String(), stderr.String())
	}

	t.Setenv("PLAYBACK_SECRET", "change-me-playback-secret")
	t.Setenv("ZITADEL_ISSUER", "https://auth.example.com")
	_, err := config.Load()
	if err == nil {
		t.Fatal("config.Load succeeded; the test environment must make it fail")
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"check-config"}, strings.NewReader(""), &stdout, &stderr); code != 1 || stdout.Len() != 0 || stderr.String() != err.Error()+"\n" {
		t.Fatalf("refused configuration: exit %d, stdout %q, stderr %q; want 1 and %q", code, stdout.String(), stderr.String(), err.Error()+"\n")
	}
	for _, name := range []string{"PLAYBACK_SECRET", "ZITADEL_CLIENT_ID", "ZITADEL_PROJECT_ID"} {
		if !strings.Contains(stderr.String(), name+": ") {
			t.Errorf("stderr %q does not name %s", stderr.String(), name)
		}
	}

	stderr.Reset()
	if code := run([]string{"check-config", "now"}, strings.NewReader(""), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "usage:") {
		t.Fatalf("extra argument: exit %d, stderr %q; want 2 and the usage", code, stderr.String())
	}
}

// certsync takes no argument, and an empty CERTSYNC_HOST or an invalid
// CERTSYNC_INTERVAL stops it before its first pass.
func TestCertsyncArgumentAndConfigErrorsExit2(t *testing.T) {
	out := t.TempDir()
	t.Setenv("CERTSYNC_CADDY_DIR", t.TempDir())
	t.Setenv("CERTSYNC_OUT_DIR", out)
	for _, c := range []struct {
		args           []string
		host, interval string
		want           string
	}{
		{[]string{"certsync", "now"}, "rtc.example.test", "", usageLine},
		{[]string{"certsync"}, "", "", "CERTSYNC_HOST"},
		{[]string{"certsync"}, "rtc.example.test", "soon", "CERTSYNC_INTERVAL"},
		{[]string{"certsync"}, "rtc.example.test", "0s", "CERTSYNC_INTERVAL"},
	} {
		t.Setenv("CERTSYNC_HOST", c.host)
		t.Setenv("CERTSYNC_INTERVAL", c.interval)
		var stdout, stderr bytes.Buffer
		code := run(c.args, strings.NewReader(""), &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("run(%q), CERTSYNC_HOST %q, CERTSYNC_INTERVAL %q = %d, stdout %q, stderr %q; want 2, nothing and %s", c.args, c.host, c.interval, code, stdout.String(), stderr.String(), c.want)
		}
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 0 {
		t.Fatalf("out dir: %d entries, error %v; want nothing written", len(entries), err)
	}
}

// SIGTERM ends certsync with exit code 0.
func TestCertsyncExits0OnSIGTERM(t *testing.T) {
	out := t.TempDir()
	t.Setenv("CERTSYNC_HOST", "rtc.example.test")
	t.Setenv("CERTSYNC_CADDY_DIR", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CERTSYNC_OUT_DIR", out)
	t.Setenv("CERTSYNC_INTERVAL", "1h")
	var logs lockedLog
	codes := make(chan int, 1)
	go func() { codes <- run([]string{"certsync"}, strings.NewReader(""), &logs, &logs) }()

	// The first pass writes the placeholder after the signal handler is in place.
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(out, "rtsp.crt")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no placeholder within 2 s; output:\n%s", logs.String())
		}
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := waitFor(t, codes, "certsync exits after SIGTERM"); code != 0 {
		t.Fatalf("run(certsync) = %d after SIGTERM, want 0; output:\n%s", code, logs.String())
	}
}
