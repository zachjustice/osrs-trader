// Package estimators computes fill probabilities, capturable volume, drift,
// and simulated round trips over a series.MarketSeries.
//
// There is exactly ONE fill walker in this package: SimulateFlip. Grade and
// backtest (a later wave) call it directly to replay history; the predict
// estimators (TouchWithin, RoundTrip, FillCurve, SellFillCurve) are a
// vectorized equivalent, proven equal to it by brute-force tests
// (TestTouchWithin, TestRoundTrip, TestFillCurveMatchesSimulateFlip,
// TestSellFillCurveMatchesSimulateFlip), not by a shared code path. Do not
// add a second fill loop — every accounting question about "did this order
// fill" routes through SimulateFlip or through the predict estimators that
// were checked against it.
//
// FillCurve and SellFillCurve are the newest of those and answer the
// QUANTITY question the others do not: how much of an order of a given size
// trades inside the window, and when it finishes — one per leg. Neither
// walks buckets on its own terms. Each states SimulateFlip's accumulation
// in closed form over exact-integer volume prefix sums, and its parity test
// holds the two together start by start, to within the one unit that
// separates a left-to-right sum of rounded products from a single rounded
// product of an exact sum.
//
// JointPaths pairs the two legs on one history for the joint-paths
// experiment: each censor-safe start walks the buy leg, then a sell leg
// placed at that buy's close for the units it bought. It is the same
// closed form, and TestJointPathsMatchSimulateLegs holds it against
// SimulateBuyLeg and SimulateSellLeg path by path.
//
// Each leg reads ONE population, and both do so by sharing a builder rather
// than by resembling one. On the buy leg TouchWithin, TouchStats and
// FillCurve share startGrid; on the sell leg RoundTrip and SellFillCurve
// share newSellConditioning (both in fill.go). So "how often does this
// fill", "how long until the first unit" and "how long until the LAST unit"
// are answers about the same historical moments on either side. Outside
// JointPaths the two legs deliberately do NOT share a population with each
// other: the buy leg lays its starts on the bid side's own observed span,
// the sell leg on the bid touches that condition it.
//
// Touches are measured on RAW buckets with volume >= 1: a trade is a trade,
// full stop. Cleaning (series.MarketSeries.Clean) exists only for
// level/dynamics estimation — OU half-life, drift — and callers pass a
// cleaned series into those functions specifically. Passing a cleaned series
// into a touch-based function would silently manufacture or erase touches
// that the raw order book actually had.
//
// The predict estimators compute window/round-trip touch fractions over a
// dense, censor-safe grid (series.MarketSeries), built from an item's own
// first/last observed timestamp, with recency-half-life-equals-window-length
// weighting. The single O(n) rolling-extreme pass here (nanRolling) is what
// makes this vectorized instead of a per-start loop over that same grid.
package estimators

