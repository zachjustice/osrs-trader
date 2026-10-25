package web

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// validSecurityEnv returns a complete, valid FLIP_WEB_* environment (as a
// map, for ParseSecurityConfig's injected getenv) pointing at a throwaway
// self-signed certificate under dir. Individual tests mutate a copy to
// break exactly one setting.
func validSecurityEnv(t *testing.T, dir string) map[string]string {
	t.Helper()
	certFile, keyFile := writeTestCert(t, dir)
	return map[string]string{
		"FLIP_WEB_ADDR":                      "127.0.0.1:8443",
		"FLIP_WEB_ORIGIN":                    "https://flip.example.com",
		"FLIP_WEB_TLS_CERT_FILE":             certFile,
		"FLIP_WEB_TLS_KEY_FILE":              keyFile,
		"FLIP_WEB_COOKIE_HASH_KEY":           hex.EncodeToString(bytes.Repeat([]byte{0x11}, 32)),
		"FLIP_WEB_CSRF_KEY":                  hex.EncodeToString(bytes.Repeat([]byte{0x22}, 32)),
		"FLIP_WEB_TRUSTED_PROXIES":           "none",
		"FLIP_WEB_REFRESH_RECOVERY_KEY_FILE": writeRecoveryKeyFile(t, dir, "1 "+hex.EncodeToString(bytes.Repeat([]byte{0x33}, 32))+"\n"),
	}
}

// writeRecoveryKeyFile writes a private recovery key file under dir.
func writeRecoveryKeyFile(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "recovery.keys")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func getenvFromMap(env map[string]string) func(string) string {
	return func(key string) string { return env[key] }
}

func TestLoadSecurityConfigAcceptsACompleteValidEnvironment(t *testing.T) {
	env := validSecurityEnv(t, t.TempDir())
	cfg, err := LoadSecurityConfig(getenvFromMap(env))
	if err != nil {
		t.Fatalf("LoadSecurityConfig: %v", err)
	}
	if cfg.Addr != "127.0.0.1:8443" {
		t.Errorf("Addr = %q", cfg.Addr)
	}
	if cfg.scheme != "https" || cfg.host != "flip.example.com" {
		t.Errorf("scheme/host = %q/%q, want https/flip.example.com", cfg.scheme, cfg.host)
	}
	if len(cfg.CSRFKey) != 32 || len(cfg.CookieHashKey) != 32 {
		t.Errorf("key lengths = %d/%d, want 32/32", len(cfg.CSRFKey), len(cfg.CookieHashKey))
	}
}

