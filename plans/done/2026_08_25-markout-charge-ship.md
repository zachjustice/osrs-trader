# Shipping the mark-out charge

Integration plan for the change validated in `plans/done/2026_08_25-markout-charge.md` /
`plans/done/2026_08_25-markout-charge-log.md`. Review package:
`review/2026-08-25-fill-model-experiments/`.

Ships experiment 2 (mark-out charge, **arm A flat**) alone. Experiment 1
(state correction) failed its pre-registered criteria and is **not** part
of this change — see "Why not both" at the end.

## The change

`evaluate.Quote.EProfit` currently scores the stuck branch — buy filled,
sell did not — at zero:

    net * qty * p_buy_lcb * p_sell_lcb

It becomes:

    qty * p_buy_lcb * [ p_sell_lcb * net_unit
                      + (1 - p_sell_lcb) * mark_per_unit ]

with `mark_per_unit = StuckMarkoutFrac * buy`, negative. `SlotHours` is
NOT touched: the stuck branch already pays for its time there, and this
change adds the missing money, not a re-timing of the leg.

`StuckMarkoutFrac = -0.0245`, a named constant in `internal/evaluate`, per
the "Config surface" rule in CLAUDE.md — never an operator knob. The value
is the median stuck mark-out. It was fitted independently on all three
training splits and came out −0.0245 / −0.0248 / −0.0246, so a single
constant is not a simplification of a varying quantity; the quantity is
flat. Arm B (per-liquidity-quintile) was also validated and lost to arm A
in all three windows, so no fitting machinery ships.

## Scope hazard: the charge propagates further live than it did in the panel

This is the part of the integration the experiment did not test, and it is
the reason this plan exists rather than a one-line diff.

The panel scored **one already-chosen quote per candidate** — the
baseline's selected `q`, with its `Buy`, `Sell` and `PSellLCB` fixed. The
arms could only reorder that fixed set. In the live engine `Score()` and
`CycleProfit` feed three more decisions:

| site | effect | tested? |
| --- | --- | --- |
| `quote.go:206` best-`q` selection | picks a **different q on the grid** | **no** |
| `types.go:82` `CycleProfit` → `min_profit` gate (`quote.go:268`) | changes the **admit set** | **no** |
| `allocate.go:67` post-budget-cap `CycleProfit` re-check | drops more scaled-down quotes | **no** |
| `allocate.go:128` ranking | reorders the shortlist | **yes** |

Decision: **apply the charge at all four sites**, i.e. in both `EProfit`
and `CycleProfit`, as `plans/done/2026_08_25-markout-charge.md` pre-registered.

Reasoning. Charging one and not the other would mean the `min_profit` gate
judges an uncharged profit while the ranking spends a charged one — the
same "a leg is never charged at one probability and paid at another"
defect the `quoteAt` doc comment exists to prevent. Both untested effects
are also conservative in direction: a stricter gate admits fewer items, and
a charged grid search prefers wider spreads (higher `p_sell`), which is
precisely the intended behaviour.

But conservative-and-untested is still untested. Step 5 measures both
population changes explicitly so they land as a visible number in the
CHANGELOG rather than as a silent side effect.

## Steps

### 1. The constant and the term — `internal/evaluate`

- Add `StuckMarkoutFrac = -0.0245` to the package's named constants, with
  a doc comment carrying: what it is (median realized mark-out on stuck
  positions), where it came from (the three training splits), the
  one-sidedness that motivates it (median −2.33%, p90 exactly +0.00% —
  adverse selection, not noise), and the fact that it is deliberately
  applied against `p_sell_lcb` rather than `p_sell`, which makes the charge
  larger when evidence is thin.
- Add an unexported `markPerUnit()` helper on `Quote` so `EProfit` and
  `CycleProfit` cannot drift apart.
- Rewrite both `EProfit` (`types.go:72`) and `CycleProfit` (`types.go:82`)
  in terms of it. Update both doc comments — they currently state the old
  expression verbatim.
- Verify the linearity invariant `allocate.go:106` relies on still holds:
  both terms carry the `qty` factor, so `EProfit` remains linear in `Qty`
  and `SlotHours` stays `Qty`-independent. It holds; say so in the comment
  rather than leaving a reader to re-derive it.

Note that `EProfit` and `Score` can now be **negative**, which they could
not be before. `Score()` is only ever compared (`quote.go:206`,
`allocate.go:128`), and `CycleProfit` only ever compared against
`MinProfitPerSlot`, so nothing breaks — but check the display paths
(`run.go:153`, `explain.go:145`, `shortlist.go`) render a negative
sensibly rather than mangling the column.

### 2. Surface it in `flip explain`

CLAUDE.md's rule: every strategy computation stays auditable through
`flip explain`. Split the expected-profit line into its two branches, so
the check table shows the completed branch, the stuck branch, and the
mark-out fraction applied. Add the same fields to the `--json` shape
(`explain.go:38`).

### 3. Bump semantics 8 → 9

`cmd/flip/common.go:43`, following the format of the 6→7 and 7→8 comments
already there. The meaning of journaled `e_profit` and `score` changes, and
the candidate population changes too (the `min_profit` gate tightens), so
these rows must grade in their own stratum. Both reasons go in the comment.

### 4. Tests

- Unit tests in `internal/evaluate` for the new term: charge of zero
  reproduces the old expression exactly (the regression guard), a stuck
  branch reduces `EProfit`, `EProfit` stays linear in `Qty`, and
  `CycleProfit` and `EProfit` agree on the same charge fraction.
