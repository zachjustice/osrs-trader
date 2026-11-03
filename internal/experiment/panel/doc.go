// Package panel is the shared harness for offline strategy experiments.
// Nothing in the shipped `flip` command imports it, and nothing here may be
// imported by internal/evaluate.
//
// It answers two kinds of question, and keeps them apart.
//
// Portfolio economics -- what an arm would have earned: gp/slot-hr, sold
// profit, GP per cycle, drawdown, and every arm-versus-control difference in
// them -- come only from the canonical DB replay, through
// PortfolioComparison (portfolio.go). An arm there is an evaluate.Experiment
// that the replay runs on its own causal population, with persistent gold,
// Slots and Holdings, the revisit policy, production's eligibility and
// allocation, and the replay's versioned economics. The panel computes none
// of those figures itself; it reads them off backtest.Result.
//
// Conditional item diagnostics -- what the strategy predicted for one
// candidate and what the market then did to that candidate alone -- come
// from the panel's own samples: probability calibration error, the state
// features and rank shift (diagnostics.go). To build those it rebuilds every
// journaled scoring moment from market.db, recomputes the control's quote,
// and derives each quote's own labelled outcome. Every output labels them
// ConditionalLabel, because a sum of candidates' labels is not a Portfolio.
//
// Six invariants make the answers trustworthy, each enforced in code
// rather than by convention:
//
//   - No lookahead. Features are computed from buckets strictly at or
//     before the quote timestamp; the extractor slices the series BEFORE
//     handing it to any feature function, so a feature physically cannot
//     see the future it is asked to predict.
//   - One baseline meaning. The control's probabilities are RECOMPUTED by
//     calling evaluate.Evaluate at each historical tick, never read from
//     journal.db's stored p_buy/p_sell. Those columns span semantics 1
//     through 8 and do not mean the same thing across that range.
//   - One objective. Sample carries the whole evaluate.Quote, and
//     BaselineScore is a call to its Score() method — the harness's control
//     IS the shipped strategy rather than resembling it. An arm perturbs
//     the inputs and calls Score() on the perturbed Quote; an arm whose
//     formula a Quote cannot express gets exactly one seam,
//     ScoreWithPerUnitDelta, defined as the shipped score plus an explicit
//     delta. No arm gets a free-hand copy of the arithmetic. This rule is
//     not fastidiousness: the harness once carried four copies of the
//     objective and they had already drifted apart, so every comparison run
//     through it was against a strategy that no longer existed.
//   - Labels from the canonical simulator. Outcomes come from
//     estimators.SimulateFlip, the same fill event evaluate, backtest and
//     grade all use, so "what we predicted" and "what we check it against"
//     cannot drift apart.
//   - One Portfolio. No result here resets gold or Slots between decisions
//     or divides its own profit by its own slot time. The panel once ran a
//     per-tick deployment of its own, and its gp/slot-hr meant something
//     different from the replay's; a second meaning of one number is the
//     drift the invariants above exist to prevent.
//   - A pinned outcome boundary. Both databases are LIVE — a collector
//     appends 5m buckets and the web scheduler journals Recommendations while an
//     analysis runs. LoadTicks filters ticks by outcome window closure, so
//     both endTS and outcomeSpanH (the outcome window width in hours) must be
//     pinned. These are facts about the COMPARISON, not the configuration
//     being compared: a parameter sweep passes the widest arm's span for every
//     arm so all arms share one tick set; a single-configuration caller passes
//     its own. This is not fussiness: two unpinned builds an hour apart moved
//     a control result by 9% and flipped an experiment's primary metric in
//     two of three windows.
//
// A note on reading results, learned the same way. Report ABSOLUTE
// gp/slot-hr differences alongside percentages. A window where the control
// earns little turns a modest absolute gain into a huge percentage: across
// three real windows, averaging the percentages said +42% while averaging
// the absolute differences said +2.3%. PortfolioDiff carries both, and
// RenderPortfolio prints both.
package panel
