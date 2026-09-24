// Package accounts owns what an operator SUPPLIES when creating an account,
// and what a caller may later change about their own account through a
// self-service route -- today, a post-registration display-name update --
// plus what they are told when any of it is wrong: what a bootstrap request
// must contain, what a display name may be at creation and afterward, what
// a new row identifier looks like, and the typed refusals for each. It
// holds no SQL and no database handle, so every rule here is testable
// without a database.
//
// The two moments a display name is validated -- PrepareBootstrap's
// normalizeDisplayName and ValidateProfileDisplayName -- are deliberately
// separate rules rather than one shared function: an operator's bootstrap
// input and a caller's later self-service change are different product
// surfaces with different bounds (bytes vs. characters, no control-character
// check vs. one), and this package owning both is what lets them diverge
// without either becoming the other's special case.
//
// It does NOT own the fixed vocabulary of the rows themselves. The initial
// administrator's role and status, the audit event's type and outcome, and
// the closed allowlist of what that event's metadata may contain are
// constants beside the INSERT that writes them, in internal/journal: they
// are never caller-supplied, so putting them next to the columns they fill
// is what keeps "nothing else can arrive here" checkable by reading one
// statement.
//
// The durable half lives in internal/journal, which owns every query against
// journal.db including the identity tables (users, password_credentials,
// security_events, bootstrap_state) its v7 migration creates (see
// plans/userlogin/contracts/schema.md step 01). A caller bootstraps through
// journal's unscoped Accounts repository, handing it the BootstrapRequest
// this package defines; PrepareBootstrap is the seam between the two halves.
//
// That seam is also where the password gets hashed, and it is deliberately
// on THIS side of it. Argon2id at internal/auth's profile costs tens of
// milliseconds and 64 MiB; a storage layer that hashed inside its own
// transaction would hold SQLite's write lock across that cost and turn every
// concurrent contender's wait into a busy timeout. PrepareBootstrap returns
// an already-hashed BootstrapWrite carrying no password bytes at all, so the
// transaction has nothing left to hash.
//
// The split from internal/auth is deliberate too. auth is the cryptography
// and the typed identity concepts; this package is the account-creation
// policy composed from them.
//
// Every error this package returns is typed and REDACTED: no SQL text, no
// driver message, no email address, and no credential material ever reaches
// a caller's error string. Bootstrap is an operator-facing command whose
// output lands in terminals, shell history, and logs, and the diagnostic
// value of a wrapped driver error does not outweigh a personal value leaking
// into all three. Errors therefore name the failing operation and nothing
// else. internal/journal's identity write paths keep the same contract, and
// keep the `accounts:` prefix, because the prefix names this AGGREGATE
// rather than the package a line of code happens to sit in.
package accounts

import "github.com/google/uuid"

// newRandomUUID is a test seam for the operating system entropy failure path.
var newRandomUUID = uuid.NewRandom

// newIdentifier mints a random UUID text identifier for a row whose primary
// key is not a user id (security_events.event_id today). Entropy failures
// become a typed domain error rather than a panic through uuid.NewString's
// must-succeed API -- the same treatment auth.NewUserID gives user ids.
func newIdentifier() (string, error) {
	id, err := newRandomUUID()
	if err != nil {
		return "", &IdentifierGenerationError{}
	}
	return id.String(), nil
}
