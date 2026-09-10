# Charge a slot for the whole order, not for the first unit

Read `CLAUDE.md` first. Read `PLAN.md` section 2 for the model. Read
`plans/done/2026_08_25-time-to-fill.md` — this document is the design step that document
asked for, and it does not repeat the evidence gathered there.

## Terms

A slot is one Grand Exchange trade space. The operator has 8. Slots are the
bottleneck, not gold.

`qty` is the number of units the tool tells you to buy. `SizeQty` computes
it, in `internal/evaluate/sizing.go`.

`full_flow` is the tool's estimate of the units that trade at your price
over the buy window. `conservativeFlow` computes it, in the same file. It
is a low quantile (about Q25), so it is deliberately an underestimate.

`slot_hours` is the slot time the tool charges one suggestion. `quoteAt`
computes it, in `internal/evaluate/quote.go`.

`buy_wait_h` is the time the tool thinks the buy takes. It is
`TouchStats.WaitH`, in `internal/estimators/predict.go`. It measures the
time until the FIRST trade at your price.

## The problem, in one line

The tool sizes an order to consume the entire buy window, then charges it a
few minutes of slot time.

## The same thing, with the arithmetic

`SizeQty` sets `qty = QueueShare * full_flow` when neither the buy limit
nor the impact floor binds. `QueueShare` is 0.15. `full_flow` is the units
that trade at your price over the WHOLE buy window.

So the tool asks for 15% of a whole window of flow, and it expects to win
15% of what trades. Those two numbers are the same number. By construction,
the order is sized to take the full buy window to fill.

The tool then charges `pBuyLCB * buy_wait_h + (1 - pBuyLCB) * horizon`,
where `buy_wait_h` is the median time to the first trade. For a liquid item
that is minutes.

The error is not a rounding error. It is the difference between the first
unit and the last unit of an order sized to consume the window.

One correction, in the honest direction: `full_flow` is a Q25 estimate and
underestimates realized flow by roughly 2x (measured against `ge_offers`
and `market.db`, 2026-08). So a typical order really takes about half the
buy window, not all of it. That is still 20x to 50x the charged time for a
large order.

## Why fixing the time alone is not enough

Suppose the time becomes `slot_hours = A + B * qty`. The profit is already
`C * qty`. Then the score is `C * qty / (A + B * qty)`.

That function rises with `qty` and flattens. It never peaks. So the tool
would still answer "order more" to every question, just with diminishing
returns. There would still be no best order size.

The missing piece is on the money side. The tool assumes it buys every unit
it orders. It does not. Past some size you are ordering units the market
will not supply inside the window, and those units add nothing to profit
while the slot keeps running.

So the profit must saturate:

    expected units bought = E[ min(qty, units the market supplies) ]

That is concave in `qty` and flattens. Pair a flattening top with a rising
bottom and the score has a real peak. That peak is the best order size, and
the tool can compute it.

## The good news: the replay already does this

`SimulateFlip` accumulates `participation * volume` per touched bucket
until the order is filled, and returns `Bought`. The replay path already
knows about partial fills. The live path does not.

So this is not a new model. It is making the live path agree with the
simulator that grades it.

The package doc for `internal/estimators` says there is exactly ONE fill
walker, and that the predict estimators are a vectorized equivalent proven
equal to it by brute-force fixture tests. That rule is not an obstacle
here. It names the method: extend the vectorized estimator to answer the
quantity question, then pin it against `SimulateFlip` with a fixture test,
exactly as `TestTouchWithin` and `TestRoundTrip` already do. Do not add a
second loop that walks buckets on its own terms.

## The design

Two new quantities, both estimated over the same censor-safe start grid
`TouchStats` already builds, both recency-weighted the same way.

1. `E[bought | qty]` — the expected units acquired within the buy window
   when you order `qty`.
2. `t_fill(qty)` — the recency-weighted median time until that fill
   completes, or the full horizon when it does not.

Then:

    buy leg hours = pBuyLCB * t_fill(qty) + (1 - pBuyLCB) * horizon

