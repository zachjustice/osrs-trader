package estimators

import (
	"math"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// startGrid is the censor-safe start population every predict estimator on
// the buy leg shares: the dense grid of historical moments an offer at
// `level` could have been placed at, each with a forward window, plus the
// per-bucket facts needed to score that window.
//
// It exists so the touch probability, the wait, the expected fill quantity
// and the fill time are all read off ONE population. They used to be two
// (probability and wait shared a body; nothing else existed), and the
// package's central rule — one fill walker, everything else proven equal
// to it — only holds if the estimators cannot disagree about which starts
// they are averaging over.
type startGrid struct {
	// prices is the side's raw price per bucket, NaN where the bucket had
	// no trade on that side (vol < 1). Every touch predicate in this file
	// reads it, so "a trade is a trade" (package doc, Rule 3) is enforced
	// once rather than per estimator.
	prices []float64
	// vols is the side's per-bucket volume, 0 where prices is NaN.
	vols []float64
	// touchedVol is the running total of vols over TOUCHING buckets:
	// touchedVol[i+1] - touchedVol[k+1] is the volume that traded at or
	// through level in buckets k+1..i.
	//
	// Volumes are integers, so every entry is an exact float64 integer and
	// every difference of two entries is exact. That is the whole reason
	// the quantity questions can be answered by subtraction instead of by
	// re-walking each window: no partial-sum rounding accumulates into the
	// answer. See FillCurve.At for what that exactness does and does not
	// buy against SimulateFlip.
	touchedVol []float64
	// ext[k] is the forward-window extreme over buckets k+1..k+w, NaN when
	// that whole window is empty.
	ext []float64
	// nextTouch[i] is the first index >= i whose bucket touches level, or
	// n when none does.
	nextTouch []int

	side   series.Side
	level  float64
	w      int // window length in buckets
	lo, hi int // inclusive range of usable start indices
	// bucketH is one bucket expressed in hours.
	bucketH float64
	// startTs is the unix timestamp of each start in [lo, hi], in order.
	startTs []float64
	// hit[j] reports whether start lo+j touched level inside its window;
	// hits counts the starts that did, so a per-hit buffer is sized once.
	hit  []bool
	hits int
	// weights is the recency weight of each start, half-life =
	// Window.HalfLifeH (internal; matches the reference's start-grid
	// weighting, whose half-life was the window length itself).
	weights []float64
	// empty is true when no usable start population exists at all.
	empty bool
}

// newStartGrid builds the population. An unusable input (too short a
// series, a side that never traded, a window longer than the observed
// span) yields a grid with empty set, not an error — the callers all
// answer "no evidence" for that case, and only an unrecognized side is a
// real error.
func newStartGrid(s series.MarketSeries, side series.Side, level float64, win Window, now float64) (*startGrid, error) {
	g := &startGrid{
		side: side, level: level,
		w:       windowBuckets(win.H, s.BucketS),
		bucketH: float64(s.BucketS) / 3600.0,
		empty:   true,
	}
	n := s.Len()
	if n <= g.w {
		return g, nil
	}

	var kind string
	switch side {
	case series.Bid:
		bid, bidVol := s.Bid(), s.BidVol()
		g.prices, g.vols = maskUntraded(bid, bidVol)
		kind = "min"
	case series.Ask:
		ask, askVol := s.Ask(), s.AskVol()
		g.prices, g.vols = maskUntraded(ask, askVol)
		kind = "max"
	default:
		return nil, unknownSideErr(side)
	}

	g.ext = nanRolling(g.prices, g.w, kind)

	// Censor-safe start population, bounded by THIS side's own observed
	// span. The dense grid may start before the side's first trade and end
	// after its last; the reference lays the grid on the side's own
	// extent, so starts outside [first_obs, last_obs-w] don't exist.
	firstObs, lastObs := -1, -1
	for i, v := range g.prices {
		if !math.IsNaN(v) {
			if firstObs == -1 {
				firstObs = i
			}
			lastObs = i
		}
	}
	if firstObs == -1 {
		return g, nil
	}
	g.lo, g.hi = firstObs, lastObs-g.w
	if g.hi < g.lo {
		return g, nil
	}

	// One backward pass, so dating a start's touch is O(1) below instead
	// of a rescan of its window.
	g.nextTouch = make([]int, n+1)
	g.nextTouch[n] = n
	g.touchedVol = make([]float64, n+1)
	for i := n - 1; i >= 0; i-- {
		if g.touches(i) {
			g.nextTouch[i] = i
		} else {
			g.nextTouch[i] = g.nextTouch[i+1]
		}
	}
	for i := 0; i < n; i++ {
		v := 0.0
		if g.touches(i) {
			v = g.vols[i]
		}
		g.touchedVol[i+1] = g.touchedVol[i] + v
	}

	count := g.hi - g.lo + 1
	g.startTs = make([]float64, count)
	g.hit = make([]bool, count)
	for k := g.lo; k <= g.hi; k++ {
		v := g.ext[k]
		hit := v <= level // NaN <= level is false: no fabricated touch.
		if side == series.Ask {
			hit = v >= level
		}
		g.hit[k-g.lo] = hit
		if hit {
			g.hits++
		}
		g.startTs[k-g.lo] = float64(s.Start + int64(k)*s.BucketS)
	}
	g.weights = decay(g.startTs, now, win.HalfLifeH)
	g.empty = false
	return g, nil
}

// touches is THE touch predicate, in one place: a raw bucket with a trade
// on this side whose price crosses level. NaN comparisons are false either
// way, so a bucket with no trade never counts.
func (g *startGrid) touches(i int) bool {
	if g.side == series.Ask {
		return g.prices[i] >= g.level
	}
	return g.prices[i] <= g.level
}

// maskUntraded blanks a side's price wherever that side had no trade in the
// bucket, and returns the matching volume series with the same holes zeroed.
func maskUntraded(price, vol []float64) (prices, vols []float64) {
	n := len(price)
	prices = make([]float64, n)
	vols = make([]float64, n)
	for i := 0; i < n; i++ {
		if vol[i] >= 1 {
			prices[i] = price[i]
			vols[i] = vol[i]
		} else {
			prices[i] = math.NaN()
		}
	}
	return prices, vols
}

// touchResult reduces the grid to the probability-and-wait pair TouchStats
// reports: the recency-weighted touch fraction, its overlap-capped
// effective sample size, and the recency-weighted median wait among the
// starts that touched.
func (g *startGrid) touchResult() TouchResult {
	if g.empty {
		return TouchResult{Est: Estimate{0, 0}}
	}
	var denom, num float64
	var hitWaits, hitW []float64
	for j, hit := range g.hit {
		w := g.weights[j]
		denom += w
		if !hit {
			continue
		}
		num += w
		// ext[k] covers raw indices k+1..k+w, so the first touch is
		// nextTouch[k+1] and is guaranteed to land inside the window.
		k := g.lo + j
		hitWaits = append(hitWaits, float64(g.nextTouch[k+1]-k)*g.bucketH)
		hitW = append(hitW, w)
	}
	var p float64
	if denom > 0 {
		p = num / denom
	}
	nEff := overlapCapped(g.weights, spanHoursOf(g.startTs), g.windowH())
	var waitH *float64
	if len(hitWaits) > 0 {
		v := weightedMedian(hitWaits, hitW)
		waitH = &v
	}
	return TouchResult{Est: Estimate{p, nEff}, WaitH: waitH}
}

// windowH is the grid's window expressed in hours, from the whole-bucket
// count actually used — not the caller's float, so every downstream
// censoring value agrees with the walk that produced it.
func (g *startGrid) windowH() float64 { return float64(g.w) * g.bucketH }

// FillResult is FillCurve.At's answer for one order size.
//
// Both quantities are CONDITIONAL ON THE PRICE BEING TOUCHED, exactly as
// TouchResult.WaitH is. That is what keeps them composable with P(buy):
// the objective is P(touch) * E[bought | touched] * value, so an
// unconditional expectation here would charge the no-touch case twice.
type FillResult struct {
	// EBought is the recency-weighted mean units acquired inside the
	// window when ordering qty, over the starts that touched. It is
	// bounded above by qty and saturates as qty grows past what the market
	// supplies — which is the property that gives Score(qty) an interior
	// peak instead of a plateau.
	EBought float64
	// FillH is the recency-weighted median hours from the start to the
	// moment the whole order is filled, over the same starts, CENSORED at
	// the window length when the order does not complete. nil when no
	// start touched at all.
	//
	// At qty small enough to clear in the first touching bucket this is
	// exactly TouchResult.WaitH; it diverges upward from there, which is
	// the whole point.
	FillH *float64
	// Complete is the recency-weighted fraction of touched starts whose
	// order finished inside the window. It is reported for auditing, not
	// used in the objective: `flip explain` shows it so a large order's
	// slot cost can be read as "usually finishes" or "usually does not".
	Complete float64
}

// FillCurve answers the two quantity questions for ANY order size against
// one (side, level, window) at a fixed capture rate, without rebuilding
// the start population.
//
// Rebuilding matters because phase 5 SEARCHES over order size: it prices
// twenty candidate quantities per quote, and the expensive part (the
// rolling forward extreme) does not depend on the quantity at all.
//
// captureRate is the share of the volume at your price you win from other
// players. Callers on the live path pass BuyQueueShare. SimulateFlip's
// ReplayFillRate is a different number for a different job (package doc);
// passing it here is only correct in a parity test that is deliberately
// comparing the two.
type FillCurve struct {
	grid        *startGrid
	captureRate float64
}

// NewFillCurve builds the population once. s must be a RAW series (Rule 3).
func NewFillCurve(s series.MarketSeries, side series.Side, level float64, win Window, now, captureRate float64) (*FillCurve, error) {
	g, err := newStartGrid(s, side, level, win, now)
	if err != nil {
		return nil, err
	}
	return &FillCurve{grid: g, captureRate: captureRate}, nil
}

// Touch is the probability-and-wait pair over the same population the fill
// quantities are read off. A caller that wants both takes one curve rather
// than making two calls that could, in principle, disagree about which
// starts exist.
func (c *FillCurve) Touch() TouchResult { return c.grid.touchResult() }

// At answers for one order size.
//
// Per start k, the units acquired are
//
//	min(qty, floor(captureRate * V))
//
// where V is the volume that traded at or through the level in the start's
// forward window. This is SimulateFlip's accounting, stated as a closed
// form: the simulator accumulates captureRate*volume bucket by bucket,
// stops once the accumulator reaches qty, and floors it, which lands on
// the same value because reaching qty implies the floor of the full-window
// total is at least qty.
//
// The two can differ by ONE UNIT and no more. SimulateFlip sums
// separately-rounded products left to right; V here is an exact integer
// difference multiplied once, so the two disagree only when the product
// falls within a float64 ulp of an integer, and then only in the floor.
// TestFillCurveMatchesSimulateFlip pins that bound directly rather than
// asserting an equality that floating-point arithmetic cannot deliver.
func (c *FillCurve) At(qty int) FillResult {
	g := c.grid
	if g.empty || qty <= 0 {
		return FillResult{}
	}
	windowH := g.windowH()
	need := float64(qty)

	var wSum, boughtSum, completeSum float64
	// Sized up front: the sizing search calls At for every candidate
	// quantity, and growing these by append made it most of a scheduler
	// cycle's allocation (#456).
	times, timeW := make([]float64, 0, g.hits), make([]float64, 0, g.hits)
	for j, hit := range g.hit {
		if !hit {
			continue
		}
		w := g.weights[j]
		bought, t, complete := c.atStart(g.lo+j, need, windowH)
		wSum += w
		boughtSum += w * bought
		if complete {
			completeSum += w
		}
		times = append(times, t)
		timeW = append(timeW, w)
	}
	if wSum <= 0 {
		return FillResult{}
	}
	// Clamp to the order size. Every per-start value is already capped at
	// need, so the mean can only exceed it by a rounding of the weighted
	// division — but "expected to buy 10.000000000000005 of the 10 you
	// ordered" is a nonsense the objective would happily multiply by a
	// margin, and a caller comparing EBought against qty to decide whether
	// an order saturates would read it as "not yet".
	eBought := boughtSum / wSum
	if eBought > need {
		eBought = need
	}
	med := weightedMedian(times, timeW)
	return FillResult{
		EBought:  eBought,
		FillH:    &med,
		Complete: completeSum / wSum,
	}
}

// atStart is At's per-start kernel: the units one historical start would
// have acquired, the hours until the order completed (censored at the
// window), and whether it completed at all.
//
// It is separated from At so the parity test can hold it against
// SimulateFlip start by start, rather than comparing two aggregates and
// hoping a disagreement did not cancel out inside them.
func (c *FillCurve) atStart(k int, need, windowH float64) (bought, t float64, complete bool) {
	g := c.grid
	base := g.touchedVol[k+1]
	bought = math.Floor(c.captureRate * (g.touchedVol[k+g.w+1] - base))
	if bought > need {
		bought = need
	}

	// The first bucket at which the accumulated capture reaches the order
	// size. touchedVol is nondecreasing, so this is a binary search over
	// the window rather than a walk of it — which is what makes pricing a
	// whole grid of candidate order sizes affordable.
	off := sort.Search(g.w, func(d int) bool {
		return c.captureRate*(g.touchedVol[k+d+2]-base) >= need
	})
	if off < g.w {
		return bought, float64(off+1) * g.bucketH, true
	}
	return bought, windowH, false
}

// FillLadderPoints is the size of the compact fill summary a Quote carries.
// 33 equally-weighted quantiles resolve the capture distribution to about
// 3% steps, which is finer than the order-size grid anything downstream
// searches over, while staying small enough that tens of thousands of
// quotes can be held in memory or serialised for an experiment panel.
const FillLadderPoints = 33

// FillLadder is a FillCurve reduced to something a Quote can carry: the
// distribution of units ONE historical start would have captured at this
// price over the buy window, as FillLadderPoints equally-weighted
// quantiles, ascending.
//
// It exists because the order size is not fixed at the moment the fill is
// measured. CapQuoteToBudget scales a quote's quantity down to fit gold;
// the min_profit gate asks about a full buy-limit cycle, against whatever
// limit capacity the operator has left; and the sizing search prices a
// whole grid of candidate quantities. All of them need E[bought | qty] at
// a qty the curve was not built for, and none of them can rebuild the
// start population — so the quote carries the shape of it instead of a
// single answer.
//
// Carrying the SHAPE rather than a number is what makes those callers
// re-derive rather than scale. A stored E[bought] would have to be scaled
// linearly, and linear is exactly what this quantity is not.
type FillLadder struct {
	// Captured is the ascending ladder, in units. Empty means no evidence:
	// no historical start touched the price, or the series was too short
	// to lay a start grid on. Bought then answers 0 for every order size,
	// which is the conservative reading — "nothing is known about what
	// fills" must not score as "everything fills".
	Captured []float64
}

// Bought is E[units acquired | the price is touched] for an order of qty:
// the mean of min(qty, captured) over the ladder.
//
// It is bounded above by qty, non-decreasing in qty, and CONCAVE — each
// extra unit ordered is won less often than the one before, because more
// of the ladder is already saturated, and past the deepest historical
// window it stops growing entirely (see Capacity).
//
// Concavity is the property the whole order-sizing model rests on. Without
// it, profit is linear in the order size and there is no size at which
// ordering more stops helping. With it, profit flattens while the slot cost
// keeps rising, and gp/slot-hour turns over.
//
// Both legs need a ladder for that to happen inside the range an operator
// can actually trade. With only the buy side modelled the objective merely
// rose and went flat, and the search had to be TOLD to stop rather than
// finding anything: the buy leg's time is censored at the operator's
// horizon, so the slot cost is bounded however large the order, and a ratio
// of two bounded quantities cannot fall.
//
// The sell ladder is what turns it over, and it does so through the MONEY
// rather than the time: past the depth the sell side can absorb, extra
// units are not merely unpaid, they are charged a mark-out
// (evaluate.Quote.value). Law rune peaks near 3,600 units and reaches
// MINUS 8,466 gp/slot-hr at its 18,000 buy limit. evaluate's
// SizeSearchMinGain records the measured shapes.
func (l FillLadder) Bought(qty float64) float64 {
	if len(l.Captured) == 0 || qty <= 0 {
		return 0
	}
	var sum float64
	for _, c := range l.Captured {
		if c < qty {
			sum += c
		} else {
			sum += qty
		}
	}
	return sum / float64(len(l.Captured))
}

// Capacity is the ladder's ceiling: the expected units captured by an
// unbounded order, i.e. the limit Bought approaches as qty grows. Ordering
// past it buys slot time and nothing else.
func (l FillLadder) Capacity() float64 {
	if len(l.Captured) == 0 {
		return 0
	}
	var sum float64
	for _, c := range l.Captured {
		sum += c
	}
	return sum / float64(len(l.Captured))
}

// Ladder reduces the curve to its carryable summary. The quantiles are
// taken at (j+0.5)/N, the midpoints of N equal-probability bands, so the
// ladder brackets the distribution rather than sitting on one of its
// tails.
func (c *FillCurve) Ladder() FillLadder {
	g := c.grid
	if g.empty {
		return FillLadder{}
	}
	var vals, ws []float64
	for j, hit := range g.hit {
		if !hit {
			continue
		}
		k := g.lo + j
		vals = append(vals, math.Floor(c.captureRate*(g.touchedVol[k+g.w+1]-g.touchedVol[k+1])))
		ws = append(ws, g.weights[j])
	}
	if len(vals) == 0 {
		return FillLadder{}
	}
	return FillLadder{Captured: weightedLadder(vals, ws, FillLadderPoints)}
}

// weightedLadder returns n ascending weighted quantiles of values at the
// midpoints (j+0.5)/n, in one sort rather than n.
func weightedLadder(values, weights []float64, n int) []float64 {
	idx := make([]int, len(values))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return values[idx[a]] < values[idx[b]] })

	var total float64
	for _, w := range weights {
		total += w
	}
	out := make([]float64, n)
	if total <= 0 {
		// Degenerate weights: fall back to the unweighted order, so a
		// fully-decayed start population still reports its shape rather
		// than nothing.
		for j := 0; j < n; j++ {
			p := (float64(j) + 0.5) / float64(n)
			i := int(p * float64(len(idx)))
			if i >= len(idx) {
				i = len(idx) - 1
			}
			out[j] = values[idx[i]]
		}
		return out
	}
	cum := make([]float64, len(idx))
	var running float64
	for i, j := range idx {
		running += weights[j]
		cum[i] = running / total
	}
	pos := 0
	for j := 0; j < n; j++ {
		p := (float64(j) + 0.5) / float64(n)
		for pos < len(cum)-1 && cum[pos] < p {
			pos++
		}
		out[j] = values[idx[pos]]
	}
	return out
}

