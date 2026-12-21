package e2e

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// TestVerifyHTTPS runs the operator's post-rollout check (docs/deployment.md,
// Verifying the public certificate) against local endpoints standing in for
// the public one.
func TestVerifyHTTPS(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	ca := newVerifyAuthority(t, "flip verify CA")
	caFile := w.Path("ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	otherFile := w.Path("other.pem")
	other := newVerifyAuthority(t, "unrelated CA")
	if err := os.WriteFile(otherFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	p384 := serveVerifyFixture(t, ca.leaf(t, elliptic.P384()), nil)
	p256 := serveVerifyFixture(t, ca.leaf(t, elliptic.P256()), nil)
	classical := serveVerifyFixture(t, ca.leaf(t, elliptic.P384()), []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384})

	for _, tc := range []struct {
		name, host, addr, caFile string
		wantStdout               []string
		wantStderr               string // empty: the check passes
	}{
		{"trusted P-384 leaf over hybrid TLS 1.3", caddyHost, p384, caFile,
			[]string{"group     X25519MLKEM768", "leaf      ECDSA P-384", "protocol  TLS 1.3", "chain     trusted for " + caddyHost, "OK: "}, ""},
		{"P-256 leaf", caddyHost, p256, caFile,
			[]string{"leaf      ECDSA P-256"}, "leaf key is ECDSA P-256, want ECDSA P-384"},
		{"classical-only peer", caddyHost, classical, caFile,
			[]string{"group     X25519\n"}, "negotiated X25519, want X25519MLKEM768"},
		{"untrusted certificate", caddyHost, p384, otherFile,
			[]string{"chain     NOT trusted for " + caddyHost, "leaf      ECDSA P-384"}, "certificate signed by unknown authority"},
		{"wrong hostname", "other.test", p384, caFile,
			[]string{"chain     NOT trusted for other.test"}, "not other.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := w.Run(t, "", 0, "verify-https", "--host", tc.host, "--connect", tc.addr, "--ca-file", tc.caFile)
			if tc.wantStderr == "" && res.ExitCode != 0 {
				t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", res.ExitCode, res.Stdout, res.Stderr)
			}
			if tc.wantStderr != "" && (res.ExitCode == 0 || !strings.Contains(res.Stderr, tc.wantStderr)) {
				t.Fatalf("exit %d, want nonzero with stderr containing %q\nstdout: %s\nstderr: %s", res.ExitCode, tc.wantStderr, res.Stdout, res.Stderr)
			}
			if tc.wantStderr != "" && strings.Contains(res.Stdout, "OK: ") {
				t.Errorf("a failed check printed OK:\n%s", res.Stdout)
			}
			for _, want := range tc.wantStdout {
				if !strings.Contains(res.Stdout, want) {
					t.Errorf("stdout lacks %q:\n%s", want, res.Stdout)
				}
			}
		})
	}

	t.Run("requires an explicit host", func(t *testing.T) {
		res := w.Run(t, "", 0, "verify-https", "--connect", p384, "--ca-file", caFile)
		if res.ExitCode == 0 || !strings.Contains(res.Stderr, "--host") {
			t.Fatalf("exit %d, want nonzero naming --host\nstderr: %s", res.ExitCode, res.Stderr)
		}
	})
}

type verifyAuthority struct {
	cert *x509.Certificate
	key  crypto.Signer
}

func newVerifyAuthority(t *testing.T, name string) verifyAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return verifyAuthority{cert: cert, key: key}
}

func (a verifyAuthority) leaf(t *testing.T, curve elliptic.Curve) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: caddyHost},
		DNSNames:     []string{caddyHost},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, key.Public(), a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// serveVerifyFixture starts a local HTTPS endpoint presenting leaf and
// offering only curves for key exchange (nil: Go's defaults, which include
// the hybrid group).
func serveVerifyFixture(t *testing.T, leaf tls.Certificate, curves []tls.CurveID) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}, CurvePreferences: curves}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}
