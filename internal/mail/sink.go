package mail

// sink.go is the hermetic Transport double issue #73 requires: a test
// double that can inspect an intended recipient, message kind, and rendered
// link without contacting a real recipient. It shares Message.validate with
// SMTPTransport, so a test exercising rejection behavior against Sink
// observes the same contract production enforces.
import (
	"context"
	"sync"
)

// Sink is a Transport that records every accepted Message in memory and
// never contacts a network. It is safe for concurrent use.
type Sink struct {
	mu       sync.Mutex
	messages []Message

	// Observe, if set, runs synchronously inside Send, after validation and
	// before the message is recorded or Err is returned. A test standing in
	// for the future lifecycle feature sets this to inspect durable state
	// (a fake or real database) at the exact moment Send is called, proving
	// the caller committed its action before invoking Send: if Observe
	// finds no committed row, Send was reached too early.
	Observe func(Message)

	// Err, if set, is returned by Send instead of recording the message --
	// the hermetic equivalent of SMTPTransport's ErrMailUnavailable, for
	// tests that need to force a transport failure.
	Err error
}

// Send implements Transport.
func (s *Sink) Send(ctx context.Context, msg Message) error {
	if err := msg.validate(); err != nil {
		return err
	}
	if s.Observe != nil {
		s.Observe(msg)
	}
	if s.Err != nil {
		return s.Err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, msg)
	return nil
}

// Messages returns a snapshot copy of every Message Send has recorded so
// far, in delivery order. It is a copy so a caller cannot mutate the Sink's
// internal state through the returned slice.
func (s *Sink) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Message, len(s.messages))
	copy(out, s.messages)
	return out
}
