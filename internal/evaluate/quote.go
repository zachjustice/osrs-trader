package evaluate

import (
	"fmt"
	"math"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/taxes"
)

// quoteAt prices one plan at q. Levels are computed on CLEANED data; fill
// probabilities on RAW data (divergence #1, package doc comment). Returns
// nil if either side has no cleaned level, or if net_unit <= 0 after tax.
func quoteAt(item ItemMeta, s5mRaw, s5mClean, s1hClean series.MarketSeries, q float64, cfg *config.Config, now float64, relativeTouch bool) *Quote {
	buyF := cleanLevel(s5mClean, now, q, series.Bid)
	sellF := cleanLevel(s5mClean, now, 1-q, series.Ask)
	if buyF == nil || sellF == nil {
		return nil
	}
	// OSRS prices are integers; truncate the cleaned/VWAP float level to
	// int. Truncation (not rounding) is INTENTIONAL: both levels are
	// always >= 0, so Go's truncating int() conversion is the right
	// operation here.
	buy := int(*buyF)
	sell := int(*sellF)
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
	curve, _ := estimators.NewFillCurve(s5mRaw, series.Bid, float64(buy), cfg.HorizonHours, now, estimators.BuyQueueShare)
	buyTouch := curve.Touch()
	if relativeTouch {
		buyTouch, _ = estimators.RelativeTouchStats(s5mRaw, series.Bid, float64(buy), cfg.HorizonHours, now)
	}
	pBuy := buyTouch.Est

	// Round-trip (sell | buy) series policy: sell_window_h > LongSellWindowH
	// -> cleaned 1h series; otherwise 5m raw, refit on cleaned 1h if the 5m
	// result is starved (n_conditioning < RTMinConditioning).
	sellWindowH := cfg.SellWindowHours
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
		rt = estimators.RoundTrip(s1hClean, buy, sell, cfg.HorizonHours, sellWindowH, now)
	} else {
		rt = estimators.RoundTrip(s5mRaw, buy, sell, cfg.HorizonHours, sellWindowH, now)
		if rt.NConditioning < RTMinConditioning && s1hClean.Len() > 0 {
			sellSeries = s1hClean
			rt = estimators.RoundTrip(s1hClean, buy, sell, cfg.HorizonHours, sellWindowH, now)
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
	sellCurve := estimators.NewSellFillCurve(sellSeries, buy, sell, sellWindowH, now, estimators.SellQueueShare)

	// Sizing on the CLEANED, lookback-sliced 5m series for the flow
	// measurement, and on the RAW curves for the size choice (GE buy-limit
	// applied). base carries everything the objective needs EXCEPT the
	// size, so the search scores candidate sizes with the shipped
	// Quote.Score() rather than a formula standing in for it.
	base := Quote{
		Q: q, Buy: buy, Sell: sell, NetUnit: float64(net),
		PBuy: pBuy, BuyWaitH: buyTouch.WaitH, RT: rt,
		HorizonH: cfg.HorizonHours, SellWindowH: sellWindowH,
		Fill: curve.Ladder(), SellFill: sellCurve.Ladder(),
	}
	limit := item.Limit
	sizing := SizeQty(s5mClean, curve, sellCurve, base, cfg.HorizonHours, now, &limit)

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
	// the buy leg since plans/order-size-time.md, the sell leg since
	// plans/sell-leg-fill.md. They were fixed in separate changes on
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
	return evaluate(item, s5m, s1h, latest, cfg, now, false)
}

// EvaluateRelativeTouch runs the normal evaluation pipeline but estimates
// the buy touch probability from movements relative to each historical
// starting price. It is an experiment-only entry point: callers can replay
// its ranking against Evaluate without changing the live strategy.
func EvaluateRelativeTouch(item ItemMeta, s5m, s1h series.MarketSeries, latest *Latest, cfg *config.Config, now float64) Evaluation {
	return evaluate(item, s5m, s1h, latest, cfg, now, true)
}

func evaluate(item ItemMeta, s5m, s1h series.MarketSeries, latest *Latest, cfg *config.Config, now float64, relativeTouch bool) Evaluation {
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

	// Price the q grid (best = argmax score over q that yields net_unit >
	// 0).
	var best *Quote
	for _, q := range QGrid {
		quote := quoteAt(item, s5mWin, s5mClean, s1hClean, q, cfg, now, relativeTouch)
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

	add("volume_concentration", maxFrac <= MaxBucketVolumeFrac,
		fmt.Sprintf("max bucket = %.0f%% of window volume", maxFrac*100))

	// -- mean reversion --
	if hl == nil {
		add("mean_reversion", false,
			fmt.Sprintf("beta >= 0 or too little data (trending / random walk; %s fit)", ouSrc))
	} else {
		add("mean_reversion", true, fmt.Sprintf("half-life %.2fh (%s fit)", *hl, ouSrc))
		add("half_life", *hl <= cfg.SellWindowHours,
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
		add("min_qty", best.Qty >= 1, fmt.Sprintf("qty=%d", best.Qty))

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
		// buy-limit cycle, not one queue-share-capped shard.
		cycleProfit := best.CycleProfit(item.Limit)
		add("min_profit", cycleProfit >= float64(cfg.MinProfitPerSlot),
			fmt.Sprintf("cycle profit %s (min %s)", commaFloat0(cycleProfit), commaInt(cfg.MinProfitPerSlot)))

		// -- adverse drift guard --
		if drift == nil {
			add("drift_guard", true,
				fmt.Sprintf("insufficient 1h history in %sh window; skipped", floatDetailG(DriftWindowHours)))
		} else {
			threshold := -DriftGuardFrac * best.NetUnit
			add("drift_guard", *drift >= threshold,
				fmt.Sprintf("drift %+.1f gp/horizon vs %.1f threshold", *drift, threshold))
		}

		// -- divergence: /latest inside the 24h [Q05, Q95] band --
		if latest != nil && latest.Low != nil && *latest.Low != 0 && latest.High != nil && *latest.High != 0 {
			loLo := rawQuantile(s5mClean, series.Bid, 0.05)
			loHi := rawQuantile(s5mClean, series.Bid, 0.95)
			hiLo := rawQuantile(s5mClean, series.Ask, 0.05)
			hiHi := rawQuantile(s5mClean, series.Ask, 0.95)
			low := float64(*latest.Low)
			high := float64(*latest.High)
			ok := loLo <= low && low <= loHi && hiLo <= high && high <= hiHi
			add("divergence", ok,
				fmt.Sprintf("latest low=%d in %s, high=%d in %s",
					*latest.Low, tupleDetail(loLo, loHi), *latest.High, tupleDetail(hiLo, hiHi)))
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
