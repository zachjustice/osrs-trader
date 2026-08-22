package conformance

import (
	"testing"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

func TestOverridesValidation(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	buy := harness.OfferRow("b1", true, 100, 10, "BOUGHT", int64ptr(1000), harness.OfferRowOpts{ItemID: 1, ItemName: "Fire rune"})
	sell := harness.OfferRow("s1", false, 200, 10, "SOLD", int64ptr(2000), harness.OfferRowOpts{ItemID: 1, ItemName: "Fire rune"})
	w.SeedOffers(t, []harness.GEOffer{buy, sell})
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	t.Run("set then clear via null", func(t *testing.T) {
		status, body, err := srv.PutJSON("/api/overrides/b1", map[string]any{"override": "not_flip"})
		if err != nil || status != 200 {
			t.Fatalf("set: status=%d err=%v body=%s", status, err, body)
		}
		got := decodeJSON[map[string]any](t, body)
		if got["override"] != "not_flip" {
			t.Errorf("override = %v, want not_flip", got["override"])
		}

		status, body, err = srv.PutJSON("/api/overrides/b1", map[string]any{"override": nil})
		if err != nil || status != 200 {
			t.Fatalf("clear: status=%d err=%v body=%s", status, err, body)
		}
		got = decodeJSON[map[string]any](t, body)
		if got["override"] != nil {
			t.Errorf("override = %v, want null after clearing", got["override"])
		}
		status, body, err = srv.GetJSON("/api/offers")
		if err != nil || status != 200 {
			t.Fatalf("GET /api/offers: status=%d err=%v", status, err)
		}
		offers := decodeJSON[[]map[string]any](t, body)
		if findOfferByUUID(t, offers, "b1")["override"] != nil {
			t.Error("cleared override should be stamped null on the offer row")
		}
	})

	t.Run("404 for an unknown uuid", func(t *testing.T) {
		status, _, err := srv.PutJSON("/api/overrides/does-not-exist", map[string]any{"override": "not_flip"})
		if err != nil || status != 404 {
			t.Errorf("status=%d err=%v, want 404", status, err)
		}
	})

	t.Run("422 when the 'override' key is missing entirely", func(t *testing.T) {
		status, _, err := srv.PutJSON("/api/overrides/b1", map[string]any{})
		if err != nil || status != 422 {
			t.Errorf("status=%d err=%v, want 422", status, err)
		}
	})

	t.Run("422 on an invalid override value", func(t *testing.T) {
		status, _, err := srv.PutJSON("/api/overrides/b1", map[string]any{"override": "bogus"})
		if err != nil || status != 422 {
			t.Errorf("status=%d err=%v, want 422", status, err)
		}
	})

	t.Run("body validation runs before the uuid existence check", func(t *testing.T) {
		// An unknown uuid AND an invalid value together must fail on the
		// value (422), not the uuid (404) -- web.go validates the body
		// shape before it ever queries store.OfferExists.
		status, _, err := srv.PutJSON("/api/overrides/also-does-not-exist", map[string]any{"override": "bogus"})
		if err != nil {
			t.Fatalf("request error: %v", err)
		}
		if status != 422 {
			t.Errorf("status = %d, want 422 (validation-before-existence ordering)", status)
		}
	})

	// "not_flip beats force_flip" (plan's API case table): this cannot be
	// exercised through the real black-box API. flip_overrides.override is
	// a single CHECK(IN ('not_flip','force_flip')) column keyed by uuid --
	// one uuid can hold exactly one override value, never both at once, so
	// match_offers's not_flip/force_flip precedence (which matters only
	// when a uuid appears in BOTH sets) is dead code from the API's
	// perspective. Confirmed at the schema level (internal/journal's
	// flip_overrides CREATE TABLE / harness/seed.go's journalSchema, both
	// enforce the same single-value CHECK). Not a harness bug -- just an
	// API-unreachable case; left undeleted so the reasoning is on record.
	t.Run("not_flip beats force_flip -- unreachable via the API (see comment)", func(t *testing.T) {
		t.Skip("flip_overrides.override is single-valued per uuid (CHECK constraint); " +
			"a uuid can never carry both not_flip and force_flip simultaneously through PUT /api/overrides")
	})
}

// TestOverridesNotFlipRemovesLotAndSurfacesAsSpend covers the not_flip
// override's cross-endpoint contract: excluding an offer from matching must
// not make its value vanish -- the lot disappears from /api/flips, and the
// same gold reappears as non-flip income/spend in /api/timeseries.
func TestOverridesNotFlipRemovesLotAndSurfacesAsSpend(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	buy := harness.OfferRow("nf-buy", true, 100, 10, "BOUGHT", int64ptr(1_000_000), harness.OfferRowOpts{ItemID: 7, ItemName: "Loot item"})
	sell := harness.OfferRow("nf-sell", false, 200, 10, "SOLD", int64ptr(2_000_000), harness.OfferRowOpts{ItemID: 7, ItemName: "Loot item"})
	w.SeedOffers(t, []harness.GEOffer{buy, sell})
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	// Before the override: one matched lot.
	status, body, err := srv.GetJSON("/api/flips?item=Loot")
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	before := decodeJSON[flipsResponse](t, body)
	if len(before.Items) != 1 {
		t.Fatalf("expected exactly 1 matched lot before any override, got %+v", before.Items)
	}

	status, _, err = srv.PutJSON("/api/overrides/nf-sell", map[string]any{"override": "not_flip"})
	if err != nil || status != 200 {
		t.Fatalf("PUT override: status=%d err=%v", status, err)
	}

	status, body, err = srv.GetJSON("/api/flips?item=Loot")
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	after := decodeJSON[flipsResponse](t, body)
	if len(after.Items) != 0 {
		t.Errorf("expected the lot to disappear from /api/flips once its sell is marked not_flip, got %+v", after.Items)
	}

	// The excluded sell's value must reappear as non-flip income on
	// /api/timeseries, on its own completion day, net of tax -- same
	// arithmetic as a matched lot's sell side (2% floored tax, item 7 is
	// not in the exempt set).
	status, body, err = srv.GetJSON("/api/timeseries?start=1000&end=3000")
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	ts := decodeJSON[timeseriesResponse](t, body)
	var totalNonFlipIncome int64
	for _, d := range ts.Days {
		totalNonFlipIncome += d.NonFlipIncome
	}
	wantNet := int64(200*10 - (200*2/100)*10) // sell_price*qty - floor(sell_price*0.02)*qty
	if totalNonFlipIncome != wantNet {
		t.Errorf("non_flip_income total = %d, want %d (the not_flip sell's tax-net revenue)", totalNonFlipIncome, wantNet)
	}
}

// TestOverridesForceFlipAdmitsNullCompletion covers force_flip's real
// semantic: an offer with no completed_at_ms (so normally excluded from
// matching entirely, surfaced as "unknown_completion") gets a
// deterministic ordering anchor from its own posted_at_ms and is admitted
// into FIFO matching when forced.
func TestOverridesForceFlipAdmitsNullCompletion(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	posted := int64(500_000)
	// completed_at_ms is nil -- normally excluded from matching outright.
	buy := harness.OfferRow("ff-buy", true, 50, 5, "BOUGHT", nil, harness.OfferRowOpts{
		ItemID: 8, ItemName: "Ambiguous item", PostedAtMs: &posted,
	})
	sell := harness.OfferRow("ff-sell", false, 80, 5, "SOLD", int64ptr(900_000), harness.OfferRowOpts{
		ItemID: 8, ItemName: "Ambiguous item",
	})
	w.SeedOffers(t, []harness.GEOffer{buy, sell})
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	// Before forcing: the null-completion buy can't pair, so there is no
	// lot for this item (only an unmatched sell/buy pair).
	status, body, err := srv.GetJSON("/api/flips?item=Ambiguous")
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	before := decodeJSON[flipsResponse](t, body)
	if len(before.Items) != 0 {
		t.Fatalf("expected no lot before force_flip (buy has no completion time), got %+v", before.Items)
	}

	status, _, err = srv.PutJSON("/api/overrides/ff-buy", map[string]any{"override": "force_flip"})
	if err != nil || status != 200 {
		t.Fatalf("PUT override: status=%d err=%v", status, err)
	}

	status, body, err = srv.GetJSON("/api/flips?item=Ambiguous")
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	after := decodeJSON[flipsResponse](t, body)
	if len(after.Items) != 1 || len(after.Items[0].Lots) != 1 {
		t.Fatalf("expected force_flip to admit the null-completion buy into a matched lot, got %+v", after.Items)
	}
}