import (
	"fmt"
	"math"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// --- code constants ---------------------------------------------------
//
// These were a single operator knob (PARTICIPATION) on an earlier version
// of the strategy. It conflated two different things: the share of a
// bucket's flow you win when SIZING a live quote, and the fill rate a
// REPLAY grants per bucket when scoring history against what actually
// happened. Splitting them lets each be calibrated on its own axis without
// coupling a sizing change to a change in how the backtest grades history.
// Like every strategy value, these are fixed code constants, not
// YAML-tunable knobs.

const (
	// BuyQueueShare is the share of the volume at your price you win from
	// other players when sizing the BUY leg of a live quote. It belongs to
	// the sizing calculation a later wave (evaluate) performs; SimulateFlip
	// must NOT use it — reusing it inside the replay would couple the
	// sizing calibration to the replay's fill accounting.
	//
	// both legs. BuyQueueShare remains 0.15 while the split is evaluated.
	// The original ~0.175 estimate came from offers selected for completing
	// inside the horizon and from windows that allowed only 50% market-data
	// coverage. That result is historical evidence, not a population
	// estimate. `flip calibrate-fill` now makes the selection and censoring
	// uncertainty explicit; see tuning/CHANGELOG.md.
	BuyQueueShare = 0.15

	// SellQueueShare is the share of the volume at your price you win from
	// other players when sizing the SELL leg of a live quote. It was folded
	// into the single QueueShare constant until this change. The initial
	// completed-offer diagnostic put sells above buys and motivated 0.22,
	// but that magnitude is provisional: completion selection, censored
	// offers, and partial market coverage made the old point estimate look
	// more certain than it was. Keep this value while gathering evidence;
	// do not describe it as a calibrated population rate.
	//
	// Rollback: 0.15 restores the pre-split single-rate behavior exactly.
	SellQueueShare = 0.22

	// ReplayFillRate is the per-bucket fill fraction SimulateFlip grants
	// during backtest/grade replay. Held at the original single knob's
	// value (0.10) so the replay's fill accounting is unaffected by the
	// QueueShare/ReplayFillRate split. A DB replay may state another rate
	// (backtest.Options.ReplayFillRate), which a paired comparison's
	// manifest declares as an execution assumption.
	ReplayFillRate = 0.10

	// WilsonZ is the frozen anti-winner's-curse z-score used by
	// WilsonLowerBound. It is a fixed constant, NOT a config knob — the
	// invariant WilsonLowerBound(1.0, 5, WilsonZ) == 0.833 (to 3dp) is a
	// property this package's tests pin directly, because a drift here
	// would quietly reshape every downstream ranking.
	WilsonZ = 1.0
)

// MADScale is series.MADScale re-exported so this package's callers (and a
// later evaluate package) can reach it without importing series solely for
// a constant. internal/series is the single source; do not redeclare the
// value.
const MADScale = series.MADScale

// --- value types ------------------------------------------------------

// Estimate is a point-estimate probability paired with its overlap-capped
// effective sample size. Calibration is judged on P; ranking uses LCB.
type Estimate struct {
	P    float64
	NEff float64
}

// LCB is the Wilson score lower bound at the frozen WilsonZ, i.e.
// WilsonLowerBound(e.P, e.NEff, WilsonZ). LCB(1.0, 5) == 0.833.
func (e Estimate) LCB() float64 {
	return WilsonLowerBound(e.P, e.NEff, WilsonZ)
}

// RoundTripResult is RoundTrip's return value: the sequential
// buy-then-sell estimate, plus the recency-weighted median hold time among
// the successes it conditioned on.
type RoundTripResult struct {
	Est Estimate
	// HoldH is the recency-weighted median buy->sell hold time in hours
	// among conditioning starts that sold within the window. nil when no
	// conditioning start ever sold.
	HoldH         *float64
	NConditioning int
}

// Clone returns a copy of r that shares no memory with it. A nil HoldH
// (no conditioning start ever sold) stays nil.
func (r RoundTripResult) Clone() RoundTripResult {
	if r.HoldH != nil {
		h := *r.HoldH
		r.HoldH = &h
	}
	return r
}

// TouchResult is TouchStats' return value: the touch estimate, plus the
// recency-weighted median WAIT until that touch. It is the buy leg's twin
// of RoundTripResult — Est answers "does a passive offer here fill inside
// the window", WaitH answers "and how long does it sit there first".
type TouchResult struct {
	Est Estimate
	// WaitH is the recency-weighted median hours from a censor-safe start
	// to its FIRST touch, over the starts that touched inside windowH. nil
	// when no start touched. Being conditional on a touch, it is bounded
	// above by windowH and says nothing about the starts that never
	// filled; a slot-cost model must price those separately (see
	// evaluate.quoteAt).
	WaitH *float64
}

// Outcome is SimulateFlip's result: the canonical fill event, reified.
type Outcome struct {
	// BuyFills is the canonical timestamped buy-fill ledger. Quantities sum
	// exactly to Bought and are used by rolling-limit replay accounting.
	BuyFills []BuyFill
	// SellFills is the canonical timestamped sell-fill ledger, the sell
	// leg's twin of BuyFills. Quantities sum exactly to Sold; each entry's
	// Timestamp is the bucket at which that chunk of causal ask capacity
	// cleared, so a portfolio can credit taxed proceeds at the moment they
	// were actually earned rather than at SellTouchTS or HoldH alone.
	SellFills []SellFill
	// BuyTouchTS/SellTouchTS are unix-second timestamps, nil when that side
	// never touched.
	BuyTouchTS  *int64
	SellTouchTS *int64
	// BuyCompleteTS is the timestamp the buy order's filled quantity first
	// reached the ordered qty (i.e. Bought == qty), nil if it never fully
	// filled within the buy window. SellCompleteTS is the same for the sell
	// leg: the timestamp Sold first reached Bought, nil if the acquired
	// position never fully sold within the sell window. Both are nil when
	// qty is nil (touch-only calls carry no fill ledger to complete).
	// These mark actual full-fill events; BuyTouchTS/SellTouchTS mark only
	// the FIRST touch, which for a partially-filled order is not the same
	// moment a slot or reserved gold should actually free up.
	BuyCompleteTS  *int64
	SellCompleteTS *int64
	// HoldH is (SellTouchTS-BuyTouchTS)/3600, nil unless both touched.
	HoldH *float64
	// Censored is true when a window extended past the available grid.
	Censored bool
	// NPresent is the count of buckets with any trade (either side) across
	// the event span. NExpected is the count of bucket slots the span
	// covers, including slots past the grid (expected-but-absent).
	NPresent  int
	NExpected int
	// Bought/Sold are 0 unless a qty was given to SimulateFlip.
	Bought int
	Sold   int
	// ExitBid is the last raw bid (vol >= 1) inside the sell window — marks
	// leftover inventory a backtest could not sell. nil if none.
	ExitBid *float64
}

type BuyFill struct {
	Timestamp int64
	Quantity  int
}

// SellFill is BuyFill's sell-leg twin: one chunk of causal ask capacity
// that cleared previously-bought inventory.
type SellFill struct {
	Timestamp int64
	Quantity  int
}

// --- pure stats ---------------------------------------------------------

// HampelMask returns a boolean mask of points that survive a centered
// rolling median/MAD filter. A point is rejected if it deviates from its
// window's median by more than k * series.MADScale * MAD. With MAD == 0
// (a flat window), any deviation from the median is rejected.
//
// window/k have no default here (Go has none); pass series.HampelWindow /
// series.HampelK for the values series.MarketSeries.Clean uses internally.
func HampelMask(values []float64, window int, k float64) []bool {
	n := len(values)
	mask := make([]bool, n)
	for i := range mask {
		mask[i] = true
	}
	if n == 0 {
		return mask
	}
	half := window / 2
	if half < 1 {
		half = 1
	}
	for i := 0; i < n; i++ {
		lo, hi := i-half, i+half+1
		if lo < 0 {
			lo = 0
		}
		if hi > n {
			hi = n
		}
		win := values[lo:hi]
		med := median(win)
		absDev := make([]float64, len(win))
		for j, v := range win {
			absDev[j] = math.Abs(v - med)
		}
		mad := median(absDev)
		if mad == 0 {
			mask[i] = values[i] == med
		} else {
			mask[i] = math.Abs(values[i]-med) <= k*series.MADScale*mad
		}
	}
	return mask
}

// VWQuantile returns the volume-weighted empirical quantile: the smallest
// price whose cumulative weight fraction reaches q. Sorting is stable
// (matches numpy.argsort(kind="stable")) so ties in price break by original
// input order.
func VWQuantile(prices, weights []float64, q float64) float64 {
	n := len(prices)
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return prices[idx[a]] < prices[idx[b]] })

	var sumW float64
	for _, w := range weights {
		sumW += w
	}
	cum := make([]float64, n)
	var running float64
	for i, j := range idx {
		running += weights[j]
		cum[i] = running / sumW
	}
	// np.searchsorted(cum, q, side="left"): first index where cum[idx] >= q.
	pos := sort.Search(n, func(i int) bool { return cum[i] >= q })
	if pos >= n {
		pos = n - 1
	}
	return prices[idx[pos]]
}

