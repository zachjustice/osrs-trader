// Package hermetic holds the pieces of a hermetic loopback `flip web`
// deployment that are not themselves tests: a throwaway TLS certificate, a
// free loopback port, and a real SMTP capture server.
//
// It exists because two callers need the same machinery and only one of them
// has a *testing.T. The e2e suite wraps every constructor here in a
// t.Fatalf/t.Cleanup adapter (harness/web.go, harness/smtp.go) so a test
// reads as assertions rather than error handling; the manual QA launcher
// (e2e/tools/qa) is an ordinary program with a signal handler and no test at
// all. Splitting the machinery from the assertions is what lets the launcher
// stand up exactly the deployment the suite tests -- same certificate shape,
// same SMTP protocol, same FLIP_MAIL_* contract -- rather than a second,
// drifting approximation of it.
//
// Nothing here knows about `flip`'s own packages: this module execs and
// speaks HTTP/SMTP to a compiled binary, never imports it (see e2e/README.md).
package hermetic

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

// FreeLoopbackAddr reserves an ephemeral loopback port and returns its
// "host:port" address, closing the listener immediately. There is a narrow
// race with anything else grabbing the same port before the real server
// binds it, acceptable for a test or a local QA run.
func FreeLoopbackAddr() (string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", fmt.Errorf("reserve a free loopback port: %w", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		return "", fmt.Errorf("close the reserved listener: %w", err)
	}
	return addr, nil
}

// WriteSelfSignedCert writes a throwaway self-signed ECDSA certificate/key
// pair for host into dir, returning both file paths -- FLIP_WEB_TLS_CERT_FILE
// and FLIP_WEB_TLS_KEY_FILE for a `flip web` process.
//
// The certificate is a leaf, not a CA: an HTTPS client here either trusts it
// explicitly or skips verification, and neither needs it to issue anything.
// The SMTP capture server's certificate is the deliberate exception (see
// StartMailServer).
func WriteSelfSignedCert(dir, host string) (certFile, keyFile string, err error) {
	certPEM, keyPEM, err := mintSelfSigned(host, false)
	if err != nil {
		return "", "", err
	}
	stamp := time.Now().UnixNano()
	certFile = filepath.Join(dir, fmt.Sprintf("web-cert-%d.pem", stamp))
	keyFile = filepath.Join(dir, fmt.Sprintf("web-key-%d.pem", stamp))
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		return "", "", fmt.Errorf("write the TLS certificate: %w", err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		return "", "", fmt.Errorf("write the TLS key: %w", err)
	}
	return certFile, keyFile, nil
}

// mintSelfSigned generates a one-hour ECDSA certificate for host, which may
// be either a numeric IP (recorded as a SAN IP address, the only form a
// loopback deployment needs) or a DNS name.
//
// isCA marks the certificate as its own issuer, which one caller genuinely
// needs: crypto/x509 refuses to treat a non-CA certificate as the issuer of
// a chain, so a PEM file that must serve BOTH as a server's certificate and
// as its client's trust anchor has to be a CA. An ordinary HTTPS leaf passes
// false.
func mintSelfSigned(host string, isCA bool) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate the certificate key: %w", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if isCA {
		template.KeyUsage |= x509.KeyUsageCertSign
		template.BasicConstraintsValid = true
		template.IsCA = true
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, fmt.Errorf("create the certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal the certificate key: %w", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}
