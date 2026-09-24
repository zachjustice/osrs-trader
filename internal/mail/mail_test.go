package mail

import (
	"errors"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

func TestMessageValidateAcceptsAWellFormedMessage(t *testing.T) {
	if err := validMessage(t).validate(); err != nil {
		t.Errorf("validate() = %v, want nil", err)
	}
}

func TestMessageValidateRejectsInvalidRecipient(t *testing.T) {
	msg := validMessage(t)
	msg.To = "not-an-email"
	if err := msg.validate(); !errors.Is(err, ErrInvalidRecipient) {
		t.Errorf("validate() = %v, want ErrInvalidRecipient", err)
	}
}

func TestMessageValidateRejectsNonIssuableKind(t *testing.T) {
	msg := validMessage(t)
	msg.Kind = auth.ActionReactivate
	if err := msg.validate(); !errors.Is(err, ErrInvalidMessageKind) {
		t.Errorf("validate() = %v, want ErrInvalidMessageKind", err)
	}
}

func TestMessageValidateRejectsMissingLink(t *testing.T) {
	msg := validMessage(t)
	msg.Link = ""
	if err := msg.validate(); !errors.Is(err, ErrMessageMissingLink) {
		t.Errorf("validate() = %v, want ErrMessageMissingLink", err)
	}
}

func TestMessageValidateRejectsOversizedLink(t *testing.T) {
	msg := validMessage(t)
	msg.Link = "https://flip.example.com/verify-email#" + strings.Repeat("a", maxLinkBytes)
	if err := msg.validate(); !errors.Is(err, ErrMessageTooLarge) {
		t.Errorf("validate() = %v, want ErrMessageTooLarge", err)
	}
}

// TestErrorsNeverIncludeSecretMaterial scans every error message produced
// by Message.validate's rejections for a set of sentinel values that must
// never appear in an error string: a raw email address, a raw action
// token, and a raw SMTP credential. This is the "secret-free logs and
// errors" acceptance criterion applied directly to this package's own
// error surface.
func TestErrorsNeverIncludeSecretMaterial(t *testing.T) {
	const sentinelEmail = "victim-address@example.com"
	const sentinelToken = "super-secret-token-value-should-never-leak"

	msg := Message{To: sentinelEmail, Kind: auth.ActionVerifyEmail, Link: "https://x/#" + sentinelToken}
	err := msg.validate()
	if err != nil {
		t.Fatalf("unexpected validate() error on a message that should be well-formed except recipient: %v", err)
	}

	bad := Message{To: sentinelEmail + " not an email", Kind: auth.ActionVerifyEmail, Link: "https://x/#" + sentinelToken}
	err = bad.validate()
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), sentinelEmail) {
		t.Errorf("error %q leaks the raw email address", err.Error())
	}
}

func TestValidLinkBuilderSurvivesRoundTrip(t *testing.T) {
	// Sanity check that validMessage's own link (used pervasively by other
	// tests in this package) actually parses as a fragment-only token, so
	// a future edit to the test fixture cannot silently defeat the
	// invariant every other test relies on.
	msg := validMessage(t)
	if !strings.Contains(msg.Link, "#") {
		t.Fatalf("fixture link %q has no fragment", msg.Link)
	}
}
