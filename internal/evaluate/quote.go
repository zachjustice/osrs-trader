package evaluate

import (
	"fmt"
	"math"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/taxes"
)

// crossScreen is candidatePlans' pre-estimator affordability check for a
// crossed (buy, sell) pair: the same net_unit > 0 condition quoteAt applies
// after tax (see quoteAt's `net <= 0` early return), evaluated here in pure
// integer arithmetic so a pair that was always going to be discarded never
// reaches a series/estimator call. Reuses taxes.GeTaxDefault rather than
// reimplementing the tax rule — see the SpreadAlphas doc comment for the
// measured effect of running this before the cross product.
func crossScreen(buy, sell int, itemID int64) bool {
	tax := taxes.GeTaxDefault(sell, int(itemID))
	return sell-tax-buy > 0
}

// pricePlan is one integer (Buy, Sell) candidate for quoteAt to price,
// carrying the provenance (candidatePlans's dedup decision) that becomes
// the priced Quote's Q/Source/SpreadAlpha. quoteAt no longer derives Buy/
// Sell itself — a spread-anchored plan's levels come from spreadPlans, not
// from cleanLevel at a q — so candidatePlans is the one place that does.
type pricePlan struct {
	Buy, Sell   int
	Q           float64
	Source      PlanSource
	SpreadAlpha float64
}

