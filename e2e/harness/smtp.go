package harness

// smtp.go extends the harness with a real, hermetic SMTP server for the
// compiled `flip web` process to deliver Account lifecycle mail to.
//
// It is a capture server, not a mock: `flip web` speaks its ordinary
// production protocol to it -- ESMTP, mandatory STARTTLS, authenticated
// with the configured credentials -- over a loopback socket, and every
// message it accepts is the exact bytes the binary sent. That is what lets
// a compiled-server test assert which address a message actually went to
// and what link it carried, neither of which is observable any other way
// from outside the process.
//
// The certificate it presents is generated per test and handed to the
// server process as FLIP_MAIL_SMTP_CA_FILE, so TLS verification stays ON
// for the thing under test: there is no "skip verification" setting in
// `flip web` to exercise, and this file must never need one.

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"mime/quotedprintable"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// MailMessage is one delivered message, as the server received it.
type MailMessage struct {
	// From and To are the SMTP envelope, which is what actually decides
	// where a message goes -- a test asserting "only the proposed address
	// was mailed" must look here, not at a To: header.
	From string
	To   []string
	// Data is the message body including its headers, with the
	// dot-stuffing and CRLF line endings of the wire format removed.
	Data string
}

// Subject returns the message's Subject header, or "" when it has none.
func (m MailMessage) Subject() string {
	for _, line := range strings.Split(m.headers(), "\n") {
		if after, ok := strings.CutPrefix(line, "Subject: "); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

// Body is the message body with any quoted-printable transfer encoding
// undone, which real mail clients do and a test must too: a 43-character
// action token routinely lands across one of QP's 76-column soft line
// breaks, so the raw bytes contain a link no browser would ever see.
func (m MailMessage) Body() string {
	_, body, found := strings.Cut(m.Data, "\n\n")
	if !found {
		return ""
	}
	if !strings.Contains(strings.ToLower(m.headers()), "content-transfer-encoding: quoted-printable") {
		return body
	}
	decoded, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(body)))
	if err != nil {
		return body
	}
	return string(decoded)
}

// Links returns every link in the message BODY, in order -- never one from
// a header, since go-mail stamps its own project URL into User-Agent and
// X-Mailer. A lifecycle message carries exactly one; an advisory must
// carry none.
func (m MailMessage) Links() []string {
	var out []string
	for _, field := range strings.Fields(m.Body()) {
		if strings.HasPrefix(field, "https://") || strings.HasPrefix(field, "http://") {
			out = append(out, strings.TrimRight(field, ".,)"))
		}
	}
	return out
}

func (m MailMessage) headers() string {
	headers, _, _ := strings.Cut(m.Data, "\n\n")
	return headers
}

// MailServer is a running capture server. Its zero value is not usable;
// call StartMailServer.
type MailServer struct {
	// Addr is the loopback "host:port" the server is listening on --
	// FLIP_MAIL_SMTP_HOST/PORT for the process under test.
	Addr string
	// CAFile is the PEM certificate the server presents, written to disk
	// for FLIP_MAIL_SMTP_CA_FILE.
	CAFile string
	// Username and Password are the credentials it requires; a client
	// that authenticates with anything else is refused.
	Username string
	Password string

	t         *testing.T
	listener  net.Listener
	tlsConfig *tls.Config

	mu       sync.Mutex
	messages []MailMessage
	closed   bool
}

// StartMailServer starts a capture server on a free loopback port, writing
// its certificate into dir. It stops automatically when the test ends.
func StartMailServer(t *testing.T, dir string) *MailServer {
	t.Helper()
	certPEM, keyPEM := selfSignedLoopbackCert(t)
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("build the SMTP server keypair: %v", err)
	}
	caFile := filepath.Join(dir, fmt.Sprintf("smtp-ca-%d.pem", time.Now().UnixNano()))
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		t.Fatalf("write the SMTP CA file: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for SMTP: %v", err)
	}

	s := &MailServer{
		Addr:     listener.Addr().String(),
		CAFile:   caFile,
		Username: "flip-e2e-mailer",
		Password: "flip-e2e-smtp-password",
		t:        t,
		listener: listener,
		tlsConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		},
	}
	go s.acceptLoop()
	t.Cleanup(s.Stop)
	return s
}

