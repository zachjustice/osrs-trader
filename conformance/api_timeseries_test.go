package conformance

import (
	"fmt"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/conformance/harness"
)

type dayRow struct {
	Date          string `json:"date"`
	FlipProfit    int64  `json:"flip_profit"`
	NonFlipIncome int64  `json:"non_flip_income"`
	NonFlipSpend  int64  `json:"non_flip_spend"`
}

type timeseriesResponse struct {
	Days               []dayRow `json:"days"`
	UnrecognizedIncome int64    `json:"unrecognized_income"`
	UnrecognizedSpend  int64    `json:"unrecognized_spend"`
}

func dayKey(t time.Time) string { return t.Format("2006-01-02") }

func dayKeys(resp timeseriesResponse) []string {
	out := make([]string, len(resp.Days))
	for i, d := range resp.Days {
		out[i] = d.Date
	}
	return out
}

func dayByKey(t *testing.T, resp timeseriesResponse, key string) dayRow {
	t.Helper()
	for _, d := range resp.Days {
		if d.Date == key {
			return d
		}
	}
	t.Fatalf("day %q not present in %+v", key, resp.Days)
	return dayRow{}
}

// TestTimeseriesZeroFillAndRangeBounds covers build_timeseries's zero-fill
// rules under all four start/end bound combinations, plus the inverted-range
// and item-param-ignored cases.
//
// FLIP_NOW is pinned, so "today" (the open-ended fill boundary,
// flip/tradelog/matching.py's `_today_end_ms`, routed through clock.now())
// is deterministic: the local calendar day of FLIP_NOW, not the real wall
// clock. Two matched lots are seeded, two days apart, with the pinned "now"
// falling on a third, later, empty day -- this is what makes the
// start-only-vs-neither distinction (fill to today vs. fill only between
// active days) observable.
func TestTimeseriesZeroFillAndRangeBounds(t *testing.T) {
	const nowSec int64 = 1787273002
	now := time.Unix(nowSec, 0)
	dayMinus2 := now.Add(-48 * time.Hour)
	dayMinus1 := now.Add(-24 * time.Hour)

	keyMinus2, keyMinus1, keyToday := dayKey(dayMinus2), dayKey(dayMinus1), dayKey(now)

	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	// Item 1: one lot completing on day-2 (profit 100 after 2% tax: sell
	// 1100*10 - floor(1100*0.02)*10 - buy 1000*10 = 11000-220-10000=780;
	// picked round numbers below to keep the expected math simple instead).
	buyA := harness.OfferRow("ts-buyA", true, 100, 10, "BOUGHT", int64ptr(dayMinus2.UnixMilli()), harness.OfferRowOpts{ItemID: 1, ItemName: "Item A"})
	sellA := harness.OfferRow("ts-sellA", false, 200, 10, "SOLD", int64ptr(dayMinus2.UnixMilli()), harness.OfferRowOpts{ItemID: 1, ItemName: "Item A"})
	buyB := harness.OfferRow("ts-buyB", true, 50, 4, "BOUGHT", int64ptr(dayMinus1.UnixMilli()), harness.OfferRowOpts{ItemID: 2, ItemName: "Item B"})
	sellB := harness.OfferRow("ts-sellB", false, 90, 4, "SOLD", int64ptr(dayMinus1.UnixMilli()), harness.OfferRowOpts{ItemID: 2, ItemName: "Item B"})
	w.SeedOffers(t, []harness.GEOffer{buyA, sellA, buyB, sellB})

	srv := w.StartServer(t, fw.BaseURL(), float64(nowSec), "--plugin-file", w.Path("no-such-plugin.json"))

	get := func(qs string) timeseriesResponse {
		status, body, err := srv.GetJSON("/api/timeseries" + qs)
		if err != nil || status != 200 {
			t.Fatalf("GET /api/timeseries%s: status=%d err=%v body=%s", qs, status, err, body)
		}
		return decodeJSON[timeseriesResponse](t, body)
	}

	t.Run("both bounds given: zero-fill the whole [start,end] range", func(t *testing.T) {
		qs := fmt.Sprintf("?start=%d&end=%d", dayMinus2.Unix(), now.Unix())
		resp := get(qs)
		got := dayKeys(resp)
		if len(got) != 3 {
			t.Fatalf("expected 3 zero-filled days (day-2, day-1, today), got %v", got)
		}
		if dayByKey(t, resp, keyToday).FlipProfit != 0 {
			t.Errorf("today should be zero-filled (no data that day), got %+v", dayByKey(t, resp, keyToday))
		}
	})

	t.Run("start-only (end omitted): fills from start's day up to today", func(t *testing.T) {
		qs := fmt.Sprintf("?start=%d", dayMinus2.Unix())
		resp := get(qs)
		got := dayKeys(resp)
		if len(got) != 3 {
			t.Fatalf("expected fill up to today (3 days), got %v", got)
		}
		if dayByKey(t, resp, keyToday).FlipProfit != 0 {
			t.Errorf("today should be zero-filled, got %+v", dayByKey(t, resp, keyToday))
		}
	})

	t.Run("end-only (start omitted): fills from the first active day up to end", func(t *testing.T) {
		qs := fmt.Sprintf("?end=%d", now.Unix())
		resp := get(qs)
		got := dayKeys(resp)
		if len(got) != 3 {
			t.Fatalf("expected fill from day-2 (first active) through today (end), got %v", got)
		}
	})

	t.Run("neither bound: fills only between the first and last ACTIVE day, not to today", func(t *testing.T) {
		resp := get("")
		got := dayKeys(resp)
		// This is the case that distinguishes "fill to today" (the three
		// cases above) from "fill only within observed activity": with no
		// bound at all, today (which has no data) must NOT appear.
		if len(got) != 2 {
			t.Fatalf("expected exactly 2 days (day-2, day-1) with no bound given, got %v", got)
		}
		for _, k := range []string{keyMinus2, keyMinus1} {
			found := false
			for _, g := range got {
				if g == k {
					found = true
				}
			}
			if !found {
				t.Errorf("expected day %s present, got %v", k, got)
			}
		}
	})

	t.Run("inverted range (start > end): no zero-fill, no data satisfies both bounds", func(t *testing.T) {
		qs := fmt.Sprintf("?start=%d&end=%d", now.Unix(), dayMinus2.Unix())
		resp := get(qs)
		if len(resp.Days) != 0 {
			t.Errorf("an inverted range can satisfy no lot's start<=t<=end, expected zero days, got %+v", resp.Days)
		}
	})

	t.Run("item param is ignored on /api/timeseries", func(t *testing.T) {
		withFilter := get(fmt.Sprintf("?start=%d&end=%d&item=Item%%20A", dayMinus2.Unix(), now.Unix()))
		withoutFilter := get(fmt.Sprintf("?start=%d&end=%d", dayMinus2.Unix(), now.Unix()))
		if dayByKey(t, withFilter, keyMinus1).FlipProfit != dayByKey(t, withoutFilter, keyMinus1).FlipProfit {
			t.Errorf("item= should not scope /api/timeseries (Item B's day should still show its profit): "+
				"with filter=%v without=%v", dayByKey(t, withFilter, keyMinus1), dayByKey(t, withoutFilter, keyMinus1))
		}
	})

	t.Run("day totals agree with /api/flips", func(t *testing.T) {
		status, body, err := srv.GetJSON(fmt.Sprintf("/api/flips?start=%d&end=%d", dayMinus2.Unix(), now.Unix()))
		if err != nil || status != 200 {
			t.Fatalf("GET /api/flips: status=%d err=%v", status, err)
		}
		flips := decodeJSON[flipsResponse](t, body)

		resp := get(fmt.Sprintf("?start=%d&end=%d", dayMinus2.Unix(), now.Unix()))
		var sumFlipProfit int64
		for _, d := range resp.Days {
			sumFlipProfit += d.FlipProfit
		}
		if sumFlipProfit != flips.Totals.Profit {
			t.Errorf("sum of daily flip_profit (%d) != /api/flips totals.profit (%d)", sumFlipProfit, flips.Totals.Profit)
		}
	})
}

