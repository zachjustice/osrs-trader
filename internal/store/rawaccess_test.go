package store

import (
	"testing"

	"github.com/zachjustice/osrs-trader/internal/dbboundary"
)

// TestStoreExposesNoRawDatabaseAccess holds the market cache to the same
// rule as the journal: a package that owns a database owns every query
// against it.
//
// market.db is disposable where journal.db is not, so the stake here is not
// an operator's records -- it is the schema having one author. Store is the
// only writer of five_minute and the only place that knows coverage is
// DERIVED from it rather than tracked in a table of its own (see this
// package's doc comment). A second package holding the pool could add the
// bookkeeping table that design deliberately excludes, or read coverage in
// a way that drifts from how collection writes it, and neither would show
// up as a change to this package.
//
// Store satisfies the rule today by accident rather than by design: it is a
// plain struct with an exported DBPath beside an unexported pool, so the
// realistic regression is an exported db field or a convenience accessor
// added for a test. The walk covers exported fields as well as methods, so
// both fail here.
func TestStoreExposesNoRawDatabaseAccess(t *testing.T) {
	dbboundary.AssertNoRawAccess(t, (*Store)(nil), storeInvariant)
}

// storeInvariant is the sentence the test above protects, quoted back on
// failure so the failure explains itself to somebody who has never read
// this file.
const storeInvariant = "every query against market.db lives in internal/store: " +
	"no exported surface of this package may hand a caller a database handle of its own"
