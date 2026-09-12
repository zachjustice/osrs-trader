// Package accounts owns the durable account-identity write paths against
// journal.db: the transactional composition of internal/auth's credential
// primitives with the users/password_credentials/security_events/
// bootstrap_state tables internal/journal's v7 migration creates (see
// plans/userlogin/contracts/schema.md step 01).
//
// The split from internal/auth is deliberate and load-bearing. auth is
// database-independent: it knows how to hash a password and what a typed
// identity is, and can be reasoned about without a database at all. This
// package is where those primitives meet the operator record, which means
// it is also where atomicity, exactly-once transitions, and audit writes
// live. Nothing here reaches into scoring, market data, or the rebuildable
// market.db; the only storage it touches is the journal pool its callers
// hand it (journal.Journal.DB()).
//
// Every error this package returns is typed and REDACTED: no SQL text, no
// driver message, no email address, and no credential material ever reaches
// a caller's error string. Bootstrap is an operator-facing command whose
// output lands in terminals, shell history, and logs, and the diagnostic
// value of a wrapped driver error does not outweigh a personal value leaking
// into all three. Errors therefore name the failing operation and nothing
// else.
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
