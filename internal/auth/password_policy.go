package auth

// password_policy.go is the acceptance rule for a password somebody is
// CHOOSING, as distinct from password.go's MaxPasswordBytes, which bounds a
// password being hashed or verified. The two are different questions: hashing
// bounds work and allocation and applies to every credential this package has
// ever stored, while this rule is the product policy one Account must satisfy
// at the moment it picks a new secret.
//
// It lives here rather than in the route that first needed it because
// plans/userlogin/contracts/api.md step 04 states it once for the whole step:
// "Passwords accept 15-128 Unicode characters, permit spaces/paste, and are
// not trimmed; cap encoded bytes before hashing." PUT /api/me/password
// (issue #76) is simply the first endpoint to enforce it; POST
// /api/auth/register, the public POST /api/auth/password/reset, and
// POST /api/auth/reactivate must all enforce the identical rule, and a rule
// with four enforcers needs one home. Issue #74 settled the directly
// comparable display-name policy the same way (accounts.ValidateProfileDisplayName),
// and internal/accounts' own InvalidPasswordError already records the boundary
// this file sits on: that package refuses only the empty credential, and
// "every other password policy -- the size bound, the prohibition on rewriting
// password bytes -- belongs to internal/auth".
//
// `flip accounts bootstrap` is deliberately NOT a caller. It takes an
// operator-supplied password for the one initial administrator through a pipe,
// not a self-service choice through the API, and it keeps the bound it already
// ships with (see cmd/flip/accounts.go and accounts.InvalidPasswordError).

import "unicode/utf8"

// MinPasswordChars and MaxPasswordChars bound a chosen password in Unicode
// characters -- runes, not bytes, per api.md's "15-128 Unicode characters".
// MaxPasswordChars is far below MaxPasswordBytes on purpose: 128 characters
// cannot exceed 512 bytes even when every one of them is a 4-byte rune, so
// this bound is reached long before hashing's.
const (
	MinPasswordChars = 15
	MaxPasswordChars = 128
)

// ValidatePassword reports whether password may be stored as a credential,
// and returns an *InvalidPasswordError naming the reason if it may not.
//
// Unlike accounts.ValidateProfileDisplayName it returns no normalized value,
// because there is none: a password is accepted byte for byte. Leading and
// trailing spaces are content, not whitespace to be trimmed, and nothing here
// case-folds, NFC-normalizes, or rejects a character class -- api.md's
// "permit spaces/paste, and are not trimmed". A caller that trimmed the value
// before calling this would be storing a credential its owner cannot retype.
func ValidatePassword(password string) error {
	chars := utf8.RuneCountInString(password)
	if chars < MinPasswordChars {
		return &InvalidPasswordError{Reason: InvalidPasswordReasonTooShort}
	}
	if chars > MaxPasswordChars {
		return &InvalidPasswordError{Reason: InvalidPasswordReasonTooLong}
	}
	// Unreachable while MaxPasswordChars*4 <= MaxPasswordBytes, and kept for
	// exactly that reason: it guards the relationship between the two
	// constants, not any input. Should the character bound ever be raised past
	// a quarter of the byte bound, this function keeps refusing what
	// HashPassword would refuse anyway rather than silently handing it over.
	if len(password) > MaxPasswordBytes {
		return &InvalidPasswordError{Reason: InvalidPasswordReasonTooLarge}
	}
	return nil
}