and the profit uses `E[bought | qty]` where it currently uses `qty`.

`p_buy` keeps its present meaning: the chance the price is touched at all.
Do not fold the quantity question into it. Touching and filling are
different events and the check table should keep showing them separately.

## Phases

Each phase is separately testable. Do not collapse them.

**Phase 0 — measure, change nothing.** Produce the ratio of real fill time
to predicted `buy_wait_h`, grouped by order size, from `ge_offers` joined
to `market.db`. `plans/done/2026_08_25-time-to-fill.md` specifies this and its timestamp
hazards. Use terminal-state rows only. Drop rows that share a
`posted_at_ms` second with two or more others. Note that `market.db` has no
coverage from 2026-07-24 to 2026-08-05, so the usable window starts
2026-08-06. This number sizes the whole problem and is the baseline every
later phase is judged against.

**Phase 1 — one objective, in one place.** The experiment harness does not
call the shipped scoring formula. It re-implements it. There are four
copies of the objective now and they have already drifted apart. Carry the
`Quote` through `panel.Sample` so there is one formula again, and delete
`internal/experiment/statecorr` — a rejected experiment whose slot-hours
algebra Phase 4 would silently break. Do this before anything else: every
later phase is judged by this harness, and a harness that scores a strategy
nobody ships cannot judge anything. The section below spells it out.

**Phase 2 — `SlotHours` becomes a method.** Today it is a stored field on
`Quote`. `CapQuoteToBudget` scales `Qty` down on a copy and does not
recompute it, which is harmless now and silently wrong the moment the time
depends on `Qty`. Store the inputs instead (`pBuyLCB`, `pSellLCB`,
`effWait`, `effHold`, `FullFlow`) and compute `SlotHours()` on demand, the
same pattern `EProfit()` and `CycleProfit()` already use. No behaviour
change. This phase exists so the next two cannot introduce a stale-field
bug.

**Phase 3 — expected units bought.** Add the vectorized `E[bought | qty]`
estimator and its `SimulateFlip` parity fixture. Use it in `EProfit` and
`CycleProfit` in place of the bare `qty`. Behaviour changes here: thin
items stop being paid for units the market never supplies.

**Phase 4 — time depends on size.** Add `t_fill(qty)` and its parity
fixture. Use it in the buy leg. Behaviour changes again: large orders in
slow markets stop being under-charged.

**Phase 5 — choose the size.** Only now does `Score(qty)` have an interior
peak. Replace the `QueueShare` / `ImpactFreeUnits` formula in `SizeQty`
with a search over a `qty` grid, capped by the buy limit and the gold
budget, taking the argmax of `Score`. `ImpactFreeUnits` is deleted here,
not patched — the case it was hand-correcting is now computed. Whether
`QueueShare` survives as an input to the flow-capture rate, or disappears
into the estimator, is the open question below.

## Phase 1 in full: the harness scores a strategy nobody ships

`internal/evaluate` owns the objective. `Quote.EProfit()` divided by
`Quote.SlotHours` is `Quote.Score()`, and that is what the tool ranks by.

The experiment harness never calls it. It has its own copy:

    panel/validate.go:427
      net_unit * qty * p_buy_lcb * p_sell_lcb / slot_hours

That is the objective as it stood BEFORE the mark-out charge. The shipped
one now charges the stuck branch. So the control arm in the harness is not
the shipped strategy, and every comparison run through it is against a
strategy that no longer exists.

There are four copies in total:

1. `evaluate/types.go` — `Quote.Score()`. The real one.
2. `panel/validate.go:427` — `BaselineScore`. Stale.
3. `markout/markout.go:161` — its own copy, WITH the mark-out term.
4. `statecorr/correction.go:222` — another copy, without it.

Nothing drifted through carelessness. It drifted because there is no way
for it not to. `evaluate` changed and none of the three copies had any
reason to fail.

### The root cause

