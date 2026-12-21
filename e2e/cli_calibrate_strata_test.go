package e2e

import (
	"encoding/json"
	"reflect"
	"regexp"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// calibrate-fill's strata report every counted Offer once per leg, by Offer
// origin and outcome, so imported completions, adopted Offers, zero-flow
// windows, early cancellations and gaps are never pooled with or dropped from
// posted passive Offers.

type calibStratumJSON struct {
	Origin          string `json:"origin"`
	Outcome         string `json:"outcome"`
	Offers          int    `json:"offers"`
	ObservationGaps int    `json:"observation_gaps"`
	LegacyEvidence  int    `json:"legacy_evidence"`
	Repriced        int    `json:"repriced"`
	Fill            struct {
		N    int     `json:"n"`
		Low  float64 `json:"low"`
		High float64 `json:"high"`
	} `json:"horizon_fill_fraction"`
	Execution struct {
		Passive    int `json:"passive"`
		Marketable int `json:"marketable"`
		Unknown    int `json:"unknown"`
	} `json:"execution"`
	Suggested struct {
		ActualPriceMean       float64 `json:"actual_price_mean"`
		Linked                int     `json:"linked"`
		Unlinked              int     `json:"unlinked"`
		LinkedActualPriceMean float64 `json:"linked_actual_price_mean"`
		SuggestedPriceMean    float64 `json:"suggested_price_mean"`
		PriceAbove            int     `json:"price_above_suggested"`
		PriceAt               int     `json:"price_at_suggested"`
		PriceBelow            int     `json:"price_below_suggested"`
	} `json:"actual_vs_suggested"`
	OrderSize struct {
		Min    int64   `json:"min"`
		Median float64 `json:"median"`
		Max    int64   `json:"max"`
	} `json:"order_size"`
	Contexts []struct {
		Semantics   *int64 `json:"semantics"`
		TierMinutes *int   `json:"tier_minutes"`
		Offers      int    `json:"offers"`
	} `json:"recommendation_contexts"`
	Concentration struct {
		Items        int     `json:"items"`
		ItemDays     int     `json:"item_days"`
		TopItemShare float64 `json:"top_item_share"`
	} `json:"concentration"`
	Money struct {
		MatchedQty     int64 `json:"matched_qty"`
		BuyCost        int64 `json:"buy_cost"`
		SellRevenueNet int64 `json:"sell_revenue_net"`
		Tax            int64 `json:"tax"`
		Profit         int64 `json:"profit"`
	} `json:"observed_money"`
}

type calibStrataOutJSON struct {
	Evidence struct {
		Unresolved int `json:"unresolved"`
		Duplicate  int `json:"duplicate"`
	} `json:"evidence_exclusions"`
	Buy struct {
		Strata []calibStratumJSON `json:"strata"`
	} `json:"buy"`
	Sell struct {
		Strata []calibStratumJSON `json:"strata"`
	} `json:"sell"`
}

func strataMinute(m int64) *int64 { v := calibrateBase*1000 + m*60_000; return &v }

// seedCalibrateStrataFixture seeds one Offer per stratum. Items 7101-7106
// trade at 90 (sell side 210) in 30 buckets from calibrateBase; item 7107's
// lowest sell stays above its 50 buy, so its window has zero eligible flow.
// p-exact (spent 1000) and s-exact (received 2050) are the one matched pair:
// production rules give sell basis 205/unit, Tax 4/unit = 40, net revenue
// 2010 and profit 1010.
func seedCalibrateStrataFixture(t *testing.T, w *harness.Workdir) {
	t.Helper()
	const otherAccount = "77777777-7777-4777-8777-777777777777"
	var rows []harness.FiveMinuteRow
	for item := 7101; item <= 7107; item++ {
		for i := int64(0); i < 30; i++ {
			low, high := int64(90), int64(210)
			rows = append(rows, harness.FiveMinuteRow{TS: calibrateBase + i*300, ItemID: item,
				AvgLowPrice: &low, AvgHighPrice: &high, LowPriceVolume: 10, HighPriceVolume: 5})
		}
	}
	w.SeedMarket(t, rows)

	imported := calibrateBase * 1000
	w.SeedOffers(t, []harness.GEOffer{
		{UUID: "p-exact", Origin: "posted", ItemID: 7101, ItemName: "A", IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10,
			State: "BOUGHT", PostedAtMs: strataMinute(0), CompletedAtMs: strataMinute(10), Spent: i64p(1000), ImportedAtMs: imported},
		{UUID: "p-bounded", Origin: "posted", ItemID: 7102, ItemName: "B", IsBuy: true, Price: 100, QtyFilled: 6, QtyTotal: 10,
			State: "BUYING", PostedAtMs: strataMinute(0), Spent: i64p(600), ImportedAtMs: imported},
		{UUID: "p-cancel", Origin: "posted", ItemID: 7106, ItemName: "F", IsBuy: true, Price: 100, QtyTotal: 10,
			State: "CANCELLED_BUY", PostedAtMs: strataMinute(0), CompletedAtMs: strataMinute(10), ImportedAtMs: imported},
		{UUID: "p-reprice", Origin: "posted", ItemID: 7106, ItemName: "F", IsBuy: true, Price: 105, QtyFilled: 10, QtyTotal: 10,
			State: "BOUGHT", PostedAtMs: strataMinute(11), CompletedAtMs: strataMinute(20), ImportedAtMs: imported},
		{UUID: "a-exact", Origin: "adopted", ItemID: 7103, ItemName: "C", IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10,
			State: "BOUGHT", PostedAtMs: strataMinute(0), CompletedAtMs: strataMinute(20), ImportedAtMs: imported},
		{UUID: "i-exact", ItemID: 7104, ItemName: "D", IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10,
			State: "BOUGHT", PostedAtMs: strataMinute(0), CompletedAtMs: strataMinute(15), Spent: i64p(900), ImportedAtMs: imported},
		{UUID: "i-bounded", ItemID: 7105, ItemName: "E", IsBuy: true, Price: 100, QtyFilled: 3, QtyTotal: 10,
			State: "BUYING", PostedAtMs: strataMinute(0), ImportedAtMs: imported},
		{UUID: "i-zero", ItemID: 7107, ItemName: "G", IsBuy: true, Price: 50, QtyTotal: 10,
			State: "BUYING", PostedAtMs: strataMinute(0), ImportedAtMs: imported},
		{UUID: "i-missing", ItemID: 7109, ItemName: "I", IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10,
			State: "BOUGHT", ImportedAtMs: imported},
		{UUID: "s-exact", Origin: "posted", ItemID: 7101, ItemName: "A", Price: 200, QtyFilled: 10, QtyTotal: 10,
			State: "SOLD", PostedAtMs: strataMinute(12), CompletedAtMs: strataMinute(30), Spent: i64p(2050), ImportedAtMs: imported},
		// The other Account's ledger reuses UUIDs; its not_flip below would
		// erase the matched money if it leaked.
		{Owner: otherAccount, UUID: "p-exact", ItemID: 7101, ItemName: "A", IsBuy: true, Price: 7, QtyFilled: 999, QtyTotal: 1000,
			State: "BOUGHT", PostedAtMs: strataMinute(0), CompletedAtMs: strataMinute(10), ImportedAtMs: imported},
		{Owner: otherAccount, UUID: "s-exact", ItemID: 7101, ItemName: "A", Price: 9, QtyFilled: 999, QtyTotal: 1000,
			State: "SOLD", PostedAtMs: strataMinute(12), CompletedAtMs: strataMinute(30), ImportedAtMs: imported},
	})
	// Another device adopted p-exact: a paired duplicate counts nowhere.
	w.SeedOffers(t, []harness.GEOffer{{UUID: "p-dup", Origin: "adopted", DuplicateOf: "p-exact", ItemID: 7101, ItemName: "A",
		IsBuy: true, Price: 100, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT", PostedAtMs: strataMinute(0),
		CompletedAtMs: strataMinute(10), Spent: i64p(1000), ImportedAtMs: imported}})
	w.SeedOverrides(t, []harness.FlipOverride{{Owner: otherAccount, UUID: "s-exact", Override: "not_flip", UpdatedAt: 1}})

	obs := func(event, uuid, device, kind, state string, seq, minute, qty int64, unresolved string) harness.GEOfferObservation {
		return harness.GEOfferObservation{EventID: event, OfferUUID: uuid, OfferSeq: seq, ObservedAtMs: *strataMinute(minute),
			QtyFilled: qty, State: state, Kind: kind, ReceivedAtMs: *strataMinute(minute), DeviceID: device, UnresolvedReason: unresolved}
	}
	w.SeedOfferObservations(t, []harness.GEOfferObservation{
		obs("pe-0", "p-exact", "dev-a", "posted", "BUYING", 0, 0, 0, ""),
		obs("pe-1", "p-exact", "dev-a", "snapshot", "BUYING", 1, 5, 0, ""),
		obs("pe-2", "p-exact", "dev-a", "terminal", "BOUGHT", 2, 10, 10, ""),
		obs("pb-0", "p-bounded", "dev-a", "posted", "BUYING", 0, 0, 0, ""),
		obs("pb-x", "p-bounded", "dev-a", "fill_change", "BUYING", 1, 30, 9, "inconsistent_progress"),
		obs("pb-1", "p-bounded", "dev-a", "fill_change", "BUYING", 2, 55, 4, ""),
		obs("pb-2", "p-bounded", "dev-a", "fill_change", "BUYING", 3, 65, 6, ""),
		obs("pc-0", "p-cancel", "dev-a", "posted", "BUYING", 0, 0, 0, ""),
		obs("pc-1", "p-cancel", "dev-a", "terminal", "CANCELLED_BUY", 1, 10, 0, ""),
		obs("pr-0", "p-reprice", "dev-a", "posted", "BUYING", 0, 11, 0, ""),
		obs("pr-1", "p-reprice", "dev-a", "terminal", "BOUGHT", 1, 20, 10, ""),
		obs("pd-0", "p-dup", "dev-b", "snapshot", "BUYING", 0, 1, 10, ""),
		obs("se-0", "s-exact", "dev-a", "posted", "SELLING", 0, 12, 0, ""),
		obs("se-1", "s-exact", "dev-a", "terminal", "SOLD", 1, 30, 10, ""),
	})

	w.SeedRecommendations(t, []harness.Recommendation{{RecommendationID: 1, CreatedAtMs: *strataMinute(-1),
		Semantics: 7, ConfigJSON: map[string]any{"horizon_hours": 2}}})
	w.SeedSuggestions(t, []harness.Suggestion{
		{RecommendationID: 1, ItemID: 7101, Name: "A", BuyPrice: 100, SellPrice: 200, Qty: 10, HorizonHours: 2},
		{RecommendationID: 1, ItemID: 7102, Name: "B", BuyPrice: 95, SellPrice: 200, Qty: 12, HorizonHours: 2},
	})
	pExact, pBounded := "p-exact", "p-bounded"
	w.SeedDecisions(t, []harness.Decision{
		{DecidedAtMs: *strataMinute(-1), RecommendationID: 1, ItemID: 7101, Action: "accept", Buy: 100, Sell: 200, Qty: 10, OfferUUID: &pExact, DecisionID: "d-1"},
		{DecidedAtMs: *strataMinute(-1), RecommendationID: 1, ItemID: 7102, Action: "accept", Buy: 95, Sell: 200, Qty: 12, OfferUUID: &pBounded, DecisionID: "d-2"},
	})
}

func findStratum(t *testing.T, strata []calibStratumJSON, origin, outcome string) calibStratumJSON {
	t.Helper()
	for _, s := range strata {
		if s.Origin == origin && s.Outcome == outcome {
			return s
		}
	}
	t.Fatalf("no %s/%s stratum in %+v", origin, outcome, strata)
	return calibStratumJSON{}
}

func TestCalibrateFillJSONStrata(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateStrataFixture(t, w)

	res := w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1", "--json")
	var out calibStrataOutJSON
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("calibrate-fill --json did not parse: %v\nstdout: %s", err, res.Stdout)
	}

	got := map[string]int{}
	for _, s := range out.Buy.Strata {
		got[s.Origin+"/"+s.Outcome] = s.Offers
	}
	want := map[string]int{
		"posted/exact": 2, "posted/bounded": 1, "posted/early_cancellation": 1,
		"adopted/exact": 1, "imported/exact": 1, "imported/bounded": 1,
		"imported/zero_eligible_flow": 1, "imported/missing_posted_at": 1,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("buy strata = %v, want %v (the paired duplicate counts nowhere)", got, want)
	}
	if out.Evidence.Unresolved != 1 || out.Evidence.Duplicate != 1 {
		t.Errorf("evidence = %+v, want one unresolved and one duplicate observation", out.Evidence)
	}

	exact := findStratum(t, out.Buy.Strata, "posted", "exact")
	if exact.Execution.Passive != 1 || exact.Execution.Unknown != 1 || exact.Execution.Marketable != 0 {
		t.Errorf("posted exact execution = %+v, want one passive, one unknown", exact.Execution)
	}
	if exact.Suggested.Linked != 1 || exact.Suggested.PriceAt != 1 || exact.Suggested.Unlinked != 1 || exact.Suggested.ActualPriceMean != 102.5 {
		t.Errorf("posted exact suggested = %+v", exact.Suggested)
	}
	if len(exact.Contexts) != 2 || exact.Contexts[0].Semantics == nil || *exact.Contexts[0].Semantics != 7 ||
		*exact.Contexts[0].TierMinutes != 240 || exact.Contexts[1].Semantics != nil || exact.Contexts[1].Offers != 1 {
		t.Errorf("posted exact contexts = %+v, want semantics 7 / 240m then one unlinked", exact.Contexts)
	}
	if exact.Concentration.Items != 2 || exact.Concentration.TopItemShare != 0.5 || exact.OrderSize.Median != 10 {
		t.Errorf("posted exact concentration %+v order size %+v", exact.Concentration, exact.OrderSize)
	}
	if m := exact.Money; m.MatchedQty != 10 || m.BuyCost != 1000 || m.SellRevenueNet != 2010 || m.Tax != 40 || m.Profit != 1010 {
		t.Errorf("posted exact buy money = %+v, want the production lot 1000 -> 2010 net, tax 40, profit 1010", m)
	}

	bounded := findStratum(t, out.Buy.Strata, "posted", "bounded")
	if bounded.ObservationGaps != 1 || bounded.Fill.N != 1 || bounded.Fill.Low != 0.4 || bounded.Fill.High != 0.6 {
		t.Errorf("posted bounded = gaps %d fill %+v, want one gap and 0.4..0.6", bounded.ObservationGaps, bounded.Fill)
	}
	if bounded.Suggested.PriceAbove != 1 || bounded.Suggested.SuggestedPriceMean != 95 || bounded.Suggested.LinkedActualPriceMean != 100 {
		t.Errorf("posted bounded suggested = %+v, want actual 100 above suggested 95", bounded.Suggested)
	}
	if c := findStratum(t, out.Buy.Strata, "posted", "early_cancellation"); c.Repriced != 1 || c.Fill.N != 0 {
		t.Errorf("early cancellation = %+v, want repriced and no horizon fill", c)
	}
	if z := findStratum(t, out.Buy.Strata, "imported", "zero_eligible_flow"); z.Fill.N != 1 || z.Fill.High != 0 {
		t.Errorf("zero eligible flow = %+v, want its unfilled horizon kept", z)
	}
	if i := findStratum(t, out.Buy.Strata, "imported", "exact"); i.Execution.Marketable != 1 || i.LegacyEvidence != 1 {
		t.Errorf("imported exact = %+v, want marketable by price improvement, legacy evidence", i)
	}
	if a := findStratum(t, out.Buy.Strata, "adopted", "exact"); a.Execution.Unknown != 1 || a.LegacyEvidence != 1 {
		t.Errorf("adopted exact = %+v, want unknown execution", a)
	}

	if len(out.Sell.Strata) != 1 {
		t.Fatalf("sell strata = %+v, want one posted exact", out.Sell.Strata)
	}
	sell := out.Sell.Strata[0]
	if sell.Origin != "posted" || sell.Outcome != "exact" || sell.Execution.Marketable != 1 || sell.Money.Profit != 1010 || sell.Money.Tax != 40 {
		t.Errorf("sell stratum = %+v", sell)
	}
}

