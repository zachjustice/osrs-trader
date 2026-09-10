package panel

import (
	"math"

	"github.com/zachjustice/osrs-trader/internal/series"
)

// Feature-window constants. These are experiment parameters, fixed here at
// the values plans/done/2026_08_25-state-correction.md pre-registered — not operator knobs
// and not tuned during the experiment.
const (
	// VWAPWindowH is the trailing window the quote-distance numerator's
	// VWAP is taken over.
	VWAPWindowH = 1.0
	// VolWindowH is the trailing window realized volatility is measured
	// over, and the denominator of the quote-distance z-score.
	VolWindowH = 6.0
	// VolumeWindowH is the trailing window traded volume and the bid/ask
	// imbalance are summed over.
	VolumeWindowH = 1.0
)

// Features is the market state at the instant a quote is made. Every field
// is computed from buckets at or before that instant.
//
// A field is NaN when the data to compute it is absent (e.g. no trades on a
// side in the trailing window). NaN is a real state — a market with no
// recent asks is genuinely different from one with a small ask — so it is
// carried through to bucketing as its own bucket rather than being imputed
// to a mean, which would make "no data" look like "typical".
type Features struct {
	// QDistBuy is (buy - VWAP_bid) / sigma_bid, and QDistSell its mirror,
	// (VWAP_ask - sell) / sigma_ask. Both are signed so that POSITIVE means
	// the quote sits inside the recent market on that side (a buy above the
	// recent bid VWAP, a sell below the recent ask VWAP) and therefore
	// ought to be easier to fill. The mirror form matters: without it the
	// two sides' coefficients would carry opposite signs for the same
	// underlying "aggressiveness", and the fitted model would be much
	// harder to read.
	QDistBuy  float64
	QDistSell float64

	// Chg15/Chg30/Chg60 are log changes in mid price over the trailing 15,
	// 30 and 60 minutes.
	Chg15 float64
	Chg30 float64
	Chg60 float64

	// VolBid6h/VolAsk6h are the standard deviations of 5m log returns on
	// each side over the trailing VolWindowH, measured on CONSECUTIVE
	// present buckets only — a return taken across a gap of unknown length
	// is not a 5-minute return and would inflate the estimate for exactly
	// the illiquid items where it is least affordable.
	VolBid6h float64
	VolAsk6h float64

	// BidVol/AskVol are units traded on each side over the trailing
	// VolumeWindowH; Imbalance is (bid - ask) / (bid + ask), NaN when
	// nothing traded at all.
	BidVol    float64
	AskVol    float64
	Imbalance float64

	// TouchRate and WaitH are the baseline's own view of the quoted level:
	// the historical touch frequency and the median hours to touch. They
	// enter as features so the correction is fitted on what the baseline
	// already knew, not in ignorance of it.
	TouchRate float64
	WaitH     float64

	// Spread is (ask VWAP - bid VWAP) / bid VWAP over the trailing
	// VWAPWindowH: the raw width the quote is being placed into.
	Spread float64
}

// lastAtOrBefore returns the most recent non-NaN value in vals at or before
// index i, and whether one exists.
func lastAtOrBefore(vals []float64, i int) (float64, bool) {
	if i >= len(vals) {
		i = len(vals) - 1
	}
	for ; i >= 0; i-- {
		if !math.IsNaN(vals[i]) {
			return vals[i], true
		}
	}
	return math.NaN(), false
}

// vwapOver is the volume-weighted mean of prices over grid indices [lo, hi],
// skipping NaN prices. Falls back to the unweighted mean when every present
// bucket reports zero volume (a real case in thin items: the API reports a
// price with no volume), and returns NaN only when no bucket has a price.
func vwapOver(prices, vols []float64, lo, hi int) float64 {
	if lo < 0 {
		lo = 0
	}
	if hi >= len(prices) {
		hi = len(prices) - 1
	}
	var num, den, sum float64
	var n int
	for i := lo; i <= hi; i++ {
		p := prices[i]
		if math.IsNaN(p) {
			continue
		}
		n++
		sum += p
		num += p * vols[i]
		den += vols[i]
	}
	if n == 0 {
		return math.NaN()
	}
	if den <= 0 {
		return sum / float64(n)
	}
	return num / den
}

// sumOver totals vols over [lo, hi] at indices whose price is present.
func sumOver(prices, vols []float64, lo, hi int) float64 {
	if lo < 0 {
		lo = 0
	}
	if hi >= len(prices) {
		hi = len(prices) - 1
	}
	var total float64
	for i := lo; i <= hi; i++ {
		if !math.IsNaN(prices[i]) {
			total += vols[i]
		}
	}
	return total
}

// logRetStd is the standard deviation of log returns between ADJACENT
// present buckets over [lo, hi]. Pairs separated by a gap are skipped (see
// Features.VolBid6h). NaN with fewer than 2 usable returns.
func logRetStd(prices []float64, lo, hi int) float64 {
	if lo < 0 {
		lo = 0
	}
	if hi >= len(prices) {
		hi = len(prices) - 1
	}
	var rets []float64
	for i := lo + 1; i <= hi; i++ {
		a, b := prices[i-1], prices[i]
		if math.IsNaN(a) || math.IsNaN(b) || a <= 0 || b <= 0 {
			continue
		}
		rets = append(rets, math.Log(b/a))
	}
	if len(rets) < 2 {
		return math.NaN()
	}
	var mean float64
	for _, r := range rets {
		mean += r
	}
	mean /= float64(len(rets))
	var ss float64
	for _, r := range rets {
		ss += (r - mean) * (r - mean)
	}
	return math.Sqrt(ss / float64(len(rets)-1))
}

