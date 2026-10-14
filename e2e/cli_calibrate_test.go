package e2e

import (
	"encoding/json"
	"regexp"
	"strconv"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// `flip calibrate-fill` (cmd/flip/calibrate.go, backed by internal/calibrate)
// replays ge_offers against a fixed [posted, posted+horizon] window of
// market.db volume and compares predicted capture (c*V/qty_total) to the
// horizon fill fraction reconstructed from raw cumulative observations (or
// wider legacy bounds), swept over a range of candidate capture rates,
// separately for the buy and sell leg. It never
// writes to either DB, so these tests seed both directly (SYNTHETIC data,
// same technique as TestGradeStatuses in cli_grade_test.go) rather than
// depending on any real captured fixture -- byte-exact control over which
// bucket crosses which offer's price is what makes the discard-bucket and
// zero-bias assertions below deterministic.
//
// calibrateBase is a five_minute bucket boundary (divisible by
// store.BucketSeconds=300, verified by hand: 1_700_001_600 / 300 =
// 5_666_672 exactly) so a window opened at it needs no internal flooring to
// line up with the rows this file seeds.
const calibrateBase = int64(1_700_001_600)

// calibWindowRows builds a dense 12-bucket (1 hour at 300s/bucket) grid for
// one item starting at base, with a single low/high price pinned across
// every bucket and per-bucket volume supplied by lowVolAt/highVolAt (nil ok
// -- an absent key reads as 0, Go's zero value for a nil map lookup). Giving
// every bucket the same crossing/non-crossing price but concentrating
// volume in one bucket (or spreading a non-crossing volume across all of
// them) is what lets a single scored observation carry an exact, hand-
// computed touched volume V while satisfying calibrate's complete-coverage
// requirement (all 12 expected buckets are present).
func calibWindowRows(itemID int, base int64, lowPrice, highPrice int64, lowVolAt, highVolAt map[int]int64) []harness.FiveMinuteRow {
	rows := make([]harness.FiveMinuteRow, 0, 12)
	for i := 0; i < 12; i++ {
		lp, hp := lowPrice, highPrice
		rows = append(rows, harness.FiveMinuteRow{
			TS: base + int64(i)*300, ItemID: itemID,
			AvgLowPrice: &lp, AvgHighPrice: &hp,
			LowPriceVolume:  lowVolAt[i],
			HighPriceVolume: highVolAt[i],
		})
	}
	return rows
}

// allBuckets returns a map with every index 0..11 set to v -- used to give a
// non-crossing price a nonzero volume in every bucket, proving the zero
// touched-volume result comes from the price condition, not from an absence
// of volume.
func allBuckets(v int64) map[int]int64 {
	m := make(map[int]int64, 12)
	for i := 0; i < 12; i++ {
		m[i] = v
	}
	return m
}

func i64p(v int64) *int64 { return &v }

// -- JSON contract, redeclared locally --------------------------------------
//
// e2e is a separate Go module that never imports repo packages (root
// CLAUDE.md, "Test suites") -- these mirror cmd/flip/calibrate.go's
// the command's fields used by these contract tests rather than importing
// them, exactly like gradeJSONOut mirrors grade.go's json* types in
// cli_grade_test.go.

type calibSweepPointJSON struct {
	C    float64 `json:"c"`
	MAE  float64 `json:"mae"`
	Bias float64 `json:"bias"`
}

type calibBiasBoundJSON struct {
	C    float64 `json:"c"`
	Low  float64 `json:"bias_low"`
	High float64 `json:"bias_high"`
}

type calibIntervalJSON struct {
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}

type calibLegacyDiagnosticJSON struct {
	N          int                   `json:"n"`
	NItems     int                   `json:"n_items"`
	Spearman   float64               `json:"spearman"`
	Sweep      []calibSweepPointJSON `json:"sweep"`
	ZeroBias   *float64              `json:"zero_bias_rate"`
	ZeroBiasCI *calibIntervalJSON    `json:"zero_bias_ci"`
}

type calibLegJSON struct {
	N         int                   `json:"n"`
	NItems    int                   `json:"n_items"`
	Spearman  float64               `json:"spearman"`
	Sweep     []calibSweepPointJSON `json:"sweep"`
	NCensored int                   `json:"n_censored"`
	Discards  map[string]int        `json:"discards"`
	Cohorts   struct {
		CompletedWithin int `json:"completed_within_window"`
		CancelledWithin int `json:"cancelled_before_horizon"`
		CompletedAfter  int `json:"completed_after_horizon"`
		CancelledAfter  int `json:"cancelled_after_horizon"`
		StillOpen       int `json:"still_open"`
	} `json:"cohorts"`
	Horizon struct {
		Exact              int `json:"exact"`
		Bounded            int `json:"bounded"`
		ObservationGaps    int `json:"observation_gaps"`
		EarlyCancellations int `json:"early_cancellations"`
		LegacyOffers       int `json:"legacy_offers"`
	} `json:"horizon_cohorts"`
	ExactN           int                       `json:"exact_horizon_n"`
	BoundedN         int                       `json:"bounded_horizon_n"`
	SelectedItems    int                       `json:"selected_item_count"`
	SelectedClusters int                       `json:"selected_item_day_clusters"`
	ExactSpearman    float64                   `json:"exact_horizon_spearman"`
	ExactSweep       []calibSweepPointJSON     `json:"exact_horizon_sweep"`
	BoundsN          int                       `json:"bias_bounds_n"`
	Bounds           []calibBiasBoundJSON      `json:"bias_bounds"`
	ZeroBias         *float64                  `json:"completed_cohort_zero_bias_rate"`
	ZeroBiasCI       *calibIntervalJSON        `json:"completed_cohort_zero_bias_ci"`
	ExactZeroBias    *float64                  `json:"exact_horizon_zero_bias_rate"`
	ExactZeroBiasCI  *calibIntervalJSON        `json:"exact_horizon_zero_bias_ci"`
	RateBounds       *calibIntervalJSON        `json:"zero_bias_capture_rate_interval"`
	Legacy           calibLegacyDiagnosticJSON `json:"legacy_completed_within_diagnostic"`
	Warning          string                    `json:"warning"`
}

type calibOutJSON struct {
	HorizonHours     float64 `json:"horizon_hours"`
	BuyHorizonHours  float64 `json:"buy_horizon_hours"`
	SellHorizonHours float64 `json:"sell_horizon_hours"`
	Evidence         struct {
		Unresolved      int `json:"unresolved"`
		Duplicate       int `json:"duplicate"`
		CrossDevice     int `json:"cross_device"`
		ClockRegression int `json:"clock_regression"`
		Unselected      int `json:"unselected"`
		Unanchored      int `json:"unanchored"`
	} `json:"evidence_exclusions"`
	Buy  calibLegJSON `json:"buy"`
	Sell calibLegJSON `json:"sell"`
}

// seedCalibrateFixture seeds market.db and journal.db with 8 offers, 4 per
// leg, deliberately covering every outcome calibrate-fill's protocol
// recognizes:
//
//   - one CLEAN, scored offer per leg, sized so pred and real cross zero
//     bias at a DIFFERENT candidate rate on each leg (buy ~0.35, sell
//     ~0.70) -- the two legs calibrating differently is the entire reason
//     this command exists (root CLAUDE.md's queue_share entry), so a
//     fixture where they coincided would pass while testing nothing.
//   - one offer per leg with no item row in its window (a single item row
//     far in the future), while other items prove global collection there
//     -> zero_touched_volume, not item-local outside coverage.
//   - one offer per leg with a nil posted_at_ms -> missing_posted_at.
//   - one offer per leg whose price never crosses in its window, despite
//     nonzero volume every bucket -> zero_touched_volume.
//
// None of the 8 offers is censored (every CompletedAtMs sits 10 minutes
// after PostedAtMs, well inside the 1-hour --horizon these tests pass), so
// each leg's discard-reason counts plus N plus NCensored must sum to
// exactly 4 -- the accounting identity TestCalibrateFillAccounting pins.
func seedCalibrateFixture(t *testing.T, w *harness.Workdir) {
	t.Helper()
	base := calibrateBase
	posted := base * 1000
	completed := posted + 600_000 // 10 minutes later, well inside the 1h window

	var rows []harness.FiveMinuteRow

	// -- BUY leg --------------------------------------------------------
	// Clean: buy price 100, V = 2000 (all buckets have avg_low<=100, but
	// only bucket 0 carries volume), qty_total 1000, qty_filled 700 ->
	// real=0.7, R=V/qty_total=2 -> pred_c=min(1,2c) crosses real between
	// c=0.30 (pred .60, bias -.10) and c=0.40 (pred .80, bias +.10):
	// the exact zero-bias solution is 0.35.
	rows = append(rows, calibWindowRows(2001, base, 100, 200, map[int]int64{0: 2000}, nil)...)
	// No item activity: item 2002's only seeded row is ~116 days after the
	// offer's posted_at. Other item rows globally cover the offer window, so
	// this is observed zero touched volume, not missing collection coverage.
	farLP, farHP := int64(100), int64(200)
	rows = append(rows, harness.FiveMinuteRow{
		TS: base + 10_000_000, ItemID: 2002,
		AvgLowPrice: &farLP, AvgHighPrice: &farHP,
		LowPriceVolume: 100, HighPriceVolume: 100,
	})
	// Zero touched volume: avg_low pinned at 200, always > the offer's buy
	// price of 100, so it never crosses despite every bucket carrying
	// volume 500 -- proves the discard is about the price condition, not
	// missing volume.
	rows = append(rows, calibWindowRows(2003, base, 200, 300, allBuckets(500), nil)...)
	// item 2004 (missing posted_at) needs no market rows: classifyOffer
	// checks PostedAtMs before ever touching the store.

	// -- SELL leg ---------------------------------------------------------
	// Clean: sell price 110, V = 1000 (bucket 0 only), qty_total 1000,
	// qty_filled 700 -> real=0.7, R=1 -> pred_c=min(1,c) crosses real
	// between c=0.60 (pred .60, bias -.10) and c=0.80 (pred .80, bias
	// +.10): the exact zero-bias solution is 0.70 -- different from the
	// buy leg's 0.35 on purpose.
	rows = append(rows, calibWindowRows(3001, base, 50, 110, nil, map[int]int64{0: 1000})...)
	// No item activity, same technique as item 2002.
	rows = append(rows, harness.FiveMinuteRow{
		TS: base + 10_000_000, ItemID: 3002,
		AvgLowPrice: &farLP, AvgHighPrice: &farHP,
		LowPriceVolume: 100, HighPriceVolume: 100,
	})
	// Zero touched volume: avg_high pinned at 50, always < the offer's
	// sell price of 110.
	rows = append(rows, calibWindowRows(3003, base, 40, 50, nil, allBuckets(500))...)
	// item 3004 (missing posted_at) needs no market rows.

	w.SeedMarket(t, rows)

	w.SeedOffers(t, []harness.GEOffer{
		{UUID: "buy-clean", ItemID: 2001, ItemName: "BuyClean", IsBuy: true,
			Price: 100, QtyFilled: 700, QtyTotal: 1000, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAtMs: base * 1000},
		{UUID: "buy-outside", ItemID: 2002, ItemName: "BuyOutside", IsBuy: true,
			Price: 100, QtyFilled: 200, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAtMs: base * 1000},
		{UUID: "buy-zero-touch", ItemID: 2003, ItemName: "BuyZeroTouch", IsBuy: true,
			Price: 100, QtyFilled: 200, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAtMs: base * 1000},
		{UUID: "buy-missing-posted", ItemID: 2004, ItemName: "BuyMissingPosted", IsBuy: true,
			Price: 100, QtyFilled: 100, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: nil, CompletedAtMs: nil, ImportedAtMs: base * 1000},

		{UUID: "sell-clean", ItemID: 3001, ItemName: "SellClean", IsBuy: false,
			Price: 110, QtyFilled: 700, QtyTotal: 1000, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAtMs: base * 1000},
		{UUID: "sell-outside", ItemID: 3002, ItemName: "SellOutside", IsBuy: false,
			Price: 110, QtyFilled: 200, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAtMs: base * 1000},
		{UUID: "sell-zero-touch", ItemID: 3003, ItemName: "SellZeroTouch", IsBuy: false,
			Price: 110, QtyFilled: 200, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAtMs: base * 1000},
		{UUID: "sell-missing-posted", ItemID: 3004, ItemName: "SellMissingPosted", IsBuy: false,
			Price: 110, QtyFilled: 100, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: nil, CompletedAtMs: nil, ImportedAtMs: base * 1000},
	})
}

// TestCalibrateFillJSONAccounting is the load-bearing test: it pins the
// accounting identity (every offer considered is scored, censored, or
// attributed to exactly one discard reason, and those counts sum to the
// number of offers seeded for that leg), the specific discard buckets each
// seeded offer must land in, and that the two legs' zero-bias crossings
// differ -- calibrate-fill's whole reason for existing.
func TestCalibrateFillJSONAccounting(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateFixture(t, w)

	res := w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1", "--json")
	var out calibOutJSON
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("calibrate-fill --json did not parse: %v\nstdout: %s", err, res.Stdout)
	}

	if out.HorizonHours != 1 {
		t.Errorf("horizon_hours: got %v, want 1 (the --horizon flag)", out.HorizonHours)
	}
	if out.BuyHorizonHours != 1 || out.SellHorizonHours != 1 {
		t.Errorf("per-leg horizons: buy=%v sell=%v, want 1/1 from compatibility --horizon", out.BuyHorizonHours, out.SellHorizonHours)
	}

	for _, leg := range []struct {
		name string
		l    calibLegJSON
	}{{"buy", out.Buy}, {"sell", out.Sell}} {
		if leg.l.N != 1 {
			t.Errorf("%s.n: got %d, want 1 (one clean scored offer)", leg.name, leg.l.N)
		}
		if leg.l.NItems != 1 {
			t.Errorf("%s.n_items: got %d, want 1", leg.name, leg.l.NItems)
		}
		if leg.l.ExactN != 1 || leg.l.BoundedN != 0 || leg.l.Horizon.Exact != 1 || leg.l.Horizon.Bounded != 0 {
			t.Errorf("%s reconstructed horizon counts: exact=%d bounded=%d cohorts=%+v, want 1/0", leg.name, leg.l.ExactN, leg.l.BoundedN, leg.l.Horizon)
		}
		if leg.l.SelectedItems != 1 || leg.l.SelectedClusters != 1 || leg.l.Horizon.LegacyOffers != 1 {
			t.Errorf("%s reconstructed selection metadata: items=%d clusters=%d cohorts=%+v, want 1/1 and one eligible legacy offer", leg.name, leg.l.SelectedItems, leg.l.SelectedClusters, leg.l.Horizon)
		}
		if leg.l.ExactZeroBias == nil || leg.l.RateBounds == nil {
			t.Errorf("%s reconstructed rates missing: exact=%v interval=%v", leg.name, leg.l.ExactZeroBias, leg.l.RateBounds)
		}
		if leg.l.Cohorts.CompletedWithin != 1 || leg.l.Cohorts.CancelledWithin != 0 ||
			leg.l.Cohorts.CompletedAfter != 0 || leg.l.Cohorts.CancelledAfter != 0 || leg.l.Cohorts.StillOpen != 0 {
			t.Errorf("%s.cohorts: unexpected counts: %+v", leg.name, leg.l.Cohorts)
		}
		if leg.l.BoundsN != 1 {
			t.Errorf("%s.bias_bounds_n: got %d want 1", leg.name, leg.l.BoundsN)
		}
		if leg.l.ZeroBias == nil {
			t.Errorf("%s.completed_cohort_zero_bias_rate: missing", leg.name)
		}
		if leg.l.Warning == "" {
			t.Errorf("%s.warning: expected selection warning", leg.name)
		}
		if len(leg.l.Sweep) == 0 {
			t.Fatalf("%s.sweep: expected a nonempty candidate-rate sweep, got none", leg.name)
		}

		want := map[string]int{
			"missing_posted_at":   1,
			"zero_touched_volume": 2,
		}
		for reason, n := range want {
			if got := leg.l.Discards[reason]; got != n {
				t.Errorf("%s.discards[%q]: got %d, want %d (full discards: %+v)", leg.name, reason, got, n, leg.l.Discards)
			}
		}

		// The accounting identity: every one of the 4 offers seeded for
		// this leg is EITHER in a named cohort or counted under exactly one
		// discard reason -- nothing may be silently dropped or double counted.
		discardTotal := 0
		for _, n := range leg.l.Discards {
			discardTotal += n
		}
		total := leg.l.Cohorts.CompletedWithin + leg.l.Cohorts.CancelledWithin +
			leg.l.Cohorts.CompletedAfter + leg.l.Cohorts.CancelledAfter + leg.l.Cohorts.StillOpen + discardTotal
		if total != 4 {
			t.Errorf("%s: accounting identity broken -- cohorts(%+v) + sum(discards)(%d) = %d, want 4 (offers seeded for this leg): discards=%+v",
				leg.name, leg.l.Cohorts, discardTotal, total, leg.l.Discards)
		}
		if leg.l.NCensored != 0 {
			t.Errorf("%s.n_censored: got %d, want 0 (every seeded offer completes 10min after posting, well inside the 1h window)", leg.name, leg.l.NCensored)
		}

		// Bias must be non-decreasing as c rises: more assumed capture can
		// only predict more fill, never less, for a fixed observation set.
		for i := 1; i < len(leg.l.Sweep); i++ {
			if leg.l.Sweep[i].Bias < leg.l.Sweep[i-1].Bias-1e-9 {
				t.Errorf("%s.sweep: bias not monotone non-decreasing in c: c=%.2f bias=%.4f followed by c=%.2f bias=%.4f",
					leg.name, leg.l.Sweep[i-1].C, leg.l.Sweep[i-1].Bias, leg.l.Sweep[i].C, leg.l.Sweep[i].Bias)
			}
		}
	}

	// Zero-bias crossing: bracketed on both legs, and at the two DIFFERENT
	// rates the fixture was deliberately sized to produce.
	buyRate := *out.Buy.ZeroBias
	if diff := absF(buyRate - 0.35); diff > 0.01 {
		t.Errorf("buy leg zero-bias rate: got %.4f, want ~0.35 (bracketed by c=0.30/0.40)", buyRate)
	}

	sellRate := *out.Sell.ZeroBias
	if diff := absF(sellRate - 0.70); diff > 0.01 {
		t.Errorf("sell leg zero-bias rate: got %.4f, want ~0.70 (bracketed by c=0.60/0.80)", sellRate)
	}

	if absF(buyRate-sellRate) < 0.1 {
		t.Errorf("buy(%.4f) and sell(%.4f) zero-bias rates are too close -- the fixture must give the two legs "+
			"genuinely different calibration answers (that's the reason calibrate-fill reports them separately)",
			buyRate, sellRate)
	}

	// Per-leg flags override the compatibility alias independently.
	res = w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1", "--buy-horizon", "0.5", "--sell-horizon", "0.75", "--json")
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("per-leg calibrate-fill JSON did not parse: %v", err)
	}
	if out.HorizonHours != 0.5 || out.BuyHorizonHours != 0.5 || out.SellHorizonHours != 0.75 {
		t.Errorf("flag precedence horizons: alias=%v buy=%v sell=%v, want 0.5/0.5/0.75", out.HorizonHours, out.BuyHorizonHours, out.SellHorizonHours)
	}
}

