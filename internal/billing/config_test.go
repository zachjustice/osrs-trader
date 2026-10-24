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

func TestLoadOptionalConfigMatchesKeyModeToOrigin(t *testing.T) {
	for _, tc := range []struct {
		key, origin string
		ok          bool
	}{
		{"sk_test_flip", "https://localhost:8443", true},
		{"rk_test_flip", "https://LOCALHOST", true},
		{"sk_test_flip", "https://127.0.0.1:54321", true},
		{"sk_test_flip", "https://127.8.9.10", true},
		{"sk_test_flip", "https://[::1]:8443", true},
		{"sk_live_flip", "https://flip.example.com", true},
		{"rk_live_flip", "https://flip.example.com:8443", true},

		{"sk_test_flip", "https://flip.example.com", false},
		{"rk_test_flip", "https://192.168.1.20:8443", false},
		{"sk_test_flip", "https://localhost.example.com", false},
		{"sk_live_flip", "https://localhost:8443", false},
		{"rk_live_flip", "https://127.0.0.1:8443", false},
		{"sk_flip", "https://localhost:8443", false},
		{"pk_test_flip", "https://localhost:8443", false},
	} {
		cfg, configured, err := LoadOptionalConfig(stripeEnv(tc.key), tc.origin)
		if !tc.ok {
			var cfgErr *ConfigError
			if !errors.As(err, &cfgErr) || cfgErr.Name != envSecretKey || configured {
				t.Errorf("%s at %s = (%v, %v), want a %s ConfigError", tc.key, tc.origin, configured, err, envSecretKey)
			} else if strings.Contains(err.Error(), tc.key) {
				t.Errorf("%s at %s: error %q echoes the key", tc.key, tc.origin, err)
			}
			continue
		}
		if err != nil || !configured || cfg.SecretKey != tc.key {
			t.Errorf("%s at %s = (%v, %v, %v), want it configured", tc.key, tc.origin, cfg.SecretKey, configured, err)
		}
	}
}

// A deployment that has not gone live sets no FLIP_STRIPE_* at all and
// starts without billing, at any origin.
func TestLoadOptionalConfigWithNoSettingsIsUnconfiguredAtAnyOrigin(t *testing.T) {
	for _, origin := range []string{"https://flip.example.com", "https://localhost:8443"} {
		_, configured, err := LoadOptionalConfig(func(string) string { return "" }, origin)
		if err != nil || configured {
			t.Errorf("no settings at %s = (%v, %v), want unconfigured without error", origin, configured, err)
		}
	}
}
