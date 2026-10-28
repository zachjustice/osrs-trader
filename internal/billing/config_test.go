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
