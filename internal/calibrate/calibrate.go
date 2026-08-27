// Package calibrate answers one question the rest of this codebase cannot
// currently answer: is the fill model's capture rate right, checked against
// what actually happened on the operator's own GE offers?
//
// It replaces two instruments that were tried and both failed, and the
// failure mode of each is the reason this package's protocol looks the way
// it does:
//
//   - `flip backtest --source db` grades a replay against
//     estimators.ReplayFillRate, a flat 10% scalar the replay always fills
//     touched volume at. A change to the model's own capture rate (the
//     BuyQueueShare/SellQueueShare constants FillCurve/SellFillCurve
//     actually use) does not
//     touch that scalar at all, so the backtest's grade cannot move in
//     response to the change it's supposed to be judging. Not a biased
//     ruler -- not a ruler.
//   - An earlier ad-hoc instrument defined realized capture as F/V (units
//     filled over touched market volume) and correlated it against
//     regressors that all covary with V -- Spearman(F/V, qty_total/V) was
//     measured at +1.000 on completed offers purely because both sides
//     divide by V. It also conditioned on offers ending incomplete, which
//     selects capture upward (median realized capture 0.53 on incomplete
//     orders vs. 0.18 on completed ones in the same sample).
//
// Three properties make THIS protocol valid, and each is load-bearing --
// breaking any one of them silently reintroduces one of the two failures
// above:
//
//  1. pred and real share no denominator. pred = min(1, c*V/qty_total);
//     real = qty_filled/qty_total. V (touched market volume in a fixed,
//     exogenous window) never appears in real, and qty_total is exogenous
//     to V -- it's the size the operator chose, not a function of the
//     market. This is exactly the ratio the F/V instrument got wrong.
//  2. No conditioning on the offer failing. Every offer whose posted_at_ms
//     falls inside market.db's coverage is scored, complete and incomplete
//     alike.
//  3. The window is fixed (posted_at, posted_at+horizon], not the offer's
//     own lifetime. An offer's lifetime correlates with both how much
//     volume passed (a longer offer integrates more of it) and how much of
//     the order filled (more time to fill) -- using it as the window would
//     leak duration into both pred and real at once.
//
// Coverage and censoring both shrink the usable sample hard, and that is
// expected: an offer needs real 5-minute rows across its whole window
// (`flip collect` runs on and off, not continuously) and needs to have
// finished filling by the window boundary to belong in the headline
// numbers (see LegResult's doc comment on censoring). Do not read a small n
// as a bug in this package -- it is discipline the two prior instruments
// didn't have.
package calibrate

import (
	"fmt"
	"sort"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/store"
	"github.com/zachjustice/osrs-trader/internal/tradelog/offers"
)

// CandidateRates is the capture-rate sweep every leg is scored at. It is a
// package constant, not a config knob (root CLAUDE.md, "Config surface" --
// this is exactly the kind of strategy value that belongs in code, not
// config.yaml), and it is deliberately dense enough to bracket both the
// buy-leg and sell-leg zero-bias points independently -- they are not
// expected to land at the same c (the buy and sell fill models capture at
// different rates in production; this sweep is how that difference gets
// measured rather than assumed).
var CandidateRates = []float64{0.10, 0.15, 0.20, 0.25, 0.30, 0.40, 0.50, 0.60, 0.80, 1.00}

// MinBucketCoverage is the floor on (present 5-minute buckets / expected
// buckets) over an offer's window before that offer is scored. Below this,
// V is computed from a window with too many holes to trust -- an offer
// discarded here would otherwise silently score against a V that under-
// counts touched volume just because `flip collect` wasn't running,
// producing a spuriously small pred and biasing the whole sweep downward
// for a reason that has nothing to do with the fill model. Mirrors
// internal/grade.MinCoverage's role and value; kept as this package's own
// constant rather than an import because the two packages' coverage
// requirements are conceptually independent and shouldn't be coupled by a
// shared constant that then can't move for one without moving for both.
const MinBucketCoverage = 0.5

