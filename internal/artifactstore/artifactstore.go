// Package artifactstore is the off-host artifact store: versioned,
// S3-compatible object storage that holds journal backups so that losing the
// host does not lose the data.
//
// Invariants:
//   - The host's half is publish only. Publisher has one method, and S3, its
//     only implementation, sends one kind of request: a conditional PUT that
//     creates a new object or fails. There is no read, list, overwrite or
//     delete to call, matching the write-only credential the host holds, so
//     neither a compromised host nor a convenient mistake can read or destroy
//     backup history. Restore downloads with the provider's own tooling and a
//     separate read credential kept off the host (docs/journal-backup.md).
//   - A name collision fails with ErrExists rather than replacing an object.
//     A provider that ignores If-None-Match overwrites instead; bucket
//     versioning is what keeps the earlier object then.
//   - Settings come from the deployment environment only (FLIP_BACKUP_S3_*),
//     never Config.OperatorKeys or YAML. A partial or malformed setting fails
//     closed naming the variable, never its value, and no error, String or
//     GoString carries the credentials or a provider's response body.
//   - Plain http is accepted only for localhost or a loopback address. This is
//     narrower than web.IsLoopbackOrigin: flip dials this host itself, and
//     whether a *.localhost name resolves to this machine depends on the
//     system resolver.
package artifactstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"strings"
)

// Environment variables.
const (
	EnvEndpoint        = "FLIP_BACKUP_S3_ENDPOINT"
	EnvRegion          = "FLIP_BACKUP_S3_REGION"
	EnvBucket          = "FLIP_BACKUP_S3_BUCKET"
	EnvAccessKeyID     = "FLIP_BACKUP_S3_ACCESS_KEY_ID"
	EnvSecretAccessKey = "FLIP_BACKUP_S3_SECRET_ACCESS_KEY"
)

// Env lists every variable LoadConfig reads.
var Env = []string{EnvEndpoint, EnvRegion, EnvBucket, EnvAccessKeyID, EnvSecretAccessKey}

// Publisher creates new objects and can do nothing else.
type Publisher interface {
	// Publish creates the object key holding size bytes of body. It returns
	// ErrExists if the store already holds key, and never replaces it.
	Publish(ctx context.Context, key string, body io.ReaderAt, size int64) error
}

// ErrExists reports that the store already holds an object under the key.
var ErrExists = errors.New("an object with that name already exists; nothing was replaced")

var (
	bucketName  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionName  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	accessKeyID = regexp.MustCompile(`^[A-Za-z0-9]{8,128}$`)
	// secretKey admits the printable ASCII providers issue, so a value pasted
	// with a newline or quote fails here rather than as a signature mismatch.
	secretKey = regexp.MustCompile(`^[!-~]{16,256}$`)
	objectKey = regexp.MustCompile(`^[a-z]+/[A-Za-z0-9._-]{1,200}$`)
)

// Config is a validated destination. LoadConfig is the only constructor.
type Config struct {
	endpoint *url.URL
	region   string
	bucket   string
	cred     credentials
}

// String omits the credentials.
func (c Config) String() string {
	return fmt.Sprintf("artifactstore.Config{Bucket:%q, Region:%q, Credentials:(redacted)}", c.bucket, c.region)
}

// GoString redacts the %#v rendering, which does not consult String.
func (c Config) GoString() string { return c.String() }

// ConfigError names a missing or malformed setting without its value.
type ConfigError struct {
	Field  string
	Reason string
}

func (e *ConfigError) Error() string {
	return fmt.Sprintf("off-host backup storage: invalid deployment configuration for %s: %s", e.Field, e.Reason)
}

// LoadConfig reads every FLIP_BACKUP_S3_* variable; all are required.
func LoadConfig(get func(string) string) (Config, error) {
	var cfg Config
	var err error
	if cfg.endpoint, err = parseEndpoint(strings.TrimSpace(get(EnvEndpoint))); err != nil {
		return Config{}, &ConfigError{EnvEndpoint, err.Error()}
	}
	if cfg.region = strings.TrimSpace(get(EnvRegion)); !regionName.MatchString(cfg.region) {
		return Config{}, &ConfigError{EnvRegion, "required, the provider's region name such as us-east-1 or auto"}
	}
	if cfg.bucket = strings.TrimSpace(get(EnvBucket)); !bucketName.MatchString(cfg.bucket) {
		return Config{}, &ConfigError{EnvBucket, "required, a bucket name of 3 to 63 lowercase letters, digits, dots and hyphens"}
	}
	if cfg.cred.accessKeyID = get(EnvAccessKeyID); !accessKeyID.MatchString(cfg.cred.accessKeyID) {
		return Config{}, &ConfigError{EnvAccessKeyID, "required, the host credential's access key id: 8 to 128 letters and digits"}
	}
	if cfg.cred.secretAccessKey = get(EnvSecretAccessKey); !secretKey.MatchString(cfg.cred.secretAccessKey) {
		return Config{}, &ConfigError{EnvSecretAccessKey, "required, the host credential's secret: 16 to 256 printable characters without spaces"}
	}
	return cfg, nil
}

// parseEndpoint accepts the provider's https origin. Plain http is accepted
// only on loopback, where the e2e suite's fake listens: a backup must never
// cross a network unencrypted in transit, even though its body is encrypted.
func parseEndpoint(raw string) (*url.URL, error) {
	const shape = "required, the provider's https origin such as https://s3.us-east-1.amazonaws.com, with no path, query or credentials"
	u, err := url.Parse(raw)
	if raw == "" || err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" ||
		strings.Trim(u.Path, "/") != "" {
		return nil, errors.New(shape)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return nil, errors.New("must use https; plain http is accepted only on loopback")
		}
	default:
		return nil, errors.New(shape)
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// isLoopback reports whether host is localhost or a loopback address.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
