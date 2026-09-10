package evaluate

import (
	"math"

	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/series"
)

// conservativeFlow is the conservative capturable volume over the buy
// window on one side. It takes a LOW quantile (VolumeQuantile ~ Q25) of
// the recency-weighted per-bucket volume that traded at-or-better than
// level — a per-bucket level the market beats in most active buckets —
// then scales it to the horizon by the recency-weighted count of active
// buckets expected there (freq * bucketsInHorizon, where freq is the
// capturable weight as a fraction of the full decayed grid wGrid). This is
// the mean flow's capturable_weight/wGrid*bucketsInHorizon with the
// per-bucket MEAN replaced by its Q25 — a conservative haircut (the
// Wilson-lower-bound idea), not the mean the fill probabilities never
// assume. No flow at level -> 0.0 (the liquidity gate then drops it).
func conservativeFlow(prices, vols, weights []float64, level float64, side series.Side, wGrid, bucketsInHorizon float64) float64 {
	var v, w []float64
	for i, p := range prices {
		var hit bool
		if side == series.Bid {
			hit = p <= level
		} else {
			hit = p >= level
		}
		if hit {
			v = append(v, vols[i])
			w = append(w, weights[i])
		}
	}
	var vsum, wsum float64
	for _, x := range v {
		vsum += x
	}
	for _, x := range w {
		wsum += x
	}
	if vsum <= 0 || wsum <= 0 {
		return 0.0
	}
	q := estimators.VWQuantile(v, w, VolumeQuantile) // low per-active-bucket volume
	freq := wsum / wGrid                             // recency-weighted active fraction
	return q * freq * bucketsInHorizon
}

