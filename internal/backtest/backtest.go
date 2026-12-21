// Package backtest is the calibration check: it replays evaluate.Evaluate
// and estimators.SimulateFlip over historical data and reports how well
// predicted fills matched what happened.
//
// # One fill walker
//
// Each cycle picks candidates through Evaluate, the same pipeline the web
// server uses, and scores each with one estimators.SimulateFlip call: there
// is exactly one fill walker (see the estimators package doc), shared with
// grade. This package's only arithmetic is taxed proceeds on units sold,
// through internal/taxes.
//
// # Two data sources, one replay loop
//
//   - Source API: the Wiki's ~2 weeks of 1h and ~30h of 5m history. Its
//     universe is today's Prefilter against whatever local market.db exists,
//     so it usually takes the single-snapshot gate. Diagnostic only.
//   - Source DB: collected 5m buckets, replayed offline. UniverseTopVolume
//     ranks by volume over each cycle's trailing LookbackHours, ending at
//     t0-1 so a row stamped at the decision is not prior evidence
//     (--item-ids overrides it). UniversePrefilter runs the full prefilter
//     on a causal hourly schedule. market.db has no 1h table, so 1h series
//     are rolled up from 5m into hourly VWAP (aggregate1h); the API cannot
//     serve a historical 1h window.
//
// A cycle starts every horizon_hours and needs a full LookbackHours behind
// it and a buy plus sell window ahead. Selection within a cycle spends a
// shared budget: candidates in source order, skipping any whose cost exceeds
// what remains, capped at n_slots. This is deliberately NOT
// evaluate.Allocate, which prices each row against the full gold (right for
// browse, wrong for joint P&L). The outcome depends on iteration order, so
// each source's order is part of its contract (see runAPI, runDB).
//
// # Two decision clocks
//
// The legacy clock (ClockLegacyGrid) moves decisions and the accounting
// boundary (last decision + buy + sell window) with the Horizon, so arms
// with different windows are measured differently. A DB replay given a
// Schedule runs the controlled clock (ClockSchedule): the caller states
// every decision and a cutoff (Result.Clock); an unmet requirement is
// refused (controlledGrid), and nothing past the cutoff is loaded. Events
// stamped at a decision instant settle before it.
//
// # Manual revisits and Departure
//
// An Offer ending and its Departure from its slot are separate; the revisit
// policy (Result.Revisit) decides when the operator acts. RevisitManual,
// declared on the controlled clock (Schedule.Revisit) as an offset and
// interval, is an input: aggregate buckets say nothing about when a person
// returns. Each revisit, in order:
//
//  1. collect: uncollected gold (sell proceeds, a terminal buy's refund)
//     becomes cash and every ended Offer departs with its units;
//  2. cancel: Active Offers past their deadline are cancelled, keeping slot,
//     refund and units until the next collection;
//  3. place-sell: each buy collected in step 1 with units gets its sell in
//     the freed slot. A buy that filled nothing never sells.
//
// A decision at a revisit's instant runs after it; one between revisits sees
// no freed slot or gold. A deadline only requests cancellation: the Offer
// keeps filling until cancelled. Slot time runs through Departure; what is
// still waiting at the cutoff is reported in BoundaryState (TerminalOffers,
// UncollectedGP), not spent.
//
// RevisitZeroDelay (every action at its triggering event) is the historical
// behaviour, the only policy on the legacy grid, a labelled sensitivity case,
// and what the frozen parity fixtures pin.
//
// # Holdings, valuation and conservation
//
// Units unsold at Departure become a Holding: owned, cost committed, carried
// across decisions, never marked out at a deadline. At the boundary each
// Holding and unit-holding Offer is valued by Options.HoldingMark, moving
// only BoundaryState.Equity; an absent mark is null with a reason, never
// zero. Only a declared liquidation (Schedule.Liquidation: a sell at the last
// bid, in a free slot, through the fill walker, paying Tax) turns a Holding
// into gold. Total counts sold units only. Result.Economics (economics.go) is
// the versioned result from first decision to boundary; realized gp/slot-hr
// is unavailable, not zero, when no slot was occupied. After every event the
// replay reconciles gold and slots against fills (ConservationPoint);
// Options.ExportConservation exports it.
//
// # Paired comparison
//
// Compare (compare.go) replays a Manifest's control and variant, refusing any
// pair differing in anything but its declared treatment, and reports paired
// differences of Economics with every input pinned. temporal.go adds blocked
// validation under an embargo.
//
// # A causal population
//
// A DB replay's population is decided before each decision: admission reads
// completed history, evaluation the lookback, and a candidate is never
// skipped for lacking rows after t0 (the API replay and parity fixtures keep
// that guard). A tradeless window's outcome comes from the collection record
// (CoverageBasis): no-fill when fully collected, unknown otherwise, and a
// partial fill over a gap is a lower bound (EvidenceBounded).
// Options.ExportDecisions exports every decision, empty ones included.
// Options.ShadowAudit (shadow.go, prefilter universe) evaluates every
// candidate with admission history, admitted or not, from market data alone,
// and attributes each fate to one cause.
//
// No lookahead: Evaluate fits only data before t0 and SimulateFlip walks
// only buckets after it. There is no staleness check, which needs a live
// /latest with no historical equivalent.
package backtest

