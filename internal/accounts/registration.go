package accounts

// registration.go is the self-service half of this aggregate: what
// POST /api/auth/register accepts, and in what order it is
// turned into something internal/journal can durably write.
//
// It is deliberately TWO steps rather than one validate-and-hash call, and
// the split is where the Argon2id cost sits relative to the abuse budget.
// ValidateRegistration applies every shared policy and costs nothing; the
// caller then takes its send budget keyed by the normalized address the
// validation produced, and only a request that cleared that budget reaches
// Prepare, which hashes. One combined call would make every
// refused submission pay tens of milliseconds and 64 MiB before the limiter
// ever looked at it -- an amplifier, not a policy.
//
// Nothing here decides whether the submitted address is already registered.
// That question is answerable only inside the transaction that would create
// the Account, and the answer must never reach the response (registration
// returns the same 202 Message for a new or an existing valid address), so
// this package does not learn it at all.

import (
	"errors"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// SignupResendWindow runs from each registration, independent of link expiry.
const SignupResendWindow = 7 * 24 * time.Hour

// RegistrationRequest is one submitted registration, exactly as it arrived:
// three strings, none of them normalized, validated, or trusted.
//
// Password is a string rather than []byte because that is what a JSON body
// carries and because it must reach the hash byte for byte -- see
// ValidateRegistration on why nothing here edits it.
type RegistrationRequest struct {
	Email       string
	Password    string
	DisplayName string
}

// ValidatedRegistration is a registration that has passed every shared
// policy, with its identity normalized and its password still unhashed.
//
// It exists as its own type so a caller cannot accidentally skip validation
// on the way to Prepare: the password is unexported and there is no literal
// spelling of a non-zero value outside this package, so the only
// ValidatedRegistration a caller can hold is one ValidateRegistration
// returned.
type ValidatedRegistration struct {
	// Email is the normalized identity. Key is what the storage layer looks
	// the Account up by and what the caller's send budget is keyed by;
	// Display is what an outgoing verification message is addressed to.
	Email auth.NormalizedEmail
	// DisplayName is the trimmed, bounded, control-character-free label.
	DisplayName string
	// password is the submitted secret, byte for byte, held only until
	// Prepare hashes it. Unexported so it cannot be logged through a %+v of
	// this struct or serialized by an encoder.
	password string
}

// RegistrationWrite is one pending Account, already validated, normalized,
// hashed and minted, ready for internal/journal to write.
//
// It carries NO PASSWORD BYTES: the storage layer handed one of these has
// nothing left to hash, so the Argon2id cost cannot end up inside the
// transaction that holds SQLite's write lock.
//
// It carries no security-event identifier either. A registration commits one
// of two different events depending on state only the transaction can
// observe -- a new Account was created, or an existing pending one was sent
// a fresh verification -- so the id is minted beside the event that is
// actually written rather than guessed here.
type RegistrationWrite struct {
	ResendKey   auth.ActionTokenHash
	UserID      auth.UserID
	Email       auth.NormalizedEmail
	DisplayName string
	Hash        auth.EncodedHash
	NowMS       int64
}

// ErrRegistrationNotValidated is Prepare's refusal of a zero
// ValidatedRegistration: a value nobody validated carries no identity at
// all, and hashing one would mint an Account with an empty address. It names
// a caller bug rather than a submitter's mistake.
var ErrRegistrationNotValidated = errors.New("accounts: registration has not been validated")

// ErrRegistrationTimeOutOfRange refuses a negative clock reading before it
// reaches the schema's own CHECK, exactly as journal.ErrActionTimeOutOfRange
// does for an action: every journal timestamp is Unix milliseconds, and a
// negative one is a caller passing something that is not a clock reading.
var ErrRegistrationTimeOutOfRange = errors.New("accounts: registration time must be a non-negative unix millisecond value")

// ValidateRegistration applies the three shared policies a registration must
// satisfy -- auth.NormalizeEmail's address format,
// auth.ValidatePassword's chosen-password rule, and
// ValidateProfileDisplayName's label rule -- and returns the normalized
// identity.
//
// All three are the SAME functions the other endpoints use, not copies of
// their bounds: each rule holds once for every endpoint that applies it, so
// registration enforcing its own numbers would be the place they drift.
// Notably the display-name rule is ValidateProfileDisplayName's 1-80
// characters, because a person registering through the API is choosing the
// same self-service label PUT /api/me/profile lets them change afterwards --
// it would be strange for the name they registered with to be one the
// profile endpoint then refuses.
//
// The password is neither trimmed, case-folded, nor re-encoded. Surrounding
// spaces are content, since passwords permit spaces and paste, and a value
// edited here would be a credential its owner cannot retype.
//
// Errors are the shared typed ones, returned in a fixed order (address,
// password, label) so a caller's response for a body with two problems is
// deterministic. Each names only what the submitter just typed about
// themselves, which is why a route may explain them: none of them says
// anything about any stored Account.
func ValidateRegistration(req RegistrationRequest) (ValidatedRegistration, error) {
	email, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		return ValidatedRegistration{}, err
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		return ValidatedRegistration{}, err
	}
	displayName, err := ValidateProfileDisplayName(req.DisplayName)
	if err != nil {
		return ValidatedRegistration{}, err
	}
	return ValidatedRegistration{Email: email, DisplayName: displayName, password: req.Password}, nil
}

// Prepare hashes the validated password and mints the Account id, producing
// the durable-ready RegistrationWrite. nowMS is the caller's clock, as Unix
// milliseconds, so this package stays testable without the environment (see
// internal/clock's package doc).
//
// It is safe to call on the same ValidatedRegistration more than once and
// deliberately produces a DIFFERENT Account id and a different hash each
// time: the salt is per-credential, and an id is minted per attempt. Nothing
// depends on the two calls agreeing, and a caller that retried would be
// creating a different Account.
func (v ValidatedRegistration) Prepare(nowMS int64) (RegistrationWrite, error) {
	if v.Email.Key == "" {
		return RegistrationWrite{}, ErrRegistrationNotValidated
	}
	if nowMS < 0 {
		return RegistrationWrite{}, ErrRegistrationTimeOutOfRange
	}
	hash, err := auth.HashPassword([]byte(v.password))
	if err != nil {
		return RegistrationWrite{}, err
	}
	userID, err := auth.NewUserID()
	if err != nil {
		return RegistrationWrite{}, err
	}
	return RegistrationWrite{
		UserID:      userID,
		Email:       v.Email,
		DisplayName: v.DisplayName,
		Hash:        hash,
		NowMS:       nowMS,
	}, nil
}
