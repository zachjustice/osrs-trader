// Package backtest is the calibration check: it replays evaluate.Evaluate
// and estimators.SimulateFlip over historical data and reports how well
// the predicted fill probabilities matched what actually happened.
//
// # One fill walker, shared with grade and the live pipeline
//
// Each replay cycle picks candidates through Evaluate — the exact same
// scoring/filtering pipeline `flip run` uses — and then scores every chosen
// candidate with exactly one estimators.SimulateFlip call. The quantity
// fill lives inside SimulateFlip, not in a backtest-local bucket walker:
// there is exactly one fill walker in this codebase (see the estimators
// package doc comment), and grade and backtest both call it rather than
// re-deriving fill logic of their own. Turning SimulateFlip's returned
// trajectory into gp is this package's only arithmetic: taxed proceeds on
// the units actually sold, plus any unsold leftover marked to
// Outcome.ExitBid — both through internal/taxes, never a bespoke tax calc.
//
// # Two data sources, one replay loop
//
//   - Source API: the OSRS Wiki's ~2 weeks of 1h buckets, plus its shallow
//     (~30h) 5m history, fetched on demand. The item universe comes from
//     Prefilter — the same coarse cut `flip run` applies — read against
//     whatever local market.db happens to exist, which for a fresh install
//     is thin or empty, so this path usually falls back to the
//     single-snapshot gate rather than the persistence gate.
//   - Source DB: the 5m buckets internal/store has actually collected,
//     replayed offline. market.db has no native 1h table, so the 1h series
//     Evaluate wants is synthesized by rolling the collected 5m data up
//     into hourly VWAP buckets (aggregate1h) — re-fetching "1h as of that
//     historical cycle" from the live API is not possible; the API only
//     ever serves the current window.
//
// Both sources funnel into the same replay loop: a cycle starts every
// horizon_hours (the buy/revisit cadence), needs a full LookbackHours of
// history behind it and a full buy window plus sell window ahead of it, and
// the grid walks forward until the data runs out. Selection inside one
// cycle is a realistic joint deployment against a shared gold budget:
// iterate candidates in the item order the source produced them, skip any
// whose full cost exceeds the REMAINING budget, cap at n_slots. This is
// deliberately NOT evaluate.Allocate, which prices every row against the
// FULL gold independently with no cross-item deduction — the right model
// for `flip run`'s browse leaderboard, and the wrong one for a joint P&L
// replay. Because the selection loop's outcome depends on iteration order,
// that order is a load-bearing part of each source's contract, not an
// implementation detail — see runAPI and runDB for what each source's
// order actually is and why.
//
// No lookahead within a cycle: Evaluate fits levels only on data before the
// cycle start (now=t0), and SimulateFlip only walks buckets strictly after
// t0 (its own windowing). Deliberately simpler than the live pipeline in
// one respect: no staleness/divergence checks, since those need a live
// /latest snapshot that has no historical equivalent to replay against.
package backtest

import (
	"context"

	"github.com/zachjustice/osrs-trader/internal/config"
)

// Source selects which historical data source feeds a replay.
type Source string

const (
	// SourceAPI replays the wiki's own 1h/5m history, fetched live.
	SourceAPI Source = "api"
	// SourceDB replays the 5m buckets internal/store has collected.
	SourceDB Source = "db"
)

// TraceLine is one chosen candidate at one cycle: the data behind
// `backtest --trace`'s per-candidate output row. Purely informational — it
// never feeds back into a Result's aggregate fields.
type TraceLine struct {
	CycleTS  int64
	ItemID   int64
	ItemName string
	Buy      int
	Sell     int
	Bought   int
	Sold     int
	PnL      float64
	NetUnit  float64
	FullFlow float64
	Score    float64
}

// ItemResult is the deterministic per-item reconciliation behind the
// aggregate replay totals.
type ItemResult struct {
	ItemID     int64   `json:"item_id"`
	ItemName   string  `json:"item_name"`
	Selections int     `json:"selections"`
	Ordered    int     `json:"ordered"`
	Bought     int     `json:"bought"`
	Sold       int     `json:"sold"`
	PnL        float64 `json:"pnl"`
}

// Result is one replay's aggregate calibration report.
type Result struct {
	StartTS int64 `json:"start_ts"`
	EndTS   int64 `json:"end_ts"`
	// Cycles is the number of cycles the replay grid produced (whether or
	// not a cycle chose any candidate).
	Cycles int
	// GPPerCycle/GPPerHour are the mean gp across all cycles (including
	// cycles that chose nothing, which contribute a 0 pnl), and that mean
	// scaled to a per-hour rate by the horizon.
	GPPerCycle float64
	GPPerHour  float64
	// ProfitableFrac is the fraction of cycles with pnl > 0, in [0,1].
	ProfitableFrac float64
	Total          float64
	MaxDrawdown    float64

	// HasBuyTouch is false when no cycle ever chose a candidate — the
	// calibration fields below are meaningless in that case.
	HasBuyTouch  bool
	PredBuyTouch float64
	RealBuyTouch float64
	HasBuyFrac   bool
	MeanBuyFrac  float64

	// HasSellTouch is false when no chosen candidate ever touched its buy
	// side (sell-side calibration is conditional on a buy fill).
	HasSellTouch  bool
	PredSellTouch float64
	RealSellTouch float64
	HasSellFrac   bool
	MeanSellFrac  float64

	// MaxWindowTS is the latest 5-minute bucket timestamp any chosen
	// candidate's event window actually reached.
	MaxWindowTS int64
	// Note is a fixed, source-specific caveat string (see apiNote/dbNote):
	// this is a calibration check, not a P&L forecast.
	Note string
	// Trace is nil unless the caller asked for a per-candidate trace.
	Trace []TraceLine
	Items []ItemResult
}

