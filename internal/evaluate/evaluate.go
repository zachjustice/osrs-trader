// Package evaluate is the scoring and filtering pipeline: the prefilter,
// quote estimation, the per-item Evaluate() check table, holding advice,
// and budget allocation.
//
// # Compute everything, then check
//
// Evaluate computes ALL facts about an item, prices a Quote at every q on
// the grid via one shared rolling-extreme pass (estimators), then runs a
// DECLARATIVE table of Checks over those facts. Never collapse this into an
// early return: `flip explain` must show what every check said about a
// rejected item, not only the first failure.
//
// # Config surface: named constants, not knobs
//
// Every strategy value here is a named code constant, never operator config.
// Some are frozen at values that differ from what config.Default() would
// suggest, because an operator's config.yaml pinned them before the knob was
// retired; changing one without reading its inline "TRAP:" comment yields a
// plausible but wrong shortlist:
//
//	LevelHalfLifeH    = 1.0     (config default would suggest 8.0)
//	MinHourlyEdgeGP   = 25,000  (config default would suggest 5,000)
//	MinCoverage       = 0.10    (config default would suggest 0.5)
//	MaxStalenessMin   = 60.0    (config default would suggest 30.0)
//	DriftWindowHours  = 12.0    (config default would suggest 48.0)
//
// Tests reach each through a decision it moves, not its declared value.
//
// # Research variants have identities
//
// Research variants (wide grid, relative touch, recency half-lives, joint
// paths, live rerank, feasible alternatives) run only through
// EvaluateExperiment, and the last two also AllocatePersonalExperiment,
// under an Experiment: a registered name plus every declared parameter,
// recorded by `flip explain` and `flip backtest`. The zero Experiment is the
// control. Production calls Evaluate, EvaluateGlobal or AllocatePersonal,
// which take none; TestOnlyResearchCallersNameExperiments enforces that.
// Experiments do not compose, so a comparison spanning two cannot attribute
// a difference to either.
//
// live-rerank: the control ranks candidates once against the whole balance
// and caps each pick to what earlier picks left, keeping the uncapped
// order's FillH, FillComplete, SellH and SellComplete, so a shrunken pick is
// charged a larger order's Slot time and keeps its rank. live-rerank keeps
// each Quote's fill curves (Quote.curves) and, after every pick, re-caps the
// rest to the gold and Buy limit left, re-reads those facts and takes the
// best Score. Prices, size search and proposals are the control's; only the
// walk changes. Allocation.Capacity names the Slots, gold or Buy limit that
// shrank or excluded a pick, apart from check rejections.
//
// feasible-alternatives (extends ADR-0003): the control runs quoteChecks
// only on the one highest-Score plan, so one infeasible best plan rejects an
// item with a viable alternative. This variant keeps an AlternativeSet: each
// priced plan at its searched size and at the Buy limit, judged by the Quote
// checks first, keeping the feasible plans no other dominates on profit,
// capital, Slot time and residual Holding (cycle profit and Score only keep
// more). Best is the top-Score retained plan. Live allocation runs
// live-rerank's walk over every retained plan, at most one per item; a
// lower-ranked plan displaces a higher one only beyond the size search's
// band. Each size is still the grid search's, and a Buy-limit boundary
// within SizeSearchMinGain is not generated (ADR-0003). The liquidity check
// still reads FullFlow (ADR-0008). Allocate still sizes each item alone; only
// the live walk spends across items (ADR-0009). ApplyProfile re-selects
// stored plans under a Portfolio's floor (reselect) on a copy, which the
// cycle-profit guard makes equal to evaluating under the floor. Known
// approximations: sizes between the searched size and the Buy limit are not
// alternatives; dominance is judged before allocation caps, so a pruned plan
// could have won once capped; the walk is greedy over at most two plans per
// QGrid price, not globally optimal.
//
// joint-paths (reopens ADR-0001, refines ADR-0007): the shipped Score
// approximates a sequential trade from marginal legs (a conditional median
// buy time, a size-blind median first-touch sell delay charged even when
// nothing was bought, the sell ladder read at MEAN units acquired;
// Quote.sellLegHours records why). joint-paths prices each plan on paired
// historical paths (estimators.JointPaths) whose sell leg starts at its own
// buy's close or deadline with the units that buy acquired. JointExecution
// aggregates units, sold profit, Holding valuation and mean Slot time; Score
// is ProfitLower over SlotH, a sampling bound on joint profit at one size,
// never a relabelled Wilson bound. Price grid, size search, FullFlow and the
// liquidity check are unchanged (ADR-0008).
//
// # The cleaned-hourly sell fallback
//
// The sell leg (RoundTrip, SellFillCurve) reads raw 5-minute lookback unless
// it moves to the CLEANED hourly rollup (divergence #3, ADR-0005, ADR-0007):
// a sell window above LongSellWindowH (no shipped tier reaches it), or a
// 5-minute fit with fewer than RTMinConditioning conditioning buckets when
// hourly history exists. On the 5-minute slice a start needs a whole sell
// window of ask history after it, so a window of LookbackHours or more has no
// start. On the hourly rollup a window rounds half-to-even to whole hours,
// minimum 1 (15m and 30m score as 1h; 1.5h and 2.5h as 2h), over whatever
// hourly history the caller supplies. The buy leg stays on raw 5-minute
// buckets, except under joint-paths, which walks both legs on the chosen
// series, a forced divergence from Rule 3.
//
// # Two prefilter gates, not one
//
// Prefilter judges PERSISTENCE from a MarketStore: an item passes the
// multi-hour gate if it cleared the per-hour gates (volume, edge-flow, net
// margin) in at least PrefilterPassFraction of its hours with data. Fewer
// than PrefilterMinHistoryHours of history, or no store (`flip explain`,
// tests, a cold DB), falls back to the single-snapshot gate. PrefilterPath
// ("multi" or "1h") records which gate admitted an item; keep the gates
// separate, they answer different questions.
//
// The per-hour edge charges Tax as high*TaxRate. Quotes use exact Tax
// (internal/taxes: per unit, rounded down, exemptions, TaxMinPrice, cap);
// PrefilterShadows recounts under exact Tax for the shadow admission audit.
//
// # Sizing is conservative on purpose
//
// SizeQty sizes from a LOW quantile (VolumeQuantile ~ Q25) of
// recency-weighted per-bucket volume, matching the pessimistic Wilson-LCB
// fill probabilities. Zero flow is also the LIQUIDITY GATE (the `liquidity`
// check reads Quote.FullFlow, not the queue-share-capped Qty). Sizing on the
// raw buy limit was tried and surfaced barely-traded junk.
//
// # Named divergences from an earlier model
//
//   - #1: fill probabilities (TouchWithin, RoundTrip) score RAW buckets
//     (volume >= 1); price LEVELS use cleaned data. A cleaned series would
//     manufacture or erase touches.
//   - #3: sell windows above LongSellWindowH use the cleaned hourly rollup,
//     since the 5m grid rarely covers a multi-day trip without gaps.
//   - #6: AdviseHolding expresses SELL advice as an ask-side TouchWithin, not
//     a bespoke model with its own correlation parameter.
//
// # A truncation that fires on every run
//
// Prefilter truncates to MaxPrefilterItems by edge_flow descending. It MUST
// use sort.SliceStable with ties in input order: e2e compares surviving item
// IDs exactly, and this runs every scoring cycle.
package evaluate
