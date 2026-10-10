// Package accounts owns what a person SUPPLIES when registering an account,
// and what a caller may later change about their own account through a
// self-service route -- today, a post-registration display-name update --
// plus what they are told when any of it is wrong: what a registration
// request must contain, what a display name may be at creation and
// afterward, and the typed refusals for each. It holds no SQL and no
// database handle, so every rule here is testable without a database.
//
// It does NOT own the fixed vocabulary of the rows themselves. A new
// Account's role and status, the audit event's type and outcome, and the
// closed allowlist of what that event's metadata may contain are constants
// beside the INSERT that writes them, in internal/journal: they are never
// caller-supplied, so putting them next to the columns they fill is what
// keeps "nothing else can arrive here" checkable by reading one statement.
//
// The durable half lives in internal/journal, which owns every query against
// journal.db including the identity tables its v7 migration creates (see
// plans/userlogin/contracts/schema.md step 01). A caller registers through
// journal's unscoped Accounts repository, handing it the RegistrationWrite
// this package prepares; that type is the seam between the two halves.
//
// That seam is also where the password gets hashed, and it is deliberately
// on THIS side of it. Argon2id at internal/auth's profile costs tens of
// milliseconds and 64 MiB; a storage layer that hashed inside its own
// transaction would hold SQLite's write lock across that cost and turn every
// concurrent contender's wait into a busy timeout. Prepare returns an
// already-hashed RegistrationWrite carrying no password bytes at all, so the
// transaction has nothing left to hash.
//
// The split from internal/auth is deliberate too. auth is the cryptography
// and the typed identity concepts; this package is the account-creation
// policy composed from them.
//
// Every error this package returns is typed and REDACTED: no SQL text, no
// driver message, no email address, and no credential material ever reaches
// a caller's error string. Errors name the failing operation and nothing
// else. internal/journal's identity write paths keep the same contract, and
// keep the `accounts:` prefix, because the prefix names this AGGREGATE
// rather than the package a line of code happens to sit in.
package accounts
