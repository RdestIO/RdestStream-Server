// Command server runs the RdestStream HTTP API, or, named as its argument,
// one of the subcommands gen-env, bootstrap, certsync and check-config.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/api"
	"github.com/RdestIO/RdestStream-Server/internal/auth"
	"github.com/RdestIO/RdestStream-Server/internal/bootstrap"
	"github.com/RdestIO/RdestStream-Server/internal/certsync"
	"github.com/RdestIO/RdestStream-Server/internal/config"
	"github.com/RdestIO/RdestStream-Server/internal/genenv"
	"github.com/RdestIO/RdestStream-Server/internal/store"
	"github.com/RdestIO/RdestStream-Server/internal/zitadel"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// subcommands run instead of the server, before anything reads the
// environment. Each gets the arguments after its name.
var subcommands = map[string]func(args []string, stdin io.Reader, stdout, stderr io.Writer) int{
	"gen-env":      genEnv,
	"bootstrap":    bootstrapCmd,
	"certsync":     certSync,
	"check-config": checkConfig,
}

const usage = `usage: server [gen-env [--new] | bootstrap | certsync | check-config]
  (none)         run the API server
  gen-env        print KEY=value lines for the secrets missing from the .env on stdin
  gen-env --new  print KEY=value lines for a full set of secrets
  bootstrap      provision Zitadel and write the bootstrap file
  certsync       copy the RTSPS certificate from Caddy's storage for MediaMTX
  check-config   check the server's configuration as a start does, without starting
`

// run runs the subcommand args names, or the server when args is empty,
// and returns the exit code.
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return runServer(stdout, stderr)
	}
	cmd, ok := subcommands[args[0]]
	if !ok {
		return usageError(stderr, "unknown subcommand %q", args[0])
	}
	return cmd(args[1:], stdin, stdout, stderr)
}

// usageError prints the message and the usage to stderr and returns exit
// code 2.
func usageError(stderr io.Writer, format string, a ...any) int {
	fmt.Fprintf(stderr, format+"\n%s", append(a, usage)...)
	return 2
}

const emptyEnvMessage = "gen-env: no .env content on stdin. Run: docker run --rm -i <image> gen-env < .env >> .env  (use --new to generate a full set without an existing file)"

// genEnv prints the secrets the .env on stdin lacks or, with --new, a full
// set without reading stdin. Empty stdin is refused: docker run without -i
// gives an empty stdin, and a full set appended to an existing .env would
// replace every secret in it.
func genEnv(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	full := len(args) > 0 && args[0] == "--new"
	if full {
		args = args[1:]
	}
	if len(args) > 0 {
		return usageError(stderr, "gen-env: unexpected argument %q", args[0])
	}
	var existing []byte
	if !full {
		var err error
		if existing, err = io.ReadAll(stdin); err != nil {
			fmt.Fprintln(stderr, "gen-env: read stdin:", err)
			return 1
		}
		if len(bytes.TrimSpace(existing)) == 0 {
			fmt.Fprintln(stderr, emptyEnvMessage)
			return 2
		}
	}
	if err := genenv.Generate(bytes.NewReader(existing), stdout, rand.Reader); err != nil {
		fmt.Fprintln(stderr, "gen-env:", err)
		return 1
	}
	return 0
}

// certSync keeps the RTSPS certificate for MediaMTX in step with Caddy's
// until SIGINT or SIGTERM. Logs go to stdout.
func certSync(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		return usageError(stderr, "certsync: unexpected argument %q", args[0])
	}
	cfg, err := certsync.LoadConfig(os.Getenv)
	if err != nil {
		fmt.Fprintln(stderr, "certsync:", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	certsync.Run(ctx, cfg, slog.New(slog.NewTextHandler(stdout, nil)))
	return 0
}

// checkConfig runs the configuration checks of a start (config.Load, the
// strict checks included unless DEV_MODE) without connecting to anything:
// exit 0 with one line on stdout, or 1 with the error on stderr, one
// violation per line.
func checkConfig(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		return usageError(stderr, "check-config: unexpected argument %q", args[0])
	}
	if _, err := config.Load(); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, "check-config: ok")
	return 0
}

// bootstrapCmd provisions Zitadel and writes the bootstrap file; SIGINT or
// SIGTERM cancels it. Step lines go to stdout.
func bootstrapCmd(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		return usageError(stderr, "bootstrap: unexpected argument %q", args[0])
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return bootstrap.Main(ctx, os.Getenv, stdout, stderr)
}

