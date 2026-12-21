package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// runWebIn executes `flip web` with args, from dir as the working directory,
// with ctx as the command's context (so a caller can cancel it to trigger
// graceful shutdown), and returns the error it reported.
//
// The working directory is what makes "created nothing" observable. A
// command that got as far as opening a journal or starting the scheduler
// would leave evidence on disk -- which the caller can then inspect.
func runWebIn(t *testing.T, ctx context.Context, dir string, args ...string) error {
	t.Helper()
	prev, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	cmd := newWebCmd()
	cmd.SetArgs(args)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetContext(ctx)
	return cmd.Execute()
}

// clearWebSecurityEnv sets every FLIP_WEB_* variable to "" for the
// duration of the test (t.Setenv restores the previous value afterwards),
// so a developer's own shell environment can never make a test pass or
// fail differently than CI.
func clearWebSecurityEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"FLIP_WEB_ADDR", "FLIP_WEB_ORIGIN", "FLIP_WEB_TLS_CERT_FILE", "FLIP_WEB_TLS_KEY_FILE",
		"FLIP_WEB_COOKIE_HASH_KEY", "FLIP_WEB_CSRF_KEY", "FLIP_WEB_TRUSTED_PROXIES", "FLIP_WEB_REFRESH_RECOVERY_KEY_FILE",
		"FLIP_WEB_LOCAL_USER_ID",
	} {
		t.Setenv(name, "")
	}
}

// TestRemovedLocalUserEnvFailsClosed pins that the retired loopback mode is
// refused, not silently ignored, and that it is refused before `flip web`
// opens a journal or binds a port.
func TestRemovedLocalUserEnvFailsClosed(t *testing.T) {
	clearWebSecurityEnv(t)
	t.Setenv("FLIP_WEB_LOCAL_USER_ID", "77777777-7777-4777-8777-777777777777")
	dir := t.TempDir()
	err := runWebIn(t, context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "FLIP_WEB_LOCAL_USER_ID") || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("`flip web` with the removed setting = %v, want a fail-closed error naming it", err)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil || len(entries) != 0 {
		t.Errorf("a refused `flip web` created %v (%v)", entries, readErr)
	}
}

// TestWebFailsClosedWithoutSecurityConfig is the structural half of failing
// closed at startup: not just that `flip web` fails
// without a deployment configuration, but that it fails before it has done
// anything at all -- no journal, no listener.
//
// The assertion is the empty directory. Opening a journal or starting a
// listener would both leave evidence (journal.db at minimum, or a bound
// port); this test only needs the filesystem half, since a bound port
// cannot be observed the same way, but tlweb.LoadSecurityConfig running as
// runWeb's first statement (see web.go) makes both true by construction.
func TestWebFailsClosedWithoutSecurityConfig(t *testing.T) {
	clearWebSecurityEnv(t)
	dir := t.TempDir()
	err := runWebIn(t, context.Background(), dir)
	if err == nil {
		t.Fatal("`flip web` with no FLIP_WEB_* configuration succeeded, want a fail-closed error")
	}
	if !strings.Contains(err.Error(), "FLIP_WEB_ADDR") {
		t.Errorf("error = %v, want it to name the missing setting", err)
	}

	var created []string
	walkErr := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != dir {
			created = append(created, path)
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk %s: %v", dir, walkErr)
	}
	if len(created) != 0 {
		t.Errorf("a failed `flip web` created %v; the fail-closed check must come before any journal "+
			"or listener work", created)
	}
}

// TestWebDeclaresNoLegacyFlags pins the absence of the --user/--host/--port
// flags this command used to carry. There is no owner or bind address to
// select on the command line at all now -- both come from FLIP_WEB_*
// environment variables (web.go) -- so an argv naming one is simply an
// unknown-flag parse error, not a case this command's own RunE needs to
// special-case.
func TestWebDeclaresNoLegacyFlags(t *testing.T) {
	for _, name := range []string{"user", "host", "port"} {
		if flag := newWebCmd().Flags().Lookup(name); flag != nil {
			t.Errorf("`flip web` still declares a --%s flag", name)
		}
	}
	clearWebSecurityEnv(t)
	err := runWebIn(t, context.Background(), t.TempDir(), "--user", "00000000-0000-4000-8000-000000000001")
	if err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Errorf("`flip web --user ...` error = %v, want an unknown-flag parse error", err)
	}
}

// TestWebStartsServesPublicRoutesAndShutsDownCleanly is the positive case:
// given a complete, valid FLIP_WEB_* configuration, the command actually
// binds, serves the two PolicyPublic routes over HTTPS, and shuts down
// cleanly (RunE returns nil) when its context is canceled. Denial of every
// non-Public route, forwarded-header handling, and the compiled-binary
// process boundary are e2e's job (e2e/cli_web_test.go); this only proves
// runWeb's own wiring -- LoadSecurityConfig into NewServer into a real
// *http.Server -- is correct.
func TestWebStartsServesPublicRoutesAndShutsDownCleanly(t *testing.T) {
	dir := t.TempDir()
	addr := freeLoopbackAddr(t)
	certFile, keyFile := writeSelfSignedCert(t, dir, "127.0.0.1")

	t.Setenv("FLIP_WEB_ADDR", addr)
	t.Setenv("FLIP_WEB_ORIGIN", "https://"+addr)
	t.Setenv("FLIP_WEB_TLS_CERT_FILE", certFile)
	t.Setenv("FLIP_WEB_TLS_KEY_FILE", keyFile)
	t.Setenv("FLIP_WEB_COOKIE_HASH_KEY", hex.EncodeToString(bytes32(0x11)))
	t.Setenv("FLIP_WEB_CSRF_KEY", hex.EncodeToString(bytes32(0x22)))
	t.Setenv("FLIP_WEB_TRUSTED_PROXIES", "none")
	t.Setenv("FLIP_WEB_REFRESH_RECOVERY_KEY_FILE", writeRecoveryKeyFile(t, t.TempDir()))
	// The scheduler's first market tick starts with the server; a closed
	// local port keeps it offline, and shutdown must not wait for it.
	t.Setenv("FLIP_API_BASE", "http://127.0.0.1:1")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runWebIn(t, ctx, dir) }()

	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
	url := "https://" + addr + "/api/tax-config"
	var resp *http.Response
	var err error
	for i := 0; i < 100; i++ {
		resp, err = client.Get(url)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("GET %s: %v (server never came up)", url, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /api/tax-config = %d, want 200", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runWeb after shutdown = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runWeb did not return within 5s of cancellation")
	}
}

