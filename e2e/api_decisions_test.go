package e2e

import (
	"database/sql"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// startDecisionsServer starts a bare `flip web` (no market seeding, no
// permissive config -- decisions/offers do not depend on the scoring
// pipeline) with one `runs` row seeded directly, since POST /api/decisions
// requires a real run_id to exist. Seeding it directly is deterministic and
// fast, unlike waiting on the background scheduler's first tick (see
// waitForRunsRow in api_shortlist_journal_test.go, which this test does not
// need).
func startDecisionsServer(t *testing.T) (*harness.Server, *harness.Workdir, int64) {
	t.Helper()
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	// An opaque identity and an explicit creation time, deliberately
	// unrelated: a decision names the run's id, and nothing reads that id
	// as a timestamp.
	const runID = int64(9)
	w.SeedRuns(t, []harness.Run{{
		RunID: runID, CreatedAtMs: 1787270000_000, GitSHA: "test-sha", Semantics: 1,
		Source: "recommendation", ConfigJSON: map[string]any{},
	}})
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))
	return srv, w, runID
}

func decisionPayload(runID, itemID int64, action string, buy, sell, qty int64, netUnit float64) map[string]any {
	return map[string]any{
		"run_id": runID, "item_id": itemID, "action": action,
		"buy": buy, "sell": sell, "qty": qty, "net_unit": netUnit,
	}
}