// --- the sell leg -------------------------------------------------------

// sellConditioning is the censor-safe population RoundTrip conditions on:
// the raw bid buckets that touched the buy price and still have a whole
// sell window of ask history in front of them, with their recency weights.
//
// It is extracted from RoundTrip rather than rebuilt beside it. The sell
// leg's probability, its hold time, its expected sold quantity and its
// completion time must be answers about the SAME set of historical moments
// — the rule the buy leg's startGrid enforces (see its doc comment) — and
// the only way to have that without moving RoundTrip's numbers is for both
// to read one builder. round_trip.json staying green across this extraction
// is the proof that nothing moved.
//
// It deliberately does NOT reuse startGrid. startGrid lays its starts on
// one side's own observed span and scores the outcome on that same side;
// this population is bid-side starts scored against ask-side outcomes, and
// its lower bound is any conditioning bucket rather than the ask side's
// first observation. Forcing the two together would shift p_sell, which is
// a change to the ranking and not to the quantity question being added.
type sellConditioning struct {
	// bid/ask are the raw prices masked to NaN where that side had no trade
	// (vol < 1); askVol is the ask volume with the same holes zeroed.
	bid, ask, askVol []float64
	// idx are the conditioning bucket indices, ascending; ts their unix
	// timestamps; weights their recency weights (half-life = sell window).
	idx     []int
	ts      []float64
	weights []float64
	// w is the sell window in whole buckets, bucketH one bucket in hours.
	w       int
	bucketH float64
	empty   bool
}

