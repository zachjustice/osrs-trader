package backtest

import (
	"fmt"
	"sort"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/series"
	"github.com/zachjustice/osrs-trader/internal/taxes"
)

const (
	bucketSeconds5m int64 = 300
	bucketSeconds1h int64 = 3600
)

// itemSeries is one item's full replay universe entry: its identity/limit,
// plus its complete observed 5m and 1h bucket history (each ascending by
// timestamp, never pre-filtered to any one cycle's window — replay() does
// that per cycle so a bucket outside one cycle's window can still fall
// inside another's).
//
// Buckets1h is the REAL fetched 1h series for SourceAPI, or the
// aggregate1h rollup of Buckets5m for SourceDB — never a
// series.MarketSeries.To1h() of the (much shorter) per-cycle lookback
// slice, which is why it is carried alongside Buckets5m rather than
// derived from it inside the cycle loop.
type itemSeries struct {
	Meta      evaluate.ItemMeta
	Buckets5m []series.Row
	Buckets1h []series.Row
}

// applyPnL turns one SimulateFlip Outcome (with a qty) into realized P&L:
// taxed sale proceeds on the sold units, plus any leftover (bought-sold)
// marked to Outcome.ExitBid, also taxed. This is the package's only P&L
// arithmetic, entirely through internal/taxes.
func applyPnL(itemID int64, buyPrice, sellPrice int, outcome estimators.Outcome) float64 {
	bought, sold := outcome.Bought, outcome.Sold
	if bought == 0 {
		return 0.0
	}
	tax := taxes.GeTaxDefault(sellPrice, int(itemID))
	pnl := float64(sold) * float64(sellPrice-tax-buyPrice)
	leftover := bought - sold
	if leftover > 0 && outcome.ExitBid != nil {
		exitPx := *outcome.ExitBid
		exitTax := taxes.GeTaxDefault(int(exitPx), int(itemID))
		pnl += float64(leftover) * (exitPx - float64(exitTax) - float64(buyPrice))
	}
	return pnl
}

// sliceLoIncHiExc returns the rows with lo <= Timestamp < hi.
func sliceLoIncHiExc(rows []series.Row, lo, hi int64) []series.Row {
	start := sort.Search(len(rows), func(i int) bool { return rows[i].Timestamp >= lo })
	end := sort.Search(len(rows), func(i int) bool { return rows[i].Timestamp >= hi })
	return rows[start:end]
}

// sliceCompletedHours returns the hourly rows that had FULLY ELAPSED by t0,
// i.e. Timestamp + 3600 <= t0.
//
// The obvious rule, Timestamp < t0, is wrong here and was a real lookahead
// bug. An hourly bucket is a rollup of the 5m buckets across its whole
// hour, so the bucket that CONTAINS t0 summarises data from both sides of
// it. Cycle starts advance by horizon_hours from a 5m-aligned origin and
// are therefore routinely not hour-aligned, so that straddling bucket was
// routinely admitted: with a price that jumps at 10:35, the 10:00 bucket
// was visible to a decision made at 10:30, carrying a VWAP the evaluator
// could not have known. It reached ouHalfLife and RoundTrip's starved-5m
// fallback, flattering mean-reversion and sell-side estimates.
//
// This only ever affected REPLAY. Live, the bucket containing "now" holds
// only data up to now, so there is nothing to leak.
func sliceCompletedHours(rows []series.Row, t0 int64) []series.Row {
	end := sort.Search(len(rows), func(i int) bool { return rows[i].Timestamp+bucketSeconds1h > t0 })
	return rows[:end]
}

// sliceInclusive returns the rows with lo <= Timestamp <= hi.
func sliceInclusive(rows []series.Row, lo, hi int64) []series.Row {
	start := sort.Search(len(rows), func(i int) bool { return rows[i].Timestamp >= lo })
	end := sort.Search(len(rows), func(i int) bool { return rows[i].Timestamp > hi })
	return rows[start:end]
}

