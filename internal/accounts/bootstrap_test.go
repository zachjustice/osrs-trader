package accounts

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// sentinelPassword is a value that appears nowhere else in this repository,
// so a test can assert its absence from an error string or a prepared write
// and know the absence is meaningful.
const sentinelPassword = "Zz-sentinel-pw-41d3c9f0-never-store-me"

func validRequest() BootstrapRequest {
	return BootstrapRequest{
		Email:       "  Operator@Example.COM  ",
		DisplayName: "  Operator  ",
		Password:    []byte(sentinelPassword),
		NowMS:       1_700_000_000_000,
	}
}

func mustPrepare(t *testing.T) BootstrapWrite {
	t.Helper()
	w, err := PrepareBootstrap(validRequest())
	if err != nil {
		t.Fatalf("PrepareBootstrap: %v", err)
	}
	return w
}

// TestPrepareBootstrapNormalizesIdentity pins the values a storage layer
// will write: the email keeps the operator's capitalization for display and
// gains a lowercased lookup key, the display name is trimmed but otherwise
// left alone, and the caller's clock is carried through unchanged.
func TestPrepareBootstrapNormalizesIdentity(t *testing.T) {
	w := mustPrepare(t)

	if w.UserID == "" {
		t.Error("PrepareBootstrap minted no UserID")
	}
	if _, err := auth.ParseUserID(string(w.UserID)); err != nil {
		t.Errorf("UserID %q is not a parseable account id: %v", w.UserID, err)
	}
	if w.EventID == "" {
		t.Error("PrepareBootstrap minted no EventID")
	}
	if w.EventID == string(w.UserID) {
		t.Error("the audit event reused the account id as its own identifier")
	}
	// NormalizeEmail trims for display and additionally lowercases for the key.
	if w.Email.Display != "Operator@Example.COM" {
		t.Errorf("Email.Display = %q, want the trimmed display form", w.Email.Display)
	}
	if w.Email.Key != "operator@example.com" {
		t.Errorf("Email.Key = %q, want the lowercased lookup form", w.Email.Key)
	}
	if w.DisplayName != "Operator" {
		t.Errorf("DisplayName = %q, want the trimmed label", w.DisplayName)
	}
	if w.NowMS != 1_700_000_000_000 {
		t.Errorf("NowMS = %d, want the caller's clock unchanged", w.NowMS)
	}
}

// TestPrepareBootstrapHashesTheCredential is the reason this package can be
// tested without a database at all: hashing is policy-layer work that
// finishes before any storage layer is involved.
func TestPrepareBootstrapHashesTheCredential(t *testing.T) {
	w := mustPrepare(t)

	if strings.Contains(string(w.Hash), sentinelPassword) {
		t.Fatal("the encoded hash contains the plaintext password")
	}
	if _, err := auth.VerifyPassword([]byte(sentinelPassword), &w.Hash); err != nil {
		t.Fatalf("prepared credential does not verify the bootstrap password: %v", err)
	}
	if _, err := auth.VerifyPassword([]byte("wrong-password"), &w.Hash); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("wrong password verify error = %v, want ErrInvalidCredentials", err)
	}
}

// TestBootstrapWriteCarriesNoPasswordBytes is the structural half of "the
// password is hashed before the transaction opens".
//
// The storage layer is handed a BootstrapWrite and nothing else. If that
// type ever regained a password field, a future transaction could hash
// inside itself -- holding SQLite's write lock for the tens of milliseconds
// and 64 MiB Argon2id deliberately costs, and turning every concurrent
// contender's clean ErrAlreadyBootstrapped into a busy timeout. With no
// password bytes to hash, that mistake is not expressible.
func TestBootstrapWriteCarriesNoPasswordBytes(t *testing.T) {
	typ := reflect.TypeOf(BootstrapWrite{})
	for i := range typ.NumField() {
		field := typ.Field(i)
		if strings.Contains(strings.ToLower(field.Name), "password") {
			t.Errorf("BootstrapWrite.%s: the durable-ready write must carry no password", field.Name)
		}
		if field.Type.Kind() == reflect.Slice && field.Type.Elem().Kind() == reflect.Uint8 {
			t.Errorf("BootstrapWrite.%s is a byte slice: raw credential bytes must not reach the write path", field.Name)
		}
	}
}