// TestCalibrateFillTextOutput checks the human-readable report (no --json):
// it must mention both legs by their exact report labels and must print an
// exact zero-bias diagnostic for each leg, consistent within the report's
// own %.3f rounding with the JSON result.
func TestCalibrateFillTextOutput(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedCalibrateFixture(t, w)

	res := w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1")
	if !contains(res.Stdout, "BUY leg") {
		t.Errorf("expected the report to mention the buy leg (\"BUY leg\"), got:\n%s", res.Stdout)
	}
	if !contains(res.Stdout, "SELL leg") {
		t.Errorf("expected the report to mention the sell leg (\"SELL leg\"), got:\n%s", res.Stdout)
	}

	if !contains(res.Stdout, "diagnostic, not population calibration") {
		t.Errorf("expected selection warning in text report, got:\n%s", res.Stdout)
	}
	if !contains(res.Stdout, "reconstructed eligible-offer bias bounds") {
		t.Errorf("expected censored bounds section in text report, got:\n%s", res.Stdout)
	}
	if !contains(res.Stdout, "reconstructed exact=") || !contains(res.Stdout, "observation_gaps=") || !contains(res.Stdout, "legacy completed-within diagnostic") {
		t.Errorf("expected exact, gap, and legacy cohort labels in text report, got:\n%s", res.Stdout)
	}
	if !contains(res.Stdout, "legacy MAE") || !contains(res.Stdout, "legacy bias") {
		t.Errorf("expected the legacy completed-within candidate-rate sweep, got:\n%s", res.Stdout)
	}
	re := regexp.MustCompile(`completed-cohort zero-bias diagnostic \(exact\): c = ([0-9.]+)`)
	matches := re.FindAllStringSubmatch(res.Stdout, -1)
	if len(matches) != 2 {
		t.Fatalf("expected exactly 2 exact zero-bias lines (one per leg), got %d:\n%s", len(matches), res.Stdout)
	}
	var rates []float64
	for _, m := range matches {
		v, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			t.Fatalf("parse zero-bias rate %q: %v", m[1], err)
		}
		rates = append(rates, v)
	}
	// Same fixture as TestCalibrateFillJSONAccounting: buy ~0.35, sell
	// ~0.70, printed in BUY-then-SELL order.
	if diff := absF(rates[0] - 0.35); diff > 0.01 {
		t.Errorf("buy leg reported zero-bias rate: got %.3f, want ~0.35", rates[0])
	}
	if diff := absF(rates[1] - 0.70); diff > 0.01 {
		t.Errorf("sell leg reported zero-bias rate: got %.3f, want ~0.70", rates[1])
	}
}

