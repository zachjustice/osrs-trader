package mail

import (
	"fmt"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// kindPolicy is everything that varies between message kinds: the fixed
// page path a link points at, the subject, the body template, and whether
// this kind carries a link at all. Keeping the four facts in one table --
// the same shape internal/auth's action.go uses for lifetime/target/issuable
// facts, for the same reason its doc comment gives -- is what makes "this
// message renders this way" impossible to answer inconsistently across
// several separate switch statements.
type kindPolicy struct {
	path    string
	subject string
	// bodyTemplate takes exactly one %s (the rendered link) when
	// carriesLink, and no verb at all when it does not.
	bodyTemplate string
	// carriesLink is whether a Message of this kind must (and may) carry a
	// rendered action link. An advisory carries none: see Kind's doc
	// comment on why a message nothing authorizes must not be able to
	// authorize anything.
	carriesLink bool
}

// Fixed page paths the later website feature serves page shells
// for. Adding a kind requires adding it to kindPolicies below.
const (
	pathVerifyEmail   = "/verify-email"
	pathResetPassword = "/reset-password"
	pathChangeEmail   = "/change-email/confirm"
)

var kindPolicies = map[Kind]kindPolicy{
	KindVerifyEmail: {
		path:        pathVerifyEmail,
		subject:     "Verify your email address",
		carriesLink: true,
		bodyTemplate: "Only open this link if you signed up for QFA. It confirms your email and activates your account with the password you chose at signup.\n\n%s\n\n" +
			"This link expires in 24 hours. If you did not create this account, you can ignore this message.",
	},
	KindResetPassword: {
		path:        pathResetPassword,
		subject:     "Reset your password",
		carriesLink: true,
		bodyTemplate: "Use the link below to reset your password:\n\n%s\n\n" +
			"This link expires in 30 minutes. If you did not request this, you can ignore this message.",
	},
	KindChangeEmail: {
		path:        pathChangeEmail,
		subject:     "Confirm your new email address",
		carriesLink: true,
		bodyTemplate: "Use the link below to confirm your new email address:\n\n%s\n\n" +
			"This link expires in 30 minutes. If you did not request this, you can ignore this message.",
	},
	// The advisory names no address -- not the new one, not this one. It
	// goes to a mailbox that may no longer belong to the Account holder,
	// and the one thing its reader needs to know is that the change
	// happened and how to react to it.
	KindEmailChanged: {
		subject: "Your account email address was changed",
		bodyTemplate: "The email address for your QFA account was changed to a different address, " +
			"and every signed-in session was signed out.\n\n" +
			"If you did not make this change, reset your password immediately from the sign-in page.\n\n" +
			"This message contains no links and asks for nothing.",
	},
}

// policyFor looks up k's rendering policy. auth.ActionReactivate is declared
// but not issuable (see auth.ActionPurpose.Issuable), so it has no entry
// here; an unknown kind is likewise absent.
func policyFor(k Kind) (kindPolicy, bool) {
	p, ok := kindPolicies[k]
	return p, ok
}

// pagePathFor is the fixed page path purpose's action link points at. A
// purpose with no link-carrying message -- and any kind that carries no
// link -- has no page, and says so rather than rendering a link to "".
func pagePathFor(purpose auth.ActionPurpose) (string, error) {
	p, ok := policyFor(Kind(purpose))
	if !ok || !p.carriesLink {
		return "", fmt.Errorf("mail: no link page for purpose %q", purpose)
	}
	return p.path, nil
}

func subjectFor(k Kind) string {
	if p, ok := policyFor(k); ok {
		return p.subject
	}
	return "Account notification"
}

const signature = "\n\nQuality Flipping Algorithm (QFA)"

func bodyFor(k Kind, link string) string {
	p, ok := policyFor(k)
	if !ok {
		return link
	}
	if !p.carriesLink {
		return p.bodyTemplate + signature
	}
	return fmt.Sprintf(p.bodyTemplate, link) + signature
}
