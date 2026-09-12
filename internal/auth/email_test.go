package auth

import (
	"errors"
	"testing"
)

func TestNormalizeEmailTrimsAndLowercasesOnly(t *testing.T) {
	got, err := NormalizeEmail("  Operator@Example.COM  ")
	if err != nil {
		t.Fatalf("NormalizeEmail: %v", err)
	}
	if got.Display != "Operator@Example.COM" {
		t.Errorf("Display = %q, want the trimmed original case %q", got.Display, "Operator@Example.COM")
	}
	if got.Key != "operator@example.com" {
		t.Errorf("Key = %q, want %q", got.Key, "operator@example.com")
	}
}

// TestNormalizeEmailDoesNotRewriteAliases proves the documented policy
// boundary: case/whitespace folding only, never provider-specific
// dot/plus alias rewriting. Two addresses a mail provider might treat as
// aliases of the same mailbox must normalize to two DIFFERENT keys here.
func TestNormalizeEmailDoesNotRewriteAliases(t *testing.T) {
	dotted, err := NormalizeEmail("o.perator@example.com")
	if err != nil {
		t.Fatalf("NormalizeEmail(dotted): %v", err)
	}
	plain, err := NormalizeEmail("operator@example.com")
	if err != nil {
		t.Fatalf("NormalizeEmail(plain): %v", err)
	}
	if dotted.Key == plain.Key {
		t.Errorf("dot-insertion was rewritten away: %q and %q normalized to the same key %q", "o.perator@example.com", "operator@example.com", dotted.Key)
	}

	plussed, err := NormalizeEmail("operator+tag@example.com")
	if err != nil {
		t.Fatalf("NormalizeEmail(plussed): %v", err)
	}
	if plussed.Key == plain.Key {
		t.Errorf("plus-addressing was rewritten away: %q and %q normalized to the same key %q", "operator+tag@example.com", "operator@example.com", plussed.Key)
	}
	if plussed.Key != "operator+tag@example.com" {
		t.Errorf("Key = %q, want the plus tag preserved verbatim (lowercased)", plussed.Key)
	}
}

func TestNormalizeEmailRejectsEmpty(t *testing.T) {
	_, err := NormalizeEmail("   ")
	var invalid *InvalidEmailError
	if !errors.As(err, &invalid) {
		t.Fatalf("expected *InvalidEmailError, got %T: %v", err, err)
	}
	if invalid.Reason != InvalidEmailReasonEmpty {
		t.Errorf("Reason = %q, want %q", invalid.Reason, InvalidEmailReasonEmpty)
	}
}

func TestNormalizeEmailRejectsMalformed(t *testing.T) {
	cases := []string{
		"not-an-email",
		"missing-domain@",
		"@missing-local.com",
		"two@at@signs.com",
		"no-dot@localhost",
		"a@exam\u00a0ple.com",
		"a@exam\u2003ple.com",
	}
	for _, raw := range cases {
		_, err := NormalizeEmail(raw)
		var invalid *InvalidEmailError
		if !errors.As(err, &invalid) {
			t.Errorf("NormalizeEmail(%q): expected *InvalidEmailError, got %T: %v", raw, err, err)
			continue
		}
		if invalid.Reason != InvalidEmailReasonMalformed {
			t.Errorf("NormalizeEmail(%q): Reason = %q, want %q", raw, invalid.Reason, InvalidEmailReasonMalformed)
		}
	}
}

func TestNormalizeEmailRejectsTooLong(t *testing.T) {
	local := ""
	for i := 0; i < 250; i++ {
		local += "a"
	}
	_, err := NormalizeEmail(local + "@example.com")
	var invalid *InvalidEmailError
	if !errors.As(err, &invalid) {
		t.Fatalf("expected *InvalidEmailError, got %T: %v", err, err)
	}
	if invalid.Reason != InvalidEmailReasonTooLong {
		t.Errorf("Reason = %q, want %q", invalid.Reason, InvalidEmailReasonTooLong)
	}
}