// InsufficientDataError reports a well-formed backtest request that simply
// does not have enough historical data to run even one replay cycle — an
// expected "not enough data yet" outcome, not a program error. A caller
// should print Error() and exit cleanly (exit code 0), not treat this as a
// failure.
type InsufficientDataError struct{ msg string }

func (e *InsufficientDataError) Error() string { return e.msg }

// Run replays cfg's strategy over topN candidate items from source, and
// reports the calibration Result. endTS, if non-nil, pins the replay to
// data at or before that unix timestamp (e.g. to reproduce a run against a
// fixed DB snapshot). trace additionally collects a TraceLine per chosen
// candidate.
//
// Any Source value other than SourceDB replays via the API -- source=="db"
// is the only branch, and every other value (including an
// already-validated "api") defaults to the API path. Validating that a
// caller-supplied --source flag is actually "api" or "db" is the CLI
// edge's job, not this package's.
func Run(ctx context.Context, cfg *config.Config, source Source, topN int, endTS *int64, trace bool) (*Result, error) {
	if source == SourceDB {
		return runDB(ctx, cfg, topN, endTS, trace, false, false, nil, true)
	}
	return runAPI(ctx, cfg, topN, nil, endTS, trace)
}

// RunPeriod is the period-aware API replay entry point. History before
// startTS remains available to evaluation as lookback, while reported cycles
// begin at or after startTS.
func RunPeriod(ctx context.Context, cfg *config.Config, topN int, startTS, endTS *int64, trace bool) (*Result, error) {
	return runAPI(ctx, cfg, topN, startTS, endTS, trace)
}

// RunRelativeTouch is Run's controlled experiment variant. It changes only
// the buy-touch estimator: each historical start is re-centred on its own
// bid before scoring the quoted relative move. The live strategy still uses
// Run until replay evidence justifies a semantic change.
func RunRelativeTouch(ctx context.Context, cfg *config.Config, source Source, topN int, endTS *int64, trace bool) (*Result, error) {
	if source == SourceDB {
		return runDB(ctx, cfg, topN, endTS, trace, true, false, nil, true)
	}
	return nil, &InsufficientDataError{"Relative-touch replay currently requires --source db."}
}

// RunWideGrid is Run's controlled experiment variant for the wide,
// spread-anchored price grid (see evaluate.EvaluateWideGrid). It is a
// separate seam from RunRelativeTouch into the same evaluate package, not
// composable with it -- see cmd/flip/backtest.go's --wide-grid handling.
func RunWideGrid(ctx context.Context, cfg *config.Config, source Source, topN int, endTS *int64, trace bool) (*Result, error) {
	if source == SourceDB {
		return runDB(ctx, cfg, topN, endTS, trace, false, true, nil, true)
	}
	return nil, &InsufficientDataError{"Wide-grid replay currently requires --source db."}
}

// RunDBItems replays a supplied DB item universe instead of selecting the
// most-liquid rows. It exists for controlled, stratified experiments; normal
// backtests should use Run so their universe remains volume-selected.
func RunDBItems(ctx context.Context, cfg *config.Config, itemIDs []int64, endTS *int64, trace, relativeTouch, wideGrid, rankByScore bool) (*Result, error) {
	return runDB(ctx, cfg, len(itemIDs), endTS, trace, relativeTouch, wideGrid, itemIDs, rankByScore)
}

// RunDBRanked runs the controlled experiment with each cycle's candidates
// sorted by the strategy's gp/slot-hr score before slots and gold are spent.
func RunDBRanked(ctx context.Context, cfg *config.Config, topN int, endTS *int64, trace, relativeTouch, wideGrid bool) (*Result, error) {
	return runDB(ctx, cfg, topN, endTS, trace, relativeTouch, wideGrid, nil, true)
}

// RunDBItemsPeriod is the period-aware DB replay entry point used by the CLI.
func RunDBItemsPeriod(ctx context.Context, cfg *config.Config, itemIDs []int64, startTS, endTS *int64, trace, relativeTouch, wideGrid bool) (*Result, error) {
	return runDBWithStart(ctx, cfg, len(itemIDs), startTS, endTS, trace, relativeTouch, wideGrid, itemIDs, true)
}

func RunDBPeriod(ctx context.Context, cfg *config.Config, topN int, startTS, endTS *int64, trace bool) (*Result, error) {
	return runDBWithStart(ctx, cfg, topN, startTS, endTS, trace, false, false, nil, true)
}

func RunRelativeTouchPeriod(ctx context.Context, cfg *config.Config, topN int, startTS, endTS *int64, trace bool) (*Result, error) {
	return runDBWithStart(ctx, cfg, topN, startTS, endTS, trace, true, false, nil, true)
}

func RunWideGridPeriod(ctx context.Context, cfg *config.Config, topN int, startTS, endTS *int64, trace bool) (*Result, error) {
	return runDBWithStart(ctx, cfg, topN, startTS, endTS, trace, false, true, nil, true)
}
