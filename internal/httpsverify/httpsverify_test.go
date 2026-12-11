package httpsverify

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const fixtureHost = "flip.test"

type authority struct {
	cert *x509.Certificate
	key  crypto.Signer
}

func newAuthority(t *testing.T, name string) authority {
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
	return authority{cert: cert, key: key}
}

func (a authority) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	return pool
}

func (a authority) leaf(t *testing.T, curve elliptic.Curve) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: fixtureHost},
		DNSNames:     []string{fixtureHost},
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

// serve starts a local HTTPS endpoint presenting leaf and offering only
// curves for key exchange (nil: Go's defaults, which include the hybrid group).
func serve(t *testing.T, leaf tls.Certificate, curves []tls.CurveID) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}, CurvePreferences: curves}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func TestVerify(t *testing.T) {
	ca := newAuthority(t, "flip test CA")
	other := newAuthority(t, "unrelated CA")
	p384 := serve(t, ca.leaf(t, elliptic.P384()), nil)
	p256 := serve(t, ca.leaf(t, elliptic.P256()), nil)
	classical := serve(t, ca.leaf(t, elliptic.P384()), []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384})

	for _, tc := range []struct {
		name      string
		host      string
		addr      string
		roots     *x509.CertPool
		wantGroup string
		wantLeaf  string
		trusted   bool
		wantErr   string // empty: verification passes
	}{
		{"trusted P-384 leaf over hybrid TLS 1.3", fixtureHost, p384, ca.pool(), "X25519MLKEM768", "ECDSA P-384", true, ""},
		{"P-256 leaf", fixtureHost, p256, ca.pool(), "X25519MLKEM768", "ECDSA P-256", true, "leaf key is ECDSA P-256, want ECDSA P-384"},
		{"classical-only peer", fixtureHost, classical, ca.pool(), "X25519", "ECDSA P-384", true, "negotiated X25519, want X25519MLKEM768"},
		{"untrusted certificate", fixtureHost, p384, other.pool(), "X25519MLKEM768", "ECDSA P-384", false, "certificate signed by unknown authority"},
		{"wrong hostname", "other.test", p384, ca.pool(), "X25519MLKEM768", "ECDSA P-384", false, "not other.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := Verify(context.Background(), Options{Host: tc.host, Addr: tc.addr, Roots: tc.roots})
			if tc.wantErr == "" && err != nil {
				t.Fatalf("Verify: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("Verify error = %v, want one containing %q", err, tc.wantErr)
			}
			// The report names what was served even when a check fails.
			if got := report.Group.String(); got != tc.wantGroup {
				t.Errorf("Group = %s, want %s", got, tc.wantGroup)
			}
			if report.LeafAlgorithm != tc.wantLeaf {
				t.Errorf("LeafAlgorithm = %q, want %q", report.LeafAlgorithm, tc.wantLeaf)
			}
			if report.Version != tls.VersionTLS13 {
				t.Errorf("Version = %s, want TLS 1.3", tls.VersionName(report.Version))
			}
			if report.Trusted != tc.trusted {
				t.Errorf("Trusted = %v, want %v", report.Trusted, tc.trusted)
			}
		})
	}
}

func TestVerifyRefusesAPeerWithoutTLS13(t *testing.T) {
	ca := newAuthority(t, "flip test CA")
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf(t, elliptic.P384())}, MaxVersion: tls.VersionTLS12}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)

	_, err := Verify(context.Background(), Options{Host: fixtureHost, Addr: srv.Listener.Addr().String(), Roots: ca.pool()})
	if err == nil || !strings.Contains(err.Error(), "handshake") {
		t.Fatalf("Verify against a TLS 1.2-only peer = %v, want a handshake error", err)
	}
}

func TestVerifyRequiresABareHostname(t *testing.T) {
	for _, host := range []string{"", "https://flip.test", "flip.test:443", "flip.test/health"} {
		if _, err := Verify(context.Background(), Options{Host: host}); err == nil {
			t.Errorf("Verify(Host %q) succeeded, want an error before dialing", host)
		}
	}
}