// Stop closes the listener. It is safe to call more than once.
func (s *MailServer) Stop() {
	s.mu.Lock()
	already := s.closed
	s.closed = true
	s.mu.Unlock()
	if !already {
		_ = s.listener.Close()
	}
}

// Messages returns a snapshot of every message accepted so far, in
// delivery order.
func (s *MailServer) Messages() []MailMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]MailMessage, len(s.messages))
	copy(out, s.messages)
	return out
}

// WaitForMessages blocks until at least n messages have been accepted and
// returns them, failing the test if that does not happen within a few
// seconds. Delivery is a separate TCP conversation the server process
// makes while answering the request, so a test that asserts immediately
// after its HTTP response can otherwise race it.
func (s *MailServer) WaitForMessages(n int) []MailMessage {
	s.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if msgs := s.Messages(); len(msgs) >= n {
			return msgs
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatalf("waited for %d mail messages, got %d", n, len(s.Messages()))
	return nil
}

// AssertNoMoreMessages fails the test if more than want messages have
// arrived, after a short settling delay. It is the "nothing else was
// mailed" assertion -- particularly "the address somebody else already
// holds was not told anything".
func (s *MailServer) AssertNoMoreMessages(want int) {
	s.t.Helper()
	time.Sleep(250 * time.Millisecond)
	if got := s.Messages(); len(got) != want {
		s.t.Fatalf("%d messages delivered, want exactly %d: %+v", len(got), want, got)
	}
}

// MailEnv is the complete FLIP_MAIL_* environment pointing a `flip web`
// process at this server, with origin as the canonical link origin.
// Callers layer it onto StartWeb's env map.
func (s *MailServer) MailEnv(origin string) map[string]string {
	host, port, err := net.SplitHostPort(s.Addr)
	if err != nil {
		s.t.Fatalf("split the SMTP address: %v", err)
	}
	return map[string]string{
		"FLIP_MAIL_SMTP_HOST":            host,
		"FLIP_MAIL_SMTP_PORT":            port,
		"FLIP_MAIL_SMTP_USERNAME":        s.Username,
		"FLIP_MAIL_SMTP_PASSWORD":        s.Password,
		"FLIP_MAIL_SMTP_CA_FILE":         s.CAFile,
		"FLIP_MAIL_SENDER":               "no-reply@flip.example.com",
		"FLIP_MAIL_ORIGIN":               origin,
		"FLIP_MAIL_EMAIL_HASH_KEY":       hex.EncodeToString(repeatByte(0x44, 32)),
		"FLIP_MAIL_MAX_CONCURRENT_SENDS": "2",
	}
}

func (s *MailServer) acceptLoop() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return // the listener was closed
		}
		go s.serve(conn)
	}
}

