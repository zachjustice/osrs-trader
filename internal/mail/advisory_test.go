package mail

// advisory_test.go covers KindEmailChanged, the token-free advisory sent to
// the address a confirmed email change replaced. Everything
// interesting about it is what it must NOT contain, so the tests are mostly
// refusals.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func advisory() Message {
	return Message{To: "former@example.com", Kind: KindEmailChanged}
}

func TestAdvisoryValidatesWithoutALink(t *testing.T) {
	if err := advisory().validate(); err != nil {
		t.Fatalf("validate() = %v, want nil for a link-free advisory", err)
	}
}

// TestAdvisoryRefusesALink is the security property, not a formatting
// preference: the advisory goes to a mailbox that may have just stopped
// belonging to the Account holder, so a redeemable link in it would be a
// way back in for whoever reads it.
func TestAdvisoryRefusesALink(t *testing.T) {
	msg := advisory()
	msg.Link = "https://flip.example.com/change-email/confirm#" + string(mustToken(t))
	if err := msg.validate(); !errors.Is(err, ErrMessageLinkNotAllowed) {
		t.Fatalf("validate() = %v, want ErrMessageLinkNotAllowed", err)
	}
}

func TestAdvisoryBodyCarriesNoLinkAndNoFormatVerb(t *testing.T) {
	body := bodyFor(KindEmailChanged, "")
	for _, forbidden := range []string{"http://", "https://", "#", "%!", "%s"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("advisory body contains %q:\n%s", forbidden, body)
		}
	}
	if subjectFor(KindEmailChanged) == "Account notification" {
		t.Error("advisory has no subject of its own")
	}
}

// TestAdvisoryHasNoActionPageOrPurpose pins that the advisory is not an
// action: no page path can be rendered for it, and no auth.ActionPurpose
// maps to it.
func TestAdvisoryHasNoActionPageOrPurpose(t *testing.T) {
	if _, err := pagePathFor(auth.ActionPurpose(KindEmailChanged)); err == nil {
		t.Error("pagePathFor rendered a page for the link-free advisory")
	}
	for _, purpose := range auth.ActionPurposes() {
		if Kind(purpose) == KindEmailChanged {
			t.Errorf("action purpose %q collides with the advisory kind", purpose)
		}
	}
}

// TestTheKindVocabularyTracksTheIssuablePurposes guards the drift Kind
// opened by becoming its own type: every purpose a link can be minted for
// must still name a link-carrying Kind of the SAME spelling, and a purpose
// no message exists for must name none.
func TestTheKindVocabularyTracksTheIssuablePurposes(t *testing.T) {
	for _, purpose := range auth.ActionPurposes() {
		policy, ok := policyFor(Kind(purpose))
		if ok != purpose.Issuable() {
			t.Errorf("a message kind for %q exists = %v, want %v", purpose, ok, purpose.Issuable())
			continue
		}
		if ok && !policy.carriesLink {
			t.Errorf("the kind for %q carries no link, but its action must be reachable", purpose)
		}
	}
}

func TestSinkRecordsAnAdvisory(t *testing.T) {
	sink := &Sink{}
	if err := sink.Send(context.Background(), advisory()); err != nil {
		t.Fatalf("Send(advisory) = %v", err)
	}
	got := sink.Messages()
	if len(got) != 1 || got[0].Link != "" || got[0].Kind != KindEmailChanged {
		t.Fatalf("recorded messages = %+v, want one link-free advisory", got)
	}
}
