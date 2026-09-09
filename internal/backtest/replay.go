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

// remainingBuyLimit returns the units still purchasable at decisionTS under
// the GE's rolling limit. Fills exactly at the four-hour boundary are
// expired; fills at the decision timestamp are still counted. Keeping this
// boundary in one helper makes the replay ledger auditable and prevents an
// order from being capped by its own future fill.
func remainingBuyLimit(limit int64, fills []estimators.BuyFill, decisionTS int64) int64 {
	used := int64(0)
	cutoff := decisionTS - int64(evaluate.BuyLimitWindowHours*3600)
	for _, f := range fills {
		if f.Timestamp > cutoff && f.Timestamp <= decisionTS {
			used += int64(f.Quantity)
		}
	}
	remaining := limit - used
	if remaining < 0 {
		return 0
	}
	return remaining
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
	return replayWithStart(items, cfg, nil, endTS, nil, trace, note, relativeTouch, wideGrid, rankByScore)
}

// exactCycleKey is a scheduleKey identity function: the schedule is keyed by
// the exact cycle start it was computed for, one entry per cycle. This is
// the per-cycle causal top-volume schedule's keying (see db.go's
// runDBWithStart) as opposed to buildHistoricalAdmission's coarser
// floorToHour keying, which intentionally shares one schedule entry across
// every cycle inside the same historical hour.
func exactCycleKey(t0 int64) int64 { return t0 }

// replayWithStart bounds the decision grid on three axes, which are NOT
// interchangeable:
//
//   - startTS filters cycle starts from the left. History before it stays
//     available to the evaluator as lookback.
//   - endTS pins the DATA: buckets after it are discarded before anything is
//     derived, so the grid's derived right edge moves with it.
//   - lastDecisionTS pins the GRID's right edge directly. Without it that
//     edge is derived as `last bucket - horizon - sell_window`, so it moves
//     with the very parameters a horizon sweep varies and two arms are
//     silently scored over different periods (plans/sweep-pinned-span.md).
//     When it is supplied and the data cannot cover it, this returns an
//     *InsufficientDataError rather than quietly scoring the shorter period
//     the data does support: a sweep with a mis-set span must produce a
//     refusal from its long arms, not a plausible answer.
func replayWithStart(items []itemSeries, cfg *config.Config, startTS, endTS, lastDecisionTS *int64, trace bool, note string, relativeTouch, wideGrid, rankByScore bool) (*Result, error) {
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
	grid, err := buildDecisionGrid(allTS[0], allTS[len(allTS)-1], cfg, startTS, lastDecisionTS, nil, false)
	if err != nil {
		return nil, err
	}
	return replayOnGrid(items, cfg, grid, trace, note, relativeTouch, wideGrid, rankByScore, nil, nil, len(items), nil, nil)
}

// decisionGrid is the complete set of cycle starts plus the requested or
// derived right-edge cap. It is computed independently of an item universe
// for historical-prefilter mode, which breaks the former cycle where loaded
// item series defined the grid but the grid was needed to define admission.
type decisionGrid struct {
	CycleStarts []int64
	LastStart   int64
}