- `go test ./internal/...` — expect the fixture-pinned parity tests to be
  unaffected (nothing upstream of `Quote` changes), and any test asserting
  a literal `EProfit`/`Score` to need updating. Those updates are the
  intended visible diff, not drift.
- `go vet ./...`.

### 5. Re-baseline `e2e/` and measure the two untested population changes

- `cd e2e && go test ./...` first, to see what moves.
- `e2e/testdata/golden/run_shortlist.json` and `run_shortlist_seeded.json`
  need re-baselining per `e2e/README.md`. Re-baseline deliberately and
  eyeball the diff — a reordered shortlist is expected, a vanished column
  is not.
- Run `/ab-compare` and record, as first-class numbers:
  - the shortlist diff (expected: thin/low-`p_sell` items demoted),
  - **the prefilter/admit-set delta** — how many items the tightened
    `min_profit` gate now drops (untested effect #2),
  - **how often the selected `q` changes** on the grid (untested effect
    #1). If this is large, say so; it means the live change is doing more
    than the experiment measured.
  - backtest fill-rate via `bin/flip backtest --source db`.

### 6. Documentation

- `tuning/CHANGELOG.md`: the 2026-08-25 entry currently reads "Change:
  **none yet.** ... `internal/evaluate` is untouched." Add a new dated
  entry for the integration rather than editing that one — it is an
  accurate record of the state it described.
  Include: the three windows' absolute deltas (+910 / +3,977 / +1,332
  gp/slot-hr, mean +2,073), that arm A beat arm C (−248 mean) which is what
  keeps this from being a rediscovery of "avoid thin items", the mechanism
  evidence (stuck share fell 6.6→4.1%, 9.6→7.2%, 24.5→20.1%), **and the
  two caveats below**.
- `CLAUDE.md`: the "Minimum profit" bullet under Architecture describes
  `min_profit_per_slot` as gating a full-cycle profit. That profit now
  carries a charge; update the bullet.
- `plans/done/2026_08_25-markout-charge-log.md`: append the ship decision and the date.

## Caveats to record with the change, not after it

Both are in the evidence and belong in the CHANGELOG entry, because the
next person reading it will otherwise over-trust the result:

1. **Three windows is three observations, not 31,292.** Every paired
   bootstrap CI includes zero: window 1 [−144, +2652], window 2 [−577,
   +8346], window 3 [−1768, +4369]. The direction is consistent across all
   three; the magnitude is not established. Total out-of-sample time is
   ~21 hours, all of it 2026-08-23/24.
2. **The charge is under-sized at its own measured value, and must not be
   inflated to compensate.** `markout-calibration.txt`: charged P(stuck)
   0.118 against an actual 0.151 (1.27×), charged mark loss 1.14× short.
   The gap is not in the mark-out fraction — it is `p_sell_lcb` being
   overconfident. The sensitivity sweep shows larger charges (−10%, −20%)
   scoring better still, which is the tempting wrong move: it would be
   patching the wrong term with a parameter that has no measurement behind
   it. Ship −0.0245, the value that was actually measured.

Also note for the reader: window 3's drawdown got 2.4× worse
(267k → 638k) while its P&L rose. The pre-registered criterion allowed
this (drawdown no worse in 2 of 3), but it is the one number to watch.

## Validation gates before merge

- [ ] `go vet ./...` clean
- [ ] `go test ./internal/...` passes
- [ ] `cd e2e && go test ./...` passes against re-baselined goldens
- [ ] `/ab-compare` run, with admit-set delta and q-selection change recorded
- [ ] `bin/flip explain` shows both branches of the expected profit
- [ ] `bin/flip backtest --source db` run and its numbers in the CHANGELOG

## After shipping

The point of the semantics bump is that this becomes checkable. Once
enough semantics-9 runs have accumulated and `flip collect` covers their
outcome windows, `flip grade` gives the real answer the three windows
could not: does the stuck share actually fall in live trading, and does
realized gp/slot-hr actually rise. Until that exists, this change is
supported by 21 hours of simulated fills.

**Rollback** is one constant to zero — `StuckMarkoutFrac = 0` reproduces
the old expression exactly, which is what the unit test in step 4 pins.
A real revert should also drop the semantics stratum back, so bad
semantics-9 rows are not graded as if they meant something.

## Why not both

Experiment 1 failed its pre-registered criteria: it needed ≥+5%
gp/slot-hr in at least two disjoint windows and delivered −8.7% / −3.1% /
+137.5%. Its calibration result is real and valuable — predicted
P(sell|buy) 81% against a realized 59% is the model's largest single
error — but it did not convert into better selection, and its ablation
swung +3.3% / −10.4% / −107.3% across three adjacent windows, which is not
a stable effect to put in the live scoring path.

The two also **interact**, which is the specific reason not to ship them
together. The mark-out charge is weighted by `(1 - p_sell_lcb)` —
precisely the term experiment 1 rewrites. The charge was fitted and
validated against the control's probabilities; change those and the charge
lands on a different base. The combination was never measured. Both bump
`semantics`, so shipping them at once would also make the resulting
stratum unattributable to either change.

Correct order: ship the charge, accumulate graded semantics-9 runs, then
re-run experiment 1's harness against that new baseline. The
overconfidence finding is worth returning to, and may pay more once the
stuck branch is priced — honest sell odds start mattering to the objective
in a way they did not before.
