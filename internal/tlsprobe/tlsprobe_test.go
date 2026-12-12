package tlsprobe

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const fixtureHost = "provider.test"

var classicalGroups = []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newAuthority(t *testing.T, name string) authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return authority{cert: cert, key: key}
}

func (a authority) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.cert)
	return pool
}

func (a authority) leaf(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: fixtureHost},
		DNSNames:     []string{fixtureHost},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, key.Public(), a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// serveHTTPS starts a provider stand-in offering only groups (nil: Go's
// defaults, which include the hybrid group) and counts requests, so a test
// can show the probe never sent one.
func serveHTTPS(t *testing.T, leaf tls.Certificate, groups []tls.CurveID) (addr string, requests func() int) {
	t.Helper()
	var mu sync.Mutex
	count := 0
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		count++
		mu.Unlock()
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}, CurvePreferences: groups}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String(), func() int {
		mu.Lock()
		defer mu.Unlock()
		return count
	}
}

// smtpFixture is a mail server stand-in that speaks just enough ESMTP for
// STARTTLS and records every command verb it receives.
type smtpFixture struct {
	addr         string
	expectedEHLO string
	mu           sync.Mutex
	commands     []string
}

func (f *smtpFixture) verbs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...)
}

func serveSMTP(t *testing.T, leaf tls.Certificate, groups []tls.CurveID, offerStartTLS bool) *smtpFixture {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	f := &smtpFixture{addr: ln.Addr().String()}
	cfg := &tls.Config{Certificates: []tls.Certificate{leaf}, CurvePreferences: groups}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn, cfg, offerStartTLS)
		}
	}()
	return f
}

func (f *smtpFixture) serve(conn net.Conn, cfg *tls.Config, offerStartTLS bool) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	r, w := bufio.NewReader(conn), bufio.NewWriter(conn)
	say := func(lines ...string) {
		for _, l := range lines {
			_, _ = w.WriteString(l + "\r\n")
		}
		_ = w.Flush()
	}
	say("220 fixture ESMTP")
	secure := false
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		verb, argument, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		verb = strings.ToUpper(verb)
		f.mu.Lock()
		f.commands = append(f.commands, verb)
		f.mu.Unlock()
		switch verb {
		case "EHLO":
			if f.expectedEHLO != "" && argument != f.expectedEHLO {
				say("550 unexpected greeting")
				continue
			}
			if offerStartTLS && !secure {
				say("250-fixture", "250-STARTTLS", "250 HELP")
			} else {
				say("250-fixture", "250-AUTH PLAIN", "250 HELP")
			}
		case "STARTTLS":
			say("220 ready")
			tc := tls.Server(conn, cfg)
			if tc.Handshake() != nil {
				return
			}
			conn, secure = tc, true
			r, w = bufio.NewReader(conn), bufio.NewWriter(conn)
		case "QUIT":
			say("221 bye")
			return
		default:
			say("502 unrecognized")
		}
	}
}

// negotiated reports whether got is want, or for want 0 any of the
// classical-only fixtures' groups: which one Go's server picks is its choice.
func negotiated(got, want tls.CurveID) bool {
	if want != 0 {
		return got == want
	}
	return slices.Contains(classicalGroups, got)
}

func probe(t *testing.T, target Target) (Report, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return Probe(ctx, target)
}