func TestCalibrateFillTextStrata(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateStrataFixture(t, w)

	res := w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1")
	for _, want := range []string{
		"-- strata: every counted Offer by origin and outcome --",
		"execution passive=1 marketable=0 unknown=1",
		"actual 100.0 vs suggested 95.0; price above=1 at=0 below=0",
		"contexts: semantics=7/tier=240m:1 unlinked:1",
		"observed money matched_qty=10 buy_cost=1000 sell_revenue_net=2010 tax=40 profit=1010",
	} {
		if !contains(res.Stdout, want) {
			t.Errorf("report missing %q:\n%s", want, res.Stdout)
		}
	}
	for _, row := range []string{
		`posted\s+exact\s+offers=2 observation_gaps=0 legacy_evidence=0 repriced=0`,
		`posted\s+bounded\s+offers=1 observation_gaps=1`,
		`posted\s+early_cancellation\s+offers=1 observation_gaps=0 legacy_evidence=0 repriced=1`,
		`adopted\s+exact\s+offers=1 observation_gaps=0 legacy_evidence=1`,
		`imported\s+exact\s+offers=1`,
		`imported\s+bounded\s+offers=1`,
		`imported\s+zero_eligible_flow\s+offers=1`,
		`imported\s+missing_posted_at\s+offers=1`,
	} {
		if !regexp.MustCompile(row).MatchString(res.Stdout) {
			t.Errorf("report missing stratum row %q:\n%s", row, res.Stdout)
		}
	}
}
