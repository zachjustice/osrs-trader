package artifactstore

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/tlsprobe"
)

// S3 publishes to an S3-compatible bucket with path-style requests, which
// AWS, Cloudflare R2, Backblaze B2 and MinIO all accept.
type S3 struct {
	cfg    Config
	client *http.Client
}

// requestTimeout bounds one PUT; a journal artifact is megabytes.
const requestTimeout = 5 * time.Minute

// TLSProbeTarget is the provider connection as S3 makes it: the endpoint's
// host with Go's default TLS configuration and the system roots. ok is false
// for a plain-http loopback endpoint, which has no TLS to probe. The probe
// only handshakes, so no request is signed and no credential is sent.
func (c Config) TLSProbeTarget() (target tlsprobe.Target, ok bool) {
	if c.endpoint.Scheme != "https" {
		return tlsprobe.Target{}, false
	}
	port := c.endpoint.Port()
	if port == "" {
		port = "443"
	}
	return tlsprobe.Target{
		Name:       "backup-storage",
		Addr:       net.JoinHostPort(c.endpoint.Hostname(), port),
		ServerName: c.endpoint.Hostname(),
		Mode:       tlsprobe.HTTPS,
	}, true
}

// NewS3 returns the host's create-only view of the configured bucket.
func NewS3(cfg Config) *S3 {
	return &S3{cfg: cfg, client: &http.Client{
		Timeout: requestTimeout,
		// A redirect (a region mismatch, say) is reported, not followed: the
		// signature binds the host it was computed for.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Publish sends one conditional PUT. If-None-Match: * makes the provider
// refuse the write when key already exists; Content-MD5 lets a bucket with
// Object Lock accept it and, with the signed SHA-256, rejects a body altered
// in transit.
func (s *S3) Publish(ctx context.Context, key string, body io.ReaderAt, size int64) error {
	if !objectKey.MatchString(key) {
		return fmt.Errorf("artifactstore: invalid object name %q", key)
	}
	sha, md, err := digests(io.NewSectionReader(body, 0, size), size)
	if err != nil {
		return fmt.Errorf("artifactstore: read artifact: %w", err)
	}
	u := *s.cfg.endpoint
	u.Path = "/" + s.cfg.bucket + "/" + key
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), io.NewSectionReader(body, 0, size))
	if err != nil {
		return fmt.Errorf("artifactstore: build request: %w", err)
	}
	req.ContentLength = size
	req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(io.NewSectionReader(body, 0, size)), nil }
	req.Header.Set("If-None-Match", "*")
	req.Header.Set("Content-MD5", md)
	sign(req, sha, s.cfg.cred, s.cfg.region, time.Now())

	resp, err := s.client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		// url.Error quotes the request URL; the cause alone is enough.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return &UnreachableError{cause: err}
	}
	defer resp.Body.Close()
	// The body is read only for its error code: AWS echoes the access key id
	// in some error documents, so none of it is passed on beyond that.
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusPreconditionFailed:
		return ErrExists
	case resp.StatusCode == http.StatusConflict && errorCode(raw) == "ObjectLockedByBucketPolicy":
		// R2 checks a bucket lock rule before If-None-Match, and a lock
		// covers only an object that already exists, so the name is taken.
		return ErrExists
	}
	return &RefusedError{Status: resp.StatusCode, Code: errorCode(raw)}
}

func digests(r io.Reader, size int64) (sha string, md string, err error) {
	hs, hm := sha256.New(), md5.New()
	n, err := io.Copy(io.MultiWriter(hs, hm), r)
	if err != nil {
		return "", "", err
	}
	if n != size {
		return "", "", fmt.Errorf("read %d of %d bytes", n, size)
	}
	return hex.EncodeToString(hs.Sum(nil)), base64.StdEncoding.EncodeToString(hm.Sum(nil)), nil
}

var errorCodeShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.]{0,63}$`)

// errorCode returns the <Code> of an S3 error document when it is a plain
// identifier such as AccessDenied, and "" otherwise.
func errorCode(body []byte) string {
	var doc struct {
		Code string `xml:"Code"`
	}
	if xml.Unmarshal(body, &doc) != nil || !errorCodeShape.MatchString(doc.Code) {
		return ""
	}
	return doc.Code
}

// UnreachableError reports a request that got no response.
type UnreachableError struct{ cause error }

func (e *UnreachableError) Error() string {
	return fmt.Sprintf("could not reach %s: %v", EnvEndpoint, e.cause)
}

func (e *UnreachableError) Unwrap() error { return e.cause }

// RefusedError is a response other than success or a name collision.
type RefusedError struct {
	Status int
	// Code is the provider's error code, when it sent a recognizable one.
	Code string
}

func (e *RefusedError) Error() string {
	answer := fmt.Sprintf("storage answered HTTP %d", e.Status)
	if e.Code != "" {
		answer += " " + e.Code
	}
	switch {
	case e.Status == http.StatusForbidden || e.Status == http.StatusUnauthorized:
		return answer + fmt.Sprintf("; check %s and %s are the host credential and that it may create objects under hourly/ and daily/ in %s",
			EnvAccessKeyID, EnvSecretAccessKey, EnvBucket)
	case e.Status == http.StatusNotFound:
		return answer + fmt.Sprintf("; check %s names an existing bucket at %s", EnvBucket, EnvEndpoint)
	case e.Status >= 300 && e.Status < 400 || e.Code == "AuthorizationHeaderMalformed":
		return answer + fmt.Sprintf("; check %s and %s match the bucket's region", EnvEndpoint, EnvRegion)
	case e.Status == http.StatusBadRequest && e.Code == "InvalidRequest":
		return answer + "; check the bucket accepts conditional writes and Content-MD5"
	case e.retryable():
		return answer + "; the provider is failing or throttling, and the next scheduled run starts fresh"
	}
	return answer
}

func (e *RefusedError) retryable() bool {
	return e.Status >= 500 || e.Status == http.StatusTooManyRequests || e.Status == http.StatusRequestTimeout ||
		e.Code == "RequestTimeout" || e.Code == "SlowDown"
}

// Retryable reports whether trying Publish again could succeed: the request
// got no response, or the provider reported a transient failure. A collision,
// a refused credential and a cancellation are final.
func Retryable(err error) bool {
	var unreachable *UnreachableError
	var refused *RefusedError
	return errors.As(err, &unreachable) || errors.As(err, &refused) && refused.retryable()
}
