package offers

import (
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// This file is the ownership half of this package's tests. The rest of the
// suite asks what a store DOES; these ask whose rows it did it to.
//
// The distinction matters because journal.db is shared and the identifiers
// in it are not ours. An offer uuid, an observation event id and a per-offer
// sequence number are all assigned by the RuneLite plugin, which numbers one
// operator's session with no knowledge of anyone else's -- so two Accounts
// trading at the same time WILL collide, routinely, and every one of those
// collisions must be two independent facts rather than one contested row.

// secondOwnerID is the Account these tests use to prove the boundary. It is
// a second real `users` row, not a string appended to a query: the composite
// foreign keys would refuse an invented one, which is the point.
const secondOwnerID = "22222222-2222-4222-8222-222222222222"

// twoPortfolios opens one journal owned by two Accounts and returns the
// scoped repository for each, plus the pool for the raw-SQL assertions that
// check what actually landed on disk rather than what a scoped read chose to
// show.
func twoPortfolios(t *testing.T) (*sql.DB, *journal.UserJournal, *journal.UserJournal) {
	t.Helper()
	j, alice := newTestJournalFor(t, testOwnerID, secondOwnerID)
	bob, err := j.ForUser(auth.UserID(secondOwnerID))
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	return j.DB(), alice, bob
}

// countRows is the raw-SQL counterpart to a scoped read: it answers "how
// many rows exist for this owner" without going through the repository that
// is under test.
func countRows(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("count (%s): %v", query, err)
	}
	return n
}

// TestTwoAccountsReuseEventIDsAndSequences pins the collision the plugin
// guarantees: the same build, running for two operators, hands both of them
// offer uuid "offer-a", event id "a-0" and offer_seq 0. Neither may block,
// overwrite, or be acknowledged in place of the other.
//
// The two batches carry DIFFERENT quantities behind those identical ids, so
// a single shared row could not satisfy both assertions -- which is what
// makes this a test rather than a restatement of the schema.
func TestTwoAccountsReuseEventIDsAndSequences(t *testing.T) {
	db, aliceRepo, bobRepo := twoPortfolios(t)
	alice, bob := NewOfferStore(aliceRepo), NewOfferStore(bobRepo)

	aliceResult, err := alice.UpsertObservationBatch(
		[]OfferRecord{observationParent("offer-a", 561, 100)},
		[]ObservationRecord{
			observation("a-0", "offer-a", 0, 1_000, 0, "posted"),
			observation("a-1", "offer-a", 1, 2_000, 25, "fill_change"),
		}, 10,
	)
	if err != nil {
		t.Fatalf("alice batch: %v", err)
	}
	if len(aliceResult.AcknowledgedEventIDs) != 2 || len(aliceResult.RejectedEvents) != 0 {
		t.Fatalf("alice result = %+v, want both events accepted", aliceResult)
	}

	bobResult, err := bob.UpsertObservationBatch(
		[]OfferRecord{observationParent("offer-a", 561, 100)},
		[]ObservationRecord{
			observation("a-0", "offer-a", 0, 1_000, 0, "posted"),
			observation("a-1", "offer-a", 1, 2_000, 75, "fill_change"),
		}, 10,
	)
	if err != nil {
		t.Fatalf("bob batch: %v", err)
	}
	if len(bobResult.AcknowledgedEventIDs) != 2 || len(bobResult.RejectedEvents) != 0 {
		t.Fatalf("bob result = %+v, want both events accepted -- alice's ids are not his", bobResult)
	}

	aliceRows, err := alice.ObservationsForOffer("offer-a")
	if err != nil {
		t.Fatalf("alice ObservationsForOffer: %v", err)
	}
	bobRows, err := bob.ObservationsForOffer("offer-a")
	if err != nil {
		t.Fatalf("bob ObservationsForOffer: %v", err)
	}
	if len(aliceRows) != 2 || len(bobRows) != 2 {
		t.Fatalf("histories = alice %d rows, bob %d rows, want 2 each", len(aliceRows), len(bobRows))
	}
	if aliceRows[1].QtyFilled != 25 {
		t.Errorf("alice's a-1 reads qty_filled=%d, want her own 25", aliceRows[1].QtyFilled)
	}
	if bobRows[1].QtyFilled != 75 {
		t.Errorf("bob's a-1 reads qty_filled=%d, want his own 75", bobRows[1].QtyFilled)
	}
	if n := countRows(t, db, `SELECT count(*) FROM ge_offer_observations WHERE event_id = 'a-1'`); n != 2 {
		t.Errorf("event id a-1 exists %d times on disk, want one row per Account", n)
	}

	// A retry of alice's batch is still idempotent for alice, and bob's
	// identical ids are not what makes it so.
	retry, err := alice.UpsertObservationBatch(nil, []ObservationRecord{
		observation("a-0", "offer-a", 0, 1_000, 0, "posted"),
	}, 20)
	if err != nil {
		t.Fatalf("alice retry: %v", err)
	}
	if len(retry.AcknowledgedEventIDs) != 1 || len(retry.RejectedEvents) != 0 {
		t.Fatalf("alice retry = %+v, want a bare acknowledgement", retry)
	}
	if n := countRows(t, db, `SELECT count(*) FROM ge_offer_observations WHERE user_id = ?`, testOwnerID); n != 2 {
		t.Errorf("alice has %d observation rows after a retry, want 2", n)
	}
}