func TestProbeReportsHybridAndClassicalHTTPS(t *testing.T) {
	ca := newAuthority(t, "provider CA")
	hybrid, hybridRequests := serveHTTPS(t, ca.leaf(t), nil)
	classical, classicalRequests := serveHTTPS(t, ca.leaf(t), classicalGroups)

	for _, tc := range []struct {
		name       string
		addr       string
		wantGroup  tls.CurveID
		wantHybrid bool
	}{
		{"hybrid-capable peer", hybrid, tls.X25519MLKEM768, true},
		{"classical-only peer", classical, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := probe(t, Target{Name: "relay", Addr: tc.addr, ServerName: fixtureHost,
				Config: &tls.Config{RootCAs: ca.pool()}})
			// A classical fallback is a reading, not a failure: the service
			// still connects, so only the gate decides whether it is enough.
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if !negotiated(report.Group, tc.wantGroup) || report.Hybrid() != tc.wantHybrid {
				t.Errorf("Group = %v (hybrid %v), want %v (hybrid %v)", report.Group, report.Hybrid(), tc.wantGroup, tc.wantHybrid)
			}
			if report.Version != tls.VersionTLS13 || !report.Trusted {
				t.Errorf("Version = %s, Trusted = %v; want TLS 1.3, trusted", tls.VersionName(report.Version), report.Trusted)
			}
			if report.Mode != HTTPS || report.Name != "relay" || report.Addr != tc.addr {
				t.Errorf("report target = %+v, want the probed target", report.Target)
			}
		})
	}
	if n := hybridRequests() + classicalRequests(); n != 0 {
		t.Errorf("providers saw %d HTTP requests, want none: the probe only handshakes", n)
	}
}

func TestProbeOffersTheClientsOwnGroups(t *testing.T) {
	ca := newAuthority(t, "provider CA")
	hybrid, _ := serveHTTPS(t, ca.leaf(t), nil)
	// A client pinned to classical groups is reported as it would connect.
	report, err := probe(t, Target{Name: "pinned", Addr: hybrid, ServerName: fixtureHost,
		Config: &tls.Config{RootCAs: ca.pool(), CurvePreferences: []tls.CurveID{tls.CurveP256}}})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if report.Group != tls.CurveP256 {
		t.Errorf("Group = %v, want the client's only group P-256", report.Group)
	}
}

func TestProbeReportsTrustFailures(t *testing.T) {
	ca := newAuthority(t, "provider CA")
	other := newAuthority(t, "unrelated CA")
	addr, _ := serveHTTPS(t, ca.leaf(t), nil)

	for _, tc := range []struct {
		name, serverName string
		roots            *x509.CertPool
		want             string
	}{
		{"unknown authority", fixtureHost, other.pool(), "unknown authority"},
		{"wrong name", "other.test", ca.pool(), "not other.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := probe(t, Target{Name: "smtp", Addr: addr, ServerName: tc.serverName,
				Config: &tls.Config{RootCAs: tc.roots}})
			if !errors.Is(err, ErrUntrusted) || errors.Is(err, ErrNegotiation) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Probe error = %v, want ErrUntrusted mentioning %q", err, tc.want)
			}
			// The group is still observed, so one run shows both answers.
			if report.Trusted || report.Group != tls.X25519MLKEM768 {
				t.Errorf("Trusted = %v, Group = %v; want untrusted with the group still reported", report.Trusted, report.Group)
			}
		})
	}
}

func TestProbeReportsNegotiationFailures(t *testing.T) {
	ca := newAuthority(t, "provider CA")
	tls12 := httptest.NewUnstartedServer(http.NotFoundHandler())
	tls12.TLS = &tls.Config{Certificates: []tls.Certificate{ca.leaf(t)}, MaxVersion: tls.VersionTLS12}
	tls12.Config.ErrorLog = log.New(io.Discard, "", 0)
	tls12.StartTLS()
	t.Cleanup(tls12.Close)
	noOverlap, _ := serveHTTPS(t, ca.leaf(t), []tls.CurveID{tls.CurveP521})
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closed.Addr().String()
	_ = closed.Close()

	for _, tc := range []struct {
		name string
		addr string
		cfg  *tls.Config
	}{
		{"peer below the client's minimum version", tls12.Listener.Addr().String(), &tls.Config{RootCAs: ca.pool(), MinVersion: tls.VersionTLS13}},
		{"no shared group", noOverlap, &tls.Config{RootCAs: ca.pool(), CurvePreferences: []tls.CurveID{tls.X25519}}},
		{"nothing listening", closedAddr, &tls.Config{RootCAs: ca.pool()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := probe(t, Target{Name: "stripe", Addr: tc.addr, ServerName: fixtureHost, Config: tc.cfg})
			if !errors.Is(err, ErrNegotiation) || errors.Is(err, ErrUntrusted) {
				t.Fatalf("Probe error = %v, want ErrNegotiation", err)
			}
			if report.Version != 0 || report.Group != 0 {
				t.Errorf("report = %+v, want no handshake fields after a failed handshake", report)
			}
		})
	}
}

