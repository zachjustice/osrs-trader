package conformance

import (
	"testing"

	"github.com/zachjustice/osrs-trader/conformance/harness"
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