func meanF(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func meanBool(xs []bool) float64 {
	if len(xs) == 0 {
		return 0
	}
	c := 0
	for _, x := range xs {
		if x {
			c++
		}
	}
	return float64(c) / float64(len(xs))
}

// replay runs the shared cycle-by-cycle loop over an ordered item universe.
//
// items MUST be in the exact order the caller's data source produced them
// (see runAPI/runDB's doc comments for what that order is per source) —
// iteration order determines which candidates still get a slot once a
// cycle's n_slots/budget is exhausted, so it is a load-bearing input, not
// an implementation detail.
//
// relativeTouch and wideGrid are two independent experiment seams into
// evaluate (EvaluateRelativeTouch / EvaluateWideGrid); callers are expected
// to enforce that at most one is set (see cmd/flip/backtest.go) since this
// function itself just checks relativeTouch first.
func replay(items []itemSeries, cfg *config.Config, endTS *int64, trace bool, note string, relativeTouch, wideGrid, rankByScore bool) (*Result, error) {
	horizonS := int64(cfg.HorizonHours * 3600)
	lookbackS := int64(evaluate.LookbackHours * 3600)
	sellWindowS := int64(cfg.SellWindowHours * 3600)

	tsSet := map[int64]struct{}{}
	for _, it := range items {
		for _, b := range it.Buckets5m {
			tsSet[b.Timestamp] = struct{}{}
		}
	}
	if len(tsSet) == 0 {
		return nil, &InsufficientDataError{"Not enough history to backtest."}
	}
	allTS := make([]int64, 0, len(tsSet))
	for t := range tsSet {
		if endTS == nil || t <= *endTS {
			allTS = append(allTS, t)
		}
	}
	if len(allTS) == 0 {
		return nil, &InsufficientDataError{"Not enough history to backtest."}
	}
	sort.Slice(allTS, func(i, j int) bool { return allTS[i] < allTS[j] })

	// Need a full lookback, then a buy window, then a full sell window.
	neededS := lookbackS + horizonS + sellWindowS
	firstStart := allTS[0] + lookbackS
	lastStart := allTS[len(allTS)-1] - horizonS - sellWindowS
	if lastStart < firstStart {
		return nil, &InsufficientDataError{fmt.Sprintf(
			"Not enough history to backtest: have %.1fh, need >= %.1fh (lookback + horizon + sell_window).",
			float64(allTS[len(allTS)-1]-allTS[0])/3600.0, float64(neededS)/3600.0)}
	}

	var cycleStarts []int64
	for t := firstStart; t <= lastStart; t += horizonS {
		cycleStarts = append(cycleStarts, t)
	}
	if len(cycleStarts) == 0 {
		return nil, &InsufficientDataError{"Not enough history to backtest."}
	}

	type plan struct {
		ev evaluate.Evaluation
		it *itemSeries
	}
	type chosenPlan struct {
		quote evaluate.Quote
		it    *itemSeries
	}

	var cyclePnls []float64
	var predPB, predPS []float64
	var realB, realS []bool
	var buyFracs, sellFracs []float64
	var maxWindowTS int64
	var traceLines []TraceLine

	for _, t0 := range cycleStarts {
		var plans []plan
		for i := range items {
			it := &items[i]
			hist := sliceLoIncHiExc(it.Buckets5m, t0-lookbackS, t0)
			buyWin := sliceLoIncHiExc(it.Buckets5m, t0, t0+horizonS)
			if len(hist) < 1 || len(buyWin) == 0 {
				continue
			}
			hist1h := sliceCompletedHours(it.Buckets1h, t0)

			s5m := series.FromDB(hist, hist[0].Timestamp, hist[len(hist)-1].Timestamp, bucketSeconds5m)
			var s1h series.MarketSeries
			if len(hist1h) > 0 {
				s1h = series.FromDB(hist1h, hist1h[0].Timestamp, hist1h[len(hist1h)-1].Timestamp, bucketSeconds1h)
			} else {
				s1h = s5m.To1h()
			}

			ev := evaluate.Evaluate(it.Meta, s5m, s1h, nil, cfg, float64(t0))
			if relativeTouch {
				ev = evaluate.EvaluateRelativeTouch(it.Meta, s5m, s1h, nil, cfg, float64(t0))
			} else if wideGrid {
				ev = evaluate.EvaluateWideGrid(it.Meta, s5m, s1h, nil, cfg, float64(t0))
			}
			if ev.Rejected() != nil || ev.Best == nil {
				continue
			}
			plans = append(plans, plan{ev: ev, it: it})
		}

		if rankByScore {
			sort.SliceStable(plans, func(i, j int) bool {
				return plans[i].ev.Best.Score() > plans[j].ev.Best.Score()
			})
		}

		// Per-cycle selection: a real joint deployment against a shared
		// gold budget, iterated in `plans` order (== the caller's item
		// order), capped at n_slots, skipping any candidate whose full
		// cost exceeds the REMAINING budget. See the package doc comment
		// for why this is not evaluate.Allocate.
		budget := cfg.AvailableGold
		var chosen []chosenPlan
		for _, p := range plans {
			if len(chosen) >= cfg.NSlots {
				break
			}
			quote := *p.ev.Best
			cost := int64(quote.Buy) * int64(quote.Qty)
			if cost > budget {
				continue
			}
			chosen = append(chosen, chosenPlan{quote: quote, it: p.it})
			budget -= cost
		}

		pnl := 0.0
		for _, c := range chosen {
			// Simulate the ENTIRE canonical event (buy fill + sell fill)
			// in ONE SimulateFlip call against a dense series covering
			// the buy window and (generously) the sell window.
			spanEnd := t0 + horizonS + sellWindowS
			spanRows := sliceInclusive(c.it.Buckets5m, t0, spanEnd)
			if len(spanRows) == 0 {
				continue
			}
			sEvent := series.FromDB(spanRows, t0, spanEnd, bucketSeconds5m)
			qty := c.quote.Qty
			outcome := estimators.SimulateFlip(
				sEvent, c.quote.Buy, c.quote.Sell, float64(t0),
				cfg.HorizonHours, cfg.SellWindowHours, &qty, estimators.ReplayFillRate)

			rPnl := applyPnL(c.it.Meta.ID, c.quote.Buy, c.quote.Sell, outcome)
			buyTouched := outcome.BuyTouchTS != nil
			sellTouched := outcome.SellTouchTS != nil

			if trace {
				traceLines = append(traceLines, TraceLine{
					CycleTS: t0, ItemID: c.it.Meta.ID, ItemName: c.it.Meta.Name,
					Buy: c.quote.Buy, Sell: c.quote.Sell,
					Bought: outcome.Bought, Sold: outcome.Sold, PnL: rPnl,
					NetUnit: c.quote.NetUnit, FullFlow: c.quote.FullFlow, Score: c.quote.Score(),
				})
			}

			pnl += rPnl
			if last := spanRows[len(spanRows)-1].Timestamp; last > maxWindowTS {
				maxWindowTS = last
			}
			predPB = append(predPB, c.quote.PBuy.P)
			predPS = append(predPS, c.quote.RT.Est.P)
			realB = append(realB, buyTouched)
			if buyTouched {
				realS = append(realS, sellTouched)
			}
			if c.quote.Qty != 0 {
				buyFracs = append(buyFracs, float64(outcome.Bought)/float64(c.quote.Qty))
			}
			if outcome.Bought != 0 {
				sellFracs = append(sellFracs, float64(outcome.Sold)/float64(outcome.Bought))
			}
		}
		cyclePnls = append(cyclePnls, pnl)
	}

	if len(cyclePnls) == 0 {
		return nil, &InsufficientDataError{"No cycles produced any trades."}
	}

	n := float64(len(cyclePnls))
	sum := 0.0
	for _, p := range cyclePnls {
		sum += p
	}
	mean := sum / n

	// Max drawdown over the cumulative-pnl sequence: the running peak of
	// cum itself (no virtual zero baseline before the first cycle),
	// matching np.max(np.maximum.accumulate(cum) - cum) exactly — the
	// first cycle's own cum value IS the initial peak candidate.
	var cum, peak, maxDD float64
	profitable := 0
	for i, p := range cyclePnls {
		cum += p
		if i == 0 || cum > peak {
			peak = cum
		}
		if dd := peak - cum; dd > maxDD {
			maxDD = dd
		}
		if p > 0 {
			profitable++
		}
	}

	res := &Result{
		Cycles:         len(cyclePnls),
		GPPerCycle:     mean,
		GPPerHour:      mean / cfg.HorizonHours,
		ProfitableFrac: float64(profitable) / n,
		Total:          sum,
		MaxDrawdown:    maxDD,
		MaxWindowTS:    maxWindowTS,
		Note:           note,
		Trace:          traceLines,
	}
	if len(realB) > 0 {
		res.HasBuyTouch = true
		res.PredBuyTouch = meanF(predPB)
		res.RealBuyTouch = meanBool(realB)
		if len(buyFracs) > 0 {
			res.HasBuyFrac = true
			res.MeanBuyFrac = meanF(buyFracs)
		}
	}
	if len(realS) > 0 {
		res.HasSellTouch = true
		res.PredSellTouch = meanF(predPS)
		res.RealSellTouch = meanBool(realS)
		if len(sellFracs) > 0 {
			res.HasSellFrac = true
			res.MeanSellFrac = meanF(sellFracs)
		}
	}
	return res, nil
}
