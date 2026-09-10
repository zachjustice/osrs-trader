# The backtest gives the sell window away for free — implementation log

Evidence record for `plans/done/2026_08_30-sweep-slot-accounting.md`. Baselines were
captured BEFORE any code changed, since validations 2 and 4 are before/after
comparisons and a baseline measured on the changed tree proves nothing.

---

## Baselines, captured at 05b6bbc (clean tree)

Binary built from HEAD to a scratch path so later rebuilds cannot overwrite
it. `data/market.db` covers 1785972300 → 1788117300 (595.8h of 5m buckets).

### Backtest (validation 2)

    flip backtest --source db --end-ts 1788110100 --start-ts 1787500000 --json

The default tier is 30 minutes, so this baseline runs at `H = S = 0.25h`.

| field | value |
| --- | --- |
| `start_ts` | 1787500500 |
| `end_ts` | 1788108000 |
| `step_hours` | 0.25 |
| `last_decision_ts` | 1788108300 |
| `universe_size` | 75 |
| `Cycles` | 676 |
| `GPPerCycle` | 7480.210059171598 |
| `GPPerHour` | 29920.840236686392 |
| `ProfitableFrac` | 0.7396449704142012 |
| `Total` | 5056622 |
| `MaxDrawdown` | 390537 |
| `PredBuyTouch` / `RealBuyTouch` | 0.8515060945628177 / 0.743059437302031 |
| `MeanBuyFrac` | 0.3491013449522322 |
| `PredSellTouch` / `RealSellTouch` | 0.9605350355292431 / 0.7620361083249749 |
| `MeanSellFrac` | 0.6415269470483644 |
| `MaxWindowTS` | 1788109800 |
| `len(Items)` | 64 |

Full JSON kept in the session scratchpad as `backtest-baseline.json`; the
no-op check is a diff of the whole document minus the two new fields.

### Panel (validation 4)

`PANEL_END_TS=1788110100`, panel built once (36s, 60452 samples / 10439
tradable / 1038 ticks) and REUSED for the after-run: `panel.gob` is built
from `SimulateFlip` outcomes, which Phase 1 and Phase 3 do not touch, so
holding the dataset fixed isolates the change to the slot-hours rule.

`TestControlBaseline` — the numbers `realizedSlotHours` feeds directly:

| window | trades | gp/slot-hr | P&L | drawdown | stuck% | sellfill% |
| --- | --- | --- | --- | --- | --- | --- |
| window-1 | 799 | 1296 | 376827 | 258967 | 23.7% | 76.3% |
| window-2 | 1171 | 7540 | 3185142 | 183154 | 13.1% | 86.9% |
| window-3 | 1496 | 5692 | 3093407 | 356699 | 18.4% | 81.6% |

`TestSegmentDiagnosis` — `arm.SlotHours` / `arm.GPPerSlotH` per segment:

| segment | trades | P&L | slot-h | gp/slot-hr |
| --- | --- | --- | --- | --- |
| high-volume / low-margin | 2856 | 254743 | 1044.0 | 244.0 |
| low-volume / high-margin | 3204 | 3362697 | 1088.5 | 3089.3 |
| all candidates | 7447 | 12278445 | 2714.6 | 4523.1 |

`TestThinExclusion` control arms: 1296.3 / 7540.0 / 5691.8 gp/slot-hr across
the three windows. Every one of these numbers must be unchanged after
Phase 3.

---

## What shipped

### Phase 1 — the rule, in `internal/estimators`

`internal/estimators/simulate.go:186` and `:216`, sitting between
`SimulateFlip` and the span/presence helpers:

    func RealizedSlotHours(buyTouched, buyComplete bool, tBuyH float64,
        sellComplete bool, holdH float64, horizonH, sellWindowH float64) float64
    func (o Outcome) RealizedSlotHours(t0 float64, qty int,
        horizonH, sellWindowH float64) float64

Both signatures as the plan specified. `internal/estimators/realized_slot_hours_test.go`
pins the rule: 3 buy states x 2 sell states, plus the `qty == 0` and
`Bought == 0` guards, on both the pure function and the `Outcome` method.
Every leg value the rule must NOT read is passed as NaN, so a collapsed
branch fails as NaN rather than as a plausible number.

Three places the plan's spec was thinner than the code (all reported by the
implementing agent, all resolved by strengthening rather than by changing
behavior):

