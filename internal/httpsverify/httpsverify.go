// Package httpsverify checks what a public HTTPS endpoint actually serves
// against the deployment's requirements (#610): a certificate chain trusted
// for the named host, an ECDSA P-384 leaf, and TLS 1.3 key exchange over the
// hybrid X25519MLKEM768 group.
//
// It makes one handshake and sends no request, so it needs no Account
// credentials and leaves nothing in the server's access log. The handshake
// completes even when the chain is untrusted, so the Report still names the
// leaf and the group; the chain is then verified explicitly and every failed
// requirement is returned together.
package httpsverify

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// RequiredGroup is the key-exchange group a verified endpoint negotiates.
const RequiredGroup = tls.X25519MLKEM768

// RequiredLeaf is the leaf key algorithm a verified endpoint presents, as
// Report.LeafAlgorithm names it.
const RequiredLeaf = "ECDSA P-384"

// Options names the endpoint to verify.
type Options struct {
	// Host is the name the certificate must cover and the SNI sent. It is
	// always explicit: a verifier that defaulted it could pass against the
	// wrong deployment.
	Host string
	// Addr is the host:port to dial; empty means Host:443. Setting it checks
	// one server behind a name, or a local endpoint, without DNS changes.
	Addr string
	// Roots are the trusted authorities; nil means the system's.
	Roots *x509.CertPool
}

// Report is what the endpoint served. Fields are zero when the handshake did
// not get far enough to observe them.
type Report struct {
	Host, Addr string
	Version    uint16
	Group      tls.CurveID
	// LeafAlgorithm is the leaf's key, such as "ECDSA P-384" or "RSA 2048".
	LeafAlgorithm   string
	Subject, Issuer string
	NotAfter        time.Time
	// Trusted reports that the chain verified for Host.
	Trusted bool
}

// Verify connects to the endpoint and checks it. The error is non-nil when
// the handshake fails or any requirement is unmet, and lists each failure.
func Verify(ctx context.Context, opts Options) (Report, error) {
	if opts.Host == "" || strings.ContainsAny(opts.Host, ":/") {
		return Report{}, fmt.Errorf("host %q must be a bare hostname, without scheme, port or path", opts.Host)
	}
	report := Report{Host: opts.Host, Addr: opts.Addr}
	if report.Addr == "" {
		report.Addr = net.JoinHostPort(opts.Host, "443")
	}

	dialer := &tls.Dialer{Config: &tls.Config{
		ServerName: opts.Host,
		MinVersion: tls.VersionTLS13,
		// Offering a classical share beside the hybrid one, as browsers do,
		// lets a classical-only peer complete the handshake, so the failure
		// names the group it chose instead of a bare handshake alert.
		CurvePreferences: []tls.CurveID{RequiredGroup, tls.X25519},
		// Verified below, after the handshake, so an untrusted chain is
		// still reported alongside the other requirements. No application
		// data is ever sent on this connection.
		InsecureSkipVerify: true,
	}}
	conn, err := dialer.DialContext(ctx, "tcp", report.Addr)
	if err != nil {
		return report, fmt.Errorf("TLS 1.3 handshake with %s: %w", report.Addr, err)
	}
	state := conn.(*tls.Conn).ConnectionState()
	_ = conn.Close()

	report.Version = state.Version
	report.Group = state.CurveID
	leaf := state.PeerCertificates[0]
	report.LeafAlgorithm = leafAlgorithm(leaf)
	report.Subject = leaf.Subject.String()
	report.Issuer = leaf.Issuer.String()
	report.NotAfter = leaf.NotAfter

	var problems []error
	intermediates := x509.NewCertPool()
	for _, cert := range state.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: opts.Host, Roots: opts.Roots, Intermediates: intermediates}); err != nil {
		problems = append(problems, fmt.Errorf("certificate is not trusted for %s: %w", opts.Host, err))
	} else {
		report.Trusted = true
	}
	if report.LeafAlgorithm != RequiredLeaf {
		problems = append(problems, fmt.Errorf("leaf key is %s, want %s", report.LeafAlgorithm, RequiredLeaf))
	}
	if report.Group != RequiredGroup {
		problems = append(problems, fmt.Errorf("negotiated %s, want %s", report.Group, RequiredGroup))
	}
	return report, errors.Join(problems...)
}

func leafAlgorithm(cert *x509.Certificate) string {
	switch key := cert.PublicKey.(type) {
	case *ecdsa.PublicKey:
		if key.Curve == elliptic.P384() {
			return "ECDSA P-384"
		}
		return "ECDSA " + key.Curve.Params().Name
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", key.N.BitLen())
	case ed25519.PublicKey:
		return "Ed25519"
	}
	return cert.PublicKeyAlgorithm.String()
}