// newSellConditioning builds the population. An unusable input (an empty
// series, an ask side that never traded, no censor-safe bid touch) yields
// an empty population rather than an error, because every caller answers
// "no evidence" for that case.
func newSellConditioning(s series.MarketSeries, buy int, sellWin Window, now float64) *sellConditioning {
	c := &sellConditioning{
		w:       windowBuckets(sellWin.H, s.BucketS),
		bucketH: float64(s.BucketS) / 3600.0,
		empty:   true,
	}
	n := s.Len()
	if n == 0 {
		return c
	}
	c.bid, _ = maskUntraded(s.Bid(), s.BidVol())
	c.ask, c.askVol = maskUntraded(s.Ask(), s.AskVol())

	askSpanEnd := lastValidTs(s, c.ask)
	if askSpanEnd == nil {
		return c
	}

	horizonS := float64(c.w) * float64(s.BucketS)
	gridTs := s.Ts()
	buyF := float64(buy)
	for i := 0; i < n; i++ {
		if !(c.bid[i] <= buyF) { // NaN <= buyF is false
			continue
		}
		t := float64(gridTs[i])
		if t+horizonS <= *askSpanEnd+1e-6 {
			c.idx = append(c.idx, i)
			c.ts = append(c.ts, t)
		}
	}
	if len(c.idx) == 0 {
		return c
	}
	c.weights = decay(c.ts, now, sellWin.HalfLifeH)
	c.empty = false
	return c
}