// Discard reasons. Every offer considered is either scored (clean or
// censored) or attributed to exactly one of these -- Result's discard table
// must always sum with the scored+censored counts to the number of offers
// whose posted_at_ms is non-nil (offers with a nil posted_at_ms are the one
// case excluded before any reason is even assigned, see ReasonMissingPostedAt).
const (
	// ReasonMissingPostedAt: PostedAtMs is nil. Can't place the offer in a
	// fixed window at all -- there's no anchor for it.
	ReasonMissingPostedAt = "missing_posted_at"
	// ReasonInvalidQty: QtyTotal <= 0. real and pred are both undefined
	// (both formulas divide by qty_total).
	ReasonInvalidQty = "invalid_qty_total"
	// ReasonNoMarketData: the item has zero five_minute rows at all in
	// market.db over the queried range.
	ReasonNoMarketData = "no_market_data_for_item"
	// ReasonOutsideCoverage: the offer's posted_at_ms falls before the
	// item's earliest or after its latest collected row -- market.db simply
	// wasn't running yet, or the offer is newer than the last `flip
	// collect`.
	ReasonOutsideCoverage = "posted_outside_market_coverage"
	// ReasonInsufficientCoverage: the item has rows both before and after
	// the offer, but fewer than MinBucketCoverage of the buckets inside the
	// offer's own window are present -- a collection gap sits inside the
	// window itself.
	ReasonInsufficientCoverage = "insufficient_bucket_coverage"
	// ReasonZeroTouchedVolume: V == 0 -- no bucket in the window ever
	// crossed the offer's price on this leg. This is the case the protocol
	// explicitly forbids scoring as pred=0: a price that was never touched
	// is a touch-probability failure the fill-rate model has no opinion on,
	// not a capture-rate data point. See TestZeroTouchedVolumeDiscarded.
	ReasonZeroTouchedVolume = "zero_touched_volume"
	// ReasonAfterEndTS: --end-ts bounds the analysis to a reproducible
	// range; an offer whose window extends past it is dropped rather than
	// scored against a partially-out-of-range window.
	ReasonAfterEndTS = "window_exceeds_end_ts"
)

// SweepPoint is one candidate capture rate's fit against the clean subset:
// pred = min(1, c*V/qty_total) compared to real = qty_filled/qty_total,
// averaged over every scored offer on this leg.
type SweepPoint struct {
	// C is the candidate capture rate this row swept.
	C float64
	// MAE is mean(|pred_c - real|) -- lower is a better-fitting flat rate.
	MAE float64
	// Bias is mean(pred_c - real), signed: positive means the model
	// over-predicts capture at this c, negative means it under-predicts.
	// The c where Bias crosses zero is the flat-rate "zero-bias point";
	// the c that minimizes MAE need not be the same c (MAE is minimized
	// where the distribution of residuals balances in absolute value, not
	// where the mean residual is zero) -- report both, don't collapse them.
	Bias float64
}