// candidatePlans builds the set of integer (Buy, Sell) plans evaluate
// prices, in a fixed, deterministic order: QGrid's quantile plans first, in
// QGrid order (unchanged — this is the default-off invariant), then — only
// when wideGrid is set — the CROSS PRODUCT of the union of both grids'
// price LEVELS, over every (buy, sell) combination not already produced.
//
// It is a cross product, not a diagonal pairing (buy_k with sell_k, same
// k), because a diagonal pairing cannot express "aggressive on one leg,
// passive on the other" — and that trade is the entire point of a wider
// grid. Diagonal pairing spends the same fraction of the spread on BOTH
// legs at once, so its margin is spread*(1-2*a): at SpreadAlphas' widest
// alpha (0.45) that is 10% of the spread, which after integer rounding and
// GE tax is negative or zero for most items, so the aggressive end of the
// old diagonal grid discarded itself. Measured on 214 items with a positive
// spread, counting plans that survive the net>0 screen below: 1.94
// tradable plans/item diagonally, 5.55 by cross product.
//
// The two legs are already priced independently everywhere else in this
// package — separate fill models over separate conditioning populations
// (estimators.FillCurve on the buy leg's startGrid, estimators.
// SellFillCurve on RoundTrip's conditioning set), whose measured depth
// differs by a median factor of ~0.61. Pairing the legs diagonally was the
// anomaly, not the cross product.
//
// The union, not two independent grids, is what keeps this affordable: a
// spread level that happens to equal a quantile level (the common case on
// a thin item — see SpreadAlphas) contributes exactly one entry to the
// level set, not two, so the cross product does not double-count it.
//
// Before pricing any pair, crossScreen applies the SAME net_unit > 0
// condition quoteAt applies after tax, in pure integer arithmetic. This
// changes no outcome — a pair that fails it would have been discarded by
// quoteAt regardless — it only avoids paying for the estimator work on
// plans that were always going to be discarded. Measured on the same
// panel: median ~14 priced plans/item after the screen, versus a naive
// (unscreened) cross product's up to 81 (9 levels x 9 levels).
//
// A quantile plan's levels truncate the cleaned/VWAP float level to int
// (truncation, not rounding, is INTENTIONAL: both levels are always >= 0,
// so Go's truncating int() conversion is the right operation here). A
// spread plan's levels round instead — see spreadPlans.
//
// Dedup is on the integer (Buy, Sell) pair, not on Q/alpha: a crossed pair
// that lands on a pair a quantile plan already produced is priced ONCE and
// keeps the quantile provenance, since the quantile plan is the incumbent
// — that is what makes the wide grid free on the items that don't need it
// (see SpreadAlphas). Quantile plans are never deduped against EACH OTHER,
// even when two q's collapse to the same integers: pricing both is exactly
// what the pre-wide-grid code did, so with wideGrid false this returns
// EXACTLY QGrid's plans, in QGrid's order — the default-off invariant this
// change must never move.
//
// A crossed plan that happens to reproduce one of spreadPlans' own diagonal
// pairs keeps that pair's alpha (Source PlanSpread, SpreadAlpha set); every
// other crossed pair is genuinely off-diagonal, has no single fraction-of-
// spread that describes it (its buy and sell levels can come from different
// q's, different alphas, or one of each), and is tagged Source PlanSpread
// with SpreadAlpha left at its uninformative zero value — PlanSource still
// distinguishes only "QGrid's own diagonal plans" from "everything the
// wide-grid experiment added", which is the distinction PlanSource's own
// doc comment already draws.
func candidatePlans(sClean series.MarketSeries, now float64, itemID int64, wideGrid bool) []pricePlan {
	var plans []pricePlan
	seen := make(map[[2]int]bool, len(QGrid))
	var buyLevels, sellLevels []int
	buySeen := make(map[int]bool, len(QGrid)+len(SpreadAlphas))
	sellSeen := make(map[int]bool, len(QGrid)+len(SpreadAlphas))
	addBuyLevel := func(v int) {
		if !buySeen[v] {
			buySeen[v] = true
			buyLevels = append(buyLevels, v)
		}
	}
	addSellLevel := func(v int) {
		if !sellSeen[v] {
			sellSeen[v] = true
			sellLevels = append(sellLevels, v)
		}
	}
	for _, q := range QGrid {
		buyF := cleanLevel(sClean, now, q, series.Bid)
		sellF := cleanLevel(sClean, now, 1-q, series.Ask)
		if buyF == nil || sellF == nil {
			continue
		}
		buy, sell := int(*buyF), int(*sellF)
		seen[[2]int{buy, sell}] = true
		plans = append(plans, pricePlan{Buy: buy, Sell: sell, Q: q, Source: PlanQuantile})
		if wideGrid {
			addBuyLevel(buy)
			addSellLevel(sell)
		}
	}
	if !wideGrid {
		return plans
	}

	// alphaAt records the SpreadAlphas fraction of any pair that exactly
	// reproduces one of spreadPlans' own diagonal (buy_k, sell_k) plans, so
	// that specific, meaningful pair keeps its alpha once it is crossed back
	// in below — everything else the cross product adds has no single
	// fraction to report.
	alphaAt := make(map[[2]int]float64)
	for _, sp := range spreadPlans(sClean, now) {
		addBuyLevel(sp.Buy)
		addSellLevel(sp.Sell)
		alphaAt[[2]int{sp.Buy, sp.Sell}] = sp.Alpha
	}

	for _, buy := range buyLevels {
		for _, sell := range sellLevels {
			key := [2]int{buy, sell}
			if seen[key] {
				continue
			}
			seen[key] = true
			if !crossScreen(buy, sell, itemID) {
				continue
			}
			alpha := alphaAt[key]
			plans = append(plans, pricePlan{Buy: buy, Sell: sell, Source: PlanSpread, SpreadAlpha: alpha})
		}
	}
	return plans
}

