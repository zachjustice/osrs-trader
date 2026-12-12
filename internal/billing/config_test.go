package billing

import (
	"errors"
	"strings"
	"testing"
)

func stripeEnv(key string) func(string) string {
	env := map[string]string{
		envSecretKey:     key,
		envWebhookSecret: "whsec_flip",
		envProductID:     "prod_flip",
		envPriceMonthly:  "price_monthly",
		envPriceAnnual:   "price_annual",
	}
	return func(name string) string { return env[name] }
}

func TestTLSProbeTargetUsesTheValidatedAPIBase(t *testing.T) {
	cfg := Config{SecretKey: "sk_test_flip"}
	for _, tc := range []struct {
		name       string
		apiBase    string
		wantAddr   string
		wantServer string
		wantTLS    bool
		wantErr    bool
	}{
		{"Stripe default", "", "api.stripe.com:443", "api.stripe.com", true, false},
		{"HTTPS loopback override", "https://localhost:8443/v1", "localhost:8443", "localhost", true, false},
		{"HTTP loopback override", "http://127.0.0.1:12111", "", "", false, false},
		{"remote override", "https://stripe.invalid", "", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, tlsEnabled, err := TLSProbeTarget(cfg, tc.apiBase)
			if (err != nil) != tc.wantErr {
				t.Fatalf("TLSProbeTarget(%q) error = %v, want error=%v", tc.apiBase, err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if tlsEnabled != tc.wantTLS {
				t.Fatalf("TLSProbeTarget(%q) TLS = %v, want %v", tc.apiBase, tlsEnabled, tc.wantTLS)
			}
			if target.Addr != tc.wantAddr || target.ServerName != tc.wantServer {
				t.Errorf("TLSProbeTarget(%q) = %+v, want address %q and server name %q", tc.apiBase, target, tc.wantAddr, tc.wantServer)
			}
		})
	}
}

func TestLoadOptionalConfigMatchesKeyModeToLoopback(t *testing.T) {
	for _, tc := range []struct {
		key      string
		loopback bool
		ok       bool
	}{
		{"sk_test_flip", true, true},
		{"rk_test_flip", true, true},
		{"sk_live_flip", false, true},
		{"rk_live_flip", false, true},

		{"sk_test_flip", false, false},
		{"rk_test_flip", false, false},
		{"sk_live_flip", true, false},
		{"rk_live_flip", true, false},
		{"sk_flip", true, false},
		{"pk_test_flip", true, false},
	} {
		cfg, configured, err := LoadOptionalConfig(stripeEnv(tc.key), tc.loopback)
		if !tc.ok {
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) || cfgErr.Name != envSecretKey || configured {
				t.Errorf("%s with loopback=%v = (%v, %v), want a %s ConfigError", tc.key, tc.loopback, configured, err, envSecretKey)
			} else if strings.Contains(err.Error(), tc.key) {
				t.Errorf("%s with loopback=%v: error %q echoes the key", tc.key, tc.loopback, err)
			}
			continue
		}
		if err != nil || !configured || cfg.SecretKey != tc.key {
			t.Errorf("%s with loopback=%v = (%v, %v, %v), want it configured", tc.key, tc.loopback, cfg.SecretKey, configured, err)
		}
	}
}

// A deployment that has not gone live sets no FLIP_STRIPE_* at all and
// starts without billing, loopback or not.
func TestLoadOptionalConfigWithNoSettingsIsUnconfiguredInEitherMode(t *testing.T) {
	for _, loopback := range []bool{false, true} {
		_, configured, err := LoadOptionalConfig(func(string) string { return "" }, loopback)
		if err != nil || configured {
			t.Errorf("no settings with loopback=%v = (%v, %v), want unconfigured without error", loopback, configured, err)
		}
	}
}
