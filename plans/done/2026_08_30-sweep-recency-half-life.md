# The fill window and the recency half-life are the same number, and they
# should not be

Read `CLAUDE.md` first. This is one of four documents that make a
buy/sell-horizon parameter sweep trustworthy; the others are
`plans/done/2026_08_30-sweep-slot-accounting.md`, `plans/done/2026_08_30-sweep-pinned-span.md` and
`plans/done/2026_08_30-sweep-admission.md`.

**MEASURED, NOT SHIPPED 2026-09-01.** Phase 1/1b and the full Phase 2
measurement are complete. The experiment rebuilt a 2x5 matrix over both
short operator windows and evaluated every cell on three disjoint temporal
folds. A 1.5h floor improved pooled gp/slot-hr at both short tiers, but lost
one 0.5h fold and the journal-derived panel did not contain the named thin-item
guardrails. The Phase 3 decision is therefore to keep the shipped coupling for
now. Evidence and the exact driver are in
`plans/done/2026_09_01-sweep-recency-half-life-log.md` and
`internal/experiment/panel/recency_sweep_test.go`.

**Corrected 2026-08-30, before implementation.** The diagnosis below was
re-verified and stands. Five things in the prescription did not survive a
read of the code they describe, and are corrected inline where they occur,
each marked **Correction.** so a reader who half-remembers the original
text notices the reversal: the site table mislabelled two rows, the
`overlapCapped` instruction would have broken the no-op it demands, Phase 1
stopped one package short of letting Phase 2 run at all, arm D confounded
two different changes while claiming a control the shipped tier list cannot
express, and the claim that panel labels are half-life-independent was
false in the half that mattered.

Two naming and operational traps, recorded here because both are the kind
that produce a plausible wrong number rather than an error:

- `Evaluation.HalfLifeH` and the `half_life` check (`quote.go:427`) already
  mean the **OU mean-reversion** half-life, an unrelated quantity. Anything
  this plan adds is a RECENCY half-life and must say so in its name.
- `panel.Settings.PanelPath()` is a fixed `OutDir/panel.gob` and downstream
  drivers read it blindly, so two Phase 2 cells sharing one `PANEL_OUT`
  silently overwrite each other. One output directory per cell, and write
  an arm label beside the gob so a stale one is detectable.

## The problem, in one line

Shortening the trade horizon also shortens the memory the estimators use to
judge it, so a horizon sweep cannot tell a bad deadline from a small
sample.

## The mechanism

Every fill and touch estimator weights its start population by recency, and
passes the WINDOW as the half-life.

**Correction.** The original table listed four sites and got two of them
wrong. There are THREE places that call `decay`, and four consumers of the
independence cap; `TouchStats` and `RoundTrip` do not weight anything
themselves, they inherit a population builder. The distinction matters
because Phase 1 edits the builders, not the callers.

| site | recency half-life | independence cap |
|---|---|---|
| `fill.go:150` `newStartGrid` | `decay(startTs, now, windowH)` | `fill.go:209`, via `g.windowH()` |
| `fill.go:607` `newSellConditioning` | `decay(c.ts, now, sellWindowH)` | — (its consumers cap, below) |
| `predict.go:149` `RelativeTouchStats` | `decay(startTs, now, windowH)` | `predict.go:163`, caller's float |
| `predict.go:47` `TouchStats` | inherits `newStartGrid` | inherits `newStartGrid` |
| `predict.go:251` `RoundTrip` | inherits `newSellConditioning` | `predict.go:251`, caller's float |

`decay` (`estimators/weights.go:13`) halves a start's weight every
`halfLifeH` hours. `overlapCapped` (`weights.go:52`) is
`min(KishESS(weights), span/windowH)`.

Note the two cap conventions, which are NOT the same and are not an
oversight to tidy up mid-refactor. `startGrid` caps on `g.windowH()` —
`float64(g.w) * g.bucketH`, the whole-bucket count actually walked — and
its doc comment says why: "not the caller's float, so every downstream
censoring value agrees with the walk that produced it." `RelativeTouchStats`
and `RoundTrip` cap on the caller's raw float instead, even though
`RoundTrip`'s population was built on the bucket-rounded `c.w` and
`sellConditioning` has a `windowH()` of its own. That is the same
inconsistency `startGrid` was written to avoid, and it is a real (small)
defect — but fixing it MOVES NUMBERS, so it does not belong in a change
whose whole validation is bit-identity. Leave it; write it up separately if
it is worth chasing.

The two roles are genuinely different questions:

- **the half-life** asks *how fast does this market's fill behaviour go
  stale?* That is a property of the market.
- **the window** asks *how long will the operator wait?* That is a
  preference, and — since `plans/done/2026_08_29-trade-horizon-tiers.md` — one the operator
  changes per request from a dropdown.

