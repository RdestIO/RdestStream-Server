// Package certsync keeps the certificate MediaMTX serves on RTSPS in step
// with the one Caddy obtains and renews for the same host name.
//
// MediaMTX 1.22.1 picks up replaced certificate files by itself; certsync
// only writes them. Established on 2026-12-20 with bluenviron/mediamtx:1.22.1
// (rtspEncryption optional, rtspServerCert /certs/rtsp.crt, rtspServerKey
// /certs/rtsp.key, /certs a named volume): a sibling container replaced both
// files the way certsync does (temporary file, then rename) and
// `openssl s_client -connect mediamtx:8322` received the new certificate
// within a second, without a restart. MediaMTX logged "certificate reloaded
// after change to /certs/rtsp.key" and the same for rtsp.crt. A TLS session
// held open across three replacements stayed open, and the reload worked
// with the volume mounted read-only in MediaMTX. A change to either file
// reloads both; while the pair does not match (key renamed, certificate not
// yet) MediaMTX logs "tls: private key does not match public key" and keeps
// serving the previous pair. MediaMTX exits at startup when the files are
// missing, hence the placeholder.
package certsync

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	certFile = "rtsp.crt"
	keyFile  = "rtsp.key"

	// A placeholder is valid from placeholderBackdate before it is written
	// for placeholderLifetime.
	placeholderBackdate = time.Hour
	placeholderLifetime = 7 * 24 * time.Hour
	// A placeholder this close to its expiry is replaced by a fresh one: the
	// stack may wait days for DNS before Caddy gets a certificate.
	placeholderRenewBefore = 24 * time.Hour

	sourcePlaceholder = "placeholder"
)

// Config is the environment of the certsync subcommand.
type Config struct {
	Host     string        // CERTSYNC_HOST: the RTSPS host name (RTC_DOMAIN)
	CaddyDir string        // CERTSYNC_CADDY_DIR: Caddy's certificates directory
	OutDir   string        // CERTSYNC_OUT_DIR: where MediaMTX reads rtsp.crt and rtsp.key
	Interval time.Duration // CERTSYNC_INTERVAL: time between passes
	// CERTSYNC_PENDING_INTERVAL: time between passes while outDir holds no
	// certificate from Caddy, or one expiring within two Intervals.
	PendingInterval time.Duration
}

// LoadConfig reads the Config through getenv and applies the defaults. An
// error names the variable at fault.
func LoadConfig(getenv func(string) string) (Config, error) {
	cfg := Config{
		CaddyDir: getenv("CERTSYNC_CADDY_DIR"),
		OutDir:   getenv("CERTSYNC_OUT_DIR"),
	}
	var err error
	if cfg.Host, err = parseHost(getenv("CERTSYNC_HOST")); err != nil {
		return Config{}, err
	}
	if cfg.CaddyDir == "" {
		cfg.CaddyDir = "/caddy-data/caddy/certificates"
	}
	if cfg.OutDir == "" {
		cfg.OutDir = "/certs"
	}
	if cfg.Interval, err = duration(getenv, "CERTSYNC_INTERVAL", time.Hour); err != nil {
		return Config{}, err
	}
	if cfg.PendingInterval, err = duration(getenv, "CERTSYNC_PENDING_INTERVAL", min(30*time.Second, cfg.Interval)); err != nil {
		return Config{}, err
	}
	if cfg.PendingInterval > cfg.Interval {
		return Config{}, fmt.Errorf("CERTSYNC_PENDING_INTERVAL %s is longer than CERTSYNC_INTERVAL %s", cfg.PendingInterval, cfg.Interval)
	}
	return cfg, nil
}

// parseHost returns CERTSYNC_HOST without surrounding white space and IPv6
// brackets. It refuses what no host name or IP address contains and what
// could steer the path into Caddy's storage: /, \, inner white space, .. and
// *, and a host whose storage name is empty or contains .. (".%.").
func parseHost(raw string) (string, error) {
	h := unbracket(strings.TrimSpace(raw))
	if h == "" {
		return "", errors.New("CERTSYNC_HOST is empty; set it to the RTSPS host name (RTC_DOMAIN)")
	}
	if strings.ContainsAny(h, `/\*`) || strings.Contains(h, "..") || strings.ContainsFunc(h, unicode.IsSpace) {
		return "", fmt.Errorf("CERTSYNC_HOST %q is not a host name or IP address (/, \\, white space, .. and * are refused)", raw)
	}
	if name := storageName(h); name == "" || strings.Contains(name, "..") {
		return "", fmt.Errorf("CERTSYNC_HOST %q is not a host name or IP address (its storage name %q is empty or contains ..)", raw, name)
	}
	return h, nil
}

// unbracket strips the brackets of an IPv6 literal such as [2001:db8::1].
func unbracket(h string) string {
	if len(h) >= 2 && h[0] == '[' && h[len(h)-1] == ']' {
		return h[1 : len(h)-1]
	}
	return h
}