// windowH is the population's sell window in hours, from the whole-bucket
// count actually used.
func (c *sellConditioning) windowH() float64 { return float64(c.w) * c.bucketH }

// SellFillCurve answers the two quantity questions for the SELL leg at any
// position size, over RoundTrip's own conditioning population: how many
// units a position of a given size sheds inside the sell window, and how
// long the whole position takes to clear.
//
// It is the twin of FillCurve, and it exists for the same reason. The sell
// leg of the slot cost had no position size in it anywhere — the model
// priced a thirty-thousand-unit rune position as clearing exactly as fast
// as a one-unit one, and paid net_unit on every bought unit whenever the
// ask price was TOUCHED, however deep the position was. Measured on the
// operator's own terminal sell orders (2026-08, n=626): a sell order under
// a thousand units that ends incomplete has sold NOTHING (median filled
// fraction 0.00), which is a price failure a touch probability already
// models; one of ten thousand units or more has sold 43% of the position,
// which is a depth failure nothing in the model priced.
//
// captureRate is the share of the volume at your price you win from other
// players. Live callers pass SellQueueShare, a DIFFERENT rate than the buy
// side's BuyQueueShare — `flip calibrate-fill` (internal/calibrate) found
// the sell leg's zero-bias capture rate sits consistently ~1.3x above the
// buy leg's, so one shared rate was quietly wrong for one of the two legs.
// SimulateFlip's ReplayFillRate is a different number for a different job
// (package doc); passing it here is only correct in a parity test that is
// deliberately comparing the two.
type SellFillCurve struct {
	cond *sellConditioning
	// sell is the ask level the position is offered at.
	sell float64
	// captureRate is the share of the flow at that level this offer wins.
	captureRate float64
	// touchedVol is the running total of ask volume over buckets whose ask
	// reached sell: touchedVol[i+1] - touchedVol[k+1] is the volume that
	// traded at or through the level in buckets k+1..i. Volumes are
	// integers, so every difference is exact — the same property that lets
	// FillCurve answer by subtraction instead of by re-walking each window.
	touchedVol []float64
	// nextTouch[i] is the first index >= i whose ask reached sell, or n.
	nextTouch []int
}