They are currently the same number, and they push `n_eff` in OPPOSITE
directions, which is why the conflation is easy to miss. Over a 24h
lookback (`evaluate.LookbackHours`, `internal/evaluate/constants.go:19`) on
5m buckets:

| window | Kish ESS (from the half-life) | span/window cap | `n_eff` = min |
|---|---|---|---|
| 0.25h | ~9 | 96 | **~9** |
| 1.5h | ~52 | 16 | **16** |
| 4h | ~140 | 6 | **6** |

Re-derived 2026-08-30 and confirmed: for a geometric weight ratio
`r = 0.5^(1/(12h))` per 5m bucket, Kish ESS `= (Σw)²/Σw² = (1+r)/(1−r)`,
giving 8.7 / 52.0 / 138.4 at 0.25 / 1.5 / 4h. The caps are `24/h`.

At 0.25h the half-life binds; at 1.5h and above the cap does. So a short
tier is not merely noisier — it is noisy for a reason that has nothing to
do with whether a fifteen-minute deadline is a good idea. `WilsonZ` is 1.0
(`estimators/estimators.go:104`) and every probability is consumed as its
Wilson lower bound, so `n_eff ≈ 9` shrinks the short tier's `p_buy` and
`p_sell` hard, which shrinks its score, which is exactly the quantity the
sweep is trying to compare.

`tuning/CHANGELOG.md` already states this as a known, deliberately
unshipped follow-up under the 2026-08-29 tier entry. This document is that
follow-up, with the ordering corrected: **build the instrument, then decide
the value.**

## Why the obvious fix is the wrong first move

The changelog's own suggestion is a floor, `max(windowH, 1.5)`. It is
attractive — a no-op at 180+, so long tiers are an internal control — and
it may well be the right endpoint. It is still the wrong FIRST step, for
two reasons.

It ships an estimator change on no evidence, and it pre-commits the answer
the sweep is supposed to produce: if the floor is already in, the sweep can
no longer measure how much of the short-tier penalty was sample shrinkage,
because the shrinkage is gone. And 1.5 is not a measured number. It is the
old configured horizon, which the market has no reason to care about.

This objection is to SHIPPING the floor before measuring. It is not an
objection to using the floor as an experiment ARM, which is what Phase 2
now does — see the correction there.

A fully decoupled constant (`RecencyHalfLifeH = 1.5`, always) is worse
still as a first move: it changes every tier including the long ones, and
every calibration number in the changelog was measured with the coupling
in place.

## The change: name the second role in the type system

**Phase 1 — a `Window` value, provably a no-op.** In `internal/estimators`:

    // Window is a fill/touch window and the recency half-life the start
    // population inside it is weighted by. They are two different
    // statements -- the window is the operator's deadline, the half-life is
    // how fast this market goes stale -- and they were one variable until
    // a horizon sweep needed to hold one fixed while varying the other.
    //
    // NewWindow sets both to h, which is the shipped coupling. The
    // independence cap keeps reading the window and only the window: how
    // many non-overlapping windows fit in the span is a fact about the
    // window, not about the weighting.
    type Window struct{ H, HalfLifeH float64 }

    func NewWindow(h float64) Window { return Window{H: h, HalfLifeH: h} }

Change `NewFillCurve`, `NewSellFillCurve`, `TouchStats`, `TouchWithin`,
`RelativeTouchStats` and `RoundTrip` to take `Window` instead of a bare
`float64` window. (`TouchWithin` was missing from the original list; it
wraps `TouchStats`, so its signature moves whether or not you want it to.)

**Correction — do NOT "pass `w.H` to `overlapCapped`".** The original text
said to feed `w.HalfLifeH` to `decay` and `w.H` to `overlapCapped` at every
site. The second half is wrong at `fill.go:209` and would silently break
the bit-identity Validation demands: that site reads `g.windowH()`, the
bucket-derived width, deliberately, and the caller's float differs from it
whenever the window is not a whole number of buckets — which is exactly the
1h-series path a long sell window takes. The correct edit is narrower:

- Store `HalfLifeH` on `startGrid` and on `sellConditioning` beside the
  window they already keep, and feed it to `decay` and to `decay` only.
- Leave every `windowH()` call and every existing `overlapCapped` argument
  exactly as it is, including the two caller's-float sites noted above.

So Phase 1 changes which number reaches `decay` at three sites, and changes
nothing else anywhere.

**Phase 1b — a seam at `evaluate`, or Phase 2 cannot run.** `quoteAt`
(`internal/evaluate/quote.go:182`, `:185`, `:192`, `:204`, `:206`, `:209`,
`:226`, `:237`, `:241`) constructs the windows
from `cfg` alone, so after Phase 1 there is still no path by which
`HalfLifeH != H` reaches the estimators, and `panel` — which builds its
quotes by calling `evaluate.Evaluate` — cannot express the decoupled arm at
all. This was the original plan's largest gap: it scoped the refactor to
one package and then asked Phase 2 to vary a value that package's only
caller had no way to set.

