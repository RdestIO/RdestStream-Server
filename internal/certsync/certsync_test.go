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
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const host = "rtc.example.test"

// Caddy's issuer directories: Let's Encrypt, ZeroSSL, tls internal, Let's
// Encrypt staging.
const (
	letsEncrypt = "acme-v02.api.letsencrypt.org-directory"
	zeroSSL     = "acme.zerossl.com-v2-dv90"
	local       = "local"
	staging     = "acme-staging-v02.api.letsencrypt.org-directory"
)

var now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

// testCA issues the "real" certificates. Caddy's are never self-signed, and
// SyncOnce takes a self-signed certificate for its own placeholder.
type testCA struct {
	cert *x509.Certificate
	der  []byte
	key  *ecdsa.PrivateKey
}

func newCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test Intermediate"},
		NotBefore:             now.Add(-365 * 24 * time.Hour),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{cert: cert, der: der, key: key}
}

// files is a certificate file and its key file.
type files struct{ crt, key []byte }

// issue returns a certificate for names (IP SANs for IP addresses) valid
// from notBefore to notAfter in the form Caddy stores: an empty subject, the
// leaf followed by its issuer, a SEC1 EC key.
func (ca *testCA) issue(t *testing.T, notBefore, notAfter time.Time, names ...string) files {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, n := range names {
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	crt = append(crt, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.der})...)
	return files{crt: crt, key: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})}
}

// valid returns a certificate for host valid at now for another 60 days.
func (ca *testCA) valid(t *testing.T) files {
	return ca.issue(t, now.Add(-24*time.Hour), now.Add(60*24*time.Hour), host)
}

