package accounts

import (
	"strings"
	"unicode"
)

// MaxProfileDisplayNameChars bounds a self-service display-name change
// (PUT /api/me/profile, plans/userlogin/contracts/api.md step 03: "1-80
// chars"). It is a character count, not MaxDisplayNameBytes's byte count --
// this is a distinct, later product rule for a caller changing their own
// label post-registration, not a relaxation of bootstrap's operator-supplied
// bound, which stays as it is for the command that already ships against it.
const MaxProfileDisplayNameChars = 80

// InvalidDisplayNameReasonControlCharacter reports that a candidate display
// name contained a Unicode control character. It is refused rather than
// stripped: silently editing what an operator typed would let the stored
// name differ from what they submitted with no way to tell.
const InvalidDisplayNameReasonControlCharacter InvalidDisplayNameReason = "control-character"

// ValidateProfileDisplayName applies PUT /api/me/profile's label policy:
// trim surrounding whitespace, require something left, reject any Unicode
// control character, and bound the result to MaxProfileDisplayNameChars
// characters (runes, not bytes -- api.md's "80 chars" is a character count).
// Like normalizeDisplayName, the result is neither lowercased nor unique: a
// display name is a non-unique presentation label, not an identifier.
func ValidateProfileDisplayName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &InvalidDisplayNameError{Reason: InvalidDisplayNameReasonEmpty}
	}
	runeCount := 0
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", &InvalidDisplayNameError{Reason: InvalidDisplayNameReasonControlCharacter}
		}
		runeCount++
	}
	if runeCount > MaxProfileDisplayNameChars {
		return "", &InvalidDisplayNameError{Reason: InvalidDisplayNameReasonTooLong}
	}
	return trimmed, nil
}