// quoteAt prices one plan. Levels come from the plan (already cleaned
// integers, see candidatePlans); fill probabilities from RAW data
// (divergence #1, package doc comment). Returns nil if net_unit <= 0 after
// tax.
func quoteAt(item ItemMeta, s5mRaw, s5mClean, s1hClean series.MarketSeries, p pricePlan, now float64, o evalOpts) *Quote {
	// buyWin and sellWin are the two (deadline, recency half-life) pairs
	// this quote is priced under, and the ONLY windows anything below is
	// allowed to build. On every shipped path they come from defaultOpts,
	// i.e. NewWindow(cfg.HorizonHours) and NewWindow(cfg.SellWindowHours),
	// so H == HalfLifeH throughout. cfg is not a parameter here at all any
	// more: once the windows arrive in o, nothing in this function read it,
	// and a *config.Config in the signature would advertise a configurability
	// that no longer exists.
	buyWin, sellWin := o.buyWin, o.sellWin
	buy := p.Buy
	sell := p.Sell
	tax := taxes.GeTaxDefault(sell, int(item.ID))
	net := sell - tax - buy
	if net <= 0 {
		return nil
	}

	// Buy fill, RAW (divergence #1): one FillCurve answers all three buy-leg
	// questions off ONE censor-safe start population — whether the bid
	// touches buy inside the window, how long until the first unit, and
	// (below, once the size is known) how much of the order actually fills
	// and when it finishes. side is always series.Bid here, a value the
	// curve always accepts, so the error return is unreachable.
	curve, _ := estimators.NewFillCurve(s5mRaw, series.Bid, float64(buy), buyWin, now, estimators.BuyQueueShare)
	buyTouch := curve.Touch()
	if o.relativeTouch {
		buyTouch, _ = estimators.RelativeTouchStats(s5mRaw, series.Bid, float64(buy), buyWin, now)
	}
	pBuy := buyTouch.Est

	// Round-trip (sell | buy) series policy: sell_window_h > LongSellWindowH
	// -> cleaned 1h series; otherwise 5m raw, refit on cleaned 1h if the 5m
	// result is starved (n_conditioning < RTMinConditioning).
	//
	// sellWindowH is the sell DEADLINE and nothing else. Both branches
	// below key off it -- the LongSellWindowH series policy and the
	// starvation refit -- and both are questions about how long the
	// operator will wait, never about how the population is weighted.
	// Deriving it from sellWin.HalfLifeH instead would fail silently: a
	// 24h half-life would trip LongSellWindowH, move the whole sell-side
	// population onto the cleaned 1h rollup and starve RoundTrip to
	// {0,0}, which reads as a catastrophic finding rather than a bug.
	sellWindowH := sellWin.H
	var rt estimators.RoundTripResult
	// sellSeries is the series the round trip was actually fitted on. The
	// sell fill curve MUST be built on the same one: the two read the same
	// conditioning population, and a population laid on a different series
	// is a different population. Getting this wrong is not a small error —
	// a 36h sell window over a 24h 5m series admits no censor-safe start at
	// all, so the curve would report that nothing ever sells and every item
	// would price as a total loss.
	sellSeries := s5mRaw
	if sellWindowH > LongSellWindowH {
		sellSeries = s1hClean
		rt = estimators.RoundTrip(s1hClean, buy, sell, buyWin, sellWin, now)
	} else {
		rt = estimators.RoundTrip(s5mRaw, buy, sell, buyWin, sellWin, now)
		if rt.NConditioning < RTMinConditioning && s1hClean.Len() > 0 {
			sellSeries = s1hClean
			rt = estimators.RoundTrip(s1hClean, buy, sell, buyWin, sellWin, now)
		}
	}

	// Sell fill: the twin of the buy curve, over the SAME conditioning
	// population RoundTrip just scored (estimators.newSellConditioning), so
	// p_sell, hold_h, E[sold] and t_sell are four statements about one set
	// of historical moments. It answers how much of the position clears
	// inside the sell window and how long the whole of it takes — the sell
	// leg had neither, and priced a thirty-thousand-unit position as
	// clearing exactly as fast as a one-unit one.
	//
	// It follows the round trip onto whichever series that was fitted on,
	// including the cleaned 1h rollup. That is a divergence from the buy
	// leg, which is always raw 5m (Rule 3), and it is forced rather than
	// chosen: the two must share a population, and RoundTrip's series
	// policy is what decides which population exists.
	sellCurve := estimators.NewSellFillCurve(sellSeries, buy, sell, sellWin, now, estimators.SellQueueShare)

	// Sizing on the CLEANED, lookback-sliced 5m series for the flow
	// measurement, and on the RAW curves for the size choice (GE buy-limit
	// applied). base carries everything the objective needs EXCEPT the
	// size, so the search scores candidate sizes with the shipped
	// Quote.Score() rather than a formula standing in for it.
	base := Quote{
		Q: p.Q, Source: p.Source, SpreadAlpha: p.SpreadAlpha,
		Buy: buy, Sell: sell, NetUnit: float64(net),
		PBuy: pBuy, BuyWaitH: buyTouch.WaitH, RT: rt,
		HorizonH: buyWin.H, SellWindowH: sellWin.H,
		Fill: curve.Ladder(), SellFill: sellCurve.Ladder(),
	}
	limit := item.Limit
	sizing := SizeQty(s5mClean, curve, sellCurve, base, buyWin.H, now, &limit)

	// Expected slot occupancy is Quote.SlotHours(), computed on demand
	// from the fields set below rather than stored here: both legs priced
	// the same way, the (recency-median) time the leg actually takes when
	// it completes, or the FULL window it burns when it does not. The same
	// p_*_lcb appears in the slot cost and in the numerator (EProfit), so a
	// leg is never charged at one probability and paid at another. A
	// missing median -> conservatively the whole window.
	//
	// The buy leg used to be a flat horizon/2 for every item. That made
	// gp/slot-hr a rate over a constant, which is not a rate: a rune that
	// fills in five minutes was charged the same slot time as a piece of
	// gear that sits for an hour, so fast items were under-ranked and slow
	// ones over-ranked by exactly the ratio of their true fill times. The
	// buy window is an operator DEADLINE, not an estimate of how long the
	// item takes -- TouchStats.WaitH is the estimate.
	//
	// Both legs are now charged to the LAST unit rather than the first —
	// the buy leg since plans/done/2026_08_26-order-size-time.md, the sell leg since
	// plans/done/2026_08_26-sell-leg-fill.md. They were fixed in separate changes on
	// purpose: two legs at once makes the result unattributable.
	//
	// Known asymmetry, still deliberate and still unfixed: the sell leg is
	// charged unconditionally, not scaled by p_buy. A slot whose buy never
	// fills is really freed at the horizon, so this over-charges low-p_buy
	// items. That is the conservative direction (they are exactly the items
	// that get stuck), and it is a different defect — conditioning, not
	// first-unit-vs-last-unit — so it gets its own change.
	out := base
	out.Qty = sizing.Qty
	out.FillH, out.FillComplete = sizing.FillH, sizing.FillComplete
	out.SellH, out.SellComplete = sizing.SellH, sizing.SellComplete
	out.FullFlow, out.SizesConsidered = sizing.FullFlow, sizing.Considered
	return &out
}