The half-life is upstream of the `Quote`. It changes `PBuy`, `RT`, both
fill ladders, and therefore the size `SizeQty` chooses, so `panel`'s arm
seam — perturb a `Quote`, call `Score()` — physically cannot express it.
Nothing short of a rebuilt panel will do.

Thread a `Window` pair through the private
`evaluate(item, s5m, s1h, latest, cfg, now, relativeTouch, wideGrid)` and
expose ONE experiment-only entry point beside `EvaluateRelativeTouch` and
`EvaluateWideGrid`, which is the level the plan already argues such seams
belong at. `Evaluate` passes `NewWindow(cfg.HorizonHours)` and
`NewWindow(cfg.SellWindowHours)`; the shipped path is unchanged by
construction. Then give `panel.Build` a way to select it — an options
struct is the honest shape, and `panel` is experiment-only code with one
caller per driver, so the churn is cheap.

Rejected alternatives, and why:

- **A package-level `var recencyHalfLife = func(...)`.** One line, and an
  experiment could swap it. Rejected: a mutable global in a shipped package
  that silently changes every estimate is the opposite of the "one
  objective, in one place" discipline `panel`'s doc comment was written to
  enforce, and it is not safe under the parallelism in `panel.Build`.
- **Parallel entry points**, `NewFillCurveHalfLife` etc., following
  `EvaluateRelativeTouch`/`EvaluateWideGrid`. Rejected: those seams exist
  at ONE level (`evaluate`) and there are two of them. Here it would be
  five duplicate constructors in the numerically load-bearing package, and
  the fixture-pinned tests would only cover one of each pair. Note that
  Phase 1b takes that seam at the level where it IS the precedent, and
  takes exactly one.
- **Adding a config key.** Forbidden by Rule 4, and correctly so — this is
  a strategy value, so if it ever becomes a fixed number it becomes a named
  constant in `internal/estimators`.

The `Window` type costs one mechanical edit at every call site — seven in
production (six in `quote.go`, one at `evaluate/holding.go:61`) and about
twenty in tests — and buys a signature that cannot be misread again.

**Phase 2 — measure, on the panel.** With Phase 1 and 1b in, run the sweep
through `internal/experiment/panel`, which recomputes quotes at each
journaled tick and scores them with the shipped `Quote.Score()`.

These are SEPARATE PANEL BUILDS, not `panel.Simulate` arms, for the reason
given in Phase 1b. Budget accordingly: one build per (window, half-life)
cell, all at one pinned `end_ts` and one outcome span.

**Correction — cells sharing a window do NOT share a label set.** An
earlier version of this section said labels are unaffected because
`estimators.SimulateFlip` never sees a half-life, and concluded that cells
sharing a window share a tick set and a label set. The premise is true and
the conclusion does not follow. `panel.labelSample` (`dataset.go:412`)
passes `s.Buy()`, `s.Sell()` and `s.Qty()` into `SimulateFlip`, and all
three are accessors on the carried `Quote` (`dataset.go:97-103`). The
half-life moves `PBuy`, which moves `Quote.Score()`, which moves which
`pricePlan` wins the argmax at `quote.go:390` — a different buy and sell
price — and it moves both fill ladders, which moves `chooseQty` — a
different size. So the half-life reaches `YBuy`, `TBuyH`, `Bought`,
`Sold`, every P&L field, `BuyFrac` and `SellFrac` transitively. It reaches
`Coverage` and therefore `Labelled` too: the never-bought branch
(`simulate.go:83`) uses a narrower `nExpected` than the bought branch, so
flipping `YBuy` flips the coverage ratio.

What cells sharing a window DO share is the tick set (`LoadTicks` reads
`journal.db` and `cfg` only), the underlying market data, and the outcome
span. That is enough to make them comparable. It is not enough to treat a
difference as an estimation win: **a win in arm D can come from D quoting a
different price or a different size, not from a better estimate.** Phase 2
must therefore report, per arm, the distribution of `Buy`/`Sell`/`Qty` and
the `Labelled`/`YBuy` counts alongside `n_conditioning` and the
gp/slot-hr.

**Correction — arm D is the FLOOR, not a flat 1.5.** The original arms were
C (coupled, `Window{H: h, HalfLifeH: h}`) and D (flat,
`Window{H: h, HalfLifeH: 1.5}` for every `h`), with the claim that `D − C`
is zero by construction at `h = 1.5` and that this is the harness's
built-in control. Both halves fail against the shipped tier list. The tiers
are `[30, 60, 240, 480]` minutes split 50/50, i.e. legs of **0.25 / 0.5 / 2
/ 4h** — there is no 1.5h leg, so the control point does not exist unless
180 is added to the swept grid. And a flat 1.5 is a half-life INCREASE at
the two short tiers and a DECREASE at the two long ones, so it confounds
the question being asked: if D loses at `h = 4` that says nothing about a
floor, which is a no-op there.