// LegResult is one leg's (buy or sell) full calibration read.
type LegResult struct {
	// N is the number of offers in the clean (uncensored) headline sample.
	// NItems is how many distinct items those N offers span.
	N      int
	NItems int
	// Spearman is Spearman(V/qty_total, real) over the clean sample,
	// computed once rather than once per candidate c. Spearman is invariant
	// to any monotone-increasing transform of its first argument, and
	// pred_c = min(1, c*V/qty_total) is a monotone transform of V/qty_total
	// for every c EXCEPT where the min(1, ...) clamp actually binds (some
	// rows have c*V/qty_total > 1 and others don't, which reorders those
	// rows relative to each other). So this number is not "the Spearman for
	// some particular c" -- it is what every c in CandidateRates would
	// report if the clamp never bound, and in practice differs from each
	// swept c's own Spearman by only whatever the clamp did to tied ranks
	// at the top. Reporting a variable-looking sweep of near-identical
	// numbers here would misstate what's actually being measured; the MAE
	// and Bias columns are where the rate genuinely matters and where the
	// sweep belongs.
	Spearman float64
	// Sweep is one row per CandidateRates entry, MAE/Bias only (Spearman
	// lives at the leg level, see above).
	Sweep []SweepPoint
	// FracAtOne and FracAtZero are the share of scored observations whose
	// realized fill fraction is exactly 1.0 (the order completed) and
	// exactly 0.0 (nothing filled).
	//
	// They are reported because they decide WHICH sweep column may be used
	// to pick a rate, and the answer is not the obvious one. `real` is
	// massed hard at both endpoints -- about two thirds of offers complete
	// outright -- and `pred` is clamped at min(1, c*V/qty_total). On every
	// observation sitting at real == 1.0 the clamp means over-predicting
	// costs nothing, so raising c drives MAE DOWN on that two-thirds while
	// the partially-filled tail quietly accumulates bias. MAE is therefore
	// minimised by a rate that systematically over-predicts, and on the
	// sell leg it does not turn over at all inside CandidateRates -- it is
	// still falling at c = 1.0, where bias is +0.12.
	//
	// So: SELECT ON THE ZERO-BIAS CROSSING, never on the MAE minimum. MAE
	// is kept in the sweep because it is informative about spread once the
	// bias is fixed, not because it identifies the rate. A future reader
	// who takes "MAE-optimal" as the answer here will set the capture rate
	// far too high, which is exactly the direction that oversizes orders.
	FracAtOne  float64
	FracAtZero float64
	// Discards counts every non-scored offer considered for this leg, keyed
	// by one of the Reason* constants.
	Discards map[string]int
	// NCensored is how many otherwise-scorable offers were excluded from
	// the headline N because their own lifetime outran the fixed window
	// (see Censored's doc comment) -- reported separately from Discards
	// because censoring isn't a data problem, it's the protocol working as
	// specified.
	NCensored int
	// Censored is the sensitivity check over the censored tail, nil if none
	// of the censored offers had a known lifetime to project from (an offer
	// still open with no CompletedAtMs has no lifetime at all, so it
	// contributes to NCensored but never to this). ALWAYS an assumption,
	// never the headline: see Censored's own doc comment.
	Censored *CensoredSensitivity
}

// CensoredSensitivity is a linear-fill-in-time projection of the censored
// tail's realized fraction down to what the window boundary would likely
// have shown, had the offer stopped there: projectedReal =
// (qty_filled/qty_total) * min(1, windowSeconds/lifetimeSeconds). This
// assumes fills accrue at a constant rate over an offer's life, which is
// not measured anywhere in this codebase and is very likely false for GE
// order books (fills cluster near the touch, not uniformly) -- it exists
// only so the discarded tail isn't a total blind spot, and every printer of
// this type must label it a sensitivity check, never fold its Sweep into
// the headline LegResult.Sweep.
type CensoredSensitivity struct {
	N        int
	Spearman float64
	Sweep    []SweepPoint
}

// Result is both legs' calibration for one horizon.
type Result struct {
	HorizonHours float64
	Buy          LegResult
	Sell         LegResult
}

// observation is one offer's inputs to the sweep, after window/volume
// computation and before c is applied -- V and QtyTotal/QtyFilled are
// exogenous of each other by construction (see the package doc comment's
// property 1), so pred_c and real can be computed from this struct alone
// for any c without touching the store or offers again.
type observation struct {
	itemID    int64
	touchedV  float64 // V: bucket volume crossing the offer's price inside its fixed window
	qtyTotal  float64
	qtyFilled float64
}

// horizonSeconds/window helpers -------------------------------------------

// floorToBucket floors ts to store.BucketSeconds, matching how five_minute
// rows are keyed. A literal `BETWEEN posted AND completed` (no flooring)
// misses the containing bucket whenever an offer opens and closes inside a
// single 5-minute window -- the common case for a terminal-sized order that
// fills in seconds -- which is why both window endpoints are floored before
// they're used to slice the series.
func floorToBucket(ts int64) int64 {
	return ts - ts%store.BucketSeconds
}