// TestObservationParentMustBelongToTheSameAccount pins the parent lookup: an
// offer uuid that exists in journal.db, but under somebody else's Account,
// is not a parent -- it is an unknown uuid, and the observation naming it is
// rejected exactly as one for an uuid nobody has ever held would be.
//
// Silently attaching it would be the worst available outcome: the event
// would be acknowledged (so the plugin's outbox would drop it), and one
// operator's fill history would grow a row from another operator's session.
func TestObservationParentMustBelongToTheSameAccount(t *testing.T) {
	db, aliceRepo, bobRepo := twoPortfolios(t)
	alice, bob := NewOfferStore(aliceRepo), NewOfferStore(bobRepo)

	if _, err := alice.UpsertOffers([]OfferRecord{observationParent("alice-offer", 561, 100)}, 10); err != nil {
		t.Fatalf("alice UpsertOffers: %v", err)
	}

	result, err := bob.UpsertObservationBatch(nil, []ObservationRecord{
		observation("bob-event", "alice-offer", 0, 1_000, 0, "posted"),
	}, 20)
	if err != nil {
		t.Fatalf("bob batch: %v", err)
	}
	if len(result.AcknowledgedEventIDs) != 0 {
		t.Fatalf("bob's event was acknowledged against alice's offer: %+v", result)
	}
	if reason := rejectedByID(result)["bob-event"]; reason != `parent offer "alice-offer" does not exist` {
		t.Errorf("rejection reason = %q, want the same one an unknown uuid gets", reason)
	}
	if n := countRows(t, db, `SELECT count(*) FROM ge_offer_observations`); n != 0 {
		t.Errorf("%d observation rows were written, want none", n)
	}

	// And the offer itself stays alice's: bob cannot see it, and his own
	// upsert of that uuid creates HIS row rather than editing hers.
	exists, err := bob.OfferExists("alice-offer")
	if err != nil {
		t.Fatalf("bob OfferExists: %v", err)
	}
	if exists {
		t.Error("bob's OfferExists found alice's offer")
	}
}

