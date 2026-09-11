# Select buy and sell queue-share values

Status: BLOCKED ON NEW OBSERVATION DATA. Run this plan only after
`plans/done/2026_09_09-calibrate-observed-fill-curve.md` ships and the updated RuneLite plugin
has recorded enough live fill changes and five-minute snapshots. Until then, an
unattended agent must report the readiness evidence and stop without changing
strategy.

## Goal

Decide whether the live model supports one buy capture rate and one sell capture
rate across all configured horizons. If it does, select both values from the
operator observation ledger. If it does not, write a separate model-shape plan
instead of forcing one pair of constants onto incompatible horizons.

## Readiness gate

Run the corrected `calibrate-fill` audit for every distinct configured leg
horizon. Also test intermediate horizons that the raw observation ledger can
support. Report exact offers, bounded offers, observation gaps, item counts,
item-day cluster counts, zero-bias rate intervals, clustered 95% confidence
intervals, and bias at the live constants.

Do not proceed merely because the raw offer count is large. Proceed only when:

- both legs have observed outcomes across every live horizon;
- most useful horizons have exact or narrow quantity bounds rather than broad
  offline gaps;
- no result depends mainly on one item or one item-day;
- the confidence range is narrow enough to distinguish the current value from a
  practically different value;
- estimates tell the same story in two non-overlapping recent time windows;
- the corrected market-coverage and posting-bucket contracts apply to the
  whole analyzed population.

If the instrument does not yet print the concentration or split-window evidence
needed for this gate, add reporting only. Do not tune in the same commit.

## Decision rule

Use zero-bias rates from the observed population. Do not use the MAE minimum.
MAE rewards rates that clamp many completed offers at a predicted fill fraction
of 1.0.

Compare horizons separately for each leg:

- If one buy value fits every buy interval, and one sell value fits every sell
  interval, choose conservative values near those common regions.
- If the intervals disagree materially by horizon, keep the current constants
  and write a new plan for a horizon-dependent or nonlinear capture model.
- If buy and sell intervals overlap, do not claim the data proves a split. A
  split can still remain as a conservative policy, but label it as policy rather
  than measurement.

Also inspect item-level concentration. One-gp commodity queues and other
non-improvable prices can have capture rates unlike ordinary items. If they drive
the result, retain the operator blacklist and write a separate item/side capture
plan. Do not distort the global prior to fit those items.

## Strategy change and validation

If the evidence passes the gate, make one coherent change to
`estimators.BuyQueueShare` and/or `estimators.SellQueueShare`. Update frozen
fixtures deliberately, bump recommendation semantics, update `docs/model.md` and the
root queue-share documentation, and add a `tuning/CHANGELOG.md` entry with the
full evidence table.

Validate recommendation effects across every live tier. Use shortlist,
prefilter, and size diffs to show what moved. Do not cite the DB replay's realized
fill rate as validation: `SimulateFlip` uses the independent
`estimators.ReplayFillRate` and cannot identify live queue capture.

Run:

```sh
go test ./internal/...
go vet ./...
cd e2e && go test ./...
```

Then rerun the observed calibration report and record the chosen constants
against its rate and confidence intervals. The data estimate will not change
when a code constant changes; this last run records that the shipped constants
match the selected evidence.
