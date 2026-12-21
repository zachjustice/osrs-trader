package mail

// smtp.go is the production Transport: authenticated TLS SMTP through
// go-mail (github.com/wneessen/go-mail, pinned in go.mod at v0.8.1: an
// MIT-licensed golang.org/x project-adjacent module declaring go1.25.0 as
// its minimum, satisfied by this module's go 1.26.12 directive.
// `go run golang.org/x/vuln/cmd/govulncheck@v1.1.4 ./...` against this
// module with this dependency in place reported zero vulnerabilities
// reachable from this codebase's call graph (2026-09-23); re-run that check
// whenever this pin is bumped, exactly as internal/auth's password.go does
// for golang.org/x/crypto/argon2).
//
// dial is a test seam for the same reason internal/auth's readRandom and
// argon2IDKey are: it lets tests force dial, authentication, and timeout
// failures deterministically, without a real SMTP server or network
// access, and without this package's own tests depending on go-mail's
// internals.
import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"strconv"
	"time"

	gomail "github.com/wneessen/go-mail"

	"github.com/zachjustice/quality-flipping-algorithm/internal/tlsprobe"
)

// dialTimeout bounds establishing the SMTP connection; sendTimeout bounds
// the whole dial-plus-send attempt. Both are fixed, reviewed constants
// rather than deployment settings -- unlike MaxConcurrentSends, a
// deployment has no legitimate reason to want a slower failure detection
// window, only a mail provider that is slow for everyone, which a timeout
// is supposed to guard against regardless.
const (
	dialTimeout = 10 * time.Second
	sendTimeout = 20 * time.Second
)

// SMTPTransport is the production Transport. It bounds itself to
// Config.MaxConcurrentSends simultaneous in-flight sends with no queue: a
// Send call beyond that bound fails immediately with ErrMailBusy rather
// than waiting, so a burst of callers cannot accumulate an unbounded
// backlog of goroutines each holding a message buffer -- the same
// non-blocking-admission shape internal/auth's acquireHashSlot uses for
// Argon2id.
type SMTPTransport struct {
	cfg   Config
	slots chan struct{}

	dial func(ctx context.Context, cfg Config, msg Message) error
}

// NewSMTPTransport builds an SMTPTransport from cfg (see LoadConfig).
func NewSMTPTransport(cfg Config) *SMTPTransport {
	return &SMTPTransport{
		cfg:   cfg,
		slots: make(chan struct{}, cfg.MaxConcurrentSends),
		dial:  sendViaSMTP,
	}
}

// Send implements Transport.
func (t *SMTPTransport) Send(ctx context.Context, msg Message) error {
	if err := msg.validate(); err != nil {
		return err
	}

	select {
	case t.slots <- struct{}{}:
	default:
		return ErrMailBusy
	}
	defer func() { <-t.slots }()

	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()

	if err := t.dial(sendCtx, t.cfg, msg); err != nil {
		if errors.As(err, new(uncertainDelivery)) {
			return ErrMailOutcomeUnknown
		}
		return ErrMailUnavailable
	}
	return nil
}

// uncertainDelivery marks a dial failure after which the relay may already
// hold the message. Every other dial failure is definite.
type uncertainDelivery struct{ err error }

func (e uncertainDelivery) Error() string { return e.err.Error() }
func (e uncertainDelivery) Unwrap() error { return e.err }

// classifySendError marks a go-mail send failure uncertain unless it happened
// before the relay had the message's end-of-data: until then a relay cannot
// have accepted it. A failure closing the data writer, a reset after it, or a
// reason go-mail cannot attribute may follow acceptance.
func classifySendError(err error) error {
	var sendErr *gomail.SendError
	if errors.As(err, &sendErr) {
		switch sendErr.Reason {
		case gomail.ErrGetSender, gomail.ErrGetRcpts, gomail.ErrConnCheck, gomail.ErrNoUnencoded,
			gomail.ErrSMTPMailFrom, gomail.ErrSMTPRcptTo, gomail.ErrSMTPData, gomail.ErrWriteContent:
			return err
		}
	}
	return uncertainDelivery{err}
}

// smtpTLSConfig restates go-mail's own defaults (server name = the
// configured host, TLS 1.2 minimum) because WithTLSConfig REPLACES that
// default wholesale rather than merging into it -- leaving either out would
// silently drop certificate hostname checking or accept TLS 1.0. RootCAs is
// nil unless FLIP_MAIL_SMTP_CA_FILE named a bundle, and nil is crypto/tls's
// "use the platform roots". Key-exchange groups stay Go's defaults, which
// offer the hybrid X25519MLKEM768 first. TLSProbeTarget shares it, so the
// readiness probe offers exactly what a send does.
func smtpTLSConfig(cfg Config) *tls.Config {
	return &tls.Config{
		ServerName: cfg.SMTPHost,
		MinVersion: tls.VersionTLS12,
		RootCAs:    cfg.rootCAs,
	}
}

// TLSProbeTarget is the relay connection as sendViaSMTP makes it: the
// configured host and port, mandatory STARTTLS (gomail.TLSMandatory never
// uses implicit TLS, whatever the port) and the same TLS configuration.
// tlsprobe.Probe sends no AUTH, so the credential is never presented.
func (c Config) TLSProbeTarget() tlsprobe.Target {
	return tlsprobe.Target{
		Name:       "smtp",
		Addr:       net.JoinHostPort(c.SMTPHost, strconv.Itoa(c.SMTPPort)),
		ServerName: c.SMTPHost,
		Mode:       tlsprobe.SMTPStartTLS,
		Config:     smtpTLSConfig(c),
	}
}

// sendViaSMTP is SMTPTransport's default dial implementation: one
// short-lived go-mail Client per message, mandatory TLS, auto-discovered
// SMTP AUTH, and the configured sender/credentials. It dials fresh per
// message rather than holding a persistent connection pool, which is what
// makes bounding concurrent Send calls equivalent to bounding concurrent
// SMTP connections.
func sendViaSMTP(ctx context.Context, cfg Config, msg Message) error {
	client, err := gomail.NewClient(cfg.SMTPHost,
		gomail.WithPort(cfg.SMTPPort),
		gomail.WithTimeout(dialTimeout),
		gomail.WithTLSPolicy(gomail.TLSMandatory),
		gomail.WithSMTPAuth(gomail.SMTPAuthAutoDiscover),
		gomail.WithUsername(cfg.SMTPUsername),
		gomail.WithPassword(cfg.SMTPPassword),
		gomail.WithTLSConfig(smtpTLSConfig(cfg)),
	)
	if err != nil {
		return err
	}

	m := gomail.NewMsg()
	if err := m.From(cfg.Sender.Display); err != nil {
		return err
	}
	if err := m.To(msg.To); err != nil {
		return err
	}
	m.Subject(subjectFor(msg.Kind))
	m.SetBodyString(gomail.TypeTextPlain, bodyFor(msg.Kind, msg.Link))

	smtpClient, err := client.DialToSMTPClientWithContext(ctx)
	if err != nil {
		return err
	}
	// QUIT failing says nothing about a message the relay already accepted.
	defer func() { _ = client.CloseWithSMTPClient(smtpClient) }()
	if err := client.SendWithSMTPClient(smtpClient, m); err != nil {
		return classifySendError(err)
	}
	return nil
}
