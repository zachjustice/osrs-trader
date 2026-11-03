// Package evaluate is the scoring and filtering pipeline: the prefilter,
// quote estimation, the per-item Evaluate() check table, holding advice,
// and budget allocation. It is the module that turns raw market data into
// the ranked recommendations served by `flip web`.
//
// # Compute everything, then check
//
// Evaluate computes ALL facts about an item unconditionally, prices a Quote
// at every q on the grid via one shared rolling-extreme pass (the
// estimators package), then runs a DECLARATIVE table of Checks over those
// facts. Computation and checks never interleave, so `flip explain` always
// shows the complete audit for an item — even one that fails its first
// check. Do not collapse this into an early return: a caller auditing a
// rejected item needs to see what every OTHER check would have said too.
//
// # Config surface: named constants, not knobs
//
// Every strategy value in this package (the q-grid, prefilter thresholds,
// coverage/staleness/drift floors, sizing half-lives...) is a named code
// constant, never an operator-config key. Six of them are frozen at a value
// that differs from what config.Default() would suggest, because an
// operator's config.yaml once pinned that value before the knob was retired
// into code — changing one of these without checking its own inline "TRAP:"
// comment produces a shortlist that looks entirely plausible and is wrong:
//
//	LevelHalfLifeH    = 1.0     (config default would suggest 8.0)
//	MinHourlyEdgeGP   = 25,000  (config default would suggest 5,000)
//	MinCoverage       = 0.10    (config default would suggest 0.5)
//	MaxStalenessMin   = 60.0    (config default would suggest 30.0)
//	DriftWindowHours  = 12.0    (config default would suggest 48.0)
//
// A test in this package (TestConstantsPinned) pins every one of these
// against a fixture, so a wrong copy fails loudly instead of silently
// reshaping the shortlist.
//
// # Research variants have identities
//
// A research variant (the wide grid, relative touch, recency half-lives,
// joint paths, live rerank) runs only through EvaluateExperiment, and live
// rerank also through AllocatePersonalExperiment, under an Experiment: a
// registered name plus every parameter it declares, which `flip explain`
// and `flip backtest` record in their reports. The zero Experiment is the
// control and runs Evaluate and AllocatePersonal themselves. Production
// calls Evaluate, EvaluateGlobal or AllocatePersonal, which take no
// Experiment, and TestOnlyResearchCallersNameExperiments fails if anything
// else names one.
//
// # The live-rerank experiment re-sizes inside live allocation
//
// The control's live allocation ranks every candidate once against the
// whole balance and then caps each pick to what earlier picks left, and a
// capped Quote keeps the uncapped order's FillH, FillComplete, SellH and
// SellComplete, so it is charged a larger order's Slot time and keeps its
// first place however much it shrank. Under live-rerank each Quote carries
// the two fill curves its size search read (Quote.curves); every pick
// re-caps each remaining candidate to the gold and remaining Buy limit
// left, re-reads those four facts at that size, and takes the best Score.
// The price grid, the size search and each Evaluation's proposal are the
// control's, so this ablates only the allocation walk. It keeps a Capacity
// account (Allocation.Capacity) naming the Slots, gold or Buy limit that
// shrank a pick or left a candidate out, apart from any check's rejection.
//
// # The joint-paths experiment reopens ADR-0001 and refines ADR-0007
//
// The shipped Score approximates a sequential trade from marginal legs: the
// buy leg is charged a conditional median fill time, the sell leg a median
// FIRST-touch delay that ignores the position's size and is charged even
// when nothing was bought, and the sell ladder is read at the MEAN units
// acquired. Quote.sellLegHours records why ADR-0001 kept that asymmetry.
// The joint-paths experiment deliberately reopens it: each plan is priced
// on paired historical paths (estimators.JointPaths) whose sell leg starts
// at its own buy's close or deadline with the units that buy acquired, so a
// path that bought nothing charges no sell time, and a larger order changes
// both when the sell starts and what it has to sell. It refines ADR-0007
// rather than replacing it: the events are still sequential and windowed,
// but one population carries both legs instead of two populations whose
// answers are multiplied. JointExecution aggregates units, sold profit,
// Holding valuation and mean physical Slot time over those paths; the
// Score is its ProfitLower over its SlotH. Uncertainty is taken on that
// joint economic profit, never by relabelling p_buy's or p_sell's Wilson
// bound, and it is a sampling bound at one size, not a confidence bound on
// the searched ratio. The price grid, the geometric size search, FullFlow
// and the liquidity check are unchanged, so a smaller order still cannot
// make a thin market look liquid (ADR-0008).
//
// # The cleaned-hourly sell fallback and its window support
//
// The sell leg (RoundTrip and SellFillCurve) reads the raw 5-minute
// lookback slice unless one of two fallbacks moves it onto the CLEANED
// hourly rollup (divergence #3 below, ADR-0005, ADR-0007): a sell window
// above LongSellWindowH, or a 5-minute fit with fewer than RTMinConditioning
// conditioning buckets when hourly history exists. No shipped tier (30 to
// 480 minutes, so at most 4h per leg) reaches LongSellWindowH, so in
// practice only the starvation refit fires. The two series support very
// different windows:
//
//   - On the 5-minute slice (LookbackHours of history) a conditioning start
//     needs a whole sell window of ask history after it, so only bid touches
//     in roughly the first LookbackHours minus the sell window count, and a
//     window of LookbackHours or more has no start at all.
//   - On the hourly rollup a window becomes whole hours, max(1, half-to-even
//     rounding of its length), so a 15- or 30-minute sell window is scored
//     as a 1h window and 1.5h and 2.5h windows both as 2h. Its span is
//     whatever hourly history the caller supplies: the wiki's hourly series
//     live, completed stored hours in a replay, or the 5-minute slice rolled
//     up when there is none, which then supports no more than the slice.
//
// The buy leg always stays on raw 5-minute buckets. The joint-paths
// experiment does not change this fallback: it lays both legs on whichever
// series the round trip chose, so on the hourly rollup its buy leg is
// walked on cleaned whole-hour buckets as well, a divergence from Rule 3
// forced by walking the two legs on one history.
//
// # Two prefilter gates, not one
//
// Prefilter judges an item's PERSISTENCE over a window of recent hours read
// from a MarketStore, not one live snapshot: an item passes the multi-hour
// gate if it cleared the per-hour gates (volume, edge-flow, net margin) in
// at least PrefilterPassFraction of the hours it has data for. This means
// one quiet hour can no longer hide an item that is good most of the time,
// and one lucky hour can no longer admit one that usually is not. An item
// with fewer than PrefilterMinHistoryHours of stored history — or every
// item when no store is supplied at all (`flip explain`, tests, a cold DB)
// — falls back to the original single-snapshot gate, so short history
// never drops an item on its own. Each surviving item records which gate it
// passed through (PrefilterPath: "multi" or "1h") so downstream audits can
// tell a persistence pass from a one-lucky-hour pass; do not merge the two
// gates into one function, they answer different questions.
//
// # Sizing is conservative on purpose
//
// SizeQty sizes a quote from a LOW quantile (VolumeQuantile ~ Q25) of
// recency-weighted per-bucket volume, not the mean. The mean is a level the
// market undershoots about half the time, which would be inconsistent with
// the Wilson-LCB fill probabilities everything downstream trusts — both are
// deliberately pessimistic numbers, so a suggestion sizes to a quantity the
// market actually delivers in most windows, not one it delivers on
// average. Sizing to zero flow is not just impact control: it is the
// LIQUIDITY GATE (the `liquidity` check reads Quote.FullFlow directly, not
// the queue-share-capped Qty) that keeps barely-traded junk off the
// shortlist. Do not size on the raw buy limit; that was tried once and it
// surfaced exactly that junk.
//
// # Named divergences from an earlier iteration of this model
//
// This package carries three deliberate, numbered divergences from an
// earlier iteration of the scoring model that its own comments still
// reference:
//
//   - #1: fill probabilities (TouchWithin, RoundTrip) score RAW buckets
//     (volume >= 1), never cleaned data. Price LEVELS are still estimated
//     on cleaned data in both. Passing a cleaned series into a touch-based
//     estimator would silently manufacture or erase touches the raw order
//     book actually had.
//   - #3: sell-side estimation for a sell window longer than
//     LongSellWindowH runs on the cleaned hourly rollup rather than the raw
//     5-minute series, because a multi-day round trip needs more history
//     than the 5m grid usually carries without gaps.
//   - #6: AdviseHolding expresses holdings SELL advice as a TouchWithin on
//     the ask side, rather than a bespoke fill-probability model with its
//     own correlation parameter.
//
// # A truncation that fires on every run
//
// Prefilter caps its output at MaxPrefilterItems by sorting on edge_flow
// descending and truncating. That sort MUST use a stable sort (sort.Slice
// is not one; sort.SliceStable is) and ties MUST break by original input
// order, because the e2e suite compares surviving item IDs exactly,
// and this truncation is not a corner case: it runs on every production
// `flip web` scheduler tick. See Prefilter's doc comment.
package evaluate