func TestCalibrateFillReconstructsRawObservationCohorts(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	const (
		base        = calibrateBase
		postedMS    = base * 1000
		completedMS = postedMS + 30*60*1000
	)

	var market []harness.FiveMinuteRow
	for itemID := 4001; itemID <= 4004; itemID++ {
		market = append(market, calibWindowRows(itemID, base, 90, 110, allBuckets(100), nil)...)
	}
	w.SeedMarket(t, market)
	w.SeedOffers(t, []harness.GEOffer{
		{UUID: "raw-exact", ItemID: 4001, ItemName: "RawExact", IsBuy: true, Price: 100, QtyFilled: 100, QtyTotal: 100, State: "BOUGHT", PostedAtMs: i64p(postedMS), CompletedAtMs: i64p(completedMS), ImportedAtMs: base * 1000},
		{UUID: "raw-bounded", ItemID: 4002, ItemName: "RawBounded", IsBuy: true, Price: 100, QtyFilled: 100, QtyTotal: 100, State: "BOUGHT", PostedAtMs: i64p(postedMS), CompletedAtMs: i64p(completedMS), ImportedAtMs: base * 1000},
		{UUID: "raw-gap", ItemID: 4003, ItemName: "RawGap", IsBuy: true, Price: 100, QtyFilled: 80, QtyTotal: 100, State: "BUYING", PostedAtMs: i64p(postedMS), CompletedAtMs: nil, ImportedAtMs: base * 1000},
		{UUID: "raw-cancel", ItemID: 4004, ItemName: "RawCancel", IsBuy: true, Price: 100, QtyFilled: 20, QtyTotal: 100, State: "CANCELLED_BUY", PostedAtMs: i64p(postedMS), CompletedAtMs: i64p(postedMS + 10*60*1000), ImportedAtMs: base * 1000},
	})
	obs := func(eventID, uuid string, seq, at, qty int64, kind, state string) harness.GEOfferObservation {
		return harness.GEOfferObservation{EventID: eventID, OfferUUID: uuid, OfferSeq: seq, ObservedAtMs: at, QtyFilled: qty, Kind: kind, State: state, ReceivedAtMs: base * 1000}
	}
	w.SeedOfferObservations(t, []harness.GEOfferObservation{
		obs("exact-post", "raw-exact", 0, postedMS, 0, "posted", "BUYING"),
		obs("exact-fill", "raw-exact", 1, postedMS+10*60*1000, 40, "fill_change", "BUYING"),
		obs("exact-snapshot", "raw-exact", 2, postedMS+15*60*1000+1, 40, "snapshot", "BUYING"),
		obs("exact-terminal", "raw-exact", 3, completedMS, 100, "terminal", "BOUGHT"),
		obs("bounded-post", "raw-bounded", 0, postedMS, 0, "posted", "BUYING"),
		obs("bounded-low", "raw-bounded", 1, postedMS+10*60*1000, 20, "snapshot", "BUYING"),
		obs("bounded-high", "raw-bounded", 2, postedMS+15*60*1000+1, 60, "fill_change", "BUYING"),
		obs("bounded-terminal", "raw-bounded", 3, completedMS, 100, "terminal", "BOUGHT"),
		obs("gap-post", "raw-gap", 0, postedMS, 0, "posted", "BUYING"),
		obs("gap-low", "raw-gap", 1, postedMS+5*60*1000, 10, "snapshot", "BUYING"),
		obs("gap-high", "raw-gap", 2, postedMS+30*60*1000, 80, "snapshot", "BUYING"),
		obs("cancel-post", "raw-cancel", 0, postedMS, 0, "posted", "BUYING"),
		obs("cancel-terminal", "raw-cancel", 1, postedMS+10*60*1000, 20, "terminal", "CANCELLED_BUY"),
	})

	res := w.MustRun(t, "", 0, "calibrate-fill", "--buy-horizon", "0.25", "--sell-horizon", "0.25", "--json")
	var out calibOutJSON
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("decode observed calibration: %v\n%s", err, res.Stdout)
	}
	buy := out.Buy
	if buy.ExactN != 1 || buy.BoundedN != 2 || buy.Horizon.Exact != 1 || buy.Horizon.Bounded != 2 || buy.Horizon.ObservationGaps != 1 || buy.Horizon.EarlyCancellations != 1 {
		t.Fatalf("raw horizon cohorts = %+v exact_n=%d bounded_n=%d, want exact=1 bounded=2 gaps=1 early_cancel=1", buy.Horizon, buy.ExactN, buy.BoundedN)
	}
	if buy.BoundsN != 3 || buy.SelectedItems != 3 || buy.SelectedClusters != 3 || buy.Horizon.LegacyOffers != 0 {
		t.Fatalf("raw selected population: bounds=%d items=%d clusters=%d cohorts=%+v, want 3/3/3 with no legacy", buy.BoundsN, buy.SelectedItems, buy.SelectedClusters, buy.Horizon)
	}
	if buy.N != 0 || buy.ZeroBias != nil {
		t.Fatalf("legacy diagnostic changed by raw rows: n=%d rate=%v, want no completed-within legacy survivor", buy.N, buy.ZeroBias)
	}
	if buy.NCensored != 3 {
		t.Fatalf("legacy n_censored = %d, want 3 independently of the 2 reconstructed bounded offers", buy.NCensored)
	}
	if buy.ExactZeroBias == nil || absF(*buy.ExactZeroBias-0.1333) > 0.0001 {
		t.Fatalf("exact zero-bias rate = %v, want 0.1333 from fill=.4 and V/qty=3", buy.ExactZeroBias)
	}
	if buy.RateBounds == nil || absF(buy.RateBounds.Low-0.0778) > 0.0001 || absF(buy.RateBounds.High-0.2) > 0.0001 {
		t.Fatalf("zero-bias bounds = %+v, want 0.0778..0.2 from literal quantity intervals", buy.RateBounds)
	}
	var at010 *calibBiasBoundJSON
	for i := range buy.Bounds {
		if buy.Bounds[i].C == 0.1 {
			at010 = &buy.Bounds[i]
			break
		}
	}
	if at010 == nil || absF(at010.Low-(-0.3)) > 0.0001 || absF(at010.High-0.0667) > 0.0001 {
		t.Fatalf("bias bounds at c=.10 = %+v, want -0.3..0.0667", at010)
	}
	if len(buy.ExactSweep) == 0 || buy.Legacy.N != 0 || len(buy.Legacy.Sweep) != len(buy.Sweep) {
		t.Fatalf("explicit reconstructed/legacy reports missing: exact sweep=%d legacy=%+v alias sweep=%d", len(buy.ExactSweep), buy.Legacy, len(buy.Sweep))
	}

	// Move the horizon forward by exactly one millisecond. The observations at
	// posted+15m+1ms now sit exactly on the boundary, so both become exact. A
	// whole-second truncation would incorrectly return the prior 1/2 cohorts.
	res = w.MustRun(t, "", 0, "calibrate-fill", "--buy-horizon", "0.2500002777777778", "--sell-horizon", "0.25", "--json")
	out = calibOutJSON{}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("decode millisecond-horizon calibration: %v", err)
	}
	buy = out.Buy
	if buy.ExactN != 2 || buy.BoundedN != 1 || buy.Horizon.ObservationGaps != 1 || buy.Horizon.EarlyCancellations != 1 {
		t.Fatalf("millisecond horizon cohorts = exact %d bounded %d, %+v; want 2/1, one gap, one early cancellation",
			buy.ExactN, buy.BoundedN, buy.Horizon)
	}
	if buy.ExactZeroBias == nil || absF(*buy.ExactZeroBias-0.1667) > 0.0001 {
		t.Fatalf("millisecond-horizon exact rate = %v, want 0.1667", buy.ExactZeroBias)
	}

	// 7.5 minutes is not one of this workdir's configured tiers. The same raw
	// rows must still reconstruct it directly, without a materialized tier row.
	res = w.MustRun(t, "", 0, "calibrate-fill", "--buy-horizon", "0.125", "--sell-horizon", "0.125", "--json")
	out = calibOutJSON{}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("decode arbitrary-horizon calibration: %v", err)
	}
	buy = out.Buy
	if out.BuyHorizonHours != 0.125 || buy.ExactN != 0 || buy.BoundedN != 4 || buy.BoundsN != 4 || buy.Horizon.ObservationGaps != 4 || buy.Horizon.EarlyCancellations != 0 {
		t.Fatalf("arbitrary-horizon cohorts: horizon=%v exact=%d bounded=%d bounds=%d cohorts=%+v, want 0.125h, 0/4/4 with 4 gaps and no early cancellation",
			out.BuyHorizonHours, buy.ExactN, buy.BoundedN, buy.BoundsN, buy.Horizon)
	}
	if buy.ExactZeroBias != nil || buy.RateBounds == nil || absF(buy.RateBounds.Low-0.025) > 0.0001 || absF(buy.RateBounds.High-0.4) > 0.0001 {
		t.Fatalf("arbitrary-horizon rates = exact %v bounds %+v, want nil and 0.025..0.4", buy.ExactZeroBias, buy.RateBounds)
	}
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