func TestProbeSMTPStartTLS(t *testing.T) {
	ca := newAuthority(t, "mail CA")
	hybrid := serveSMTP(t, ca.leaf(t), nil, true)
	classical := serveSMTP(t, ca.leaf(t), classicalGroups, true)

	for _, tc := range []struct {
		name      string
		fixture   *smtpFixture
		wantGroup tls.CurveID
	}{
		{"hybrid-capable relay", hybrid, tls.X25519MLKEM768},
		{"classical-only relay", classical, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report, err := probe(t, Target{Name: "smtp", Addr: tc.fixture.addr, ServerName: fixtureHost, Mode: SMTPStartTLS,
				Config: &tls.Config{RootCAs: ca.pool(), MinVersion: tls.VersionTLS12}})
			if err != nil {
				t.Fatalf("Probe: %v", err)
			}
			if !negotiated(report.Group, tc.wantGroup) || !report.Trusted || report.Mode != SMTPStartTLS {
				t.Errorf("report = %+v, want %v over STARTTLS, trusted", report, tc.wantGroup)
			}
			// No AUTH, MAIL or RCPT: the probe never presents the relay
			// credential or a message.
			if got := strings.Join(tc.fixture.verbs(), " "); got != "EHLO STARTTLS EHLO QUIT" {
				t.Errorf("relay received %q, want only EHLO STARTTLS EHLO QUIT", got)
			}
		})
	}

	t.Run("relay without STARTTLS", func(t *testing.T) {
		plain := serveSMTP(t, ca.leaf(t), nil, false)
		_, err := probe(t, Target{Name: "smtp", Addr: plain.addr, ServerName: fixtureHost, Mode: SMTPStartTLS,
			Config: &tls.Config{RootCAs: ca.pool()}})
		if !errors.Is(err, ErrNegotiation) || !strings.Contains(err.Error(), "STARTTLS") {
			t.Fatalf("Probe error = %v, want ErrNegotiation naming STARTTLS", err)
		}
		if got := strings.Join(plain.verbs(), " "); strings.Contains(got, "AUTH") {
			t.Errorf("relay received %q; the probe must not authenticate in the clear", got)
		}
	})

	t.Run("relay with an untrusted certificate", func(t *testing.T) {
		_, err := probe(t, Target{Name: "smtp", Addr: hybrid.addr, ServerName: fixtureHost, Mode: SMTPStartTLS,
			Config: &tls.Config{RootCAs: newAuthority(t, "other").pool()}})
		if !errors.Is(err, ErrUntrusted) {
			t.Fatalf("Probe error = %v, want ErrUntrusted", err)
		}
	})
}

func TestProbeSMTPStartTLSUsesTheProductionHostnameGreeting(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	ca := newAuthority(t, "mail CA")
	fixture := serveSMTP(t, ca.leaf(t), nil, true)
	fixture.expectedEHLO = hostname

	report, err := probe(t, Target{Name: "smtp", Addr: fixture.addr, ServerName: fixtureHost, Mode: SMTPStartTLS,
		Config: &tls.Config{RootCAs: ca.pool(), MinVersion: tls.VersionTLS12}})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !report.Trusted {
		t.Errorf("report = %+v, want trusted", report)
	}
}

func TestProbeDoesNotChangeTheCallersConfig(t *testing.T) {
	ca := newAuthority(t, "provider CA")
	addr, _ := serveHTTPS(t, ca.leaf(t), nil)
	cfg := &tls.Config{RootCAs: ca.pool()}
	if _, err := probe(t, Target{Name: "relay", Addr: addr, ServerName: fixtureHost, Config: cfg}); err != nil {
		t.Fatal(err)
	}
	if cfg.InsecureSkipVerify || cfg.ServerName != "" {
		t.Errorf("Probe mutated the transport's config: %+v", cfg)
	}
}