// midChange is the log change in mid over the trailing backH hours, using
// the most recent present mid at each end. NaN when either end is missing
// or non-positive.
func midChange(mid []float64, nowIdx int, backH float64, bucketS int64) float64 {
	back := int(math.Round(backH * 3600 / float64(bucketS)))
	now, okNow := lastAtOrBefore(mid, nowIdx)
	then, okThen := lastAtOrBefore(mid, nowIdx-back)
	if !okNow || !okThen || now <= 0 || then <= 0 {
		return math.NaN()
	}
	return math.Log(now / then)
}

// ExtractFeatures computes the market state at now from s, which the caller
// MUST have already sliced to end at or before now. This function does not
// re-slice defensively: a caller that passes a series running past now is
// asking a lookahead question, and silently trimming would hide that bug
// instead of letting it surface in the extractor's own assertion.
//
// buy/sell are the quoted levels; touchRate and waitH come from the
// baseline's TouchStats. waitH may be nil (no historical start ever
// touched), which lands as NaN.
func ExtractFeatures(s series.MarketSeries, buy, sell int, touchRate float64, waitH *float64, now float64) Features {
	f := Features{
		QDistBuy: math.NaN(), QDistSell: math.NaN(),
		Chg15: math.NaN(), Chg30: math.NaN(), Chg60: math.NaN(),
		VolBid6h: math.NaN(), VolAsk6h: math.NaN(),
		Imbalance: math.NaN(), Spread: math.NaN(),
		TouchRate: touchRate, WaitH: math.NaN(),
	}
	if waitH != nil {
		f.WaitH = *waitH
	}
	if s.Len() == 0 {
		return f
	}

	bid, ask := s.Bid(), s.Ask()
	bidVol, askVol := s.BidVol(), s.AskVol()
	mid := s.Mid()
	bucketS := s.BucketS

	nowIdx := s.IndexOf(now)
	if nowIdx >= s.Len() {
		nowIdx = s.Len() - 1
	}
	if nowIdx < 0 {
		return f
	}

	back := func(h float64) int {
		return nowIdx - int(math.Round(h*3600/float64(bucketS)))
	}

	vwapBid := vwapOver(bid, bidVol, back(VWAPWindowH), nowIdx)
	vwapAsk := vwapOver(ask, askVol, back(VWAPWindowH), nowIdx)

	f.VolBid6h = logRetStd(bid, back(VolWindowH), nowIdx)
	f.VolAsk6h = logRetStd(ask, back(VolWindowH), nowIdx)

	// Quote distance. The z-score needs a positive scale; a zero or absent
	// volatility leaves the distance undefined rather than infinite.
	if !math.IsNaN(vwapBid) && !math.IsNaN(f.VolBid6h) && f.VolBid6h > 0 && vwapBid > 0 {
		f.QDistBuy = (float64(buy) - vwapBid) / (vwapBid * f.VolBid6h)
	}
	if !math.IsNaN(vwapAsk) && !math.IsNaN(f.VolAsk6h) && f.VolAsk6h > 0 && vwapAsk > 0 {
		f.QDistSell = (vwapAsk - float64(sell)) / (vwapAsk * f.VolAsk6h)
	}
	if !math.IsNaN(vwapBid) && !math.IsNaN(vwapAsk) && vwapBid > 0 {
		f.Spread = (vwapAsk - vwapBid) / vwapBid
	}

	f.Chg15 = midChange(mid, nowIdx, 0.25, bucketS)
	f.Chg30 = midChange(mid, nowIdx, 0.50, bucketS)
	f.Chg60 = midChange(mid, nowIdx, 1.00, bucketS)

	f.BidVol = sumOver(bid, bidVol, back(VolumeWindowH), nowIdx)
	f.AskVol = sumOver(ask, askVol, back(VolumeWindowH), nowIdx)
	if tot := f.BidVol + f.AskVol; tot > 0 {
		f.Imbalance = (f.BidVol - f.AskVol) / tot
	}

	return f
}

// Names are the feature column names, in the fixed order Values returns
// them. Order is load-bearing: the fitted coefficient vector is indexed by
// it, so appending is safe and reordering is not.
var Names = []string{
	"qdist_buy", "qdist_sell",
	"chg15", "chg30", "chg60",
	"vol_bid_6h", "vol_ask_6h",
	"bid_vol", "ask_vol", "imbalance",
	"touch_rate", "wait_h", "spread",
}

// Values returns the features in Names order.
func (f Features) Values() []float64 {
	return []float64{
		f.QDistBuy, f.QDistSell,
		f.Chg15, f.Chg30, f.Chg60,
		f.VolBid6h, f.VolAsk6h,
		f.BidVol, f.AskVol, f.Imbalance,
		f.TouchRate, f.WaitH, f.Spread,
	}
}