// NewSellFillCurve builds the population once. s must be a RAW series
// (Rule 3). buy is the bid level the conditioning set is taken at — the
// same value RoundTrip conditions on — and sell the ask level the position
// is offered at.
func NewSellFillCurve(s series.MarketSeries, buy, sell int, sellWin Window, now, captureRate float64) *SellFillCurve {
	c := &SellFillCurve{
		cond: newSellConditioning(s, buy, sellWin, now),
		sell: float64(sell),
	}
	c.captureRate = captureRate
	if c.cond.empty {
		return c
	}
	n := len(c.cond.ask)
	c.touchedVol = make([]float64, n+1)
	c.nextTouch = make([]int, n+1)
	c.nextTouch[n] = n
	for i := n - 1; i >= 0; i-- {
		if c.touches(i) {
			c.nextTouch[i] = i
		} else {
			c.nextTouch[i] = c.nextTouch[i+1]
		}
	}
	for i := 0; i < n; i++ {
		v := 0.0
		if c.touches(i) {
			v = c.cond.askVol[i]
		}
		c.touchedVol[i+1] = c.touchedVol[i] + v
	}
	return c
}

// touches is THE sell-side touch predicate: a raw bucket with an ask trade
// whose price reached the level. NaN >= level is false, so a bucket with no
// ask trade never counts.
func (c *SellFillCurve) touches(i int) bool { return c.cond.ask[i] >= c.sell }

