package mail

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validMailEnv() map[string]string {
	return map[string]string{
		"FLIP_MAIL_SMTP_HOST":            "smtp.example.com",
		"FLIP_MAIL_SMTP_PORT":            "587",
		"FLIP_MAIL_SMTP_USERNAME":        "flip-mailer",
		"FLIP_MAIL_SMTP_PASSWORD":        "s3cr3t-password",
		"FLIP_MAIL_SENDER":               "no-reply@flip.example.com",
		"FLIP_MAIL_ORIGIN":               "https://flip.example.com",
		"FLIP_MAIL_EMAIL_HASH_KEY":       hex.EncodeToString(bytes.Repeat([]byte{0x11}, 32)),
		"FLIP_MAIL_MAX_CONCURRENT_SENDS": "4",
	}
}

func getenvFromMap(env map[string]string) func(string) string {
	return func(key string) string { return env[key] }
}

func TestLoadConfigAcceptsACompleteValidEnvironment(t *testing.T) {
	env := validMailEnv()
	cfg, err := LoadConfig(getenvFromMap(env))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.SMTPHost != "smtp.example.com" || cfg.SMTPPort != 587 {
		t.Errorf("host/port = %q/%d", cfg.SMTPHost, cfg.SMTPPort)
	}
	if cfg.SMTPUsername != "flip-mailer" || cfg.SMTPPassword != "s3cr3t-password" {
		t.Errorf("username/password = %q/%q", cfg.SMTPUsername, cfg.SMTPPassword)
	}
	if cfg.Sender.Key != "no-reply@flip.example.com" {
		t.Errorf("Sender.Key = %q", cfg.Sender.Key)
	}
	if cfg.Origin != "https://flip.example.com" {
		t.Errorf("Origin = %q", cfg.Origin)
	}
	if len(cfg.EmailHashKey) != 32 {
		t.Errorf("EmailHashKey length = %d, want 32", len(cfg.EmailHashKey))
	}
	if cfg.MaxConcurrentSends != 4 {
		t.Errorf("MaxConcurrentSends = %d, want 4", cfg.MaxConcurrentSends)
	}
}

// TestLoadConfigFailsClosedOnEachMissingSetting pins that every required
// setting is actually required: clearing any one of them alone must fail
// the whole load, never silently fall back to an unset/default value --
// there is no partially-valid Config.
func TestLoadConfigFailsClosedOnEachMissingSetting(t *testing.T) {
	for _, name := range []string{
		"FLIP_MAIL_SMTP_HOST", "FLIP_MAIL_SMTP_PORT", "FLIP_MAIL_SMTP_USERNAME",
		"FLIP_MAIL_SMTP_PASSWORD", "FLIP_MAIL_SENDER", "FLIP_MAIL_ORIGIN",
		"FLIP_MAIL_EMAIL_HASH_KEY", "FLIP_MAIL_MAX_CONCURRENT_SENDS",
	} {
		t.Run(name, func(t *testing.T) {
			env := validMailEnv()
			env[name] = ""
			_, err := LoadConfig(getenvFromMap(env))
			if err == nil {
				t.Fatalf("LoadConfig with %s unset succeeded, want a fail-closed error", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error = %v, want it to name %s", err, name)
			}
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) {
				t.Errorf("error type = %T, want *ConfigError", err)
			}
		})
	}
}

func TestLoadConfigRejectsMalformedSMTPPort(t *testing.T) {
	for _, port := range []string{"0", "-1", "65536", "not-a-number", ""} {
		t.Run(port, func(t *testing.T) {
			env := validMailEnv()
			env["FLIP_MAIL_SMTP_PORT"] = port
			if _, err := LoadConfig(getenvFromMap(env)); err == nil {
				t.Fatalf("port %q accepted, want rejected", port)
			}
		})
	}
}

func TestLoadConfigRejectsMalformedSender(t *testing.T) {
	for _, sender := range []string{"not-an-email", " ", "a@b@c.com"} {
		t.Run(sender, func(t *testing.T) {
			env := validMailEnv()
			env["FLIP_MAIL_SENDER"] = sender
			if _, err := LoadConfig(getenvFromMap(env)); err == nil {
				t.Fatalf("sender %q accepted, want rejected", sender)
			}
		})
	}
}

func TestLoadConfigRejectsNonHTTPSOrDecoratedOrigin(t *testing.T) {
	for _, origin := range []string{
		"http://flip.example.com",
		"https://flip.example.com/path",
		"https://flip.example.com?query=1",
		"https://flip.example.com#frag",
		"https://user:pass@flip.example.com",
		"ftp://flip.example.com",
		"not a url",
		"",
	} {
		t.Run(origin, func(t *testing.T) {
			env := validMailEnv()
			env["FLIP_MAIL_ORIGIN"] = origin
			if _, err := LoadConfig(getenvFromMap(env)); err == nil {
				t.Fatalf("origin %q accepted, want rejected", origin)
			}
		})
	}
}

func TestLoadConfigRejectsMalformedEmailHashKey(t *testing.T) {
	for _, key := range []string{
		hex.EncodeToString(bytes.Repeat([]byte{0x11}, 16)), // too short
		"not-hex-at-all-not-hex-at-all-not-hex-at-all-32",
		"",
	} {
		t.Run(key, func(t *testing.T) {
			env := validMailEnv()
			env["FLIP_MAIL_EMAIL_HASH_KEY"] = key
			if _, err := LoadConfig(getenvFromMap(env)); err == nil {
				t.Fatalf("key %q accepted, want rejected", key)
			}
		})
	}
}

