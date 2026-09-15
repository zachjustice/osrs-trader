package journal

import (
	"reflect"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/dbboundary"
)

// journalInvariant is the sentence every test in this file protects, quoted
// back on failure so the failure explains itself to somebody who has never
// read this file.
const journalInvariant = "every query against journal.db lives in internal/journal: " +
	"no exported surface of this package may hand a caller a database handle of its own"

// TestScopedRepositoryExposesNoRawDatabaseAccess guards the property that
// makes "there is no unscoped query to write" true rather than merely
// intended.
//
// UserJournal is what handlers and commands hold to reach PERSONAL rows. If
// it ever hands one of them the connection pool, every guarantee in this
// package's doc comment becomes a convention: the caller can write whatever
// SQL it likes, against whatever owner it likes, and nothing in the type
// system notices. Offer and override persistence lives in this package
// behind Account-bound repositories, so callers have no reason to reach the
// pool.
//
// The walk is transitive, which is what makes it a proof rather than a spot
// check: UserJournal hands out Offers and Overrides, so a pool reachable
// through one of THEM is a pool reachable from every handler that holds a
// UserJournal.
func TestScopedRepositoryExposesNoRawDatabaseAccess(t *testing.T) {
	assertNoRawDatabaseAccess(t, reflect.TypeOf((*UserJournal)(nil)))
}

// TestJournalExposesNoRawDatabaseAccess extends the same guard to the
// UNSCOPED handle, which is what makes "every query against journal.db
// lives in this package" mechanical rather than conventional.
//
// Journal used to hand out its connection pool for the callers that operate
// on the whole file rather than on one Account's records -- the identity
// tables having no Account to scope by. Those queries live here now, behind
// Accounts, so there is nothing left for a raw handle to be needed FOR, and
// no way for a second package to start composing SQL against tables this
// one owns the schema for. Accounts is reached through Journal, so the same
// walk covers it.
func TestJournalExposesNoRawDatabaseAccess(t *testing.T) {
	assertNoRawDatabaseAccess(t, reflect.TypeOf((*Journal)(nil)))
}

func assertNoRawDatabaseAccess(t *testing.T, root reflect.Type) {
	t.Helper()
	for _, v := range dbboundary.Violations(root) {
		t.Errorf("%s\n\tthis breaks the invariant that %s", v, journalInvariant)
	}
}