// TestLoadSecurityConfigFailsClosedOnEachMissingSetting pins that every
// required setting is actually required: clearing any one of them alone
// must fail the whole load, never silently fall back to an unset/default
// value.
func TestLoadSecurityConfigFailsClosedOnEachMissingSetting(t *testing.T) {
	for _, name := range []string{
		"FLIP_WEB_ADDR", "FLIP_WEB_ORIGIN", "FLIP_WEB_TLS_CERT_FILE", "FLIP_WEB_TLS_KEY_FILE",
		"FLIP_WEB_COOKIE_HASH_KEY", "FLIP_WEB_CSRF_KEY", "FLIP_WEB_TRUSTED_PROXIES", "FLIP_WEB_REFRESH_RECOVERY_KEY_FILE",
	} {
		t.Run(name, func(t *testing.T) {
			env := validSecurityEnv(t, t.TempDir())
			env[name] = ""
			_, err := LoadSecurityConfig(getenvFromMap(env))
			if err == nil {
				t.Fatalf("LoadSecurityConfig with %s unset succeeded, want a fail-closed error", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error = %v, want it to name %s", err, name)
			}
		})
	}
}

// TestLoadSecurityConfigRefusesTheRemovedLocalMode pins that the retired
// FLIP_WEB_LOCAL_USER_ID is refused rather than ignored: an operator who still
// sets it would otherwise believe the unauthenticated loopback mode is on.
func TestLoadSecurityConfigRefusesTheRemovedLocalMode(t *testing.T) {
	env := validSecurityEnv(t, t.TempDir())
	env["FLIP_WEB_LOCAL_USER_ID"] = "77777777-7777-4777-8777-777777777777"
	_, err := LoadSecurityConfig(getenvFromMap(env))
	if err == nil {
		t.Fatal("LoadSecurityConfig with FLIP_WEB_LOCAL_USER_ID set succeeded, want a fail-closed error")
	}
	for _, want := range []string{"FLIP_WEB_LOCAL_USER_ID", "removed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), env["FLIP_WEB_LOCAL_USER_ID"]) {
		t.Errorf("error echoes the setting's value: %v", err)
	}
}

// TestLoadSecurityConfigNeverLeaksKeyMaterial pins that secret values never
// appear in command output, at the one place a key
// value could otherwise leak: the error path itself, if a future edit
// accidentally interpolated the raw value into a message.
func TestLoadSecurityConfigNeverLeaksKeyMaterial(t *testing.T) {
	env := validSecurityEnv(t, t.TempDir())
	secretValue := "deadbeef" // deliberately too short: exercises the invalid-length error path
	env["FLIP_WEB_CSRF_KEY"] = secretValue
	_, err := LoadSecurityConfig(getenvFromMap(env))
	if err == nil {
		t.Fatal("LoadSecurityConfig with a short CSRF key succeeded")
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Errorf("error echoed the offending key value: %v", err)
	}
}

// TestLoadSecurityConfigValidatesTheRecoveryKeyFile pins the
// deployment rules for the refresh recovery key: an absolute, private,
// well-formed file, never echoed, and never inside the journal directory.
func TestLoadSecurityConfigValidatesTheRecoveryKeyFile(t *testing.T) {
	keyHex := hex.EncodeToString(bytes.Repeat([]byte{0x44}, 32))
	for name, setup := range map[string]func(dir string) string{
		"missing file":   func(dir string) string { return filepath.Join(dir, "absent.keys") },
		"relative path":  func(string) string { return "recovery.keys" },
		"malformed line": func(dir string) string { return writeRecoveryKeyFile(t, dir, "1 "+keyHex[:20]+"\n") },
		"no key":         func(dir string) string { return writeRecoveryKeyFile(t, dir, "# empty\n") },
		"duplicate version": func(dir string) string {
			return writeRecoveryKeyFile(t, dir, "1 "+keyHex+"\n1 "+keyHex+"\n")
		},
		"readable by others": func(dir string) string {
			path := writeRecoveryKeyFile(t, dir, "1 "+keyHex+"\n")
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
			return path
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			env := validSecurityEnv(t, dir)
			env["FLIP_WEB_REFRESH_RECOVERY_KEY_FILE"] = setup(t.TempDir())
			_, err := LoadSecurityConfig(getenvFromMap(env))
			if err == nil {
				t.Fatal("LoadSecurityConfig accepted the key file")
			}
			if !strings.Contains(err.Error(), "FLIP_WEB_REFRESH_RECOVERY_KEY_FILE") || strings.Contains(err.Error(), keyHex[:16]) {
				t.Errorf("error = %v, want it to name the setting and never the key", err)
			}
		})
	}

	t.Run("journal directory", func(t *testing.T) {
		dir := t.TempDir()
		env := validSecurityEnv(t, dir)
		cfg, err := LoadSecurityConfig(getenvFromMap(env))
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckRecoveryKeyLocation(cfg, filepath.Join(t.TempDir(), "journal.db")); err != nil {
			t.Errorf("key file outside the journal directory refused: %v", err)
		}
		for _, journalPath := range []string{filepath.Join(dir, "journal.db"), filepath.Join(filepath.Dir(dir), "journal.db")} {
			if err := CheckRecoveryKeyLocation(cfg, journalPath); err == nil {
				t.Errorf("key file under the journal directory of %s accepted", journalPath)
			}
		}
	})
}

func TestLoadSecurityConfigRejectsMalformedOrigin(t *testing.T) {
	for _, bad := range []string{
		"flip.example.com",               // no scheme
		"http://flip.example.com",        // not https
		"https://flip.example.com/",      // has a path
		"https://flip.example.com/login", // has a path
		"https://flip.example.com?x=1",   // has a query
		"https://user@flip.example.com",  // has userinfo
	} {
		t.Run(bad, func(t *testing.T) {
			env := validSecurityEnv(t, t.TempDir())
			env["FLIP_WEB_ORIGIN"] = bad
			if _, err := LoadSecurityConfig(getenvFromMap(env)); err == nil {
				t.Errorf("origin %q accepted, want rejected", bad)
			}
		})
	}
}