// ouHalfLife is the reference's _ou_half_life: the mean-reversion
// half-life. On >= OUSparseMinMids same-bucket 5m mids, fit on the 5m mid
// series; else on the cleaned 1h mid series (sparse 5m fits misread
// multi-hour gaps as adjacent steps) — the choice of series is made purely
// on data length, NOT on whether the 5m fit itself succeeds: an item with
// enough 5m mids that nonetheless fails to fit stays "5m, no answer"
// rather than falling back to 1h. Returns (half-life or nil, source: "5m"
// or "1h").
func ouHalfLife(s5mClean, s1hClean series.MarketSeries) (*float64, string) {
	mid5 := filterNaN(s5mClean.Mid())
	if len(mid5) >= OUSparseMinMids {
		if hl, ok := estimators.OUHalfLife(mid5, Bucket5mHours); ok {
			return &hl, "5m"
		}
		return nil, "5m"
	}
	mid1 := filterNaN(s1hClean.Mid())
	if hl, ok := estimators.OUHalfLife(mid1, 1.0); ok {
		return &hl, "1h"
	}
	return nil, "1h"
}

// driftPerHorizon is the reference's _drift_per_horizon: the adverse-drift
// slope over the last DriftWindowHours of 1h mids (Theil-Sen), scaled to
// one horizon. nil when fewer than 8 points fall in the window (the
// drift_guard check is then skipped/passed). Uses the RAW 1h mids where
// both sides traded, matching the reference (drift is computed on the raw
// hourly rollup, not the cleaned one).
func driftPerHorizon(s1hRaw series.MarketSeries, cfg *config.Config, now float64) *float64 {
	cutoff := now - DriftWindowHours*3600
	ts := s1hRaw.Ts()
	bid := s1hRaw.Bid()
	ask := s1hRaw.Ask()

	var mids, tsH []float64
	for i := range ts {
		if !math.IsNaN(bid[i]) && !math.IsNaN(ask[i]) && float64(ts[i]) >= cutoff {
			mids = append(mids, (bid[i]+ask[i])/2.0)
			tsH = append(tsH, float64(ts[i])/3600.0)
		}
	}
	if len(mids) < 8 {
		return nil
	}
	slope := estimators.TheilSenDrift(mids, tsH)
	v := slope * cfg.HorizonHours
	return &v
}