`panel.Sample` flattens `evaluate.Quote` into loose float fields — `Qty`,
`NetUnit`, `PBuyLCB`, `PSellLCB`, `SlotHours` — and then throws the `Quote`
away. Every consumer has to rebuild the formula by hand out of the pieces.

When `evaluate` changes, those fields still exist and still multiply
together. The compiler has nothing to complain about. The arithmetic just
quietly means something else.

The worst case is `statecorr/correction.go:208`. It needs the control's
effective hold time, which `Sample` did not keep, so it recovers the value
by inverting `quoteAt`'s slot-hours expression algebraically:

    hold = (slot_hours - buy_leg - (1 - p_sell) * sell_window) / p_sell

That inversion is hardcoded to the exact present shape of the formula.
Phase 4 changes that shape. This code will keep compiling and start
returning nonsense. The comment above it promises it is "built exactly as
evaluate.quoteAt builds it", and nothing checks that promise.

The value it works so hard to recover is `q.RT.HoldH`. It was on the Quote
the whole time.

### The fix

Carry the `Quote`. `panel` already imports `evaluate` — it calls
`evaluate.Evaluate` to build every sample — so this is allowed today and
needs no new dependency.

    type Sample struct {
        Quote evaluate.Quote
        ...
    }

    func BaselineScore(s Sample) float64 { return s.Quote.Score() }

Keep the flattened fields only where something genuinely needs a plain
number, and derive them from the Quote rather than storing them in
parallel. Delete the ones nothing reads.

### The rule that keeps it from happening again

**An arm perturbs the inputs. It does not re-implement the objective.**

An arm that wants different probabilities builds a `Quote` with different
probabilities and calls `Score()` on it. `statecorr` is exactly this shape
and should be written that way — which also deletes its algebra above.

An arm that wants a formula the `Quote` cannot express gets ONE named seam,
defined as the shipped `Score()` plus an explicit delta, so that a change
to the base cannot be missed. It does not get a free-hand copy of the
arithmetic. `markout` is this shape.

### The test that pins it

Add a test asserting `BaselineScore(sampleFrom(q)) == q.Score()` across a
spread of quotes, including ones with zero and negative expected profit.

This is the guard that was missing. It fails the moment the harness's
control stops being the shipped strategy, which is the only reason any of
this drifted in the first place.

### Delete `internal/experiment/statecorr`

Decided: delete the code. It is a closed, rejected experiment carrying a
slot-hours inversion that Phase 4 turns into silent garbage. Rewriting it
against the `Quote` is real work for a result nobody will revisit.

**Keep the writing. Delete the code.** `plans/done/2026_08_25-state-correction.md`,
`plans/done/2026_08_25-state-correction-log.md` and the `2026-08-24` entry in
`tuning/CHANGELOG.md` are the evidence record for a rejected hypothesis.
They are the reason nobody re-runs it. The Go package is the only part that
can rot.

Nothing outside the package imports it — only its own test file — so the
deletion is clean.

What goes:

    internal/experiment/statecorr/          (6 files, ~1,070 lines)

What goes with it, and is easy to miss:

- `panel.WaitOrHorizon` (`panel/validate.go:406`). `statecorr` is its only
  caller. It becomes dead exported code the moment the package is gone.
- The env var names in `panel/support.go`. The shared harness gates on
  `STATECORR_OUT` and `STATECORR_END_TS` — named after the experiment being
  deleted, and already used by `markout`, which has nothing to do with
  state correction. Rename them to `PANEL_OUT` and `PANEL_END_TS`, and
  update `ErrNotConfigured`'s message and the comment above the block.
- The callers of that rename: `markout/driver_test.go` reads them through
  `panel.Env()`, so it needs no change, but confirm nothing else reads the
  raw strings.

Documentation to correct rather than delete, since it now names things that
do not exist:

- `plans/done/2026_08_25-state-correction-log.md:131` — says the drivers are gated on
  `STATECORR_OUT`. Add a line recording that the harness was deleted, on
  what date, and that the env vars were renamed. Do not rewrite the
  findings.