1. **`sellComplete` needs a third conjunct.** The plan wrote it as
   `o.Bought > 0 && o.Sold >= o.Bought`. Panel's actual predicate also
   requires `s.YSell` and a non-NaN `HoldH`, and `panel/dataset.go:428`
   assigns `HoldH` only when the sell side touched. For outcomes
   `SimulateFlip` really produces the extra terms are implied — `Sold > 0`
   can only happen inside the `sellTouchIdx != nil` branch — so the two are
   equivalent on real data. They are NOT equivalent for a hand-built
   `Outcome`: `Bought > 0, Sold >= Bought, HoldH == nil` would dereference
   nil. Shipped as `o.HoldH != nil && o.Bought > 0 && o.Sold >= o.Bought`.
2. **`buyComplete` needs `buyTouched`.** Nothing in the parameter list stops
   a caller passing `buyTouched=false, buyComplete=true`. The pure function
   gates on `buyTouched && buyComplete`, so an inconsistent input still
   yields row 1 of the table rather than a bogus `tBuyH`.
3. The plan wrote `tBuyH`'s derivation two ways (`*o.BuyTouchTS - t0` in
   prose, `int64(t0)` in the signature block). Shipped as
   `float64(*o.BuyTouchTS-int64(t0))/3600.0`; identical for the integral
   `t0` every caller passes.

### Phase 2 — charged in the replay

`internal/backtest/replay.go` accumulates one `totalSlotH` across every
cycle, charged per candidate immediately after `SimulateFlip` returns:

    slotH := outcome.RealizedSlotHours(float64(t0), qty,
        cfg.HorizonHours, cfg.SellWindowHours)
    totalSlotH += slotH

`Result` gains `SlotHours` / `GPPerSlotH` (tagged `slot_hours` /
`gp_per_slot_h`, following the snake_case convention the recently-added
`step_hours` / `last_decision_ts` / `universe_size` established, rather than
the bare Go names the older fields still serialize under). `GPPerSlotH` is
guarded on a positive denominator. The diff is additive only: the grid, the
selection loop, `applyPnL` and `cyclePnls` are untouched.

`cmd/flip/backtest.go` extends the existing summary line:

    Cycles: 676   GP/cycle: 7,480   GP/hour: 29,920   gp/slot-hr: 2,631

`e2e/cli_backtest_test.go` unmarshals into a local struct with a smaller
explicit field set, so the two new JSON keys are silently ignored — the
plan's "adding fields is safe" claim was confirmed by running the suite, not
assumed.

### Phase 3 — `panel` repointed, verified byte-identical

`internal/experiment/panel/validate.go:127` is now a pass-through onto
`estimators.RealizedSlotHours`, carrying only the Sample→rule mapping:

    func realizedSlotHours(s Sample, horizonH, sellWindowH float64) float64 {
        return estimators.RealizedSlotHours(
            s.YBuy,
            !math.IsNaN(s.TBuyH) && !math.IsNaN(s.BuyFrac) && s.BuyFrac >= 1,
            s.TBuyH,
            s.YSell && !math.IsNaN(s.HoldH) && !math.IsNaN(s.SellFrac) && s.SellFrac >= 1,
            s.HoldH,
            horizonH, sellWindowH)
    }

The old buy predicate's leading `s.YBuy &&` is dropped because
`estimators.RealizedSlotHours` already gates the buy leg on
`buyTouched && buyComplete`. The two `!IsNaN` fraction guards are strictly
redundant (`NaN >= 1` is already false) but were kept so the predicate stays
readable against `dataset.go:84-85`'s "NaN when Qty == 0 / Bought == 0"
contract.

**Validation 4 passed exactly.** The three artefact files
(`control_baseline.txt`, `segments.txt`, `exclusion.txt`) are byte-identical
before and after, and a second independent re-run after the doc-comment
edits below differed only in Go's reported test durations. Every number in
the Baselines section above came back unchanged.

The doc comment was split rather than trimmed: panel keeps the HISTORICAL
evidence (why the deadline and not the first trade, the sizing-flatters-the-fix
argument, the `sell-leg-fill-log.md` baseline-ordering warning), estimators
keeps the PROPERTIES of the rule (the three-state table, lower-bound status,
the middle-row over-charge). Neither is duplicated.

One correction applied afterwards: the new paragraph initially said the rule
"was copied here and in internal/backtest independently, and the copies were
already drifting". That is not what happened — `internal/backtest` never had
a copy, it had no slot accounting at all, which is this plan's entire
premise. Rewritten to say so, and to name the surviving third copy in
`segment_test.go` explicitly.