// freeLoopbackAddr reserves an ephemeral loopback port and returns its
// "host:port" address, closing the listener immediately -- there is a
// narrow race with anything else grabbing the same port before the real
// server binds it, acceptable for a test.
func freeLoopbackAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a free port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close reserved listener: %v", err)
	}
	return addr
}

// writeSelfSignedCert writes a throwaway self-signed ECDSA certificate/key
// pair for host into dir, returning both file paths.
func writeSelfSignedCert(t *testing.T, dir, host string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certFile = filepath.Join(dir, "test-cert.pem")
	keyFile = filepath.Join(dir, "test-key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certFile, keyFile
}

// bytes32 fills a 32-byte slice with a repeated marker byte, for a
// deterministic (never real) CSRF/cookie-hash test key.
func bytes32(marker byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = marker
	}
	return b
}

// FLIP_MARKET_TICK_SECONDS is a test seam: only a positive whole number of
// seconds replaces the default cadence, and nothing it holds fails startup.
// writeRecoveryKeyFile writes a private, one-version refresh recovery key
// file into dir, which must not be the journal's directory.
func writeRecoveryKeyFile(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "recovery.keys")
	if err := os.WriteFile(path, []byte("1 "+hex.EncodeToString(bytes32(0x33))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestWebRefusesARecoveryKeyBesideTheJournal pins that the key encrypting
// refresh recovery results never sits with journal.db and its backups.
func TestWebRefusesARecoveryKeyBesideTheJournal(t *testing.T) {
	dir := t.TempDir()
	addr := freeLoopbackAddr(t)
	certFile, keyFile := writeSelfSignedCert(t, dir, "127.0.0.1")
	journalDir := filepath.Join(dir, filepath.Dir(journal.DefaultJournalPath))
	if err := os.MkdirAll(journalDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLIP_WEB_ADDR", addr)
	t.Setenv("FLIP_WEB_ORIGIN", "https://"+addr)
	t.Setenv("FLIP_WEB_TLS_CERT_FILE", certFile)
	t.Setenv("FLIP_WEB_TLS_KEY_FILE", keyFile)
	t.Setenv("FLIP_WEB_COOKIE_HASH_KEY", hex.EncodeToString(bytes32(0x11)))
	t.Setenv("FLIP_WEB_CSRF_KEY", hex.EncodeToString(bytes32(0x22)))
	t.Setenv("FLIP_WEB_TRUSTED_PROXIES", "none")
	t.Setenv("FLIP_WEB_REFRESH_RECOVERY_KEY_FILE", writeRecoveryKeyFile(t, journalDir))
	err := runWebIn(t, context.Background(), dir)
	if err == nil || !strings.Contains(err.Error(), "FLIP_WEB_REFRESH_RECOVERY_KEY_FILE") {
		t.Fatalf("flip web with the key beside the journal = %v, want a fail-closed error naming the setting", err)
	}
}

// Account deletion and the restore check pass FLIP_WEB_ORIGIN untrimmed, so a
// stray newline in the env file must not turn a loopback origin public and
// refuse the test key flip web starts on.
func TestLoadBillingClientAcceptsATestKeyOnAPaddedLoopbackOrigin(t *testing.T) {
	t.Setenv("FLIP_WEB_ORIGIN", "https://localhost:8443\n")
	t.Setenv("FLIP_STRIPE_SECRET_KEY", "sk_test_flip")
	t.Setenv("FLIP_STRIPE_WEBHOOK_SECRET", "whsec_test_flip")
	t.Setenv("FLIP_STRIPE_PRODUCT_ID", "prod_test_flip")
	t.Setenv("FLIP_STRIPE_PRICE_MONTHLY", "price_test_monthly")
	t.Setenv("FLIP_STRIPE_PRICE_ANNUAL", "price_test_annual")
	t.Setenv("FLIP_STRIPE_API_BASE", "")
	client, err := loadBillingClient(os.Getenv("FLIP_WEB_ORIGIN"))
	if err != nil || client == nil {
		t.Fatalf("loadBillingClient = (%v, %v), want a client", client, err)
	}
}

func TestMarketTickSeam(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"":    0,
		"2":   2 * time.Second,
		"0":   0,
		"-5":  0,
		"1.5": 0,
		"abc": 0,
	} {
		t.Setenv("FLIP_MARKET_TICK_SECONDS", value)
		if got := marketTickSeam(); got != want {
			t.Errorf("FLIP_MARKET_TICK_SECONDS=%q = %v, want %v", value, got, want)
		}
	}
}
