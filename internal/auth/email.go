package auth

import (
	"regexp"
	"strings"
	"unicode"
)

// maxEmailBytes bounds the trimmed address length -- RFC 5321's own limit
// on a return-path/forward-path mailbox, reused here as a simple sanity
// bound rather than a claim of full RFC 5321 conformance.
const maxEmailBytes = 254

// emailFormat is this package's one documented, consistently-applied email
// format policy: local-part "@" domain, domain containing at least one dot,
// neither side containing whitespace or a second "@". It is deliberately
// simpler than a full RFC 5322 grammar (net/mail.ParseAddress accepts
// "Display Name <addr>" and comment forms that make no sense for a login
// identifier) -- the goal is one predictable shape every endpoint agrees on,
// not maximum permissiveness.
var emailFormat = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

// NormalizedEmail is one email address after this package's normalization
// policy has been applied once, consistently, wherever an address enters
// the system.
type NormalizedEmail struct {
	// Display is the trimmed address in whatever case the operator typed
	// it -- suitable for showing back to them or addressing outbound mail.
	// It is never used for lookup or uniqueness.
	Display string
	// Key is Display case-folded to lower case: the unique login identifier
	// (users.email_key), and the only form ever compared or looked up by.
	Key string
}

// NormalizeEmail validates raw against this package's one email format
// policy and returns both the display and lookup-key forms.
//
// Normalization is intentionally limited to trimming surrounding whitespace
// and lower-casing: it does NOT apply Gmail-style dot-insertion or
// plus-addressing rewrites (e.g. "a.b+tag@gmail.com" normalizing down to
// "ab@gmail.com"). Provider-specific alias folding is a policy choice with
// real security consequences -- it would let one operator register under an
// address a provider treats as an alias of an address someone else already
// controls in a *different* form -- and this product does not make that
// choice. Two spellings that are byte-identical after trim+lowercase are
// the same identity; anything else is a different one, even if some mail
// provider would ultimately deliver both to the same inbox.
func NormalizeEmail(raw string) (NormalizedEmail, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return NormalizedEmail{}, &InvalidEmailError{Reason: InvalidEmailReasonEmpty}
	}
	if len(trimmed) > maxEmailBytes {
		return NormalizedEmail{}, &InvalidEmailError{Reason: InvalidEmailReasonTooLong}
	}
	if strings.IndexFunc(trimmed, unicode.IsSpace) >= 0 {
		return NormalizedEmail{}, &InvalidEmailError{Reason: InvalidEmailReasonMalformed}
	}
	if !emailFormat.MatchString(trimmed) {
		return NormalizedEmail{}, &InvalidEmailError{Reason: InvalidEmailReasonMalformed}
	}
	return NormalizedEmail{Display: trimmed, Key: strings.ToLower(trimmed)}, nil
}
