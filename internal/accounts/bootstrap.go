package accounts

import (
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// MaxDisplayNameBytes bounds the operator's chosen label. Display names are
// not usernames and are not unique (schema.md step 01); the bound exists so
// one unbounded argument cannot write an arbitrarily large row, not to
// enforce any naming policy.
const MaxDisplayNameBytes = 128

// SetupStatusCompleted is the only setup status a bootstrap ever reports. It
// exists as a named constant because it is part of the command's success
// output shape, which e2e asserts on.
const SetupStatusCompleted = "completed"

// BootstrapRequest is the operator-supplied input to a bootstrap. Password is
// raw bytes read from stdin, never a string parsed out of a command line --
// see cmd/flip's accounts command for why the CLI has no password argument.
type BootstrapRequest struct {
	Email       string
	DisplayName string
	Password    []byte
	// NowMS is the wall clock in Unix milliseconds, supplied by the caller
	// rather than read here, so this package stays testable without the
	// environment (see internal/clock's package doc).
	NowMS int64
}

// BootstrapResult is everything a successful bootstrap discloses: the new
// administrator's id and the setup status. Nothing about the credential --
// not the hash, not its parameters, not its salt -- is reachable from here,
// so a caller cannot print what it cannot hold.
type BootstrapResult struct {
	UserID      auth.UserID
	SetupStatus string
}

// BootstrapWrite is one initial administrator, already validated,
// normalized, hashed and minted, ready for internal/journal to write.
//
// It carries NO PASSWORD BYTES, and that absence is the point: the storage
// layer handed one of these has nothing left to hash, so the Argon2id cost
// cannot end up inside the transaction that holds SQLite's write lock. See
// this package's doc comment.
type BootstrapWrite struct {
	UserID      auth.UserID
	Email       auth.NormalizedEmail
	DisplayName string
	Hash        auth.EncodedHash
	// EventID is the security_events primary key for the audit row the
	// bootstrap transaction writes alongside the account.
	EventID string
	NowMS   int64
}

// Result is what a caller is told once w has been durably written. It exists
// here, beside BootstrapWrite, so the success shape stays this package's to
// define even though the storage layer is the one that returns it.
func (w BootstrapWrite) Result() BootstrapResult {
	return BootstrapResult{UserID: w.UserID, SetupStatus: SetupStatusCompleted}
}

// PrepareBootstrap turns an operator's request into a durable-ready
// BootstrapWrite: it normalizes the email and display name, refuses an empty
// password, hashes the password, and mints the account and audit-event
// identifiers. Everything that can be rejected is rejected here, before any
// storage layer opens anything.
//
// The password is hashed HERE rather than at the write, deliberately -- see
// this package's doc comment for why the Argon2id cost must not be inside a
// transaction.
func PrepareBootstrap(req BootstrapRequest) (BootstrapWrite, error) {
	email, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		return BootstrapWrite{}, err
	}
	displayName, err := normalizeDisplayName(req.DisplayName)
	if err != nil {
		return BootstrapWrite{}, err
	}
	if len(req.Password) == 0 {
		return BootstrapWrite{}, &InvalidPasswordError{}
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		return BootstrapWrite{}, err
	}

	userID, err := auth.NewUserID()
	if err != nil {
		return BootstrapWrite{}, err
	}
	eventID, err := newIdentifier()
	if err != nil {
		return BootstrapWrite{}, err
	}
	return BootstrapWrite{
		UserID:      userID,
		Email:       email,
		DisplayName: displayName,
		Hash:        hash,
		EventID:     eventID,
		NowMS:       req.NowMS,
	}, nil
}

// normalizeDisplayName applies the display-name label policy: trim
// surrounding whitespace, require something left, and bound the result.
// Unlike an email it is neither lowercased nor unique -- it is a label the
// operator chose for themselves, not an identifier anything looks up by.
func normalizeDisplayName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &InvalidDisplayNameError{Reason: InvalidDisplayNameReasonEmpty}
	}
	if len(trimmed) > MaxDisplayNameBytes {
		return "", &InvalidDisplayNameError{Reason: InvalidDisplayNameReasonTooLong}
	}
	return trimmed, nil
}
