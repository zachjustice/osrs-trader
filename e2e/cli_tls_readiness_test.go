package e2e

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// TestTLSReadiness runs the operator's provider check (docs/deployment.md,
// Provider TLS readiness) with the deployment environment pointing at local
// stand-ins: an SMTP relay behind mandatory STARTTLS, an error relay that
// only offers classical groups and a backup store whose private CA the
// service does not trust.
func TestTLSReadiness(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	mailServer := harness.StartMailServer(t, w.Dir)

	ca := newVerifyAuthority(t, "provider fixture CA")
	caFile := w.Path("provider-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int64
	serve := func(groups []tls.CurveID) string {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
		srv.TLS = &tls.Config{Certificates: []tls.Certificate{loopbackLeaf(t, ca)}, CurvePreferences: groups}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	classicalRelay := serve([]tls.CurveID{tls.X25519, tls.CurveP256})
	hybridStore := serve(nil)

	env := map[string]string{"FLIP_WEB_ORIGIN": "https://flip.example.com"}
	// Nothing from the developer's shell: Stripe stays unconfigured.
	for _, name := range []string{"FLIP_STRIPE_SECRET_KEY", "FLIP_STRIPE_WEBHOOK_SECRET", "FLIP_STRIPE_PRODUCT_ID",
		"FLIP_STRIPE_PRICE_MONTHLY", "FLIP_STRIPE_PRICE_ANNUAL", "FLIP_ERROR_REPORTING_DSN",
		"FLIP_ERROR_REPORTING_ENVIRONMENT", "FLIP_ERROR_REPORTING_CA_FILE"} {
		env[name] = ""
	}
	maps.Copy(env, mailServer.MailEnv("https://flip.example.com"))
	relayEnv := map[string]string{
		"FLIP_ERROR_REPORTING_DSN":         "https://0123456789abcdef@" + classicalRelay + "/7",
		"FLIP_ERROR_REPORTING_ENVIRONMENT": "qa",
		"FLIP_ERROR_REPORTING_CA_FILE":     caFile,
	}
	storeEnv := map[string]string{
		"FLIP_BACKUP_S3_ENDPOINT":          "https://" + hybridStore,
		"FLIP_BACKUP_S3_REGION":            "auto",
		"FLIP_BACKUP_S3_BUCKET":            "flip-backups",
		"FLIP_BACKUP_S3_ACCESS_KEY_ID":     "AKIAFIXTURE0001",
		"FLIP_BACKUP_S3_SECRET_ACCESS_KEY": "fixture-secret-access-key",
	}
	with := func(layers ...map[string]string) map[string]string {
		out := map[string]string{}
		for _, layer := range append([]map[string]string{env}, layers...) {
			maps.Copy(out, layer)
		}
		return out
	}
	row := func(t *testing.T, stdout, name string) string {
		t.Helper()
		for line := range strings.SplitSeq(stdout, "\n") {
			if strings.HasPrefix(line, name+" ") {
				return strings.Join(strings.Fields(line), " ")
			}
		}
		t.Fatalf("no %s row in:\n%s", name, stdout)
		return ""
	}

	t.Run("reports hybrid and classical providers", func(t *testing.T) {
		res := w.RunRawEnv(t, with(relayEnv), "", 0, "tls-readiness")
		if res.ExitCode != 0 {
			t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", res.ExitCode, res.Stdout, res.Stderr)
		}
		for name, want := range map[string]string{
			"stripe":         "stripe - - - - not configured",
			"smtp":           "smtp " + mailServer.Addr() + " SMTP STARTTLS TLS 1.3 X25519MLKEM768 hybrid, trusted",
			"error-relay":    "error-relay " + classicalRelay + " HTTPS TLS 1.3 ",
			"backup-storage": "backup-storage - - - - not configured",
		} {
			if got := row(t, res.Stdout, name); !strings.HasPrefix(got, want) {
				t.Errorf("%s row = %q, want prefix %q", name, got, want)
			}
		}
		if got := row(t, res.Stdout, "error-relay"); !strings.HasSuffix(got, " classical, trusted") || strings.Contains(got, "MLKEM") {
			t.Errorf("error-relay row = %q, want a classical group, trusted", got)
		}
	})

	t.Run("reports a plain loopback Stripe override without TLS", func(t *testing.T) {
		fakeStripe := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			requests.Add(1)
		}))
		t.Cleanup(fakeStripe.Close)
		res := w.RunRawEnv(t, with(map[string]string{
			"FLIP_WEB_ORIGIN":            "https://localhost:8443",
			"FLIP_STRIPE_SECRET_KEY":     "sk_test_flip",
			"FLIP_STRIPE_WEBHOOK_SECRET": "whsec_test_flip",
			"FLIP_STRIPE_PRODUCT_ID":     "prod_test_flip",
			"FLIP_STRIPE_PRICE_MONTHLY":  "price_test_monthly",
			"FLIP_STRIPE_PRICE_ANNUAL":   "price_test_annual",
			"FLIP_STRIPE_API_BASE":       fakeStripe.URL,
		}), "", 0, "tls-readiness")
		if res.ExitCode != 0 {
			t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", res.ExitCode, res.Stdout, res.Stderr)
		}
		if got := row(t, res.Stdout, "stripe"); got != "stripe - - - - plain http loopback endpoint, no TLS" {
			t.Errorf("stripe row = %q", got)
		}
	})

	t.Run("fails a Stripe override flip web would refuse", func(t *testing.T) {
		res := w.RunRawEnv(t, with(map[string]string{
			"FLIP_WEB_ORIGIN":            "https://localhost:8443",
			"FLIP_STRIPE_SECRET_KEY":     "sk_test_flip",
			"FLIP_STRIPE_WEBHOOK_SECRET": "whsec_test_flip",
			"FLIP_STRIPE_PRODUCT_ID":     "prod_test_flip",
			"FLIP_STRIPE_PRICE_MONTHLY":  "price_test_monthly",
			"FLIP_STRIPE_PRICE_ANNUAL":   "price_test_annual",
			"FLIP_STRIPE_API_BASE":       "https://stripe.example.test",
		}), "", 0, "tls-readiness")
		if res.ExitCode == 0 {
			t.Fatalf("exit 0, want a configuration failure\nstdout: %s", res.Stdout)
		}
		if got := row(t, res.Stdout, "stripe"); got != "stripe - - - - FAIL configuration" {
			t.Errorf("stripe row = %q", got)
		}
	})

	t.Run("names a trust failure and keeps the group", func(t *testing.T) {
		res := w.RunRawEnv(t, with(storeEnv), "", 0, "tls-readiness")
		if res.ExitCode == 0 {
			t.Fatalf("exit 0 with an untrusted backup store\nstdout: %s", res.Stdout)
		}
		if got := row(t, res.Stdout, "backup-storage"); got != "backup-storage "+hybridStore+" HTTPS TLS 1.3 X25519MLKEM768 FAIL trust" {
			t.Errorf("backup-storage row = %q", got)
		}
		if !strings.Contains(res.Stderr, "backup-storage: certificate not trusted for 127.0.0.1") {
			t.Errorf("stderr does not name the trust failure:\n%s", res.Stderr)
		}
		if strings.Contains(res.Stdout+res.Stderr, "fixture-secret-access-key") {
			t.Error("output carries the backup credential")
		}
	})

	t.Run("names a negotiation failure", func(t *testing.T) {
		closed, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(closed.Addr().String())
		_ = closed.Close()
		res := w.RunRawEnv(t, with(map[string]string{"FLIP_MAIL_SMTP_PORT": port}), "", 0, "tls-readiness", "--timeout", "3s")
		if res.ExitCode == 0 {
			t.Fatalf("exit 0 with no relay listening\nstdout: %s", res.Stdout)
		}
		if got := row(t, res.Stdout, "smtp"); !strings.HasSuffix(got, "SMTP STARTTLS - - FAIL negotiation") {
			t.Errorf("smtp row = %q", got)
		}
		if !strings.Contains(res.Stderr, "smtp: TLS negotiation failed: SMTP STARTTLS 127.0.0.1:"+port) {
			t.Errorf("stderr does not name the negotiation failure:\n%s", res.Stderr)
		}
	})

	t.Run("require-hybrid fails a classical provider", func(t *testing.T) {
		res := w.RunRawEnv(t, with(relayEnv), "", 0, "tls-readiness", "--require-hybrid")
		if res.ExitCode == 0 {
			t.Fatalf("exit 0 with a classical error relay\nstdout: %s", res.Stdout)
		}
		if got := row(t, res.Stdout, "error-relay"); !strings.HasSuffix(got, "FAIL classical") {
			t.Errorf("error-relay row = %q", got)
		}
		if got := row(t, res.Stdout, "smtp"); !strings.HasSuffix(got, "hybrid, trusted") {
			t.Errorf("smtp row = %q, want the hybrid relay still passing", got)
		}
		if !strings.Contains(res.Stderr, "error-relay: negotiated ") || !strings.Contains(res.Stderr, "--require-hybrid") {
			t.Errorf("stderr does not explain the gate:\n%s", res.Stderr)
		}
	})

	// The probes handshake and leave: no request reached a provider, no
	// message or AUTH reached the relay.
	if n := requests.Load(); n != 0 {
		t.Errorf("providers received %d HTTP requests, want none", n)
	}
	if msgs := mailServer.Messages(); len(msgs) != 0 {
		t.Errorf("relay received %d messages, want none", len(msgs))
	}
	if n := mailServer.AuthAttempts(); n != 0 {
		t.Errorf("relay received %d AUTH commands, want none", n)
	}
}

// loopbackLeaf is a leaf for 127.0.0.1 signed by ca, since provider
// endpoints here are addresses rather than names.
func loopbackLeaf(t *testing.T, ca verifyAuthority) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(3),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, key.Public(), ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