// At answers for one position size, over the conditioning starts whose sell
// price was touched inside the window.
//
// Both quantities are CONDITIONAL ON THE SELL PRICE BEING TOUCHED, exactly
// as RoundTripResult.HoldH is, so they compose with p_sell the same way:
// the objective is p_sell * E[sold | touched] * value.
//
// Per start k, the units sold are min(units, floor(captureRate * V)) where
// V is the ask volume that traded at or through the level in the start's
// forward sell window — SimulateFlip's sell-side accounting stated in
// closed form, with the same one-unit float bound FillCurve.At documents.
func (c *SellFillCurve) At(units int) FillResult {
	if c.cond.empty || units <= 0 {
		return FillResult{}
	}
	windowH := c.cond.windowH()
	need := float64(units)

	var wSum, soldSum, completeSum float64
	var times, timeW []float64
	for j, k := range c.cond.idx {
		if !c.hit(k) {
			continue
		}
		w := c.cond.weights[j]
		sold, t, complete := c.atStart(k, need, windowH)
		wSum += w
		soldSum += w * sold
		if complete {
			completeSum += w
		}
		times = append(times, t)
		timeW = append(timeW, w)
	}
	if wSum <= 0 {
		return FillResult{}
	}
	// Clamp to the position size, for the reason FillCurve.At clamps: every
	// per-start value is already capped at need, so an excess can only come
	// from rounding the weighted division, and "expected to sell 10.000...5
	// of the 10 you hold" is a nonsense the objective would multiply by a
	// margin.
	eSold := soldSum / wSum
	if eSold > need {
		eSold = need
	}
	med := weightedMedian(times, timeW)
	return FillResult{EBought: eSold, FillH: &med, Complete: completeSum / wSum}
}