// SizeQty sizes a quote — the ONLY producer of Quote.Qty (see the package
// doc comment, "Sizing is conservative on purpose").
//
// It does two separable things. First it MEASURES the market: FullFlow,
// the conservative (Q25) capturable volume over the buy window on the
// thinner side, computed from the CLEANED series. Then it CHOOSES an order
// size, by searching a grid of candidate quantities and taking the one
// with the best gp/slot-hour — the same Quote.Score() the shortlist is
// ranked by, evaluated on a candidate quote at each size.
//
// The size used to be a formula:
//
//	qty = min(limit, max(BuyQueueShare*FullFlow, min(FullFlow, ImpactFreeUnits)))
//
// That formula could not have been right, and not because its constants
// were mistuned. BuyQueueShare is the share of the flow you win; asking for
// BuyQueueShare of a whole window of flow is, by construction, asking for an
// order that takes the whole window to fill. ImpactFreeUnits was a hand
// correction pasted on top for the case where that came out too small to
// be worth placing. Neither was choosing anything: there was no quantity
// at which the tool preferred to stop, because profit was linear in qty
// and the slot cost did not depend on qty at all, so more was always
// better and the formula was just picking a place to stop being greedy.
//
// The search can choose because both halves of that are now false. The buy
// leg's time rises with the order (Quote.SlotHours), and the money
// saturates twice over: expected units BOUGHT saturates on the buy ladder,
// and of those only the units the SELL ladder can absorb are paid the
// margin — the rest are charged a mark-out (Quote.value).
//
// Inside the GE buy limit that objective has a sharp interior maximum for
// any item whose sell side is thinner than its buy side — which is most of
// them — and finding it is the point: Law rune peaks near 3,600 units and
// scores MINUS 8,466 gp/slot-hr at its full 18,000 limit, the size the tool
// ordered before the sell side saturated. Where the sell side is the deeper
// one nothing binds and the score climbs to the limit. See
// SizeSearchMinGain for the measured shapes.
//
// s must be the CLEANED, lookback-sliced 5m series (callers pass
// s5m.Clean() after slicing to the lookback window). curve and sellCurve
// are the two fill models on the RAW series at the same prices and windows
// (Rule 3 — touches are measured raw). base is the candidate quote with
// EXCEPT Qty and the fill outputs filled in; SizeQty copies it per
// candidate size rather than re-deriving the objective, so the size it
// chooses is chosen under exactly the objective the tool ranks by. windowH
// is the buy window (cfg.HorizonHours). limit is the buy-limit cap (nil
// means unlimited).
//
// Gold is deliberately NOT a bound here. Allocate's contract is that every
// row is sized against the full available gold as if it were the only
// trade, and CapQuoteToBudget applies the real budget afterwards — and now
// re-derives the score when it does, since both Units() and SlotHours()
// read Qty. Bounding the search by gold as well would apply that cap twice.
func SizeQty(s series.MarketSeries, curve *estimators.FillCurve, sellCurve *estimators.SellFillCurve, base Quote, windowH, now float64, limit *int64) Sizing {
	totalBuckets := int(LookbackHours / Bucket5mHours)
	if totalBuckets < 1 {
		totalBuckets = 1
	}
	// windowH stays a bare float here, deliberately: it is a DEADLINE and
	// only a deadline -- how many 5m buckets of flow the buy window
	// spans. Nothing in this function calls estimators.decay, so it has
	// no recency half-life to carry; the recency weighting below is
	// VolumeHalfLifeH's job and is already independent of the window. An
	// estimators.Window here would only invite a caller to think it moved
	// the weighting.
	bucketsInHorizon := windowH / Bucket5mHours
	// Volume flow and its grid normalizer share VolumeHalfLifeH: both
	// weight per-bucket volume over the buy window, not the 1h price
	// half-life.
	wGrid := gridDecayTotal(totalBuckets, Bucket5mHours, VolumeHalfLifeH)

	ts := s.Ts()
	bidP, bidV, bidTs := observed(s.Bid(), s.BidVol(), ts)
	askP, askV, askTs := observed(s.Ask(), s.AskVol(), ts)
	wBid := decayWeights(toFloat64(bidTs), now, VolumeHalfLifeH)
	wAsk := decayWeights(toFloat64(askTs), now, VolumeHalfLifeH)

	capBuy := conservativeFlow(bidP, bidV, wBid, float64(base.Buy), series.Bid, wGrid, bucketsInHorizon)
	capSell := conservativeFlow(askP, askV, wAsk, float64(base.Sell), series.Ask, wGrid, bucketsInHorizon)
	fullFlow := math.Min(capBuy, capSell)

	sizing := Sizing{FullFlow: fullFlow}
	sizing.Qty, sizing.FillH, sizing.FillComplete, sizing.SellH, sizing.SellComplete, sizing.Considered =
		chooseQty(base, curve, sellCurve, sizeCeiling(base.Fill.Capacity(), fullFlow, limit))
	return sizing
}

// sizeCeiling is the largest order the search bothers to price.
//
// Three things bound it. The GE buy limit is hard — you cannot buy past it
// in a cycle. The fill capacity is soft but real: past
// SizeSearchOvershoot times the units an unbounded order expects to
// capture, every extra unit ordered is one the market is not going to
// supply, so it adds slot time and nothing else. FullFlow bounds it too,
// because a size the sell side cannot absorb is not a flip.
//
// The overshoot factor exists because capacity is a mean over historical
// starts and the peak can legitimately sit above it — ordering somewhat
// more than you typically capture wins the good windows. Two is generous
// enough not to clip the peak and tight enough to keep the grid short.
func sizeCeiling(capacity, fullFlow float64, limit *int64) int {
	ceil := math.Max(capacity*SizeSearchOvershoot, fullFlow)
	if limit != nil && float64(*limit) < ceil {
		ceil = float64(*limit)
	}
	if ceil < 1 {
		return 0
	}
	return int(math.Ceil(ceil))
}