// OUHalfLife fits an AR(1)/discrete-OU model Δp_t = β·p_{t-1} + c by
// ordinary least squares and returns the implied half-life in hours. The
// second return is false when there is not enough data (len(mid) < 12), the
// fit is degenerate (all p_lag identical — the reference's
// np.linalg.lstsq-based fit would fall back to a different, non-comparable
// minimum-norm solution here, so this port treats it as "no answer" rather
// than reproduce SVD pseudo-inverse behaviour), or the fitted β is not in
// the mean-reverting range (-1, 0).
//
// This solves a two-column design matrix as a closed-form OLS on two
// variables, mathematically identical to a general least-squares solve
// (e.g. LAPACK's gelsd) for a well-conditioned fit, and verified to agree
// with one to ~1e-11 relative error on real data (see the package's fixture
// tests).
func OUHalfLife(mid []float64, bucketHours float64) (float64, bool) {
	if len(mid) < 12 {
		return 0, false
	}
	n := len(mid) - 1
	pLag := mid[:n]
	dp := make([]float64, n)
	for i := 0; i < n; i++ {
		dp[i] = mid[i+1] - mid[i]
	}
	var sx, sxx, sy, sxy float64
	for i := 0; i < n; i++ {
		sx += pLag[i]
		sxx += pLag[i] * pLag[i]
		sy += dp[i]
		sxy += pLag[i] * dp[i]
	}
	nf := float64(n)
	denom := nf*sxx - sx*sx
	if denom == 0 {
		return 0, false
	}
	beta := (nf*sxy - sx*sy) / denom
	if beta >= 0 || beta <= -1 {
		return 0, false
	}
	return -math.Log(2) / math.Log(1+beta) * bucketHours, true
}