import (
	"context"
	"fmt"
	"slices"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// Source selects which historical data source feeds a replay.
type Source string

const (
	// SourceAPI replays the wiki's own 1h/5m history, fetched live.
	SourceAPI Source = "api"
	// SourceDB replays the 5m buckets internal/store has collected.
	SourceDB Source = "db"
)

// UniverseMode selects how a DB replay constructs the candidate universe.
// UniverseTopVolume is deliberately the zero value: existing package callers
// and stored commands retain the volume-selected default. Both modes select
// their candidates per cycle from data available before that cycle only —
// see runDBWithStart and buildHistoricalAdmission.
type UniverseMode uint8

const (
	UniverseTopVolume UniverseMode = iota
	UniversePrefilter
)

// AdmissionSummary is the compact identity of a historical prefilter
// schedule. The hash covers every epoch, including epochs with no admitted
// items, and the ordered item IDs at each epoch.
type AdmissionSummary struct {
	FirstEpoch int64  `json:"first_epoch"`
	LastEpoch  int64  `json:"last_epoch"`
	Epochs     int    `json:"epochs"`
	MinItems   int    `json:"min_items"`
	MaxItems   int    `json:"max_items"`
	SHA256     string `json:"sha256"`
}

// AdmissionAuditRow extends evaluate's prefilter audit with the two replay
// cuts that happen later: the caller's top-N boundary and the final schedule
// membership for this epoch.
type AdmissionAuditRow struct {
	evaluate.PrefilterAudit
	Epoch    int64 `json:"epoch"`
	TopNRank int   `json:"top_n_rank"`
	Admitted bool  `json:"admitted"`
}

// TraceLine is one chosen candidate at one cycle: the data behind
// `backtest --trace`'s per-candidate output row. Purely informational — it
// never feeds back into a Result's aggregate fields.
//
// CycleTS stays the RECOMMENDATION time (the tick that selected the
// candidate), because that is what a trace is for. Under the persistent
// portfolio a trade no longer resolves inside that cycle, so the terminal
// facts it used to imply are now carried explicitly: SellPlacedTS is when
// the sell offer opened (0 if the buy acquired nothing and no sell
// existed), TerminalTS is when the trade finished (0 if it was still live
// at the replay boundary), and Status names which of those happened. The
// per-Offer timestamps below separate an Offer's end from its Departure,
// which a manual revisit policy holds apart; under zero-delay they coincide.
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
	// SellPlacedTS is the timestamp the sell offer opened: under zero-delay
	// the buy offer's close, min(buy completion, buy deadline); under manual
	// revisits the revisit that collected the buy's units.
	SellPlacedTS int64 `json:",omitempty"`
	// TerminalTS is the buy's end (nothing acquired), the sell completion,
	// or the sell's cancellation -- whichever ended the trade. Zero means
	// the trade was still open at the replay boundary.
	TerminalTS int64 `json:",omitempty"`
	// BuyCompletedTS/SellCompletedTS are when an Offer filled in full, and
	// BuyCancelledTS/SellCancelledTS when one was cancelled instead (at its
	// deadline under zero-delay, at the next revisit under manual).
	// BuyDepartedTS/SellDepartedTS are when it was collected and left its
	// slot. Zero means it never happened before the boundary.
	BuyCompletedTS  int64 `json:",omitempty"`
	BuyCancelledTS  int64 `json:",omitempty"`
	BuyDepartedTS   int64 `json:",omitempty"`
	SellCompletedTS int64 `json:",omitempty"`
	SellCancelledTS int64 `json:",omitempty"`
	SellDepartedTS  int64 `json:",omitempty"`
	// Liquidated is the units a liquidation sold; Held the units in
	// Holdings at the boundary; Unresolved the units still inside an Offer
	// there, a liquidation's included. Bought is Sold + Liquidated + Held +
	// Unresolved, and only the sold units are in PnL.
	Liquidated int `json:",omitempty"`
	Held       int `json:",omitempty"`
	Unresolved int `json:",omitempty"`
	// Status is one of: "sold", "held", "liquidated", "no-fill", "unknown",
	// "open-buy", "open-sell", "unsold". "no-fill" means the buy window was
	// fully collected and nothing filled; "unknown" means nothing filled but
	// collection evidence for the window is missing, so the replay cannot
	// say the Offer would not have filled. "held" means the sell left units
	// that are still Holdings (or on a liquidation's Offer) at the boundary,
	// and "liquidated" that a liquidation sold all of them. "unsold" means
	// the trade's units sit in an ended Offer awaiting collection at the
	// boundary.
	Status string `json:",omitempty"`
	// Evidence is "complete" or "bounded" on a DB replay (see
	// OutcomeEvidence) and empty on an API replay, which has no collection
	// record to judge its windows against.
	Evidence OutcomeEvidence `json:",omitempty"`
}

