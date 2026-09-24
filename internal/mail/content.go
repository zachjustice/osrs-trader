package mail

import (
	"fmt"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// purposePolicy is everything that varies between issuable action purposes
// for rendering purposes: its fixed page path, subject, and body template
// (one %s for the link). Keeping the three facts in one table -- the same
// shape internal/auth's action.go uses for lifetime/target/issuable facts,
// for the same reason its doc comment gives -- is what makes "this purpose
// renders this way" impossible to answer inconsistently across three
// separate switch statements.
type purposePolicy struct {
	path         string
	subject      string
	bodyTemplate string
}

// Fixed page paths the later website feature (issue #5) serves page shells
// for. Adding a purpose requires adding it to purposePolicies below.
const (
	pathVerifyEmail   = "/verify-email"
	pathResetPassword = "/reset-password"
	pathChangeEmail   = "/change-email/confirm"
)

var purposePolicies = map[auth.ActionPurpose]purposePolicy{
	auth.ActionVerifyEmail: {
		path:    pathVerifyEmail,
		subject: "Verify your email address",
		bodyTemplate: "Use the link below to verify your email address:\n\n%s\n\n" +
			"This link expires in 24 hours. If you did not create this account, you can ignore this message.",
	},
	auth.ActionResetPassword: {
		path:    pathResetPassword,
		subject: "Reset your password",
		bodyTemplate: "Use the link below to reset your password:\n\n%s\n\n" +
			"This link expires in 30 minutes. If you did not request this, you can ignore this message.",
	},
	auth.ActionChangeEmail: {
		path:    pathChangeEmail,
		subject: "Confirm your new email address",
		bodyTemplate: "Use the link below to confirm your new email address:\n\n%s\n\n" +
			"This link expires in 30 minutes. If you did not request this, you can ignore this message.",
	},
}

// policyFor looks up purpose's rendering policy. auth.ActionReactivate is
// declared but not issuable (see auth.ActionPurpose.Issuable), so it has no
// entry here either; an unknown purpose is likewise absent.
func policyFor(purpose auth.ActionPurpose) (purposePolicy, bool) {
	p, ok := purposePolicies[purpose]
	return p, ok
}

func pagePathFor(purpose auth.ActionPurpose) (string, error) {
	p, ok := policyFor(purpose)
	if !ok {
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

func bodyFor(k Kind, link string) string {
	if p, ok := policyFor(k); ok {
		return fmt.Sprintf(p.bodyTemplate, link)
	}
	return link
}
