package mail

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gomail "github.com/wneessen/go-mail"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/tlsprobe"
)

func testSMTPConfig(t *testing.T, maxConcurrent int) Config {
	t.Helper()
	sender, err := auth.NormalizeEmail("no-reply@flip.example.com")
	if err != nil {
		t.Fatalf("NormalizeEmail: %v", err)
	}
	return Config{
		SMTPHost:           "smtp.example.com",
		SMTPPort:           587,
		SMTPUsername:       "flip-mailer",
		SMTPPassword:       "s3cr3t-password",
		Sender:             sender,
		Origin:             "https://flip.example.com",
		EmailHashKey:       testHashKey(),
		MaxConcurrentSends: maxConcurrent,
	}
}

func TestSMTPTransportRejectsInvalidMessages(t *testing.T) {
	transport := NewSMTPTransport(testSMTPConfig(t, 4))
	bad := Message{To: "not-an-email", Kind: KindVerifyEmail, Link: "https://x/#t"}
	if err := transport.Send(context.Background(), bad); !errors.Is(err, ErrInvalidRecipient) {
		t.Errorf("Send(invalid recipient) = %v, want ErrInvalidRecipient", err)
	}
}

// TestSMTPTransportBoundsConcurrency is the concurrency-bound test: filling
// every slot with a blocked send must make the next Send fail immediately
// with ErrMailBusy rather than queueing or blocking, and releasing a slot
// must let a subsequent Send through.
func TestSMTPTransportBoundsConcurrency(t *testing.T) {
	const slots = 2
	transport := NewSMTPTransport(testSMTPConfig(t, slots))

	release := make(chan struct{})
	started := make(chan struct{}, slots)
	transport.dial = func(ctx context.Context, cfg Config, msg Message) error {
		started <- struct{}{}
		<-release
		return nil
	}

	var wg sync.WaitGroup
	errs := make([]error, slots)
	for i := 0; i < slots; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = transport.Send(context.Background(), validMessage(t))
		}(i)
	}
	for i := 0; i < slots; i++ {
		<-started
	}

	// Every slot is occupied now; one more Send must be refused immediately
	// (non-blocking), not queued behind the two in flight.
	busyErr := transport.Send(context.Background(), validMessage(t))
	if !errors.Is(busyErr, ErrMailBusy) {
		t.Fatalf("Send while saturated = %v, want ErrMailBusy", busyErr)
	}

	close(release)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("in-flight send %d failed: %v", i, err)
		}
	}

	// A slot is free again.
	transport.dial = func(ctx context.Context, cfg Config, msg Message) error { return nil }
	if err := transport.Send(context.Background(), validMessage(t)); err != nil {
		t.Errorf("Send after release = %v, want nil", err)
	}
}

// TestSMTPTransportWrapsDialFailuresAsUnavailable is the transport-failures
// test: dial, authentication, and timeout failures from the underlying
// sender all surface as the one safe typed ErrMailUnavailable, never the
// underlying error's own text.
func TestSMTPTransportWrapsDialFailuresAsUnavailable(t *testing.T) {
	underlying := errors.New("dial tcp smtp.example.com:587: connection refused, user=flip-mailer pass=s3cr3t-password")
	transport := NewSMTPTransport(testSMTPConfig(t, 4))
	transport.dial = func(ctx context.Context, cfg Config, msg Message) error { return underlying }

	err := transport.Send(context.Background(), validMessage(t))
	if !errors.Is(err, ErrMailUnavailable) {
		t.Fatalf("Send = %v, want ErrMailUnavailable", err)
	}
	if strings.Contains(err.Error(), "s3cr3t-password") || strings.Contains(err.Error(), "connection refused") {
		t.Errorf("error %q leaks the underlying transport error text", err.Error())
	}
}

