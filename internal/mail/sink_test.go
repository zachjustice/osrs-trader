package mail

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

func validMessage(t *testing.T) Message {
	t.Helper()
	tok := mustToken(t)
	b, err := NewLinkBuilder("https://flip.example.com")
	if err != nil {
		t.Fatalf("NewLinkBuilder: %v", err)
	}
	link, err := b.Link(auth.ActionVerifyEmail, tok)
	if err != nil {
		t.Fatalf("Link: %v", err)
	}
	return Message{To: "user@example.com", Kind: auth.ActionVerifyEmail, Link: link}
}

func TestSinkRecordsRecipientKindAndLink(t *testing.T) {
	sink := &Sink{}
	msg := validMessage(t)
	if err := sink.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := sink.Messages()
	if len(got) != 1 {
		t.Fatalf("Messages() len = %d, want 1", len(got))
	}
	if got[0] != msg {
		t.Errorf("recorded message = %+v, want %+v", got[0], msg)
	}
}

func TestSinkMessagesReturnsACopy(t *testing.T) {
	sink := &Sink{}
	if err := sink.Send(context.Background(), validMessage(t)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	got := sink.Messages()
	got[0].To = "mutated@example.com"
	if sink.Messages()[0].To == "mutated@example.com" {
		t.Error("mutating the returned slice affected the Sink's internal state")
	}
}

func TestSinkRejectsInvalidMessages(t *testing.T) {
	sink := &Sink{}
	bad := Message{To: "not-an-email", Kind: auth.ActionVerifyEmail, Link: "https://x/#t"}
	if err := sink.Send(context.Background(), bad); !errors.Is(err, ErrInvalidRecipient) {
		t.Errorf("Send(invalid recipient) = %v, want ErrInvalidRecipient", err)
	}
	if len(sink.Messages()) != 0 {
		t.Error("an invalid message was recorded")
	}
}

func TestSinkErrFieldPreventsRecording(t *testing.T) {
	wantErr := errors.New("simulated transport failure")
	sink := &Sink{Err: wantErr}
	msg := validMessage(t)
	if err := sink.Send(context.Background(), msg); !errors.Is(err, wantErr) {
		t.Errorf("Send = %v, want %v", err, wantErr)
	}
	if len(sink.Messages()) != 0 {
		t.Error("a message was recorded despite Err being set")
	}
}

// fakeJournal stands in for the future lifecycle feature's journal
// transaction: Commit durably records that the action exists, exactly as a
// real journal.UserJournal write would. It exists only to prove the
// send-after-commit ordering contract, not to model any real schema.
type fakeJournal struct {
	mu        sync.Mutex
	committed bool
}

func (j *fakeJournal) Commit() { j.mu.Lock(); defer j.mu.Unlock(); j.committed = true }
func (j *fakeJournal) IsCommitted() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.committed
}

// issueAction models the shape every future lifecycle handler must follow:
// commit the durable action first, and only call Transport.Send afterward.
// A commit failure must short-circuit before Send is ever reached.
func issueAction(j *fakeJournal, commitErr error, transport Transport, msg Message) error {
	if commitErr != nil {
		return commitErr
	}
	j.Commit()
	return transport.Send(context.Background(), msg)
}

// TestSinkObservesOnlyPostCommitState is the send-after-commit inspection
// test issue #73's acceptance criteria require: Sink.Observe synchronously
// inspects a stand-in durable store the instant Send is invoked, proving
// the action was already committed by the time delivery was attempted.
func TestSinkObservesOnlyPostCommitState(t *testing.T) {
	j := &fakeJournal{}
	var sawCommitted bool
	sink := &Sink{Observe: func(Message) { sawCommitted = j.IsCommitted() }}

	if err := issueAction(j, nil, sink, validMessage(t)); err != nil {
		t.Fatalf("issueAction: %v", err)
	}
	if !sawCommitted {
		t.Error("Sink observed Send before the referenced action committed")
	}
	if len(sink.Messages()) != 1 {
		t.Fatalf("Messages() len = %d, want 1", len(sink.Messages()))
	}
}

// TestFailedCommitEmitsNoMessage proves the other half of the same
// contract: a failed transaction must never reach Send at all.
func TestFailedCommitEmitsNoMessage(t *testing.T) {
	j := &fakeJournal{}
	sink := &Sink{Observe: func(Message) { t.Error("Send was reached after a failed commit") }}

	commitErr := errors.New("simulated transaction failure")
	err := issueAction(j, commitErr, sink, validMessage(t))
	if !errors.Is(err, commitErr) {
		t.Fatalf("issueAction error = %v, want %v", err, commitErr)
	}
	if len(sink.Messages()) != 0 {
		t.Error("a message was recorded despite the commit failing")
	}
	if j.IsCommitted() {
		t.Error("fakeJournal reports committed despite the simulated failure")
	}
}