- `tuning/CHANGELOG.md:214` — same. Append to the existing entry; do not
  edit the result it reports.

Verify with `go vet ./...` and `go test ./internal/...`, then re-run the
`markout` driver against a pinned `end_ts` to confirm the harness still
produces the numbers `plans/done/2026_08_25-markout-charge-log.md` recorded. That last step
is the real check: it proves the rename and the `BaselineScore` change did
not move a result that was already settled.

Note the ordering trap. `BaselineScore` changes in this same phase, so the
`markout` re-run will NOT reproduce its old control — the control now
carries the mark-out charge that shipped after that experiment ran. Expect
the control to move, and record the new numbers. What must not move is the
arm-versus-control *conclusion*.

## The invariant this breaks

`Quote.EProfit`'s doc comment records that `Allocate` and
`CapQuoteToBudget` rely on `EProfit` being exactly linear in `Qty` and
`SlotHours` being `Qty`-independent, so scaling `Qty` scales `Score`
proportionally.

Phases 3 through 5 break both halves of that on purpose. Scaling `Qty` down
to a budget will no longer scale `Score` proportionally, because a smaller
order fills faster and buys a larger fraction of what it asked for.

That is not a side effect to absorb quietly. Update the doc comment,
update `CapQuoteToBudget` to re-derive rather than scale, and add a test
that a budget-capped quote's `Score` is recomputed rather than assumed.

## Measure before you change it

Phase 0 is not optional. The current `flip grade` calibration cannot see
this defect: `CalibrationSummarize` compares a predicted buy wait against a
realized buy wait, and BOTH are times to the first touch. That comparison
will look correct while the slot sits busy. Do not read a good buy-wait
calibration as evidence the slot cost is right.

## What not to do

Do not raise `QueueShare` to compensate, and do not cut `qty` to
compensate. Either one hides a timing error inside the sizing step. The
size would then be wrong for its own purpose and the timing error would
still be there.

Do not shorten the buy window to make orders fill "on time". The window is
an operator deadline, not an estimate.

Do not fix the sell leg in the same change. `expected_hold_h` measures the
gap from the first buy trade to the first sell trade and carries the
identical defect by construction. It is real and it is next. Two legs at
once makes the result unattributable.

## Constraints

Do not add a key to `internal/config`. Named constants live in the package
that owns them.

Keep every computation auditable through `flip explain`. Phase 5 in
particular must be able to show why it chose the size it chose.

Update `e2e/` in the same change. The goldens move in phases 3, 4 and 5.

Bump `cliSemantics` in `cmd/flip/common.go`. It is 9 in the working tree.
Both the columns and the candidate population change.

Add an entry to `tuning/CHANGELOG.md` per phase that ships: trigger,
change, evidence, before and after numbers.

## Validate it the way the last two experiments were validated

Use `internal/experiment/panel` with a pinned `end_ts`, three disjoint
windows, and absolute gp/slot-hr differences reported beside percentages.

Phase 1 is what makes that harness trustworthy. Do not run a panel
comparison for any later phase until it is done.

`realizedSlotHours` in that harness already charges the buy leg to the
actual fill and frees an unfilled buy at the horizon. It is a measurement
of what happened, so it does not need to change for this work — which also
means it is an honest measuring stick for it.

## Open questions

Does `QueueShare` survive Phase 5? The capture rate has to come from
somewhere. It may stay a named constant feeding the estimator, or the
estimator may be able to read the operator's realized capture out of
`ge_offers` per item. Decide with data, in Phase 5, not now.

What happens when the buy limit binds hard? For a high-volume item the
limit caps `qty` far below anything flow-related, so `t_fill` is short and
this whole correction is small. Confirm that, because it means the change
is concentrated in thin and mid-volume items and should be reported that
way.

Is the flat `horizon/2` the semantics 7 to 8 change removed actually closer
to the truth for large orders than the first-touch estimate that replaced
it? The arithmetic above suggests it might be. If so, say so in the
CHANGELOG — that entry currently reads as an unqualified improvement.
