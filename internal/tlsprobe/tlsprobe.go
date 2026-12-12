// Package tlsprobe reports which TLS key exchange the service negotiates with
// one of its providers (#617): the readiness reading behind
// `flip tls-readiness` and docs/deployment.md's provider inventory.
//
// A probe completes one handshake with the provider using the client's own
// tls.Config, so it offers exactly the groups, versions and roots the
// production transport would, and then closes. It sends no HTTP request; over
// SMTP it sends only EHLO, STARTTLS, EHLO and QUIT. No Account credential or
// provider secret is ever presented, so a probe is safe to run on the host at
// any time.
//
// A classical group is a reading, not a failure: the provider still connects.
// Failures are the two things that stop a real connection, distinguished by
// ErrNegotiation (no handshake) and ErrUntrusted (a handshake whose chain the
// client would reject). The handshake skips verification and the chain is
// verified afterwards, against the client's roots, so an untrusted provider
// still reports the group it chose.
package tlsprobe

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"os"
	"time"
)

// ErrNegotiation marks a probe that never completed a handshake: nothing
// answered, the peer refused the client's versions or groups, or an SMTP
// relay offered no STARTTLS.
var ErrNegotiation = errors.New("TLS negotiation failed")

// ErrUntrusted marks a completed handshake whose chain the client's roots do
// not trust for the server name; the real transport would refuse it.
var ErrUntrusted = errors.New("certificate not trusted")

// Mode is how the client reaches TLS on the connection.
type Mode int

const (
	// HTTPS starts TLS immediately, as every HTTPS client does.
	HTTPS Mode = iota
	// SMTPStartTLS greets in plaintext and upgrades with STARTTLS before
	// anything else is sent, as the mail transport's mandatory policy does.
	SMTPStartTLS
)

func (m Mode) String() string {
	if m == SMTPStartTLS {
		return "SMTP STARTTLS"
	}
	return "HTTPS"
}

// Target is one provider connection as its client makes it.
type Target struct {
	// Name labels the connection in reports, such as "stripe" or "smtp".
	Name string
	// Addr is the host:port to dial.
	Addr string
	// ServerName is the SNI sent and the name the chain must cover.
	ServerName string
	Mode       Mode
	// Config is the production client's TLS configuration. It is cloned,
	// never modified; nil is Go's defaults with the system roots.
	Config *tls.Config
}

// Report is what the provider negotiated. Handshake fields are zero when no
// handshake completed.
type Report struct {
	Target
	Version uint16
	Group   tls.CurveID
	// Subject and Issuer name the leaf certificate.
	Subject, Issuer string
	// Trusted reports that the chain verified for ServerName.
	Trusted bool
}

// Hybrid reports whether key exchange used a post-quantum hybrid group.
func (r Report) Hybrid() bool {
	switch r.Group {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
		return true
	}
	return false
}

// Probe makes one handshake with the target and reports it. The error wraps
// ErrNegotiation or ErrUntrusted.
func Probe(ctx context.Context, target Target) (Report, error) {
	report := Report{Target: target}
	cfg := &tls.Config{}
	if target.Config != nil {
		cfg = target.Config.Clone()
	}
	roots := cfg.RootCAs
	cfg.ServerName = target.ServerName
	// Verified below against the client's roots, so an untrusted chain is
	// still reported with the group the provider chose. Nothing is sent
	// over the connection either way.
	cfg.InsecureSkipVerify = true
	cfg.VerifyPeerCertificate, cfg.VerifyConnection = nil, nil

	state, err := handshake(ctx, target, cfg)
	if err != nil {
		return report, fmt.Errorf("%w: %s %s: %w", ErrNegotiation, target.Mode, target.Addr, err)
	}
	report.Version = state.Version
	report.Group = state.CurveID
	leaf := state.PeerCertificates[0]
	report.Subject = leaf.Subject.String()
	report.Issuer = leaf.Issuer.String()

	intermediates := x509.NewCertPool()
	for _, cert := range state.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: target.ServerName, Roots: roots, Intermediates: intermediates}); err != nil {
		return report, fmt.Errorf("%w for %s: %w", ErrUntrusted, target.ServerName, err)
	}
	report.Trusted = true
	return report, nil
}

func handshake(ctx context.Context, target Target, cfg *tls.Config) (tls.ConnectionState, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", target.Addr)
	if err != nil {
		return tls.ConnectionState{}, err
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })
	defer stop()

	if target.Mode != SMTPStartTLS {
		tc := tls.Client(conn, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			return tls.ConnectionState{}, err
		}
		return tc.ConnectionState(), nil
	}

	client, err := smtp.NewClient(conn, target.ServerName)
	if err != nil {
		return tls.ConnectionState{}, err
	}
	hostname, err := os.Hostname()
	if err != nil {
		return tls.ConnectionState{}, fmt.Errorf("read local hostname for SMTP greeting: %w", err)
	}
	if err := client.Hello(hostname); err != nil {
		return tls.ConnectionState{}, err
	}
	if ok, _ := client.Extension("STARTTLS"); !ok {
		return tls.ConnectionState{}, errors.New("the relay does not offer STARTTLS, which the mail transport requires")
	}
	if err := client.StartTLS(cfg); err != nil {
		return tls.ConnectionState{}, err
	}
	state, _ := client.TLSConnectionState()
	_ = client.Quit()
	return state, nil
}