// hit reports whether conditioning start k saw its sell price touched
// inside the window — buckets k+1..k+w, the identical event RoundTrip
// scores its outcome on.
func (c *SellFillCurve) hit(k int) bool { return c.nextTouch[k+1] <= k+c.cond.w }

// atStart is At's per-start kernel: the units one conditioning start would
// have sold, the hours until the position cleared (censored at the sell
// window), and whether it cleared at all. Separated from At so the parity
// test can hold it against SimulateFlip start by start.
func (c *SellFillCurve) atStart(k int, need, windowH float64) (sold, t float64, complete bool) {
	base := c.touchedVol[k+1]
	sold = math.Floor(c.captureRate * (c.touchedVol[k+c.cond.w+1] - base))
	if sold > need {
		sold = need
	}
	off := sort.Search(c.cond.w, func(d int) bool {
		return c.captureRate*(c.touchedVol[k+d+2]-base) >= need
	})
	if off < c.cond.w {
		return sold, float64(off+1) * c.cond.bucketH, true
	}
	return sold, windowH, false
}

// Ladder reduces the curve to the summary a Quote can carry, on the same
// terms as FillCurve.Ladder: FillLadderPoints equally-weighted quantiles of
// the units ONE conditioning start would have sold, ascending.
//
// A Quote needs the SHAPE and not one expectation for the same reason the
// buy side does — CapQuoteToBudget scales the order down, CycleProfit asks
// about a whole buy-limit cycle, and the sizing search prices a grid of
// candidate sizes, none of which can rebuild the population.
func (c *SellFillCurve) Ladder() FillLadder {
	if c.cond.empty {
		return FillLadder{}
	}
	var vals, ws []float64
	for j, k := range c.cond.idx {
		if !c.hit(k) {
			continue
		}
		vals = append(vals, math.Floor(c.captureRate*(c.touchedVol[k+c.cond.w+1]-c.touchedVol[k+1])))
		ws = append(ws, c.cond.weights[j])
	}
	if len(vals) == 0 {
		return FillLadder{}
	}
	return FillLadder{Captured: weightedLadder(vals, ws, FillLadderPoints)}
}

// Clone returns a copy of l that shares no memory with it, so a holder of
// one may modify its ladder without the other observing it. A nil ladder
// stays nil: an empty ladder means "no evidence", and a copy must not turn
// that into something else.
func (l FillLadder) Clone() FillLadder {
	if l.Captured == nil {
		return l
	}
	captured := make([]float64, len(l.Captured))
	copy(captured, l.Captured)
	return FillLadder{Captured: captured}
}
