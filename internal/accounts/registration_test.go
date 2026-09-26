package accounts

import (
	"errors"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

const registrationPassword = "correct horse battery staple"

func validRegistration() RegistrationRequest {
	return RegistrationRequest{
		Email:       "  New.Operator@Example.COM ",
		Password:    registrationPassword,
		DisplayName: "  New Operator  ",
	}
}

func TestValidateRegistrationNormalizesEmailAndDisplayName(t *testing.T) {
	valid, err := ValidateRegistration(validRegistration())
	if err != nil {
		t.Fatalf("ValidateRegistration: %v", err)
	}
	if valid.Email.Display != "New.Operator@Example.COM" {
		t.Errorf("Display = %q, want the trimmed address in the submitted case", valid.Email.Display)
	}
	if valid.Email.Key != "new.operator@example.com" {
		t.Errorf("Key = %q, want the lower-cased lookup form", valid.Email.Key)
	}
	if valid.DisplayName != "New Operator" {
		t.Errorf("DisplayName = %q, want the trimmed label", valid.DisplayName)
	}
}

// TestValidateRegistrationAppliesTheSharedPolicies pins that this entry
// point refuses exactly what the shared policies refuse, rather than a
// second copy of their bounds: auth.NormalizeEmail's format,
// auth.ValidatePassword's 15-128 characters, and
// ValidateProfileDisplayName's 1-80 control-character-free characters.
func TestValidateRegistrationAppliesTheSharedPolicies(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mut   func(*RegistrationRequest)
		check func(*testing.T, error)
	}{
		{"malformed email", func(r *RegistrationRequest) { r.Email = "not-an-address" },
			wantEmailReason(auth.InvalidEmailReasonMalformed)},
		{"empty email", func(r *RegistrationRequest) { r.Email = "   " },
			wantEmailReason(auth.InvalidEmailReasonEmpty)},
		{"short password", func(r *RegistrationRequest) { r.Password = strings.Repeat("a", auth.MinPasswordChars-1) },
			wantPasswordReason(auth.InvalidPasswordReasonTooShort)},
		{"long password", func(r *RegistrationRequest) { r.Password = strings.Repeat("a", auth.MaxPasswordChars+1) },
			wantPasswordReason(auth.InvalidPasswordReasonTooLong)},
		{"empty display name", func(r *RegistrationRequest) { r.DisplayName = "  " },
			wantDisplayNameReason(InvalidDisplayNameReasonEmpty)},
		{"control display name", func(r *RegistrationRequest) { r.DisplayName = "New\tOperator" },
			wantDisplayNameReason(InvalidDisplayNameReasonControlCharacter)},
		{"long display name", func(r *RegistrationRequest) {
			r.DisplayName = strings.Repeat("n", MaxProfileDisplayNameChars+1)
		}, wantDisplayNameReason(InvalidDisplayNameReasonTooLong)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := validRegistration()
			tc.mut(&req)
			_, err := ValidateRegistration(req)
			if err == nil {
				t.Fatal("ValidateRegistration accepted a request the shared policy refuses")
			}
			tc.check(t, err)
		})
	}
}

func wantEmailReason(reason auth.InvalidEmailReason) func(*testing.T, error) {
	return func(t *testing.T, err error) {
		t.Helper()
		var invalid *auth.InvalidEmailError
		if !errors.As(err, &invalid) || invalid.Reason != reason {
			t.Fatalf("err = %v, want email reason %q", err, reason)
		}
	}
}

func wantPasswordReason(reason auth.InvalidPasswordReason) func(*testing.T, error) {
	return func(t *testing.T, err error) {
		t.Helper()
		var invalid *auth.InvalidPasswordError
		if !errors.As(err, &invalid) || invalid.Reason != reason {
			t.Fatalf("err = %v, want password reason %q", err, reason)
		}
	}
}

func wantDisplayNameReason(reason InvalidDisplayNameReason) func(*testing.T, error) {
	return func(t *testing.T, err error) {
		t.Helper()
		var invalid *InvalidDisplayNameError
		if !errors.As(err, &invalid) || invalid.Reason != reason {
			t.Fatalf("err = %v, want display-name reason %q", err, reason)
		}
	}
}

// TestValidateRegistrationKeepsThePasswordByteForByte proves the submitted
// password reaches the hash unedited: surrounding spaces are content, not
// whitespace to trim (api.md step 04: "permit spaces/paste, and are not
// trimmed").
func TestValidateRegistrationKeepsThePasswordByteForByte(t *testing.T) {
	req := validRegistration()
	req.Password = "  spaces are content  "
	valid, err := ValidateRegistration(req)
	if err != nil {
		t.Fatalf("ValidateRegistration: %v", err)
	}
	write, err := valid.Prepare(1_700_000_000_000)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := auth.VerifyPassword([]byte(req.Password), &write.Hash); err != nil {
		t.Fatalf("the stored hash does not verify the submitted password: %v", err)
	}
	if _, err := auth.VerifyPassword([]byte(strings.TrimSpace(req.Password)), &write.Hash); err == nil {
		t.Fatal("the trimmed password verifies, so the password was edited before hashing")
	}
}

// TestPrepareMintsADistinctPendingAccount pins what the storage layer is
// handed: a fresh Account id, the validated identity, the caller's clock,
// and no password bytes at all.
func TestPrepareMintsADistinctPendingAccount(t *testing.T) {
	valid, err := ValidateRegistration(validRegistration())
	if err != nil {
		t.Fatalf("ValidateRegistration: %v", err)
	}
	const now = int64(1_700_000_000_000)
	first, err := valid.Prepare(now)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	second, err := valid.Prepare(now)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if first.UserID == "" || first.UserID == second.UserID {
		t.Errorf("UserID %q/%q are not two distinct minted ids", first.UserID, second.UserID)
	}
	if first.Email != valid.Email || first.DisplayName != valid.DisplayName {
		t.Errorf("Prepare changed the validated identity: %+v", first)
	}
	if first.NowMS != now {
		t.Errorf("NowMS = %d, want the caller's clock %d", first.NowMS, now)
	}
	if first.Hash == second.Hash {
		t.Error("two hashes of the same password are identical, so the salt is not per-credential")
	}
}

func TestPrepareRefusesANegativeClock(t *testing.T) {
	valid, err := ValidateRegistration(validRegistration())
	if err != nil {
		t.Fatalf("ValidateRegistration: %v", err)
	}
	if _, err := valid.Prepare(-1); !errors.Is(err, ErrRegistrationTimeOutOfRange) {
		t.Fatalf("Prepare(-1) = %v, want ErrRegistrationTimeOutOfRange", err)
	}
}

// TestPrepareRefusesAZeroValidatedRegistration keeps the two-step shape
// honest: a ValidatedRegistration nobody validated carries no identity, and
// preparing it would mint an Account with an empty address.
func TestPrepareRefusesAZeroValidatedRegistration(t *testing.T) {
	var zero ValidatedRegistration
	if _, err := zero.Prepare(1); !errors.Is(err, ErrRegistrationNotValidated) {
		t.Fatalf("Prepare on a zero value = %v, want ErrRegistrationNotValidated", err)
	}
}
