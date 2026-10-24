package billing

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Config is the server-owned Stripe deployment: the API key, the webhook
// signing secret and the two Price IDs. Nothing a client sends can name a
// Price or a key.
type Config struct {
	SecretKey     string
	WebhookSecret string
	ProductID     string
	Prices        Prices
}

// Prices are the Product's two recurring Prices.
type Prices struct {
	Monthly string
	Annual  string
}

// ID is the Price for interval.
func (p Prices) ID(i Interval) string {
	if i == Annual {
		return p.Annual
	}
	return p.Monthly
}

// Interval names which of the two Prices id is, false for any other Price.
func (p Prices) Interval(id string) (Interval, bool) {
	switch id {
	case p.Monthly:
		return Monthly, true
	case p.Annual:
		return Annual, true
	}
	return "", false
}

func (c Config) String() string {
	return fmt.Sprintf("billing.Config{Product: %s, Prices: %s/%s, SecretKey: [redacted], WebhookSecret: [redacted]}",
		c.ProductID, c.Prices.Monthly, c.Prices.Annual)
}
func (c Config) GoString() string { return c.String() }

// ConfigError names the setting that is missing or malformed, never its
// value.
type ConfigError struct {
	Name   string
	Reason string
}

func (e *ConfigError) Error() string { return fmt.Sprintf("billing: %s: %s", e.Name, e.Reason) }

const (
	envSecretKey     = "FLIP_STRIPE_SECRET_KEY"
	envWebhookSecret = "FLIP_STRIPE_WEBHOOK_SECRET"
	envProductID     = "FLIP_STRIPE_PRODUCT_ID"
	envPriceMonthly  = "FLIP_STRIPE_PRICE_MONTHLY"
	envPriceAnnual   = "FLIP_STRIPE_PRICE_ANNUAL"
)

var requiredEnv = []string{envSecretKey, envWebhookSecret, envProductID, envPriceMonthly, envPriceAnnual}

// LoadOptionalConfig reads FLIP_STRIPE_*. None set is a deployment without
// billing, whose billing routes answer 503; some set is a misconfiguration
// and fails like a malformed value, before the server opens anything.
//
// The key's mode must match origin, the deployment's validated canonical
// origin: a loopback host takes only test-mode keys and any other host only
// live-mode keys. A public deployment on a test key would grant capacity for
// Stripe's test cards, and a developer's machine on a live key would charge
// real ones.
func LoadOptionalConfig(get func(string) string, origin string) (Config, bool, error) {
	set := false
	for _, name := range requiredEnv {
		if strings.TrimSpace(get(name)) != "" {
			set = true
		}
	}
	if !set {
		return Config{}, false, nil
	}
	read := func(name, prefix string) (string, error) {
		value := strings.TrimSpace(get(name))
		if value == "" {
			return "", &ConfigError{name, "required when any FLIP_STRIPE_* setting is set"}
		}
		if !strings.HasPrefix(value, prefix) || strings.ContainsAny(value, " \t\r\n") {
			return "", &ConfigError{name, fmt.Sprintf("must start with %q", prefix)}
		}
		return value, nil
	}
	var cfg Config
	var err error
	if cfg.SecretKey, err = read(envSecretKey, ""); err != nil {
		return Config{}, false, err
	}
	var live bool
	switch key := cfg.SecretKey; {
	case strings.HasPrefix(key, "sk_test_"), strings.HasPrefix(key, "rk_test_"):
	case strings.HasPrefix(key, "sk_live_"), strings.HasPrefix(key, "rk_live_"):
		live = true
	default:
		return Config{}, false, &ConfigError{envSecretKey, `must be a secret ("sk_test_", "sk_live_") or restricted ("rk_test_", "rk_live_") key`}
	}
	loopback := isLoopbackOrigin(origin)
	if live && loopback {
		return Config{}, false, &ConfigError{envSecretKey, "must be a test-mode key for a loopback FLIP_WEB_ORIGIN"}
	}
	if !live && !loopback {
		return Config{}, false, &ConfigError{envSecretKey, "must be a live-mode key for a non-loopback FLIP_WEB_ORIGIN"}
	}
	if cfg.WebhookSecret, err = read(envWebhookSecret, "whsec_"); err != nil {
		return Config{}, false, err
	}
	if cfg.ProductID, err = read(envProductID, "prod_"); err != nil {
		return Config{}, false, err
	}
	if cfg.Prices.Monthly, err = read(envPriceMonthly, "price_"); err != nil {
		return Config{}, false, err
	}
	if cfg.Prices.Annual, err = read(envPriceAnnual, "price_"); err != nil {
		return Config{}, false, err
	}
	if cfg.Prices.Monthly == cfg.Prices.Annual {
		return Config{}, false, &ConfigError{envPriceAnnual, "must differ from " + envPriceMonthly}
	}
	return cfg, true, nil
}

func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