// duration reads the positive duration in the variable name, def when it is
// empty.
func duration(getenv func(string) string, name string, def time.Duration) (time.Duration, error) {
	s := getenv(name)
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s %q is not a positive duration such as 30s or 1h", name, s)
	}
	return d, nil
}

// Run runs SyncOnce at once and then repeatedly until ctx ends: after
// cfg.PendingInterval while outDir holds no certificate from Caddy or one
// expiring within two cfg.Interval, otherwise after cfg.Interval. Temporary
// files an interrupted run left in outDir are removed first. A failed pass is
// logged and the next one runs on schedule; while polling at the pending
// interval an error is not logged again when the previous pass ended with
// the same message.
func Run(ctx context.Context, cfg Config, logger *slog.Logger) {
	run(ctx, cfg, logger, realClock{})
}

// clock is the loop's time source.
type clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type realClock struct{}

func (realClock) Now() time.Time                         { return time.Now() }
func (realClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func run(ctx context.Context, cfg Config, logger *slog.Logger, clk clock) {
	logger.Info("certsync started", "host", cfg.Host, "caddy_dir", cfg.CaddyDir, "out_dir", cfg.OutDir,
		"interval", cfg.Interval.String(), "pending_interval", cfg.PendingInterval.String())
	if err := removeTemps(cfg.OutDir); err != nil {
		logger.Error("certsync: removing temporary files", "err", err)
	}
	var lastErr string // the previous pass's error message, empty after a clean pass
	for {
		now := clk.Now()
		res, err := syncOnce(cfg.CaddyDir, cfg.Host, cfg.OutDir, now)
		if res.source != "" {
			logger.Info("certificate written", "host", cfg.Host, "source", res.source, "not_after", res.served.NotAfter.UTC().Format(time.RFC3339))
		}
		pending := isPending(res.served, now, cfg.Interval)
		var msg string
		if err != nil {
			if msg = err.Error(); !pending || msg != lastErr {
				logger.Error("certsync pass error", "host", cfg.Host, "err", err)
			}
		}
		lastErr = msg
		wait := cfg.Interval
		if pending {
			wait = cfg.PendingInterval
		}
		select {
		case <-ctx.Done():
			logger.Info("certsync stopped")
			return
		case <-clk.After(wait):
		}
	}
}

// isPending reports whether served, the certificate in outDir after a pass,
// calls for polling at the pending interval: there is none, it is a
// placeholder, or it expires within two intervals.
func isPending(served *x509.Certificate, now time.Time, interval time.Duration) bool {
	return served == nil || isPlaceholder(served) || !served.NotAfter.After(now.Add(2*interval))
}

// SyncOnce makes outDir/rtsp.crt and rtsp.key the certificate Caddy holds for
// host and reports whether it wrote them.
//
// Caddy keeps a certificate as caddyDir/<issuer>/<name>/<name>.crt and .key,
// one directory per issuer (acme-v02.api.letsencrypt.org-directory,
// acme.zerossl.com-v2-dv90, local for tls internal, ...), name being host as
// storageName spells it. A candidate is usable when the key matches the
// certificate, the certificate covers host and it is valid at now (NotBefore
// not after now, NotAfter after now). Of several, a candidate from an issuer
// directory without "staging" in its name is preferred, then the one expiring
// last. The preferred candidate is written unless outDir holds it already,
// or holds a valid certificate from Caddy for host that the candidate is not
// preferred to: an older candidate, or a staging one over a non-staging
// certificate, never replaces it. outDir records no issuer, so its
// certificate counts as staging when its bytes equal a usable staging
// candidate's. A host in brackets ([2001:db8::1]) is taken without them.
//
// Without a usable candidate a certificate from Caddy in outDir stays, valid
// or not: SyncOnce never replaces it with a placeholder. A placeholder is a
// self-signed certificate for host; SyncOnce writes one when outDir holds no
// matching pair, or a placeholder for another host or within 24 h of its
// expiry. MediaMTX does not start without a certificate.
//
// err reports the rejected candidates when none was usable, an unreadable
// caddyDir, and failures to read or write outDir. A placeholder may have been
// written (changed true) alongside a rejection.
func SyncOnce(caddyDir, host, outDir string, now time.Time) (changed bool, err error) {
	res, err := syncOnce(caddyDir, host, outDir, now)
	return res.source != "", err
}

// result describes a pass: source is the issuer directory of the certificate
// it wrote or "placeholder", empty when it wrote nothing; served is the
// certificate in outDir afterwards, nil when there is none or the pass failed
// to read or write outDir.
type result struct {
	source string
	served *x509.Certificate
}

// pair is a certificate file and the key file that matches it.
type pair struct {
	crt, key []byte
	leaf     *x509.Certificate
	source   string // issuer directory, for a candidate
	staging  bool   // the issuer directory's name contains "staging"
}

func syncOnce(caddyDir, host, outDir string, now time.Time) (result, error) {
	host = unbracket(host)
	candidate, usable, findErr := find(caddyDir, host, now)
	current, err := readPair(outDir)
	if err != nil {
		return result{}, errors.Join(findErr, err)
	}

	if candidate != nil {
		if keepCurrent(current, candidate, usable, host, now) {
			return result{served: current.leaf}, nil
		}
		if err := writePair(outDir, candidate); err != nil {
			return result{}, err
		}
		return result{source: candidate.source, served: candidate.leaf}, nil
	}

	if !needsPlaceholder(current, host, now) {
		return result{served: current.leaf}, findErr
	}
	placeholder, err := newPlaceholder(host, now)
	if err == nil {
		err = writePair(outDir, placeholder)
	}
	if err != nil {
		return result{}, errors.Join(findErr, err)
	}
	return result{source: sourcePlaceholder, served: placeholder.leaf}, findErr
}

// keepCurrent reports whether current, outDir's pair, stays although
// candidate is usable: it is candidate already, or it is a valid certificate
// from Caddy for host that candidate is not preferred to.
func keepCurrent(current, candidate *pair, usable []*pair, host string, now time.Time) bool {
	if current == nil {
		return false
	}
	if bytes.Equal(current.crt, candidate.crt) && bytes.Equal(current.key, candidate.key) {
		return true
	}
	if isPlaceholder(current.leaf) || checkValid(current.leaf, host, now) != nil {
		return false
	}
	current.staging = slices.ContainsFunc(usable, func(p *pair) bool { return p.staging && bytes.Equal(p.crt, current.crt) })
	return !preferred(candidate, current)
}

// preferred reports whether p is preferred to q: one from a non-staging
// issuer directory to one from a staging directory, then the one expiring
// later.
func preferred(p, q *pair) bool {
	if p.staging != q.staging {
		return !p.staging
	}
	return p.leaf.NotAfter.After(q.leaf.NotAfter)
}

// find returns the usable candidates for host and the preferred one (the
// first in directory order on a tie), or, when none is usable, the reasons
// each candidate was rejected. A missing caddyDir means Caddy has not
// obtained any certificate yet.
func find(caddyDir, host string, now time.Time) (best *pair, usable []*pair, err error) {
	issuers, err := os.ReadDir(caddyDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	name := storageName(host)
	var rejected []error
	for _, issuer := range issuers {
		if !issuer.IsDir() {
			continue
		}
		base := filepath.Join(caddyDir, issuer.Name(), name, name)
		crt, err := os.ReadFile(base + ".crt") // #nosec G304 -- a certificate in Caddy's storage, read-only in this container
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var p *pair
		if err == nil {
			p, err = loadCandidate(crt, base+".key", host, now)
		}
		if err != nil {
			rejected = append(rejected, fmt.Errorf("%s.crt rejected: %w", base, err))
			continue
		}
		p.source = issuer.Name()
		p.staging = strings.Contains(issuer.Name(), "staging")
		usable = append(usable, p)
		if best == nil || preferred(p, best) {
			best = p
		}
	}
	if best != nil {
		return best, usable, nil
	}
	return nil, nil, errors.Join(rejected...)
}

// storageName is the name under which Caddy stores host's certificate, by
// the rules of certmagic's KeyBuilder.Safe: lower-cased and trimmed, " " to
// "_", "+" to "_plus_", "*" to "wildcard_", ":" to "-", ".." removed, then
// every character outside [\w@.-] removed. 2001:db8::10 is 2001-db8--10.
func storageName(host string) string {
	s := strings.TrimSpace(strings.ToLower(host))
	s = strings.NewReplacer(" ", "_", "+", "_plus_", "*", "wildcard_", ":", "-", "..", "").Replace(s)
	return unsafeKeyChars.ReplaceAllLiteralString(s, "")
}

var unsafeKeyChars = regexp.MustCompile(`[^\w@.-]`)

// loadCandidate reads the key at keyPath for the certificate crt and returns
// the pair if it covers host and is valid at now.
func loadCandidate(crt []byte, keyPath, host string, now time.Time) (*pair, error) {
	key, err := os.ReadFile(keyPath) // #nosec G304 -- a key in Caddy's storage, read-only in this container
	if err != nil {
		return nil, err
	}
	p, err := parsePair(crt, key)
	if err != nil {
		return nil, err
	}
	if err := checkValid(p.leaf, host, now); err != nil {
		return nil, err
	}
	return p, nil
}

// checkValid returns why leaf is not usable for host at now, nil when it is.
func checkValid(leaf *x509.Certificate, host string, now time.Time) error {
	switch {
	case leaf.NotBefore.After(now):
		return fmt.Errorf("not valid before %s", leaf.NotBefore.UTC().Format(time.RFC3339))
	case !leaf.NotAfter.After(now):
		return fmt.Errorf("expired at %s", leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	return leaf.VerifyHostname(host)
}

// parsePair returns the pair when key matches the first certificate in crt.
func parsePair(crt, key []byte) (*pair, error) {
	kp, err := tls.X509KeyPair(crt, key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(kp.Certificate[0])
	if err != nil {
		return nil, err
	}
	return &pair{crt: crt, key: key, leaf: leaf}, nil
}

// readPair returns outDir's pair, or nil when a file is missing or the two do
// not match: a pass interrupted between its two renames leaves such a state.
func readPair(outDir string) (*pair, error) {
	crt, err := os.ReadFile(filepath.Join(outDir, certFile)) // #nosec G304 -- the fixed file name in the output directory
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile(filepath.Join(outDir, keyFile)) // #nosec G304 -- the fixed file name in the output directory
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p, err := parsePair(crt, key)
	if err != nil {
		return nil, nil
	}
	return p, nil
}

// needsPlaceholder reports whether, with no usable candidate, outDir needs a
// new placeholder: it holds no pair, or a placeholder (self-signed) that does
// not cover host or is within placeholderRenewBefore of its expiry.
func needsPlaceholder(current *pair, host string, now time.Time) bool {
	if current == nil {
		return true
	}
	leaf := current.leaf
	if !isPlaceholder(leaf) {
		return false
	}
	return leaf.NotBefore.After(now) || !leaf.NotAfter.After(now.Add(placeholderRenewBefore)) || leaf.VerifyHostname(host) != nil
}

// isPlaceholder reports whether leaf is self-signed (issuer == subject), as
// only certsync's placeholders are.
func isPlaceholder(leaf *x509.Certificate) bool {
	return bytes.Equal(leaf.RawIssuer, leaf.RawSubject)
}

// newPlaceholder returns a self-signed ECDSA P-256 certificate with subject
// host and its key. Its SAN is host as an IP address when host parses as
// one, the way VerifyHostname reads host, otherwise as a DNS name.
func newPlaceholder(host string, now time.Time) (*pair, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	notBefore := now.Add(-placeholderBackdate)
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: host},
		NotBefore:             notBefore,
		NotAfter:              notBefore.Add(placeholderLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return parsePair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	)
}

// writePair replaces outDir's pair with p: both temporary files are written
// first, then the key and the certificate are renamed over the old ones.
// MediaMTX reloads after each rename; one that comes between the two sees a
// mismatched pair and keeps serving the previous one.
func writePair(outDir string, p *pair) error {
	keyPath, crtPath := filepath.Join(outDir, keyFile), filepath.Join(outDir, certFile)
	keyTmp, err := writeTemp(outDir, keyFile, p.key, 0o600)
	if err != nil {
		return writeError(keyPath, err)
	}
	// A temporary file left behind by a failed removal is removed by the
	// next pass (removeTemps); the write error is the one to report.
	crtTmp, err := writeTemp(outDir, certFile, p.crt, 0o644)
	if err != nil {
		_ = os.Remove(keyTmp)
		return writeError(crtPath, err)
	}
	if err := os.Rename(keyTmp, keyPath); err != nil {
		_ = os.Remove(keyTmp)
		_ = os.Remove(crtTmp)
		return writeError(keyPath, err)
	}
	if err := os.Rename(crtTmp, crtPath); err != nil {
		_ = os.Remove(crtTmp)
		return writeError(crtPath, err)
	}
	return nil
}

// writeError reports err, which names a temporary file with a random name,
// for the file it was to become, so that a repeated failure has the same
// message.
func writeError(path string, err error) error {
	var pathErr *fs.PathError
	var linkErr *os.LinkError
	switch {
	case errors.As(err, &pathErr):
		err = fmt.Errorf("%s: %w", pathErr.Op, pathErr.Err)
	case errors.As(err, &linkErr):
		err = fmt.Errorf("%s: %w", linkErr.Op, linkErr.Err)
	}
	return fmt.Errorf("write %s: %w", path, err)
}

// removeTemps removes the temporary files (.rtsp.*) an interrupted run left
// in outDir. An unreadable outDir is left to the pass to report.
func removeTemps(outDir string) error {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return nil
	}
	var errs []error
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), ".rtsp.") {
			if err := os.Remove(filepath.Join(outDir, e.Name())); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// writeTemp writes data to a new hidden file in dir with mode and returns its
// path. The file is created 0600, so a key is never readable by others.
func writeTemp(dir, name string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return "", err
	}
	err = f.Chmod(mode)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(f.Name()) // a leftover is removed by the next pass (removeTemps)
		return "", err
	}
	return f.Name(), nil
}
