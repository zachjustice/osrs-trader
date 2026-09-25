package auth

import (
	"errors"
	"fmt"
)

// InvalidEmailReason is the closed set of reasons NormalizeEmail rejects an
// address. Callers can branch on these values without parsing error text.
type InvalidEmailReason string

const (
	InvalidEmailReasonEmpty     InvalidEmailReason = "empty"
	InvalidEmailReasonMalformed InvalidEmailReason = "malformed"
	InvalidEmailReasonTooLong   InvalidEmailReason = "too-long"
)

// InvalidEmailError reports why a candidate address failed NormalizeEmail's
// format policy. Reason is a stable typed value, never a wrapped regexp or
// standard-library error string.
type InvalidEmailError struct {
	Reason InvalidEmailReason
}

func (e *InvalidEmailError) Error() string {
	return fmt.Sprintf("auth: invalid email: %s", e.Reason)
}

// InvalidUserIDReason is the closed set of reasons ParseUserID rejects a
// typed account id. Callers branch on these values rather than on message
// text.
type InvalidUserIDReason string

const (
	InvalidUserIDReasonEmpty     InvalidUserIDReason = "empty"
	InvalidUserIDReasonMalformed InvalidUserIDReason = "malformed"
)

// InvalidUserIDError reports why a typed account id failed ParseUserID. It
// carries no part of the offending value: an id is not a secret, but error
// text ends up in logs, and echoing arbitrary operator input into them is a
// habit worth not having.
type InvalidUserIDError struct {
	Reason InvalidUserIDReason
}

func (e *InvalidUserIDError) Error() string {
	return fmt.Sprintf("auth: invalid account id: %s", e.Reason)
}

// UserIDGenerationError reports that the system could not obtain random bytes
// for a new user identifier. It intentionally does not expose the entropy
// source's error text to callers.
type UserIDGenerationError struct{}

func (e *UserIDGenerationError) Error() string {
	return "auth: cannot generate user id"
}

// PasswordTooLargeError is returned by HashPassword/VerifyPassword when a
// candidate password exceeds MaxPasswordBytes -- see MaxPasswordBytes' doc
// comment for why this bound exists.
type PasswordTooLargeError struct {
	Bytes int
}

func (e *PasswordTooLargeError) Error() string {
	return fmt.Sprintf("auth: password is %d bytes, exceeds the %d byte bound", e.Bytes, MaxPasswordBytes)
}

// InvalidPasswordReason is the closed set of reasons ValidatePassword refuses
// a chosen password. Callers branch on these values rather than on error text
// -- an HTTP caller maps each to its own response detail.
type InvalidPasswordReason string

const (
	InvalidPasswordReasonTooShort InvalidPasswordReason = "too-short"
	InvalidPasswordReasonTooLong  InvalidPasswordReason = "too-long"
	// InvalidPasswordReasonTooLarge is the byte bound rather than the
	// character bound -- see ValidatePassword for when the two can differ.
	InvalidPasswordReasonTooLarge InvalidPasswordReason = "too-large"
)

// InvalidPasswordError reports why a chosen password failed
// ValidatePassword's policy. Like every other error in this package it
// carries the reason and no part of the candidate value: this one is a
// secret, and error text reaches logs.
type InvalidPasswordError struct {
	Reason InvalidPasswordReason
}

func (e *InvalidPasswordError) Error() string {
	return fmt.Sprintf("auth: invalid password: %s", e.Reason)
}

// PasswordSaltError reports that the system could not obtain random bytes for
// a new password salt. It intentionally does not expose the entropy source's
// error text to callers.
type PasswordSaltError struct{}

func (e *PasswordSaltError) Error() string {
	return "auth: cannot generate password salt"
}

// UnsupportedEncodingError is returned when a stored EncodedHash isn't a
// value this package's own encode produced -- corrupted, hand-edited, or
// from a different scheme entirely. Surfacing this as its own typed error,
// rather than a wrapped strconv/base64 decode error, keeps callers from
// having to parse crypto-library error text to tell "the stored row is
// unreadable" apart from "the password was wrong" (ErrInvalidCredentials).
// It deliberately retains no part of the stored encoding because salts and
// password verifiers must not be exposed through ordinary error logging.
type UnsupportedEncodingError struct{}

func (e *UnsupportedEncodingError) Error() string {
	return "auth: unsupported password hash encoding"
}

// ErrInvalidCredentials is VerifyPassword's single failure result for both
// a wrong password against a known identity and any attempt against an
// unknown one. See VerifyPassword's doc comment for why those two cases
// must be indistinguishable to every caller, always -- collapsing them to
// one sentinel here, rather than leaving the distinction to be reconciled
// by each call site, is what makes that guarantee hold by construction.
var ErrInvalidCredentials = errors.New("auth: invalid credentials")

// ErrPasswordHashBusy means every reviewed Argon2id work slot is occupied.
// Callers should treat it as a transient service-capacity failure and retry
// later; the rejected operation did not begin password hashing.
var ErrPasswordHashBusy = errors.New("auth: password hashing capacity exhausted")