// touchedVolume sums the bucket volume of pts whose ts falls in
// [windowStart, windowEnd) and whose average price crosses price on the
// given leg: avg_low_price <= price (summing low_price_volume) for a buy
// leg, avg_high_price >= price (summing high_price_volume) for a sell leg.
// pts need not be sorted or pre-filtered to the window -- this scans and
// filters in one pass. A bucket with a nil average price (no trades that
// bucket) contributes nothing; it is neither touched nor available to sum.
func touchedVolume(pts []store.SeriesPoint, windowStart, windowEnd int64, price float64, isBuy bool) float64 {
	var v float64
	for _, p := range pts {
		if p.Timestamp < windowStart || p.Timestamp >= windowEnd {
			continue
		}
		if isBuy {
			if p.AvgLowPrice != nil && float64(*p.AvgLowPrice) <= price {
				v += float64(p.LowPriceVolume)
			}
		} else {
			if p.AvgHighPrice != nil && float64(*p.AvgHighPrice) >= price {
				v += float64(p.HighPriceVolume)
			}
		}
	}
	return v
}

// bucketCoverage returns (present, expected) buckets of pts within
// [windowStart, windowEnd) -- expected is the grid width, present is how
// many of those grid slots pts actually has a row for (any row, touched or
// not; coverage is about data presence, touchedVolume already handles which
// of the present rows count toward V).
func bucketCoverage(pts []store.SeriesPoint, windowStart, windowEnd int64) (present, expected int) {
	expected = int((windowEnd - windowStart) / store.BucketSeconds)
	if expected <= 0 {
		return 0, 0
	}
	seen := make(map[int64]bool, expected)
	for _, p := range pts {
		if p.Timestamp >= windowStart && p.Timestamp < windowEnd {
			seen[p.Timestamp] = true
		}
	}
	return len(seen), expected
}

// classify buckets one offer's leg into a scored observation, a censored
// observation (with enough info for the linear proxy if available), or a
// discard reason. horizonSeconds is the fixed window width; endTS, if
// non-nil, is the --end-ts bound (unix seconds) the whole run was asked to
// stay inside.
type classified struct {
	reason      string // "" if not discarded
	censored    bool
	obs         observation
	lifetimeSec float64 // only meaningful when censored && has completedAt
	hasLifetime bool
}

func classifyOffer(o offers.OfferRow, pts []store.SeriesPoint, horizonSeconds int64, endTS *int64) classified {
	if o.PostedAtMs == nil {
		return classified{reason: ReasonMissingPostedAt}
	}
	if o.QtyTotal <= 0 {
		return classified{reason: ReasonInvalidQty}
	}
	postedTS := *o.PostedAtMs / 1000

	windowStart := floorToBucket(postedTS)
	windowEnd := floorToBucket(postedTS + horizonSeconds)
	if windowEnd <= windowStart {
		windowEnd = windowStart + store.BucketSeconds
	}
	if endTS != nil && windowEnd > *endTS {
		return classified{reason: ReasonAfterEndTS}
	}

	if len(pts) == 0 {
		return classified{reason: ReasonNoMarketData}
	}
	if postedTS < pts[0].Timestamp || postedTS > pts[len(pts)-1].Timestamp {
		return classified{reason: ReasonOutsideCoverage}
	}
	present, expected := bucketCoverage(pts, windowStart, windowEnd)
	if expected == 0 || float64(present)/float64(expected) < MinBucketCoverage {
		return classified{reason: ReasonInsufficientCoverage}
	}

	v := touchedVolume(pts, windowStart, windowEnd, float64(o.Price), o.IsBuy)
	if v <= 0 {
		return classified{reason: ReasonZeroTouchedVolume}
	}

	obs := observation{
		itemID:    o.ItemID,
		touchedV:  v,
		qtyTotal:  float64(o.QtyTotal),
		qtyFilled: float64(o.QtyFilled),
	}

	// Censoring: an offer whose own lifetime outran the fixed window has
	// not finished filling by the window boundary (or hasn't finished at
	// all, if it's still open) -- its recorded qty_filled/qty_total belongs
	// to a longer span than pred was computed over, so real for this row
	// is not comparable to pred at the window boundary. See LegResult's and
	// CensoredSensitivity's doc comments for what happens to it instead.
	if o.CompletedAtMs == nil {
		return classified{censored: true, obs: obs}
	}
	completedTS := *o.CompletedAtMs / 1000
	lifetimeSec := float64(completedTS - postedTS)
	if lifetimeSec > float64(horizonSeconds) {
		return classified{censored: true, obs: obs, lifetimeSec: lifetimeSec, hasLifetime: lifetimeSec > 0}
	}
	return classified{obs: obs}
}

