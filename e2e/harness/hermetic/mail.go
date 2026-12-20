package hermetic

// mail.go is a real, hermetic SMTP server for a compiled `flip web` process
// to deliver Account lifecycle mail to.
//
// It is a capture server, not a mock: `flip web` speaks its ordinary
// production protocol to it -- ESMTP, mandatory STARTTLS, authenticated with
// the configured credentials -- over a loopback socket, and every message it
// accepts is the exact bytes the binary sent. That is what lets a caller
// outside the process assert which address a message actually went to and
// what link it carried, neither of which is observable any other way. It is
// also what lets manual QA see a verification link without a mail relay, and
// see it in the form a recipient would.
//
// The certificate it presents is generated per run and handed to the server
// process as FLIP_MAIL_SMTP_CA_FILE, so TLS verification stays ON for the
// thing under test: there is no "skip verification" setting in `flip web` to
// exercise, and this file must never need one.

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"mime/quotedprintable"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Message is one delivered message, as the server received it.
type Message struct {
	// From and To are the SMTP envelope, which is what actually decides
	// where a message goes -- a caller asserting "only the proposed address
	// was mailed" must look here, not at a To: header.
	From string
	To   []string
	// Data is the message body including its headers, with the
	// dot-stuffing and CRLF line endings of the wire format removed.
	Data string
	// Received is when the relay finished accepting the message.
	Received time.Time
}

// Subject returns the message's Subject header, or "" when it has none.
func (m Message) Subject() string {
	for _, line := range strings.Split(m.headers(), "\n") {
		if after, ok := strings.CutPrefix(line, "Subject: "); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

// Body is the message body with any quoted-printable transfer encoding
// undone, which real mail clients do and a caller must too: a 43-character
// action token routinely lands across one of QP's 76-column soft line
// breaks, so the raw bytes contain a link no browser would ever see.
func (m Message) Body() string {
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
func (m Message) Links() []string {
	var out []string
	for _, field := range strings.Fields(m.Body()) {
		if strings.HasPrefix(field, "https://") || strings.HasPrefix(field, "http://") {
			out = append(out, strings.TrimRight(field, ".,)"))
		}
	}
	return out
}

func (m Message) headers() string {
	headers, _, _ := strings.Cut(m.Data, "\n\n")
	return headers
}

// MailServer is a running capture server. Its zero value is not usable;
// call StartMailServer.
type MailServer struct {
	// CAFile is the PEM certificate the server presents, written to disk
	// for FLIP_MAIL_SMTP_CA_FILE.
	CAFile string
	// Username and Password are the credentials it requires; a client
	// that authenticates with anything else is refused.
	Username string
	Password string

	host      string
	port      string
	listener  net.Listener
	tlsConfig *tls.Config

	mu       sync.Mutex
	messages []Message
	auths    int
	closed   bool
	failure  Failure
}

// Failure is a delivery failure the server injects into every later
// conversation, so a test can drive the sender's definite and uncertain
// failure paths through a real SMTP exchange.
type Failure int

const (
	// DeliverNormally accepts every message.
	DeliverNormally Failure = iota
	// RefuseRecipients answers RCPT with a permanent 550: the relay
	// definitely does not take the message.
	RefuseRecipients
	// DropAfterData records the whole message and hangs up before
	// confirming it, so the sender cannot know it was accepted.
	DropAfterData
)

// InjectFailure makes every later conversation fail as f describes.
func (s *MailServer) InjectFailure(f Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failure = f
}

func (s *MailServer) injected() Failure {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failure
}

// The credentials every capture server requires. They are fixed rather than
// random because nothing authenticates against them except the process this
// package configures, and a fixed pair keeps a failed SMTP conversation
// readable in a log.
const (
	mailUsername = "flip-e2e-mailer"
	mailPassword = "flip-e2e-smtp-password"
)

// StartMailServer starts a capture server on a free loopback port, writing
// its certificate into dir. The caller owns Stop.
func StartMailServer(dir string) (*MailServer, error) {
	certPEM, keyPEM, err := mintSelfSigned("127.0.0.1", true)
	if err != nil {
		return nil, err
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("build the SMTP server keypair: %w", err)
	}
	caFile := filepath.Join(dir, fmt.Sprintf("smtp-ca-%d.pem", time.Now().UnixNano()))
	if err := os.WriteFile(caFile, certPEM, 0o600); err != nil {
		return nil, fmt.Errorf("write the SMTP CA file: %w", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for SMTP: %w", err)
	}
	host, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("split the SMTP address: %w", err)
	}

	s := &MailServer{
		CAFile:   caFile,
		Username: mailUsername,
		Password: mailPassword,
		host:     host,
		port:     port,
		listener: listener,
		tlsConfig: &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		},
	}
	go s.acceptLoop()
	return s, nil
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
func (s *MailServer) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Message, len(s.messages))
	copy(out, s.messages)
	return out
}

// AuthAttempts counts AUTH commands received, accepted or not, so a test can
// show a client never presented the credential.
func (s *MailServer) AuthAttempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auths
}

// Addr is the loopback "host:port" the server is listening on. It is derived
// from host and port rather than stored alongside them: those two are what
// MailEnv has to publish separately, and one fact should not be written down
// twice.
func (s *MailServer) Addr() string { return net.JoinHostPort(s.host, s.port) }

// MailEnv is the complete FLIP_MAIL_* environment pointing a `flip web`
// process at this server, with origin as the canonical link origin. Callers
// layer it onto the FLIP_WEB_* environment.
func (s *MailServer) MailEnv(origin string) map[string]string {
	return map[string]string{
		"FLIP_MAIL_SMTP_HOST":            s.host,
		"FLIP_MAIL_SMTP_PORT":            s.port,
		"FLIP_MAIL_SMTP_USERNAME":        s.Username,
		"FLIP_MAIL_SMTP_PASSWORD":        s.Password,
		"FLIP_MAIL_SMTP_CA_FILE":         s.CAFile,
		"FLIP_MAIL_SENDER":               "no-reply@flip.example.com",
		"FLIP_MAIL_ORIGIN":               origin,
		"FLIP_MAIL_EMAIL_HASH_KEY":       hex.EncodeToString(bytes.Repeat([]byte{0x44}, 32)),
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
// than assumed, so a client that silently changed protocol would fail
// against this server instead of passing quietly.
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
			s.mu.Lock()
			s.auths++
			s.mu.Unlock()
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
			if s.injected() == RefuseRecipients {
				if !reply("550 5.1.1 Recipient refused") {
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
			s.record(Message{From: from, To: to, Data: data, Received: time.Now()})
			if s.injected() == DropAfterData {
				return
			}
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

func (s *MailServer) record(msg Message) {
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
	closing := strings.Index(rest, ">")
	if open < 0 || closing < open {
		_, after, _ := strings.Cut(rest, ":")
		return strings.TrimSpace(after)
	}
	return rest[open+1 : closing]
}