func TestLoadSecurityConfigRejectsMalformedTrustedProxies(t *testing.T) {
	for _, bad := range []string{
		"127.0.0.1,not-an-address",
		"none,127.0.0.1", // "none" is the whole value or nothing
		",",
	} {
		t.Run(bad, func(t *testing.T) {
			env := validSecurityEnv(t, t.TempDir())
			env["FLIP_WEB_TRUSTED_PROXIES"] = bad
			_, err := LoadSecurityConfig(getenvFromMap(env))
			if err == nil {
				t.Fatalf("trusted proxies %q accepted, want rejected", bad)
			}
			if !strings.Contains(err.Error(), "FLIP_WEB_TRUSTED_PROXIES") {
				t.Errorf("error = %v, want it to name FLIP_WEB_TRUSTED_PROXIES", err)
			}
		})
	}
}

// "none" is the explicit way to trust no peer, so a deployment's proxy-trust
// choice is always written down rather than inherited from an unset variable.
func TestLoadSecurityConfigTrustsNoPeerForNone(t *testing.T) {
	for _, none := range []string{"none", " NONE "} {
		env := validSecurityEnv(t, t.TempDir())
		env["FLIP_WEB_TRUSTED_PROXIES"] = none
		cfg, err := LoadSecurityConfig(getenvFromMap(env))
		if err != nil {
			t.Fatalf("LoadSecurityConfig(%q): %v", none, err)
		}
		for _, peer := range []string{"127.0.0.1", "::1", "10.0.0.1"} {
			if cfg.isTrustedPeer(netip.MustParseAddr(peer)) {
				t.Errorf("%q trusts %s, want no trusted peer", none, peer)
			}
		}
	}
}

func TestLoadSecurityConfigParsesTrustedProxiesAsCIDRsAndAddresses(t *testing.T) {
	env := validSecurityEnv(t, t.TempDir())
	env["FLIP_WEB_TRUSTED_PROXIES"] = "10.0.0.5, 10.1.0.0/16"
	cfg, err := LoadSecurityConfig(getenvFromMap(env))
	if err != nil {
		t.Fatalf("LoadSecurityConfig: %v", err)
	}
	if !cfg.isTrustedPeer(netip.MustParseAddr("10.0.0.5")) {
		t.Error("10.0.0.5 not trusted")
	}
	if !cfg.isTrustedPeer(netip.MustParseAddr("10.1.5.5")) {
		t.Error("10.1.5.5 (in 10.1.0.0/16) not trusted")
	}
	if cfg.isTrustedPeer(netip.MustParseAddr("10.0.0.6")) {
		t.Error("10.0.0.6 trusted, want not (exact-address entry, not a range)")
	}
}

// -- resolveClientAddr: nearest-untrusted-hop -------------------------------

func TestResolveClientAddrDirectUntrustedPeerIgnoresForwardedFor(t *testing.T) {
	cfg := SecurityConfig{} // no trusted proxies at all
	addr, ok := cfg.resolveClientAddr("203.0.113.9:12345", "198.51.100.1")
	if !ok {
		t.Fatal("resolveClientAddr failed")
	}
	if addr.String() != "203.0.113.9" {
		t.Errorf("addr = %v, want the direct peer (198.51.100.1 must be ignored: untrusted peer)", addr)
	}
}

func TestResolveClientAddrTrustedPeerUsesNearestUntrustedHop(t *testing.T) {
	trusted := mustPrefixes(t, "10.0.0.1/32", "10.0.0.2/32")
	cfg := SecurityConfig{TrustedProxies: trusted}
	// Chain (left to right, oldest to newest): real client, then two
	// trusted proxies the request actually passed through, connecting peer
	// last.
	addr, ok := cfg.resolveClientAddr("10.0.0.2:1", "203.0.113.9, 10.0.0.1")
	if !ok {
		t.Fatal("resolveClientAddr failed")
	}
	if addr.String() != "203.0.113.9" {
		t.Errorf("addr = %v, want 203.0.113.9 (nearest hop not itself a trusted proxy)", addr)
	}
}