// TestConcurrentObservationRetriesInsertEachEventOnce pins the idempotency
// check under the conditions it actually runs in. A durable outbox retries;
// a retry can overlap the delivery it is retrying, on a separate connection
// from the pool. The existence check and the insert therefore have to share
// one write lock, or both attempts see "not present" and one violates the
// Account-local uniqueness index.
func TestConcurrentObservationRetriesInsertEachEventOnce(t *testing.T) {
	db, aliceRepo, _ := twoPortfolios(t)
	alice := NewOfferStore(aliceRepo)

	parents := []OfferRecord{observationParent("offer-a", 561, 100)}
	batch := []ObservationRecord{
		observation("race-0", "offer-a", 0, 1_000, 0, "posted"),
		observation("race-1", "offer-a", 1, 2_000, 50, "fill_change"),
	}

	const attempts = 4
	var wg sync.WaitGroup
	errs := make([]error, attempts)
	results := make([]ObservationBatchResult, attempts)
	wg.Add(attempts)
	for i := 0; i < attempts; i++ {
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = alice.UpsertObservationBatch(parents, batch, 10)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent delivery %d: %v", i, err)
		}
		// Every attempt that returns without error has committed, so every
		// one of them is safe for the outbox to act on.
		if len(results[i].AcknowledgedEventIDs) != 2 {
			t.Errorf("delivery %d acknowledged %v, want both events", i, results[i].AcknowledgedEventIDs)
		}
	}
	if n := countRows(t, db, `SELECT count(*) FROM ge_offer_observations WHERE user_id = ?`, testOwnerID); n != 2 {
		t.Errorf("%d observation rows after %d concurrent deliveries, want 2", n, attempts)
	}
}

