package e2e

import (
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// TestOffersPush exercises POST /api/offers: the RuneLite plugin's
// OfferPusher upserts finished offers here one at a time as they happen,
// instead of waiting for the next /api/import scan.
func TestOffersPush(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	t.Run("accepted count, malformed entries skipped not rejected", func(t *testing.T) {
		payload := []any{
			map[string]any{"id": 554, "name": "Fire rune", "offer": harness.PluginOffer(
				"push-1", true, 4, 100, "BOUGHT", int64ptr(1787273000000), harness.PluginOfferOpts{},
			)},
			// Malformed: no "offer" key at all.
			map[string]any{"id": 561, "name": "Nature rune"},
			// Malformed: "offer" is not an object.
			map[string]any{"id": 561, "name": "Nature rune", "offer": "not an object"},
			// Malformed: entry itself is not an object.
			"just a string",
			map[string]any{"id": 555, "name": "Water rune", "offer": harness.PluginOffer(
				"push-2", false, 6, 50, "SOLD", int64ptr(1787273001000), harness.PluginOfferOpts{},
			)},
		}
		status, body, err := srv.PostJSON("/api/offers", payload)
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v body=%s", status, err, body)
		}
		got := decodeJSON[map[string]any](t, body)
		// Only push-1 and push-2 are well-formed: the batch is 5 entries,
		// 3 malformed, 2 good -- and the malformed ones must not fail the
		// whole request (only 200 with a partial accepted count).
		if got["accepted"] != float64(2) {
			t.Errorf("accepted = %v, want 2 (3 of 5 entries were malformed and should be skipped, not rejected)", got["accepted"])
		}
	})

	t.Run("pushed offers are visible via GET /api/offers with no import step", func(t *testing.T) {
		status, body, err := srv.GetJSON("/api/offers")
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v", status, err)
		}
		offers := decodeJSON[[]map[string]any](t, body)
		if findOfferByUUID(t, offers, "push-1")["price"] != float64(4) {
			t.Error("push-1 not visible via GET /api/offers after POST /api/offers alone (no /api/import call)")
		}
		if findOfferByUUID(t, offers, "push-2")["price"] != float64(6) {
			t.Error("push-2 not visible via GET /api/offers after POST /api/offers alone (no /api/import call)")
		}
	})

	t.Run("idempotent repost by uuid: reposting the same uuid upserts, does not duplicate", func(t *testing.T) {
		// Repost push-1 with a different price -- same uuid, must overwrite
		// in place, not create a second row.
		status, body, err := srv.PostJSON("/api/offers", []map[string]any{
			{"id": 554, "name": "Fire rune", "offer": harness.PluginOffer(
				"push-1", true, 999, 100, "BOUGHT", int64ptr(1787273000000), harness.PluginOfferOpts{},
			)},
		})
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v body=%s", status, err, body)
		}
		got := decodeJSON[map[string]any](t, body)
		if got["accepted"] != float64(1) {
			t.Errorf("accepted = %v, want 1", got["accepted"])
		}

		status, body, err = srv.GetJSON("/api/offers")
		if err != nil || status != 200 {
			t.Fatalf("status=%d err=%v", status, err)
		}
		offers := decodeJSON[[]map[string]any](t, body)
		count := 0
		for _, o := range offers {
			if o["uuid"] == "push-1" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("expected exactly one row for uuid push-1 after a repost, found %d", count)
		}
		if findOfferByUUID(t, offers, "push-1")["price"] != float64(999) {
			t.Error("repost did not overwrite the price in place")
		}
	})

	t.Run("422 on a non-array body", func(t *testing.T) {
		status, _, err := srv.PostJSON("/api/offers", map[string]any{"not": "an array"})
		if err != nil {
			t.Fatalf("request error: %v", err)
		}
		if status != 422 {
			t.Errorf("status = %d, want 422", status)
		}
	})
}

// TestPushedOfferSurvivesAStaleSnapshotImport is the end-to-end shape of
// the reason POST /api/offers exists at all.
//
// The plugin rewrites trades.json only every OfferTracker's
// COMPACT_EVERY_N_EVENTS (20) events, so the file on disk lags the offers
// it has already pushed -- that lag is precisely the window OfferPusher
// was added to close. But the server re-imports that same file on every
// LiveRemaining call, and an unconditional upsert would let the lagging
// snapshot win: a completed flip reverts to "still buying", disappearing
// from /api/flips, keeping its gold counted as committed, and dropping its
// units off the 4h buy-limit tally. It heals at the next compaction, which
// is what makes it read as flakiness rather than as a bug.
//
// /api/quote is the trigger here because it calls LiveRemaining
// unconditionally. POST /api/offers only refreshes the budget once the
// scheduler has a populated pick cache, which is not deterministic from
// outside the process.
//
// The ordering below is the one that survives the import gate, and it is
// also the honest one. The gate skips re-reading a file that has not
// changed, so it already suppresses the repeat-import case; what it cannot
// suppress is the real race. A compaction lands, writing the plugin's
// model as of that moment. Offers that go terminal AFTER it are pushed
// straight to the server. The server then reads that already-lagging
// snapshot -- the gate lets it through precisely because the file did just
// change -- and without a monotonic upsert those later pushes are undone.
// So: server up, snapshot appears, push, read.
func TestPushedOfferSurvivesAStaleSnapshotImport(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.SeedMarket(t, harness.LoadMarketJSONL(t, "testdata/market/five_minute.jsonl"))

	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0)

	// The plugin compacts: trades.json now holds its model as of that
	// write, in which the offer is still open at 5 of 100 units.
	w.WriteTrades(t, harness.PluginJSON([]harness.TradeOffers{{
		ItemID: 561, Name: "Nature rune",
		Offers: []map[string]any{harness.PluginOffer(
			"stale-1", true, 145, 5, "BUYING", nil,
			harness.PluginOfferOpts{TQIT: int64ptr(100), Started: int64ptr(1787272000000)},
		)},
	}}))

	// The offer then fills and is pushed, well before the next compaction
	// would put it in the file.
	status, body, err := srv.PostJSON("/api/offers", []map[string]any{{
		"id": 561, "name": "Nature rune", "offer": harness.PluginOffer(
			"stale-1", true, 145, 100, "BOUGHT", int64ptr(1787273000000),
			harness.PluginOfferOpts{TQIT: int64ptr(100)},
		),
	}})
	if err != nil || status != 200 {
		t.Fatalf("POST /api/offers: status=%d err=%v body=%s", status, err, body)
	}

	// Force a LiveRemaining, which re-reads the now-lagging trades.json.
	status, body, err = srv.GetJSON("/api/quote/561" + defaultHorizonQuery)
	if err != nil || status != 200 {
		t.Fatalf("GET /api/quote/561: status=%d err=%v body=%s", status, err, body)
	}

	status, body, err = srv.GetJSON("/api/offers")
	if err != nil || status != 200 {
		t.Fatalf("GET /api/offers: status=%d err=%v", status, err)
	}
	got := findOfferByUUID(t, decodeJSON[[]map[string]any](t, body), "stale-1")
	if got["state"] != "BOUGHT" || got["qty_filled"] != float64(100) {
		t.Errorf("re-importing a stale trades.json reverted a pushed offer: state=%v qty_filled=%v, want BOUGHT/100",
			got["state"], got["qty_filled"])
	}
}
