package harness

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// The driving clients may skip verification for throwaway certificates, but
// readiness must establish that this child owns the listener. Parallel tests
// can select the same address (including deployments with different origins).
// The certificate identifies the deployment even when a test deliberately
// configures a canonical origin other than the address it connects to.
type webReadiness struct {
	client           *http.Client
	baseURL          string
	configuredOrigin string
	certificate      [sha256.Size]byte
}

func newWebReadiness(baseURL, configuredOrigin, certFile string) (*webReadiness, error) {
	raw, err := os.ReadFile(certFile)
	if err != nil {
		return nil, fmt.Errorf("read readiness certificate: %w", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("invalid readiness certificate")
	}
	return &webReadiness{
		baseURL:          baseURL,
		configuredOrigin: configuredOrigin,
		certificate:      sha256.Sum256(block.Bytes),
		client: &http.Client{
			// The GET has no credentials. Check the exact leaf certificate on
			// the response, even when it is issued for a proxy hostname.
			Transport: &http.Transport{
				TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
				DisableKeepAlives: true,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Timeout:       2 * time.Second,
		},
	}, nil
}

func (p *webReadiness) String() string {
	// The configured and effective origins are test deployment origins, and
	// the fingerprint identifies the public leaf without dumping its PEM.
	return fmt.Sprintf("configured_origin=%s effective_origin=%s expected_certificate_sha256=%x",
		originForDiagnostics(p.configuredOrigin), p.baseURL, p.certificate)
}

func originForDiagnostics(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "<invalid>"
	}
	return u.Scheme + "://" + u.Host
}

func (p *webReadiness) check() error {
	resp, err := p.client.Get(p.baseURL + "/api/tax-config")
	if err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	defer resp.Body.Close()
	if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
		return fmt.Errorf("%s: readiness responder has no TLS certificate", p)
	}
	actual := sha256.Sum256(resp.TLS.PeerCertificates[0].Raw)
	if actual != p.certificate {
		return fmt.Errorf("%s: foreign responder_certificate_sha256=%x HTTP status=%d", p, actual, resp.StatusCode)
	}
	wantStatus := http.StatusOK
	if !strings.EqualFold(p.configuredOrigin, p.baseURL) {
		wantStatus = http.StatusBadRequest
	}
	if resp.StatusCode != wantStatus {
		return fmt.Errorf("%s: responder_certificate_sha256=%x HTTP status=%d, want %d", p, actual, resp.StatusCode, wantStatus)
	}
	return nil
}