- **arm C (coupled):** `Window{H: h, HalfLifeH: h}` — today's behaviour.
- **arm D (floored):** `Window{H: h, HalfLifeH: max(h, 1.5)}`.

`D − C` is now zero by construction at every `h >= 1.5`, which is several
control points instead of one, and the two short tiers are the only cells
that move. Using the floor as an arm does not pre-commit shipping it; the
objection above was to shipping first, and it still stands.

**And measure the half-life directly, since 1.5 is inherited.** The plan's
own complaint is that 1.5 is the old configured horizon rather than a
measured value. The cheapest way to fix that is to sweep the half-life as
its own axis at a fixed window — `h = 0.25` against
`halfLife ∈ {0.25, 0.5, 1.5, 4, 24}` is five builds, fewer than the eight a
two-arm horizon cross costs, and it answers the question Phase 3 actually
needs: what memory does the short tier want? Do this first; use the C/D
comparison to confirm the answer holds at the second short tier.

The quantity of interest either way is how much of the short-horizon
penalty in arm C survives once the sample shrinkage is removed.

**Phase 3 — decide, with the evidence, as a separate change.** Only if D
beats C at short horizons AND is neutral at long ones does a floor ship,
and then the value is the one the half-life axis supports rather than 1.5
by inheritance. If D loses, the coupling was load-bearing (plausible: a
fast market's recent starts really are the relevant ones) and the sweep's
short-tier results stand as measured. Record either outcome in
`tuning/CHANGELOG.md`; a decoupling that measured no benefit is a result
worth keeping.

## Ordering: what must land first

`plans/done/2026_08_30-sweep-slot-accounting.md` is in flight and uncommitted as this
correction is written, and it rewrites `panel.realizedSlotHours` into
`estimators.RealizedSlotHours` — the DENOMINATOR of every gp/slot-hr the
panel reports. A Phase 2 baseline measured before it lands is measured on a
stick that is about to move, and will not be comparable to any other number
in `tuning/CHANGELOG.md`. Land and commit that change first. Phase 1 and 1b
are bit-identity refactors and may proceed in parallel; only the
MEASUREMENT has to wait.

## Validation

1. **Phase 1 and 1b must be bit-identical.** `go test ./internal/...` with
   every frozen fixture in `internal/estimators/testdata/` unchanged, and
   `e2e/testdata/golden/run_shortlist*.json` unchanged byte for byte. If a
   golden moves, the refactor was not a refactor — and the first thing to
   suspect is an `overlapCapped` argument that changed from `g.windowH()`
   to a caller's float, which is the specific mistake the correction above
   exists to prevent.
2. `go vet ./...`, the `e2e` suite, and one pinned
   `bin/flip backtest --source db --end-ts <T> --json` identical before and
   after.
3. **The panel no-op check.** One panel built through the new options path
   with the coupled default must produce results identical to one built
   through the old path at the same pinned `end_ts`. This is what proves
   Phase 1b added a seam rather than a behaviour.
4. Phase 2 reports absolute gp/slot-hr differences alongside percentages
   over at least two DISJOINT evaluation windows, per `panel`'s doc comment.

## Risks

- **The 30 tier may not be rescuable either way.** A 15-minute leg is three
  5m buckets of forward window; no weighting scheme creates data that is not
  there. Decoupling the half-life removes one artificial penalty, not the
  structural one.
- **`RoundTrip`'s conditioning population is selected, not sampled**
  (`predict.go:251` caps on `sellWindowH`). Changing the weighting changes
  which historical moments dominate the sell-side estimate, so Phase 2 must
  report `n_conditioning` alongside the scores; a "win" that comes from
  admitting stale conditioning starts is not a win.
- Phase 1 touches the package whose fixtures are frozen contracts. The
  edit is mechanical and the fixtures are the test — but if any fixture
  needs regeneration, stop: that means the refactor changed behaviour.
- **A fourth recency site is already decoupled, in the direction this plan
  is considering, and its comment is now false.**
  `evaluate.VolumeHalfLifeH` (`constants.go:33`) is a fixed 4.0 governing
  the SIZING volume flow, and its comment says it is "matched to the buy
  window" — which the tier change silently made untrue. At the 30 tier the
  size ceiling is built from 4h-decayed flow while the fill probabilities
  are 0.25h-decayed, so the two halves of the same quote disagree about how
  fast this market forgets. That is supporting evidence for Phase 3 (a
  decoupled half-life constant is already precedent here, not a novelty),
  and the stale comment is worth correcting whenever this area is touched.
  It is NOT in Phase 1's scope: changing that constant moves numbers.