// evalOpts is the private knob set the evaluation pipeline is run under:
// which experimental seam is active, and the (deadline, recency half-life)
// pair each leg is priced with. It is unexported and travels by value from
// exactly four exported entry points, so nothing outside this package can
// assemble one.
//
// THERE IS NO USABLE ZERO VALUE, and this is not a style preference. A
// zero estimators.Window means H == 0, which estimators.windowBuckets
// floors to a ONE-BUCKET window, and HalfLifeH == 0, which estimators.decay
// treats as uniform weighting. Both of those compile, neither errors, and
// both return entirely plausible-looking numbers. Always start from
// defaultOpts and set only the field the entry point is named for.
type evalOpts struct {
	relativeTouch   bool
	wideGrid        bool
	buyWin, sellWin estimators.Window
	// profile is the Personal-preference profile the check table judges
	// against. Only the min_profit check reads it.
	profile Profile
}

// defaultOpts is the shipped configuration: no experimental seam, and both
// windows coupled to their operator deadline via estimators.NewWindow, so
// the recency half-life equals the window on each leg, and the operator
// configuration's own profile (ConfigProfile). Every exported entry point
// starts here and changes exactly the one field it is named for, which is
// what makes it impossible for a seam to move a window by accident.
func defaultOpts(cfg *config.Config) evalOpts {
	return evalOpts{
		buyWin:  estimators.NewWindow(cfg.HorizonHours),
		sellWin: estimators.NewWindow(cfg.SellWindowHours),
		profile: ConfigProfile(cfg),
	}
}

// Evaluate computes ALL facts about item unconditionally, prices a Quote
// per q on QGrid, then runs the declarative check table. See the package
// doc comment ("Compute everything, then check") for why the two phases
// never interleave.
//
// s5m is the raw 5-minute series; s1h is the RAW to-1h rollup (this
// function derives .Clean() of both, and of the lookback-sliced s5m,
// itself — callers must NOT pre-clean either input). latest is nil when no
// /latest snapshot was fetched at all (staleness SKIPS); a non-nil
// *Latest, including LatestMissing(), means a snapshot was fetched
// (staleness runs, and FAILS for LatestMissing()). now is unix seconds;
// pass clock.Now().
func Evaluate(item ItemMeta, s5m, s1h series.MarketSeries, latest *Latest, cfg *config.Config, now float64) Evaluation {
	return evaluate(item, s5m, s1h, latest, cfg, now, defaultOpts(cfg))
}

// EvaluateGlobal runs the normal evaluation pipeline under
// GlobalAdmissionProfile instead of cfg's own trading values: cfg supplies
// only the tier's windows. It is how a shared Market Snapshot is scored once
// for every Account; ApplyProfile then turns its result into exactly what
// Evaluate would have returned under one Account's profile.
func EvaluateGlobal(item ItemMeta, s5m, s1h series.MarketSeries, latest *Latest, cfg *config.Config, now float64) Evaluation {
	o := defaultOpts(cfg)
	o.profile = GlobalAdmissionProfile()
	return evaluate(item, s5m, s1h, latest, cfg, now, o)
}

// EvaluateRelativeTouch runs the normal evaluation pipeline but estimates
// the buy touch probability from movements relative to each historical
// starting price. It is an experiment-only entry point: callers can replay
// its ranking against Evaluate without changing the live strategy.
func EvaluateRelativeTouch(item ItemMeta, s5m, s1h series.MarketSeries, latest *Latest, cfg *config.Config, now float64) Evaluation {
	o := defaultOpts(cfg)
	o.relativeTouch = true
	return evaluate(item, s5m, s1h, latest, cfg, now, o)
}

// EvaluateWideGrid runs the normal evaluation pipeline but prices each item
// over the wide plan grid — QGrid unioned with SpreadAlphas, deduplicated
// on the integer (Buy, Sell) pair (candidatePlans) — instead of QGrid
// alone. It is an experiment-only entry point, mirroring
// EvaluateRelativeTouch's seam exactly: callers can replay its ranking
// against Evaluate without changing the live strategy.
func EvaluateWideGrid(item ItemMeta, s5m, s1h series.MarketSeries, latest *Latest, cfg *config.Config, now float64) Evaluation {
	o := defaultOpts(cfg)
	o.wideGrid = true
	return evaluate(item, s5m, s1h, latest, cfg, now, o)
}

