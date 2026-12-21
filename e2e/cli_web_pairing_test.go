package e2e

// An Offer a Linked device adopted at login is paired with the
// posted evidence of the device that placed it, so the one physical order is
// counted once -- driven against the compiled `flip web` binary over HTTPS
// with real Plugin bearer credentials. internal/journal's
// offer_pairing_test.go pins each eligibility rule and
// offer_order_property_test.go the order-independence property; this file
// pins what the whole process serves: the Account's ledger, its Slot
// occupancy, and each upload's acknowledgement.

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// e2ePairing reads an Offer's stored pairing facts, which no route serves.
func e2ePairing(t *testing.T, journalPath, owner, uuid string) (pairing, duplicateOf string) {
	t.Helper()
	db := harness.OpenJournalDBAsIs(t, journalPath)
	if err := db.QueryRow(`SELECT pairing, COALESCE(duplicate_of, '') FROM ge_offers WHERE user_id = ? AND uuid = ?`,
		owner, uuid).Scan(&pairing, &duplicateOf); err != nil {
		t.Fatalf("read pairing of %s: %v", uuid, err)
	}
	return pairing, duplicateOf
}

func ledgerUUIDs(rows []map[string]any) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, r["uuid"].(string))
	}
	return out
}

// countedOrder is a ledger row without the facts that legitimately depend on
// which UUID of a pair is counted and when the server received it.
func countedOrder(t *testing.T, row map[string]any) string {
	t.Helper()
	if row == nil {
		t.Fatal("counted Offer missing from the ledger")
	}
	delete(row, "uuid")
	delete(row, "imported_at_ms")
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mustAcknowledgeAll(t *testing.T, proc *harness.WebProcess, token, body string, eventIDs ...string) {
	t.Helper()
	ack, raw := mustPostObservationBatch(t, proc, token, body)
	if !sameStrings(ack.AcknowledgedEventIDs, eventIDs) || len(ack.UnresolvedEvents) != 0 || len(ack.RejectedEvents) != 0 {
		t.Fatalf("batch = %s, want %v acknowledged and trusted", raw, eventIDs)
	}
}

// TestWebAdoptionPairsInEitherArrivalOrderWithinItsAccount: on each of two
// Accounts, device P posts a buy into slot 3 and sees it fill to 30, and
// device D, logging in after P stopped uploading, finds it in the slot at 40
// and adopts it. Account A receives P's evidence first, Account B D's; the
// UUIDs, event IDs and sequences are equal across the two Accounts. Whichever
// arrives second becomes the duplicate of the first, the order is counted
// once with the merge of both devices' evidence, and D's later evidence for
// its own UUID finishes the counted Offer. Account B's adoption, uploaded
// before Account A has any evidence, never pairs with A's identical posted
// Offer.
func TestWebAdoptionPairsInEitherArrivalOrderWithinItsAccount(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	browserA := signedInBrowser(t, proc, previewMailA)
	browserB := signedInBrowser(t, proc, previewMailB)
	devicesA := linkDevices(t, proc, browserA, previewMailA, 2)
	devicesB := linkDevices(t, proc, browserB, previewMailB, 2)

	posted := e2eObservationBatch("p-1", []map[string]any{
		e2eParent("flip-p", "BUYING", 30, map[string]any{"slot": 3, "posted_at_ms": 100, "spent": 4350}),
	},
		e2eObservation("p-0", "flip-p", 0, 100, 0, "BUYING", "posted"),
		e2eObservation("p-1", "flip-p", 1, 200, 30, "BUYING", "fill_change", map[string]any{"spent": 4350}),
	)
	adopted := e2eObservationBatch("d-1", []map[string]any{
		e2eParent("flip-d", "BUYING", 40, map[string]any{"slot": 3, "origin": "adopted", "spent": 5800}),
	},
		e2eObservation("d-0", "flip-d", 0, 300, 40, "BUYING", "snapshot", map[string]any{"spent": 5800}),
	)
	finished := e2eObservationBatch("d-2", []map[string]any{
		e2eParent("flip-d", "BOUGHT", 100, map[string]any{
			"slot": 3, "origin": "adopted", "completed_at_ms": 900, "spent": 14500}),
	},
		e2eObservation("d-1", "flip-d", 1, 900, 100, "BOUGHT", "terminal", map[string]any{"spent": 14500}),
		e2eObservation("d-2", "flip-d", 2, 950, 100, "BOUGHT", "departed", map[string]any{"spent": 14500}),
	)

	// Account B: the adoption arrives first ...
	mustAcknowledgeAll(t, proc, devicesB[1], adopted, "d-0")
	// ... and Account A's identical posted Offer is not its candidate.
	mustAcknowledgeAll(t, proc, devicesA[0], posted, "p-0", "p-1")
	if p, _ := e2ePairing(t, w.JournalPath(), previewOwnerA, "flip-p"); p != "none" {
		t.Fatalf("Account A's posted Offer paired across Accounts: %s", p)
	}
	// Account A: the adoption arrives second; Account B: the posted Offer.
	mustAcknowledgeAll(t, proc, devicesA[1], adopted, "d-0")
	mustAcknowledgeAll(t, proc, devicesB[0], posted, "p-0", "p-1")

	accounts := []struct {
		name, owner, counted, duplicate, finisher string
		browser                                   *http.Client
	}{
		{"A (posted first)", previewOwnerA, "flip-p", "flip-d", devicesA[1], browserA},
		{"B (adopted first)", previewOwnerB, "flip-d", "flip-p", devicesB[1], browserB},
	}
	var finals []string
	for _, acct := range accounts {
		if p, dup := e2ePairing(t, w.JournalPath(), acct.owner, acct.duplicate); p != "paired" || dup != acct.counted {
			t.Fatalf("%s: %s = %s/%q, want the duplicate of %s", acct.name, acct.duplicate, p, dup, acct.counted)
		}
		if p, _ := e2ePairing(t, w.JournalPath(), acct.owner, acct.counted); p != "none" {
			t.Fatalf("%s: earlier Offer %s = %s, want it to stay counted", acct.name, acct.counted, p)
		}
		rows := browserLedger(t, proc, acct.browser)
		if got := ledgerUUIDs(rows); !sameStrings(got, []string{acct.counted}) {
			t.Fatalf("%s: ledger = %v, want the order counted once as %s", acct.name, got, acct.counted)
		}
		if row := rows[0]; row["qty_filled"] != float64(40) || row["spent"] != float64(5800) ||
			row["state"] != "BUYING" || row["posted_at_ms"] != float64(100) {
			t.Fatalf("%s: counted Offer = %v, want the merge of both devices' evidence", acct.name, row)
		}
		if got := slotUUIDs(mustGetSlots(t, proc, acct.finisher), 3); !sameStrings(got, []string{acct.counted}) {
			t.Fatalf("%s: slot 3 = %v, want only the counted Offer", acct.name, got)
		}

		// D sees the order finish and be collected, under its own UUID.
		mustAcknowledgeAll(t, proc, acct.finisher, finished, "d-1", "d-2")
		rows = browserLedger(t, proc, acct.browser)
		if got := ledgerUUIDs(rows); !sameStrings(got, []string{acct.counted}) {
			t.Fatalf("%s: ledger after finish = %v", acct.name, got)
		}
		if row := rows[0]; row["state"] != "BOUGHT" || row["qty_filled"] != float64(100) ||
			row["spent"] != float64(14500) || row["completed_at_ms"] != float64(900) {
			t.Fatalf("%s: counted Offer after finish = %v, want terminal and fully filled", acct.name, row)
		}
		if got := slotUUIDs(mustGetSlots(t, proc, acct.finisher), 3); len(got) != 0 {
			t.Fatalf("%s: slot 3 after the departure = %v, want empty", acct.name, got)
		}
		// Every event of both devices is retained.
		if ledger := e2eLedger(t, w.JournalPath(), acct.owner); len(ledger) != 5 {
			t.Fatalf("%s: observation ledger = %+v, want five retained events", acct.name, ledger)
		}
		finals = append(finals, countedOrder(t, rows[0]))
	}
	if finals[0] != finals[1] {
		t.Fatalf("the arrival order changed the counted Offer:\n A=%s\n B=%s", finals[0], finals[1])
	}
}

// TestWebPostedOfferItsPosterSawDepartNeverPairs: device P posts a buy into
// slot 4, sees it complete and collects it, reporting all of it in one batch.
// An identical order is then placed outside the Plugin, and device D, logging
// in, finds it complete in slot 4 and adopts it. P's own departure proves its
// order left before that login, so the two are different orders: on Account A
// (posted first) and Account B (adopted first) alike both are counted and the
// adoption alone occupies the slot.
func TestWebPostedOfferItsPosterSawDepartNeverPairs(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	browserA := signedInBrowser(t, proc, previewMailA)
	browserB := signedInBrowser(t, proc, previewMailB)
	devicesA := linkDevices(t, proc, browserA, previewMailA, 2)
	devicesB := linkDevices(t, proc, browserB, previewMailB, 2)

	collected := e2eObservationBatch("p-1", []map[string]any{
		e2eParent("flip-p", "BOUGHT", 100, map[string]any{
			"slot": 4, "posted_at_ms": 100, "completed_at_ms": 400, "spent": 14500}),
	},
		e2eObservation("p-0", "flip-p", 0, 100, 0, "BUYING", "posted"),
		e2eObservation("p-1", "flip-p", 1, 400, 100, "BOUGHT", "terminal", map[string]any{"spent": 14500}),
		e2eObservation("p-2", "flip-p", 2, 500, 100, "BOUGHT", "departed", map[string]any{"spent": 14500}),
	)
	adopted := e2eObservationBatch("d-1", []map[string]any{
		e2eParent("flip-d", "BOUGHT", 100, map[string]any{"slot": 4, "origin": "adopted", "spent": 14500}),
	},
		e2eObservation("d-0", "flip-d", 0, 1000, 100, "BOUGHT", "snapshot", map[string]any{"spent": 14500}),
	)

	mustAcknowledgeAll(t, proc, devicesA[0], collected, "p-0", "p-1", "p-2")
	mustAcknowledgeAll(t, proc, devicesA[1], adopted, "d-0")
	mustAcknowledgeAll(t, proc, devicesB[1], adopted, "d-0")
	mustAcknowledgeAll(t, proc, devicesB[0], collected, "p-0", "p-1", "p-2")

	for _, acct := range []struct {
		name, owner, reader string
		browser             *http.Client
	}{
		{"A (posted first)", previewOwnerA, devicesA[1], browserA},
		{"B (adopted first)", previewOwnerB, devicesB[1], browserB},
	} {
		for _, uuid := range []string{"flip-p", "flip-d"} {
			if p, _ := e2ePairing(t, w.JournalPath(), acct.owner, uuid); p != "none" {
				t.Errorf("%s: %s = %s, want unpaired", acct.name, uuid, p)
			}
		}
		if got := ledgerUUIDs(browserLedger(t, proc, acct.browser)); len(got) != 2 {
			t.Errorf("%s: ledger = %v, want both orders counted", acct.name, got)
		}
		if got := slotUUIDs(mustGetSlots(t, proc, acct.reader), 4); !sameStrings(got, []string{"flip-d"}) {
			t.Errorf("%s: slot 4 = %v, want only the adopted order", acct.name, got)
		}
	}
}

// TestWebAmbiguousAdoptionCandidatesStayUnresolved: device D has adopted two
// identical orders in slot 6 (one departure is missing), and device P's
// posted Offer could be either. The server does not guess: the posted Offer
// is retained as an ambiguous duplicate, every event naming it -- now, later,
// or retried -- is acknowledged but unresolved as ambiguous_duplicate, and
// neither the ledger nor the slot counts it.
func TestWebAmbiguousAdoptionCandidatesStayUnresolved(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	browser := signedInBrowser(t, proc, previewMailA)
	devices := linkDevices(t, proc, browser, previewMailA, 2)
	p, d := devices[0], devices[1]

	mustUploadParents(t, proc, d,
		e2eParent("flip-d1", "BUYING", 10, map[string]any{"slot": 6, "origin": "adopted"}),
		e2eParent("flip-d2", "BUYING", 20, map[string]any{"slot": 6, "origin": "adopted"}),
	)
	body := e2eObservationBatch("p-1", []map[string]any{
		e2eParent("flip-p", "BUYING", 5, map[string]any{"slot": 6, "posted_at_ms": 100}),
	},
		e2eObservation("p-0", "flip-p", 0, 100, 0, "BUYING", "posted"),
		e2eObservation("p-1", "flip-p", 1, 200, 5, "BUYING", "fill_change"),
	)
	ack, first := mustPostObservationBatch(t, proc, p, body)
	if !sameStrings(ack.AcknowledgedEventIDs, []string{"p-0", "p-1"}) || len(ack.RejectedEvents) != 0 ||
		len(ack.UnresolvedEvents) != 2 ||
		ack.UnresolvedEvents[0] != (e2eEventResult{"p-0", "ambiguous_duplicate"}) ||
		ack.UnresolvedEvents[1] != (e2eEventResult{"p-1", "ambiguous_duplicate"}) {
		t.Fatalf("ambiguous batch = %s, want both events retained as ambiguous_duplicate", first)
	}
	if pairing, dup := e2ePairing(t, w.JournalPath(), previewOwnerA, "flip-p"); pairing != "ambiguous" || dup != "" {
		t.Fatalf("flip-p = %s/%q, want ambiguous with no counted Offer", pairing, dup)
	}

	// Later evidence, including a departure, stays unresolved and changes
	// nothing; a lost-response retry is answered identically.
	later := e2eObservationBatch("p-2", nil,
		e2eObservation("p-2", "flip-p", 2, 300, 8, "BUYING", "fill_change"),
		map[string]any{"event_id": "p-3", "offer_uuid": "flip-p", "offer_seq": 3, "observed_at_ms": 400,
			"state": "BUYING", "kind": "departed"},
	)
	ack, raw := mustPostObservationBatch(t, proc, p, later)
	if !sameStrings(ack.AcknowledgedEventIDs, []string{"p-2", "p-3"}) ||
		!sameStrings(resultIDs(ack.UnresolvedEvents), []string{"p-2", "p-3"}) ||
		ack.UnresolvedEvents[1].Reason != "ambiguous_duplicate" {
		t.Fatalf("later evidence = %s", raw)
	}
	if _, retry := mustPostObservationBatch(t, proc, p, body); retry != first {
		t.Fatalf("retry differs:\n first=%s\n retry=%s", first, retry)
	}
	departed, state, filled := e2eOfferFacts(t, w.JournalPath(), previewOwnerA, "flip-p")
	if departed != 0 || state != "BUYING" || filled != 5 {
		t.Fatalf("flip-p = departed %d, %s, %d; want only its Parent's facts", departed, state, filled)
	}

	rows := browserLedger(t, proc, browser)
	if got := ledgerUUIDs(rows); len(got) != 2 || e2eOfferByUUID(rows, "flip-p") != nil {
		t.Fatalf("ledger = %v, want only the two adopted Offers", got)
	}
	if got := slotUUIDs(mustGetSlots(t, proc, d), 6); len(got) != 2 ||
		!(got[0] == "flip-d1" && got[1] == "flip-d2" || got[0] == "flip-d2" && got[1] == "flip-d1") {
		t.Fatalf("slot 6 = %v, want the two adopted Offers and not the ambiguous one", got)
	}
}