// chooseQty is the search: price the candidate sizes and keep the best.
//
// The grid is geometric (SizeSearchRatio), always including 1 and the
// ceiling. Geometric rather than linear because the answer spans five
// orders of magnitude across the item universe — eight units of gear and
// thirty thousand runes — and a linear grid fine enough for the former is
// unusably long for the latter. The objective is smooth and single-peaked
// in qty, so a grid that resolves it to within a fixed RATIO resolves the
// peak to within a fixed fraction of its value everywhere.
//
// The grid ascends and a larger size must beat the incumbent by more than
// SizeSearchMinGain to displace it. On a curve with a maximum that lands at
// or just before the peak; on a monotone one it runs to the buy limit. The
// band is what stops the walk in one of the local dips the stepped fill
// times produce — see that constant.
//
// Returns the size with the best gp/slot-hour AMONG the sizes that expect
// to acquire a whole unit, falling back to the best of the rest when none
// does — so an item the market cannot fill at any size still reaches the
// check table and is still rejected there, by name, rather than vanishing
// here. For a losing trade this returns the least bad size; min_profit is
// what rejects that, not this.
func chooseQty(base Quote, curve *estimators.FillCurve, sellCurve *estimators.SellFillCurve, ceiling int) (
	qty int, fillH *float64, complete float64, sellH *float64, sellComplete float64, considered int) {
	if ceiling < 1 || curve == nil || sellCurve == nil {
		return 0, nil, 0, nil, 0, 0
	}
	bestScore := math.Inf(-1)
	feasible := false
	try := func(q int) {
		considered++
		cand := base
		cand.Qty = q
		f := curve.At(q)
		cand.FillH, cand.FillComplete = f.FillH, f.Complete
		// The sell leg is priced on the units this size is expected to
		// ACQUIRE, not on the size ordered: you can only sell what you
		// bought, and charging the slot for clearing inventory the buy
		// window never delivered would penalise exactly the thin items the
		// buy-side fill model already refuses to pay for.
		sf := sellCurve.At(int(math.Ceil(cand.Units())))
		cand.SellH, cand.SellComplete = sf.FillH, sf.Complete

		// A size that does not expect one WHOLE unit is not an order, so
		// the search does not get to choose it while a size that is one
		// remains on the grid. This is the check table's own expected_fill
		// rule applied where the size is CHOSEN rather than only after —
		// not a second threshold, the same one.
		//
		// It has to be here because the search is not monotone any more.
		// While ordering more only ever helped, the walk never landed on a
		// size too small to fill and the rule could live entirely in the
		// check table. Once the sell leg started charging for size
		// (plans/done/2026_08_26-sell-leg-fill.md) the objective turned over, and the walk
		// began preferring a 1-unit order on thin items — which the check
		// table then rejected, discarding the whole item. Measured on the
		// panel at end_ts=1787625000 that was 12,597 candidates, of which
		// 3,988 had the buy-side capacity to fill a larger order.
		ok := cand.Units() >= 1
		if feasible && !ok {
			return
		}
		sc := cand.Score()
		// The first feasible candidate displaces any infeasible incumbent
		// outright, whatever it scored: an unfillable order's gp/slot-hour
		// is not a number a fillable one has to beat.
		if (ok && !feasible) || sc > requiredGain(bestScore) {
			bestScore, qty = sc, q
			fillH, complete = f.FillH, f.Complete
			sellH, sellComplete = sf.FillH, sf.Complete
			feasible = feasible || ok
		}
	}
	for q := 1; q < ceiling; q = nextSize(q) {
		try(q)
	}
	try(ceiling)
	return qty, fillH, complete, sellH, sellComplete, considered
}

// requiredGain is the score a candidate must EXCEED to displace the
// incumbent: the incumbent plus SizeSearchMinGain of its magnitude. Taking
// the magnitude rather than the signed value keeps the rule meaningful for
// a losing trade, where "meaningfully better" means meaningfully less
// negative.
func requiredGain(incumbent float64) float64 {
	if math.IsInf(incumbent, -1) {
		return incumbent
	}
	return incumbent + math.Abs(incumbent)*SizeSearchMinGain
}

// nextSize steps the geometric grid, guaranteeing progress at small sizes
// where the ratio alone would round back to the same integer.
func nextSize(q int) int {
	n := int(math.Ceil(float64(q) * SizeSearchRatio))
	if n <= q {
		return q + 1
	}
	return n
}
