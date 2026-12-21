package mail

import (
	"context"
	"errors"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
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
	return Message{To: "user@example.com", Kind: KindVerifyEmail, Link: link}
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
	bad := Message{To: "not-an-email", Kind: KindVerifyEmail, Link: "https://x/#t"}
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