// serve speaks enough ESMTP for one client conversation: greeting, EHLO,
// mandatory STARTTLS, AUTH PLAIN against the configured credentials, and
// one or more messages. Anything it does not recognize is refused rather
// than assumed, so a client that silently changed protocol would fail this
// test instead of passing it quietly.
func (s *MailServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))

	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	reply := func(lines ...string) bool {
		for _, line := range lines {
			if _, err := writer.WriteString(line + "\r\n"); err != nil {
				return false
			}
		}
		return writer.Flush() == nil
	}

	if !reply("220 flip-e2e ESMTP ready") {
		return
	}

	var (
		secure        bool
		authenticated bool
		from          string
		to            []string
	)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb, rest, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO":
			extensions := []string{"250-flip-e2e", "250-8BITMIME"}
			if !secure {
				extensions = append(extensions, "250-STARTTLS")
			} else {
				extensions = append(extensions, "250-AUTH PLAIN")
			}
			extensions = append(extensions, "250 HELP")
			if !reply(extensions...) {
				return
			}
		case "HELO":
			if !reply("250 flip-e2e") {
				return
			}
		case "STARTTLS":
			if secure {
				if !reply("503 5.5.1 TLS already active") {
					return
				}
				continue
			}
			if !reply("220 2.0.0 Ready to start TLS") {
				return
			}
			tlsConn := tls.Server(conn, s.tlsConfig)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
			reader = bufio.NewReader(conn)
			writer = bufio.NewWriter(conn)
			secure = true
		case "AUTH":
			// Only the encrypted, credential-checked path succeeds: a
			// client that skipped STARTTLS or sent the wrong password must
			// not be able to deliver anything here.
			if !secure {
				if !reply("538 5.7.11 Encryption required") {
					return
				}
				continue
			}
			mechanism, initial, _ := strings.Cut(rest, " ")
			if !strings.EqualFold(mechanism, "PLAIN") {
				if !reply("504 5.5.4 Unsupported authentication mechanism") {
					return
				}
				continue
			}
			if initial == "" {
				if !reply("334 ") {
					return
				}
				credLine, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				initial = strings.TrimRight(credLine, "\r\n")
			}
			if !s.credentialsMatch(initial) {
				if !reply("535 5.7.8 Authentication credentials invalid") {
					return
				}
				continue
			}
			authenticated = true
			if !reply("235 2.7.0 Authentication succeeded") {
				return
			}
		case "MAIL":
			if !authenticated {
				if !reply("530 5.7.0 Authentication required") {
					return
				}
				continue
			}
			from = addressIn(rest)
			to = nil
			if !reply("250 2.1.0 Ok") {
				return
			}
		case "RCPT":
			if !authenticated {
				if !reply("530 5.7.0 Authentication required") {
					return
				}
				continue
			}
			to = append(to, addressIn(rest))
			if !reply("250 2.1.5 Ok") {
				return
			}
		case "DATA":
			if !authenticated || from == "" || len(to) == 0 {
				if !reply("503 5.5.1 Bad sequence of commands") {
					return
				}
				continue
			}
			if !reply("354 End data with <CR><LF>.<CR><LF>") {
				return
			}
			data, err := readDotTerminated(reader)
			if err != nil {
				return
			}
			s.record(MailMessage{From: from, To: to, Data: data})
			from, to = "", nil
			if !reply("250 2.0.0 Ok: queued") {
				return
			}
		case "RSET":
			from, to = "", nil
			if !reply("250 2.0.0 Ok") {
				return
			}
		case "NOOP":
			if !reply("250 2.0.0 Ok") {
				return
			}
		case "QUIT":
			reply("221 2.0.0 Bye")
			return
		default:
			if !reply("502 5.5.2 Command not implemented") {
				return
			}
		}
	}
}

func (s *MailServer) credentialsMatch(initialResponse string) bool {
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(initialResponse))
	if err != nil {
		return false
	}
	// SASL PLAIN: authzid NUL authcid NUL password
	parts := strings.Split(string(decoded), "\x00")
	if len(parts) != 3 {
		return false
	}
	return parts[1] == s.Username && parts[2] == s.Password
}

func (s *MailServer) record(msg MailMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, msg)
}

// readDotTerminated reads an SMTP DATA payload up to the "." line,
// undoing dot-stuffing and normalizing CRLF to LF.
func readDotTerminated(reader *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "." {
			return b.String(), nil
		}
		b.WriteString(strings.TrimPrefix(line, "."))
		b.WriteString("\n")
	}
}

// addressIn pulls the address out of "FROM:<a@b>" / "TO:<a@b> PARAM=...".
func addressIn(rest string) string {
	open := strings.Index(rest, "<")
	close := strings.Index(rest, ">")
	if open < 0 || close < open {
		_, after, _ := strings.Cut(rest, ":")
		return strings.TrimSpace(after)
	}
	return rest[open+1 : close]
}

// selfSignedLoopbackCert mints a certificate for 127.0.0.1 that is its own
// issuer, so the same PEM file works both as the server's certificate and
// as the client's trust anchor. It is marked as a CA for exactly that
// reason -- crypto/x509 refuses to treat a non-CA certificate as the
// issuer of a chain.
func selfSignedLoopbackCert(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the SMTP key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "flip e2e SMTP"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create the SMTP certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal the SMTP key: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}