// buildDecisionGrid owns the replay's decision-grid arithmetic. The
// compatibility path passes no minimum and therefore retains its historical
// behavior. Historical-prefilter mode supplies its admission warm-up bound;
// a caller-supplied start before the first valid grid point is refused.
func buildDecisionGrid(firstTS, lastTS int64, cfg *config.Config, startTS, lastDecisionTS, minimumCycleStart *int64, enforceStartMinimum bool) (decisionGrid, error) {
	horizonS := int64(cfg.HorizonHours * 3600)
	lookbackS := int64(evaluate.LookbackHours * 3600)
	sellWindowS := int64(cfg.SellWindowHours * 3600)

	// Need a full lookback, then a buy window, then a full sell window.
	neededS := lookbackS + horizonS + sellWindowS
	firstStart := firstTS + lookbackS
	// derivedLast is the latest cycle start the DATA can score: it shrinks
	// from the right as horizon + sell_window grows, which is exactly why a
	// caller comparing two horizons must be able to state the cap instead of
	// inheriting it.
	derivedLast := lastTS - horizonS - sellWindowS
	lastStart := derivedLast
	if lastDecisionTS != nil {
		if *lastDecisionTS > derivedLast {
			// The requested cap is LATER than the data can score. Truncating
			// to derivedLast here would answer a different question than the
			// caller asked, and would do it silently, so refuse instead.
			return decisionGrid{}, &InsufficientDataError{fmt.Sprintf(
				"--last-decision-ts %d over-runs the data: a cycle starting then needs data through %d (horizon %.1fh + sell_window %.1fh), but the data ends at %d; short by %.1fh. Pass --last-decision-ts %d or earlier, or collect more data.",
				*lastDecisionTS, *lastDecisionTS+horizonS+sellWindowS,
				cfg.HorizonHours, cfg.SellWindowHours, lastTS,
				float64(*lastDecisionTS-derivedLast)/3600.0, derivedLast)}
		}
		lastStart = *lastDecisionTS
	}
	if lastStart < firstStart {
		// Two ways to get here, with different fixes, so they get different
		// messages: either the caller's own cap lands before the first
		// scoreable start, or the data itself is too short to hold one cycle.
		if lastDecisionTS != nil {
			return decisionGrid{}, &InsufficientDataError{fmt.Sprintf(
				"--last-decision-ts %d precedes the earliest cycle start the data supports (%d): a cycle needs %.1fh of lookback behind it and the data starts at %d; short by %.1fh.",
				*lastDecisionTS, firstStart, evaluate.LookbackHours, firstTS,
				float64(firstStart-*lastDecisionTS)/3600.0)}
		}
		return decisionGrid{}, &InsufficientDataError{fmt.Sprintf(
			"Not enough history to backtest: have %.1fh, need >= %.1fh (lookback + horizon + sell_window).",
			float64(lastTS-firstTS)/3600.0, float64(neededS)/3600.0)}
	}

	cycleFloor := firstStart
	if minimumCycleStart != nil && *minimumCycleStart > cycleFloor {
		cycleFloor = *minimumCycleStart
	}
	firstValid := firstStart
	if firstValid < cycleFloor {
		steps := (cycleFloor - firstValid + horizonS - 1) / horizonS
		firstValid += steps * horizonS
	}
	if enforceStartMinimum && startTS != nil && minimumCycleStart != nil && *startTS < *minimumCycleStart {
		return decisionGrid{}, &InsufficientDataError{fmt.Sprintf(
			"--start-ts %d precedes the historical admission warm-up; the first valid timestamp is %d.",
			*startTS, firstValid)}
	}

	var cycleStarts []int64
	for t := firstStart; t <= lastStart; t += horizonS {
		if t < cycleFloor {
			continue
		}
		if startTS != nil && t < *startTS {
			continue
		}
		cycleStarts = append(cycleStarts, t)
	}
	if len(cycleStarts) == 0 {
		return decisionGrid{}, &InsufficientDataError{"Not enough history to backtest."}
	}
	return decisionGrid{CycleStarts: cycleStarts, LastStart: lastStart}, nil
}

