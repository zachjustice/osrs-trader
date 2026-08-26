// Package panel is the shared harness for offline strategy experiments.
// Nothing in the shipped `flip` command imports it, and nothing here may be
// imported by internal/evaluate.
//
// It answers one question repeatedly: if the strategy had ranked its
// candidates differently, what would have happened? To do that it rebuilds
// every journaled scoring moment from market.db, recomputes the control's
// quote, and derives what the market actually did next.
//
// Four invariants make the answers trustworthy, each enforced in code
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
//   - Labels from the canonical simulator. Outcomes come from
//     estimators.SimulateFlip, the same fill event evaluate, backtest and
//     grade all use, so "what we predicted" and "what we check it against"
//     cannot drift apart.
//   - A pinned end timestamp. Both databases are LIVE — a collector
//     appends 5m buckets and the web scheduler journals runs while an
//     analysis runs. Build and LoadTicks therefore require an explicit
//     end_ts. This is not fussiness: two unpinned builds an hour apart
//     moved a control result by 9% and flipped an experiment's primary
//     metric in two of three windows.
//
// A note on reading results, learned the same way. Report ABSOLUTE
// gp/slot-hr differences alongside percentages. A window where the control
// earns little turns a modest absolute gain into a huge percentage: across
// three real windows, averaging the percentages said +42% while averaging
// the absolute differences said +2.3%. ArmResult carries the absolute
// numbers so a report can always show both.
package panel