// sweepLeg computes SweepPoint for every CandidateRates entry plus the
// once-computed Spearman, over obs.
func sweepLeg(obs []observation) ([]SweepPoint, float64) {
	sweep := make([]SweepPoint, len(CandidateRates))
	for i, c := range CandidateRates {
		var sumAbs, sumSigned float64
		for _, o := range obs {
			pred := c * o.touchedV / o.qtyTotal
			if pred > 1 {
				pred = 1
			}
			real := o.qtyFilled / o.qtyTotal
			diff := pred - real
			sumAbs += absF(diff)
			sumSigned += diff
		}
		n := float64(len(obs))
		sweep[i] = SweepPoint{C: c, MAE: safeDiv(sumAbs, n), Bias: safeDiv(sumSigned, n)}
	}

	ratio := make([]float64, len(obs))
	real := make([]float64, len(obs))
	for i, o := range obs {
		ratio[i] = o.touchedV / o.qtyTotal
		real[i] = o.qtyFilled / o.qtyTotal
	}
	return sweep, Spearman(ratio, real)
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func safeDiv(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}

// Run executes the full protocol over cfg.JournalPath's ge_offers and
// cfg.DBPath's five_minute rows: fixed-window volume vs. journaled fill
// fraction, split by leg, swept over CandidateRates, clean vs. censored.
// horizonHours is the fixed window width every offer is scored against
// (the flag-level --horizon on `calibrate-fill`, defaulting to the config's
// own horizon_hours -- see cmd/flip/calibrate.go). endTS, if non-nil,
// bounds every offer's window to end at or before it, for a reproducible
// run against a fixed slice of market.db.
func Run(cfg *config.Config, horizonHours float64, endTS *int64) (Result, error) {
	if horizonHours <= 0 {
		return Result{}, fmt.Errorf("calibrate: horizon_hours must be positive, got %v", horizonHours)
	}

	os, err := offers.NewOfferStore(cfg.JournalPath)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: open journal at %s: %w", cfg.JournalPath, err)
	}
	defer os.Close()

	all, err := os.AllOffers()
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load offers: %w", err)
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: open market db at %s: %w", cfg.DBPath, err)
	}
	defer st.Close()

	// Batch the market read per item rather than per offer -- ~3,200 offers
	// over ~214 items means a per-offer query would be an order of
	// magnitude more round trips than necessary. LoadAllSeries(nil item
	// filter would work too, but naming the exact items keeps this from
	// pulling in items the offer ledger never touched.
	itemIDSet := map[int64]struct{}{}
	for _, o := range all {
		itemIDSet[o.ItemID] = struct{}{}
	}
	itemIDs := make([]int64, 0, len(itemIDSet))
	for id := range itemIDSet {
		itemIDs = append(itemIDs, id)
	}
	sort.Slice(itemIDs, func(i, j int) bool { return itemIDs[i] < itemIDs[j] })

	seriesByItem, err := st.LoadAllSeries(itemIDs, nil, endTS)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load market series: %w", err)
	}

	horizonSeconds := int64(horizonHours * 3600)

	buyDiscards := map[string]int{}
	sellDiscards := map[string]int{}
	var buyClean, sellClean []observation
	var buyCensored, sellCensored []observation
	var buyCensoredLife, sellCensoredLife []float64 // parallel to *Censored, only for rows hasLifetime
	var buyCensoredObsWithLife, sellCensoredObsWithLife []observation

	buyItems := map[int64]struct{}{}
	sellItems := map[int64]struct{}{}

	for _, o := range all {
		c := classifyOffer(o, seriesByItem[o.ItemID], horizonSeconds, endTS)
		discards := sellDiscards
		if o.IsBuy {
			discards = buyDiscards
		}
		if c.reason != "" {
			discards[c.reason]++
			continue
		}
		if c.censored {
			if o.IsBuy {
				buyCensored = append(buyCensored, c.obs)
				if c.hasLifetime {
					buyCensoredObsWithLife = append(buyCensoredObsWithLife, c.obs)
					buyCensoredLife = append(buyCensoredLife, c.lifetimeSec)
				}
			} else {
				sellCensored = append(sellCensored, c.obs)
				if c.hasLifetime {
					sellCensoredObsWithLife = append(sellCensoredObsWithLife, c.obs)
					sellCensoredLife = append(sellCensoredLife, c.lifetimeSec)
				}
			}
			continue
		}
		if o.IsBuy {
			buyClean = append(buyClean, c.obs)
			buyItems[o.ItemID] = struct{}{}
		} else {
			sellClean = append(sellClean, c.obs)
			sellItems[o.ItemID] = struct{}{}
		}
	}

	buyLeg := buildLegResult(buyClean, len(buyItems), buyDiscards, buyCensored, buyCensoredObsWithLife, buyCensoredLife, float64(horizonSeconds))
	sellLeg := buildLegResult(sellClean, len(sellItems), sellDiscards, sellCensored, sellCensoredObsWithLife, sellCensoredLife, float64(horizonSeconds))

	return Result{HorizonHours: horizonHours, Buy: buyLeg, Sell: sellLeg}, nil
}

