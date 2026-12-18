// Package mail is the bounded Account-lifecycle mail delivery boundary the
// lifecycle endpoints send through. It defines one narrow Transport a
// lifecycle handler sends through, a hermetic Sink double that lets tests
// inspect an intended recipient, message kind, and rendered link without
// contacting a real mailbox, and the production adapter (SMTPTransport)
// that speaks authenticated TLS SMTP through go-mail.
//
// This package knows nothing about journal.db, HTTP, or the account_actions
// table: it composes no SQL and takes no *sql.DB, the same isolation
// internal/auth keeps (see that package's doc comment). A Message names a
// recipient, a Kind, and -- for the kinds that carry one -- an
// already-rendered link; it does
// not carry a plaintext auth.ActionToken as a durable field, because the
// only place a token may exist in memory is the brief composition of the
// outgoing message body (see internal/auth's ActionToken doc comment on
// why the type itself refuses to be logged or serialized).
//
// The lifecycle feature that calls this package owns the ordering
// contract this package cannot enforce by itself: the referenced action's
// commit must land before Transport.Send is ever called, because a
// Transport has no way to undo a message once accepted, and a rolled-back
// transaction must never be described by an email that already left the
// process. Sink.Observe exists so a test standing in for that feature can
// verify the order was actually followed (see sink.go's doc comment).
package mail

