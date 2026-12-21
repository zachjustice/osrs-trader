package evaluate

import (
	"math"
	"sort"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

// constSeries builds an n-bucket, 5-minute-spaced series with a constant
// bid/ask/volume on every bucket -- enough for cleanLevel (and so
// spreadPlans) to have observed data on both sides without inviting Hampel
// to reject anything, since a genuinely constant series has no outlier to
// find.
func constSeries(n int, bid, ask, vol float64) series.MarketSeries {
	b := make([]float64, n)
	a := make([]float64, n)
	bv := make([]float64, n)
	av := make([]float64, n)
	for i := range b {
		b[i], a[i], bv[i], av[i] = bid, ask, vol, vol
	}
	return series.New(0, Bucket5mSeconds, b, a, bv, av)
}

// nowFor is the `now` a constSeries of n buckets should be evaluated at:
// its last bucket's timestamp, so LevelHalfLifeH recency weighting doesn't
// decay every bucket to (near) zero weight.
func nowFor(n int) float64 {
	return float64(int64(n-1) * Bucket5mSeconds)
}

// --- spreadPlans ---------------------------------------------------------

func TestSpreadPlansWideSpread(t *testing.T) {
	// bid=100, ask=200 -> spread=100, wide enough that every SpreadAlphas
	// point lands on a distinct integer pair.
	s := constSeries(10, 100, 200, 10).Clean()
	now := nowFor(10)

	plans := spreadPlans(s, now)
	want := []spreadPlan{
		{Buy: 100, Sell: 200, Alpha: 0},
		{Buy: 115, Sell: 185, Alpha: 0.15},
		{Buy: 130, Sell: 170, Alpha: 0.30},
		{Buy: 145, Sell: 155, Alpha: 0.45},
	}
	if len(plans) != len(want) {
		t.Fatalf("len(plans) = %d, want %d: %+v", len(plans), len(want), plans)
	}
	for i, w := range want {
		if plans[i] != w {
			t.Errorf("plans[%d] = %+v, want %+v", i, plans[i], w)
		}
	}
	seen := make(map[[2]int]bool)
	for _, p := range plans {
		seen[[2]int{p.Buy, p.Sell}] = true
	}
	if len(seen) != len(plans) {
		t.Errorf("wide-spread plans should all be distinct integer pairs, got %d unique of %d", len(seen), len(plans))
	}
}

func TestSpreadPlansThinSpreadCollapses(t *testing.T) {
	// bid=100, ask=101 -> spread=1. There is nothing to search in a 1gp
	// spread; every alpha should round to the same one or two integers,
	// not four distinct levels.
	s := constSeries(10, 100, 101, 10).Clean()
	now := nowFor(10)

	plans := spreadPlans(s, now)
	if len(plans) != len(SpreadAlphas) {
		t.Fatalf("len(plans) = %d, want %d", len(plans), len(SpreadAlphas))
	}
	seen := make(map[[2]int]bool)
	for _, p := range plans {
		seen[[2]int{p.Buy, p.Sell}] = true
		if p.Buy < 100 || p.Buy > 101 || p.Sell < 100 || p.Sell > 101 {
			t.Errorf("plan %+v escaped the 1gp spread it was anchored on", p)
		}
	}
	if len(seen) > 2 {
		t.Errorf("a 1-2gp spread should collapse to at most 2 distinct pairs, got %d: %v", len(seen), plans)
	}
}

func TestSpreadPlansZeroOrNegativeSpreadIsEmpty(t *testing.T) {
	// Zero-width book.
	zero := constSeries(10, 100, 100, 10).Clean()
	if got := spreadPlans(zero, nowFor(10)); got != nil {
		t.Errorf("zero spread: got %v, want nil", got)
	}

	// Crossed book (ask below bid) -- shouldn't happen in practice, but the
	// spread<=0 guard must still hold since cleanLevel places no floor on
	// the relationship between the two sides.
	crossed := constSeries(10, 101, 100, 10).Clean()
	if got := spreadPlans(crossed, nowFor(10)); got != nil {
		t.Errorf("crossed spread: got %v, want nil", got)
	}
}

func TestSpreadPlansNilAnchorIsEmpty(t *testing.T) {
	// Ask side never trades (zero volume everywhere) -> cleanLevel(Ask)
	// returns nil -> no anchor to spread around.
	n := 10
	bid := make([]float64, n)
	ask := make([]float64, n)
	bidVol := make([]float64, n)
	askVol := make([]float64, n)
	for i := range bid {
		bid[i], bidVol[i] = 100, 10
		ask[i], askVol[i] = math.NaN(), 0
	}
	s := series.New(0, Bucket5mSeconds, bid, ask, bidVol, askVol).Clean()

	if got := spreadPlans(s, nowFor(n)); got != nil {
		t.Errorf("nil ask anchor: got %v, want nil", got)
	}
}

// --- candidatePlans: dedup and the default-off invariant ------------------

// testItemID is a stand-in item id for candidatePlans tests that price
// plans through crossScreen/taxes.GeTaxDefault: it must not be in
// taxes.EXEMPT_ITEMS, since an exempt item pays zero tax and would make
// every crossed pair pass the screen, defeating fixtures built to exercise
// it. 563 is Law rune's real item id, used here because the wide-grid
// design's own worked example is Law rune (see the SpreadAlphas doc
// comment) -- not because these fixtures replay its real market data.
const testItemID = 563

// TestCandidatePlansDedupKeepsQuantileProvenance uses a single-price series
// (bid and ask each constant) so every QGrid quantile collapses onto the
// SAME integer pair a real item never would -- which is exactly what makes
// it a clean collision fixture: SpreadAlphas' alpha=0 point (round(bidRef),
// round(askRef)) is mathematically identical to QGrid's own q=0.50 point
// (both call cleanLevel at q=0.50/1-0.50), so the wide grid's alpha=0
// LEVEL is guaranteed to already be in both level sets, and the cross
// product's (100, 200) pair is guaranteed to collide with a pair QGrid
// already produced. The surviving entry at that pair must be PlanQuantile;
// no PlanSpread entry may appear there.
//
// This also pins the CROSS PRODUCT'S size, not the old diagonal grid's:
// the union of buy levels is {100, 115, 130, 145} and of sell levels is
// {200, 185, 170, 155} (4 each, since SpreadAlphas' alpha=0 level
// duplicates the QGrid level on both sides and every other alpha lands on
// its own distinct level given this wide, 100gp spread) -- 16 combinations,
// minus the one that collides with the existing quantile pair, minus zero
// that fail crossScreen (every combination here nets comfortably positive
// after tax), leaves exactly 15 new PlanSpread entries.
func TestCandidatePlansDedupKeepsQuantileProvenance(t *testing.T) {
	s := constSeries(10, 100, 200, 10).Clean()
	now := nowFor(10)

	plans := candidatePlans(s, now, testItemID, true)

	wantSpreadCount := 15
	wantLen := len(QGrid) + wantSpreadCount
	if len(plans) != wantLen {
		t.Fatalf("len(plans) = %d, want %d (%d QGrid + %d cross-product): %+v",
			len(plans), wantLen, len(QGrid), wantSpreadCount, plans)
	}

	for _, p := range plans {
		if p.Buy == 100 && p.Sell == 200 && p.Source != PlanQuantile {
			t.Errorf("colliding pair (100, 200) has non-quantile provenance: %+v", p)
		}
	}
	spreadCount := 0
	seen := make(map[[2]int]int)
	for _, p := range plans {
		seen[[2]int{p.Buy, p.Sell}]++
		if p.Source == PlanSpread {
			spreadCount++
			if p.Buy == 100 && p.Sell == 200 {
				t.Errorf("spread plan at the colliding pair should have been deduped away: %+v", p)
			}
		}
	}
	if spreadCount != wantSpreadCount {
		t.Errorf("spreadCount = %d, want %d", spreadCount, wantSpreadCount)
	}
	for pair, n := range seen {
		if pair == [2]int{100, 200} {
			continue // the 5 QGrid diagonal plans are never deduped against each other
		}
		if n > 1 {
			t.Errorf("pair %v appears %d times in the cross-product region, want at most 1", pair, n)
		}
	}
}

// TestCandidatePlansCrossProductReachesLawRunePlan is the flaw's own
// motivating case, reconstructed as a fixture: bidRef=124, askRef=126
// (spread=2), the exact numbers from the SpreadAlphas doc comment. The
// series is built so QGrid's own ask quantile at 1-q=0.90 (q=0.10, the
// grid's most aggressive buy point) resolves to 128 -- a level the old
// DIAGONAL spreadPlans grid never reaches, since diagonally buy_k is always
// paired with sell_k from the SAME alpha, and every alpha here rounds sell
// down to 125 or 126 (see TestSpreadPlansWideSpread's sibling arithmetic in
// the doc comment: a=0/0.15 -> (124,126) net 0; a=0.30/0.45 -> (125,125)
// net -2). The cross product instead pairs the spread grid's buy=125 with
// QGrid's sell=128, giving (125, 128), net = 128 - tax(128) - 125 =
// 128 - 2 - 125 = 1 > 0 -- the only tradable aggressive plan this fixture
// produces, and it does not exist at any alpha in the diagonal grid.
func TestCandidatePlansCrossProductReachesLawRunePlan(t *testing.T) {
	const n = 20
	bid := make([]float64, n)
	ask := make([]float64, n)
	bidVol := make([]float64, n)
	askVol := make([]float64, n)
	for i := 0; i < n; i++ {
		bid[i], bidVol[i] = 124, 10
		if i < 18 {
			ask[i] = 126
		} else {
			// The 2 most recent buckets (highest LevelHalfLifeH recency
			// weight) carry the higher ask -- see the comment above for why
			// this specific split makes cleanLevel(Ask, 0.90) resolve to
			// 128 while cleanLevel(Ask, 0.50) stays at 126.
			ask[i] = 128
		}
		askVol[i] = 10
	}
	// Deliberately NOT .Clean()'d: against 18 buckets of a constant 126,
	// the last 2 at 128 have zero local MAD and Hampel (series.HampelK=3.0
	// scaled-MAD units) flags them as outliers and NaNs them out, which
	// would silently erase the very level this fixture exists to produce.
	// candidatePlans/cleanLevel place no requirement on their input having
	// actually been cleaned -- they just read whatever bid/ask/vol arrays
	// they're given -- so a series with nothing to clean is a legitimate,
	// simpler stand-in for one that already went through Clean().
	s := series.New(0, Bucket5mSeconds, bid, ask, bidVol, askVol)
	now := nowFor(n)

	// Sanity-check the anchors this whole fixture is built around before
	// asserting anything about candidatePlans -- if either of these drifts,
	// the rest of the test is testing the wrong series.
	bidRef := cleanLevel(s, now, 0.5, series.Bid)
	askRef := cleanLevel(s, now, 0.5, series.Ask)
	if bidRef == nil || askRef == nil || *bidRef != 124 || *askRef != 126 {
		t.Fatalf("fixture anchors: bidRef=%v askRef=%v, want 124/126", bidRef, askRef)
	}

	sp := spreadPlans(s, now)
	for _, p := range sp {
		if p.Buy == 125 && p.Sell == 128 {
			t.Fatalf("spreadPlans (diagonal) unexpectedly produced (125, 128) directly: %+v -- fixture no longer isolates the cross product", p)
		}
	}

	plans := candidatePlans(s, now, testItemID, true)

	var got *pricePlan
	for i := range plans {
		if plans[i].Buy == 125 && plans[i].Sell == 128 {
			got = &plans[i]
		}
	}
	if got == nil {
		t.Fatalf("candidatePlans did not produce the (125, 128) cross plan: %+v", plans)
	}
	if got.Source != PlanSpread {
		t.Errorf("(125, 128) plan Source = %v, want PlanSpread", got.Source)
	}
	tax := taxes.GeTaxDefault(128, testItemID)
	net := 128 - tax - 125
	if net <= 0 {
		t.Fatalf("test arithmetic error: net = %d, want > 0", net)
	}
}

// TestCrossScreenDropsUnprofitablePairsBeforeEstimatorWork pins crossScreen
// directly against the same net_unit > 0 condition quoteAt applies after
// tax, so the pre-estimator cost-control screen candidatePlans relies on
// cannot silently drift from what quoteAt would have discarded anyway.
func TestCrossScreenDropsUnprofitablePairsBeforeEstimatorWork(t *testing.T) {
	cases := []struct {
		name       string
		buy, sell  int
		wantPasses bool
	}{
		// From the Law rune fixture above: crossed but unprofitable pairs
		// that the doc comment's worked arithmetic already showed net <= 0.
		{"buy125_sell125_net_minus2", 125, 125, false},
		{"buy124_sell125_net_minus1", 124, 125, false},
		{"buy125_sell126_net_minus1", 125, 126, false},
		// The one pair this fixture is built to admit.
		{"buy125_sell128_net_plus1", 125, 128, true},
		// Exactly at the boundary: net == 0 must NOT pass (quoteAt's own
		// guard is `net <= 0`, not `net < 0`).
		{"net_exactly_zero", 124, 126, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := crossScreen(c.buy, c.sell, testItemID)
			if got != c.wantPasses {
				t.Errorf("crossScreen(%d, %d, %d) = %v, want %v", c.buy, c.sell, testItemID, got, c.wantPasses)
			}
			// crossScreen must agree with quoteAt's own net<=0 condition
			// exactly, not merely approximately -- recompute it the way
			// quoteAt does and compare.
			tax := taxes.GeTaxDefault(c.sell, testItemID)
			net := c.sell - tax - c.buy
			want := net > 0
			if got != want {
				t.Errorf("crossScreen diverges from quoteAt's net<=0 condition: crossScreen=%v, net=%d (net>0=%v)", got, net, want)
			}
		})
	}

	// And end-to-end: candidatePlans on the Law rune fixture must not
	// contain any of the unprofitable crossed pairs above, confirming the
	// screen is actually wired into the plan builder and not just correct
	// in isolation.
	const n = 20
	bid := make([]float64, n)
	ask := make([]float64, n)
	bidVol := make([]float64, n)
	askVol := make([]float64, n)
	for i := 0; i < n; i++ {
		bid[i], bidVol[i] = 124, 10
		if i < 18 {
			ask[i] = 126
		} else {
			ask[i] = 128
		}
		askVol[i] = 10
	}
	// Not .Clean()'d -- see the identical fixture's comment in
	// TestCandidatePlansCrossProductReachesLawRunePlan for why.
	s := series.New(0, Bucket5mSeconds, bid, ask, bidVol, askVol)
	now := nowFor(n)
	plans := candidatePlans(s, now, testItemID, true)
	for _, p := range plans {
		if (p.Buy == 125 && p.Sell == 125) || (p.Buy == 124 && p.Sell == 125) || (p.Buy == 125 && p.Sell == 126) {
			t.Errorf("candidatePlans produced a pair crossScreen should have dropped: %+v", p)
		}
	}
}