// OutcomeEvidence says whether a selected Offer's outcome was read from
// fully collected data.
type OutcomeEvidence string

const (
	// EvidenceComplete: every five-minute timestamp the trade's buy and sell
	// walks consulted was collected, so the outcome, including a no-fill, is
	// what the data says happened.
	EvidenceComplete OutcomeEvidence = "complete"
	// EvidenceBounded: at least one consulted timestamp was never collected.
	// The units the replay filled are a lower bound on what the Offer would
	// have filled, and a zero is reported as "unknown", not as a no-fill.
	EvidenceBounded OutcomeEvidence = "bounded"
)

// CoverageBasis is how a DB replay decides that a timestamp was collected.
// It is exported in the report because the distinction it cannot make is
// part of what the report means.
const CoverageBasis = "market.db keeps no collection log: a five-minute timestamp counts as collected " +
	"when any item has a row there, and an item with no row at a collected timestamp is read as inactive. " +
	"A timestamp with no rows at all is missing coverage; the cache cannot tell a collector outage there " +
	"from a market where nothing traded."

// WindowCoverage measures one outcome window, (FromTS, ToTS], on the
// five-minute grid. Collection and the item's own activity are counted
// separately: Collected says whether the collector has the timestamp at all,
// ItemRows whether this item traded there.
type WindowCoverage struct {
	FromTS    int64 `json:"from_ts"`
	ToTS      int64 `json:"to_ts"`
	Expected  int   `json:"expected"`
	Collected int   `json:"collected"`
	ItemRows  int   `json:"item_rows"`
	// Coverage is "complete" (every timestamp collected), "partial", or
	// "missing" (none collected: the collector was absent for the window).
	Coverage string `json:"coverage"`
}

func (w WindowCoverage) complete() bool { return w.Collected == w.Expected }

// OutcomeSummary counts how a DB replay's selected Offers resolved against
// collection coverage. Complete and Bounded partition Selected; NoFill is
// the complete ones that bought nothing, Unknown the bounded ones that did.
type OutcomeSummary struct {
	Basis    string `json:"basis"`
	Selected int    `json:"selected"`
	Complete int    `json:"complete"`
	Bounded  int    `json:"bounded"`
	NoFill   int    `json:"no_fill"`
	Unknown  int    `json:"unknown"`
}

// Admission dispositions in a DecisionRecord.
const (
	AdmissionAdmitted  = "admitted"
	AdmissionRejected  = "rejected"
	AdmissionTruncated = "truncated"
)

// AllocationIneligible is a quoted item the Personal context excluded.
const AllocationIneligible = "ineligible"

// Admission reasons that are not evaluate check names.
const (
	// ReasonTopN: the item ranked past the caller's --top-n.
	ReasonTopN = "top-n"
	// ReasonMaxPrefilterItems: the item passed the prefilter but ranked past
	// evaluate.MaxPrefilterItems.
	ReasonMaxPrefilterItems = "max-prefilter-items"
	// ReasonNotInMapping: the item is absent from /mapping, so it has no
	// name or buy limit to trade against.
	ReasonNotInMapping = "not-in-mapping"
	// ReasonNoHistory: the item has no five-minute row in the evaluator's
	// lookback before the decision.
	ReasonNoHistory = "no-history"
	// ReasonNoQuote: evaluation passed every check but produced no Quote.
	ReasonNoQuote = "no-quote"
)

// DecisionRecord is one decision of a DB replay, exported with
// Options.ExportDecisions. Every decision on the clock has one, including
// one where nothing was admitted: an empty epoch is a result, not a gap.
type DecisionRecord struct {
	TS int64 `json:"ts"`
	// Epoch is the hourly admission epoch the decision read; zero for an
	// --item-ids panel, which is the same at every decision.
	Epoch     int64 `json:"epoch,omitempty"`
	Admitted  int   `json:"admitted"`
	Allocated int   `json:"allocated"`
	// Items is every item the universe considered at this decision, never
	// null. A top-volume universe considers each item that traded in its
	// trailing window; a prefilter universe each mapping item with at least
	// one hour of admission history; an --item-ids universe the stated list.
	Items []DecisionItem `json:"items"`
}