// TestResolveClientAddrFullyTrustedChainUsesLeftmost covers the "no
// untrusted hop at all" fallback: when every entry in X-Forwarded-For is
// itself a trusted proxy, the oldest (leftmost) entry is used as the best
// available claim about the real client.
func TestResolveClientAddrFullyTrustedChainUsesLeftmost(t *testing.T) {
	trusted := mustPrefixes(t, "10.0.0.0/24")
	cfg := SecurityConfig{TrustedProxies: trusted}
	addr, ok := cfg.resolveClientAddr("10.0.0.2:1", "10.0.0.9, 10.0.0.1")
	if !ok {
		t.Fatal("resolveClientAddr failed")
	}
	if addr.String() != "10.0.0.9" {
		t.Errorf("fully-trusted chain addr = %v, want the leftmost (oldest) entry 10.0.0.9", addr)
	}
}

func TestResolveClientAddrRejectsMalformedForwardedFor(t *testing.T) {
	trusted := mustPrefixes(t, "10.0.0.2/32")
	cfg := SecurityConfig{TrustedProxies: trusted}
	if _, ok := cfg.resolveClientAddr("10.0.0.2:1", "not-an-address"); ok {
		t.Error("malformed X-Forwarded-For from a trusted peer was accepted, want rejected")
	}
}

func mustPrefixes(t *testing.T, cidrs ...string) []netip.Prefix {
	t.Helper()
	out := make([]netip.Prefix, len(cidrs))
	for i, c := range cidrs {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			t.Fatalf("parse %q: %v", c, err)
		}
		out[i] = p
	}
	return out
}

// -- canonicalOriginMiddleware -----------------------------------------------

func TestCanonicalOriginMiddlewareAllowsExactMatch(t *testing.T) {
	s := secureTestServer(t)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/tax-config"))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

func TestCanonicalOriginMiddlewareRejectsHostMismatch(t *testing.T) {
	s := secureTestServer(t)
	req := secureRequest(http.MethodGet, "/api/tax-config")
	req.Host = "attacker.example.com"
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a mismatched Host", rr.Code)
	}
	body := decode[errorBody](t, rr.Body.Bytes())
	if body.Code != "origin_mismatch" {
		t.Errorf("code = %q, want %q", body.Code, "origin_mismatch")
	}
}

func TestCanonicalOriginMiddlewareRejectsSchemeMismatch(t *testing.T) {
	s := secureTestServer(t)
	req := secureRequest(http.MethodGet, "/api/tax-config")
	req.TLS = nil // plaintext connection to an https-only origin
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a plaintext request to an https origin", rr.Code)
	}
}

func TestCanonicalOriginMiddlewareIgnoresForwardedHeadersFromUntrustedPeer(t *testing.T) {
	s := secureTestServer(t) // no trusted proxies configured
	req := secureRequest(http.MethodGet, "/api/tax-config")
	req.Header.Set("X-Forwarded-Host", "example.com") // matches, but must not even be consulted
	req.Host = "attacker.example.com"                 // the actual (untrusted, direct) claim
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: an untrusted direct peer's Host must decide, not its forwarded headers", rr.Code)
	}
}

func TestCanonicalOriginMiddlewareHonorsForwardedHeadersFromTrustedPeer(t *testing.T) {
	s := secureTestServer(t)
	s.security.TrustedProxies = mustPrefixes(t, "192.0.2.0/24") // httptest.NewRequest's default RemoteAddr
	req := secureRequest(http.MethodGet, "/api/tax-config")
	req.Host = "internal-lb:8443" // what the trusted proxy itself looks like, not the canonical origin
	req.Header.Set("X-Forwarded-Host", "example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: a trusted peer's forwarded headers should establish the canonical origin: %s",
			rr.Code, rr.Body.String())
	}
}

func TestCanonicalOriginMiddlewareRejectsMalformedForwardedProtoFromTrustedPeer(t *testing.T) {
	s := secureTestServer(t)
	s.security.TrustedProxies = mustPrefixes(t, "192.0.2.0/24")
	req := secureRequest(http.MethodGet, "/api/tax-config")
	req.Header.Set("X-Forwarded-Proto", "ftp")
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a malformed X-Forwarded-Proto", rr.Code)
	}
	body := decode[errorBody](t, rr.Body.Bytes())
	if body.Code != "invalid_forwarding" {
		t.Errorf("code = %q, want %q", body.Code, "invalid_forwarding")
	}
}

// writeTestCert writes a throwaway self-signed ECDSA certificate/key pair
// into dir -- LoadSecurityConfig only needs a parseable matching pair, not
// a cryptographically meaningful one.
func writeTestCert(t *testing.T, dir string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "flip.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"flip.example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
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