// TestCandidatePlansPlanCountBounded guards against the wide grid quietly
// becoming the quadratic, unscreened cross product it must never be: a
// naive |buy levels| x |sell levels| cross product over QGrid (5 levels)
// unioned with SpreadAlphas (4 levels) is at most 9 x 9 = 81 pairs before
// any screening, and this bounds candidatePlans' actual output, on a real
// panel of items, far below that. It also reports the measured median so a
// regression that inflates typical plan counts (not just the worst case)
// shows up as a visible number in test output, not just a pass/fail.
func TestCandidatePlansPlanCountBounded(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}

	naiveCrossProductCap := (len(QGrid) + len(SpreadAlphas)) * (len(QGrid) + len(SpreadAlphas))

	var counts []int
	maxCount := 0
	for _, c := range cases {
		s5m := c.Input.S5m.toSeries()
		now := c.Input.Now
		cutoff := now - LookbackHours*3600
		s5mWin := s5m
		if s5m.Len() > 0 {
			s5mWin = s5m.Slice(int64(cutoff), int64(now))
		}
		s5mClean := s5mWin.Clean()

		plans := candidatePlans(s5mClean, now, c.Input.Item.ID, true)
		n := len(plans)
		if n > naiveCrossProductCap {
			t.Errorf("case %q: %d plans exceeds the naive cross-product cap %d -- candidatePlans must never price more than the union cross product", c.Name, n, naiveCrossProductCap)
		}
		counts = append(counts, n)
		if n > maxCount {
			maxCount = n
		}
	}

	sorted := append([]int(nil), counts...)
	sort.Ints(sorted)
	median := sorted[len(sorted)/2]
	if len(sorted)%2 == 0 {
		median = (sorted[len(sorted)/2-1] + sorted[len(sorted)/2]) / 2
	}
	t.Logf("candidatePlans plan count over %d fixture cases: median=%d max=%d (naive cap %d)",
		len(cases), median, maxCount, naiveCrossProductCap)

	// A loose regression guard, not a precise pin: the measured panel
	// median in the doc comment is ~14 (5 QGrid + up to 9 screened cross
	// pairs); this allows headroom for this fixture set's own mix of
	// spreads while still catching a screen that silently stopped
	// screening (which would push the median towards the 81-pair cap).
	if median > 30 {
		t.Errorf("median plan count = %d, want <= 30 -- crossScreen may not be filtering effectively", median)
	}
}