// TestTimeseriesUnrecognizedIsAllTime covers the one deliberate
// range-independence exception: fills with no completion timestamp at all
// (matching.py's reason="unknown_completion") cannot be placed in any day
// bucket, so their value is reported as unrecognized_income/_spend and is
// NEVER range-filtered, unlike everything else this endpoint returns.
func TestTimeseriesUnrecognizedIsAllTime(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	// completed_at_ms nil AND posted_at_ms nil: no deterministic ordering
	// anchor at all, so even a force_flip override could not admit it --
	// it can only ever surface as unrecognized_income (a SOLD offer with no
	// completion time is nonsensical in practice, but the API must not
	// silently drop its value).
	unknownSell := harness.OfferRow("unk-sell", false, 500, 3, "SOLD", nil, harness.OfferRowOpts{ItemID: 9, ItemName: "Weird item"})
	w.SeedOffers(t, []harness.GEOffer{unknownSell})
	srv := w.StartServer(t, fw.BaseURL(), 1787273002.0, "--plugin-file", w.Path("no-such-plugin.json"))

	// A narrow, unrelated range: if unrecognized_income were range-filtered,
	// this would come back 0. It must not.
	status, body, err := srv.GetJSON("/api/timeseries?start=1&end=2")
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	resp := decodeJSON[timeseriesResponse](t, body)
	wantNet := int64(500*3 - (500*2/100)*3) // sell_price*qty - floor(sell_price*0.02)*qty, item 9 not exempt
	if resp.UnrecognizedIncome != wantNet {
		t.Errorf("unrecognized_income = %d, want %d, and it must be the same regardless of start/end", resp.UnrecognizedIncome, wantNet)
	}

	status, body, err = srv.GetJSON("/api/timeseries")
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	resp2 := decodeJSON[timeseriesResponse](t, body)
	if resp2.UnrecognizedIncome != resp.UnrecognizedIncome {
		t.Errorf("unrecognized_income changed across different ranges (%d vs %d); it must be all-time", resp.UnrecognizedIncome, resp2.UnrecognizedIncome)
	}
}
