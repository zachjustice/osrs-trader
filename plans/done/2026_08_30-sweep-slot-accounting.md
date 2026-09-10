# The backtest gives the sell window away for free

Read `CLAUDE.md` first. This is one of four documents that make a
buy/sell-horizon parameter sweep trustworthy; the other three are
`plans/done/2026_08_30-sweep-recency-half-life.md`, `plans/done/2026_08_30-sweep-pinned-span.md` and
`plans/done/2026_08_30-sweep-admission.md`. Each is independently useful, and the sweep
needs all four.

Line references below were re-checked against the tree after
`plans/done/2026_08_30-sweep-pinned-span.md` landed (commit 66f79c9); every mechanism this
document describes survived that change unaltered.

## The problem, in one line

`flip backtest` charges a cycle for its buy window and nothing else, so
lengthening the sell window buys P&L at a price of zero.

## The mechanism

`replayWithStart` (`internal/backtest/replay.go:165`) reads both windows:

    horizonS    := int64(cfg.HorizonHours * 3600)
    sellWindowS := int64(cfg.SellWindowHours * 3600)

A cycle resolves its trades out to `t0 + horizonS + sellWindowS`
(`replay.go:351`), which is correct — that is when the round trip is really
over. But the decision grid advances by the BUY window alone
(`replay.go:229`):

    for t := firstStart; t <= lastStart; t += horizonS {

and each cycle is handed a fresh `cfg.NSlots` and a fresh
`cfg.AvailableGold`, deliberately — the replay has no persistent portfolio
("Replay intentionally has no persistent cash or open-slot model",
`replay.go:303`). So a trade started at `t0` and still unsold at `t0 + H`
does not stop the next cycle from deploying all eight slots again.

The reported rate compounds it (`replay.go:460`):

    GPPerHour: mean / cfg.HorizonHours

The denominator is the buy window. `SellWindowHours` appears nowhere in any
cost. An arm with `S = 4h` gets four hours of extra chances for its sell
price to be touched, and pays for none of it.

`GPPerCycle` is worse for a sweep and for a different reason: cycles are
`H` long, so an `H = 0.25h` arm has sixteen times as many of them as an
`H = 4h` arm. The two arms' `GPPerCycle` values are not the same unit.
`Result.StepHours` now names that spacing in the report, which makes the
hazard visible but does not remove it.

## Why this is not visible in the existing changelog

The 2026-08-10 entry swept `sell_window_hours` 12 → 36 and the number went
DOWN 16%, which looks like evidence there is no free option. It is not. The
sell window also feeds `Quote.sellLegHours` and `RoundTrip`, so widening it
changes which items are picked and how large the orders are; and the grid's
derived right edge is `lastTS - horizonS - sellWindowS`
(`derivedLast`, `replay.go:198`), which shortens the usable span, so the arms
were not even scored over the same period. Several effects of opposite sign
were measured as one number. That is exactly the situation where an unbiased
denominator matters most.

`--last-decision-ts` (shipped with `plans/done/2026_08_30-sweep-pinned-span.md`) fixes the
span half of that confound. Nothing yet fixes the denominator half, which is
this document.

## The three candidate fixes

**(A) Advance the grid by `H + S`.** One line. Rejected. It charges every
trade the whole round-trip deadline even when it completed in ten minutes,
which is a different bias rather than no bias; it cuts the cycle count of
long arms, which are already the data-poor ones; and it silently redefines
`GPPerCycle`/`GPPerHour`, so every backtest number in
`tuning/CHANGELOG.md` stops being comparable to every new one.

**(B) A persistent portfolio simulator** — slots stay occupied until the
trade resolves, gold is locked, cycles contend for real. The most faithful
model and the most expensive. Rejected as the fix here: it changes
selection dynamics, so its results are not comparable to any historical
backtest number either, and `internal/experiment/panel` deliberately
avoided the same thing for the same reason. Worth keeping as a later
option; it is not what a horizon sweep needs.

**(C) Charge realized slot occupancy and report `gp/slot-hr`.** Additive.
Every existing field keeps its exact meaning and value; one new denominator
is added that counts the resource the arm actually consumed. This is the
change.

(C) wins on a point the other two do not have: **the codebase already did
it once and wrote down why.** `internal/experiment/panel/validate.go:84`
carries `realizedSlotHours`, with `GPPerSlotH = PnL / SlotHours` at
`validate.go:235`. Its doc comment records that charging each leg at its
FIRST trade "made this harness carry the very defect it was being used to
measure, and in the direction that flatters the fix". The backtest still
carries a version of that defect. We are not inventing a metric; we are
giving the older harness the ruler the newer one already has.

## The rule

From `panel/validate.go:127`, unchanged in substance. The buy leg is
THREE-state, not two — the middle row is the one an implementation is
likely to lose:

| buy state                        | buy leg     | sell leg                 |
| -------------------------------- | ----------- | ------------------------ |
| never touched                    | `horizonH`  | **none at all**          |
| touched, order not complete      | `horizonH`  | `sellWindowH` (or `holdH`) |
| touched, order complete          | `tBuyH`     | `sellWindowH` (or `holdH`) |

The sell leg is `holdH` when the POSITION completed and the whole sell
window when it did not, in both rows that have one.

Collapsing rows 1 and 2 into a single `buyComplete` flag would drop the sell
leg for a partially-filled buy — which is precisely the depth failure
`plans/done/2026_08_26-sell-leg-fill.md` exists to price, and would make Phase 3 a behavior
change rather than the required no-op.

"Completed" means the filled fraction reached 1, not that the price was
touched. A leg that completed is still charged at its first touch, so this
is a LOWER BOUND on true occupancy — a tight one, and biased the same way
in every arm, which is what a sweep needs.

The two legs abut with no gap and no overlap: `SimulateFlip` opens the sell
window at the first buy touch (`internal/estimators/simulate.go:91`), so
`buyLeg + sellLeg` is one contiguous charge measured from `t0`.

## The change

**Phase 1 — one rule, one place.** Put the rule in `internal/estimators`,
beside `SimulateFlip`, which is already the canonical source of "what
happened" for `evaluate`, `backtest`, `grade` and `panel` alike:

    // RealizedSlotHours is how long a trade actually tied up a slot.
    // buyTouched is carried separately from buyComplete because the two
    // differ in whether a sell leg is charged at all -- see the table in
    // plans/done/2026_08_30-sweep-slot-accounting.md.
    func RealizedSlotHours(buyTouched, buyComplete bool, tBuyH float64,
        sellComplete bool, holdH float64, horizonH, sellWindowH float64) float64

    // Outcome.RealizedSlotHours derives those facts from a simulated
    // outcome and the order it was simulated for.
    func (o Outcome) RealizedSlotHours(t0 float64, qty int,
        horizonH, sellWindowH float64) float64

The derivation must reproduce `panel`'s NaN handling exactly, or Phase 3 is
not a no-op:

- `buyTouched` is `o.BuyTouchTS != nil`; `tBuyH` is
  `float64(*o.BuyTouchTS - int64(t0)) / 3600`.
- `buyComplete` requires `qty > 0` as well as `o.Bought >= qty`. With
  `qty == 0` panel's `BuyFrac` is NaN and the leg is charged the full
  horizon.
- `sellComplete` requires `o.Bought > 0` as well as `o.Sold >= o.Bought`.
  With `o.Bought == 0` panel's `SellFrac` is NaN and the leg is charged the
  full sell window.
- `holdH` is `*o.HoldH`, which is non-nil exactly when both sides touched.

`SimulateFlip` reads `*qty` but never writes it, so the `qty` a caller
passed by pointer is still the ordered quantity after the call and is the
right denominator for `buyComplete`.

Do NOT copy the arithmetic into `internal/backtest`. The precedent that
looks like permission — `panel.realizedPnL`, re-expressed rather than
imported (`panel/dataset.go:126`) — points the other way: it was duplicated
because the original was unexported in a SHIPPED package and the experiment
must not widen that surface. Here the shipped package is the one that needs
the rule, so the rule becomes shipped API and the experiment calls it.

**Phase 2 — charge it in the replay.** In the per-candidate loop
(`replay.go:347`), after `SimulateFlip` returns, accumulate

    slotH := outcome.RealizedSlotHours(float64(t0), qty,
        cfg.HorizonHours, cfg.SellWindowHours)

into a running total, and add to `backtest.Result`:

    // SlotHours is the realized slot occupancy summed over every trade the
    // replay deployed, and GPPerSlotH is Total/SlotHours -- the only
    // aggregate in this struct that is comparable ACROSS trade horizons.
    // GPPerCycle is denominated in cycles, which are horizon-length; and
    // GPPerHour divides by the BUY window only, so it does not charge the
    // sell window at all and rises mechanically with it.
    SlotHours  float64 `json:"slot_hours"`
    GPPerSlotH float64 `json:"gp_per_slot_h"`

The tags are not optional decoration: `Result` is half-tagged, with the
older fields serializing as `Cycles`/`Total` and everything added since
(`step_hours`, `last_decision_ts`, `universe_size`) in snake_case. New
fields follow the newer convention.

Print it beside the existing line in `cmd/flip/backtest.go:148` and let it
fall out of `--json` with the rest.

**Phase 3 — repoint `panel`.** Rewrite `panel.realizedSlotHours` as a
three-line adapter over `estimators.RealizedSlotHours`, keeping its doc
comment (it carries the evidence). This is the step that stops the two
harnesses from drifting, and it must be verified as an exact no-op: the
`plans/done/2026_08_26-sell-leg-fill-log.md` baselines were measured on the current
version.

## Validation

1. `go test ./internal/...` and `cd e2e && go test ./...` unchanged.
   `e2e/cli_backtest_test.go` unmarshals the JSON report but asserts no
   field set, so adding fields is safe.
2. **The no-op check.** Every pre-existing `Result` field must be
   bit-identical before and after on a pinned run:
   `bin/flip backtest --source db --end-ts <T> --json`.
3. **A unit test on the rule itself.** Nothing currently pins
   `panel.realizedSlotHours` — a pinned panel arm is a slow and indirect way
   to catch a typo in a six-line function. Add a table test in
   `internal/estimators` covering all three buy states against both sell
   states, plus the two NaN-equivalent guards (`qty == 0`, `Bought == 0`).
   This is what actually protects Phase 3.
4. **The panel no-op check.** One `panel` arm result, pinned `end_ts`,
   identical before and after Phase 3.
5. **The confound, made visible — and the CLI cannot express it.** The
   sweep this metric exists for is: fix `H = 1h`, vary
   `S ∈ {0.5, 1, 2, 4}`. **There is no CLI or config route to that.**
   `config.tierWindows` (`internal/config/config.go:384`) returns `h, h` —
   a tier of T minutes is split 50/50, so `--horizon` moves BOTH windows
   together and can only ever produce `S == H`. The former `horizon_hours`
   / `sell_window_hours` keys are in `RemovedKeys`, so a hand-written
   config.yaml is refused too. Sweeping the shipped tiers
   ({30, 60, 240, 480} → `S == H` ∈ {0.25, 0.5, 2, 4}) is a DIFFERENT
   experiment: it moves the grid step and the `GPPerHour` denominator at
   the same time, which is the confound this validation is trying to
   isolate.

   So drive it **in process**. `replayWithStart` takes a `*config.Config`
   directly, and `HorizonHours`/`SellWindowHours` are plain fields on it, so
   an in-package driver can set them independently even though no operator
   can. Add an env-gated driver test in `package backtest` over the real
   `market.db`, following the `internal/experiment/panel` convention
   exactly (`panel/support.go`'s `Env`/`ErrNotConfigured`, and
   `helpers_test.go`'s `setup`): absent its env vars the test SKIPS, so an
   ordinary `go test ./internal/...` never opens the operator's databases.
   Pin every arm to one `lastDecisionTS`, chosen for the LONGEST arm — the
   derived edge is `lastTS - H - S`, so `S = 4` binds, and an over-run now
   refuses rather than quietly scoring a shorter period.

   Never mutate a shared `*Config` in place to do this. `TierConfig`'s doc
   comment (`config.go:392`) warns that the receiver is shared across tiers
   on the web scheduler's path; the driver must copy the struct per arm.

   State the acceptance criterion carefully, because the obvious phrasing
   is confounded by this document's own argument. With `H` fixed,
   `GPPerHour` is just `GPPerCycle / H`, so "GPPerHour climbs with S" is
   only "total P&L climbs with S" — and `S` also moves selection and sizing
   through `Quote.sellLegHours` and `RoundTrip`, which is exactly the
   several-effects-of-opposite-sign problem diagnosed above. So the claim
   worth testing is the narrower one: **the two metrics disagree across
   arms measured on one pinned span** — `GPPerHour` ranks the arms
   differently from `GPPerSlotH`, and the long-`S` arms are the ones that
   move. If the two orderings agree, the free option was not the dominant
   effect and this document's premise is wrong — say so in
   `tuning/CHANGELOG.md` rather than shipping a metric nobody needed.

## Risks and non-goals

- **It stays a lower bound, except in one row.** `SimulateFlip` reports a
  first touch and a quantity, not the moment the quantity was reached, so a
  completed leg is still charged at its first trade. The one place the rule
  over-charges is the middle row of the table: a touched-but-incomplete buy
  is charged `H + S`, while `SimulateFlip`'s own clock closes that trade's
  sell window at `buyTouch + S`. The excess is `H - tBuy` — additive per
  trade and independent of `S`, so it cannot manufacture the `S`-monotonic
  penalty validation 5 is looking for. Do not present `GPPerSlotH` as a
  level; present it as a comparison between arms measured on one stick.
- **Overlapping cycles double-count capacity.** Eight slots are redeployed
  every `H` whether or not the previous cycle's trades are done, so the
  replay's implied slot count is not eight. As a RATIO this is still
  sound — numerator and denominator both range over every deployed trade —
  but `SlotHours` is not a wall-clock quantity and must not be read as one.
  Fixing that is (B), and it is out of scope.
- **Idle capacity is not charged.** A cycle that chose nothing contributes
  zero to both numerator and denominator. `GPPerSlotH` is a rate over
  DEPLOYED slot time, not over available slot time.
- This changes no strategy code. `Quote.SlotHours` — the PREDICTED
  occupancy, and the one with the deliberate asymmetry documented at
  `internal/evaluate/types.go:258` — is untouched. Nothing here is an
  argument for charging `SellH`; that experiment lost three times and the
  evidence is in `plans/done/2026_08_26-sell-leg-fill-log.md`.
