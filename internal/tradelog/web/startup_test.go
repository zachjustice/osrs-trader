package web

import (
	"strings"
	"testing"
)

// TestStartupRefusalNamesTheAuthenticationStage pins the operator-facing half
// of the refusal. An operator who types `flip web` and is told only "no" has
// to guess whether their journal is broken, their account is missing, or the
// feature never existed -- so the message has to name the stage that is
// missing (authentication), and the surface that still works today (the CLI,
// with its explicit owner).
func TestStartupRefusalNamesTheAuthenticationStage(t *testing.T) {
	msg := ErrAuthenticationRequired.Error()
	for _, want := range []string{
		"flip web",
		"authentication",
		"flip accounts list",
		"--user",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal does not mention %q, so an operator cannot act on it:\n%s", want, msg)
		}
	}
}

// TestStartupRefusalOffersNoOwnerSelector is the half that matters for
// safety. The refusal must not read as "pass an account and it will serve",
// because naming an owner is exactly what a caller that has not been
// authenticated must never be able to do -- an owned row is not an
// authorized request. A message that suggests otherwise would invite the
// operator to go looking for the flag that reopens the hole.
func TestStartupRefusalOffersNoOwnerSelector(t *testing.T) {
	msg := ErrAuthenticationRequired.Error()
	for _, forbidden := range []string{
		"flip web --user",
		"web --user",
	} {
		if strings.Contains(msg, forbidden) {
			t.Errorf("refusal advertises %q as a way to start the server:\n%s", forbidden, msg)
		}
	}
}
