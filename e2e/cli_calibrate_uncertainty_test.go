package e2e

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// calibrate-fill reports censoring bounds (what the horizon observations
// allow) apart from clustered sampling intervals, labels every estimate with
// the semantics and tier it holds, and counts repeated served polls of one
// Market snapshot as one Exposure.

type calibSamplingJSON struct {
	Scheme            string             `json:"scheme"`
	Clusters          int                `json:"clusters"`
	Replicates        int                `json:"replicates"`
	Failed            int                `json:"failed_resamples"`
	NoRoot            int                `json:"no_root_resamples"`
	Supported         bool               `json:"supported"`
	UnsupportedReason *string            `json:"unsupported_reason"`
	Lower             *calibIntervalJSON `json:"censoring_low_sampling_interval"`
	Upper             *calibIntervalJSON `json:"censoring_high_sampling_interval"`
}

type calibEstimateJSON struct {
	Pooled   bool `json:"pooled"`
	Contexts []struct {
		Semantics   *int64 `json:"semantics"`
		TierMinutes *int   `json:"tier_minutes"`
		Offers      int    `json:"offers"`
	} `json:"recommendation_contexts"`
	Offers    int                 `json:"offers"`
	Exact     int                 `json:"exact"`
	Bounded   int                 `json:"bounded"`
	Exposures int                 `json:"exposures"`
	Decisions int                 `json:"decisions"`
	Unlinked  int                 `json:"unlinked"`
	Censoring *calibIntervalJSON  `json:"censoring_bounds"`
	Sampling  []calibSamplingJSON `json:"sampling"`
}

type calibEstimatesOutJSON struct {
	Buy struct {
		ExactZeroBiasCI *calibIntervalJSON  `json:"exact_horizon_zero_bias_ci"`
		Estimates       []calibEstimateJSON `json:"estimates"`
	} `json:"buy"`
}

func estimateSampling(t *testing.T, e calibEstimateJSON, scheme string) calibSamplingJSON {
	t.Helper()
	for _, s := range e.Sampling {
		if s.Scheme == scheme {
			return s
		}
	}
	t.Fatalf("no %s sampling in %+v", scheme, e.Sampling)
	return calibSamplingJSON{}
}

// seedCalibrateUncertaintyFixture spreads twelve days of item 7201 buys, one
// complete and one still open at most 90% filled per day, so every day is an
// item-day cluster and the open Offers leave wide censoring. Twelve days span
// only two or three weekly blocks. Three served polls of one Market snapshot
// on day 0 are accepted twice, linking day 0's two Offers.
func seedCalibrateUncertaintyFixture(t *testing.T, w *harness.Workdir) {
	t.Helper()
	const days = 12
	var rows []harness.FiveMinuteRow
	var offers []harness.GEOffer
	low := int64(90)
	for d := int64(0); d < days; d++ {
		dayStart := calibrateBase + d*86400
		for i := int64(0); i < 12; i++ {
			rows = append(rows, harness.FiveMinuteRow{TS: dayStart + i*300, ItemID: 7201, AvgLowPrice: &low, LowPriceVolume: 100})
		}
		posted, completed := dayStart*1000, dayStart*1000+10*60_000
		open := int64(900)
		if d%2 == 1 {
			open = 800
		}
		offers = append(offers,
			harness.GEOffer{UUID: fmt.Sprintf("exact-%d", d), ItemID: 7201, ItemName: "A", IsBuy: true, Price: 100,
				QtyFilled: 1000, QtyTotal: 1000, State: "BOUGHT", PostedAtMs: &posted, CompletedAtMs: &completed, ImportedAtMs: posted},
			harness.GEOffer{UUID: fmt.Sprintf("open-%d", d), ItemID: 7201, ItemName: "A", IsBuy: true, Price: 100,
				QtyFilled: open, QtyTotal: 1000, State: "BUYING", PostedAtMs: &posted, ImportedAtMs: posted},
		)
	}
	w.SeedMarket(t, rows)
	w.SeedOffers(t, offers)

	snapshot := calibrateBase*1000 - 60_000
	var recs []harness.Recommendation
	var sugs []harness.Suggestion
	for id := int64(1); id <= 3; id++ {
		recs = append(recs, harness.Recommendation{RecommendationID: id, CreatedAtMs: snapshot + id*5_000,
			ScoreGeneratedAtMs: &snapshot, Semantics: 15, ConfigJSON: map[string]any{"horizon_hours": 2}})
		sugs = append(sugs, harness.Suggestion{RecommendationID: id, ItemID: 7201, Name: "A", BuyPrice: 100, SellPrice: 200, Qty: 1000, HorizonHours: 2})
	}
	w.SeedRecommendations(t, recs)
	w.SeedSuggestions(t, sugs)
	exact0, open0 := "exact-0", "open-0"
	w.SeedDecisions(t, []harness.Decision{
		{DecidedAtMs: snapshot + 5_000, RecommendationID: 1, ItemID: 7201, Action: "accept", Buy: 100, Sell: 200, Qty: 1000, OfferUUID: &exact0, DecisionID: "d-1"},
		{DecidedAtMs: snapshot + 15_000, RecommendationID: 3, ItemID: 7201, Action: "accept", Buy: 100, Sell: 200, Qty: 1000, OfferUUID: &open0, DecisionID: "d-2"},
	})
}