// EffectiveSampleSize is the Kish effective sample size: (Σw)² / Σw². 0 for
// an empty or all-zero weight set. Uniform weights give back n; one
// dominant weight collapses toward 1 — this is the count of independent
// observations a weighted estimate is "worth".
func EffectiveSampleSize(weights []float64) float64 {
	if len(weights) == 0 {
		return 0.0
	}
	var s1, s2 float64
	for _, w := range weights {
		s1 += w
		s2 += w * w
	}
	if s2 <= 0 {
		return 0.0
	}
	return (s1 * s1) / s2
}

// WilsonLowerBound is the Wilson score interval lower bound for a
// proportion. z is a fixed constant (pass WilsonZ), NOT a config knob.
// nEff <= 0 returns 0.0. The bound shrinks the point estimate toward 0 by an
// amount that grows as the effective sample size falls — the
// anti-winner's-curse haircut.
func WilsonLowerBound(pHat, nEff, z float64) float64 {
	if nEff <= 0 {
		return 0.0
	}
	p := math.Min(math.Max(pHat, 0.0), 1.0)
	z2 := z * z
	denom := 1.0 + z2/nEff
	center := p + z2/(2.0*nEff)
	margin := z * math.Sqrt(p*(1.0-p)/nEff+z2/(4.0*nEff*nEff))
	return math.Max(0.0, (center-margin)/denom)
}

// CapturableVolume is the total volume that traded at-or-better than level —
// the flow a passive offer at that price could actually intercept. A BID
// (buy) offer at P only sees volume from buckets whose instasell average
// was <= P; symmetric for an ASK (sell) offer. side must be series.Bid or
// series.Ask; any other value is an error (matching series.Side's own
// strictness — an unrecognized side is never silently treated as Bid).
func CapturableVolume(prices, vols []float64, level float64, side series.Side) (float64, error) {
	var total float64
	switch side {
	case series.Bid:
		for i, p := range prices {
			if p <= level {
				total += vols[i]
			}
		}
	case series.Ask:
		for i, p := range prices {
			if p >= level {
				total += vols[i]
			}
		}
	default:
		return 0, unknownSideErr(side)
	}
	return total, nil
}

// unknownSideErr is the shared "not Bid or Ask" error for every function in
// this package that takes a series.Side, matching series.Side's own
// strictness: an unrecognized side is always an error, never a silent
// fallback to Bid.
func unknownSideErr(side series.Side) error {
	return fmt.Errorf("estimators: unknown side: %q", side)
}

// TheilSenDrift is the robust Theil-Sen price slope in gp/hour, computed
// exactly as scipy.stats.theilslopes computes its slope (the reference
// implementation discards theilslopes' intercept and confidence interval
// entirely — only the slope is used):
//
//  1. Form every pairwise slope (mid[i]-mid[j])/(timesHours[i]-timesHours[j])
//     over the strict upper triangle i < j (n(n-1)/2 pairs).
//  2. A pair with equal x is skipped (undefined slope).
//  3. The result is the median of the remaining slopes.
//
// Returns 0.0 if len(mid) < 8 (matches the reference's up-front guard,
// evaluated before any NaN check). Returns NaN if mid or timesHours contain
// a NaN and len(mid) >= 8, matching scipy's default nan_policy="propagate"
// on theilslopes.
func TheilSenDrift(mid, timesHours []float64) float64 {
	if len(mid) < 8 {
		return 0.0
	}
	for _, v := range mid {
		if math.IsNaN(v) {
			return math.NaN()
		}
	}
	for _, v := range timesHours {
		if math.IsNaN(v) {
			return math.NaN()
		}
	}
	n := len(mid)
	slopes := make([]float64, 0, n*(n-1)/2)
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			dx := timesHours[i] - timesHours[j]
			if dx == 0 {
				continue
			}
			dy := mid[i] - mid[j]
			slopes = append(slopes, dy/dx)
		}
	}
	if len(slopes) == 0 {
		return math.NaN()
	}
	return median(slopes)
}

// median is numpy.median: sorts a copy and, for an even-length input,
// averages the two middle elements.
func median(vals []float64) float64 {
	n := len(vals)
	if n == 0 {
		return math.NaN()
	}
	sorted := make([]float64, n)
	copy(sorted, vals)
	sort.Float64s(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2.0
}
