// Package auth is the identity and credential foundation the account work
// in plans/userlogin/ builds on: typed identity/error concepts and Argon2id
// password hashing, purpose-scoped single-use Account-action credentials,
// and the PKCE-code and Plugin credential vocabulary (AuthorizationCode and
// PluginAccessToken; see authorization_code.go and plugin_token.go), with no
// CLI command, repository write path, or HTTP surface of its own (those are built on top of this package
// by the tickets that need them; see
// plans/userlogin/contracts/schema.md steps 01, 04 and 05 and
// plans/userlogin/README.md).
//
// The credential scope is therefore no longer only Account actions. What
// every credential here does share is the secret/digest boundary: the
// plaintext lives only in the caller that issued it, internal/journal stores
// only what Hash returns, and each type refuses to render its plaintext
// through String, GoString, and MarshalText. plugin_token.go's file comment
// records why a plain SHA-256 digest is the right one for these 256-bit
// secrets.
//
// One intentional divergence: a Plugin refresh rotation's issued pair must be
// recoverable for 24 hours (ADR 0012, issue #233), so plugin_recovery.go seals
// it with AES-256-GCM under a versioned deployment key read from a file
// outside the journal (RecoveryKeyFile) mixed with the consumed credential and
// request ID, neither of which is stored. That ciphertext is the only
// recoverable credential material internal/journal holds.
//
// Password hashing intentionally uses cheap, distinct Argon2id profiles in
// every go test binary, selected once at package initialization via
// testing.Testing(). This keeps memory traffic affordable under the race
// detector while preserving legacy/current detection and the fixed verification
// schedule. Binaries built with go build retain production costs; this package's
// tests explicitly select the production table to pin those parameters.
//
// This package is deliberately isolated from internal/store's rebuildable
// market.db and from the scoring/evaluate code: it knows nothing about
// items, prices, or runs, only about who an operator is, how their password is
// proven, and what a single-use action credential can authorize. It also does
// not touch internal/journal or any database handle directly -- its functions
// and package-level types are database-independent, so they can be tested
// (and reasoned about) without a database at all. internal/accounts composes
// these primitives into account-creation policy -- also without a database --
// and internal/journal is where the resulting writes meet journal.db's
// users/password_credentials and account_actions tables, transactionally.
package auth

import (
	"strings"

	"github.com/google/uuid"
)

// UserID is a users.user_id value: a random UUID string, never a
// database-generated integer -- see plans/userlogin/contracts/schema.md
// step 01, "Target identity keys are random UUID text ... to preserve
// meaningful operator facts" and to avoid leaking account creation order
// or count the way a sequential integer id would.
type UserID string

// newRandomUUID is a test seam for the operating system entropy failure path.
var newRandomUUID = uuid.NewRandom

// NewUserID mints a fresh random UserID (a UUIDv4, textually). Entropy-source
// details are translated to a typed domain error rather than exposed or
// allowed to panic through uuid.NewString's must-succeed API.
func NewUserID() (UserID, error) {
	id, err := newRandomUUID()
	if err != nil {
		return "", &UserIDGenerationError{}
	}
	return UserID(id.String()), nil
}

// ParseUserID validates an account id somebody TYPED -- a `--user` flag, a
// path parameter -- and returns it in the canonical form the users table
// stores.
//
// It exists so a command can tell "you mistyped an id" apart from "no such
// account", which are different problems with different fixes, and so that
// neither one reaches the database as a lookup for a value that could not
// possibly be there. Surrounding whitespace is stripped (shells and
// copy-paste add it) and the hex is lowercased to the canonical UUID
// spelling; nothing else about the value is rewritten.
func ParseUserID(raw string) (UserID, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &InvalidUserIDError{Reason: InvalidUserIDReasonEmpty}
	}
	parsed, err := uuid.Parse(trimmed)
	if err != nil || !strings.EqualFold(parsed.String(), trimmed) {
		// uuid.Parse also accepts braced and urn: spellings; requiring the
		// canonical rendering back means only the form this system actually
		// mints is accepted, rather than several aliases for one account.
		return "", &InvalidUserIDError{Reason: InvalidUserIDReasonMalformed}
	}
	return UserID(parsed.String()), nil
}

// Role is users.role: what an authenticated Principal is allowed to do,
// independent of Status (whether the account may authenticate at all).
type Role string

const (
	RoleUser  Role = "user"
	RoleAdmin Role = "admin"
)

// Status is users.status: whether the account may currently authenticate.
// It is orthogonal to Role -- a disabled admin is still an admin, just one
// nothing should let sign in.
type Status string

const (
	StatusPending     Status = "pending"
	StatusActive      Status = "active"
	StatusDeactivated Status = "deactivated"
	StatusDisabled    Status = "disabled"
)

// Principal is the authenticated identity behind a request, once a login
// surface exists to produce one. It is deliberately narrower than a full
// users row: authorization checks need an id and a role, not email,
// display name, or timestamps, and keeping it narrow means a Principal can
// be threaded through request context without also threading personal
// data that has no business being there.
type Principal struct {
	UserID UserID
	Role   Role
}