// DecisionItem is one item's path through one decision: admission, then,
// for an admitted item, evaluation, then, for a quoted item, allocation,
// then, for an allocated item, its outcome.
type DecisionItem struct {
	ItemID int64 `json:"item_id"`
	// Admission is AdmissionAdmitted, AdmissionRejected or
	// AdmissionTruncated; AdmissionReason names the check or cut for the
	// latter two (an evaluate check name, or a Reason* constant).
	Admission       string `json:"admission"`
	AdmissionReason string `json:"admission_reason,omitempty"`
	// Rank is the one-based universe rank before the top-N cut: trailing
	// volume for top-volume, edge flow for prefilter. Zero when unranked.
	Rank int `json:"rank,omitempty"`
	// Evaluation is "quoted" or "rejected" for an admitted item, with the
	// failing check (or ReasonNoHistory, ReasonNoQuote) as its reason.
	Evaluation       string `json:"evaluation,omitempty"`
	EvaluationReason string `json:"evaluation_reason,omitempty"`
	// Allocation is "allocated" when an Offer was opened for the item,
	// AllocationIneligible when the Personal context excluded it, with
	// AllocationReason naming why (an evaluate.Ineligible* reason), and
	// "not-allocated" when it was quoted, eligible and not chosen.
	Allocation       string `json:"allocation,omitempty"`
	AllocationReason string `json:"allocation_reason,omitempty"`
	// CapacityReasons, under an experiment that keeps a Capacity account
	// (live-rerank), name each Personal constraint (evaluate.Capacity*)
	// that made an eligible quoted item's Offer smaller than its proposal,
	// or left it without one. They never name a market rejection; that is
	// EvaluationReason. Absent when the item was placed whole, and always
	// on the control.
	CapacityReasons []string `json:"capacity_reasons,omitempty"`
	// Plan is, under the same experiments (live-rerank,
	// feasible-alternatives), the allocated Quote at the size placed.
	// Absent on the control.
	Plan    *DecisionPlan    `json:"plan,omitempty"`
	Outcome *DecisionOutcome `json:"outcome,omitempty"`

	trade *replayTrade
}

// DecisionPlan is an allocated Quote as the allocation sized it: its place
// in the pick order, its proposal's size and the size placed, and the
// profit, Slot time and Score Evaluate's model gives that placed size.
type DecisionPlan struct {
	Pick int `json:"pick"`
	// Alternative is, under feasible-alternatives, the rank among the
	// item's retained alternatives of the plan placed; FullQty is still the
	// item's Best, the first of them.
	Alternative int     `json:"alternative,omitempty"`
	FullQty     int     `json:"full_qty"`
	Qty         int     `json:"qty"`
	EProfit     float64 `json:"e_profit"`
	SlotHours   float64 `json:"slot_hours"`
	Score       float64 `json:"score"`
}

// DecisionOutcome is how an allocated item's Offer resolved, with the
// collection evidence for each window it consulted.
type DecisionOutcome struct {
	Buy        int             `json:"buy"`
	Sell       int             `json:"sell"`
	Qty        int             `json:"qty"`
	Bought     int             `json:"bought"`
	Sold       int             `json:"sold"`
	PnL        float64         `json:"pnl"`
	Status     string          `json:"status"`
	Evidence   OutcomeEvidence `json:"evidence"`
	BuyWindow  WindowCoverage  `json:"buy_window"`
	SellWindow *WindowCoverage `json:"sell_window,omitempty"`
}

// BoundaryState is the replay's unresolved tail, reported rather than
// scored. A persistent portfolio can reach the end of the decision grid
// with offers still live and with inventory it never sold; ADR-0010 requires
// those to be surfaced explicitly instead of silently marked at
// break-even, because "the strategy made X gp" means something different
// when part of the position is still on the board.
//
// It is nil whenever nothing is outstanding, which is also what keeps a
// clean replay's JSON byte-identical to the pre-portfolio report.
type BoundaryState struct {
	// TS is the boundary itself, the furthest bucket any replay cycle may
	// read: the controlled clock's accounting cutoff, or on the legacy grid
	// the last decision plus one buy window plus one sell window.
	TS int64 `json:"ts"`
	// OpenBuys/OpenSells are Active Offers at TS, and ReservedGP is the
	// order gold still committed to the open buys' unfilled remainders.
	OpenBuys   int   `json:"open_buys"`
	OpenSells  int   `json:"open_sells"`
	ReservedGP int64 `json:"reserved_gp"`
	// TerminalOffers are completed or cancelled Offers still holding a slot
	// at TS, awaiting a revisit's collection, and UncollectedGP is the gold
	// waiting in slots: sell proceeds and terminal buys' refunds. Both are
	// always zero under zero-delay, which collects at every event.
	TerminalOffers int   `json:"terminal_offers,omitempty"`
	UncollectedGP  int64 `json:"uncollected_gp,omitempty"`
	// InventoryUnits/InventoryCostGP are units acquired and never sold, in
	// Holdings or still inside an Offer, at their purchase cost. They
	// contribute nothing to Total.
	InventoryUnits  int   `json:"inventory_units"`
	InventoryCostGP int64 `json:"inventory_cost_gp"`
	// FreeCashGP is what the portfolio could still deploy at TS; it
	// excludes UncollectedGP.
	FreeCashGP int64 `json:"free_cash_gp"`
	// Offers are the Offers still holding a slot, and Holdings the lots no
	// Offer is working on, each valued under Equity.Mark.
	Offers   []BoundaryOffer   `json:"offers,omitempty"`
	Holdings []BoundaryHolding `json:"holdings,omitempty"`
	// Equity is the valuation-inclusive account. It is a report, never
	// realized: the units it marks are still owned.
	Equity Equity `json:"equity"`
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
	Liquidated int     `json:"liquidated,omitempty"`
	PnL        float64 `json:"pnl"`
}

