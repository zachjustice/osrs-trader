package errorreport

import (
	"crypto/x509"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

// Environment variables. Like FLIP_MAIL_*, reporting is optional at startup:
// none set means this deployment reports nothing, and a partial setting fails
// closed rather than silently dropping every failure.
const (
	envDSN         = "FLIP_ERROR_REPORTING_DSN"
	envEnvironment = "FLIP_ERROR_REPORTING_ENVIRONMENT"
	// envCAFile adds roots to the platform's for a provider behind a private
	// CA. Nothing here can skip certificate verification.
	envCAFile = "FLIP_ERROR_REPORTING_CA_FILE"
)

// Env lists every variable LoadOptionalConfig reads, so a launcher that must
// not inherit a developer's production reporting can clear them all.
var Env = []string{envDSN, envEnvironment, envCAFile}

var (
	publicKey   = regexp.MustCompile(`^[A-Za-z0-9]{8,64}$`)
	projectID   = regexp.MustCompile(`^[0-9]{1,20}$`)
	environment = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
)

// Config is a validated provider destination. LoadOptionalConfig is the only
// constructor.
type Config struct {
	// endpoint is the project's envelope ingestion URL and key its public
	// DSN key; together they are the DSN.
	endpoint string
	key      string
	// Environment separates production from every other deployment within
	// the provider; each also uses its own project.
	Environment string
	rootCAs     *x509.CertPool
}

// String omits the DSN. Its key only permits submitting events, but an
// operator should not find it in a startup log either.
func (c Config) String() string {
	return fmt.Sprintf("errorreport.Config{Environment:%q, DSN:(redacted)}", c.Environment)
}

// GoString redacts the %#v rendering, which does not consult String.
func (c Config) GoString() string { return c.String() }

// ConfigError names a missing or malformed setting without its value.
type ConfigError struct {
	Field  string
	Reason string
}

func (e *ConfigError) Error() string {
	return fmt.Sprintf("flip error reporting: invalid deployment configuration for %s: %s", e.Field, e.Reason)
}

// LoadOptionalConfig reports configured=false only when no
// FLIP_ERROR_REPORTING_* variable is set.
func LoadOptionalConfig(get func(string) string) (cfg Config, configured bool, err error) {
	for _, name := range Env {
		if strings.TrimSpace(get(name)) != "" {
			configured = true
		}
	}
	if !configured {
		return Config{}, false, nil
	}

	cfg.endpoint, cfg.key, err = parseDSN(strings.TrimSpace(get(envDSN)))
	if err != nil {
		return Config{}, false, &ConfigError{envDSN, err.Error()}
	}
	cfg.Environment = strings.TrimSpace(get(envEnvironment))
	if !environment.MatchString(cfg.Environment) {
		return Config{}, false, &ConfigError{envEnvironment, "required, lowercase letters, digits and hyphens, at most 32 characters"}
	}
	if caFile := strings.TrimSpace(get(envCAFile)); caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return Config{}, false, &ConfigError{envCAFile, "cannot read the named certificate bundle"}
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return Config{}, false, &ConfigError{envCAFile, "the named file holds no PEM certificate"}
		}
		cfg.rootCAs = pool
	}
	return cfg, true, nil
}

// parseDSN accepts https://<public key>@<host>[/<path>]/<project id>. A DSN
// carrying a secret key is refused: this server only ever needs to submit.
func parseDSN(raw string) (endpoint, key string, err error) {
	const shape = "required, an https DSN of the form https://<public key>@<host>/<project id>"
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Scheme != "https" || u.Host == "" || u.User == nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", "", fmt.Errorf("%s", shape)
	}
	if _, hasSecret := u.User.Password(); hasSecret {
		return "", "", fmt.Errorf("must not carry a secret key")
	}
	key = u.User.Username()
	path := strings.TrimSuffix(u.Path, "/")
	at := strings.LastIndex(path, "/")
	if at < 0 {
		return "", "", fmt.Errorf("%s", shape)
	}
	prefix, project := path[:at], path[at+1:]
	if !publicKey.MatchString(key) || !projectID.MatchString(project) {
		return "", "", fmt.Errorf("%s", shape)
	}
	return "https://" + u.Host + prefix + "/api/" + project + "/envelope/", key, nil
}