// TestLocalImportRecordsUnknownProvenanceAndAnExplicitImportTime pins what a
// local import knows and what it does not. It knows exactly when it ran, in
// milliseconds, and it says so on every row. It does not know a Linked
// device -- the file came off the operator's own disk -- so device_id stays
// NULL rather than being pointed at whatever device happens to exist.
func TestLocalImportRecordsUnknownProvenanceAndAnExplicitImportTime(t *testing.T) {
	db, aliceRepo, _ := twoPortfolios(t)
	alice := NewOfferStore(aliceRepo)

	// A device DOES exist for this Account, so a NULL device_id below is a
	// choice about provenance, not an absence of anything to name.
	if _, err := db.Exec(
		`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES ('device-a', ?, 'RuneLite', 1)`,
		testOwnerID,
	); err != nil {
		t.Fatalf("seed device: %v", err)
	}

	dir := t.TempDir()
	live := filepath.Join(dir, "trades.json")
	if err := os.WriteFile(live, mustReadPluginFixture(t, "happy.json"), 0o644); err != nil {
		t.Fatalf("write trades.json: %v", err)
	}

	const importedAt = int64(1_787_000_123_456)
	stamp := importedAt
	result, err := ImportOffers(alice, live, "", &stamp)
	if err != nil {
		t.Fatalf("ImportOffers: %v", err)
	}
	if result.ImportedAtMs != importedAt {
		t.Errorf("ImportResult.ImportedAtMs = %d, want the explicit %d", result.ImportedAtMs, importedAt)
	}
	if result.OffersProcessed == 0 {
		t.Fatal("the fixture imported no offers; the rest of this test would prove nothing")
	}

	rows, err := alice.AllOffers()
	if err != nil {
		t.Fatalf("AllOffers: %v", err)
	}
	for _, row := range rows {
		if row.ImportedAtMs != importedAt {
			t.Errorf("offer %s imported_at_ms = %d, want %d", row.UUID, row.ImportedAtMs, importedAt)
		}
	}
	if n := countRows(t, db, `SELECT count(*) FROM ge_offers WHERE device_id IS NOT NULL`); n != 0 {
		t.Errorf("%d imported rows claim a Linked device; a local import has no device provenance", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM ge_offers WHERE user_id = ?`, testOwnerID); n != len(rows) {
		t.Errorf("scoped read returned %d rows but %d landed for this owner", len(rows), n)
	}
}

// TestTwoAccountsImportingOneFileKeepIndependentPortfolios is the local
// import's own version of the collision: one machine, one plugin dump, two
// Accounts on the same journal. Both import the same bytes, and each ends up
// with a Portfolio that is complete on its own and unaffected by the other's
// overrides, notifications, or re-imports.
func TestTwoAccountsImportingOneFileKeepIndependentPortfolios(t *testing.T) {
	db, aliceRepo, bobRepo := twoPortfolios(t)
	alice, bob := NewOfferStore(aliceRepo), NewOfferStore(bobRepo)

	dir := t.TempDir()
	live := filepath.Join(dir, "trades.json")
	if err := os.WriteFile(live, mustReadPluginFixture(t, "in_flight.json"), 0o644); err != nil {
		t.Fatalf("write trades.json: %v", err)
	}

	aliceStamp, bobStamp := int64(1_000), int64(2_000)
	if _, err := ImportOffers(alice, live, "", &aliceStamp); err != nil {
		t.Fatalf("alice ImportOffers: %v", err)
	}
	if _, err := ImportOffers(bob, live, "", &bobStamp); err != nil {
		t.Fatalf("bob ImportOffers: %v", err)
	}

	aliceOpen, err := alice.OpenOffers()
	if err != nil {
		t.Fatalf("alice OpenOffers: %v", err)
	}
	bobOpen, err := bob.OpenOffers()
	if err != nil {
		t.Fatalf("bob OpenOffers: %v", err)
	}
	if len(aliceOpen) == 0 || len(aliceOpen) != len(bobOpen) {
		t.Fatalf("open offers = alice %d, bob %d; one file must give each a complete Portfolio",
			len(aliceOpen), len(bobOpen))
	}
	// The same uuids, twice on disk: two Portfolios, not one shared ledger.
	for _, row := range aliceOpen {
		if n := countRows(t, db, `SELECT count(*) FROM ge_offers WHERE uuid = ?`, row.UUID); n != 2 {
			t.Errorf("uuid %s exists %d times, want one row per Account", row.UUID, n)
		}
	}
	for _, row := range bobOpen {
		if row.ImportedAtMs != bobStamp {
			t.Errorf("bob's %s carries imported_at_ms=%d, want his own import's %d",
				row.UUID, row.ImportedAtMs, bobStamp)
		}
	}

	// Alice excluding an offer and marking it notified changes nothing for
	// bob, and her re-import does not revive or disturb his rows.
	target := aliceOpen[0].UUID
	notFlip := "not_flip"
	if err := NewOverrideStore(aliceRepo).SetOverride(target, &notFlip, 5); err != nil {
		t.Fatalf("alice SetOverride: %v", err)
	}
	if err := alice.MarkNotified(target, 5); err != nil {
		t.Fatalf("alice MarkNotified: %v", err)
	}
	if _, err := ImportOffers(alice, live, "", &aliceStamp); err != nil {
		t.Fatalf("alice re-import: %v", err)
	}

	bobOverrides, err := NewOverrideStore(bobRepo).AllOverrides()
	if err != nil {
		t.Fatalf("bob AllOverrides: %v", err)
	}
	if len(bobOverrides) != 0 {
		t.Errorf("bob inherited alice's overrides: %+v", bobOverrides)
	}
	bobNotified, err := bob.AlreadyNotified([]string{target})
	if err != nil {
		t.Fatalf("bob AlreadyNotified: %v", err)
	}
	if bobNotified[target] {
		t.Error("alice's notification suppressed bob's for the same uuid")
	}
	aliceOverrides, err := NewOverrideStore(aliceRepo).AllOverrides()
	if err != nil {
		t.Fatalf("alice AllOverrides: %v", err)
	}
	if aliceOverrides[target] != notFlip {
		t.Errorf("alice's override did not survive her re-import: %+v", aliceOverrides)
	}

	// Clearing is scoped the same way: bob clearing that uuid is a no-op on
	// alice's row, because it was never his to clear.
	if err := NewOverrideStore(bobRepo).SetOverride(target, nil, 9); err != nil {
		t.Fatalf("bob ClearOverride: %v", err)
	}
	aliceOverrides, err = NewOverrideStore(aliceRepo).AllOverrides()
	if err != nil {
		t.Fatalf("alice AllOverrides after bob's clear: %v", err)
	}
	if aliceOverrides[target] != notFlip {
		t.Errorf("bob cleared alice's override: %+v", aliceOverrides)
	}
}

func mustReadPluginFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(pluginDir, name))
	if err != nil {
		t.Fatalf("read plugin fixture %s: %v", name, err)
	}
	return b
}