func buildLegResult(clean []observation, nItems int, discards map[string]int,
	censored []observation, censoredWithLife []observation, lifetimes []float64, windowSeconds float64) LegResult {

	sweep, spearman := sweepLeg(clean)
	atOne, atZero := endpointMass(clean)
	res := LegResult{
		N:          len(clean),
		NItems:     nItems,
		Spearman:   spearman,
		Sweep:      sweep,
		Discards:   discards,
		NCensored:  len(censored),
		FracAtOne:  atOne,
		FracAtZero: atZero,
	}
	if len(censoredWithLife) > 0 {
		proxied := make([]observation, len(censoredWithLife))
		for i, o := range censoredWithLife {
			frac := windowSeconds / lifetimes[i]
			if frac > 1 {
				frac = 1
			}
			proxied[i] = observation{
				itemID:    o.itemID,
				touchedV:  o.touchedV,
				qtyTotal:  o.qtyTotal,
				qtyFilled: o.qtyFilled * frac,
			}
		}
		pSweep, pSpearman := sweepLeg(proxied)
		res.Censored = &CensoredSensitivity{N: len(proxied), Spearman: pSpearman, Sweep: pSweep}
	}
	return res
}

// endpointMass is the share of observations whose realized fill fraction is
// exactly 1.0 and exactly 0.0. See LegResult.FracAtOne for why this decides
// which sweep column may be used to pick a rate.
func endpointMass(obs []observation) (atOne, atZero float64) {
	if len(obs) == 0 {
		return 0, 0
	}
	var one, zero int
	for _, o := range obs {
		switch real := o.qtyFilled / o.qtyTotal; {
		case real >= 1:
			one++
		case real <= 0:
			zero++
		}
	}
	n := float64(len(obs))
	return float64(one) / n, float64(zero) / n
}

// ZeroBiasRate is the capture rate at which this leg's mean bias crosses
// zero, linearly interpolated between the two bracketing sweep points. It
// is THE calibration answer this package exists to produce -- see
// LegResult.FracAtOne for why the MAE minimum is not.
//
// Returns ok=false when the sweep never crosses (bias is one-signed across
// every candidate rate), which means the true rate lies outside
// CandidateRates and the sweep must be widened rather than interpolated
// past its own edge.
func (l LegResult) ZeroBiasRate() (rate float64, ok bool) {
	for i := 1; i < len(l.Sweep); i++ {
		lo, hi := l.Sweep[i-1], l.Sweep[i]
		if (lo.Bias <= 0 && hi.Bias >= 0) || (lo.Bias >= 0 && hi.Bias <= 0) {
			span := hi.Bias - lo.Bias
			if span == 0 {
				return lo.C, true
			}
			return lo.C + (hi.C-lo.C)*(-lo.Bias/span), true
		}
	}
	return 0, false
}