---

## Validations

### Validation 1 — suites unchanged

`go vet ./...` clean. `go test ./internal/...` green. `cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...` green.

### Validation 2 — the backtest no-op: PASSED

Post-change run, same command and same pins as the baseline above. Diffing
the two JSON documents:

- Keys added: exactly `slot_hours` and `gp_per_slot_h`.
- Pre-existing keys changed: **none**. Every field is bit-identical,
  including the 64-element `Items` list, `GPPerHour` to its last digit
  (29920.840236686392) and `Total` (5056622).

New values on that run: `slot_hours` 1921.333333333309, `gp_per_slot_h`
2631.8296321998946.

### Validation 3 — the rule is pinned by a unit test

`internal/estimators/realized_slot_hours_test.go`, described under Phase 1.
Runs in an ordinary `go test ./internal/...`.

### Validation 4 — the panel no-op: PASSED

Byte-identical artefacts, twice (see Phase 3).

### Validation 5 — the sell-window sweep: MIXED, and the honest reading matters

Driven by `internal/backtest/sweep_sellwindow_test.go`, a new env-gated
driver (`SWEEP_SLOT_OUT`) in `package backtest`. It skips in an ordinary
`go test ./internal/...`, following `internal/experiment/panel`'s
`ErrNotConfigured` convention, so it never opens the operator's databases
unasked. `H = 1h` fixed, `S in {0.5, 1, 2, 4}`, all four arms pinned to
`start_ts=1787500000 end_ts=1788110100 last_decision_ts=1788092100`,
`top_n=75`. 247s for four arms.

Every arm agreed on `StartTS`, `LastDecisionTS` and `UniverseSize = 75`, and
because `H` is pinned the grid is literally identical — same `StepHours`,
same `EndTS`, same 164 cycles. No arm refused the pinned cap. This is as
clean a comparison as this harness can produce.

|   S | cycles |    total | gp/hour | slot_h | gp/slot-hr | buyFrac | sellTouch | sellFrac |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 0.5 | 164 |  8711128 |  53117 |  987.3 |  8822.9 | 0.726 | 0.853 | 0.694 |
|   1 | 164 | 12614172 |  76916 | 1007.3 | 12523.4 | 0.726 | 0.910 | 0.821 |
|   2 | 164 | 15869917 |  96768 | 1227.0 | 12933.9 | 0.692 | 0.927 | 0.873 |
|   4 | 164 | 19401963 | 118305 | 1481.9 | 13092.5 | 0.645 | 0.960 | 0.934 |

**On the literal acceptance criterion this is a NEGATIVE result.** Both
metrics rank the arms `4 > 2 > 1 > 0.5`. Not one arm moves a rank position.
The plan asked whether `GPPerHour` and `GPPerSlotH` order the arms
differently; on this span they do not.

**The magnitudes are a different story, and they are where the effect is.**
Step over step:

| step | gp/hour | gp/slot-hr |
| --- | --- | --- |
| S 0.5 -> 1 | +44.8% | +41.9% |
| S 1 -> 2 | +25.8% | **+3.3%** |
| S 2 -> 4 | +22.3% | **+1.2%** |
| S 0.5 -> 4 | +122.7% | +48.4% |

`gp/hour` climbs geometrically across the whole sweep. `gp/slot-hr` climbs
once, hard, from 0.5 to 1 — and then goes nearly flat. Beyond `S = 1`,
roughly 95% of the apparent gain is bought with slot time the old
denominator does not charge. The free option is real and the new
denominator does absorb it; it is just not strong enough on this span to
invert an ordering.

The mechanism is visible and internally consistent: `RealSellTouch` rises
0.853 -> 0.960 and `MeanSellFrac` 0.694 -> 0.934 as `S` grows — exactly the
extra chances a longer sell window buys — while `SlotHours` rises
987 -> 1482, which is the charge for them.

**Verdict: ship the metric.** The plan's stated escape hatch ("if both climb
monotonically... say so rather than shipping a metric nobody needed") was
written expecting the rank test to be decisive. It was not, but the metric
still changes the CONCLUSION a sweep reaches from this data — from "longer
is monotonically much better, keep extending" to "S = 1 captures nearly all
of it" — which is the decision the number exists to inform. Note also that
this sweep pins `H`, which is the case most FAVOURABLE to `GPPerHour`: with
a fixed buy window `GPPerHour` is just `GPPerCycle / H`, and the
cross-horizon comparability that is `GPPerSlotH`'s actual headline claim is
not exercised here at all.