// runServer serves the HTTP API until SIGINT or SIGTERM. Logs go to stdout.
// A configuration error goes to stderr as plain text, one violation per
// line; the logger would escape the newlines.
func runServer(stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewTextHandler(stdout, nil))

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if err := hideProcessMemory(); err != nil {
		logger.Warn("server process stays dumpable: ffmpeg and ffprobe can read its environment through /proc", "err", err)
	}
	if cfg.MediaMTXHookSecret == "" {
		logger.Warn("MEDIAMTX_HOOK_SECRET not set: the MediaMTX auth hook answers any client on the compose network")
	}
	if os.Getenv("READ_USER") != "" || os.Getenv("READ_PASS") != "" {
		logger.Info("READ_USER and READ_PASS are no longer used and can be removed")
	}

	initCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	st, err := store.New(initCtx, cfg.DBURL, cfg.PlaybackSecret)
	cancel()
	if err != nil {
		logger.Error("store init failed", "err", err)
		return 1
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), storeCloseBound)
		defer cancel()
		closeStore(ctx, st, logger)
	}()
	convertCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	convertCredentials(convertCtx, st, logger)
	cancel()

	// Zitadel JWT verification (Stage 2). Optional: without an issuer only
	// the static ADMIN_TOKEN authenticates API users.
	var verifier api.TokenVerifier
	if cfg.ZitadelIssuer != "" {
		// The JWKS cache and its fetches stop when runServer returns.
		authCtx, stopAuth := context.WithCancel(context.Background())
		defer stopAuth()
		v, err := auth.NewVerifier(authCtx, cfg.ZitadelIssuer, cfg.ZitadelClientID, cfg.ZitadelProjectID, cfg.ZitadelAppClientID)
		if err != nil {
			logger.Error("zitadel verifier init failed", "err", err)
			return 1
		}
		verifier = v
		logger.Info("zitadel auth enabled", "issuer", cfg.ZitadelIssuer)
	} else {
		logger.Warn("ZITADEL_ISSUER not set; JWT auth disabled, only ADMIN_TOKEN accepted")
	}

	// Zitadel user directory (Stage 3). Degraded without an issuer + PAT:
	// GET /api/v1/admin/users still serves the local cache (never refreshed),
	// and only POST /api/v1/admin/users/sync answers 503 zitadel_pat_missing.
	var users api.UsersDirectory
	if cfg.ZitadelIssuer != "" && cfg.ZitadelPAT != "" {
		users = zitadel.New(cfg.ZitadelIssuer, cfg.ZitadelPAT, cfg.ZitadelProjectID)
		logger.Info("zitadel user directory enabled", "issuer", cfg.ZitadelIssuer)
		if cfg.ZitadelProjectID == "" {
			logger.Warn("ZITADEL_PROJECT_ID not set; is_admin mirror and the last-admin guard are inactive — keep ADMIN_TOKEN as break-glass")
		}
	} else {
		logger.Warn("ZITADEL_PAT not set; /api/v1/admin/users serves local cache only (POST /api/v1/admin/users/sync answers 503 zitadel_pat_missing)")
	}

	// Listening starts before the handler's background loops: their calls
	// to the MediaMTX API come back to the auth hook (action "api"), and a
	// connection that arrives before Serve waits in the backlog instead of
	// being refused.
	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		logger.Error("listen failed", "addr", cfg.ListenAddr, "err", err)
		return 1
	}
	handler, stats := api.NewWithFlush(cfg, st, verifier, users, logger)
	srv := api.NewHTTPServer(cfg.ListenAddr, handler)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	logger.Info("listening", "addr", cfg.ListenAddr)
	if err := serve(srv, func() error { return srv.Serve(ln) }, sig, stats, logger); err != nil {
		logger.Error("server failed", "err", err)
		return 1
	}
	return 0
}

// credentialConverter is the part of the store convertCredentials uses.
type credentialConverter interface {
	ConvertCredentials(ctx context.Context) (store.CredentialConversion, error)
}

// convertCredentials seals the credentials an earlier release stored in
// clear and reports stored credentials the current PLAYBACK_SECRET cannot
// open. Neither stops the server: values not yet sealed stay readable, and
// the next start converts what is left.
func convertCredentials(ctx context.Context, st credentialConverter, logger *slog.Logger) {
	res, err := st.ConvertCredentials(ctx)
	if res.Converted > 0 {
		logger.Info("stored credentials encrypted", "count", res.Converted)
	}
	if err != nil {
		logger.Warn("encrypting stored credentials stopped; the rest stay readable and are encrypted at the next start", "err", err)
	}
	if res.Undecryptable > 0 {
		logger.Error("stored credentials cannot be decrypted with this PLAYBACK_SECRET; publish passwords, restream keys and invite links among them do not work until the PLAYBACK_SECRET they were encrypted with is restored (docs/security.md, \"Credentials at rest\")",
			"count", res.Undecryptable)
	}
}

// shutdownTimeout bounds the wait for running requests at shutdown.
const shutdownTimeout = 10 * time.Second

// storeCloseBound bounds closing the store at exit. A healthy pool closes in
// milliseconds; on a hung database pgx keeps closing a connection whose call
// the statistics flush cancelled for up to 15 s.
const storeCloseBound = 2 * time.Second

// closeStore closes st and returns when it has closed or, if ctx ends first,
// at once with a warning; the process then exits without the close.
func closeStore(ctx context.Context, st interface{ Close() }, logger *slog.Logger) {
	done := make(chan struct{})
	go func() {
		st.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		logger.Warn("store close abandoned")
	}
}

// serve runs listen (srv's ListenAndServe or Serve) until the first signal
// on sig, then begins the statistics' shutdown, shuts srv down, giving
// running requests shutdownTimeout, and flushes the statistics within
// api.StatsFlushBound; it returns once the flush has. Later signals are not
// read. A listen error other than http.ErrServerClosed is returned at once.
func serve(srv *http.Server, listen func() error, sig <-chan os.Signal, stats api.StatsShutdown, logger *slog.Logger) error {
	done := make(chan struct{})
	go func() {
		<-sig
		logger.Info("shutting down")
		stats.Begin()
		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		_ = srv.Shutdown(ctx)
		cancel()
		ctx, cancel = context.WithTimeout(context.Background(), api.StatsFlushBound)
		stats.Flush(ctx)
		cancel()
		close(done)
	}()
	if err := listen(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	return nil
}