func TestSMTPTransportPassesTheSendTimeoutContext(t *testing.T) {
	transport := NewSMTPTransport(testSMTPConfig(t, 4))
	var sawDeadline bool
	transport.dial = func(ctx context.Context, cfg Config, msg Message) error {
		_, sawDeadline = ctx.Deadline()
		return nil
	}
	if err := transport.Send(context.Background(), validMessage(t)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !sawDeadline {
		t.Error("dial was not given a bounded context deadline")
	}
}

func TestSMTPTransportTimeoutFailureIsSafe(t *testing.T) {
	transport := NewSMTPTransport(testSMTPConfig(t, 4))
	transport.dial = func(ctx context.Context, cfg Config, msg Message) error {
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	err := transport.Send(ctx, validMessage(t))
	if !errors.Is(err, ErrMailUnavailable) {
		t.Fatalf("Send after timeout = %v, want ErrMailUnavailable", err)
	}
}

// TestTLSProbeTargetMatchesTheTransport pins the readiness probe to the
// connection a send makes: the configured relay, mandatory STARTTLS on any
// port, and the TLS configuration carrying FLIP_MAIL_SMTP_CA_FILE's roots.
func TestTLSProbeTargetMatchesTheTransport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, selfSignedCAPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"587", "465"} {
		env := validMailEnv()
		env["FLIP_MAIL_SMTP_PORT"] = port
		env["FLIP_MAIL_SMTP_CA_FILE"] = path
		cfg, err := LoadConfig(getenvFromMap(env))
		if err != nil {
			t.Fatalf("LoadConfig: %v", err)
		}
		target := cfg.TLSProbeTarget()
		if target.Addr != "smtp.example.com:"+port || target.ServerName != "smtp.example.com" || target.Mode != tlsprobe.SMTPStartTLS {
			t.Errorf("port %s: target = %+v, want smtp.example.com:%s over STARTTLS", port, target, port)
		}
		want := smtpTLSConfig(cfg)
		if target.Config.RootCAs != cfg.rootCAs || target.Config.MinVersion != want.MinVersion || target.Config.ServerName != want.ServerName {
			t.Errorf("port %s: probe TLS config differs from the transport's", port)
		}
	}
}

// TestSMTPTransportReportsAnUncertainDeliveryAsSuch keeps the two failure
// outcomes apart: a send that failed after the relay had the whole message
// may have been delivered, and Send must not report it as a refusal.
func TestSMTPTransportReportsAnUncertainDeliveryAsSuch(t *testing.T) {
	transport := NewSMTPTransport(testSMTPConfig(t, 4))
	transport.dial = func(ctx context.Context, cfg Config, msg Message) error {
		return classifySendError(&gomail.SendError{Reason: gomail.ErrSMTPDataClose})
	}
	err := transport.Send(context.Background(), validMessage(t))
	if !errors.Is(err, ErrMailOutcomeUnknown) {
		t.Fatalf("Send = %v, want ErrMailOutcomeUnknown", err)
	}
	if OutcomeOf(err) != DeliveryUncertain {
		t.Errorf("OutcomeOf(%v) = %v, want DeliveryUncertain", err, OutcomeOf(err))
	}
}

// TestClassifySendErrorSplitsAtEndOfData pins where a relay can first have
// accepted a message: every go-mail failure before the end-of-data reply is
// definite, and everything from there on is uncertain.
func TestClassifySendErrorSplitsAtEndOfData(t *testing.T) {
	definite := []gomail.SendErrReason{
		gomail.ErrGetSender, gomail.ErrGetRcpts, gomail.ErrConnCheck, gomail.ErrNoUnencoded,
		gomail.ErrSMTPMailFrom, gomail.ErrSMTPRcptTo, gomail.ErrSMTPData, gomail.ErrWriteContent,
	}
	uncertain := []gomail.SendErrReason{gomail.ErrSMTPDataClose, gomail.ErrSMTPReset, gomail.ErrAmbiguous}
	for _, reason := range definite {
		// errors.Join is how go-mail hands one message's failure back.
		if err := classifySendError(errors.Join(&gomail.SendError{Reason: reason})); errors.As(err, new(uncertainDelivery)) {
			t.Errorf("%v classified uncertain, want definite", reason)
		}
	}
	for _, reason := range uncertain {
		if err := classifySendError(errors.Join(&gomail.SendError{Reason: reason})); !errors.As(err, new(uncertainDelivery)) {
			t.Errorf("%v classified definite, want uncertain", reason)
		}
	}
	if err := classifySendError(errors.New("an error go-mail did not attribute")); !errors.As(err, new(uncertainDelivery)) {
		t.Error("an unattributed send failure classified definite, want uncertain")
	}
}

func TestOutcomeOfTreatsOnlyDocumentedRefusalsAsFailed(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want DeliveryOutcome
	}{
		{nil, DeliveryAccepted},
		{ErrMailUnavailable, DeliveryFailed},
		{ErrMailBusy, DeliveryFailed},
		{ErrInvalidRecipient, DeliveryFailed},
		{ErrMessageTooLarge, DeliveryFailed},
		{ErrMailOutcomeUnknown, DeliveryUncertain},
		{errors.New("a transport this package does not know"), DeliveryUncertain},
	} {
		if got := OutcomeOf(tc.err); got != tc.want {
			t.Errorf("OutcomeOf(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}
