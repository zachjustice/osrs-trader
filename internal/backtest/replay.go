package backtest

import (
	"fmt"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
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
	pnl := float64(sold) * netUnitPnL(itemID, buyPrice, sellPrice)
	leftover := bought - sold
	if leftover > 0 && outcome.ExitBid != nil {
		pnl += float64(leftover) * exitUnitPnL(itemID, buyPrice, *outcome.ExitBid)
	}
	return pnl
}

// netUnitPnL is the after-tax gold one unit makes when it sells at the
// quoted ask, and exitUnitPnL the same for a unit dumped at a terminal bid.
// The event-driven replay pays netUnitPnL per FILL rather than per trade, so
// it is named here and applyPnL is expressed over it -- one arithmetic
// definition, pinned by testdata/apply_pnl_parity.json. The replay no
// longer dumps leftovers (they become Holdings, holdings.go), so
// exitUnitPnL is applyPnL's alone.
func netUnitPnL(itemID int64, buyPrice, sellPrice int) float64 {
	tax := taxes.GeTaxDefault(sellPrice, int(itemID))
	return float64(sellPrice - tax - buyPrice)
}

func exitUnitPnL(itemID int64, buyPrice int, exitBid float64) float64 {
	exitTax := taxes.GeTaxDefault(int(exitBid), int(itemID))
	return exitBid - float64(exitTax) - float64(buyPrice)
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
// exp is the research variant every cycle evaluates under; the zero value
// is the shipped control.
func replay(items []itemSeries, cfg *config.Config, endTS *int64, trace bool, note string, exp evaluate.Experiment, rankByScore bool) (*Result, error) {
	return replayWithStart(items, cfg, nil, endTS, nil, trace, note, exp, rankByScore)
}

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
//     silently scored over different periods.
//     When it is supplied and the data cannot cover it, this returns an
//     *InsufficientDataError rather than quietly scoring the shorter period
//     the data does support: a sweep with a mis-set span must produce a
//     refusal from its long arms, not a plausible answer.
func replayWithStart(items []itemSeries, cfg *config.Config, startTS, endTS, lastDecisionTS *int64, trace bool, note string, exp evaluate.Experiment, rankByScore bool) (*Result, error) {
	grid, err := gridForItems(items, cfg, startTS, endTS, lastDecisionTS)
	if err != nil {
		return nil, err
	}
	return replayOnGrid(items, cfg, grid, trace, note, exp, rankByScore, nil, nil, len(items), nil)
}

// gridForItems derives the compatibility replay's decision grid from the
// union of the universe's observed 5m timestamps, honouring endTS's
// data-pinning contract (buckets after it are discarded BEFORE the grid's
// right edge is derived).
func gridForItems(items []itemSeries, cfg *config.Config, startTS, endTS, lastDecisionTS *int64) (decisionGrid, error) {
	tsSet := map[int64]struct{}{}
	for _, it := range items {
		for _, b := range it.Buckets5m {
			tsSet[b.Timestamp] = struct{}{}
		}
	}
	if len(tsSet) == 0 {
		return decisionGrid{}, &InsufficientDataError{"Not enough history to backtest."}
	}
	allTS := make([]int64, 0, len(tsSet))
	for t := range tsSet {
		if endTS == nil || t <= *endTS {
			allTS = append(allTS, t)
		}
	}
	if len(allTS) == 0 {
		return decisionGrid{}, &InsufficientDataError{"Not enough history to backtest."}
	}
	sort.Slice(allTS, func(i, j int) bool { return allTS[i] < allTS[j] })
	return buildDecisionGrid(allTS[0], allTS[len(allTS)-1], cfg, startTS, lastDecisionTS, nil, false)
}

// replayWithStartPortfolio is replayWithStart plus the portfolio it finished
// with, for the package tests that reconcile the reported Total against the
// gold actually left in the account (see replay_events_test.go). Nothing on
// the CLI path needs it -- the operator report surfaces the boundary state
// instead.
func replayWithStartPortfolio(items []itemSeries, cfg *config.Config, startTS, endTS, lastDecisionTS *int64, trace bool, note string, exp evaluate.Experiment, rankByScore bool) (*Result, *Portfolio, error) {
	grid, err := gridForItems(items, cfg, startTS, endTS, lastDecisionTS)
	if err != nil {
		return nil, nil, err
	}
	return replayOnGridPortfolio(items, cfg, grid, trace, note, exp, rankByScore, nil, nil, len(items), nil)
}

// decisionGrid is the complete set of cycle starts plus the requested or
// derived right-edge cap. It is computed independently of an item universe
// for historical-prefilter mode, which breaks the former cycle where loaded
// item series defined the grid but the grid was needed to define admission.
//
// clock is nil on the legacy grid, whose accounting boundary is derived as
// LastStart + horizon + sell window. A controlled grid carries the caller's
// schedule and cutoff instead, and the cutoff is the boundary verbatim.
type decisionGrid struct {
	CycleStarts []int64
	LastStart   int64
	clock       *Clock
	// stepHours is a start/step/count schedule's declared step, reported as
	// Result.StepHours; zero for an explicit list, which declares none.
	stepHours float64
	// revisits are a manual policy's revisit timestamps, ascending; nil is
	// the zero-delay policy. revisit is the reported policy, nil on the
	// legacy grid, which is always zero-delay.
	revisits []int64
	revisit  *RevisitPolicy
	// liquidation is a controlled clock's declared liquidation, nil when
	// there is none (always on the legacy grid).
	liquidation *LiquidationSchedule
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

// gridBoundaryTS is the accounting boundary a grid's outcomes are counted
// through; newReplayState owns why it is what it is.
func gridBoundaryTS(grid decisionGrid, cfg *config.Config) int64 {
	if grid.clock != nil {
		return grid.clock.CutoffTS
	}
	return grid.LastStart + int64(cfg.HorizonHours*3600) + int64(cfg.SellWindowHours*3600)
}

// dbEvidence is what a DB replay hands replayOnGrid beyond its items. A nil
// *dbEvidence is the compatibility replay (the API source and this
// package's parity fixtures), which keeps the compatibility guards that skip a
// candidate with no rows after its decision and labels no outcome evidence.
// A non-nil one makes the population causal: every candidate the universe
// admitted is evaluated on its history alone, and every selected Offer
// stays in the report with the collection evidence behind its outcome.
type dbEvidence struct {
	evaluations *scenarioEvaluations
	admission   *AdmissionSummary
	audit       []AdmissionAuditRow
	// collected is the collection record from the first decision through
	// the boundary (store.CoveredWindows).
	collected map[int64]struct{}
	// admissionAt, non-nil only for a decision export, returns a fresh copy
	// of the universe's admission rows for the decision at cycleTS. The
	// admitted rows must be exactly the items the cycle evaluates.
	admissionAt func(cycleTS int64) []DecisionItem
	// epochOf is the admission epoch a decision reads; nil for a static
	// panel, whose admission does not vary.
	epochOf func(cycleTS int64) int64
	// conservation exports a ConservationPoint per decision and at the
	// boundary; mark, when set, replaces the default boundary valuation.
	conservation bool
	mark         HoldingMark
	// fillRate, when non-zero, replaces estimators.ReplayFillRate as the
	// share of each bucket's flow the replay's Offers may fill from.
	fillRate float64
	// personal, when set, is the initial Personal context the replay starts
	// from instead of the configured gold and Slots.
	personal *PersonalContext
}

// replayOnGrid runs the evaluator, allocation, fill simulation, buy-limit
// ledger and P&L walk on an already-defined grid, against ONE portfolio
// that persists across every cycle (replay_events.go). When schedule is nil
// it iterates the static items slice exactly as compatibility replay did.
// Otherwise it resolves that cycle's ordered admission IDs through itemByID,
// looking the cycle up in schedule via scheduleKey -- floorToHour for both
// DB universe modes, since both key their schedule on the hourly epoch;
// ignored when schedule is nil.
func replayOnGrid(items []itemSeries, cfg *config.Config, grid decisionGrid, trace bool, note string, exp evaluate.Experiment, rankByScore bool, schedule map[int64][]int64, scheduleKey func(int64) int64, universeSize int, db *dbEvidence) (*Result, error) {
	res, _, err := replayOnGridPortfolio(items, cfg, grid, trace, note, exp, rankByScore, schedule, scheduleKey, universeSize, db)
	return res, err
}

// evaluateAt is the Evaluation a decision at t0 makes of it from the
// history before t0 alone; ok is false when there is none.
func evaluateAt(it *itemSeries, t0 int64, cfg *config.Config, exp evaluate.Experiment) (ev evaluate.Evaluation, ok bool) {
	hist := sliceLoIncHiExc(it.Buckets5m, t0-int64(evaluate.LookbackHours*3600), t0)
	if len(hist) < 1 {
		return evaluate.Evaluation{}, false
	}
	hist1h := sliceCompletedHours(it.Buckets1h, t0)
	s5m := series.FromDB(hist, hist[0].Timestamp, hist[len(hist)-1].Timestamp, bucketSeconds5m)
	var s1h series.MarketSeries
	if len(hist1h) > 0 {
		s1h = series.FromDB(hist1h, hist1h[0].Timestamp, hist1h[len(hist1h)-1].Timestamp, bucketSeconds1h)
	} else {
		s1h = s5m.To1h()
	}
	return evaluate.EvaluateExperiment(exp, it.Meta, s5m, s1h, nil, cfg, float64(t0)), true
}

// replayOnGridPortfolio is replayOnGrid plus the portfolio it finished
// with. Package tests assert on resource state -- reserved gold, free
// slots, open offers -- which is deliberately absent from the operator
// report unless something is actually outstanding at the boundary.
func replayOnGridPortfolio(items []itemSeries, cfg *config.Config, grid decisionGrid, trace bool, note string, exp evaluate.Experiment, rankByScore bool, schedule map[int64][]int64, scheduleKey func(int64) int64, universeSize int, db *dbEvidence) (*Result, *Portfolio, error) {
	horizonS := int64(cfg.HorizonHours * 3600)
	var cache *scenarioEvaluations
	if db != nil {
		cache = db.evaluations
	}
	lookbackS := int64(evaluate.LookbackHours * 3600)
	cycleStarts := grid.CycleStarts
	lastStart := grid.LastStart
	if len(cycleStarts) == 0 {
		return nil, nil, &InsufficientDataError{"No cycles produced any trades."}
	}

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
		// full is the item's proposal, before the Personal context sized it,
		// and alt the rank of the alternative placed (feasible-alternatives).
		full, alt int
	}

	personal := configuredContext(cfg)
	if db != nil && db.personal != nil {
		if err := db.personal.checkBefore(cycleStarts[0]); err != nil {
			return nil, nil, err
		}
		personal = db.personal.normalized()
		cfg = withPersonal(cfg, personal)
	}
	r := newReplayState(cfg, grid)
	r.seedPersonal(personal)
	var admission *AdmissionSummary
	var audit []AdmissionAuditRow
	exporting, conserving := false, false
	if db != nil {
		r.causal = true
		r.collected = db.collected
		if r.collected == nil {
			r.collected = map[int64]struct{}{}
		}
		admission, audit = db.admission, db.audit
		exporting = db.admissionAt != nil
		conserving = db.conservation
		if db.mark != "" {
			r.mark = db.mark
		}
		if db.fillRate != 0 {
			r.fillRate = db.fillRate
		}
	}
	var decisions []DecisionRecord
	var conservation []ConservationPoint

	for _, t0 := range cycleStarts {
		// Every event at or before this tick is applied FIRST, so the
		// allocation below sees the cash and slots the portfolio really
		// has -- including the slot an earlier cycle's trade gave back when
		// its sell offer closed, and the proceeds that sale credited.
		if err := r.drainThrough(t0); err != nil {
			return nil, nil, err
		}

		// rows indexes this decision's export by item; nil when not exporting.
		var rec *DecisionRecord
		var rows map[int64]*DecisionItem
		if exporting {
			decisions = append(decisions, DecisionRecord{TS: t0, Items: db.admissionAt(t0)})
			rec = &decisions[len(decisions)-1]
			if db.epochOf != nil {
				rec.Epoch = db.epochOf(t0)
			}
			rows = make(map[int64]*DecisionItem, len(rec.Items))
			for i := range rec.Items {
				if rec.Items[i].Admission == AdmissionAdmitted {
					rows[rec.Items[i].ItemID] = &rec.Items[i]
				}
			}
		}
		evaluated := func(id int64, verdict, reason string) {
			if row := rows[id]; row != nil {
				row.Evaluation, row.EvaluationReason = verdict, reason
			}
		}

		var plans []plan
		cycleItems := candidateItemsForCycle(staticItems, itemByID, schedule, scheduleKey, t0)
		for _, it := range cycleItems {
			if len(sliceLoIncHiExc(it.Buckets5m, t0-lookbackS, t0)) < 1 {
				evaluated(it.Meta.ID, "rejected", ReasonNoHistory)
				continue
			}
			// The compatibility replay also skips a candidate with no row in
			// its buy window, which lets rows AFTER t0 decide what t0
			// selects. A DB replay promises a decision reads only what
			// precedes it, so there such a candidate is scored and its Offer's
			// outcome is labelled from the window's collection evidence.
			if !r.causal && len(sliceLoIncHiExc(it.Buckets5m, t0, t0+horizonS)) == 0 {
				continue
			}
			ev := cache.evaluate(it, t0, cfg, exp)
			if failed := ev.Rejected(); failed != nil {
				evaluated(it.Meta.ID, "rejected", *failed)
				continue
			}
			if ev.Best == nil {
				evaluated(it.Meta.ID, "rejected", ReasonNoQuote)
				continue
			}
			evaluated(it.Meta.ID, "quoted", "")
			if row := rows[it.Meta.ID]; row != nil {
				row.Allocation = "not-allocated"
			}
			plans = append(plans, plan{ev: ev, it: it})
		}

		if rankByScore {
			sort.SliceStable(plans, func(i, j int) bool {
				return plans[i].ev.Best.Score() > plans[j].ev.Best.Score()
			})
		}

		// Per-cycle selection is a real joint deployment against the
		// portfolio's ACTUAL Personal context -- free cash, free slots,
		// Active Offers, Holdings and its own rolling four-hour fill ledger
		// -- through the policy production's personal Recommendation
		// applies (personal.go). Ranking and pricing stay entirely on
		// market data: nothing below feeds an outcome back into the
		// evaluation that produced it.
		candidates := make([]int64, len(plans))
		for i, p := range plans {
			candidates[i] = p.it.Meta.ID
		}
		personalCtx := r.personalAt(t0, candidates)
		for _, p := range plans {
			if reason := personalCtx.Ineligible(p.it.Meta.ID); reason != "" {
				if row := rows[p.it.Meta.ID]; row != nil {
					row.Allocation, row.AllocationReason = AllocationIneligible, reason
				}
			}
		}
		var chosen []chosenPlan
		// capacity is the allocation's Capacity account: nil on the control,
		// which keeps none, and then no row reports reasons or a plan.
		var capacity map[int64][]string
		if rankByScore {
			evals := make([]evaluate.Evaluation, len(plans))
			byID := make(map[int64]*itemSeries, len(plans))
			for i, p := range plans {
				evals[i] = p.ev
				byID[p.ev.Item.ID] = p.it
			}
			alloc := evaluate.AllocatePersonalExperiment(exp, evals, evaluate.ConfigProfile(cfg), personalCtx)
			for _, p := range alloc.Picks {
				if it := byID[p.Eval.Item.ID]; it != nil {
					chosen = append(chosen, chosenPlan{quote: p.Quote, it: it, full: p.Eval.Best.Qty,
						alt: alloc.Alternative[p.Eval.Item.ID]})
				}
			}
			capacity = alloc.Capacity
			for id, reasons := range capacity {
				if row := rows[id]; row != nil {
					row.CapacityReasons = reasons
				}
			}
		} else {
			// Kept for package-level parity fixtures that explicitly exercise
			// the legacy input-order walk. CLI replay always passes true.
			budget := personalCtx.Gold
			slots := personalCtx.Slots
			for _, p := range plans {
				if len(chosen) >= slots || p.ev.Best == nil {
					break
				}
				if personalCtx.Ineligible(p.it.Meta.ID) != "" {
					continue
				}
				q := evaluate.CapQuoteToBudget(p.ev, *p.ev.Best, budget, evaluate.ConfigProfile(cfg), nil)
				if q == nil {
					continue
				}
				chosen = append(chosen, chosenPlan{quote: *q, it: p.it})
				budget -= int64(q.Buy) * int64(q.Qty)
			}
		}

		for i, c := range chosen {
			opened := len(r.trades)
			if err := r.openTrade(t0, c.it, c.quote); err != nil {
				return nil, nil, err
			}
			if row := rows[c.it.Meta.ID]; row != nil && len(r.trades) > opened {
				row.Allocation = "allocated"
				row.trade = r.trades[opened]
				if capacity != nil {
					row.Plan = &DecisionPlan{Pick: i + 1, Alternative: c.alt, FullQty: c.full, Qty: c.quote.Qty,
						EProfit: c.quote.EProfit(), SlotHours: c.quote.SlotHours(), Score: c.quote.Score()}
				}
			}
		}
		if rec != nil {
			for _, row := range rec.Items {
				if row.Admission == AdmissionAdmitted {
					rec.Admitted++
				}
				if row.Allocation == "allocated" {
					rec.Allocated++
				}
			}
		}
		if conserving {
			conservation = append(conservation, r.conservation(t0, pointDecision))
		}
	}

	// Everything the grid set in motion, resolved up to (and no further
	// than) the replay boundary.
	if err := r.drainThrough(r.boundaryTS); err != nil {
		return nil, nil, err
	}
	if conserving {
		conservation = append(conservation, r.conservation(r.boundaryTS, pointBoundary))
	}
	outcomes := r.finishEvidence()
	boundary := r.closeBoundary()
	economics := r.economics(boundary)
	if err := r.checkBuyLimits(items, rankByScore); err != nil {
		return nil, nil, err
	}
	for i := range decisions {
		for j := range decisions[i].Items {
			row := &decisions[i].Items[j]
			if tr := row.trade; tr != nil {
				// An exported result must not retain the trade and its market history.
				row.trade = nil
				row.Outcome = &DecisionOutcome{
					Buy: tr.quote.Buy, Sell: tr.quote.Sell, Qty: tr.qty,
					Bought: tr.bought, Sold: tr.sold, PnL: tr.pnl,
					Status: tr.status, Evidence: tr.evidence,
					BuyWindow: tr.buyWindow, SellWindow: tr.sellWindow,
				}
			}
		}
	}

	cyclePnls := r.cyclePnl
	n := float64(len(cyclePnls))
	sum := 0.0
	for _, p := range cyclePnls {
		sum += p
	}
	mean := sum / n

	profitable := 0
	for _, p := range cyclePnls {
		if p > 0 {
			profitable++
		}
	}
	maxDD := maxDrawdown(cyclePnls)

	// Per-item and per-trace reporting walks the trades in SELECTION order,
	// which is cycle order, so a trace line still reads as the cycle's
	// recommendation even though its outcome was resolved on the clock.
	var touch touchCalibration
	var buyFracs, sellFracs []float64
	var traceLines []TraceLine
	itemResults := make(map[int64]*ItemResult)
	for _, tr := range r.trades {
		ir := itemResults[tr.item.Meta.ID]
		if ir == nil {
			ir = &ItemResult{ItemID: tr.item.Meta.ID, ItemName: tr.item.Meta.Name}
			itemResults[tr.item.Meta.ID] = ir
		}
		ir.Selections++
		ir.Ordered += tr.qty
		ir.Bought += tr.bought
		ir.Sold += tr.sold
		ir.Liquidated += tr.liqSold
		ir.PnL += tr.pnl

		if trace {
			traceLines = append(traceLines, tr.traceLine())
		}

		touch.observe(tr.quote.PBuy.P, tr.quote.RT.Est.P, tr.buyTouched, tr.sellTouched)
		if tr.qty != 0 {
			buyFracs = append(buyFracs, float64(tr.bought)/float64(tr.qty))
		}
		if tr.bought != 0 {
			sellFracs = append(sellFracs, float64(tr.sold)/float64(tr.bought))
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
	clock := legacyClock()
	stepHours := cfg.HorizonHours
	if grid.clock != nil {
		clock = *grid.clock
		stepHours = grid.stepHours
	}
	revisit := zeroDelayPolicy()
	if grid.revisit != nil {
		revisit = *grid.revisit
	}
	res := &Result{
		StartTS: cycleStarts[0], EndTS: cycleStarts[len(cycleStarts)-1],
		StepHours:      stepHours,
		LastDecisionTS: lastStart,
		Clock:          clock,
		Revisit:        revisit,
		UniverseSize:   universeSize,
		Admission:      admission,
		AdmissionAudit: audit,
		Cycles:         len(cyclePnls),
		GPPerCycle:     mean,
		GPPerHour:      mean / cfg.HorizonHours,
		ProfitableFrac: float64(profitable) / n,
		Total:          sum,
		MaxDrawdown:    maxDD,
		Economics:      economics,
		Boundary:       boundary,
		Liquidations:   r.liquidationRecords(),
		Conservation:   conservation,
		MaxWindowTS:    r.maxWindowTS,
		Outcomes:       outcomes,
		Decisions:      decisions,
		Note:           note,
		Experiment:     exp.Identity(),
		Personal:       personal,
		Trace:          traceLines,
		Items:          itemsResult,
	}
	if l := r.liquidation; l != nil {
		res.Liquidation = &LiquidationPolicy{AtTS: l.AtTS, WindowSeconds: l.WindowSeconds, Price: LiquidationPrice}
	}
	touch.report(res)
	if res.HasBuyTouch {
		if len(buyFracs) > 0 {
			res.HasBuyFrac = true
			res.MeanBuyFrac = meanF(buyFracs)
		}
	}
	if res.HasSellTouch {
		if len(sellFracs) > 0 {
			res.HasSellFrac = true
			res.MeanSellFrac = meanF(sellFracs)
		}
	}
	return res, r.pf, nil
}

// traceLine reports one trade once the replay has finished with it.
func (tr *replayTrade) traceLine() TraceLine {
	tl := TraceLine{
		CycleTS: tr.cycleTS, ItemID: tr.item.Meta.ID, ItemName: tr.item.Meta.Name,
		Buy: tr.quote.Buy, Sell: tr.quote.Sell,
		Bought: tr.bought, Sold: tr.sold, PnL: tr.pnl,
		NetUnit: tr.quote.NetUnit, FullFlow: tr.quote.FullFlow, Score: tr.quote.Score(),
		SellPlacedTS: tr.sellPlacedTS, TerminalTS: tr.terminalTS,
		BuyDepartedTS: tr.buyDepartTS, SellDepartedTS: tr.sellDepartTS,
		Liquidated: tr.liqSold, Held: tr.held, Unresolved: tr.unresolved, Status: tr.status,
		Evidence: tr.evidence,
	}
	if tr.buyClosed {
		if tr.buyCompleted {
			tl.BuyCompletedTS = tr.buyCloseTS
		} else {
			tl.BuyCancelledTS = tr.buyCloseTS
		}
	}
	if tr.sellClosed {
		if tr.sellCompleted {
			tl.SellCompletedTS = tr.sellCloseTS
		} else {
			tl.SellCancelledTS = tr.sellCloseTS
		}
	}
	return tl
}

// touchCalibration pairs each selected order's quoted touch probabilities
// with what replay realized. Buy calibration covers every selection; sell
// calibration covers only selections whose buy touched, because the quoted
// sell probability is conditional on a buy touch. observe is the only
// writer, so a sell pair is appended whole or not at all and the predicted
// and realized means always share a denominator.
type touchCalibration struct {
	predBuy  []float64
	realBuy  []bool
	predSell []float64
	realSell []bool
}

func (c *touchCalibration) observe(predBuy, predSell float64, buyTouched, sellTouched bool) {
	c.predBuy = append(c.predBuy, predBuy)
	c.realBuy = append(c.realBuy, buyTouched)
	if buyTouched {
		c.predSell = append(c.predSell, predSell)
		c.realSell = append(c.realSell, sellTouched)
	}
}

// report writes the touch-calibration fields. It leaves the fill fractions
// alone: their denominators are ordered and bought units, not touches.
func (c *touchCalibration) report(res *Result) {
	res.sellTouchN = len(c.predSell)
	if len(c.predBuy) > 0 {
		res.HasBuyTouch = true
		res.PredBuyTouch = meanF(c.predBuy)
		res.RealBuyTouch = meanBool(c.realBuy)
	}
	if len(c.predSell) > 0 {
		res.HasSellTouch = true
		res.PredSellTouch = meanF(c.predSell)
		res.RealSellTouch = meanBool(c.realSell)
	}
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

// maxDrawdown is the largest decline from a peak to a later trough in
// cumulative realized P&L, with starting equity (zero) as the first peak, so
// a first-cycle loss counts. Any constant starting capital shifts every peak
// and trough alike, so zero gives the same answer. The sequence is realized
// cash flow bucketed by when it happened, not by which cycle selected the
// trade, so a loss shows up in the cycle it was actually taken in.
func maxDrawdown(cyclePnls []float64) float64 {
	var cum, peak, maxDD float64
	for _, p := range cyclePnls {
		cum += p
		peak = max(peak, cum)
		maxDD = max(maxDD, peak-cum)
	}
	return maxDD
}
