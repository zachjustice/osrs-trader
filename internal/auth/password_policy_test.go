package auth

import (
	"errors"
	"strings"
	"testing"
)

func TestValidatePasswordBoundsCharactersNotBytes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		password   string
		wantReason InvalidPasswordReason
	}{
		{"fourteen characters", strings.Repeat("a", 14), InvalidPasswordReasonTooShort},
		{"fifteen characters", strings.Repeat("a", 15), ""},
		{"one hundred twenty-eight characters", strings.Repeat("a", 128), ""},
		{"one hundred twenty-nine characters", strings.Repeat("a", 129), InvalidPasswordReasonTooLong},
		{"empty", "", InvalidPasswordReasonTooShort},
		// Fifteen four-byte runes are sixty bytes and fifteen characters: the
		// bound counts the latter, so this is accepted where a byte-counting
		// rule would have called it long enough by chance and a
		// byte-counting MINIMUM would eventually reject something valid.
		{"fifteen multibyte characters", strings.Repeat("😀", 15), ""},
		// The widest accepted password: 128 four-byte runes is 512 bytes,
		// which is why the MaxPasswordBytes branch is unreachable from here.
		{"one hundred twenty-eight multibyte characters", strings.Repeat("😀", 128), ""},
		{"one hundred twenty-nine multibyte characters", strings.Repeat("😀", 129), InvalidPasswordReasonTooLong},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePassword(tc.password)
			if tc.wantReason == "" {
				if err != nil {
					t.Fatalf("ValidatePassword(%d chars) = %v, want nil", len([]rune(tc.password)), err)
				}
				return
			}
			var invalid *InvalidPasswordError
			if !errors.As(err, &invalid) {
				t.Fatalf("ValidatePassword = %v, want *InvalidPasswordError", err)
			}
			if invalid.Reason != tc.wantReason {
				t.Errorf("reason = %q, want %q", invalid.Reason, tc.wantReason)
			}
		})
	}
}

// TestValidatePasswordCountsSurroundingSpacesAsContent pins api.md step 04's
// "permit spaces/paste, and are not trimmed": a password of nothing but spaces
// is a valid password, and the spaces around one count toward the minimum.
// A validator that trimmed first would refuse both of these.
func TestValidatePasswordCountsSurroundingSpacesAsContent(t *testing.T) {
	for _, password := range []string{
		strings.Repeat(" ", 15),
		"   nine chars  ",
		"  fifteen chars 😀  ",
	} {
		if err := ValidatePassword(password); err != nil {
			t.Errorf("ValidatePassword(%q) = %v, want nil -- spaces are content", password, err)
		}
	}
	// Trimmed, this is fourteen characters; untrimmed it is the minimum.
	if err := ValidatePassword(" fourteen chars"); err != nil {
		t.Errorf("ValidatePassword of a leading space plus fourteen characters = %v, want nil", err)
	}
}

// TestValidatePasswordAcceptsEveryLengthHashPasswordAccepts is the standing
// relationship between this file's character bound and password.go's byte
// bound: nothing ValidatePassword admits may then be refused by the code that
// has to store it.
func TestValidatePasswordAcceptsEveryLengthHashPasswordAccepts(t *testing.T) {
	if MaxPasswordChars*4 > MaxPasswordBytes {
		t.Fatalf("MaxPasswordChars (%d) can encode to %d bytes, past MaxPasswordBytes (%d): a validated password could no longer be hashed",
			MaxPasswordChars, MaxPasswordChars*4, MaxPasswordBytes)
	}
	widest := strings.Repeat("😀", MaxPasswordChars)
	if err := ValidatePassword(widest); err != nil {
		t.Fatalf("ValidatePassword of the widest accepted password = %v, want nil", err)
	}
	if _, err := HashPassword([]byte(widest)); err != nil {
		t.Errorf("HashPassword of a validated password = %v, want nil", err)
	}
}