// putCaddy stores f as Caddy's certificate for name under issuer, with
// Caddy's modes.
func putCaddy(t *testing.T, caddyDir, issuer, name string, f files) {
	t.Helper()
	dir := filepath.Join(caddyDir, issuer, name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for ext, b := range map[string][]byte{".crt": f.crt, ".key": f.key} {
		if err := os.WriteFile(filepath.Join(dir, name+ext), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func readOut(t *testing.T, outDir string) files {
	t.Helper()
	crt, err := os.ReadFile(filepath.Join(outDir, "rtsp.crt"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(outDir, "rtsp.key"))
	if err != nil {
		t.Fatal(err)
	}
	return files{crt: crt, key: key}
}

func same(a, b files) bool { return bytes.Equal(a.crt, b.crt) && bytes.Equal(a.key, b.key) }

// syncAt runs SyncOnce for host, failing the test on an error, and returns
// changed.
func syncAt(t *testing.T, caddyDir, outDir string, at time.Time) bool {
	t.Helper()
	changed, err := SyncOnce(caddyDir, host, outDir, at)
	if err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	return changed
}

// wantOutDir fails the test unless outDir holds exactly rtsp.crt with mode
// 0644 and rtsp.key with mode 0600: no temporary file is left behind.
func wantOutDir(t *testing.T, outDir string) {
	t.Helper()
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, e.Name()+" "+info.Mode().Perm().String())
	}
	if want := []string{"rtsp.crt -rw-r--r--", "rtsp.key -rw-------"}; !slices.Equal(got, want) {
		t.Fatalf("out dir %q, want %q", got, want)
	}
}

func leafOf(t *testing.T, f files) *x509.Certificate {
	t.Helper()
	pair, err := tls.X509KeyPair(f.crt, f.key)
	if err != nil {
		t.Fatalf("certificate and key do not form a pair: %v", err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

// wantPlaceholder fails the test unless f is a placeholder for name written
// at at: a self-signed ECDSA P-256 certificate with subject name and SAN name
// (an IP SAN when name is an IP address), valid from an hour before at for
// 7 days, with its key.
func wantPlaceholder(t *testing.T, f files, name string, at time.Time) {
	t.Helper()
	leaf := leafOf(t, f)
	pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		t.Errorf("placeholder key %T, want ECDSA P-256", leaf.PublicKey)
	}
	wantDNS, wantIPs := []string{name}, []net.IP(nil)
	if ip := net.ParseIP(name); ip != nil {
		wantDNS, wantIPs = nil, []net.IP{ip}
	}
	if leaf.Subject.CommonName != name || !slices.Equal(leaf.DNSNames, wantDNS) ||
		!slices.EqualFunc(leaf.IPAddresses, wantIPs, net.IP.Equal) {
		t.Errorf("placeholder subject %q, DNS SAN %q, IP SAN %v; want subject %q, DNS SAN %q, IP SAN %v",
			leaf.Subject.CommonName, leaf.DNSNames, leaf.IPAddresses, name, wantDNS, wantIPs)
	}
	if err := leaf.VerifyHostname(name); err != nil {
		t.Errorf("placeholder does not cover %q: %v", name, err)
	}
	if !bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		t.Errorf("placeholder issuer %q differs from subject %q", leaf.Issuer, leaf.Subject)
	}
	if err := leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature); err != nil {
		t.Errorf("placeholder not signed by its own key: %v", err)
	}
	from := at.Add(-time.Hour)
	if !leaf.NotBefore.Equal(from) || !leaf.NotAfter.Equal(from.Add(7*24*time.Hour)) {
		t.Errorf("placeholder valid %v to %v, want %v to %v", leaf.NotBefore, leaf.NotAfter, from, from.Add(7*24*time.Hour))
	}
}

// backdate sets the modification time of outDir's pair a day back and
// returns it.
func backdate(t *testing.T, outDir string) time.Time {
	t.Helper()
	old := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	for _, name := range []string{"rtsp.crt", "rtsp.key"} {
		if err := os.Chtimes(filepath.Join(outDir, name), old, old); err != nil {
			t.Fatal(err)
		}
	}
	return old
}

func wantMtime(t *testing.T, outDir string, want time.Time) {
	t.Helper()
	for _, name := range []string{"rtsp.crt", "rtsp.key"} {
		info, err := os.Stat(filepath.Join(outDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(want) {
			t.Errorf("%s modified at %v, want %v (not rewritten)", name, info.ModTime(), want)
		}
	}
}

func TestCopiesNewCertificate(t *testing.T) {
	caddy, out := t.TempDir(), t.TempDir()
	want := newCA(t).valid(t)
	putCaddy(t, caddy, letsEncrypt, host, want)

	if !syncAt(t, caddy, out, now) {
		t.Fatal("SyncOnce = unchanged, want changed")
	}
	if !same(readOut(t, out), want) {
		t.Fatal("out dir does not hold Caddy's certificate and key byte for byte")
	}
	wantOutDir(t, out)
}

func TestUnchangedCertificateIsNotRewritten(t *testing.T) {
	caddy, out := t.TempDir(), t.TempDir()
	want := newCA(t).valid(t)
	putCaddy(t, caddy, letsEncrypt, host, want)
	syncAt(t, caddy, out, now)
	old := backdate(t, out)

	if syncAt(t, caddy, out, now.Add(time.Hour)) {
		t.Fatal("second SyncOnce = changed, want unchanged")
	}
	wantMtime(t, out, old)
	if !same(readOut(t, out), want) {
		t.Fatal("out dir no longer holds Caddy's certificate")
	}
}

// wantRejected fails the test unless SyncOnce, with Caddy holding candidate
// and an empty out dir, reports an error, does not copy the candidate and
// writes the placeholder instead (MediaMTX does not start without one).
func wantRejected(t *testing.T, caddyDir, outDir string, candidate files) {
	t.Helper()
	changed, err := SyncOnce(caddyDir, host, outDir, now)
	if err == nil {
		t.Error("SyncOnce error = nil, want the rejection")
	}
	if !changed {
		t.Fatal("SyncOnce = unchanged, want the placeholder written")
	}
	got := readOut(t, outDir)
	if bytes.Equal(got.crt, candidate.crt) {
		t.Fatal("the rejected certificate was copied")
	}
	wantPlaceholder(t, got, host, now)
	wantOutDir(t, outDir)
}

// Valid means NotBefore not after now and NotAfter after now.
func TestExpiredCaddyCertificateIsNotCopied(t *testing.T) {
	ca := newCA(t)
	for _, c := range []struct {
		name                string
		notBefore, notAfter time.Time
	}{
		{"expires now", now.Add(-90 * 24 * time.Hour), now},
		{"expired a month ago", now.Add(-120 * 24 * time.Hour), now.Add(-30 * 24 * time.Hour)},
		{"valid from a second after now", now.Add(time.Second), now.Add(90 * 24 * time.Hour)},
	} {
		t.Run(c.name, func(t *testing.T) {
			caddy, out := t.TempDir(), t.TempDir()
			f := ca.issue(t, c.notBefore, c.notAfter, host)
			putCaddy(t, caddy, letsEncrypt, host, f)
			wantRejected(t, caddy, out, f)
		})
	}

	t.Run("valid from now until a second after", func(t *testing.T) {
		caddy, out := t.TempDir(), t.TempDir()
		f := ca.issue(t, now, now.Add(time.Second), host)
		putCaddy(t, caddy, letsEncrypt, host, f)
		if !syncAt(t, caddy, out, now) || !same(readOut(t, out), f) {
			t.Fatal("a certificate valid at now was not copied")
		}
	})
}

func TestMismatchedKeyIsRejected(t *testing.T) {
	ca := newCA(t)
	caddy, out := t.TempDir(), t.TempDir()
	f := files{crt: ca.valid(t).crt, key: ca.valid(t).key}
	putCaddy(t, caddy, letsEncrypt, host, f)
	wantRejected(t, caddy, out, f)
}

// A certificate stored under host's directory but issued for another name.
func TestCertificateForAnotherHostIsRejected(t *testing.T) {
	ca := newCA(t)
	caddy, out := t.TempDir(), t.TempDir()
	f := ca.issue(t, now.Add(-time.Hour), now.Add(60*24*time.Hour), "other.example.test")
	putCaddy(t, caddy, letsEncrypt, host, f)
	wantRejected(t, caddy, out, f)
}

func TestWritesSelfSignedPlaceholderWhenCaddyHasNoCertYet(t *testing.T) {
	for _, c := range []struct {
		name  string
		caddy func(t *testing.T) string
	}{
		// Caddy creates its certificates directory with its first certificate.
		{"no certificates directory", func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent") }},
		{"empty certificates directory", func(t *testing.T) string { return t.TempDir() }},
		{"certificate for another host only", func(t *testing.T) string {
			dir := t.TempDir()
			putCaddy(t, dir, letsEncrypt, "other.example.test", newCA(t).issue(t, now.Add(-time.Hour), now.Add(60*24*time.Hour), "other.example.test"))
			return dir
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			caddy, out := c.caddy(t), t.TempDir()
			if !syncAt(t, caddy, out, now) {
				t.Fatal("SyncOnce = unchanged, want the placeholder written")
			}
			first := readOut(t, out)
			wantPlaceholder(t, first, host, now)
			wantOutDir(t, out)

			// Its content is random: a later pass must keep it, not make another.
			if syncAt(t, caddy, out, now.Add(time.Hour)) || !same(readOut(t, out), first) {
				t.Fatal("a fresh placeholder was replaced")
			}
		})
	}
}

func TestPlaceholderIsRenewedWithin24hOfExpiry(t *testing.T) {
	caddy, out := t.TempDir(), t.TempDir()
	syncAt(t, caddy, out, now)
	first := readOut(t, out)
	expiry := leafOf(t, first).NotAfter

	if syncAt(t, caddy, out, expiry.Add(-24*time.Hour-time.Second)) || !same(readOut(t, out), first) {
		t.Fatal("placeholder replaced more than 24 h before its expiry")
	}
	renewedAt := expiry.Add(-24 * time.Hour)
	if !syncAt(t, caddy, out, renewedAt) {
		t.Fatal("placeholder 24 h before its expiry kept, want a new one")
	}
	wantPlaceholder(t, readOut(t, out), host, renewedAt)
}

// CERTSYNC_HOST changed while Caddy has no certificate for the new name.
func TestPlaceholderForAnotherHostIsReplaced(t *testing.T) {
	caddy, out := t.TempDir(), t.TempDir()
	if _, err := SyncOnce(caddy, "old.example.test", out, now); err != nil {
		t.Fatal(err)
	}
	if !syncAt(t, caddy, out, now) {
		t.Fatal("placeholder for another host kept")
	}
	wantPlaceholder(t, readOut(t, out), host, now)
}

var ipHosts = []string{"192.0.2.10", "2001:db8::10"}

func TestPlaceholderForIPHostHasIPSAN(t *testing.T) {
	for _, ip := range ipHosts {
		t.Run(ip, func(t *testing.T) {
			caddy, out := t.TempDir(), t.TempDir()
			if changed, err := SyncOnce(caddy, ip, out, now); err != nil || !changed {
				t.Fatalf("SyncOnce = changed %v, error %v; want the placeholder written", changed, err)
			}
			wantPlaceholder(t, readOut(t, out), ip, now)
		})
	}
}

func TestIPHostPlaceholderIsStableAcrossPasses(t *testing.T) {
	for _, ip := range ipHosts {
		t.Run(ip, func(t *testing.T) {
			caddy, out := t.TempDir(), t.TempDir()
			if _, err := SyncOnce(caddy, ip, out, now); err != nil {
				t.Fatal(err)
			}
			first := readOut(t, out)
			changed, err := SyncOnce(caddy, ip, out, now.Add(time.Hour))
			if err != nil || changed || !same(readOut(t, out), first) {
				t.Fatalf("second SyncOnce = changed %v, error %v; want the placeholder kept", changed, err)
			}
		})
	}
}

func TestRealCertificateReplacesPlaceholder(t *testing.T) {
	caddy, out := t.TempDir(), t.TempDir()
	syncAt(t, caddy, out, now)
	want := newCA(t).valid(t)
	putCaddy(t, caddy, letsEncrypt, host, want)

	if !syncAt(t, caddy, out, now.Add(time.Minute)) {
		t.Fatal("SyncOnce = unchanged, want Caddy's certificate over the placeholder")
	}
	if !same(readOut(t, out), want) {
		t.Fatal("out dir does not hold Caddy's certificate")
	}
	wantOutDir(t, out)
}

// Whatever Caddy's directory holds later, a valid certificate copied from it
// is neither deleted nor replaced by a placeholder.
func TestPlaceholderNeverReplacesValidRealCertificate(t *testing.T) {
	ca := newCA(t)
	for _, c := range []struct {
		name    string
		caddy   func(t *testing.T, dir string)
		wantErr bool
	}{
		{"certificates directory gone", func(t *testing.T, dir string) {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"certificate removed", func(t *testing.T, dir string) {
			if err := os.RemoveAll(filepath.Join(dir, letsEncrypt)); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"expired certificate", func(t *testing.T, dir string) {
			putCaddy(t, dir, letsEncrypt, host, ca.issue(t, now.Add(-90*24*time.Hour), now.Add(-time.Hour), host))
		}, true},
		{"mismatched key", func(t *testing.T, dir string) {
			putCaddy(t, dir, letsEncrypt, host, files{crt: ca.valid(t).crt, key: ca.valid(t).key})
		}, true},
		{"certificate for another host", func(t *testing.T, dir string) {
			putCaddy(t, dir, letsEncrypt, host, ca.issue(t, now.Add(-time.Hour), now.Add(60*24*time.Hour), "other.example.test"))
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			caddy, out := t.TempDir(), t.TempDir()
			fromCaddy := ca.valid(t)
			putCaddy(t, caddy, letsEncrypt, host, fromCaddy)
			syncAt(t, caddy, out, now)
			old := backdate(t, out)
			c.caddy(t, caddy)

			changed, err := SyncOnce(caddy, host, out, now.Add(time.Hour))
			if changed || (err != nil) != c.wantErr {
				t.Fatalf("SyncOnce = changed %v, error %v; want unchanged, error %v", changed, err, c.wantErr)
			}
			if !same(readOut(t, out), fromCaddy) {
				t.Fatal("the valid certificate was replaced")
			}
			wantMtime(t, out, old)
		})
	}
}

// An expired certificate from Caddy stays too: a placeholder would not be
// trusted either, and the expired one shows where the problem is.
func TestExpiredRealCertificateIsLeftAlone(t *testing.T) {
	caddy, out := t.TempDir(), t.TempDir()
	fromCaddy := newCA(t).valid(t)
	putCaddy(t, caddy, letsEncrypt, host, fromCaddy)
	syncAt(t, caddy, out, now)
	if err := os.RemoveAll(filepath.Join(caddy, letsEncrypt)); err != nil {
		t.Fatal(err)
	}

	if syncAt(t, caddy, out, leafOf(t, fromCaddy).NotAfter.Add(time.Hour)) || !same(readOut(t, out), fromCaddy) {
		t.Fatal("the expired certificate from Caddy was replaced")
	}
}

func TestFindsCertificateUnderAnyIssuerDirectory(t *testing.T) {
	ca := newCA(t)
	for _, issuer := range []string{letsEncrypt, zeroSSL, local} {
		t.Run(issuer, func(t *testing.T) {
			caddy, out := t.TempDir(), t.TempDir()
			want := ca.valid(t)
			putCaddy(t, caddy, issuer, host, want)
			if !syncAt(t, caddy, out, now) || !same(readOut(t, out), want) {
				t.Fatalf("certificate under %s not copied", issuer)
			}
		})
	}

	t.Run("valid one beside an expired one", func(t *testing.T) {
		caddy, out := t.TempDir(), t.TempDir()
		putCaddy(t, caddy, letsEncrypt, host, ca.issue(t, now.Add(-90*24*time.Hour), now.Add(-time.Hour), host))
		want := ca.valid(t)
		putCaddy(t, caddy, zeroSSL, host, want)
		if !syncAt(t, caddy, out, now) || !same(readOut(t, out), want) {
			t.Fatal("the valid certificate was not copied")
		}
	})

	// Several valid certificates: of the non-staging ones the one expiring
	// last, on every pass; a staging one loses even when it expires later.
	t.Run("latest expiry wins", func(t *testing.T) {
		caddy, out := t.TempDir(), t.TempDir()
		putCaddy(t, caddy, letsEncrypt, host, ca.issue(t, now.Add(-time.Hour), now.Add(90*24*time.Hour), host))
		putCaddy(t, caddy, local, host, ca.issue(t, now.Add(-time.Hour), now.Add(30*24*time.Hour), host))
		putCaddy(t, caddy, staging, host, ca.issue(t, now.Add(-time.Hour), now.Add(92*24*time.Hour), host))
		want := ca.issue(t, now.Add(-time.Hour), now.Add(91*24*time.Hour), host)
		putCaddy(t, caddy, zeroSSL, host, want)
		if !syncAt(t, caddy, out, now) || !same(readOut(t, out), want) {
			t.Fatal("not the non-staging certificate expiring last")
		}
		if syncAt(t, caddy, out, now.Add(time.Minute)) {
			t.Fatal("second pass rewrote the files")
		}
	})
}

// A staging certificate is used only when no other is usable, never replaces
// a valid non-staging one, and gives way to any non-staging one.
func TestStagingCertificateOnlyWithoutOther(t *testing.T) {
	ca := newCA(t)
	in := func(days int) time.Time { return now.Add(time.Duration(days) * 24 * time.Hour) }

	t.Run("alone", func(t *testing.T) {
		caddy, out := t.TempDir(), t.TempDir()
		want := ca.issue(t, now.Add(-time.Hour), in(90), host)
		putCaddy(t, caddy, staging, host, want)
		if !syncAt(t, caddy, out, now) || !same(readOut(t, out), want) {
			t.Fatal("the only usable certificate, from staging, was not copied")
		}
	})

	t.Run("does not replace a valid non-staging one", func(t *testing.T) {
		caddy, out := t.TempDir(), t.TempDir()
		want := ca.issue(t, now.Add(-time.Hour), in(30), host)
		putCaddy(t, caddy, letsEncrypt, host, want)
		syncAt(t, caddy, out, now)
		old := backdate(t, out)
		if err := os.RemoveAll(filepath.Join(caddy, letsEncrypt)); err != nil {
			t.Fatal(err)
		}
		putCaddy(t, caddy, staging, host, ca.issue(t, now.Add(-time.Hour), in(90), host))
		if syncAt(t, caddy, out, now.Add(time.Minute)) || !same(readOut(t, out), want) {
			t.Fatal("a staging certificate replaced the valid non-staging one")
		}
		wantMtime(t, out, old)
	})

	t.Run("gives way to a non-staging one expiring earlier", func(t *testing.T) {
		caddy, out := t.TempDir(), t.TempDir()
		putCaddy(t, caddy, staging, host, ca.issue(t, now.Add(-time.Hour), in(90), host))
		syncAt(t, caddy, out, now)
		want := ca.issue(t, now.Add(-time.Hour), in(30), host)
		putCaddy(t, caddy, letsEncrypt, host, want)
		if !syncAt(t, caddy, out, now.Add(time.Minute)) || !same(readOut(t, out), want) {
			t.Fatal("the non-staging certificate did not replace the staging one")
		}
	})
}

// The certificate in the output stays while it is valid for host and expires
// no earlier than the candidate; a candidate expiring later replaces it.
func TestOlderCandidateDoesNotReplaceNewerCertificate(t *testing.T) {
	ca := newCA(t)
	for _, c := range []struct {
		name     string
		issuer   string
		notAfter time.Time
		replaces bool
	}{
		{"older, same issuer", letsEncrypt, now.Add(2 * time.Hour), false},
		{"older, local issuer", local, now.Add(2 * time.Hour), false},
		{"same expiry", letsEncrypt, now.Add(60 * 24 * time.Hour), false},
		{"later expiry", local, now.Add(61 * 24 * time.Hour), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			caddy, out := t.TempDir(), t.TempDir()
			current := ca.issue(t, now.Add(-time.Hour), now.Add(60*24*time.Hour), host)
			putCaddy(t, caddy, letsEncrypt, host, current)
			syncAt(t, caddy, out, now)
			old := backdate(t, out)
			if err := os.RemoveAll(filepath.Join(caddy, letsEncrypt)); err != nil {
				t.Fatal(err)
			}
			candidate := ca.issue(t, now.Add(-90*24*time.Hour), c.notAfter, host)
			putCaddy(t, caddy, c.issuer, host, candidate)

			changed := syncAt(t, caddy, out, now.Add(time.Minute))
			want := current
			if c.replaces {
				want = candidate
			}
			if changed != c.replaces || !same(readOut(t, out), want) {
				t.Fatalf("SyncOnce = changed %v, output is the candidate %v; want %v for both", changed, same(readOut(t, out), candidate), c.replaces)
			}
			if !c.replaces {
				wantMtime(t, out, old)
			}
		})
	}
}

// Caddy's storage name: certmagic KeyBuilder.Safe.
func TestStorageName(t *testing.T) {
	for in, want := range map[string]string{
		"rtc.example.test":   "rtc.example.test",
		"RTC.Example.Test":   "rtc.example.test",
		" rtc.example.test ": "rtc.example.test",
		"192.0.2.10":         "192.0.2.10",
		"2001:db8::10":       "2001-db8--10",
		"a b":                "a_b",
		"a+b":                "a_plus_b",
		"*.example.test":     "wildcard_.example.test",
		"a..b":               "ab",
		"a/b\\c":             "abc",
		"user@host":          "user@host",
		"ząb":                "zb",
	} {
		if got := storageName(in); got != want {
			t.Errorf("storageName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFindsIPv6CertificateUnderCaddysStorageName(t *testing.T) {
	const ip = "2001:db8::10"
	caddy, out := t.TempDir(), t.TempDir()
	want := newCA(t).issue(t, now.Add(-time.Hour), now.Add(60*24*time.Hour), ip)
	putCaddy(t, caddy, local, "2001-db8--10", want)
	if changed, err := SyncOnce(caddy, ip, out, now); err != nil || !changed || !same(readOut(t, out), want) {
		t.Fatalf("SyncOnce = changed %v, error %v; want Caddy's certificate copied", changed, err)
	}
}

// "[2001:db8::10]" is treated as "2001:db8::10".
func TestBracketedHostBehavesLikeUnbracketed(t *testing.T) {
	t.Run("placeholder", func(t *testing.T) {
		caddy, out := t.TempDir(), t.TempDir()
		if changed, err := SyncOnce(caddy, "[2001:db8::10]", out, now); err != nil || !changed {
			t.Fatalf("SyncOnce = changed %v, error %v; want the placeholder written", changed, err)
		}
		first := readOut(t, out)
		wantPlaceholder(t, first, "2001:db8::10", now)
		changed, err := SyncOnce(caddy, "[2001:db8::10]", out, now.Add(time.Minute))
		if err != nil || changed || !same(readOut(t, out), first) {
			t.Fatalf("second SyncOnce = changed %v, error %v; want the placeholder kept", changed, err)
		}
	})

	t.Run("Caddy's certificate", func(t *testing.T) {
		caddy, out := t.TempDir(), t.TempDir()
		want := newCA(t).issue(t, now.Add(-time.Hour), now.Add(60*24*time.Hour), "2001:db8::10")
		putCaddy(t, caddy, local, "2001-db8--10", want)
		if changed, err := SyncOnce(caddy, "[2001:db8::10]", out, now); err != nil || !changed || !same(readOut(t, out), want) {
			t.Fatalf("SyncOnce = changed %v, error %v; want Caddy's certificate copied", changed, err)
		}
	})
}

// A failed write leaves no temporary file behind.
func TestWritePairFailureLeavesNoTempFile(t *testing.T) {
	for _, blocked := range []string{"rtsp.crt", "rtsp.key"} {
		t.Run(blocked, func(t *testing.T) {
			out := t.TempDir()
			// A non-empty directory cannot be renamed over.
			if err := os.MkdirAll(filepath.Join(out, blocked, "x"), 0o755); err != nil {
				t.Fatal(err)
			}
			p, err := newPlaceholder(host, now)
			if err != nil {
				t.Fatal(err)
			}
			if err := writePair(out, p); err == nil {
				t.Fatal("writePair succeeded over a non-empty directory")
			}
			wantNoTempFile(t, out)
		})
	}
}

func wantNoTempFile(t *testing.T, outDir string) {
	t.Helper()
	entries, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".rtsp.") {
			t.Errorf("temporary file %s left in the output directory", e.Name())
		}
	}
}

func env(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

func TestLoadConfig(t *testing.T) {
	cfg, err := LoadConfig(env(map[string]string{"CERTSYNC_HOST": host}))
	want := Config{Host: host, CaddyDir: "/caddy-data/caddy/certificates", OutDir: "/certs", Interval: time.Hour, PendingInterval: 30 * time.Second}
	if err != nil || cfg != want {
		t.Fatalf("defaults: LoadConfig = %+v, %v; want %+v", cfg, err, want)
	}

	cfg, err = LoadConfig(env(map[string]string{
		"CERTSYNC_HOST":             host,
		"CERTSYNC_CADDY_DIR":        "/c",
		"CERTSYNC_OUT_DIR":          "/o",
		"CERTSYNC_INTERVAL":         "90m",
		"CERTSYNC_PENDING_INTERVAL": "10s",
	}))
	want = Config{Host: host, CaddyDir: "/c", OutDir: "/o", Interval: 90 * time.Minute, PendingInterval: 10 * time.Second}
	if err != nil || cfg != want {
		t.Fatalf("set: LoadConfig = %+v, %v; want %+v", cfg, err, want)
	}

	for in, want := range map[string]string{
		" rtc.example.test\t": "rtc.example.test",
		"[2001:db8::10]":      "2001:db8::10",
		"2001:db8::10":        "2001:db8::10",
	} {
		cfg, err := LoadConfig(env(map[string]string{"CERTSYNC_HOST": in}))
		if err != nil || cfg.Host != want {
			t.Errorf("CERTSYNC_HOST %q: LoadConfig host %q, error %v; want %q", in, cfg.Host, err, want)
		}
	}

	// Each of these exits 2 through main's handling of a LoadConfig error.
	for _, h := range []string{"", " \t", "rtc/example.test", `rtc\example.test`, "rtc example.test", "rtc\texample.test",
		"rtc..example.test", "../certs", "*.example.test", "[rtc/example.test]",
		// Caddy's storage name would be ".." or empty.
		".%.", "%", "ą"} {
		_, err := LoadConfig(env(map[string]string{"CERTSYNC_HOST": h}))
		if err == nil || !strings.Contains(err.Error(), "CERTSYNC_HOST ") {
			t.Errorf("CERTSYNC_HOST %q: LoadConfig error %v, want one naming CERTSYNC_HOST", h, err)
		}
	}
	for _, name := range []string{"CERTSYNC_INTERVAL", "CERTSYNC_PENDING_INTERVAL"} {
		for _, value := range []string{"soon", "12", "0s", "-1h"} {
			_, err := LoadConfig(env(map[string]string{"CERTSYNC_HOST": host, name: value}))
			if err == nil || !strings.Contains(err.Error(), name+" ") {
				t.Errorf("%s %q: LoadConfig error %v, want one naming %s", name, value, err, name)
			}
		}
	}

	_, err = LoadConfig(env(map[string]string{"CERTSYNC_HOST": host, "CERTSYNC_INTERVAL": "1m", "CERTSYNC_PENDING_INTERVAL": "2m"}))
	if err == nil || !strings.Contains(err.Error(), "CERTSYNC_PENDING_INTERVAL") || !strings.Contains(err.Error(), "CERTSYNC_INTERVAL ") {
		t.Errorf("pending interval longer than the interval: LoadConfig error %v, want one naming both variables", err)
	}
	cfg, err = LoadConfig(env(map[string]string{"CERTSYNC_HOST": host, "CERTSYNC_INTERVAL": "1m", "CERTSYNC_PENDING_INTERVAL": "1m"}))
	if err != nil || cfg.PendingInterval != time.Minute {
		t.Errorf("equal intervals: LoadConfig pending %v, error %v; want 1m0s", cfg.PendingInterval, err)
	}
	// Unset, the pending interval defaults to 30s, or to the interval when that is shorter.
	cfg, err = LoadConfig(env(map[string]string{"CERTSYNC_HOST": host, "CERTSYNC_INTERVAL": "10s"}))
	if err != nil || cfg.PendingInterval != 10*time.Second {
		t.Errorf("interval 10s: LoadConfig pending %v, error %v; want 10s", cfg.PendingInterval, err)
	}
}

// lockedLog is a log buffer safe to read while the loop writes to it.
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

// fakeClock is the loop's clock in tests: Now returns the time last set, and
// each After hands the test the wait the loop asks for.
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	waits chan fakeWait
}

type fakeWait struct {
	d    time.Duration
	fire chan time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	w := fakeWait{d: d, fire: make(chan time.Time, 1)}
	c.waits <- w
	return w.fire
}

const (
	testInterval        = time.Hour
	testPendingInterval = 30 * time.Second
)

// loop is the certsync loop under test, on a fakeClock starting at now.
type loop struct {
	t      *testing.T
	clock  *fakeClock
	logs   *lockedLog
	cancel context.CancelFunc
	done   chan struct{}
	wait   fakeWait // the wait the loop is in
}

func startLoop(t *testing.T, caddyDir, outDir, name string) *loop {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	l := &loop{
		t:      t,
		clock:  &fakeClock{now: now, waits: make(chan fakeWait, 16)},
		logs:   &lockedLog{},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	cfg := Config{Host: name, CaddyDir: caddyDir, OutDir: outDir, Interval: testInterval, PendingInterval: testPendingInterval}
	go func() {
		run(ctx, cfg, slog.New(slog.NewTextHandler(l.logs, nil)), l.clock)
		close(l.done)
	}()
	t.Cleanup(func() {
		cancel()
		<-l.done
	})
	return l
}

// nextWait returns the wait the loop asks for once its pass is done. The
// timeout guards against a hung loop; it never paces the test.
func (l *loop) nextWait() time.Duration {
	l.t.Helper()
	select {
	case l.wait = <-l.clock.waits:
		return l.wait.d
	case <-time.After(5 * time.Second):
		l.t.Fatal("the loop did not finish a pass within 5 s")
		return 0
	}
}

// passAt ends the current wait with the clock at at and returns the wait
// after the pass that follows.
func (l *loop) passAt(at time.Time) time.Duration {
	l.t.Helper()
	l.clock.set(at)
	l.wait.fire <- at
	return l.nextWait()
}

// stop ends the loop's context and waits for it to return.
func (l *loop) stop() {
	l.t.Helper()
	l.cancel()
	select {
	case <-l.done:
	case <-time.After(5 * time.Second):
		l.t.Fatal("the loop did not return within 5 s of its context ending")
	}
}

func (l *loop) errorLines() int { return strings.Count(l.logs.String(), "level=ERROR") }

func TestPollsFastWhilePlaceholder(t *testing.T) {
	caddy, out := t.TempDir(), t.TempDir()
	l := startLoop(t, caddy, out, host)

	if d := l.nextWait(); d != testPendingInterval {
		t.Fatalf("wait after the first pass %v, want %v", d, testPendingInterval)
	}
	wantPlaceholder(t, readOut(t, out), host, now)
	if d := l.passAt(now.Add(testPendingInterval)); d != testPendingInterval {
		t.Fatalf("wait while the placeholder stays %v, want %v", d, testPendingInterval)
	}
}

// The log names what was written and carries no key material.
func TestPollsAtNormalIntervalOnceRealCertIsInPlace(t *testing.T) {
	caddy, out := t.TempDir(), t.TempDir()
	l := startLoop(t, caddy, out, host)
	l.nextWait()
	fromCaddy := newCA(t).valid(t)
	putCaddy(t, caddy, letsEncrypt, host, fromCaddy)

	if d := l.passAt(now.Add(testPendingInterval)); d != testInterval {
		t.Fatalf("wait after copying Caddy's certificate %v, want %v", d, testInterval)
	}
	if !same(readOut(t, out), fromCaddy) {
		t.Fatal("Caddy's certificate not copied")
	}
	if d := l.passAt(now.Add(testPendingInterval + testInterval)); d != testInterval {
		t.Fatalf("wait with the certificate unchanged %v, want %v", d, testInterval)
	}
	l.stop()

	log := l.logs.String()
	for _, want := range []string{"source=placeholder", "source=" + letsEncrypt, "certsync stopped"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	keyBody := strings.Split(string(fromCaddy.key), "\n")[1]
	if strings.Contains(log, "PRIVATE KEY") || strings.Contains(log, keyBody) {
		t.Errorf("log carries key material:\n%s", log)
	}
}

// Within two intervals of its expiry the served certificate is checked at
// the pending interval, so Caddy's renewal is picked up in time.
func TestPollsFastWhenServedCertIsNearExpiry(t *testing.T) {
	ca := newCA(t)
	caddy, out := t.TempDir(), t.TempDir()
	putCaddy(t, caddy, letsEncrypt, host, ca.issue(t, now.Add(-time.Hour), now.Add(3*testInterval), host))
	l := startLoop(t, caddy, out, host)

	if d := l.nextWait(); d != testInterval {
		t.Fatalf("wait with 3 intervals left %v, want %v", d, testInterval)
	}
	if d := l.passAt(now.Add(testInterval)); d != testPendingInterval {
		t.Fatalf("wait with 2 intervals left %v, want %v", d, testPendingInterval)
	}
	renewed := ca.issue(t, now, now.Add(60*24*time.Hour), host)
	putCaddy(t, caddy, letsEncrypt, host, renewed)
	if d := l.passAt(now.Add(testInterval + testPendingInterval)); d != testInterval {
		t.Fatalf("wait after the renewal %v, want %v", d, testInterval)
	}
	if !same(readOut(t, out), renewed) {
		t.Fatal("the renewed certificate was not copied")
	}
}

// pendingPasses returns a function that runs one more pass of l at the
// pending interval and fails the test unless the loop keeps polling at it.
func pendingPasses(t *testing.T, l *loop) func() {
	at := now
	return func() {
		t.Helper()
		at = at.Add(testPendingInterval)
		if d := l.passAt(at); d != testPendingInterval {
			t.Fatalf("wait %v, want %v", d, testPendingInterval)
		}
	}
}

// While polling at the pending interval an error the previous pass logged is
// not logged again; a different one is.
func TestPendingErrorIsLoggedOnce(t *testing.T) {
	ca := newCA(t)
	caddy, out := t.TempDir(), t.TempDir()
	mismatched := files{crt: ca.valid(t).crt, key: ca.valid(t).key}
	putCaddy(t, caddy, letsEncrypt, host, mismatched)
	l := startLoop(t, caddy, out, host)
	pass := pendingPasses(t, l)

	l.nextWait()
	pass()
	pass()
	if n := l.errorLines(); n != 1 {
		t.Fatalf("mismatched key, 3 passes: %d error lines, want 1:\n%s", n, l.logs)
	}
	putCaddy(t, caddy, letsEncrypt, host, ca.issue(t, now.Add(-90*24*time.Hour), now.Add(-time.Hour), host))
	pass()
	pass()
	if n := l.errorLines(); n != 2 {
		t.Fatalf("then expired, 2 passes: %d error lines, want 2:\n%s", n, l.logs)
	}
	putCaddy(t, caddy, letsEncrypt, host, mismatched)
	pass()
	if n := l.errorLines(); n != 3 {
		t.Fatalf("then mismatched again (A/B/A): %d error lines, want 3:\n%s", n, l.logs)
	}
}

// A pass without error clears the memory: A, clean, A logs A twice.
func TestPendingErrorIsLoggedAgainAfterCleanPass(t *testing.T) {
	ca := newCA(t)
	caddy, out := t.TempDir(), t.TempDir()
	mismatched := files{crt: ca.valid(t).crt, key: ca.valid(t).key}
	putCaddy(t, caddy, letsEncrypt, host, mismatched)
	l := startLoop(t, caddy, out, host)
	pass := pendingPasses(t, l)

	l.nextWait()
	if err := os.RemoveAll(filepath.Join(caddy, letsEncrypt)); err != nil {
		t.Fatal(err)
	}
	pass()
	putCaddy(t, caddy, letsEncrypt, host, mismatched)
	pass()
	if n := l.errorLines(); n != 2 {
		t.Fatalf("A, clean, A: %d error lines, want 2:\n%s", n, l.logs)
	}
}

// A write error names the final file, not the random temporary one, so a
// repeated failure is recognised as the same error.
func TestRepeatedWriteErrorIsLoggedOnce(t *testing.T) {
	out := filepath.Join(t.TempDir(), "absent")
	l := startLoop(t, t.TempDir(), out, host)
	pass := pendingPasses(t, l)

	l.nextWait()
	pass()
	pass()
	log := l.logs.String()
	if n := l.errorLines(); n != 1 || !strings.Contains(log, filepath.Join(out, "rtsp.key")) || strings.Contains(log, ".rtsp.key.") {
		t.Fatalf("3 failed writes: %d error lines; want 1 naming %s and no temporary file:\n%s", n, filepath.Join(out, "rtsp.key"), log)
	}
}

// Temporary files left by an interrupted run are removed at start.
func TestRunRemovesStaleTempFilesAtStart(t *testing.T) {
	out := t.TempDir()
	for _, name := range []string{".rtsp.key.123", ".rtsp.crt.456"} {
		if err := os.WriteFile(filepath.Join(out, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l := startLoop(t, t.TempDir(), out, host)
	l.nextWait()
	wantOutDir(t, out)
}

// A failed pass is logged, the loop polls at the pending interval, and a
// later pass succeeds.
func TestRunLogsFailedPassAndContinues(t *testing.T) {
	caddy := t.TempDir()
	out := filepath.Join(t.TempDir(), "certs")
	if err := os.WriteFile(out, nil, 0o644); err != nil { // not a directory: the pass fails
		t.Fatal(err)
	}
	l := startLoop(t, caddy, out, host)

	if d := l.nextWait(); d != testPendingInterval || l.errorLines() != 1 {
		t.Fatalf("failed pass: wait %v, %d error lines; want %v and 1:\n%s", d, l.errorLines(), testPendingInterval, l.logs)
	}
	if err := os.Remove(out); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	l.passAt(now.Add(testPendingInterval))
	wantPlaceholder(t, readOut(t, out), host, now.Add(testPendingInterval))
}