**Caveat, and it is a real one.** `MeanBuyFrac` falls 0.726 -> 0.645 as `S`
grows: `S` feeds back into order sizing through `Quote.sellLegHours` and
`RoundTrip`, so the long-`S` arms order larger and acquire a smaller
fraction of what they ask for. An opposite-sign effect is therefore still
inside these numbers. `gp/slot-hr` is a FAIRER DENOMINATOR, not a
controlled experiment, and this sweep does not isolate the free option
cleanly. It was never going to — that is (B), the persistent-portfolio
simulator, and it remains out of scope.

Raw output: scratchpad `sweep-slot/raw-output.txt`.

---

## The overlap, quantified

`GPPerHour / GPPerSlotH` on the pinned run is **11.37**, which is
`SlotHours / (Cycles x StepHours)` — the replay's mean number of
CONCURRENTLY occupied slots. The config says `n_slots: 8`.

This is the plan's "overlapping cycles double-count capacity" risk, now
measured rather than asserted. At `H = S = 0.25h` a trade can still be open
two cycles after it started, so the deployed slot count can reach roughly
2x the configured 8; the realized figure is 1.42x. It confirms the warning
in the plan's non-goals: `SlotHours` is a sum over deployed trades and is
NOT a wall-clock quantity. Reading 11.37 as "the operator has 11 slots"
would be wrong; reading it as "this replay deploys 42% more slot-time than
a persistent-portfolio simulator would let it" is right, and that is
option (B), still out of scope.

Mean realized occupancy per deployed trade was 0.358 slot-hours across 5367
selections, against a per-trade ceiling of `H + S = 0.5h`.

---

## Findings

### 1. Validation 5 is not expressible through the CLI (found before implementing)

The plan asked for `H = 1h` fixed with `S ∈ {0.5, 1, 2, 4}`. There is no
operator route to that: `config.tierWindows` (`internal/config/config.go:384`)
returns `h, h`, so a tier of T minutes is a T/120-hour buy window and a
T/120-hour sell window and `--horizon` moves both together. The former
`horizon_hours` / `sell_window_hours` keys are in `RemovedKeys`, so a
hand-written config.yaml is refused as well.

Sweeping the shipped tiers instead ({30, 60, 240, 480}) would vary `S` and
`H` together, moving the decision-grid step and the `GPPerHour` denominator
at the same time — which is precisely the confound validation 5 exists to
isolate. The plan was amended to drive the sweep in process against
`replayWithStart`, behind the same env-gate convention
`internal/experiment/panel` uses, so an ordinary `go test ./internal/...`
never opens the operator's databases.

### 2. A third copy of the slot-hours rule

`internal/experiment/panel/segment_test.go:88-105` carries its own inline
slot-hours computation for the per-status diagnosis, and it is the OLD
uncorrected rule — it charges `TBuyH` at the first touch regardless of
whether the order completed, and `HoldH` regardless of whether the position
did. It therefore disagrees with the `arm.SlotHours` total printed three
lines below it in the same test output.

Left alone deliberately during this change: it is a test-local diagnostic,
and repointing it would move numbers in the very output being used as the
Phase 3 no-op baseline. Noted as a follow-up, not fixed here.

### 3. Most of the useful sweep space is unreachable from the operator surface

Three of the four arms in validation 5 (`S` = 0.5, 1, 2 against `H = 1h`)
are configurations no operator can run. Two reasons compound: tiers force
`S == H`, and the tier list itself is `[30, 60, 240, 480]`, so even the
`S == H` diagonal only offers {0.25, 0.5, 2, 4} — the `H = S = 1h` point
needs a 120 tier that is not configured. This is not an argument for
re-opening the operator surface (Rule 4 stands), but it IS the argument for
the in-process driver existing at all: the strategy has a two-dimensional
window space and the shipped surface exposes four points on one diagonal
of it.

### 4. The sizing feedback is inside the sweep numbers

`MeanBuyFrac` falls monotonically with `S` (0.726 / 0.726 / 0.692 / 0.645).
`S` reaches order sizing through `Quote.sellLegHours` and `RoundTrip`, so a
longer sell window makes the sizer order larger, and a larger order
acquires a smaller fraction of what it asks for. Any future sell-window
sweep read off this harness is reading that effect superimposed on whatever
it meant to measure. Charging realized occupancy does not remove it.