import (
	"context"
	"errors"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// Kind identifies which lifecycle message a Message is.
//
// Every kind that carries an action link is spelled exactly as that
// action's auth.ActionPurpose, so the two vocabularies cannot drift: a
// message carrying a link is a rendering of the purpose that link
// authorizes. Kind is nevertheless its OWN type rather than an alias of
// auth.ActionPurpose, because not every lifecycle message carries an action
// -- KindEmailChanged is the token-free advisory sent to the
// address a confirmed email change replaced, and there is deliberately no
// action purpose for it: nothing about it is redeemable.
type Kind string

const (
	KindVerifyEmail   = Kind(auth.ActionVerifyEmail)
	KindResetPassword = Kind(auth.ActionResetPassword)
	KindChangeEmail   = Kind(auth.ActionChangeEmail)
	// KindEmailChanged is the advisory a committed email change sends to
	// the FORMER address. It carries no link and no token: its whole job is
	// to tell whoever still reads that mailbox that the address is no
	// longer this Account's identity, and a message that could act on the
	// Account would hand an attacker who reached the old mailbox a way
	// back in.
	KindEmailChanged Kind = "email_changed"
)

// Message is one lifecycle email ready to hand to a Transport: a recipient
// address (already normalized by the caller), the lifecycle message it is,
// and -- for the kinds that carry one -- its already-rendered canonical
// link (see LinkBuilder). It carries no raw auth.ActionToken field: only
// LinkBuilder ever sees one, and only long enough to render it into Link.
type Message struct {
	To   string
	Kind Kind
	// Link is required for a Kind that carries one and refused for a Kind
	// that does not, both checked by validate. A link on an advisory would
	// be a redeemable credential in a message nothing authorizes.
	Link string
}

// maxLinkBytes bounds a rendered link: origin + fixed page path + "#" +
// a 43-character token is under 200 bytes for every purpose this package
// renders, so anything past this bound is malformed input, not a
// legitimate link, and maxMessageBodyBytes bounds the composed
// subject+body this package will attempt to send -- both exist so a
// caller's mistake cannot become an unbounded SMTP payload.
const (
	maxLinkBytes        = 2048
	maxMessageBodyBytes = 8192
)

// Errors Message.validate and the two Transport implementations return.
// None of them include the rejected recipient address, token, or credential
// material -- logs exclude tokens, passwords, and raw email addresses, and
// these errors hold to the same bar for error text, not only for logs.
var (
	// ErrInvalidRecipient means Message.To failed the same email format
	// policy every other identity boundary in this codebase applies.
	ErrInvalidRecipient = errors.New("mail: invalid recipient address")
	// ErrInvalidMessageKind means Message.Kind is not one of the kinds this
	// package knows how to render.
	ErrInvalidMessageKind = errors.New("mail: invalid message kind")
	// ErrMessageMissingLink means Message.Link is empty for a Kind that
	// carries a link.
	ErrMessageMissingLink = errors.New("mail: message has no link")
	// ErrMessageLinkNotAllowed means Message.Link is set for a Kind that
	// carries none -- an advisory that somehow acquired a redeemable link.
	ErrMessageLinkNotAllowed = errors.New("mail: this message kind carries no link")
	// ErrMessageTooLarge means the rendered link or composed body exceeds
	// this package's fixed size bound.
	ErrMessageTooLarge = errors.New("mail: message exceeds size bound")
	// ErrMailBusy means every reviewed concurrent-send slot is occupied.
	// The rejected send never began; callers should treat this as a
	// transient capacity failure, exactly like auth.ErrPasswordHashBusy.
	ErrMailBusy = errors.New("mail: send capacity exhausted")
	// ErrMailUnavailable means the relay definitely did not accept the
	// message: the connection, TLS or authentication failed, or the relay
	// refused the message before it finished taking the content. It
	// deliberately does not wrap or expose the underlying error's text,
	// which could otherwise carry a mail-provider banner or diagnostic
	// string into a log line.
	ErrMailUnavailable = errors.New("mail: transport unavailable")
	// ErrMailOutcomeUnknown means the attempt failed after the relay had the
	// whole message, so it may have accepted it. Like ErrMailUnavailable it
	// carries no underlying text.
	ErrMailOutcomeUnknown = errors.New("mail: delivery outcome unknown")
)

// DeliveryOutcome is what a caller may conclude from one Send.
type DeliveryOutcome int

const (
	// DeliveryAccepted means the relay accepted the message.
	DeliveryAccepted DeliveryOutcome = iota
	// DeliveryFailed means nobody will receive the message: it was refused
	// before sending began, or the relay definitely did not accept it.
	DeliveryFailed
	// DeliveryUncertain means the message may have reached the recipient.
	DeliveryUncertain
)

// OutcomeOf classifies Send's result. Only the errors this package
// documents as definite count as DeliveryFailed; anything else is
// DeliveryUncertain, because a caller acting on a false "failed" would
// discard a link the recipient may already hold.
func OutcomeOf(err error) DeliveryOutcome {
	switch {
	case err == nil:
		return DeliveryAccepted
	case errors.Is(err, ErrInvalidRecipient), errors.Is(err, ErrInvalidMessageKind),
		errors.Is(err, ErrMessageMissingLink), errors.Is(err, ErrMessageLinkNotAllowed),
		errors.Is(err, ErrMessageTooLarge), errors.Is(err, ErrMailBusy),
		errors.Is(err, ErrMailUnavailable):
		return DeliveryFailed
	default:
		return DeliveryUncertain
	}
}

// validate checks the fixed, narrow contract every Transport requires of a
// Message before attempting delivery. Both Sink and SMTPTransport call it,
// so a test against the hermetic double observes the same rejections
// production would.
func (m Message) validate() error {
	if _, err := auth.NormalizeEmail(m.To); err != nil {
		return ErrInvalidRecipient
	}
	policy, ok := policyFor(m.Kind)
	if !ok {
		return ErrInvalidMessageKind
	}
	if !policy.carriesLink {
		if m.Link != "" {
			return ErrMessageLinkNotAllowed
		}
	} else if m.Link == "" {
		return ErrMessageMissingLink
	}
	if len(m.Link) > maxLinkBytes {
		return ErrMessageTooLarge
	}
	if len(subjectFor(m.Kind))+len(bodyFor(m.Kind, m.Link)) > maxMessageBodyBytes {
		return ErrMessageTooLarge
	}
	return nil
}

// Transport is the narrow seam every lifecycle message is sent through.
// Sink (a hermetic test double) and SMTPTransport (the production
// authenticated-TLS-SMTP adapter) are its only two implementations.
type Transport interface {
	// Send delivers msg, or fails with ErrInvalidRecipient,
	// ErrInvalidMessageKind, ErrMessageMissingLink, ErrMessageTooLarge,
	// ErrMailBusy, ErrMailUnavailable, or ErrMailOutcomeUnknown (see
	// OutcomeOf). A caller must not invoke Send for
	// an action that has not already committed durably -- see the package
	// doc comment.
	Send(ctx context.Context, msg Message) error
}