// TestBootstrapWriteResultDisclosesOnlyIdAndStatus pins the success shape
// `flip accounts bootstrap` prints.
func TestBootstrapWriteResultDisclosesOnlyIdAndStatus(t *testing.T) {
	w := mustPrepare(t)
	got := w.Result()
	if got.UserID != w.UserID {
		t.Errorf("Result().UserID = %q, want %q", got.UserID, w.UserID)
	}
	if got.SetupStatus != SetupStatusCompleted {
		t.Errorf("Result().SetupStatus = %q, want %q", got.SetupStatus, SetupStatusCompleted)
	}
	if n := reflect.TypeOf(BootstrapResult{}).NumField(); n != 2 {
		t.Errorf("BootstrapResult has %d fields, want exactly UserID and SetupStatus", n)
	}
}

func TestPrepareBootstrapRejectsInvalidInput(t *testing.T) {
	cases := map[string]struct {
		mutate func(*BootstrapRequest)
		want   string
		is     func(error) bool
	}{
		"empty email": {
			func(r *BootstrapRequest) { r.Email = "   " },
			"*auth.InvalidEmailError",
			func(err error) bool { var t *auth.InvalidEmailError; return errors.As(err, &t) },
		},
		"malformed email": {
			func(r *BootstrapRequest) { r.Email = "not-an-email" },
			"*auth.InvalidEmailError",
			func(err error) bool { var t *auth.InvalidEmailError; return errors.As(err, &t) },
		},
		"empty display name": {
			func(r *BootstrapRequest) { r.DisplayName = "  " },
			"*accounts.InvalidDisplayNameError",
			func(err error) bool { var t *InvalidDisplayNameError; return errors.As(err, &t) },
		},
		"long display name": {
			func(r *BootstrapRequest) { r.DisplayName = strings.Repeat("n", MaxDisplayNameBytes+1) },
			"*accounts.InvalidDisplayNameError",
			func(err error) bool { var t *InvalidDisplayNameError; return errors.As(err, &t) },
		},
		"empty password": {
			func(r *BootstrapRequest) { r.Password = nil },
			"*accounts.InvalidPasswordError",
			func(err error) bool { var t *InvalidPasswordError; return errors.As(err, &t) },
		},
		"oversized password": {
			func(r *BootstrapRequest) { r.Password = make([]byte, auth.MaxPasswordBytes+1) },
			"*auth.PasswordTooLargeError",
			func(err error) bool { var t *auth.PasswordTooLargeError; return errors.As(err, &t) },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := validRequest()
			tc.mutate(&req)
			w, err := PrepareBootstrap(req)
			if err == nil {
				t.Fatal("expected an error")
			}
			if !tc.is(err) {
				t.Fatalf("error = %#v, want a %s", err, tc.want)
			}
			if w != (BootstrapWrite{}) {
				t.Errorf("rejected request still produced a write: %+v", w)
			}
			assertRedacted(t, err.Error())
		})
	}
}

// TestPrepareBootstrapReportsEntropyFailureWithoutLeakingIt covers the one
// path newRandomUUID exists to make reachable: the operating system refusing
// to supply random bytes for the audit event's identifier.
func TestPrepareBootstrapReportsEntropyFailureWithoutLeakingIt(t *testing.T) {
	t.Cleanup(func() { newRandomUUID = uuid.NewRandom })
	newRandomUUID = func() (uuid.UUID, error) {
		return uuid.UUID{}, errors.New("/dev/urandom: no entropy available")
	}

	w, err := PrepareBootstrap(validRequest())
	var generation *IdentifierGenerationError
	if !errors.As(err, &generation) {
		t.Fatalf("error = %#v, want an *IdentifierGenerationError", err)
	}
	if strings.Contains(err.Error(), "urandom") {
		t.Errorf("error text %q leaks the entropy source's own message", err)
	}
	if w != (BootstrapWrite{}) {
		t.Errorf("entropy failure still produced a write: %+v", w)
	}
	assertRedacted(t, err.Error())
}

func TestNewIdentifierMintsDistinctValues(t *testing.T) {
	first, err := newIdentifier()
	if err != nil {
		t.Fatalf("newIdentifier: %v", err)
	}
	second, err := newIdentifier()
	if err != nil {
		t.Fatalf("newIdentifier: %v", err)
	}
	if first == second {
		t.Errorf("newIdentifier returned %q twice", first)
	}
	if _, err := uuid.Parse(first); err != nil {
		t.Errorf("newIdentifier returned %q, which is not a UUID: %v", first, err)
	}
}

// assertRedacted holds this package to its doc comment: an error an operator
// sees names the failing operation and nothing else.
func assertRedacted(t *testing.T, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, forbidden := range []string{
		sentinelPassword, "operator@example.com", "argon2id",
		"insert", "select", "sqlite", "constraint", "bootstrap_state", "users(",
	} {
		if strings.Contains(lower, strings.ToLower(forbidden)) {
			t.Errorf("error text %q leaks %q", text, forbidden)
		}
	}
}