func TestLoadConfigRejectsMalformedMaxConcurrentSends(t *testing.T) {
	for _, v := range []string{"0", "-1", "257", "not-a-number", ""} {
		t.Run(v, func(t *testing.T) {
			env := validMailEnv()
			env["FLIP_MAIL_MAX_CONCURRENT_SENDS"] = v
			if _, err := LoadConfig(getenvFromMap(env)); err == nil {
				t.Fatalf("value %q accepted, want rejected", v)
			}
		})
	}
}

func TestConfigStringRedactsSecrets(t *testing.T) {
	cfg, err := LoadConfig(getenvFromMap(validMailEnv()))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	for _, rendered := range []string{
		fmt.Sprintf("%v", cfg),
		fmt.Sprintf("%+v", cfg),
		fmt.Sprintf("%#v", cfg),
		cfg.String(),
	} {
		if strings.Contains(rendered, "s3cr3t-password") {
			t.Errorf("rendering %q leaks SMTPPassword", rendered)
		}
		if strings.Contains(rendered, hex.EncodeToString(bytes.Repeat([]byte{0x11}, 32))) {
			t.Errorf("rendering %q leaks EmailHashKey", rendered)
		}
	}
}

func TestConfigErrorNeverIncludesTheSecretValue(t *testing.T) {
	env := validMailEnv()
	env["FLIP_MAIL_SMTP_PASSWORD"] = ""
	_, err := LoadConfig(getenvFromMap(env))
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "s3cr3t-password") {
		t.Errorf("error %q leaks the configured secret", err.Error())
	}
}

// -- FLIP_MAIL_SMTP_CA_FILE, the one optional setting ------------------------

// TestLoadConfigLeavesRootCAsNilWithoutABundle pins that the ordinary
// deployment -- a relay with a publicly-issued certificate -- configures no
// trust anchor of its own, and that nil is what reaches crypto/tls as "use
// the platform roots".
func TestLoadConfigLeavesRootCAsNilWithoutABundle(t *testing.T) {
	cfg, err := LoadConfig(getenvFromMap(validMailEnv()))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.rootCAs != nil {
		t.Error("rootCAs is non-nil without FLIP_MAIL_SMTP_CA_FILE; the platform roots would be replaced")
	}
}

func TestLoadConfigAcceptsAPEMCertificateBundle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, selfSignedCAPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	env := validMailEnv()
	env["FLIP_MAIL_SMTP_CA_FILE"] = path
	cfg, err := LoadConfig(getenvFromMap(env))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.rootCAs == nil {
		t.Fatal("rootCAs is nil after a valid bundle was configured")
	}
}

// TestLoadConfigFailsClosedOnAnUnusableBundle covers both ways the setting
// can be wrong -- a path that is not there, and a file that holds no
// certificate -- and proves neither degrades quietly into "platform roots
// only", which would leave an operator debugging a TLS failure from the
// wrong end.
func TestLoadConfigFailsClosedOnAnUnusableBundle(t *testing.T) {
	notPEM := filepath.Join(t.TempDir(), "not-a-bundle.pem")
	if err := os.WriteFile(notPEM, []byte("this is not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"missing file": filepath.Join(t.TempDir(), "absent.pem"),
		"not a bundle": notPEM,
	} {
		t.Run(name, func(t *testing.T) {
			env := validMailEnv()
			env["FLIP_MAIL_SMTP_CA_FILE"] = path
			_, err := LoadConfig(getenvFromMap(env))
			var configErr *ConfigError
			if !errors.As(err, &configErr) {
				t.Fatalf("LoadConfig = %v, want a *ConfigError", err)
			}
			if configErr.Field != "FLIP_MAIL_SMTP_CA_FILE" {
				t.Errorf("ConfigError.Field = %q", configErr.Field)
			}
			if strings.Contains(err.Error(), path) {
				t.Errorf("error %q echoes the configured path", err.Error())
			}
		})
	}
}

// selfSignedCAPEM mints a throwaway CA certificate, so this test needs no
// fixture file and no network.
func selfSignedCAPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "flip test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

// -- LoadOptionalConfig ------------------------------------------------------

// TestLoadOptionalConfigDistinguishesUnsetFromMisconfigured pins the
// difference a deployment depends on: no FLIP_MAIL_* variable at all is a
// choice (no mail, and the lifecycle routes answer 503), while a partial
// environment is a mistake that must fail startup rather than quietly
// disable email.
func TestLoadOptionalConfigDistinguishesUnsetFromMisconfigured(t *testing.T) {
	cfg, configured, err := LoadOptionalConfig(getenvFromMap(map[string]string{}))
	if err != nil || configured {
		t.Fatalf("LoadOptionalConfig(empty) = (%v, %v, %v), want an unconfigured, error-free result", cfg, configured, err)
	}

	full := validMailEnv()
	if _, configured, err = LoadOptionalConfig(getenvFromMap(full)); err != nil || !configured {
		t.Fatalf("LoadOptionalConfig(complete) configured = %v, err = %v", configured, err)
	}

	for _, only := range []string{"FLIP_MAIL_SMTP_HOST", "FLIP_MAIL_SENDER", "FLIP_MAIL_SMTP_CA_FILE"} {
		t.Run("only "+only, func(t *testing.T) {
			partial := map[string]string{only: full[only]}
			if partial[only] == "" {
				partial[only] = "/some/path.pem"
			}
			_, configured, err := LoadOptionalConfig(getenvFromMap(partial))
			if err == nil {
				t.Fatalf("a partial environment loaded without error (configured = %v)", configured)
			}
			if configured {
				t.Error("a failed load reported itself configured")
			}
		})
	}
}