// -- explicit owner validation and cross-account isolation -----------------

// TestCalibrateFillRequiresAnExplicitAccount pins the three ways of getting
// --user wrong for `calibrate-fill`, mirroring TestRunRequiresAnExplicitAccount
// (cli_run_owner_test.go): omitted, malformed, and naming an account that
// does not exist all fail with a distinct message, before calibration reads
// any personal offer.
func TestCalibrateFillRequiresAnExplicitAccount(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "omitted", args: []string{"calibrate-fill"}, want: "--user is required"},
		{name: "malformed", args: []string{"calibrate-fill", "--user", "not-an-account"}, want: "is not an account id"},
		{name: "nonexistent", args: []string{"calibrate-fill", "--user", "11111111-2222-4333-8444-555555555555"}, want: "no account"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			w.WriteConfig(t, harness.Config{})
			w.SeedDefaultOwner(t) // a real account exists; none of these name it

			res := w.RunRaw(t, "", 0, tc.args...)
			if res.ExitCode == 0 {
				t.Fatalf("expected a nonzero exit, got 0\nstdout:\n%s", res.Stdout)
			}
			if !contains(res.Stderr, tc.want) {
				t.Errorf("stderr = %q, want it to contain %q", res.Stderr, tc.want)
			}
			if !contains(res.Stderr, "flip accounts list") {
				t.Errorf("stderr = %q, want it to point at `flip accounts list`", res.Stderr)
			}
		})
	}
}