// EvaluateRecencyHalfLife runs the normal evaluation pipeline but weights
// each leg's start population by the given RECENCY half-life instead of by
// that leg's window. The two windows themselves are untouched, and stay
// cfg.HorizonHours and cfg.SellWindowHours: this seam decouples "how fast
// does this market's fill behaviour go stale" from "how long will the
// operator wait", which were one number until a horizon sweep needed to
// hold one fixed while varying the other. It is an experiment-only entry
// point, mirroring EvaluateRelativeTouch's and EvaluateWideGrid's seam.
//
// Passing cfg.HorizonHours and cfg.SellWindowHours reproduces Evaluate
// EXACTLY -- that identity is the seam's no-op proof, and the panel's
// TestBuildPanelSeamNoOp asserts it.
//
// The name is RecencyHalfLife, not HalfLife, because Evaluation.HalfLifeH
// and the "half_life" check in this same package already mean the OU
// MEAN-REVERSION half-life, an unrelated quantity.
//
// The half-lives are plain float64 hours, not estimators.Window values, on
// purpose: a caller cannot move a window by accident, and the experiment
// harness never has to name estimators.Window at all. A half-life <= 0
// means no recency weighting whatsoever (estimators.decay returns a flat
// weight), which is a legitimate arm of the sweep and is NOT rejected here.
func EvaluateRecencyHalfLife(item ItemMeta, s5m, s1h series.MarketSeries, latest *Latest, cfg *config.Config, now float64, buyHalfLifeH, sellHalfLifeH float64) Evaluation {
	o := defaultOpts(cfg)
	o.buyWin.HalfLifeH = buyHalfLifeH
	o.sellWin.HalfLifeH = sellHalfLifeH
	return evaluate(item, s5m, s1h, latest, cfg, now, o)
}

func volumeConcentrationPasses(maxFrac float64) bool {
	return maxFrac <= MaxBucketVolumeFrac
}

func halfLifePasses(halfLifeH, sellWindowH float64) bool {
	return halfLifeH <= sellWindowH
}

func minQtyPasses(qty int) bool {
	return qty >= 1
}

