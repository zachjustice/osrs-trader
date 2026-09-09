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
// realized fill fraction (qty_filled/qty_total), swept over a range of
// candidate capture rates, separately for the buy and sell leg. It never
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
// jsonSweepPoint/jsonLeg/jsonCalibrateOut field-for-field rather than
// importing them, exactly like gradeJSONOut mirrors grade.go's json* types
// in cli_grade_test.go.

type calibSweepPointJSON struct {
	C    float64 `json:"c"`
	MAE  float64 `json:"mae"`
	Bias float64 `json:"bias"`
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
	BoundsN  int      `json:"bias_bounds_n"`
	ZeroBias *float64 `json:"completed_cohort_zero_bias_rate"`
	Warning  string   `json:"warning"`
}

type calibOutJSON struct {
	HorizonHours     float64      `json:"horizon_hours"`
	BuyHorizonHours  float64      `json:"buy_horizon_hours"`
	SellHorizonHours float64      `json:"sell_horizon_hours"`
	Buy              calibLegJSON `json:"buy"`
	Sell             calibLegJSON `json:"sell"`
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
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAt: base},
		{UUID: "buy-outside", ItemID: 2002, ItemName: "BuyOutside", IsBuy: true,
			Price: 100, QtyFilled: 200, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAt: base},
		{UUID: "buy-zero-touch", ItemID: 2003, ItemName: "BuyZeroTouch", IsBuy: true,
			Price: 100, QtyFilled: 200, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAt: base},
		{UUID: "buy-missing-posted", ItemID: 2004, ItemName: "BuyMissingPosted", IsBuy: true,
			Price: 100, QtyFilled: 100, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: nil, CompletedAtMs: nil, ImportedAt: base},

		{UUID: "sell-clean", ItemID: 3001, ItemName: "SellClean", IsBuy: false,
			Price: 110, QtyFilled: 700, QtyTotal: 1000, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAt: base},
		{UUID: "sell-outside", ItemID: 3002, ItemName: "SellOutside", IsBuy: false,
			Price: 110, QtyFilled: 200, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAt: base},
		{UUID: "sell-zero-touch", ItemID: 3003, ItemName: "SellZeroTouch", IsBuy: false,
			Price: 110, QtyFilled: 200, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: i64p(posted), CompletedAtMs: i64p(completed), ImportedAt: base},
		{UUID: "sell-missing-posted", ItemID: 3004, ItemName: "SellMissingPosted", IsBuy: false,
			Price: 110, QtyFilled: 100, QtyTotal: 500, State: "COMPLETED",
			PostedAtMs: nil, CompletedAtMs: nil, ImportedAt: base},
	})
}

// TestCalibrateFillJSONAccounting is the load-bearing test: it pins the
// accounting identity (every offer considered is scored, censored, or
// attributed to exactly one discard reason, and those counts sum to the
// number of offers seeded for that leg), the specific discard buckets each
// seeded offer must land in, and that the two legs' zero-bias crossings
// differ -- calibrate-fill's whole reason for existing.
func TestCalibrateFillJSONAccounting(t *testing.T) {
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
	if !contains(res.Stdout, "assumption-free eligible-offer bias bounds") {
		t.Errorf("expected censored bounds section in text report, got:\n%s", res.Stdout)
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

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