// Result is one replay's aggregate calibration report.
//
// Its period fields describe the DECISION GRID -- the cycle starts the
// replay actually scored -- not the span of data that was read. A sweep
// comparing two horizons must assert on StartTS, LastDecisionTS,
// UniverseSize and UniverseSHA256, which are inputs it can pin; EndTS,
// Cycles and Items all legitimately differ between arms (see the field
// comments).
type Result struct {
	// StartTS is the FIRST CYCLE START of the decision grid, not the first
	// timestamp of the underlying data: history before it was still read as
	// lookback. It is safe to assert equal across arms, since the grid is
	// anchored at `first bucket + LookbackHours` (or --start-ts) and every
	// arm's first grid point lands there.
	StartTS int64 `json:"start_ts"`
	// EndTS is the LAST CYCLE START of the decision grid. It is NOT the cap:
	// the grid steps by StepHours from StartTS, so where its final step lands
	// depends on the step size. Two arms sharing a pinned LastDecisionTS
	// still land on different EndTS values -- each within its own StepHours
	// of the cap -- so EndTS cannot be asserted equal across arms.
	EndTS int64 `json:"end_ts"`
	// StepHours is the spacing of the decision grid. On the legacy clock it
	// is the BUY window, so two arms with different horizons have different
	// cycle counts over an identical span -- the operator re-decides when a
	// slot frees -- and Cycles is not a sample size that can be compared
	// across arms. On the controlled clock it is a start/step/count
	// schedule's declared step, and absent for an explicit list.
	StepHours float64 `json:"step_hours,omitempty"`
	// LastDecisionTS is the CAP on the last cycle start: the caller's
	// --last-decision-ts if given, else the derived data limit. Unlike
	// EndTS it does not depend on where the grid's steps happen to land,
	// so it is the field two arms must agree on.
	LastDecisionTS int64 `json:"last_decision_ts"`
	// Clock identifies the decision clock. A legacy-grid report carries only
	// its mode; a controlled report exports the resolved decisions and the
	// accounting cutoff, which two arms of a cross-Horizon comparison must
	// share.
	Clock Clock `json:"clock"`
	// Revisit is the execution policy: zero-delay, labelled as the
	// sensitivity case, unless a controlled clock declared manual revisits.
	Revisit RevisitPolicy `json:"revisit"`
	// UniverseSize is how many items were offered to the selection loop,
	// as opposed to len(Items), which counts only the ones some cycle
	// CHOSE.
	UniverseSize int `json:"universe_size"`
	// UniverseSHA256 is the identity of the ordered per-hour candidate
	// schedule that UniverseSize only counts the union of (scheduleSHA256).
	// BOTH DB universe modes set it -- prefilter mode from the value its
	// Admission summary already carries -- so a sweep asserting two arms
	// shared a universe can assert one field without knowing which mode
	// produced them, and can catch a reordering the union size cannot see.
	// It is nil in compatibility (--source api, or --item-ids) mode, where
	// the caller stated the panel and there is no schedule to identify.
	UniverseSHA256 *string `json:"universe_sha256,omitempty"`
	// Admission is present only for a historical-prefilter DB replay. Keeping
	// it nil in compatibility mode preserves the old JSON representation.
	Admission *AdmissionSummary `json:"admission,omitempty"`
	// AdmissionAudit contains only explicitly requested item IDs.
	AdmissionAudit []AdmissionAuditRow `json:"admission_audit,omitempty"`
	// Experiment is the research variant this replay evaluated under. It is
	// nil for the shipped control, which keeps a control report's JSON
	// exactly what it was before experiments had identities.
	Experiment *evaluate.ExperimentIdentity `json:"experiment,omitempty"`
	// Personal is the initial Personal context the replay started from: the
	// one Options.Personal stated, or the configured gold and Slots with
	// nothing else.
	Personal *PersonalContext `json:"personal_context,omitempty"`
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
	// Total is the sold profit, Economics.SoldProfitGP, and MaxDrawdown its
	// drawdown over cycles.
	Total       float64
	MaxDrawdown float64

	// Economics is the versioned economic result (economics.go): sold and
	// valuation-inclusive profit, occupied and available Slot-hours, realized
	// gp/slot-hr, capital-time, terminal inventory, losses and concentration.
	// Its realized gp/slot-hr is the only rate here that is comparable ACROSS
	// trade horizons: GPPerCycle is denominated in cycles, which are
	// horizon-length, and GPPerHour divides by the BUY window only, so it
	// does not charge the sell window at all and rises mechanically with it.
	Economics Economics `json:"economics"`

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
	// sellTouchN is the sell-calibration denominator, kept so tests can
	// audit it against an independent count of buy-touched selections.
	sellTouchN int

	// Boundary is the unresolved tail at the replay's end edge, nil when
	// every offer closed and every unit was sold.
	Boundary *BoundaryState `json:"boundary,omitempty"`
	// Liquidation is the schedule's declared liquidation, and Liquidations
	// what it did with each lot; both absent when none was declared.
	Liquidation  *LiquidationPolicy  `json:"liquidation,omitempty"`
	Liquidations []LiquidationRecord `json:"liquidations,omitempty"`
	// Conservation is the reconciliation after every decision and at the
	// boundary, present only when Options.ExportConservation asked for it.
	Conservation []ConservationPoint `json:"conservation,omitempty"`

	// MaxWindowTS is the latest 5-minute bucket timestamp any chosen
	// candidate's event window actually reached.
	MaxWindowTS int64
	// Outcomes is present on a DB replay: how its selected Offers resolved
	// against collection coverage.
	Outcomes *OutcomeSummary `json:"outcomes,omitempty"`
	// Decisions is every decision's export, present only when
	// Options.ExportDecisions asked for it.
	Decisions []DecisionRecord `json:"decisions,omitempty"`
	// ShadowAudit is the causal shadow admission audit, present only when
	// Options.ShadowAudit asked for it.
	ShadowAudit *ShadowAudit `json:"shadow_audit,omitempty"`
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

// Options is the full request for one replay. It is the single seam into
// this package: every combination of source, universe, period and
// experiment flag that used to have its own exported Run* wrapper is now a
// field here, so a caller that needs one more axis adds a field rather than
// an eleventh function, and no axis can be silently pinned by whichever
// wrapper the dispatch happened to land on.
//
// The zero value is a plain API replay of no items; a useful request sets
// at least Source and TopN (or ItemIDs).
type Options struct {
	// Source selects the historical data source. Any value other than
	// SourceDB replays via the API -- SourceDB is the only branch, and
	// every other value (including an already-validated "api") defaults to
	// the API path. Validating that a caller-supplied --source flag is
	// actually "api" or "db" is the CLI edge's job, not this package's.
	Source Source
	// Universe selects the DB universe definition. Its zero value is the
	// per-cycle top-volume mode.
	Universe UniverseMode
	// TopN is the top-volume mode's per-cycle volume cut and the
	// historical-prefilter mode's per-epoch cut after MaxPrefilterItems. It
	// is ignored when ItemIDs is non-empty, where the universe is stated
	// outright and its size is len(ItemIDs).
	TopN int
	// ItemIDs replays a supplied item universe instead of selecting the
	// most-liquid rows. It exists for controlled, stratified experiments;
	// normal backtests leave it nil so Universe chooses their candidates.
	//
	// A non-empty ItemIDs forces the DB path REGARDLESS of Source. An
	// explicit item universe is a DB concept: SourceDB selects its universe
	// by a trailing volume rank, which ItemIDs overrides, whereas the API
	// path selects its universe through Prefilter and has nothing for
	// ItemIDs to override. Rather than silently ignore the field on an
	// API-sourced request, the request is read as what it unambiguously
	// means -- replay exactly these items -- which only the DB path can do.
	ItemIDs []int64
	// AdmissionAuditIDs requests per-epoch prefilter evidence for these item
	// IDs. It is valid only for SourceDB with UniversePrefilter.
	AdmissionAuditIDs []int64
	// StartTS, if non-nil, is the period start: history before it remains
	// available to evaluation as lookback, while REPORTED cycles begin at
	// or after it. It filters the decision grid from the left only.
	StartTS *int64
	// EndTS, if non-nil, pins the replay to data at or before that unix
	// timestamp (e.g. to reproduce a run against a fixed DB snapshot).
	EndTS *int64
	// LastDecisionTS, if non-nil, caps the last cycle start directly. Left
	// nil, that cap is DERIVED as `last bucket - horizon - sell_window`, so
	// it moves with the horizon -- two arms of a sweep given identical
	// StartTS and EndTS are still scored over different periods, and the
	// shorter-horizon arm silently gets the more recent data.
	// Supplying it makes the decision grid an
	// input the caller states rather than an output nobody reads, and an
	// arm whose data cannot cover the requested cap fails with an
	// *InsufficientDataError instead of answering about a shorter period.
	LastDecisionTS *int64
	// Schedule, if non-nil, replaces the legacy decision grid with the
	// controlled clock: the caller's decision timestamps and terminal
	// accounting cutoff, neither derived from the Horizon or sell window.
	// It is DB-only and replaces StartTS, EndTS and LastDecisionTS, which
	// all describe the legacy grid; combining them is refused rather than
	// reconciled.
	Schedule *Schedule
	// Trace additionally collects a TraceLine per chosen candidate.
	Trace bool
	// ExportDecisions additionally collects a DecisionRecord per decision
	// (Result.Decisions). It is DB-only and opt-in: a prefilter universe
	// exports a row for every mapping item with admission history, at every
	// decision.
	ExportDecisions bool
	// ShadowAudit additionally builds the causal shadow admission audit
	// (Result.ShadowAudit): at every decision, every mapping item with
	// admission history is evaluated whether or not it was admitted, and its
	// fate attributed to one cause, with exact Tax beside the Prefilter's
	// approximation and each profit floor's basis. It requires SourceDB with
	// UniversePrefilter, changes nothing the replay decides, and loads the
	// series of the whole population, not only the admitted union.
	ShadowAudit bool
	// ExportConservation additionally collects a ConservationPoint after
	// every decision and at the boundary (Result.Conservation). It is
	// DB-only, like ExportDecisions.
	ExportConservation bool
	// HoldingMark values owned units at the boundary (BoundaryState.Equity);
	// empty is MarkBid. It moves no unit and no gold.
	HoldingMark HoldingMark
	// Experiment is the research variant every cycle evaluates under
	// (evaluate.EvaluateExperiment); the zero value is the shipped control.
	// A named experiment is DB-only, and its identity is recorded in
	// Result.Experiment.
	Experiment evaluate.Experiment
	// Personal, if non-nil, is the initial Personal context the replay
	// starts from: its gold and free Slots replace the configured ones, and
	// its Active Offers, Holdings and recent buys constrain decisions as
	// production's would. It is DB-only; Result.Personal reports the
	// context every replay started from.
	Personal *PersonalContext
	// ReplayFillRate, if non-zero, is the share of each five-minute bucket's
	// flow the replay's simulated Offers may fill from, in place of
	// estimators.ReplayFillRate. It is an execution assumption, independent
	// of the queue shares Evaluate predicts with, so a model cannot validate
	// itself by construction. It is DB-only and must be in (0, 1].
	ReplayFillRate float64
	// ExcludeItemIDs removes items from the market before either DB
	// universe is built, as though they never traded: the top-volume
	// ranking skips them, and the Prefilter's admission rejects them as
	// blacklisted. It exists for sensitivity replays that ask what a
	// result owes to one item, so the remaining items' resource-dependent
	// paths are replayed rather than one item's trades subtracted. It is
	// DB-only and cannot be combined with ItemIDs, which states the
	// universe outright.
	ExcludeItemIDs []int64
	// RankByScore sorts each cycle's candidates by the strategy's
	// gp/slot-hr score before slots and gold are spent. Every reachable
	// caller passes true (the legacy source-order allocation survives only
	// in this package's own fixture tests, which call replay directly), but
	// it stays a field rather than a hardcoded true: Options is the shared
	// seam for the parameter sweeps, and a strategy axis pinned invisibly
	// inside Run is exactly the failure those sweeps exist to detect.
	RankByScore bool

	// mapping, when supplied, is the decoded input already pinned by a
	// comparison. The ordinary Run path fetches it lazily.
	mapping     []evaluate.MappingItem
	shared      *comparisonInputs
	evaluations *scenarioEvaluations
}

// Run replays cfg's strategy over the universe opts describes and reports
// the calibration Result.
//
// A named Experiment is DB-only: asking for one against the API returns an
// *InsufficientDataError naming the constraint, never a plain replay with
// the experiment quietly dropped.
func Run(ctx context.Context, cfg *config.Config, opts Options) (*Result, error) {
	if opts.Universe != UniverseTopVolume && opts.Universe != UniversePrefilter {
		return nil, fmt.Errorf("backtest: unknown universe mode %d", opts.Universe)
	}
	if opts.Universe == UniversePrefilter {
		if opts.Source != SourceDB {
			return nil, fmt.Errorf("backtest: prefilter universe requires source db")
		}
		if len(opts.ItemIDs) > 0 {
			return nil, fmt.Errorf("backtest: prefilter universe cannot be combined with explicit item IDs")
		}
	} else if len(opts.AdmissionAuditIDs) > 0 {
		return nil, fmt.Errorf("backtest: admission audit requires source db and prefilter universe")
	}
	if len(opts.AdmissionAuditIDs) > 0 && opts.Source != SourceDB {
		return nil, fmt.Errorf("backtest: admission audit requires source db and prefilter universe")
	}
	if opts.ShadowAudit && (opts.Source != SourceDB || opts.Universe != UniversePrefilter) {
		return nil, fmt.Errorf("backtest: a shadow admission audit requires source db and prefilter universe")
	}
	if opts.ExportDecisions && opts.Source != SourceDB && len(opts.ItemIDs) == 0 {
		return nil, fmt.Errorf("backtest: a decision export requires source db")
	}
	if opts.ExportConservation && opts.Source != SourceDB && len(opts.ItemIDs) == 0 {
		return nil, fmt.Errorf("backtest: a conservation export requires source db")
	}
	switch opts.HoldingMark {
	case "", MarkBid:
	case MarkAsk, MarkNone:
		if opts.Source != SourceDB && len(opts.ItemIDs) == 0 {
			return nil, fmt.Errorf("backtest: a holding mark other than %q requires source db", MarkBid)
		}
	default:
		return nil, fmt.Errorf("backtest: unknown holding mark %q", opts.HoldingMark)
	}
	if opts.Personal != nil {
		if opts.Source != SourceDB && len(opts.ItemIDs) == 0 {
			return nil, fmt.Errorf("backtest: an initial personal context requires source db")
		}
		if err := opts.Personal.validate(); err != nil {
			return nil, err
		}
	}
	if opts.ReplayFillRate != 0 {
		if opts.Source != SourceDB && len(opts.ItemIDs) == 0 {
			return nil, fmt.Errorf("backtest: a replay fill rate requires source db")
		}
		if !(opts.ReplayFillRate > 0 && opts.ReplayFillRate <= 1) {
			return nil, fmt.Errorf("backtest: replay fill rate must be in (0, 1], got %v", opts.ReplayFillRate)
		}
	}
	if len(opts.ExcludeItemIDs) > 0 {
		if opts.Source != SourceDB || len(opts.ItemIDs) > 0 {
			return nil, fmt.Errorf("backtest: excluding items requires source db and a selected universe, not explicit item IDs")
		}
		if opts.Universe == UniversePrefilter {
			excluded := *cfg
			excluded.BlacklistIDs = append(slices.Clone(cfg.BlacklistIDs), opts.ExcludeItemIDs...)
			cfg = &excluded
		}
	}
	if len(opts.ItemIDs) == 0 && opts.TopN <= 0 {
		return nil, fmt.Errorf("backtest: top N must be greater than zero")
	}
	if opts.Schedule != nil {
		if opts.Source != SourceDB && len(opts.ItemIDs) == 0 {
			return nil, fmt.Errorf("backtest: a decision schedule requires source db")
		}
		if opts.StartTS != nil || opts.EndTS != nil || opts.LastDecisionTS != nil {
			return nil, fmt.Errorf("backtest: a decision schedule replaces the legacy grid's start, end and last-decision bounds; pass only the schedule and its cutoff")
		}
		if _, err := opts.Schedule.Resolve(); err != nil {
			return nil, err
		}
	}

	// An experiment that pins the windows prices every decision at them,
	// and the replay's Offers keep the same deadlines (and the legacy grid
	// the same step), so what is priced is what is walked.
	cfg = opts.Experiment.PinWindows(cfg)

	// An explicit universe is a DB request whatever Source says -- see
	// Options.ItemIDs. topN is len(ItemIDs) there: the universe is the list.
	if len(opts.ItemIDs) > 0 {
		return runDBWithStart(ctx, cfg, len(opts.ItemIDs), opts.StartTS, opts.EndTS, opts.LastDecisionTS,
			opts.Schedule, opts.Trace, opts.Experiment, opts.ItemIDs, opts.RankByScore, opts.exports(), opts.mapping)
	}
	if opts.Source == SourceDB {
		if opts.Universe == UniversePrefilter {
			return runDBPrefilter(ctx, cfg, opts)
		}
		return runDBWithStart(ctx, cfg, opts.TopN, opts.StartTS, opts.EndTS, opts.LastDecisionTS,
			opts.Schedule, opts.Trace, opts.Experiment, nil, opts.RankByScore, opts.exports(), opts.mapping)
	}
	if !opts.Experiment.IsControl() {
		return nil, &InsufficientDataError{fmt.Sprintf("Experiment %s replay currently requires --source db.", opts.Experiment)}
	}
	return runAPI(ctx, cfg, opts.TopN, opts.StartTS, opts.EndTS, opts.LastDecisionTS, opts.Trace)
}

// replayExports are the DB replay's optional outputs, the boundary
// valuation and the initial Personal context, which Run has validated.
type replayExports struct {
	shared       *comparisonInputs
	evaluations  *scenarioEvaluations
	decisions    bool
	conservation bool
	mark         HoldingMark
	fillRate     float64
	personal     *PersonalContext
	// exclude is Options.ExcludeItemIDs, which the top-volume ranking skips.
	exclude []int64
}

func (o Options) exports() replayExports {
	return replayExports{shared: o.shared, evaluations: o.evaluations, decisions: o.ExportDecisions, conservation: o.ExportConservation, mark: o.HoldingMark,
		fillRate: o.ReplayFillRate, personal: o.Personal, exclude: o.ExcludeItemIDs}
}