// TestCalibrateFillIsolatesOverlappingOfferUUIDAcrossAccounts proves that
// calibrating one Account never reads another Account's offer, even when
// both journaled an offer under the exact same client-supplied uuid.
// ge_offers' primary key is (user_id, uuid) precisely so two Accounts can
// legitimately share a uuid string; an analysis service that forgot the
// user_id half of that key would silently blend them.
func TestCalibrateFillIsolatesOverlappingOfferUUIDAcrossAccounts(t *testing.T) {
	t.Parallel()
	const otherAccount = "66666666-6666-4666-8666-666666666666"
	base := calibrateBase
	posted := base * 1000
	completed := posted + 600_000 // 10 minutes later, well inside the 1h window

	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	// One clean buy offer's coverage: V=2000 in bucket 0 (all buckets
	// present), qty_total 1000. At qty_filled 700 the zero-bias solution is
	// the same 0.35 pinned by seedCalibrateFixture's own "clean" buy case
	// (realized 0.7, R=V/qty_total=2).
	w.SeedMarket(t, calibWindowRows(9001, base, 100, 200, map[int]int64{0: 2000}, nil))

	// SeedOffers only auto-creates the DEFAULT owner; the other Account
	// needs its own users row before a composite FK will accept its offer.
	w.SeedUsers(t, []harness.User{{
		UserID: otherAccount, Email: "other@example.com", DisplayName: "Other",
		Status: "active", Role: "user", CreatedAtMs: 1, UpdatedAtMs: 1,
	}})
	w.SeedOffers(t, []harness.GEOffer{
		{
			UUID: "shared-uuid", ItemID: 9001, ItemName: "Ours", IsBuy: true, Price: 100,
			QtyFilled: 700, QtyTotal: 1000, State: "COMPLETED",
			PostedAtMs: &posted, CompletedAtMs: &completed,
		},
		// The same uuid, for a different Account, with a wildly different
		// realized fraction (999/1000): if this leaked into our cohort, both
		// N and the zero-bias rate below would move.
		{
			Owner: otherAccount, UUID: "shared-uuid", ItemID: 9001, ItemName: "Theirs", IsBuy: true, Price: 100,
			QtyFilled: 999, QtyTotal: 1000, State: "COMPLETED",
			PostedAtMs: &posted, CompletedAtMs: &completed,
		},
	})

	res := w.MustRun(t, "", 0, "calibrate-fill", "--horizon", "1", "--json")
	var out calibOutJSON
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("calibrate-fill --json did not parse: %v\nstdout: %s", err, res.Stdout)
	}
	if out.Buy.N != 1 {
		t.Fatalf("buy.n = %d, want 1 (the other Account's offer, sharing this uuid, must not be counted)", out.Buy.N)
	}
	if out.Buy.ExactZeroBias == nil || absF(*out.Buy.ExactZeroBias-0.35) > 0.0001 {
		t.Fatalf("exact zero-bias rate = %v, want 0.35 from OUR offer's fill=.7 and V/qty=2 (a blended rate would be far higher)", out.Buy.ExactZeroBias)
	}
}

