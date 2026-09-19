package matching

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"sort"
	"testing"
	"time"
)

// TestMain pins the process's local zone before any test runs. The fixture
// JSON's "date" fields are calendar days computed from raw epoch-ms offer
// timestamps at localDayKey (matching.go) validation time; that computation
// is deliberately TZ-dependent (see localDayKey's doc comment), so the
// fixture is only a valid contract under the specific zone it was validated
// against. Pinning it here makes the suite deterministic across dev
// machines and CI (which otherwise defaults to UTC) instead of silently
// depending on the ambient TZ of whoever runs `go test`.
func TestMain(m *testing.M) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err)
	}
	time.Local = loc
	os.Exit(m.Run())
}

// fixtureScenario mirrors one entry of testdata/matching_scenarios.json.
// Offers unmarshal straight into []OfferRow since OfferRow's json tags
// match the offer-row shape offerRow() (matching_test.go) builds.
type fixtureScenario struct {
	Name           string          `json:"name"`
	Offers         []OfferRow      `json:"offers"`
	ExcludedUUIDs  []string        `json:"excluded_uuids"`
	ForceFlipUUIDs []string        `json:"force_flip_uuids"`
	TSStartMs      *int64          `json:"ts_start_ms"`
	TSEndMs        *int64          `json:"ts_end_ms"`
	Result         json.RawMessage `json:"result"`
	Summary        json.RawMessage `json:"summary"`
	RankItems      json.RawMessage `json:"rank_items"`
	Timeseries     json.RawMessage `json:"timeseries"`
}

func toSet(ss []string) map[string]struct{} {
	if len(ss) == 0 {
		return nil
	}
	m := make(map[string]struct{}, len(ss))
	for _, s := range ss {
		m[s] = struct{}{}
	}
	return m
}

// asAny decodes JSON bytes into a generic interface{} tree so two JSON
// documents can be compared by value (key order and formatting-independent)
// with reflect.DeepEqual. JSON numbers decode to float64 on both sides, so
// int-vs-float representation differences never cause a false mismatch.
func asAny(t *testing.T, label string, b []byte) interface{} {
	t.Helper()
	var v interface{}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%s: unmarshal: %v (data=%s)", label, err, b)
	}
	return v
}

// canonicalizeMatchResult sorts a decoded "result" object's three lists
// (lots, unmatched_buys, unmatched_sells) by a stable composite key. The
// order MatchOffers processes items in is not part of its contract -- only
// the within-item FIFO order and the exact field values are. Sorting both
// sides the same way before comparing verifies everything the contract
// actually promises without asserting on map/set iteration order.
func canonicalizeMatchResult(v interface{}) interface{} {
	m, ok := v.(map[string]interface{})
	if !ok {
		return v
	}
	sortRows(m, "lots", func(row map[string]interface{}) string {
		return fmt.Sprintf("%v|%v|%v", row["item_id"], row["buy_uuid"], row["sell_uuid"])
	})
	sortRows(m, "unmatched_buys", func(row map[string]interface{}) string {
		return fmt.Sprintf("%v|%v", row["item_id"], row["uuid"])
	})
	sortRows(m, "unmatched_sells", func(row map[string]interface{}) string {
		return fmt.Sprintf("%v|%v", row["item_id"], row["uuid"])
	})
	return m
}

func sortRows(m map[string]interface{}, key string, keyFn func(map[string]interface{}) string) {
	rows, ok := m[key].([]interface{})
	if !ok {
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		ri, _ := rows[i].(map[string]interface{})
		rj, _ := rows[j].(map[string]interface{})
		return keyFn(ri) < keyFn(rj)
	})
}

func assertJSONEqual(t *testing.T, label string, got, want []byte) {
	t.Helper()
	gotV := asAny(t, label+" (got)", got)
	wantV := asAny(t, label+" (want)", want)
	if label == "result" {
		gotV = canonicalizeMatchResult(gotV)
		wantV = canonicalizeMatchResult(wantV)
	}
	if !reflect.DeepEqual(gotV, wantV) {
		t.Errorf("%s mismatch:\n got=%s\nwant=%s", label, got, want)
	}
}

// stripLots drops each ItemSummary's per-lot detail so it compares against
// the fixture's summary shape, which omits "lots" the same way.
func stripLots(items []ItemSummary) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(items))
	for _, g := range items {
		out = append(out, map[string]interface{}{
			"item_id":   g.ItemID,
			"item_name": g.ItemName,
			"qty":       g.Qty,
			"profit":    g.Profit,
			"buy_cost":  g.BuyCost,
			"tax":       g.Tax,
			"lot_count": g.LotCount,
		})
	}
	return out
}

// TestMatchOffersFixtures replays every scenario in
// testdata/matching_scenarios.json (FIFO splitting across buy/sell
// boundaries, the time gate, participation-state filtering, not_flip/
// force_flip overrides, per-unit tax at its boundaries, /api/top-items
// grouping+ROI, and local-day timeseries bucketing) through MatchOffers,
// Summarize, RankItems, and BuildTimeseries.
func TestMatchOffersFixtures(t *testing.T) {
	data, err := os.ReadFile("testdata/matching_scenarios.json")
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	var scenarios []fixtureScenario
	if err := json.Unmarshal(data, &scenarios); err != nil {
		t.Fatalf("parsing fixture: %v", err)
	}
	if len(scenarios) == 0 {
		t.Fatal("fixture is empty")
	}

	for _, sc := range scenarios {
		sc := sc
		t.Run(sc.Name, func(t *testing.T) {
			excluded := toSet(sc.ExcludedUUIDs)
			forced := toSet(sc.ForceFlipUUIDs)

			result := MatchOffers(sc.Offers, excluded, forced, DefaultTaxRules)

			gotResult, err := json.Marshal(result)
			if err != nil {
				t.Fatalf("marshal result: %v", err)
			}
			assertJSONEqual(t, "result", gotResult, sc.Result)

			summary := Summarize(result.Lots)
			gotSummary, err := json.Marshal(struct {
				Items  []map[string]interface{} `json:"items"`
				Totals Totals                   `json:"totals"`
			}{Items: stripLots(summary.Items), Totals: summary.Totals})
			if err != nil {
				t.Fatalf("marshal summary: %v", err)
			}
			assertJSONEqual(t, "summary", gotSummary, sc.Summary)

			ranked := RankItems(result.Lots)
			gotRanked, err := json.Marshal(ranked)
			if err != nil {
				t.Fatalf("marshal rank_items: %v", err)
			}
			assertJSONEqual(t, "rank_items", gotRanked, sc.RankItems)

			ts := BuildTimeseries(result.Lots, result.UnmatchedBuys, result.UnmatchedSells, sc.TSStartMs, sc.TSEndMs, DefaultTaxRules)
			gotTS, err := json.Marshal(ts)
			if err != nil {
				t.Fatalf("marshal timeseries: %v", err)
			}
			assertJSONEqual(t, "timeseries", gotTS, sc.Timeseries)
		})
	}
}
