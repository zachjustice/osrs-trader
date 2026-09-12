// Package auth is the identity and credential foundation the account work
// in plans/userlogin/ builds on: typed identity/error concepts and Argon2id
// password hashing, with no CLI command, repository write path, or HTTP
// surface of its own yet (those are built on top of this package by the
// tickets that need them; see plans/userlogin/contracts/schema.md step 01
// and plans/userlogin/README.md).
//
// This package is deliberately isolated from internal/store's rebuildable
// market.db and from the scoring/evaluate code: it knows nothing about
// items, prices, or runs, only about who an operator is and how their
// password is proven. It also does not touch internal/journal or any
// database handle directly -- its functions and package-level types are
// database-independent, so they can be tested (and reasoned about) without
// a database at all. The repository layer that composes these primitives
// transactionally against journal.db's users/password_credentials tables
// is a later, separately testable increment.
package auth

import "github.com/google/uuid"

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