func TestCalibrateFillJSONSeparatesCensoringFromSampling(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateUncertaintyFixture(t, w)

	res := w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1", "--json")
	var out calibEstimatesOutJSON
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("calibrate-fill --json did not parse: %v\nstdout: %s", err, res.Stdout)
	}
	est := out.Buy.Estimates
	if len(est) != 3 {
		t.Fatalf("buy estimates = %+v, want pooled, then served and unlinked contexts", est)
	}

	pooled := est[0]
	if !pooled.Pooled || pooled.Offers != 24 || pooled.Exact != 12 || pooled.Bounded != 12 || len(pooled.Contexts) != 2 {
		t.Fatalf("pooled estimate = %+v, want 24 Offers labelled with both contexts", pooled)
	}
	if pooled.Exposures != 1 || pooled.Decisions != 2 || pooled.Unlinked != 22 {
		t.Errorf("pooled exposures=%d decisions=%d unlinked=%d, want three polls of one snapshot as 1 Exposure, 2 Decisions",
			pooled.Exposures, pooled.Decisions, pooled.Unlinked)
	}
	served := est[1]
	if served.Pooled || len(served.Contexts) != 1 || served.Contexts[0].Semantics == nil || *served.Contexts[0].Semantics != 15 ||
		*served.Contexts[0].TierMinutes != 240 || served.Offers != 2 || served.Exposures != 1 || served.Decisions != 2 {
		t.Errorf("served context estimate = %+v, want semantics 15 / 240m with 2 Offers on 1 Exposure", served)
	}
	if unlinked := est[2]; len(unlinked.Contexts) != 1 || unlinked.Contexts[0].Semantics != nil || unlinked.Offers != 22 {
		t.Errorf("unlinked context estimate = %+v", unlinked)
	}

	c := pooled.Censoring
	if c == nil || c.High-c.Low < 0.3 {
		t.Fatalf("pooled censoring bounds = %+v, want a wide interval", c)
	}
	itemDay := estimateSampling(t, pooled, "item_day")
	if !itemDay.Supported || itemDay.UnsupportedReason != nil || itemDay.Clusters != 12 || itemDay.Replicates != 1000 ||
		itemDay.Failed != 0 || itemDay.NoRoot != 0 || itemDay.Lower == nil || itemDay.Upper == nil {
		t.Fatalf("item-day sampling = %+v, want 1000 replicates over 12 clusters", itemDay)
	}
	if itemDay.Lower.High-itemDay.Lower.Low >= c.High-c.Low || itemDay.Upper.High-itemDay.Upper.Low >= c.High-c.Low {
		t.Errorf("sampling intervals %+v / %+v should be narrower than censoring %+v", itemDay.Lower, itemDay.Upper, c)
	}
	block := estimateSampling(t, pooled, "time_block")
	if block.Supported || block.UnsupportedReason == nil || *block.UnsupportedReason != "too_few_clusters" ||
		block.Lower != nil || block.Upper != nil || block.Replicates != 0 {
		t.Errorf("weekly sampling = %+v, want unsupported for too few clusters, no interval", block)
	}
	if s := estimateSampling(t, served, "item_day"); s.Supported || s.Clusters != 1 || s.Lower != nil {
		t.Errorf("served context item-day sampling = %+v, want one cluster, unsupported", s)
	}
}

// TestCalibrateFillJSONTooFewClustersIsUnsupported: the strata fixture is one
// day, so every estimate keeps its censoring bounds but reports no sampling
// interval, and the exact-horizon rate prints no interval either.
func TestCalibrateFillJSONTooFewClustersIsUnsupported(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateStrataFixture(t, w)

	res := w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1", "--json")
	var out calibEstimatesOutJSON
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("calibrate-fill --json did not parse: %v\nstdout: %s", err, res.Stdout)
	}
	if out.Buy.ExactZeroBiasCI != nil {
		t.Errorf("exact-horizon CI = %+v from too few clusters, want none", out.Buy.ExactZeroBiasCI)
	}
	if len(out.Buy.Estimates) == 0 || out.Buy.Estimates[0].Censoring == nil {
		t.Fatalf("buy estimates = %+v, want a pooled estimate with censoring bounds", out.Buy.Estimates)
	}
	for _, e := range out.Buy.Estimates {
		for _, s := range e.Sampling {
			if s.Supported || s.UnsupportedReason == nil || *s.UnsupportedReason != "too_few_clusters" || s.Lower != nil || s.Upper != nil {
				t.Errorf("estimate %+v %s sampling = %+v, want unsupported for too few clusters", e.Contexts, s.Scheme, s)
			}
		}
	}
}

func TestCalibrateFillTextSeparatesCensoringFromSampling(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateUncertaintyFixture(t, w)

	res := w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1")
	for _, want := range []string{
		"-- uncertainty: censoring bounds (identification) vs clustered sampling (95%) --",
		"pooled semantics=15/tier=240m:2 unlinked:22 offers=24 exact=12 bounded=12 exposures=1 decisions=2 unlinked=22",
		"context semantics=15/tier=240m:2 offers=2 exact=1 bounded=1 exposures=1 decisions=2 unlinked=0",
		"    censoring bounds ",
		"item_day sampling: clusters=12 replicates=1000 failed=0 no_root=0 low ",
		"time_block sampling: clusters=",
		"replicates=0 failed=0 no_root=0 unsupported (too_few_clusters)",
	} {
		if !contains(res.Stdout, want) {
			t.Errorf("report missing %q:\n%s", want, res.Stdout)
		}
	}
}