// TestDecisionsAcceptanceCheck reproduces the plan's own acceptance check
// for Change 7 verbatim: skip three items, place (accept) one, and the
// `decisions` table must hold exactly three skip rows and one accept row,
// each carrying the numbers that were on screen. Then push the accepted
// offer and confirm the accept row gains an offer_uuid that joins to
// exactly one `ge_offers` row.
func TestDecisionsAcceptanceCheck(t *testing.T) {
	srv, w, runID := startDecisionsServer(t)

	skips := []struct {
		itemID         int64
		buy, sell, qty int64
		netUnit        float64
	}{
		{554, 4, 5, 10000, 0.5},
		{555, 6, 7, 8000, 0.6},
		{556, 8, 9, 6000, 0.7},
	}
	for _, s := range skips {
		status, body, err := srv.PostJSON("/api/decisions", decisionPayload(runID, s.itemID, "skip", s.buy, s.sell, s.qty, s.netUnit))
		if err != nil || status != 200 {
			t.Fatalf("POST /api/decisions (skip item %d): status=%d err=%v body=%s", s.itemID, status, err, body)
		}
	}

	status, body, err := srv.PostJSON("/api/decisions", decisionPayload(runID, 561, "accept", 145, 149, 1000, 3.5))
	if err != nil || status != 200 {
		t.Fatalf("POST /api/decisions (accept item 561): status=%d err=%v body=%s", status, err, body)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()

	var skipCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM decisions WHERE action = 'skip'").Scan(&skipCount); err != nil {
		t.Fatalf("count skip decisions: %v", err)
	}
	if skipCount != 3 {
		t.Fatalf("expected 3 skip rows, got %d", skipCount)
	}

	var acceptCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM decisions WHERE action = 'accept'").Scan(&acceptCount); err != nil {
		t.Fatalf("count accept decisions: %v", err)
	}
	if acceptCount != 1 {
		t.Fatalf("expected 1 accept row, got %d", acceptCount)
	}

	var buy, sell, qty int64
	var netUnit float64
	var offerUUID sql.NullString
	if err := db.QueryRow(
		"SELECT buy, sell, qty, net_unit, offer_uuid FROM decisions WHERE action = 'accept' AND item_id = 561",
	).Scan(&buy, &sell, &qty, &netUnit, &offerUUID); err != nil {
		t.Fatalf("read accept row: %v", err)
	}
	if buy != 145 || sell != 149 || qty != 1000 || netUnit != 3.5 {
		t.Errorf("accept row numbers = (%d, %d, %d, %v), want the exact on-screen numbers (145, 149, 1000, 3.5)", buy, sell, qty, netUnit)
	}
	if offerUUID.Valid {
		t.Fatalf("expected offer_uuid to be NULL before any offer push, got %q", offerUUID.String)
	}

	// Each skip row must also hold its own on-screen numbers, not just a
	// count.
	for _, s := range skips {
		var gotBuy, gotSell, gotQty int64
		var gotNetUnit float64
		if err := db.QueryRow(
			"SELECT buy, sell, qty, net_unit FROM decisions WHERE action = 'skip' AND item_id = ?", s.itemID,
		).Scan(&gotBuy, &gotSell, &gotQty, &gotNetUnit); err != nil {
			t.Fatalf("read skip row for item %d: %v", s.itemID, err)
		}
		if gotBuy != s.buy || gotSell != s.sell || gotQty != s.qty || gotNetUnit != s.netUnit {
			t.Errorf("skip row for item %d = (%d, %d, %d, %v), want (%d, %d, %d, %v)",
				s.itemID, gotBuy, gotSell, gotQty, gotNetUnit, s.buy, s.sell, s.qty, s.netUnit)
		}
	}

	// Now push the accepted offer -- the plugin's next OfferPusher batch
	// after the buy reaches a GE slot.
	status, body, err = srv.PostJSON("/api/offers", []map[string]any{{
		"id": 561, "name": "Nature rune", "offer": harness.PluginOffer(
			"accept-offer-1", true, 145, 1000, "BOUGHT", int64ptr(1787273000000), harness.PluginOfferOpts{},
		),
	}})
	if err != nil || status != 200 {
		t.Fatalf("POST /api/offers: status=%d err=%v body=%s", status, err, body)
	}

	if err := db.QueryRow(
		"SELECT offer_uuid FROM decisions WHERE action = 'accept' AND item_id = 561",
	).Scan(&offerUUID); err != nil {
		t.Fatalf("re-read accept row: %v", err)
	}
	if !offerUUID.Valid || offerUUID.String != "accept-offer-1" {
		t.Fatalf("expected the accept row's offer_uuid to be backfilled to accept-offer-1, got %+v", offerUUID)
	}

	// The join must return exactly one row.
	var joined int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM decisions d JOIN ge_offers o ON d.offer_uuid = o.uuid
		 WHERE d.action = 'accept' AND d.item_id = 561`,
	).Scan(&joined); err != nil {
		t.Fatalf("join decisions to ge_offers: %v", err)
	}
	if joined != 1 {
		t.Fatalf("expected the decisions/ge_offers join to return exactly 1 row, got %d", joined)
	}
}

// TestDecisionsBackfillIgnoresUnrelatedOffers guards the precision half of
// the backfill: a SELL offer for the same item, and a BUY offer for a
// different item, must never consume the accept row's placeholder.
func TestDecisionsBackfillIgnoresUnrelatedOffers(t *testing.T) {
	srv, w, runID := startDecisionsServer(t)

	status, body, err := srv.PostJSON("/api/decisions", decisionPayload(runID, 561, "accept", 145, 149, 1000, 3.5))
	if err != nil || status != 200 {
		t.Fatalf("POST /api/decisions: status=%d err=%v body=%s", status, err, body)
	}

	// A SELL offer for item 561, and a BUY offer for a different item --
	// neither must match.
	status, body, err = srv.PostJSON("/api/offers", []map[string]any{
		{"id": 561, "name": "Nature rune", "offer": harness.PluginOffer(
			"sell-561", false, 149, 1000, "SOLD", int64ptr(1787273000000), harness.PluginOfferOpts{},
		)},
		{"id": 554, "name": "Fire rune", "offer": harness.PluginOffer(
			"buy-554", true, 4, 1000, "BOUGHT", int64ptr(1787273000000), harness.PluginOfferOpts{},
		)},
	})
	if err != nil || status != 200 {
		t.Fatalf("POST /api/offers: status=%d err=%v body=%s", status, err, body)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var offerUUID sql.NullString
	if err := db.QueryRow(
		"SELECT offer_uuid FROM decisions WHERE action = 'accept' AND item_id = 561",
	).Scan(&offerUUID); err != nil {
		t.Fatalf("read accept row: %v", err)
	}
	if offerUUID.Valid {
		t.Fatalf("expected offer_uuid to remain NULL (no matching BUY offer for item 561 pushed yet), got %q", offerUUID.String)
	}

	// The real matching BUY offer fills it.
	status, body, err = srv.PostJSON("/api/offers", []map[string]any{{
		"id": 561, "name": "Nature rune", "offer": harness.PluginOffer(
			"buy-561", true, 145, 1000, "BOUGHT", int64ptr(1787273001000), harness.PluginOfferOpts{},
		),
	}})
	if err != nil || status != 200 {
		t.Fatalf("POST /api/offers (matching buy): status=%d err=%v body=%s", status, err, body)
	}
	if err := db.QueryRow(
		"SELECT offer_uuid FROM decisions WHERE action = 'accept' AND item_id = 561",
	).Scan(&offerUUID); err != nil {
		t.Fatalf("re-read accept row: %v", err)
	}
	if !offerUUID.Valid || offerUUID.String != "buy-561" {
		t.Fatalf("expected offer_uuid = buy-561, got %+v", offerUUID)
	}
}

// TestDecisionsMissingGoldFieldsAre422 covers the malformed-body path over
// the real HTTP surface: a body missing a required field must 422, not
// write a partial row.
func TestDecisionsMissingGoldFieldsAre422(t *testing.T) {
	srv, w, runID := startDecisionsServer(t)

	status, body, err := srv.PostJSON("/api/decisions", map[string]any{
		"run_id": runID, "item_id": 561, "action": "accept", "buy": 145, "sell": 149,
		// qty and net_unit deliberately omitted.
	})
	if err != nil {
		t.Fatalf("POST /api/decisions: %v", err)
	}
	if status != 422 {
		t.Errorf("status = %d, want 422 for a body missing qty/net_unit, body=%s", status, body)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM decisions").Scan(&count); err != nil {
		t.Fatalf("count decisions: %v", err)
	}
	if count != 0 {
		t.Errorf("expected no row written from a malformed request, got %d", count)
	}
}
