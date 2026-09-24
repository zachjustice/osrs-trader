package accounts

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateProfileDisplayNameTrimsAndAccepts(t *testing.T) {
	got, err := ValidateProfileDisplayName("  Woox  ")
	if err != nil {
		t.Fatalf("ValidateProfileDisplayName: %v", err)
	}
	if got != "Woox" {
		t.Fatalf("got %q, want %q", got, "Woox")
	}
}

func TestValidateProfileDisplayNameBoundaries(t *testing.T) {
	one := "a"
	eighty := strings.Repeat("a", 80)
	eightyOne := strings.Repeat("a", 81)

	if _, err := ValidateProfileDisplayName(one); err != nil {
		t.Fatalf("1-char name rejected: %v", err)
	}
	if _, err := ValidateProfileDisplayName(eighty); err != nil {
		t.Fatalf("80-char name rejected: %v", err)
	}
	_, err := ValidateProfileDisplayName(eightyOne)
	var invalid *InvalidDisplayNameError
	if !errors.As(err, &invalid) || invalid.Reason != InvalidDisplayNameReasonTooLong {
		t.Fatalf("81-char name error = %v, want too-long", err)
	}
}

func TestValidateProfileDisplayNameCountsRunesNotBytes(t *testing.T) {
	// 80 multi-byte runes must be accepted even though the byte length
	// exceeds 80 -- api.md's bound is "80 chars", not 80 bytes.
	eighty := strings.Repeat("é", 80)
	if _, err := ValidateProfileDisplayName(eighty); err != nil {
		t.Fatalf("80-rune multi-byte name rejected: %v", err)
	}
	eightyOne := strings.Repeat("é", 81)
	var invalid *InvalidDisplayNameError
	_, err := ValidateProfileDisplayName(eightyOne)
	if !errors.As(err, &invalid) || invalid.Reason != InvalidDisplayNameReasonTooLong {
		t.Fatalf("81-rune name error = %v, want too-long", err)
	}
}

func TestValidateProfileDisplayNameRejectsEmptyAndWhitespaceOnly(t *testing.T) {
	for _, raw := range []string{"", "   ", "\t\n"} {
		var invalid *InvalidDisplayNameError
		_, err := ValidateProfileDisplayName(raw)
		if !errors.As(err, &invalid) || invalid.Reason != InvalidDisplayNameReasonEmpty {
			t.Fatalf("ValidateProfileDisplayName(%q) error = %v, want empty", raw, err)
		}
	}
}

func TestValidateProfileDisplayNameRejectsControlCharacters(t *testing.T) {
	for _, raw := range []string{"Woox\x00", "Woox\nSecond", "Woox\tTab", "Woo\x1bx"} {
		var invalid *InvalidDisplayNameError
		_, err := ValidateProfileDisplayName(raw)
		if !errors.As(err, &invalid) || invalid.Reason != InvalidDisplayNameReasonControlCharacter {
			t.Fatalf("ValidateProfileDisplayName(%q) error = %v, want control-character", raw, err)
		}
	}
}

// TestValidateProfileDisplayNameRejectsLeadingOrTrailingControlWhitespace
// pins the bug strings.TrimSpace's control whitespace (tab, newline, CR)
// used to hide: TrimSpace strips those characters before a control-scan
// over the trimmed value ever saw them, so real content padded with a
// leading or trailing tab/newline was silently accepted as the trimmed
// name instead of being refused.
func TestValidateProfileDisplayNameRejectsLeadingOrTrailingControlWhitespace(t *testing.T) {
	for _, raw := range []string{"\tWoox", "Woox\t", "\r\nWoox\r\n", "\vWoox\f"} {
		var invalid *InvalidDisplayNameError
		_, err := ValidateProfileDisplayName(raw)
		if !errors.As(err, &invalid) || invalid.Reason != InvalidDisplayNameReasonControlCharacter {
			t.Fatalf("ValidateProfileDisplayName(%q) error = %v, want control-character", raw, err)
		}
	}
}
