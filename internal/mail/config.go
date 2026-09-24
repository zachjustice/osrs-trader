package mail

// config.go is this package's deployment/transport boundary, parallel to
// internal/tradelog/web's SecurityConfig (see that package's security.go
// doc comment): SMTP credentials, the canonical link origin, the abuse-limiter
// hash key, and the concurrency bound are deployment facts, not trading
// strategy knobs, so none of them belongs in config.OperatorKeys (root
// CLAUDE.md's fixed operator YAML surface). They are sourced from
// FLIP_MAIL_* environment variables instead, validated once, fail-closed,
// before a caller can construct an SMTPTransport -- there is no
// partially-valid Config and no zero-value default for any field, because
// there is no safe default for an SMTP password or a canonical origin.
import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// Config is every deployment setting SMTPTransport and the send-attempt
// Limiters need. LoadConfig is the only constructor.
type Config struct {
	SMTPHost     string
	SMTPPort     int
	SMTPUsername string
	SMTPPassword string
	// Sender is the validated "From" identity for every outgoing lifecycle
	// message.
	Sender auth.NormalizedEmail
	// Origin is the canonical HTTPS origin LinkBuilder renders every action
	// link against (see link.go's validateOrigin).
	Origin string
	// EmailHashKey is the HMAC-SHA256 key Limiters.EmailKey uses to derive
	// its registry identity from a normalized email lookup key, so limiter
	// state never retains a raw submitted address (see limits.go).
	EmailHashKey []byte
	// MaxConcurrentSends bounds SMTPTransport's simultaneous in-flight
	// sends. Deployments vary in what their mail provider allows
	// concurrently, so unlike internal/auth's fixed Argon2id slot count
	// this is operator-set, not a reviewed constant.
	MaxConcurrentSends int
}

// String and GoString redact SMTPPassword and EmailHashKey, the two secret
// fields, so an accidental %v, %+v, or %#v of a Config -- in a log line, an
// error, a panic value -- cannot leak the SMTP credential or the
// abuse-limiter's HMAC key the way internal/auth's ActionToken redacts
// itself for the same reason.
func (c Config) String() string {
	return fmt.Sprintf(
		"mail.Config{SMTPHost:%q, SMTPPort:%d, SMTPUsername:%q, SMTPPassword:(redacted), Sender:%q, Origin:%q, EmailHashKey:(redacted), MaxConcurrentSends:%d}",
		c.SMTPHost, c.SMTPPort, c.SMTPUsername, c.Sender.Key, c.Origin, c.MaxConcurrentSends)
}

// GoString redacts the %#v rendering, which does not consult String.
func (c Config) GoString() string { return c.String() }

// ConfigError is a fail-closed startup error: which setting is missing or
// malformed, and why. Its Error() never includes the offending value.
type ConfigError struct {
	Field  string
	Reason string
}

func (e *ConfigError) Error() string {
	return fmt.Sprintf("flip mail: invalid deployment configuration for %s: %s", e.Field, e.Reason)
}

// Environment variable names for LoadConfig. Deliberately not CLI flags:
// flags are visible in a process listing, and an SMTP password must never
// appear in command output (see security.go's identical reasoning for
// FLIP_WEB_*).
const (
	envSMTPHost      = "FLIP_MAIL_SMTP_HOST"
	envSMTPPort      = "FLIP_MAIL_SMTP_PORT"
	envSMTPUsername  = "FLIP_MAIL_SMTP_USERNAME"
	envSMTPPassword  = "FLIP_MAIL_SMTP_PASSWORD"
	envSender        = "FLIP_MAIL_SENDER"
	envOrigin        = "FLIP_MAIL_ORIGIN"
	envEmailHashKey  = "FLIP_MAIL_EMAIL_HASH_KEY"
	envMaxConcurrent = "FLIP_MAIL_MAX_CONCURRENT_SENDS"
)

// emailHashKeyLen is EmailHashKey's required decoded length in bytes (64
// hex characters), the same bar internal/tradelog/web holds its own keys
// to.
const emailHashKeyLen = 32

// maxConfigurableConcurrency is a sanity ceiling on MaxConcurrentSends: a
// deployment asking for more simultaneous SMTP connections than this is
// almost certainly a typo, not an intentional setting.
const maxConfigurableConcurrency = 256

// LoadConfig reads and validates every FLIP_MAIL_* environment variable via
// get (os.Getenv in production; tests inject a map lookup). It returns a
// *ConfigError, never a partially-valid Config, on any missing or malformed
// setting.
func LoadConfig(get func(string) string) (Config, error) {
	cfg := Config{}

	cfg.SMTPHost = strings.TrimSpace(get(envSMTPHost))
	if cfg.SMTPHost == "" {
		return Config{}, &ConfigError{envSMTPHost, "required"}
	}

	portRaw := strings.TrimSpace(get(envSMTPPort))
	port, err := strconv.Atoi(portRaw)
	if portRaw == "" || err != nil || port < 1 || port > 65535 {
		return Config{}, &ConfigError{envSMTPPort, "required, an integer 1-65535"}
	}
	cfg.SMTPPort = port

	cfg.SMTPUsername = strings.TrimSpace(get(envSMTPUsername))
	if cfg.SMTPUsername == "" {
		return Config{}, &ConfigError{envSMTPUsername, "required"}
	}

	cfg.SMTPPassword = get(envSMTPPassword)
	if cfg.SMTPPassword == "" {
		return Config{}, &ConfigError{envSMTPPassword, "required"}
	}

	sender, err := auth.NormalizeEmail(get(envSender))
	if err != nil {
		return Config{}, &ConfigError{envSender, "required, a valid sender email address"}
	}
	cfg.Sender = sender

	origin, err := validateOrigin(get(envOrigin))
	if err != nil {
		return Config{}, &ConfigError{envOrigin, "must be an https:// origin with no path, query, fragment or userinfo"}
	}
	cfg.Origin = origin

	keyRaw := strings.TrimSpace(get(envEmailHashKey))
	key, err := hex.DecodeString(keyRaw)
	if keyRaw == "" || err != nil || len(key) != emailHashKeyLen {
		return Config{}, &ConfigError{envEmailHashKey,
			fmt.Sprintf("required, exactly %d bytes hex-encoded (%d hex characters)", emailHashKeyLen, emailHashKeyLen*2)}
	}
	cfg.EmailHashKey = key

	concurrencyRaw := strings.TrimSpace(get(envMaxConcurrent))
	concurrency, err := strconv.Atoi(concurrencyRaw)
	if concurrencyRaw == "" || err != nil || concurrency < 1 || concurrency > maxConfigurableConcurrency {
		return Config{}, &ConfigError{envMaxConcurrent,
			fmt.Sprintf("required, an integer 1-%d", maxConfigurableConcurrency)}
	}
	cfg.MaxConcurrentSends = concurrency

	return cfg, nil
}