// TestCandidatePlansDefaultOffMatchesQGrid is the default-off invariant,
// asserted directly: for every real-item series in the shared evaluate
// fixture, candidatePlans(..., wideGrid=false) must equal an independent
// recomputation of QGrid's own plans -- same pairs, same Q, same order --
// so this change cannot silently move the output of Evaluate or the
// relative-touch experiment. It deliberately does NOT call candidatePlans
// to build `want`: a bug shared between the production loop and a `want`
// built by calling the same function would pass here and still break the
// invariant.
func TestCandidatePlansDefaultOffMatchesQGrid(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	if len(cases) == 0 {
		t.Fatal("no cases loaded")
	}

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			s5m := c.Input.S5m.toSeries()
			now := c.Input.Now

			cutoff := now - LookbackHours*3600
			s5mWin := s5m
			if s5m.Len() > 0 {
				s5mWin = s5m.Slice(int64(cutoff), int64(now))
			}
			s5mClean := s5mWin.Clean()

			var want []pricePlan
			for _, q := range QGrid {
				buyF := cleanLevel(s5mClean, now, q, series.Bid)
				sellF := cleanLevel(s5mClean, now, 1-q, series.Ask)
				if buyF == nil || sellF == nil {
					continue
				}
				want = append(want, pricePlan{Buy: int(*buyF), Sell: int(*sellF), Q: q, Source: PlanQuantile})
			}

			got := candidatePlans(s5mClean, now, c.Input.Item.ID, false)
			if len(got) != len(want) {
				t.Fatalf("len(got) = %d, len(want) = %d\ngot=%+v\nwant=%+v", len(got), len(want), got, want)
			}
			for i := range got {
				if got[i] != want[i] {
					t.Errorf("plan[%d] = %+v, want %+v", i, got[i], want[i])
				}
			}
		})
	}
}

// TestCandidatePlansOrderingDeterministic pins that repeated calls on the
// same input produce byte-for-byte the same plan slice, in the same order.
// candidatePlans feeds the argmax loop that picks Evaluation.Best, which
// feeds a ranked shortlist -- e2e/cli_run_test.go notes that sort
// stability is load-bearing there for the same reason it is here: an
// unstable order would make "the best-scoring plan" ambiguous whenever two
// plans tie on Score(), and a map-iteration-order bug is exactly the kind
// of thing that stays invisible in a single run.
func TestCandidatePlansOrderingDeterministic(t *testing.T) {
	s := constSeries(10, 100, 200, 10).Clean()
	now := nowFor(10)

	first := candidatePlans(s, now, testItemID, true)
	for i := 0; i < 20; i++ {
		got := candidatePlans(s, now, testItemID, true)
		if len(got) != len(first) {
			t.Fatalf("run %d: len = %d, want %d", i, len(got), len(first))
		}
		for j := range got {
			if got[j] != first[j] {
				t.Fatalf("run %d: plan[%d] = %+v, want %+v (ordering must be deterministic)", i, j, got[j], first[j])
			}
		}
	}
}