// TestCalibrateFillExcludesUnreliableEvidence: device B reports a timestamp
// earlier than device A's for the same Offer, one device's clock regresses,
// and one row is unresolved. None of it reaches the reconstruction -- both
// Offers still reconstruct exactly as raw-exact does -- and each exclusion
// is counted. The Parent's posted_at is B's earlier report, but A's series is
// measured from A's own posted row: against B's time the horizon would land
// between A's 20 and 40 and stay bounded. A third Offer's device series has
// no posted row, so it has no same-clock anchor and is counted unanchored.
// The raw rows are unchanged afterwards.
func TestCalibrateFillExcludesUnreliableEvidence(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	const (
		base        = calibrateBase
		postedMS    = base * 1000
		completedMS = postedMS + 30*60*1000
		// A's clock runs five minutes ahead of B's.
		skewMS = 5 * 60 * 1000
	)
	var market []harness.FiveMinuteRow
	for itemID := 4101; itemID <= 4103; itemID++ {
		market = append(market, calibWindowRows(itemID, base, 90, 110, allBuckets(100), nil)...)
	}
	w.SeedMarket(t, market)
	w.SeedOffers(t, []harness.GEOffer{
		{UUID: "two-devices", ItemID: 4101, ItemName: "TwoDevices", IsBuy: true, Price: 100, QtyFilled: 100, QtyTotal: 100, State: "BOUGHT", PostedAtMs: i64p(postedMS), CompletedAtMs: i64p(completedMS), ImportedAtMs: base * 1000},
		{UUID: "regressing", ItemID: 4102, ItemName: "Regressing", IsBuy: true, Price: 100, QtyFilled: 100, QtyTotal: 100, State: "BOUGHT", PostedAtMs: i64p(postedMS), CompletedAtMs: i64p(completedMS), ImportedAtMs: base * 1000},
		{UUID: "unanchored", ItemID: 4103, ItemName: "Unanchored", IsBuy: true, Price: 100, QtyFilled: 100, QtyTotal: 100, State: "BOUGHT", PostedAtMs: i64p(postedMS), CompletedAtMs: i64p(completedMS), ImportedAtMs: base * 1000},
	})
	obs := func(eventID, uuid, device string, seq, at, qty int64, kind, state string) harness.GEOfferObservation {
		return harness.GEOfferObservation{EventID: eventID, OfferUUID: uuid, DeviceID: device, OfferSeq: seq, ObservedAtMs: at, QtyFilled: qty, Kind: kind, State: state, ReceivedAtMs: base * 1000}
	}
	unresolved := obs("two-late", "two-devices", "device-a", 5, completedMS+skewMS+10*60*1000, 100, "terminal", "BOUGHT")
	unresolved.UnresolvedReason = "inconsistent_progress"
	w.SeedOfferObservations(t, []harness.GEOfferObservation{
		obs("two-post", "two-devices", "device-a", 0, postedMS+skewMS, 0, "posted", "BUYING"),
		obs("two-fill", "two-devices", "device-a", 1, postedMS+skewMS+7*60*1000, 20, "fill_change", "BUYING"),
		obs("two-fill-more", "two-devices", "device-a", 2, postedMS+skewMS+11*60*1000, 40, "fill_change", "BUYING"),
		obs("two-snapshot", "two-devices", "device-a", 3, postedMS+skewMS+15*60*1000+1, 40, "snapshot", "BUYING"),
		obs("two-terminal", "two-devices", "device-a", 4, completedMS+skewMS, 100, "terminal", "BOUGHT"),
		unresolved,
		// B's clock is minutes behind A's; its posted time is the Parent's.
		obs("two-b", "two-devices", "device-b", 0, postedMS, 0, "posted", "BUYING"),
		obs("reg-post", "regressing", "device-a", 0, postedMS, 0, "posted", "BUYING"),
		obs("reg-fill", "regressing", "device-a", 1, postedMS+10*60*1000, 40, "fill_change", "BUYING"),
		obs("reg-snapshot", "regressing", "device-a", 2, postedMS+15*60*1000+1, 40, "snapshot", "BUYING"),
		obs("reg-step", "regressing", "device-a", 3, postedMS+5*60*1000, 100, "terminal", "BOUGHT"),
		obs("un-fill", "unanchored", "device-a", 0, postedMS+10*60*1000, 40, "fill_change", "BUYING"),
		obs("un-snapshot", "unanchored", "device-a", 1, postedMS+15*60*1000+1, 40, "snapshot", "BUYING"),
		obs("un-terminal", "unanchored", "device-a", 2, completedMS, 100, "terminal", "BOUGHT"),
	})

	res := w.MustRun(t, "", 0, "calibrate-fill", "--buy-horizon", "0.25", "--sell-horizon", "0.25", "--json")
	var out calibOutJSON
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("decode calibration: %v\n%s", err, res.Stdout)
	}
	ev := out.Evidence
	if ev.Unresolved != 1 || ev.Duplicate != 0 || ev.CrossDevice != 1 || ev.ClockRegression != 1 || ev.Unselected != 2 || ev.Unanchored != 1 {
		t.Fatalf("evidence exclusions = %+v, want unresolved=1 cross_device=1 clock_regression=1 unselected=2 unanchored=1", ev)
	}
	if out.Buy.ExactN != 2 || out.Buy.BoundedN != 1 || out.Buy.Horizon.LegacyOffers != 1 {
		t.Fatalf("buy horizon exact=%d bounded=%d legacy=%d, want 2/1/1: two series measured on their own clock, the unanchored one legacy", out.Buy.ExactN, out.Buy.BoundedN, out.Buy.Horizon.LegacyOffers)
	}
	if out.Buy.ExactZeroBias == nil || absF(*out.Buy.ExactZeroBias-0.1333) > 0.0001 {
		t.Fatalf("exact zero-bias rate = %v, want 0.1333 (40 of 100 at A's own posted time + horizon)", out.Buy.ExactZeroBias)
	}

	again := w.MustRun(t, "", 0, "calibrate-fill", "--buy-horizon", "0.25", "--sell-horizon", "0.25", "--json")
	if again.Stdout != res.Stdout {
		t.Fatalf("calibration is not deterministic:\n%s\nvs\n%s", res.Stdout, again.Stdout)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var at int64
	if err := db.QueryRow(`SELECT observed_at_ms FROM ge_offer_observations WHERE event_id = 'two-b'`).Scan(&at); err != nil || at != postedMS {
		t.Fatalf("raw timestamp of two-b = %d, %v; want unchanged", at, err)
	}
	if text := w.MustRun(t, "", 0, "calibrate-fill", "--buy-horizon", "0.25", "--sell-horizon", "0.25"); !contains(text.Stdout, "evidence exclusions: unresolved=1 duplicate=0 cross_device=1 clock_regression=1 unselected=2 unanchored=1") {
		t.Fatalf("text report lacks exclusion counts:\n%s", text.Stdout)
	}
}