func evaluate(item ItemMeta, s5m, s1h series.MarketSeries, latest *Latest, cfg *config.Config, now float64, o evalOpts) Evaluation {
	// Lookback-slice the 5m series to the estimation window (matches the
	// reference's clean_series windowing: buckets with ts >= now -
	// lookback*3600).
	cutoff := now - LookbackHours*3600
	s5mWin := s5m
	if s5m.Len() > 0 {
		s5mWin = s5m.Slice(int64(cutoff), int64(now))
	}
	s5mClean := s5mWin.Clean()
	s1hClean := s1h.Clean()

	covBid := coverage(s5mClean, series.Bid)
	covAsk := coverage(s5mClean, series.Ask)
	maxFrac := maxBucketVolFrac(s5mClean)

	hl, ouSrc := ouHalfLife(s5mClean, s1hClean)
	drift := driftPerHorizon(s1h, cfg, now)

	// Price the plan grid (best = argmax score over plans that yield
	// net_unit > 0). candidatePlans returns exactly QGrid's plans, in
	// QGrid's order, when wideGrid is false.
	var best *Quote
	for _, p := range candidatePlans(s5mClean, now, item.ID, o.wideGrid) {
		quote := quoteAt(item, s5mWin, s5mClean, s1hClean, p, now, o)
		if quote == nil {
			continue
		}
		if best == nil || quote.Score() > best.Score() {
			best = quote
		}
	}

	var checks []Check
	add := func(name string, passed bool, detail string) {
		checks = append(checks, Check{name, passed, detail})
	}

	// -- data quality --
	add("coverage",
		covBid >= MinCoverage && covAsk >= MinCoverage,
		fmt.Sprintf("bid=%.2f ask=%.2f (min %s)", covBid, covAsk, floatDetail(MinCoverage)))

	if latest != nil {
		var highTs, lowTs int64
		if latest.HighTS != nil {
			highTs = *latest.HighTS
		}
		if latest.LowTS != nil {
			lowTs = *latest.LowTS
		}
		staleS := math.Max(now-float64(highTs), now-float64(lowTs))
		add("staleness", staleS <= MaxStalenessMin*60,
			fmt.Sprintf("oldest side %.0fm ago (max %.0fm)", staleS/60, MaxStalenessMin))
	}

	add("volume_concentration", volumeConcentrationPasses(maxFrac),
		fmt.Sprintf("max bucket = %.0f%% of window volume", maxFrac*100))

	// -- mean reversion --
	if hl == nil {
		add("mean_reversion", false,
			fmt.Sprintf("beta >= 0 or too little data (trending / random walk; %s fit)", ouSrc))
	} else {
		add("mean_reversion", true, fmt.Sprintf("half-life %.2fh (%s fit)", *hl, ouSrc))
		add("half_life", halfLifePasses(*hl, cfg.SellWindowHours),
			fmt.Sprintf("%.2fh vs sell window %sh", *hl, floatDetail(cfg.SellWindowHours)))
	}

	// -- has data / positive net --
	hasBid := countNonNaN(s5mClean.Bid()) > 0
	hasAsk := countNonNaN(s5mClean.Ask()) > 0

	if !(hasBid && hasAsk) {
		add("has_data", false, "one side has no cleaned buckets")
	} else if best == nil {
		add("positive_net", false, "no q in grid yields net_unit > 0 after tax")
	} else {
		add("positive_net", true,
			fmt.Sprintf("q=%.2f buy=%d sell=%d net=%.0f", best.Q, best.Buy, best.Sell, best.NetUnit))

		// Explicit, named liquidity gate on the raw fillable flow (a market
		// measurement), NOT on the capped qty — so a future sizing change
		// can't silently drop this protection.
		add("liquidity", best.FullFlow >= MinFillableFlow,
			fmt.Sprintf("fillable %.1f/horizon (min %s)", best.FullFlow, floatDetail(MinFillableFlow)))
		add("min_qty", minQtyPasses(best.Qty), fmt.Sprintf("qty=%d", best.Qty))

		// Expected fill: the sized order must expect to acquire at least
		// one WHOLE unit, given the buy price is touched at all. min_qty
		// above says the sizing produced a real order; this says the
		// market is expected to supply it.
		//
		// The floor is 1 because a game item is indivisible, not because
		// 1 is a tuned threshold — an order that expects 0.2 units is an
		// order that essentially never completes, whatever its margin.
		//
		// It is a check of its own rather than a tighter min_profit for
		// two reasons. It is a different failure with a different fix (the
		// market is too thin at this price, not the trade is unprofitable),
		// so `flip explain` should name it as one. And min_profit compares
		// against an operator floor that is currently zero: an item whose
		// expected fill is zero has a cycle profit of exactly zero, which
		// CLEARS a >= 0 floor. Without this check, "nothing is known to
		// fill here" would read as "no worse than break-even".
		add("expected_fill", best.Units() >= 1,
			fmt.Sprintf("expect %.2f of %d units (capacity %.1f)",
				best.Units(), best.Qty, best.Fill.Capacity()))

		// Buy-limit-aware cycle gate: floors on the profit for one full
		// buy-limit cycle, not one queue-share-capped shard. The floor is a
		// Personal preference; see MinProfitCheck and ApplyProfile.
		checks = append(checks, MinProfitCheck(*best, item.Limit, o.profile))

		// -- adverse drift guard --
		if drift == nil {
			add("drift_guard", true,
				fmt.Sprintf("insufficient 1h history in %sh window; skipped", floatDetailG(DriftWindowHours)))
		} else {
			threshold := -DriftGuardFrac * best.NetUnit
			add("drift_guard", *drift >= threshold,
				fmt.Sprintf("drift %+.1f gp/horizon vs %.1f threshold", *drift, threshold))
		}

	}

	var latestHigh, latestLow *int64
	if latest != nil {
		latestHigh = latest.High
		latestLow = latest.Low
	}

	return Evaluation{
		Item: item, HalfLifeH: hl, OUSource: ouSrc, DriftPerHorizon: drift,
		CoverageBid: covBid, CoverageAsk: covAsk, Best: best, Checks: checks,
		LatestHigh: latestHigh, LatestLow: latestLow,
	}
}
