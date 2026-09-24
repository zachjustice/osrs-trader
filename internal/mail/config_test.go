package mail

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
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
