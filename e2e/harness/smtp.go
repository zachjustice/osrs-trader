package harness

// smtp.go is the *testing.T adapter over harness/hermetic's SMTP capture
// server: it fails the test rather than returning an error, stops the server
// at the end of the test, and adds the two assertions only a test wants --
// "wait until n messages arrived" and "nothing else was mailed".
//
// The protocol itself, the certificate it presents, and the FLIP_MAIL_*
// contract it publishes all live in hermetic (see that package's doc
// comment): the manual QA launcher stands up the same capture server without
// a test around it, and one copy of the machinery is what keeps the two from
// drifting apart.

import (
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness/hermetic"
)

// MailMessage is one delivered message, as the server received it. See
// hermetic.Message for what its fields mean and why Body/Links decode the
// transfer encoding.
type MailMessage = hermetic.Message

// MailServer is a running capture server, scoped to one test. Its zero value
// is not usable; call StartMailServer. Addr, CAFile, Username, Password,
// MailEnv, Messages and Stop all come from the embedded hermetic.MailServer.
type MailServer struct {
	*hermetic.MailServer

	t *testing.T
}

// StartMailServer starts a capture server on a free loopback port, writing
// its certificate into dir. It stops automatically when the test ends.
func StartMailServer(t *testing.T, dir string) *MailServer {
	t.Helper()
	server, err := hermetic.StartMailServer(dir)
	if err != nil {
		t.Fatalf("start the SMTP capture server: %v", err)
	}
	t.Cleanup(server.Stop)
	return &MailServer{MailServer: server, t: t}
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