// replayOnGrid runs the unchanged evaluator, allocation, fill simulation,
// buy-limit ledger, and P&L walk on an already-defined grid. When schedule is
// nil it iterates the static items slice exactly as compatibility replay did.
// Otherwise it resolves that cycle's ordered admission IDs through itemByID,
// looking the cycle up in schedule via scheduleKey (exactCycleKey for a
// per-cycle schedule, floorToHour for buildHistoricalAdmission's per-hour
// one) -- ignored when schedule is nil.
func replayOnGrid(items []itemSeries, cfg *config.Config, grid decisionGrid, trace bool, note string, relativeTouch, wideGrid, rankByScore bool, schedule map[int64][]int64, scheduleKey func(int64) int64, universeSize int, admission *AdmissionSummary, audit []AdmissionAuditRow) (*Result, error) {
	horizonS := int64(cfg.HorizonHours * 3600)
	lookbackS := int64(evaluate.LookbackHours * 3600)
	sellWindowS := int64(cfg.SellWindowHours * 3600)
	cycleStarts := grid.CycleStarts
	lastStart := grid.LastStart

	staticItems := make([]*itemSeries, len(items))
	itemByID := make(map[int64]*itemSeries, len(items))
	for i := range items {
		staticItems[i] = &items[i]
		itemByID[items[i].Meta.ID] = &items[i]
	}

	type plan struct {
		ev evaluate.Evaluation
		it *itemSeries
	}
	type chosenPlan struct {
		quote evaluate.Quote
		it    *itemSeries
	}
	// buys is the replay's trailing per-item GE-limit ledger. It records
	// actual simulated fills, rather than orders, and is intentionally kept
	// separate from the fresh cash/slot model.
	buys := make(map[int64][]estimators.BuyFill)

	var cyclePnls []float64
	var predPB, predPS []float64
	var realB, realS []bool
	var buyFracs, sellFracs []float64
	var maxWindowTS int64
	var totalSlotH float64
	var traceLines []TraceLine
	itemResults := make(map[int64]*ItemResult)

	for _, t0 := range cycleStarts {
		var plans []plan
		cycleItems := candidateItemsForCycle(staticItems, itemByID, schedule, scheduleKey, t0)
		for _, it := range cycleItems {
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
		var chosen []chosenPlan
		// Replay intentionally has no persistent cash or open-slot model, but
		// its per-tick resource behavior must be identical to the live API:
		// fresh configured gold/slots, and actual prior four-hour fills as the
		// buy-limit ledger. AllocateLive performs the cap->rank walk and
		// re-caps each later candidate after earlier picks spend resources.
		recentBuys := make(map[int64]int64, len(plans))
		for _, p := range plans {
			for _, f := range buys[p.it.Meta.ID] {
				if f.Timestamp > t0-int64(evaluate.BuyLimitWindowHours*3600) && f.Timestamp <= t0 {
					recentBuys[p.it.Meta.ID] += int64(f.Quantity)
				}
			}
		}
		if rankByScore {
			evals := make([]evaluate.Evaluation, len(plans))
			byID := make(map[int64]*itemSeries, len(plans))
			for i, p := range plans {
				evals[i] = p.ev
				byID[p.ev.Item.ID] = p.it
			}
			picks := evaluate.AllocateLive(evals, cfg, cfg.AvailableGold, cfg.NSlots, recentBuys)
			for _, p := range picks {
				if it := byID[p.Eval.Item.ID]; it != nil {
					chosen = append(chosen, chosenPlan{quote: p.Quote, it: it})
				}
			}
		} else {
			// Kept for package-level parity fixtures that explicitly exercise
			// the legacy input-order walk. CLI replay always passes true.
			budget := cfg.AvailableGold
			for _, p := range plans {
				if len(chosen) >= cfg.NSlots || p.ev.Best == nil {
					break
				}
				q := evaluate.CapQuoteToBudget(p.ev, *p.ev.Best, budget, cfg, nil)
				if q == nil {
					continue
				}
				chosen = append(chosen, chosenPlan{quote: *q, it: p.it})
				budget -= int64(q.Buy) * int64(q.Qty)
			}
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

			slotH := outcome.RealizedSlotHours(float64(t0), qty, cfg.HorizonHours, cfg.SellWindowHours)
			totalSlotH += slotH

			if trace {
				traceLines = append(traceLines, TraceLine{
					CycleTS: t0, ItemID: c.it.Meta.ID, ItemName: c.it.Meta.Name,
					Buy: c.quote.Buy, Sell: c.quote.Sell,
					Bought: outcome.Bought, Sold: outcome.Sold, PnL: rPnl,
					NetUnit: c.quote.NetUnit, FullFlow: c.quote.FullFlow, Score: c.quote.Score(),
				})
			}

			pnl += rPnl
			ir := itemResults[c.it.Meta.ID]
			if ir == nil {
				ir = &ItemResult{ItemID: c.it.Meta.ID, ItemName: c.it.Meta.Name}
				itemResults[c.it.Meta.ID] = ir
			}
			ir.Selections++
			ir.Ordered += c.quote.Qty
			ir.Bought += outcome.Bought
			ir.Sold += outcome.Sold
			ir.PnL += rPnl
			if len(outcome.BuyFills) > 0 {
				buys[c.it.Meta.ID] = append(buys[c.it.Meta.ID], outcome.BuyFills...)
			}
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

	itemsResult := make([]ItemResult, 0, len(itemResults))
	for _, v := range itemResults {
		itemsResult = append(itemsResult, *v)
	}
	sort.Slice(itemsResult, func(i, j int) bool {
		if itemsResult[i].PnL == itemsResult[j].PnL {
			return itemsResult[i].ItemID < itemsResult[j].ItemID
		}
		return itemsResult[i].PnL > itemsResult[j].PnL
	})
	// UniverseSize is the static item count in compatibility mode and the
	// admission-union count in dynamic mode, never len(itemsResult): that map
	// is populated inside selection and therefore holds only candidates some
	// cycle CHOSE. Two arms choosing different items is the measurement; the
	// universe and (for dynamic mode) schedule identity are what must match.
	res := &Result{
		StartTS: cycleStarts[0], EndTS: cycleStarts[len(cycleStarts)-1],
		StepHours:      cfg.HorizonHours,
		LastDecisionTS: lastStart,
		UniverseSize:   universeSize,
		Admission:      admission,
		AdmissionAudit: audit,
		Cycles:         len(cyclePnls),
		GPPerCycle:     mean,
		GPPerHour:      mean / cfg.HorizonHours,
		ProfitableFrac: float64(profitable) / n,
		Total:          sum,
		MaxDrawdown:    maxDD,
		SlotHours:      totalSlotH,
		MaxWindowTS:    maxWindowTS,
		Note:           note,
		Trace:          traceLines,
		Items:          itemsResult,
	}
	if res.SlotHours > 0 {
		res.GPPerSlotH = res.Total / res.SlotHours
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

func candidateItemsForCycle(staticItems []*itemSeries, itemByID map[int64]*itemSeries, schedule map[int64][]int64, scheduleKey func(int64) int64, cycleTS int64) []*itemSeries {
	if schedule == nil {
		return staticItems
	}
	ids := schedule[scheduleKey(cycleTS)]
	items := make([]*itemSeries, 0, len(ids))
	for _, id := range ids {
		if item := itemByID[id]; item != nil {
			items = append(items, item)
		}
	}
	return items
}
