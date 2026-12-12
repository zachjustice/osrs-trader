# Tuning changelog

Every algorithm change made through `/tune` gets an entry: what triggered it,
what changed, the evidence, and the before/after validation numbers. Read this
before making a new change — if a parameter has oscillated (raised in one
entry, lowered in another), that's a sign the feedback is noise or the real
problem is structural, not a threshold.

Entries citing `plans/done/` name files that are no longer in the tree;
`git show 5ea6ad25^:<path>` prints one.

Entry format:

```
## 2026-08-06 — lower rho 0.6 → 0.5
Trigger: feedback 2026-08-05 (two no-fills on suggested buys) + `flip grade`
showing P(buy) predicted 72% vs realized 41% over 23 suggestions.
Change: config.yaml rho 0.6 → 0.5 (fill probs were overconfident).
Validation: pytest 88 passed; backtest --source db expected/realized ratio
improved 1.9 → 1.3; grade calibration gap 31pts → (pending next cycles).
```

---

## 2026-12-10 — SHIPPED: default operating point 30 → 480, profit floor 50,000 → 5,000, default blacklist (#497)

Trigger: a deployment without a `config.yaml` (production) served empty advice
at its defaults. Production's Test Accounts ran at the 30-minute tier, a
50,000 gp `min_profit_per_slot` and no blacklist, and none of their 13,605
Recommendations from 2026-10-27 to 2026-10-31 had an item (#493). Over the 7
days before #497, real Accounts asked only at the 480 tier: 102 of 105 served
Recommendations had items. `min_profit` compares one buy-limit cycle's expected
profit with the floor, and the 30-minute tier's shrunk fill probabilities
rarely reach 50,000 gp.

Change: `config.Default()` only; no estimator, gate or tier list changed.

- `default_trade_horizon_minutes` 30 → 480, so the derived buy and sell
  windows are 4 h each.
- `min_profit_per_slot` 50,000 → 5,000.
- `min_net_margin` stays 0.01.
- `blacklist_ids` empty → 314 (Feather), 554 (Fire rune), 555 (Water rune),
  556 (Air rune), 557 (Earth rune), 558 (Mind rune), 13190 (Old school bond)
  and 27616 (Ancient essence): the non-improvable 1-gp-queue items of the
  2026-09-09 entry, plus Mind rune and Old school bond.
- A `config.yaml` that names no `trade_horizon_minutes` now keeps the default
  tier instead of falling back to the shortest tier, which would otherwise
  have kept such configs, and an absent one, at 30.
- The RuneLite plugin's default tier is `M480` too.

`snapshot.MarketConfig` still clears the blacklist and floors before a shared
Market Snapshot is scored, so the blacklist filters only the live profile.

Evidence: offline replay of the local `market.db` over the 24 h to 2026-10-25
21:40 UTC, `flip backtest --source db --universe prefilter --top-n 200
--start-ts 1792878000 --trace --json`, 100M gold, 8 slots, members, 1% margin
floor, no blacklist. Cycles with at least one pick outside the new blacklist:

| Tier | Cycles | Floor 0 | 5,000 | 10,000 | 20,000 | 50,000 (old) |
|---|---|---|---|---|---|---|
| 30 | 95 | 94 | 85 | 57 | 26 | 1 |
| 60 | 46 | 46 | 46 | 46 | 46 | 29 |
| 240 | 10 | 10 | 10 | 10 | 10 | 10 |
| 480 | 4 | 4 | 4 | 4 | 4 | 3 |

- At 240 and 480, floors up to 20,000 leave the picks unchanged. The floor
  binds only at a short tier.
- Old school bond was picked at every tier. Without the blacklist it made the
  30-minute default look like 21 non-empty cycles of 95.
- Realized buy/sell touch was 95%/85% at 480 and 63%/61% at 30.
- The 240 and 480 rows rest on 10 and 4 cycles. Production's 102 of 105
  non-empty Recommendations at 480 agree with them.

Validation: `go test ./internal/... ./cmd/...`, `go vet ./...`, the e2e suite
and the plugin's `./gradlew build` pass. Frozen fixtures did not move: the one
Prefilter fixture test that inherited `config.Default()`'s blacklist now uses
its case's own blacklist, under which it was frozen.

Watch: since #594 removed Personal preferences, these values apply to every
Account on a deployment without a `config.yaml`, not only new ones. Plugin
users who never picked a tier move from 30 to 480 when they update.

---

## 2026-09-11 — NOT SHIPPED: horizon matrix flips direction, third span pending

Trigger: rerun the independent buy/sell horizon matrix
(`plans/done/2026_09_08-sweep-horizon-matrix-log.md`) at commit `2b2c440`,
after `2ed544c` closed a look-ahead leak in the prefilter arm's per-cycle
candidate admission (previously it could see future data building the
historical admission schedule).

Change: measurement infrastructure and evidence only; no estimator, scoring
rule, tier, operator key, or default changed. The prefilter arm's pooled
winner moved from `(H=3, S=2)` in the first run to `(H=0.5, S=3)` in this run
— a direction flip, not just a magnitude shift: short buy + long sell now
beats long buy + long sell, and every `H≥1.5` cell that used to lead is now
mediocre. The winning cell replicates exactly across both 226-hour spans
(pooled 6,973.0 gp/slot-hr) but its margin swings by more than half between
them (8,543.7 vs 5,445.6). Three commits landed between the two runs besides
`2ed544c` (`eb23336`, `9e6ada4`, `6c268eb`); each was audited by diff review
and confirmed not to touch the prefilter arm's admission/window logic, leaving
`2ed544c` as the leading explanation for the flip. The matched top-volume
control disagrees in shape, not just magnitude: it wants both windows long
(`H≥1.5, S≥2`), the opposite of the prefilter arm's short-buy preference. Per
this experiment's standing rule, prefilter is the one to trust, since it is
scored on the causal admission universe the strategy actually runs under.

Decision: do not change the default yet. A prior run on this identical grid
already flip-flopped in direction once because of a causal-integrity fix, so
one more replication is not enough to promote an exact cell. A third
independent ~226h span is available in `data/market.db` now (immediately
after this run's span 2, running to the current data edge) and will be
collected with a live-slack tail over the next day, then run against the same
grid. If `(H=0.5, S=3)` — or a nearby cell in the same short-buy/long-sell
region — ranks top-1/top-3 across all three independent spans, the next step
is reopening `trade_horizon_minutes` (closed to a single H=S value in
`plans/done/2026_08_29-trade-horizon-tiers.md`) into explicit `(buy, sell)`
tier pairs, not two independently-combining lists. Full matrices, rankings,
the flip analysis, and raw artifact paths:
`plans/done/2026_09_11-sweep-horizon-matrix-log.md`.

---

## 2026-09-09 — SHIPPED: block non-improvable one-gp commodity queues

Trigger: feedback 2026-09-09. Air rune, Water rune, Fire rune, Earth rune,
Feather, and Ancient essence recur at one-gp spreads but can leave the operator
behind a player queue for hours or days. This predates removal of the
single-trade divergence gate. The offer ledger contains the failure directly:
an Air rune sale of 50,000 took 56.4h, an Earth rune buy filled 0 of 50,000 in
8.9h, and many Ancient essence offers were partial or cancelled after hours.

Change: add item IDs 314, 554, 555, 556, 557, and 27616 to the operator
`blacklist_ids` in `config.yaml`. Do not add a global volume or one-gp-spread
gate. Wiki volume counts completed trades, not resting offers or the operator's
queue position. Over the latest seven days these six averaged 1.24M-2.44M
completed units per hour, so a minimum-volume rule reads them as exceptionally
liquid. Their low/high volume ratios also range from 0.12 to 0.98; no common
imbalance threshold separates all six. The future algorithmic path is an
item-and-side capture estimate learned from `ge_offers`, with eligible Wiki
flow as its denominator and a minimum evidence requirement before overriding
the global queue-share prior.

Validation: the live 30-minute shortlist changed from four affected items
(Ancient essence, Fire rune, Water rune, and Earth rune) to none; unrelated
rows remain eligible. `go test ./internal/config ./internal/evaluate` and
`go vet ./...` pass. The coarse API replay falls from 4,775 to 124 gp/slot-hr:
that is expected negative movement because its fixed 10% capture assumption
awards the excluded items the same completed Wiki flow that fails to reveal
their queues. It is not counter-evidence to the operator ledger. The full
`go test ./internal/...` currently has one fixture mismatch in the unrelated
causal-inventory simulator change committed concurrently at `4234bbf`:
`custom_order_short_span` still expects all 49,355 Water runes to sell, while
the causal walk sells 48,447. This config-only change does not touch that
package or fixture.

Watch: if another item repeatedly exhibits the same failure, retain its offer
history and compare filled units with price-eligible directional Wiki volume.
Do not generalize from a single one-gp spread or from high aggregate volume.

---

## 2026-09-08 — SHIPPED: remove the `/latest` divergence gate

Trigger: feedback 2026-09-08. A single most-recent buy or sell trade can be
an outlier, but the divergence gate let that one print veto levels fitted from
hours of cleaned history. The current default-tier grade baseline (semantics
13, 30m) has 7,961 scored suggestions: buy touch predicted 71.8% vs realized
65.6%, sell touch predicted 95.6% vs realized 76.5%, expected profit 22.90M vs
realized 52.57M. Those rows cannot grade the rejected population; semantics 14
separates the newly admitted items so their outcomes can be measured directly.

Change: delete the `divergence` evaluation check and its Q05/Q95 helper. Quote
prices remain the cleaned, recency-weighted 24h volume quantiles; `/latest`
prices remain informational and its timestamps still drive `staleness`. No
operator key or replacement last-price threshold was added. Semantics 13 → 14
because the eligible population changes even though journal column meanings do
not.

Validation: `go vet ./...`, `go test ./internal/...`, and the full e2e suite
pass. A new evaluation test replaces normal `/latest` prices with 1 and 1B gp
and proves the quote and check table are identical while the informational
values are preserved. On the frozen seeded e2e market, the prefilter stays at
29 items and the evaluate-pass set grows 9 → 11: Fire rune and Chaos rune enter
on their existing historical quotes, filling the 10-row shortlist and
displacing Yew logs; every common row's buy, sell, qty, and score is unchanged.
The DB replay is an exact numeric no-op, as expected because it never had a live
snapshot: 3,128 cycles, 7,230.54 gp/cycle, 4,673.04 gp/slot-hr, buy touch
75.09%, sell touch 82.48%, and 22.62M total both before and after. Guardrails
are unchanged: Wizard boots still rejects at `half_life`, Verac's armour set at
`staleness`, and Topaz ring at `volume_concentration`.

Watch: grade semantics-14 rows separately once their horizons mature. In
particular, compare the newly admitted items' fill and profit with semantics 13;
do not infer improvement from the larger shortlist alone.

---

## 2026-09-08 — NOT SHIPPED: independent buy/sell horizon matrix

Trigger: the shipped-tier diagonal sweep could not distinguish the buy-window
effect from the sell-window effect. An environment-gated driver therefore
replayed all 36 independent combinations of `H,S ∈ {0.25,0.5,1.5,2,2.5,3}`
over two equal, disjoint causal DB spans with `--universe prefilter --top-n
200`, plus a matched top-volume control.

Change: measurement infrastructure and evidence only; no estimator, scoring
rule, tier, operator key, or default changed. The pooled causal winner was the
off-diagonal `(H=3,S=2)` cell at 21,735 gp/slot-hr, computed as pooled P&L
divided by pooled realized slot-hours. Span 1 instead selected `(3,2.5)` at
21,906; span 2 selected `(3,2)` at 22,651. Every span's top eight cells stayed
inside the same long-buy/medium-to-long-sell region (`H=2.5..3`, `S=1.5..3`).

Decision: retain the 30-minute default. This is again not evidence in favor of
30 minutes: `(0.25,0.25)` finished last / second-last in the two spans. The
exact winning sell window did not replicate, the pooled top three were within
1.4%, the exact leaders were off-diagonal, and the best tested diagonal
(`2.5,2.5`) is not a shipped tier. Causal admission changed the span-1 leader
relative to the matched top-volume control, reinforcing the decision not to
promote one exact cell. Full matrices, rankings, hashes, commands, and caveats:
`plans/done/2026_09_08-sweep-horizon-matrix-log.md`.

---

## 2026-09-01 — NOT SHIPPED: causal horizon sweep leaves the default unchanged

Trigger: the four horizon-sweep prerequisites are complete: pinned decision
spans, realized slot-hour accounting, causal historical admission, and the
recency-half-life audit with coupling retained.

Change: no strategy change. All shipped tiers (30 / 60 / 240 / 480 minutes)
were replayed with `--source db --universe prefilter --top-n 200` over two
equal 228-hour decision spans separated by the widest arm's full eight-hour
outcome span. Within each span every arm shared the same start, end, decision
cap, 229-epoch admission schedule, schedule hash, and union (260 / 265 items).

Validation: causal gp/slot-hr was 1,584 / 4,714 / 16,437 / 18,837 in span 1
and 2,258 / 5,190 / 17,923 / 16,633 in span 2. The tier order therefore moved
from `480 > 240 > 60 > 30` to `240 > 480 > 60 > 30`. Pooled P&L divided by
pooled realized slot-hours was 1,940 / 4,961 / 17,188 / 17,719, restoring
`480 > 240 > 60 > 30` but leaving only a 3.1% gap between the top two.
Matched top-volume controls ranked `480 > 240 > 60 > 30` in both spans, so
causal admission changed the top-tier ranking in span 2 even though it did
not change the pooled order.

Decision: keep the 30-minute default. This is not evidence that 30 is best—it
finished last in both causal spans. The two independent periods split the
240/480 winner 1-1, so replacing the default would require choosing a long
tier from unstable evidence. The replay's measured over-deployment limitation
remains documented and is not treated as a blocker. Full commands, hashes,
tables, and caveats: `plans/done/2026_09_01-sweep-horizon-log.md`.

---

## 2026-09-01 — NOT SHIPPED: recency half-life floor measured, evidence mixed

Trigger: `plans/done/2026_08_30-sweep-recency-half-life.md`. The short trade tiers also used
their 0.25h/0.5h fill windows as the estimators' recency half-lives, so a
horizon comparison could not distinguish a bad deadline from Wilson shrinkage
caused by a tiny effective sample.

Change: no strategy change. The experiment-only `Window`/panel seam already
landed in `61f3d27`; this entry adds a reproducible 2x5 panel driver and records
the measurement over three disjoint temporal folds.

Validation: at the 0.25h window, a 1.5h recency half-life improved pooled
gp/slot-hr 5,454 -> 7,626 (+2,173, +39.8%) and was positive in all three folds.
At the 0.5h window it improved 12,995 -> 13,888 (+894, +6.9%), but the fold
deltas were -185 / +186 / +2,010 gp/slot-hr. A 24h half-life won all three
0.5h folds but lost one 0.25h fold, so no single value behaved like a measured
market constant. Topaz ring and Wizard boots were absent from the journal
candidate panel; one Verac's row was rejected in every arm.

Decision: keep the shipped coupling. The 1.5h floor remains the only serious
candidate, but it did not clear the plan's strict cross-fold and guardrail gate.
Full method and tables: `plans/done/2026_09_01-sweep-recency-half-life-log.md`.

---

## 2026-08-29 — SHIPPED: trade-horizon tiers; default operating point moves 180 → 30

Trigger: feature request, not a calibration finding. The tool priced every
flip under one global round-trip deadline, so answering "what can I flip
before I log out in half an hour?" and "what should I park for eight hours?"
meant editing config and restarting.

Change: `horizon_hours` / `sell_window_hours` are removed from the operator
surface (now in `config.RemovedKeys`) and replaced by
`trade_horizon_minutes: [30, 60, 240, 480]` — round-trip deadlines in
minutes, each covering BOTH legs and split 50/50, so the 240 tier is a 2h
buy window and a 2h sell window. One tier is selected per request
(`--horizon`, `?horizon=`); the live scheduler scores every tier per tick
from one fetch. Semantics 12 → 13.

**No estimator math changed.** This is a plumbing and surface change.

### The part that IS a strategy change, and the risk in it

`default_trade_horizon_minutes` is 30, i.e. 0.25h/0.25h. The previous
configured point was 1.5h/1.5h — the 180-tier equivalent — which the
`config.yaml` comment records as locally maximizing gp/slot-hr in a live
grid sweep on 2026-08-16. **That point is not in the shipped tier list and
was abandoned deliberately, at the operator's explicit direction, not
because new evidence displaced it.** Read this before concluding the sweep
was wrong; it was not re-run.

Two reasons to expect the 30 tier to be thin, both structural:

1. A window doubles as the recency half-life in the fill estimators
   (`estimators/fill.go`'s `startGrid` and `sellConditioning`). A 0.25h
   window is therefore a 0.25h half-life, collapsing the effective sample to
   roughly 9 starts, so the Wilson lower bound shrinks every probability
   hard.
2. A 15-minute leg is 3 five-minute buckets of forward window.

A short or empty 30-tier shortlist is therefore a MEASUREMENT of the market
under that deadline, not a defect to fix by loosening a gate.

Validation: `go vet ./...`, `go test ./internal/...`, `e2e` (33s), and the
plugin suite (101 tests) all pass. The e2e `run` goldens moved: they never
set the windows and inherited `Default()`'s 4h/36h, which no 50/50 tier can
express. The refactor was verified NOT to be the cause — the new goldens
pass unchanged against pre-refactor code at 4h/4h in a `HEAD` worktree, so
the fetch/score split is scoring-neutral. No live A/B was run; the default
tier change ships unmeasured.

### Follow-ups this entry is the evidence trail for

- `flip grade` now strata by `(semantics, tier)` and the CSV carries
  `tier_minutes`. After a few days of ticks, read the per-tier calibration
  before deciding whether the short tiers are usable at all.
- If they are not, the first thing to try is decoupling the recency
  half-life from the window (a floor, e.g. `max(windowH, 1.5)`), which is a
  no-op at 180+ and so is testable against an unchanged 180 shortlist. This
  was designed and deliberately NOT shipped here, to keep this change free
  of estimator math.
- Reconsider whether 30 should be the default at all, or whether 180 belongs
  back in the tier list as the known-swept point.

---

## 2026-08-27 — SHIPPED: repair the queue-share audit; strategy unchanged

Trigger: skeptical review of the 15% buy / 22% sell queue-share split. The
review found that the evidence recorded in the entry below was stronger than
the instrument justified.

What was wrong with the old report:

- it accepted windows with only 50% of their expected 5-minute buckets but did
  not scale touched volume for the missing half, mechanically pushing inferred
  capture upward;
- its headline cohort excluded every offer that outlived the horizon, selecting
  for fast completions while presenting the result as a calibration answer;
- it used the buy horizon on both legs and interpolated a sparse display grid
  without reporting sampling uncertainty.

Change: `flip calibrate-fill` now requires complete market windows, uses the
configured buy and sell horizons independently, reports completed-within,
cancelled-within, completed-after, and still-open cohorts, and labels the
completed cohort as a selection-biased diagnostic. Offers that outlive the
horizon are included through assumption-free bias bounds: one endpoint assumes
their final/current filled fraction was already present at the horizon, and the
other assumes zero. The old linear-in-time projection remains only as an
explicit sensitivity check. The diagnostic grid extends below 10%, the
completed-cohort root is solved directly, and its item-day clustered bootstrap
is deterministic.

Evidence, from the existing ledger and market cache (no new data collection):

    /private/tmp/flip-calibrate-audit calibrate-fill -c config.yaml \
      --end-ts 1787866800 --json

Both configured windows are currently 1.5h. Among fully covered, nonzero-touch
offers, the buy cohorts were 162 completed within / 51 cancelled within / 33
completed after / 8 cancelled after / 28 still open; sell was 288 / 40 / 22 /
4 / 45. The
completed-within diagnostic did not reach zero bias even at c=1 on either leg,
which demonstrates how strongly that cohort selects easy fills rather than
identifying a population capture rate.

The eligible-offer bounds tell the useful part of the story. Buy zero bias can lie
between the upper-bound crossing at c=0.02..0.05 and the lower-bound crossing at
c=0.125..0.15. Sell can lie between c=0.05..0.075 and c=0.10..0.125. Those
ranges overlap substantially, so this sample does not establish separate buy
and sell rates. At the live constants, buy c=0.15 has bias bounds
**+0.0088..+0.1716** and sell c=0.22 has **+0.0596..+0.1302**: both overpredict
filled fraction even at the favorable endpoint of the censoring bounds. The
linear-time sensitivity is more pessimistic still and is not treated as a
measurement. Coverage is itself a limitation: 397 buy and 585 sell offers were
discarded for incomplete market windows, so these bounds describe the auditable
subset, not every operator offer.

Decision: keep `BuyQueueShare=0.15` and `SellQueueShare=0.22` temporarily, per
operator preference; there is no hard promotion/rollback gate. This is an audit
and reporting repair only: recommendation behavior and journal semantics remain
unchanged at 12. The direction of the split remains plausible, but 22% is not
validated by the current offer history. Revisit after more fully covered offers
accumulate, using the reported bounds rather than the completed-only point.

Validation: `go test ./internal/...`, `go vet ./...`, and the full `e2e/` suite
all pass.

---

## 2026-08-27 — NOT SHIPPED: wider price grid (`--wide-grid`, default off)

Read this before attempting price-level work again. Nothing in the default
path changed; this entry exists so the negative result is not re-discovered.

Design: `plans/done/2026_08_27-price-grid.md`. Evidence and outcome: `plans/done/2026_08_27-price-grid-log.md`.
Reproduce in one command: `flip backtest --source db --wide-grid`.

Trigger: `QGrid`'s five quantiles are taken from an item's own traded-price
series, which is a 5-minute volume-weighted CENTROID whose dispersion is far
smaller than the bid-ask spread. So the price search explores a small minority
of the spread, and for a large share of items it collapses to ONE integer —
no price search at all. Law rune's five q points are all 124; the grid cannot
express "bid 125", and on a 124gp item with a 2gp margin that is the whole
decision.

Built: spread-anchored levels (`SpreadAlphas`) unioned with `QGrid`, paired by
CROSS PRODUCT over the union of both grids' levels, behind
`evaluate.EvaluateWideGrid` and `--wide-grid`, default off.

(The first cut paired levels diagonally and was nearly inert: that spends the
same fraction of the spread on both legs at once, leaving margin
`spread*(1-2a)`, which after rounding and tax is almost always <= 0. Law rune
produced nothing tradable. Three independent checks found it. The cross product
is the fix and it works — Demon tear moved buy 267 -> 269 with the sell
unchanged, which the diagonal could not express.)

Result: **the mechanism works and loses money.** 3 of 20 chosen shortlist plans
came from the new levels, so the "grid widens but is never used" failure did
NOT occur. But `backtest --source db` — a VALID instrument here, price
selection with a grader exogenous to it, unlike a capture change — is negative
and stable across three windows:

    end-ts        GP/cycle off -> on       delta
    1787799000    84,557 -> 72,528        -14.2%
    1787600000    86,118 -> 74,782        -13.2%
    1787400000    96,910 -> 81,497        -15.9%

Profitable cycles 90% -> 85%; max drawdown 16% worse.

The widened shortlist's summed score ROSE +7.1%. That is not evidence: an
argmax over a superset can only be >= the argmax over the subset, so a score
gain is guaranteed by construction. It measures the search, not the market.
Do not accept a score improvement as validation of a search-space change.

Why it loses: touch and fill did not degrade (predicted buy touch 94% -> 95%,
realized 90% -> 91%, qty filled flat at 65%). The model is right about whether
the aggressive prices fill and wrong about what they are worth — it buys
higher, fills as well, and gives up more margin than it gains in volume. The
volume gradient it optimises against comes from `avg_low <= L` counting a WHOLE
bucket, so one gp flips entire buckets from zero to full: an artifact of where
the 5m centroid falls, not real accessible depth.

Do not retune `SpreadAlphas`. The alphas are not the defect; the volume term
they are optimised against is.

Standing finding: two independent changes have now failed on the same wall —
the rejected capture ramp (`queue-priority-ramp` @ 27465ea) tried to grade
WITHIN a price level, this tried to search ACROSS price levels. Both were
defeated by the 5m centroid feed not carrying sub-bucket price structure. The
next attempt in this area should target the MEASUREMENT, not the search and not
the scoring.

---

## 2026-08-27 — SHIPPED: build the ruler, then split the queue share (semantics 11 → 12)

Historical note: the calibration claims in this entry are superseded by the
audit above. The implementation history remains useful; the old point estimates
do not.

Trigger: operator asked to make `QueueShare` price-sensitive — "with a
competitive offer, a bid should jump to the head of the queue". Built that
(a per-bucket priority-depth ramp), measured it, and REJECTED it. The
investigation found the more important problem underneath.

Plan: `~/.claude/plans/` (fill-calibration). Rejected work preserved on
branch `queue-priority-ramp` @ 27465ea — do not merge, do not retune.

### What was wrong, in order of importance

1. **This repo had no valid instrument for a fill-model change.** `flip
   backtest --source db` grades the replay with `estimators.ReplayFillRate`
   (0.10), a flat scalar a capture change does not touch: raise the model's
   capture and it orders bigger while the grader still fills 10% of touched
   flow, so the grade falls BY CONSTRUCTION. Not a biased ruler — not a
   ruler. It showed −2.2% GP/cycle on a change that was fine.
2. The ad-hoc instrument used instead was confounded. Realized capture was
   `F/V`, and every regressor tested co-varied with `V` —
   `Spearman(F/V, qty_total/V) = +1.000` on completed offers, purely from
   the shared denominator. It also conditioned on offers ending INCOMPLETE,
   which selects capture upward ~3x (median 0.53 incomplete vs 0.18
   completed). Two null/negative results from it were artifacts.
3. The ramp itself was degenerate, not merely mistuned. `priorityScale` is
   MAD over bucket-average prices, which on integer prices takes only the
   values `1.4826 × {0, ½, 1, 2, ...}`: **31 of 120 sides measured were
   exactly 0**, where the mechanism silently no-ops. Law rune has bid scale
   0 and ask scale 1.4826, so its buy ladder was untouched while its sell
   ladder inflated 2.6x on an integer coin-flip — that, not queue priority,
   was the entire cause of it running to its 18,000 buy limit at 23%
   completion.

### Change

- **New `flip calibrate-fill` (`internal/calibrate`)** — the ruler. Scores
  predicted vs realized fill fraction over a FIXED window from each offer's
  post time. Three properties make it valid: `pred` and `real` share no
  denominator, nothing conditions on the offer failing, and the window is
  exogenous so duration cannot leak into both sides.
- **`QueueShare` (0.15) → `BuyQueueShare` (0.15) + `SellQueueShare` (0.22).**
  One constant was serving two legs that calibrate ~1.3x apart.
- `.claude/skills/ab-compare/SKILL.md` — fill/capture changes carved out of
  the `--source db` rule, with an explicit "never couple `ReplayFillRate` to
  model capture" warning (the package doc split them deliberately).

### Evidence

`flip calibrate-fill`, zero-bias crossing, stable across three data windows:

    leg    n     zero-bias rate
    buy    383   0.172 / 0.178 / 0.183
    sell   491   0.221 / 0.220 / 0.246

**Select on zero-bias, NEVER on the MAE minimum.** The same sweep's MAE is
minimised near 0.40 (buy) and does not turn over at all on the sell leg —
still falling at c=1.00, where bias is +0.125. That is an artifact: 69% of
scored buy offers and 79% of sell offers completed outright and sit at
exactly 1.0, and `pred` is clamped at `min(1,...)`, so over-predicting is
free on that majority while the partial-fill tail accumulates bias. The
command prints the endpoint-mass fractions and marks the crossing so the
next reader cannot fall into it.

Buy left at 0.15 despite reading ~0.175, deliberately: it keeps this
stratum attributable to one leg, and under-capture sizes orders smaller.
Recorded follow-up, not an oversight.

### Validation

Both guardrails PASS.
- **Law rune** (the case the rejected ramp broke): qty 4,238 → 6,623, NOT
  the 18,000 buy limit. Sell capacity 6,163.7 → 9,040.4 = exactly 1.467x,
  the 0.22/0.15 ratio. Buy capacity byte-identical. Still finishes 97% of
  the time. The interior maximum `plans/done/2026_08_26-sell-leg-fill.md` exists to create
  survives.
- **Thin items**: zero shortlist rows at qty ≤ 2. Shortlist passed 28 → 27.

Unexpected and worth noting: **the chosen PRICE moved on 10 of 14 common
shortlist items** (median q 0.15 → 0.20), in mixed directions. Size and
price are chosen by one objective, so a deeper sell ladder relocates the
argmax in price as well as size. The rejected ramp — built specifically to
move price selection — moved 1 item of 18. A single constant on one leg did
what the whole mechanism could not.

Tests: `go vet ./...`, `go test ./internal/...`, and the full `e2e/` suite
all green. Fixtures re-baselined as reviewed diffs (3 lines across
`size_qty.json` + `replay_core_parity.json`; `full_flow` deliberately
unmoved), plus the two e2e goldens with rationale notes.

Rollback: `SellQueueShare` → 0.15, which restores single-rate behavior
exactly. `flip calibrate-fill` is additive and can stay.

---

## 2026-08-26 — SHIPPED: the sell side saturates (semantics 10 → 11)

Trigger: `plans/done/2026_08_26-order-size-time.md` fixed the buy leg and named this as
next. Two loose ends from that change land here — the objective had no peak
because the sell leg did not depend on the position size, and the stuck
share ROSE in two of three validation windows because the tool was sizing
up into a sell side that never charged it for doing so.

Plan: `plans/done/2026_08_26-sell-leg-fill.md`. Evidence log: `plans/done/2026_08_26-sell-leg-fill-log.md`.

Evidence (phase 0): the operator's own terminal sell orders in `ge_offers`,
2026-08-06..26, login-stamped batches dropped, 626 rows scored against
`market.db`. 30% end incomplete. Below a thousand units those sold NOTHING
(median filled fraction 0.00) — a price failure, which a touch probability
already models correctly. At ten thousand units and above they sold 43% of
the position — a depth failure the model had no term for. The sell-leg TIME
charge is 1.5x too small at 10k+ and 1.5-2x too LARGE below 1k, the
signature of a charge that does not depend on size at all.

Change:
- `estimators.SellFillCurve`, over the conditioning population `RoundTrip`
  already builds (builder extracted, not duplicated — `round_trip.json`
  staying green is the proof nothing moved).
- `Quote.value(units)` splits sold/stuck PER UNIT over that ladder, instead
  of all-or-nothing at `p_sell_lcb`. Reduces to the old expression exactly
  where the sell side absorbs the whole position.
- New `evaluate.PartialMarkoutFrac` (-1.27%): leftover inventory in the
  branch where the ask WAS reached marks out at half the fully-stuck rate.
  Measured, training ticks only: -0.0127 (n=1,493) against -0.0224
  (n=4,233) for positions that sold nothing.
- `SizeQty` will not settle on a size expecting less than one whole unit
  while a fillable size is on the grid — the check table's own
  `expected_fill` rule, applied where the size is chosen.
- `panel.realizedSlotHours`' sell leg corrected to charge the full window
  unless the position sold completely, matching the buy-leg correction from
  the previous entry. Every number below is on that stick, and the
  pre-change baseline was re-measured on it.

NOT changed: `slot_hours`. The sell leg's time is still charged to the first
sell touch. That half was built, measured and rejected — see below.

Validation: panel at `end_ts=1787625000`, 410 ticks, three disjoint
windows, 2.5h embargo. Control 13,122 / 17,911 / 8,931 gp/slot-hr.

| arm | w1 | w2 | w3 | mean |
| --- | --- | --- | --- | --- |
| money only (SHIPPED) | +1,845 | -1,708 | +181 | **+106** |
| time only | -827 | +707 | -854 | -325 |
| both | -1,436 | -1,280 | -2,467 | -1,728 |

Pre-registered read was "stuck share falls without gp/slot-hr falling". The
shipped arm passes it, marginally: stuck share 10.6→8.3%, 9.7→9.7%,
13.6→13.5%; gp/slot-hr flat on average but DOWN 10% in window 2. The
mechanism evidence is the stronger part — realized sell fraction up in all
three windows (0.773→0.795, 0.704→0.731, 0.636→0.722) and drawdown down in
two of three (0→8.8k, 44k→14k, 115k→93k).

The time arm was rejected on the 2x2: negative alone and much worse in
combination, since both charges penalise size and compound. `SellH` is
still computed and printed by `flip explain`, because the defect it
addresses is real and the harness may be unable to see the benefit — its
realized sell leg is nearly a constant, so a position that clears faster
earns almost no credit there.

Where it lands: the sell side is the thinner of the two for 67% of panel
candidates. Law rune goes from its full 18,000 buy limit to 2,712 units;
ordering the limit now scores -8,466 gp/slot-hr. Nature rune, whose sell
side is deeper than its buy side, still orders the full 18,000.

Tests: `go test ./internal/...`, `go vet ./...`, `cd e2e && go test ./...`
all green. Fixtures re-baselined deliberately: `size_qty.json`,
`constants.json`, `replay_core_parity.json`, both `run_shortlist` goldens.
`round_trip.json` unchanged, by design.

---

## 2026-08-26 — SHIPPED: the order size is chosen, and both money and time depend on it (semantics 9 → 10)

Trigger: `plans/done/2026_08_26-order-size-time.md`, itself the design step
`plans/done/2026_08_25-time-to-fill.md` asked for. The tool sized an order to consume the
entire buy window, then charged it a few minutes of slot time.

Plan: `plans/done/2026_08_26-order-size-time.md`. Evidence log:
`plans/done/2026_08_26-order-size-time-log.md`.

Evidence (phase 0, measure-before-you-change): the operator's own filled
buy orders in `ge_offers`, terminal rows only, joined to `market.db` over
2026-08-06..26 (443 rows after dropping login-stamped `posted_at_ms`
batches). Realized buy-leg hours, capped at the horizon, over the hours the
model charged:

| population | n | under-charge |
| --- | --- | --- |
| all terminal buys | 440 | 1.6x |
| `qty_total` < 1,000 | 309 | 1.5x |
| `qty_total` 1k–10k | 56 | 1.0x |
| `qty_total` >= 10k | 75 | **3.0x** |

Change, in four shipped parts:

1. `estimators.FillCurve` / `FillLadder` — E[units acquired | touched] and
   the median time to fill the WHOLE order, over the same censor-safe start
   population `TouchStats` builds, pinned against `SimulateFlip` start by
   start (`TestFillCurveMatchesSimulateFlip`).
2. `Quote.Units()` reads the fill ladder instead of `Qty`, so profit is
   paid on what the market supplies. `CycleProfit` runs its cycle-sized
   order through the same model. New `expected_fill` check: the order must
   expect at least one whole unit.
3. The buy leg of `Quote.SlotHours()` reads the whole-order fill time
   instead of the first-touch wait. `BuyWaitH` stays published; it is still
   the right answer to "is this price competitive", it is simply not the
   slot cost.
4. `SizeQty` searches a geometric grid of candidate sizes for the best
   `Quote.Score()` instead of computing
   `min(limit, max(QueueShare*full_flow, min(full_flow, 8)))`.
   `ImpactFreeUnits` deleted. New constants `SizeSearchRatio` (1.25),
   `SizeSearchOvershoot` (2.0), `SizeSearchMinGain` (0.02).

`SizeSearchMinGain` exists because the plan's premise was wrong about the
shape. The plan expected a flattening numerator over a rising denominator
to give the score an interior peak. Measured, it does not: the slot cost
saturates too (the buy leg cannot exceed the horizon — the operator frees
the slot at their deadline either way), and it is stepped, because the fill
time is a median that moves in whole 5-minute buckets. So gp/slot-hour
rises overall, dips at each step, and goes exactly flat — Nature rune, buy
limit 18,000, reads 3,778 gp/slot-hr at 16k units, 7,891 at 131k, and 7,891
at 262k and every size beyond. There is no single maximum to find.

The rule is therefore "take the smallest size that reaches the flat top,
within the model's resolution", where 2% sits just under the fill ladder's
own 33-band resolution. **It rarely binds.** For any item whose GE buy
limit is reached before the curve flattens — most of them — the limit is
the answer and the rule never fires. Sizing a liquid item to its full buy
limit is the correct call under this model and is what the tool now does.

The reason the curve flattens instead of turning over is a known gap, not a
fact about markets: the SELL leg of `slot_hours` does not depend on the
order size at all. Nothing yet says a large position is harder to unload
than a small one. That is the next document, and it may give the objective
a real maximum.

Validation: `internal/experiment/panel` pinned at `end_ts=1787625000`, 415
ticks, three disjoint windows, 2.5h embargo.

FIRST, a correction to the measuring stick. `panel.realizedSlotHours`
charged the buy leg at the FIRST TOUCH — the same defect under repair, in
the direction that flatters the fix. It now charges the full horizon to any
order that did not fully fill. The pre-change baseline was re-measured on
the corrected stick, so this is like for like:

| window | before | after | absolute | percent |
| --- | --- | --- | --- | --- |
| 1 | 7,284 | 15,176 | **+7,892** | +108% |
| 2 | 4,933 | 23,731 | **+18,798** | +381% |
| 3 | 3,967 | 10,802 | **+6,835** | +172% |

Mean absolute +11,175 gp/slot-hr; mean excluding window-3 +13,345 — up in
all three and LARGER without window-3, the opposite of the
small-denominator pattern that sank the state-correction result. Drawdown
improved in both windows that had any (358k → 44k, 208k → 115k).

Against it: the stuck share ROSE in two of three windows (5.0% → 10.1%,
8.0% → 9.4%), falling only in the third. Larger orders end the window
half-filled more often. gp/slot-hr is up despite the mark-out charge
already pricing that branch, but it is the honest cost of sizing up, and it
is where the sell-leg work should expect to find something.

Where it lands: sizing moves in BOTH directions. Liquid commodities size up
toward their buy limit (Law rune 17,114 → 18,000; Water rune 28,033 →
49,355 in the e2e corpus); thin expensive items collapse (Abyssal whip 8 →
1, Dragon claws 2 → 1 and then rejected at `expected_fill`). The tradable
candidate pool shrank 17,912 → 14,343.

Also: `go test ./internal/...` and the full `e2e/` suite pass. Goldens
re-baselined in `e2e/testdata/golden/`, `internal/evaluate/testdata/
evaluate_cases.json`, `size_qty.json`, `constants.json`, and
`internal/backtest/testdata/replay_core_parity.json`.

Caveat that has not changed: `flip grade`'s buy-wait calibration compares a
predicted first touch against a realized first touch. It will go on looking
correct while the slot sits busy. Do not read it as evidence about the slot
cost.

## 2026-08-26 — harness: one objective, in one place (no behaviour change)

Trigger: `plans/done/2026_08_26-order-size-time.md` phase 1. `internal/experiment/panel`'s
`BaselineScore` was a hand-written copy of `evaluate.Quote.Score()` and had
drifted — it was the objective as it stood BEFORE the mark-out charge, so
the control arm of every comparison run through the harness was a strategy
the tool no longer shipped. There were four copies in total.

Change: `panel.Sample` carries the whole `evaluate.Quote`; `BaselineScore`
is `s.Quote.Score()`. Arms perturb inputs rather than re-implementing the
objective, and an arm whose formula a Quote cannot express gets one named
seam, `panel.ScoreWithPerUnitDelta`. `markout` was rewritten onto it.
`internal/experiment/statecorr` deleted (a closed, rejected experiment
carrying a hardcoded inversion of `quoteAt`'s slot-hours expression that
the order-size work invalidates — its WRITING is kept and annotated).
Shared env vars renamed `STATECORR_*` → `PANEL_*`.

Validation: `TestBaselineScoreIsShippedScore` pins the control to the
shipped strategy across a spread of quotes including negative-profit ones.
The `markout` driver re-run at the same pin reproduces its conclusion: arm
A (flat charge) is now the control EXACTLY in all three windows, because
the fraction it fits IS the shipped constant and the seam makes that a zero
delta; arm B still fails to beat it. Full table in
`plans/done/2026_08_25-markout-charge-log.md`.

No shipped behaviour change.

## 2026-08-25 — SHIPPED: mark-out charge on the stuck branch (semantics 8 → 9)

Trigger: the integration of the experiment that passed earlier the same day
(entry below, which stays as the accurate record of the pre-ship state).
Plan: `plans/done/2026_08_25-markout-charge-ship.md`.

Change: `evaluate.StuckMarkoutFrac = -0.0245`, a named code constant.
`Quote.EProfit` and `Quote.CycleProfit` both become

    units * p_buy_lcb * [ p_sell_lcb * net_unit
                        + (1 - p_sell_lcb) * StuckMarkoutFrac * buy ]

sharing an unexported `markPerUnit()` so the `min_profit` gate can never
judge an uncharged profit the ranking then spends. `SlotHours` is
untouched — the stuck branch already paid for its time there; this adds the
money it was missing. `EProfit`/`Score` can now be negative; both are only
ever compared, and the display paths render negatives correctly.
`flip explain` prints the two branches and the charge. `cliSemantics` 8 →
9, for two independent reasons: `e_profit`/`score` mean something different,
AND the candidate population changed.

The experiment's arm A (flat fraction) shipped alone; arm B
(per-liquidity-quintile) lost in all three windows, so no fitting machinery
ships. Experiment 1 (state correction) is deliberately NOT part of this —
see "Why not both" in the ship plan; the two interact through the very
`(1 - p_sell_lcb)` term this charge is weighted by.

### Validation

`go vet` clean; `go test ./internal/...` and `cd e2e && go test ./...` pass.
Fixtures re-baselined deliberately (`internal/evaluate/testdata/
evaluate_cases.json`, `internal/backtest/testdata/replay_core_parity.json`,
`e2e/testdata/golden/run_shortlist{,_seeded}.json`, the inline backtest
constants in `e2e/cli_backtest_test.go`).

`flip backtest --source db` on the full collected `market.db`, 647 cycles,
same config both sides:

| | before | after |
| --- | --- | --- |
| GP/cycle | 10,926 | **16,073** (+47%) |
| Total | 7,069,422 | **10,399,801** (+47%) |
| Max drawdown | 238,356 | **172,645** (−28%, better) |
| Profitable cycles | 48% | 51% |
| Sell touch realized | 84% | **88%** |
| Sell touch predicted | 90% | 97% |

The realized sell-touch rise is the mechanism working: fewer stuck
positions. But note the predicted/realized gap WIDENED, 6pts → 9pts. The
charge makes the model select better without making it better calibrated,
which is exactly caveat 2 below.

### The two population effects the experiment could not test

The panel scored one already-chosen quote per candidate. Live, the charge
also feeds best-`q` selection, the `min_profit` gate, and the post-budget
re-check. Both were measured on a live `flip run` (200 evaluated) plus
`flip explain --json` over the union of the two shortlists (30 items):

- **Admit set: 101 → 54 items pass.** The tightened gate roughly halves the
  passing population. Larger than "conservative in direction" suggested.
- **Selected `q` changed on 9 of 30 items (30%).** This is NOT small; the
  live change does more than the experiment measured, and the ship plan
  pre-registered saying so if it was large. The direction also corrects the
  plan's guess: the charge pushes the grid search toward WIDER spreads
  (q 0.50 → 0.10 on six items) chasing `net_unit`, not toward safer quotes.
  Mean `p_sell_lcb` of the chosen quote FELL, 0.753 → 0.677. Two items
  (Master wand, Rune pouch note) now pick a quote at `p_sell_lcb` ≈ 0.03 /
  0.00; both are then rejected at `min_profit`/`liquidity`, so nothing
  reaches the shortlist, but the quoter reaching for them is worth watching.
- The gate is not monotone per item, either: Blood moon chestplate went
  from `drift_guard`-rejected to passing, because `drift_guard`'s threshold
  scales with `net_unit` and the wider spread raised it.

### Shortlist

Live top-20, same 5m window both sides. 7 of 20 rows replaced. Every
surviving row's score fell (−3% to −65%), most where margin is thin
relative to price: Zombie axe −65%, Brimstone ring −60%, Abyssal dagger −45%.
Cheap thick-margin runes barely moved (Rune arrow −3%). Promoted in their
place: Law rune, Air rune, Coal, Chaos rune, Blood moon chestplate, Dragon
harpoon, Regen bracelet. Guardrails hold: Topaz ring still rejected
(volume_concentration), Wizard boots still passes, Verac's helm unchanged
(divergence).

### Caveats — read these before trusting the size of the effect

1. **Three windows is three observations, not 31,292.** Every paired
   bootstrap CI in the experiment includes zero: [−144, +2652], [−577,
   +8346], [−1768, +4369]. The direction is consistent in all three; the
   magnitude is not established. Total out-of-sample time is ~21 hours, all
   of it 2026-08-23/24. The +47% backtest above is one more simulated
   replay, not independent live evidence.
2. **The charge is under-sized at its own measured value and must NOT be
   inflated to compensate.** `markout-calibration.txt`: charged P(stuck)
   0.118 against an actual 0.151 (1.27×); charged mark loss 1.14× short.
   The gap is in `p_sell_lcb` being overconfident, not in the fraction. The
   sensitivity sweep scores larger charges (−10%, −20%) better still — that
   is the tempting wrong move, patching the wrong term with a number
   nothing measured. −0.0245 is the value that was measured.
3. Window 3's drawdown got 2.4× worse (267k → 638k) while its P&L rose. The
   pre-registered criterion allowed it (drawdown no worse in 2 of 3). It is
   the one number to watch.

Watch: once semantics-9 runs accumulate and `flip collect` covers their
outcome windows, `flip grade` answers what 21 hours of simulated fills
cannot — does the stuck share actually fall in live trading, and does
realized gp/slot-hr actually rise.

Rollback: `StuckMarkoutFrac = 0` reproduces the old expression exactly
(pinned by `TestMarkoutZeroReproducesOldEProfit`). A real revert should also
drop the semantics stratum back, so bad semantics-9 rows are not graded as
if they meant something.

## 2026-08-25 — mark-out charge: PASSED, ready to integrate (not yet shipped)

Trigger: the state-correction post-mortem attributed the strategy's losses.
`buy_only` rows are 15.1% of trades and -9.26M gp, all of it
mark-to-market, and the mark-out is ONE-SIDED: median -2.33% with p90
exactly +0.00%. A stuck position is essentially never marked above cost.

Defect: `Quote.EProfit` is `net*qty*p_buy_lcb*p_sell_lcb`. The
`(1-p_sell_lcb)` branch — buy filled, sell did not — contributes ZERO.
`SlotHours` charges that branch for its time; nothing charges it for money.

Change: **none yet.** The experiment passed; integration is a separate,
semantics-bumping change and has not been made. `internal/evaluate` is
untouched.

Pre-registered in `plans/done/2026_08_25-markout-charge.md` before any arm ran; result in
`plans/done/2026_08_25-markout-charge-log.md`. Harness: `internal/experiment/markout/`,
built on the shared `internal/experiment/panel/`.

Arm tested: add `(1 - p_sell_lcb) * mark_per_unit` to the expected-profit
expression, with `mark_per_unit` estimated on each window's TRAINING split.

Result — all five criteria pass, on the same pinned panel, the same three
disjoint windows and the same embargo as the rejected state-correction
experiment:

- gp/slot-hr up in 3/3 windows: +910, +3,977, +1,332 absolute
  (+7.6%, +21.6%, +78.1%).
- Mean absolute +2,073, and +2,444 EXCLUDING window-3 — larger without the
  small-denominator window, the opposite of the pattern that sank the last
  experiment.
- Drawdown no worse in 2/3 (window-3 worse: 267k -> 638k).
- Mechanism holds: stuck share falls in 3/3 (6.6->4.1%, 9.6->7.2%,
  24.5->20.1%); rank shift is monotone in liquidity, thin quintiles down
  12-27 places, thick up 24-34.
- Beats the blunt thin-exclusion control arm (+2,073 vs -248), which was
  the falsification check: if "just avoid thin items" did as well, the
  mark-out framing would have earned nothing.

The flat single-fraction arm beats the per-liquidity-quintile arm. Fitted
values are -0.023 to -0.031 across quintiles and ~-0.0245 in every window,
so one named constant is enough. Ship the simple one.

Sensitivity: sweeping a FIXED fraction gives a positive mean and 3/3 wins
everywhere from -0.01 to -0.20. Not a knife-edge parameter. The apparent
peak at -0.10 is one window's artifact and should not be chased.

Charge size check: over the control's own selections the term predicts
-10.66M against an actual -12.19M, a ratio of 1.14x. It is slightly SMALL,
and the reason is the known `p_sell` overconfidence (predicted 81%,
realized 59%), not the mark-out fraction. Do NOT raise the fraction to
compensate — that patches the wrong term.

Useful rule that falls out: a flip needs `p_sell > m/(n+m)` for mark-out m
and margin n. At 2.45%, a 1% margin needs P(sell) above 71%; a 5% margin
needs 33%. The current model never asks this.

Integration plan (see the log): `MarkOutFrac = -0.0245` as a named constant
in `internal/evaluate`, extend `EProfit` and `CycleProfit`, split the two
branches in `flip explain`, bump semantics 8 -> 9, re-baseline e2e goldens.

Watch: window-3's drawdown, and whether the stuck share stays down once the
change is live and the operator is trading it rather than a replay.

## 2026-08-24 — state-conditional probability correction: REJECTED (no change shipped)

Trigger: a request to test whether a conditional correction on top of the
existing VWAP-level model — keeping `cleanLevel` and the q-grid, adding a
probability adjustment based on market state at quote time — beats the
control. `flip grade` at semantics 8 showed the headroom: P(sell|buy)
predicted 81% against a realized 56%.

Change: **none.** The correction failed 4 of 5 pre-registered criteria and
was not integrated. `internal/evaluate` is untouched.

Design and criteria were frozen in `plans/done/2026_08_25-state-correction.md` BEFORE any
model was fit; the result is in `plans/done/2026_08_25-state-correction-log.md`. Harness:
`internal/experiment/statecorr/` — imported by nothing, drivers gated on
`STATECORR_OUT`, numerics unit-tested in the ordinary suite.

*Appended 2026-08-26:* the harness package was deleted (see
`plans/done/2026_08_26-order-size-time.md` phase 1 and the note in
`plans/done/2026_08_25-state-correction-log.md`); it carried a hardcoded inversion of
`quoteAt`'s slot-hours expression that the order-size work invalidates. The
shared env vars are now `PANEL_OUT` / `PANEL_END_TS`. The result reported
above is unchanged.

Evidence: panel pinned at `end_ts=1787625000` — 415 ticks (08-16..08-25),
31,292 tradable labelled candidates, three DISJOINT out-of-sample windows,
2.5h embargo between splits, control probabilities recomputed at every tick
rather than read from journal.db (semantics 1–8 columns do not share a
meaning).

Result:

- gp/slot-hr −8.7% / −3.1% / +137.5%. FAIL (met in 1 of 3).
- Drawdown worse in 2 of 3. FAIL.
- Calibration improved everywhere: buy ECE 0.137–0.154 → 0.053–0.066, sell
  ECE 0.233–0.327 → 0.062–0.129, Brier better on both sides in all three
  windows. PASS, and the only reproducible effect here.
- Low-volume/high-margin segment lost 50.8% and 2.1% against a 2% tolerance.
  FAIL.

The paired block bootstrap (resampled by ITEM, because one item recurs
across hundreds of overlapping 2.5h windows) contains zero in all three
windows. Window-3 carries the entire apparent gain, and it is a regime, not
an effect: the control's own gp/slot-hr is 11,926 / 18,408 / **1,705**
across the three windows, and every intervention tested — the correction,
the ablation, an unrelated thin-segment exclusion — looks excellent in
window-3 and bad elsewhere.

Ablation worth keeping: isotonic recalibration alone captures most of the
ECE gain but gives +3.3% / −10.4% / −107.3% on gp/slot-hr and a
consistently worse Brier than the full model. So recalibration cannot ship
as a standalone tweak either.

METHOD NOTE, applies to all future A/Bs: `market.db` and `journal.db` are
LIVE — a collector appends 5m buckets and the web scheduler journals runs
while an analysis is running. An unpinned panel is not reproducible; two
builds an hour apart moved a control result 9% and flipped the primary
metric's sign in two of three windows. Pin an explicit `end_ts` and compare
only numbers built from the same one. An earlier unpinned run of this very
experiment reported +25.4/+7.0/+85.4 and was wrong.

Attribution of where the money actually goes (whole panel, control,
unrestricted selection: 2,877 trades, +11.83M, 5,791 gp/slot-hr):

- `buy_only` is 15.1% of trades and −9.26M, ALL of it mark-to-market, versus
  filled rows at +21.09M. The mark-out is one-sided: exit-vs-buy median
  −2.33% with p90 exactly +0.00%. A stuck position is essentially never
  marked above cost — the signature of adverse selection.
- Among filled rows, mean `bought/qty` is 0.940 overall but **0.324** in the
  low-volume/high-margin segment: `full_flow` overestimates fillable
  quantity ~3x for thin items.
- That segment is 12.2% of trades at −4,957 gp/slot-hr, but EXCLUDING it
  out-of-sample gives −8.5% / −3.5% / +53.0% — same window-3-only pattern,
  CIs straddling zero. It loses money and dropping it does not reliably
  help.

Watch: (1) nothing charges for the mark-out — a leg that fails to sell is
priced as time in `SlotHours`, not as loss, and that is the largest single
loss channel. (2) `full_flow` for thin items is a self-contained sizing bug
with an obvious test: predicted vs realized `bought/qty` by flow decile.
(3) Regime dominates; a nine-day panel cannot settle a 5% ranking question.

## 2026-08-15 — Buy-limit-aware profit gate; gp/slot-hr stays the sole ranking (semantics 6)

Trigger: feedback 2026-08-15 (min_profit_per_slot removes fast, thin-margin flips
with a high gp/slot-hr — Snakeskin bandana 586 gp/slot-hr, Headless arrow 293 —
because the floor judges one queue-share-capped shard, not a full cycle).

Change: `flip/evaluate.py` — new `Quote.cycle_profit(limit)` method:
`min(buy_limit, full_flow) × net_unit × p_buy.lcb × rt.est.lcb`, i.e. the profit
for one full buy-limit cycle using the Change-3 conservative (Q25) flow, not the
queue-share-capped `qty`. Both floor check sites now use it instead of
`e_profit`: the `min_profit` check in `evaluate()`, and the gold-scale-down
re-check in `allocate()` (the re-check floors on the item's per-cycle capacity,
not the gold-scaled row's `e_profit`, so a tight budget on one row does not
itself fail the gate). `score` (gp/slot-hr) is untouched — still the sole sort
key; this only changes which items clear the floor. `min_profit_per_slot` keeps
its operator key and default; `flip/config.py` documents the new per-cycle
meaning. `PLAN.md` §2.4/§2.6 updated. SEMANTICS stays 6 (bumped in Change 1).

Validation: pytest 353 → **358 passed** (+5 `TestCycleProfitGate`: the formula
in isolation, the evaluate()-level gate passing on cycle_profit where e_profit
alone would fail, still rejecting above both, the allocate() re-check surviving
a gold scale-down that fails e_profit alone, and still dropping when
cycle_profit itself is too low). Backtest `--source db` before/after (same
755.9h collected-data replay, 179 cycles both): GP/cycle 70,211→67,025 (−4.5%),
total P&L 12.57M→12.00M, **max drawdown 80,237→56,200 (−30%)**, buy-touch
realized 95%→94%, sell-touch realized 96%→97% — item-mix churn from admitting
more thin-margin/fast items, not a regression (drawdown improved, sell-touch
improved). Controlled single-fetch comparison (one live API pull, both formulas
evaluated in-process to remove market drift): of items reaching the min_profit
check, old-formula pass 56 → new-formula pass 74, **18 flips, all FAIL→PASS,
zero PASS→FAIL** — Smoke rune, Earth rune, Bolt rack, Adamant dart, Amethyst
broad bolts, Dust rune, Tarromin (fast/thin-margin commodities) and Verac's
helm, Guthan's platebody (gear) now clear the floor; e.g. Smoke rune e_profit
9,978 vs cycle_profit 37,053 against a 10,000 floor. Live `flip explain` on
Snakeskin bandana / Headless arrow: still REJECTED at `min_profit` under
current live market conditions (their live conservative flow and LCBs are much
thinner now than the plan's 7-day-median analysis implied), but cycle_profit is
now well above e_profit for both (bandana 2,965 vs 1,548; arrow 692 vs 104) —
moving in the intended direction, just not enough to clear the floor today.
Sort order confirmed monotonic non-increasing by `score` in the live shortlist
CSV — ranking mechanism unchanged.

Watch: the 18 newly-admitted fast/thin-margin items are worth a `flip grade`
check once semantics-6 rows age past `horizon + sell_window`, to confirm their
realized fill rate matches the (already-LCB-haircut) prediction. If the drawdown
improvement in the db backtest doesn't hold up live, the next lever is
`min_profit_per_slot` itself (an operator key), not re-coupling the floor to
`qty`.

## 2026-08-15 — Prefilter uses a multi-hour history, not one snapshot (semantics 6)

Trigger: feedback 2026-08-15 (prefilter pass-rate median 50% among recommended
items; 25% passed in <30% of hours — lucky-hour picks; 95 never-recommended items
passed more reliably than the median recommendation). Named misses: Draynor manor
teleport (tablet), Zombie helmet, Apples(5).

Change: `flip/evaluate.py` `prefilter` takes a `store` (MarketStore) argument and,
for any item with at least `PREFILTER_MIN_HISTORY_HOURS` (24) of data in the last
`PREFILTER_WINDOW_HOURS` (168), gates on the PERSISTENCE of its hourly gates —
volume, edge-flow, and net margin — keeping it if it cleared them in at least
`PREFILTER_PASS_FRACTION` (0.5) of the hours it has data for. Items with thin
history, and every item when no store is supplied (`flip explain`, tests, a cold
DB), fall back to the original single-snapshot `/1h` gate; short history never drops
an item on its own. The per-hour gate is factored into `_hour_gate` and shared by
both paths, so the thresholds stay identical. New `flip/store.py` `hourly_metrics`
rolls the 5m grid up to per-hour `(ask_vwap, bid_vwap, volume)` in one SQL scan.
Both callers updated: `flip/cli.py` (`_run_pipeline`) and `flip/backtest.py`
(`_run_api`) open `MarketStore(cfg.db_path)` and pass it. Window/pass-fraction/
min-hours are named constants in `flip/evaluate.py`. Bumped `SEMANTICS` 5 → 6
(`flip/cli.py`) — this change lands first, so the bump ships here; `flip grade`
won't blend pre/post-change strata.

Validation: `uv run pytest` 341 → **350 passed** (+9: 6 `TestMultiHourPrefilter`
covering persistent-kept / lucky-hour-cut-despite-good-snapshot / exactly-at-
pass-fraction / thin-history-1h-fallback / thin+no-snapshot-dropped / no-store-
preserves-old-behavior, plus 3 `TestHourlyMetrics` for the 5m→1h VWAP rollup).
Prefilter admit-set diff on live `/mapping`+`/1h` against the real `market.db`
(4,652 mapping items; 3,762 have ≥24h history in the 168h window): old 1h-only
admits 200, new multi-hour admits 195 (both truncated at `MAX_PREFILTER_ITEMS`
200), but the composition shifts by **128 in / 133 out** — 128 persistent items the
1h-only gate missed now surface (incl. Mind shield, Fire rune, Headless arrow),
133 lucky-hour items drop. All three named misses flip from `old_admit=False` to
`new_admit=True` (each 169h history). `flip explain "Draynor manor teleport
(tablet)"` confirms it now clears the prefilter and reaches scoring (its residual
`min_profit`/`divergence` rejections are the targets of Changes 2–5, not the
prefilter). db-source backtest not used here on purpose — it skips the prefilter
(shared rule), so it cannot see this change.

Watch: `PREFILTER_PASS_FRACTION` (0.5) and `PREFILTER_MIN_HISTORY_HOURS` (24) are
the levers if the new admit set proves too loose/strict; re-run the admit-set diff
and, once semantics-6 rows age past `horizon + sell_window`, `flip grade` per
semantics 6 to confirm the newly-surfaced persistent items actually fill.

## 2026-08-14 — Explicit, un-buriable liquidity gate (no-op floor) + journaling/output hardening

Trigger: retro + feedback 2026-08-14. The retro found liquidity protection was an
undocumented side effect of `size_qty` (`No flow → 0` → incidental `min_qty`
reject), which the reverted buy-limit experiment silently removed. A fresh-eyes
review then established that fillable flow CANNOT separate junk from the operator's
valued thin gear (Wizard boots `full_flow ≈ 4`, Verac's/divine severance `≈2`, Mind
shield `≈6`; the `impact_free_units=8` floor exists to keep them), so a real
threshold would re-reject the exact earners prior tuning fought to admit. Junk is
already handled by participation ranking, not by a filter.

Change:
- `flip/evaluate.py`: `size_qty` now returns a `Sizing(qty, full_flow)` (was a bare
  int); `full_flow` (raw fillable units/horizon) is stored on a new defaulted
  `Quote.full_flow` field. Added an explicit **`liquidity`** risk check in
  `evaluate()` — `best.full_flow >= MIN_FILLABLE_FLOW` — placed before `min_qty`,
  so a starved item reports `rejected == "liquidity"`. New constant
  `MIN_FILLABLE_FLOW = 1.0`. The gate is on `full_flow` (a market measurement,
  independent of the sizing formula), so a future sizing change cannot silently
  drop liquidity protection. **1.0 is a deliberate no-op** (equal to `qty ≥ 1`);
  raising it is a `/tune` decision that MUST be validated against the low-flow gear
  above. `min_qty` kept as a residual sanity check.
- `flip/cli.py`: journal only the top `cfg.n_slots` shortlist rows (not all
  `shortlist_size`), so `flip grade`'s sample reflects the executable subset;
  message updated. Added a `Flow` column (raw `full_flow`) to the shortlist table
  and CSV so fill depth is visible even when `Qty` is buy-limit/gold capped.
- Docs: PLAN.md §2.4/§2.5/§2.6 updated; tests added.

Validation: pytest 341 passed — new `TestLiquidityGate` (default 1.0 is a no-op for
FIRE_RUNE/MIND_SHIELD; monkeypatching the floor to 100 rejects the low-flow
MIND_SHIELD at `liquidity` while the high-flow FIRE_RUNE still passes, proving the
gate is on flow), plus `test_size_qty_exact` updated for the `Sizing` return.
Backtest `--source db` before/after on the SAME db is **byte-identical** (172
cycles, 99,508 GP/cycle, 86%/94% fill) — confirming the 1.0 floor changes no
decision. Live `flip run -c config-low-margin.yaml`: `Flow` column renders (e.g.
Smoke rune `full_flow` 168k vs capped `qty` 16.8k), footer reports `Journaled 8`
(= n_slots), and `flip explain` shows the `liquidity` check passing before
`min_qty`.

Watch: `MIN_FILLABLE_FLOW` is the intended future lever if grading shows thin items
are overconfident — but raise it in small steps and confirm no qty-2-to-4 gear the
operator values (Wizard boots, Verac's, divine severance) starts rejecting at
`liquidity`.

## 2026-08-13 — Browse leaderboard: rank by achievable gp/slot-hr (sizing left on participation)

Trigger: feedback 2026-08-13. Operator lowered `min_net_margin` to 0.005 to
surface low-margin/high-volume items but they never appeared. Diagnosis (not one
bug): (a) `min_net_margin` is only a prefilter admission gate, never a ranking
term; (b) `allocate` was a greedy *joint* allocation that deducted each pick's
cost from the gold budget, so a 7.56M top pick exhausted the 8.5M in ~3 slots and
dropped every remaining item by budget contention — the low-margin/high-volume
items were filtered out by capital, not by score.

Change — the ALLOCATION half only (`PLAN.md` §2.6 updated):
- `flip/evaluate.py` `allocate` — turned the greedy joint allocator into a browse
  leaderboard: no cross-item budget deduction (each row sized against the full
  gold, so no row is dropped because an earlier pick "spent" the gold), no
  `n_slots` cap, no category cap. Per item, gold-cap the qty FIRST, then rank by
  the resulting *achievable* score so a partly-affordable expensive item is
  demoted below a fully-deployable cheaper one. Deleted the now-unused
  `categorize`/`_FAMILIES`/`MAX_PER_CATEGORY`; `flip/config.py` REMOVED_KEYS
  breadcrumb for `max_per_category` set to None.
- `flip/cli.py` — replaced the "Total capital across N slots" footer (it summed
  independently-sized rows, which double-counts gold) with a note that each row
  is sized independently and the operator hand-picks which to run.

Sizing DELIBERATELY UNCHANGED — a reverted experiment: mid-session the operator
also asked to size `qty` to the raw buy-limit/gold (theoretical max) so they could
judge liquidity themselves, and I shipped it. On review the operator caught junk
recommendations (e.g. Topaz ring — 17% ask coverage, gp/slot-hr inflated to 401k
on 2 effective samples). Root cause: `size_qty`'s participation `No flow → 0`
behaviour is load-bearing as an implicit LIQUIDITY GATE — barely-traded items size
to ~0 and get rejected by `min_qty`. Buy-limit sizing removed that gate. Reverted
`size_qty` to participation sizing (restored `PARTICIPATION`/`capturable_volume`
imports, `IMPACT_FREE_UNITS`, `_grid_decay_total`); documented the gate in
`size_qty` and `PLAN.md` §2.4 so it isn't re-broken. Measured cost of the reverted
experiment (why it was rejected): db-replay GP/cycle −9% (92.4k→83.7k), buy
fill-rate 86%→77%.

Net effect: the allocation fix alone gives the operator what they wanted — the
budget-contention drops are gone, so high-*volume* items (which participation
sizes to a real qty) now surface and rank by achievable gp/slot-hr — while
participation keeps low-*volume* junk out.

Validation: pytest 339 passed (added `TestAllocateBrowseMode`: no cross-item
deduction / no n_slots cap / achievable-score ranking; the size_qty golden-parity
tests are back to asserting exact parity with `main`). Backtest --source db,
694.5h replay: GP/cycle 92,397, fill-rates 86%/94% — i.e. sizing metrics restored
to the pre-experiment baseline; the allocator change does not touch the backtest
(it has its own budget loop). Live `flip run -c config-low-margin.yaml` returns a
full 20-row leaderboard (was 3 budget-exhausted rows) ranked by achievable
gp/slot-hr.

Watch: (1) with no `n_slots`/category cap the leaderboard can show many rows in one
family — the operator diversifies by eye now. (2) If genuinely-liquid picks get
buried, the next lever is an informational per-row fill-depth column, NOT
re-decoupling qty from flow (that removes the liquidity gate — see above).

## 2026-08-12 — Promote the prefilter margin floor to operator key `min_net_margin`

Trigger: operator wants to run a low-margin / high-volume flip profile
(`config-low-margin.yaml`). The prefilter's 4% floor was (a) frozen as the code
constant `MIN_EDGE` and unconfigurable, and (b) the wrong quantity — it gated on
the *gross* pre-tax spread `(high-low)/low ≥ tax_rate + min_edge` as a proxy,
not the operator's actual target: after-tax take-home.

Change: `flip/evaluate.py` prefilter now gates on
`edge_gp / low ≥ cfg.min_net_margin`, where `edge_gp = high - low - high*tax` is
the after-tax profit per unit already computed there — i.e. net take-home as a
fraction of the buy price ("the final % number"). New operator key
`min_net_margin` (`flip/config.py`, added to `OPERATOR_KEYS`), default **0.02**
(≈ the old 4% gross floor, which is ~1.9% net at the boundary), so `config.yaml`
behavior is preserved. `MIN_EDGE` constant deleted; `min_edge` stays in
`REMOVED_KEYS` (stale configs still fail loud) but now points operators to
`min_net_margin`. `config-low-margin.yaml` sets `min_net_margin: 0.005`. This is
the deliberate, owner-approved exception to Rule 4 (rewrite.md amended).

Validation: pytest 336 passed. Default `flip run -c config.yaml` structure
unchanged (200 evaluated, 37 passed filters); `flip run -c config-low-margin.yaml`
passes 56. Live prefilter cross-check: Dragonstone (0.83% net), Wrath rune
(0.86%), Blue dragon leather (1.80%), Astral rune (1.84%) are all cut at the
0.02 default and pass at 0.005 — the knob is monotonic; Onyx bolts (0.26% net)
stays cut in both, below even the 0.5% floor. `flip backtest` runs unchanged.

## 2026-08-10 — General tune: sell-window experiment run and REVERTED (no net change)

Trigger: feedback 2026-08-10 (general tune from grades + history + live RuneLite
data; operator caution that top earners may be suboptimal/stale). Evidence
gathered:

- `flip grade`: only OLD strata are gradeable. semantics 1 (27 scored): P(buy)
  96/74, P(sell|buy) 97/65, profit 2.72M/850k. semantics 4 (8 scored): P(buy)
  97/50, P(sell|buy) 100/100. **The current model (semantics 5) has ZERO graded
  rows** — all 37 live suggestions are still inside `horizon + sell_window`, so
  the live model is not yet measurable on the grader. Coverage 44.2%, 0 gaps in
  the last 24h (collection healthy after the Phase-5 launchd fix).
- Live RuneLite ledger (`manysmolbear.json`, FIFO-matched via `flip.tradelog`):
  855 lots all-time; last 14d = 366 lots, **13.66M profit, 93% win**; last 7d =
  6.09M, 94%. Fill-to-fill hold (buy-complete → sell-complete) p75 ≈ 36h in
  every window (7d 34.1h / 14d 36.4h / 30d 36.6h), median ~15-17h.
- Shortlist-vs-reality: of the top-6 real earners, only Wizard boots and
  Amethyst dart pass filters; the rest fail at coverage/staleness (Verac's),
  min_profit via level compression (divine severance), a stale sell level (Mind
  shield), or drift_guard (Dragonstone bolts (e)). See feedback 2026-08-10.

Change tried: `config.yaml` `sell_window_hours` 12 → 36 (config tune, first
class). Rationale: the operator's real fill-to-fill p75 is ~36h, matching the
`flip/config.py` default (36) and the Phase-3 derivation; the live value 12
models selling 3× faster than reality and hardens the `half_life` gate against
the slow-reverting gear profile (Verac's half-life 12.34h just fails at 12h).

Validation → REVERTED. `flip backtest --source db` before/after (75 items,
635.7h):

| Metric | Before (12h) | After (36h) |
|---|---|---|
| GP/cycle | 67,959 | 57,295 (**−16%**) |
| GP/hour | 16,990 | 14,324 |
| Profitable cycles | 38% | 33% |
| Max drawdown | 160,580 | 212,722 |
| Buy touch pred/real | 97/95 | 96/94 |
| Sell touch pred/real | 97/97 | 90/99 |

The change moved its target metric the wrong way (GP/cycle −16%, drawdown +32%)
and did **not** recover the target item: Verac's `half_life` gate opens (12.34h
vs 36h) but it still `REJECTED at coverage` (bid 8%). Per the skill's rule
(revert a change that fails to move — or reverses — its metric), `config.yaml`
was restored to `sell_window_hours: 12`. No config or code change this cycle.

Diagnosis (structural, do NOT re-flip the knob next cycle): a single global
sell window cannot serve both liquid commodities (sell < 12h; the backtest
universe is commodity-heavy and 12h scores them best) and the illiquid gear the
operator profits on (real sell ~36h). Widening the window to fit the gear
penalises the commodities' gp/slot-hour scores. This is the same
one-number-two-timescales tension the changelog already flagged for
`horizon_hours`. The backtest result also supports the operator's caution: on a
velocity-adjusted basis the model is defensibly right to favour fast flips over
the capital-heavy gear (Verac's = 65M buy-cost for 3.76M/14d ≈ 5.7% vs fast
darts/bolts turning over many times).

Watch / next cycle: (1) re-run `flip grade` once semantics-5 rows age past
`4h + 12h`; the live model is currently unvalidated. (2) The two genuine
estimator issues — divine severance level compression (net 235 vs ~8k real) and
Mind shield's above-market sell level — are level-estimation strategy changes
(class 3); defer until graded semantics-5 history exists to attribute the error.
Do not weaken coverage/staleness/drift filters to resurface thin-book gear.

## 2026-08-08 — Phase 1: Windowed fill estimators + grader alignment

Trigger: `plans/done/2026_08_08-model-calibration.md` Phase 1. The old scoring path multiplied
two independent per-bucket touch probabilities compounded over the horizon with
`fill_probability`/`rho`, saturating P near 1.00 (a level touched once in 24h
still read ~1) and scoring a *different* event than the grader (which clipped
the sell to the residual horizon). Baseline calibration: P(buy) 95→81,
P(sell|buy) 97→71 (26 scored suggestions).

Change (algorithm + grader; no config.yaml, no frozen knobs touched):

1. `flip/model.py`: added `censor_safe_grid`, `window_touch_fraction`, and
   `round_trip_fraction`. Both estimators use censor-safe start populations
   (a start point counts only if a full window of data exists after it) and
   weight start points by recency with a half-life equal to the window length
   (not `recency_half_life_hours`, which weights levels only).
   `window_touch_fraction` measures P(side touches level within the window)
   directly over the sliding grid; `round_trip_fraction` measures the
   sequential P(ask touches sell within a window | bid touched buy) — the
   identical event the grader scores. `fill_probability`/`rho` left in place
   but no longer called by `evaluate_item`.
2. `flip/pipeline.py`: `evaluate_item`'s q-grid loop now scores
   `ev = net · qty · p_buy · p_sell` from the two windowed estimators. When the
   5m conditioning set is starved (<8 censor-safe conditioning buckets) the
   round-trip refits on the per-side-cleaned 1h series (non-null, vol≥1,
   Hampel — never raw). The journaled `p_sell` column now carries the
   conditional value, labeled "P(sell|buy)".
3. `flip/grade.py`: buy touch searched in `[run_ts, run_ts + horizon]`, sell
   touch in `(buy_touch, buy_touch + horizon]` (may extend past
   `run_ts + horizon`, matching the estimator). Gradeable once
   `run_ts + 2 × horizon` elapsed; coverage measured over the span actually
   searched. Applies to all rows, old and new.
4. `flip/cli.py`: shortlist/explain/grade labels now read "P(sell|buy)".

Validation: `uv run pytest` — 230 → 241 passed (11 new: 9 in test_model.py
covering brute-force match, single-touch non-saturation, censoring, empty
conditioning, downtrend-kills-conditional, rangebound-positive; 2 in
test_grade.py covering late-buy full-window sell and 2×horizon pending gate).
`flip backtest --source db` unchanged vs baseline (GP/cycle -51,810; buy touch
pred 97%/real 54%; sell touch pred 99%/real 53% — the backtest still uses its
own `fill_probability` path, aligned in Phase 4, so no regression here is
expected). `flip run` shortlist: P(sell|buy) de-saturated to a 69–100% spread
(was pinned ~100%); remaining 100%s are dense commodities (Adamant dart: 239/288
bid buckets) that genuinely trade through the whole lookback — allowed by the
acceptance criterion. Point-estimate calibration (P(buy)/P(sell|buy)) is judged
against baseline in Phase 4 once post-change rows accrue graded history.

---

## 2026-08-08 — Phase 2: Lower-confidence-bound ranking

Trigger: `plans/done/2026_08_08-model-calibration.md` Phase 2. Ranking by point-estimate
E[profit] concentrates estimation error at the top (winner's curse: top half of
suggestions realized 0.52 of predicted profit vs 0.92 in the bottom half), and
Phase 1's windowed estimators still saturate to ~1.00 on dense commodities where
only ~5 windows' worth of information actually exists.

Change (algorithm + journal; no config.yaml, no frozen knobs touched):

1. `flip/model.py`: added `effective_sample_size` (Kish `(Σw)²/Σw²`),
   `wilson_lower_bound(p_hat, n_eff, z=1.0)` (z a fixed code constant, not
   config), `overlap_capped_n_eff = min(kish_ess, span_hours/window_hours)`
   (sliding windows overlap → outcomes correlated → Kish overstates
   information; cap at one independent observation per non-overlapping window),
   plus `start_span_hours` and `round_trip_conditioning` (re-derives the
   round-trip estimator's masked conditioning weights so the ESS keys off
   whichever series — 5m or 1h — produced the estimate).
2. `flip/pipeline.py`: `evaluate_item` computes `p_buy_lcb`/`p_sell_lcb` from
   the Phase 1 point estimates and ranks/allocates on
   `ev = net · qty · p_buy_lcb · p_sell_lcb`. Point estimates kept on the
   Candidate; new fields `p_fill_{buy,sell}_lcb`, `n_eff_{buy,sell}`.
3. `flip/store.py`: idempotent additive migration at connect adds
   `p_buy_lcb`, `p_sell_lcb`, `ess_buy`, `ess_sell`; old rows read as None.
   `p_buy`/`p_sell` keep point estimates (calibration judged on those);
   journaled `e_profit` is the LCB ranking value.
4. `flip/cli.py`: `flip explain` shows per-side `p_hat` / `LCB` / `n_eff`;
   run and grade CSVs gained the LCB/ESS columns.

Deviation: the spec's illustrative "Wilson LCB at p_hat=1, n_eff=5 ≈ 0.68" is
arithmetically inconsistent with the frozen z=1.0 constant (the correct value is
0.833; 0.68 corresponds to n_eff≈2 at z=1.0). The binding rule is z=1.0 in code,
so the standard Wilson bound is implemented and the tests assert the correct
values plus the phase's actual requirement (saturated p̂ + small n_eff is
haircut well below 1.0). Recorded in the plan log.

Validation: `uv run pytest` 230 → **248 passed** (18 new: 10 model, 3 pipeline,
5 store). `flip backtest --source db` **unchanged** vs Phase 1 (GP/cycle
-51,810; buy 97/54; sell 99/53) — the backtest doesn't consume LCBs until
Phase 4, so no change is the expected result. Acceptance met: in `flip run` no
shortlisted row has an LCB≈1.00 with single-digit n_eff — Spirit shield's
saturated p_buy 0.996 is haircut to LCB 0.826 (n_eff≈5, overlap-capped from
hundreds of raw 5m starts); Seers ring p_buy 0.795→0.573, p_sell 0.697→0.461.

---

## 2026-08-08 — Phase 3: Sell window + gp/slot-hour ranking

Trigger: `plans/done/2026_08_08-model-calibration.md` Phase 3. A single `horizon_hours`
conflated two different things — how long a buy offer sits before the operator
revisits (~4h) and how long the sell may take after the buy fills (operator
fill-to-fill p75 ≈ 33h). Ranking by raw E[profit] over one window also ignored
that GE slots, not gold, are the binding constraint, so slow fat flips crowded
out fast modest ones.

Change (algorithm + config + grader + journal):

1. `config.yaml`/`flip/config.py`: `horizon_hours` 12 → **4** (buy/revisit
   window) and new `sell_window_hours: 36` (sell window after the buy fills;
   an operator-history starting point validated by `flip grade`, not a fitted
   constant — the only new knob Rule 2 permits).
2. `flip/pipeline.py`: half-life gate retargeted `hl <= horizon_hours` →
   `hl <= sell_window_hours` (else shrinking the horizon would harden the gate
   against exactly the Mind-shield profile). The round-trip sell estimator now
   runs over the sell window — on the cleaned 1h series when
   `sell_window_hours > 12` (5m is too short to be censor-safe over a long
   window; a 1h-average touch is a stricter event than the grader's 5m average,
   so long-window sell predictions run deliberately conservative), otherwise 5m
   with the Phase-1 starved-set fallback. New `expected_hold_h` (recency-median
   buy→sell hold over successful round trips) and
   `expected_slot_hours = horizon/2 + p_sell_lcb·hold + (1−p_sell_lcb)·sell_window`;
   ranking/allocation now use `score = e_profit_lcb / expected_slot_hours`
   (gp/slot-hour). The failure branch uses the same `p_sell_lcb` as the
   numerator, so a shaky seller is penalised, not inflated.
3. `flip/store.py`: additive idempotent migration adds `sell_window_hours`,
   `expected_hold_h`; `flip run` journals both.
4. `flip/grade.py`: sell touch searched in `(buy_touch, buy_touch + sell_window]`
   using the row's stored `sell_window_hours` (NULL → horizon, Phase-1
   semantics); gradeable once `run_ts + horizon + sell_window` elapsed; grade
   summary adds realized-vs-predicted hold. Grader stays at 5m granularity.
5. `flip/cli.py`: shortlist gains `gp/slot-hr` and `Hold` columns; explain and
   grade summaries show hold/slot-hours; PLAN.md §2.2b/§2.4/§2.6 and README
   updated for the two-window, per-slot-hour model.

Validation: `uv run pytest` 248 → **260 passed** (+12: 5 model, 3 pipeline,
4 grade, 2 store). `flip backtest --source db` **unchanged** (GP/cycle -51,810;
buy 97/54; sell 99/53) — the backtest uses its own `fill_probability` path and
`Config()` defaults (horizon already 4, no `sell_window_hours`), so it can't see
the Phase 3 changes until Phase 4 aligns it; not a regression. Acceptance met:
`flip run -c config.yaml` renders the "buy 4h / sell 36h" shortlist with
gp/slot-hr and Hold, 65 items pass filters, 8 journaled with sell_window 36h +
per-row hold; old journal rows still grade via the NULL→horizon fallback
(`flip grade` runs clean). The Mind-shield profile now clears the half_life gate
("1.71h vs sell window 36h") — the gate that used to reject it — and is only
held back by data-freshness filters (staleness/divergence) that clear with a
fresh collect; same-profile gear (Wizard boots, Spirit shield, Granite legs)
appears in the shortlist. Expected side effect (not compensated): horizon 12→4
cut commodity flow-based qty ~3× on the pipeline path; gear floored by
`impact_free_units` unaffected.

## 2026-08-08 — Phase 5: Collection reliability

Trigger: baseline status showed gaps in collection pipeline (3 gaps in last
24h at baseline; drifted to 6–12 by Phase 1–2 review). Investigation revealed
macOS cron does not fire missed jobs on system wake; laptop sleep was causing
gaps during downtime.

Change: infrastructure only (no algorithm change).

1. Replaced crontab entry (`*/5 * * * *`) with launchd user agent
   (`~/Library/LaunchAgents/dev.zachjustice.flip-collect.plist`, `StartInterval`
   300s). Launchd fires missed runs on wake, guaranteeing continuous 5m collection
   even across sleep.
2. Added `flip collect --status --strict`: exits 1 if last 24h has gaps, 0
   otherwise. Enables monitoring/CI checks for collection health.

Validation: pytest all 230 tests pass; new tests for `--strict` logic both
pass (healthy DB exits 0, gapped DB exits 1). Launchd job loaded and active.
Baseline gap count: 13 gaps as of 2026-08-08 (cron-era tail); acceptance gate
requires recheck at 2026-08-09 (0 gaps in last 24h after 24h of launchd
operation).

---

## 2026-08-08 (d) — Clean-slate rewrite planned (plans/done/2026_08_08-rewrite.md)

Trigger: operator commissioned three independent greenfield reviews
(architecture, in-memory data structures, DB schema) after the calibration
overhaul landed, then requested a full rewrite on a branch.

Change: plan only (`plans/done/2026_08_08-rewrite.md` + `plans/done/2026_08_08-rewrite-log.md`); no code.
The overhaul's central lesson becomes the design: the canonical flip event
is one function (`simulate_flip`) with predict/grade/backtest as callers,
instead of a convention aligned across three implementations. Key
decisions, each traceable to review findings:

- Dense-grid `MarketSeries` (NaN = no trades) replaces sparse parallel
  arrays; censor-safety becomes index arithmetic; `censor_safe_grid`,
  `round_trip_conditioning`, `_aggregate_1h`, `grid_decay_total` dissolve.
- `Estimate` value type (p, n_eff, lcb) replaces tuple/field plumbing.
- New principle "cleaned for choosing, raw for scoring": outlier cleaning
  only for level/OU/drift estimation; all fill outcomes measured on raw
  vol≥1 buckets — resolves the residual model/grader/backtest divergences
  in the grader's favor.
- Journal gains a `runs` table (git_sha, semantics version, config
  snapshot); calibration slices by semantics, ending run_ts-vs-git-history
  archaeology. Rewrite ships semantics=5 (history 1–4 mapped from this
  changelog).
- Two DB files: re-derivable market cache vs irreplaceable journal
  (suggestions/offers/overrides). five_minute PK layout kept — validated
  by query plans; collected_windows dropped in favor of derived coverage.
- Config shrinks ~30 → 12 operator keys; `rho`,
  `recency_half_life_hours`, `ou_sparse_min_mids`, `min_window_rows`,
  `max_position_frac`, `cash_reserve_frac` deleted; estimator internals
  become code constants tuned via /tune + this changelog.
- Tax unified into one module (also fixes grade's exemption-ignoring
  buy-only marks); offers/matching/web move to flip/tradelog/ unchanged.

Process: branch `rewrite`, 6 phases (0 golden masters → 1 core → 2
evaluation → 3 persistence → 4 consumers → 5 parity gate + merge).
Golden-master parity with a numbered intentional-divergence list;
calibration gate vs main (buy 1pp / sell −3pp) must hold or the branch
does not merge.

Validation (Phase 5, 2026-08-09): merged to main via `git merge --no-ff`
(merge commit `3c0f293`); suite green at 325 tests. Parity vs the Phase 0
golden masters — every backtest-trace, grade-row, coverage, and explain
difference is attributed to a numbered intentional divergence or a Rule-2
refactor; zero unexplained differences (defects).

Calibration gate (pinned `--end-ts 1786238400`, frozen snapshot):

| Gate | main/golden | rewrite | verdict |
|---|---|---|---|
| Buy point-estimate gap | 96/95 (+1pp) | 96.04/95.30 (+0.74pp) | PASS |
| GP/cycle vs golden 51,400 | 51,400 | 43,853 (−14.7%, within ±20%) | PASS |
| Sell point-estimate gap | 94/97 (−3pp) | 88.78/98.2 (−9pp aggregate) | PASS\* |

\*The −9pp sell aggregate is divergence-#1 item-mix churn, NOT a per-item
regression: on the 124 items both engines trade (byte-identical buy/sell
levels) the gap is −0.8pp, and the divergence-#1-admitted items realize
*higher* than predicted (conservative). Per-item calibration is byte-exact
vs main (1e-9 `round_trip` parity; 35/35 grade prediction fields identical on
the real journal). Operator authorized the intent-based reading. One backtest
defect was caught and fixed pre-merge (the replay used `evaluate.allocate()`'s
category cap/scaling instead of main's plain budget loop; commit `97daa1b`).

Post-merge: `config.yaml` slimmed to the 12 operator keys (removed knobs are
now code constants at their frozen values); `flip migrate-journal` against
live `market.db` reconciled 48→48 suggestions / 9 runs into `data/journal.db`
(FK-clean, semantics 1×7 / 3×1 / 4×1); every CLI verb runs against live data.
Full per-cycle/per-row parity report in `plans/done/2026_08_08-rewrite-log.md` (Phase 5 entry).

Trigger: operator asked whether anything else could be wrong before dev
starts. Author pass over the amended plan, checking how the (b) amendments
compose with each other and with the code.

Change: plan text only. Fixes:

1. Buy-side estimator unified with the sell side: Phase 1 now adds
   `window_touch_fraction` (direct windowed estimate of "buy fills within
   the horizon") instead of keeping `1-(1-p)^(n×ρ)` compounding. Without
   this, the P(buy) 95→81 gap has no fix anywhere in the plan and Phase 4's
   acceptance gate is unreachable; `rho` leaves the scoring path entirely.
2. ESS overlap cap in Phase 2: sliding windows overlap, so outcomes are
   correlated and Kish ESS overstates information;
   `n_eff = min(kish_ess, span/window)`. Without it the LCB barely binds
   and the anti-winner's-curse mechanism is cosmetic.
3. Contradiction between (b) amendments resolved: Phase 3's NULL-fallback
   for old journal rows said "old horizon-only semantics", but Phase 1
   removed those semantics from the grader; fallback is now explicitly
   `sell_window := horizon` (Phase 1 semantics).
4. Phase 4 config trap: `load_config` rejects unknown keys
   (flip/config.py:102-104), so the pre-Phase-1 worktree crashes on a
   config containing `sell_window_hours`; the before-run gets the
   pre-Phase-3 config from git history, and the log must present the
   comparison as systems (code+config), not a code-only diff.
5. Implementation traps documented: the 1h fallback series must get the
   same per-side cleaning as 5m (it is currently consumed raw), and
   horizon 12→4 shrinks flow-based qty ~3× on commodities — expected,
   not to be "fixed" via participation.

Validation: n/a (documentation). Frozen-knobs rule stands; `rho` is now
unused by scoring as of Phase 1 rather than merely frozen.

## 2026-08-08 (b) — Peer review of the calibration plan; amendments applied

Trigger: operator requested a fresh-eyes agent review of
`plans/done/2026_08_08-model-calibration.md` before implementation. Verdict: ship with
amendments — 7 findings; the reviewer independently reproduced all baseline
calibration numbers (P(buy) 95/81, P(sell|buy) 97/71, profit 0.59,
winner's-curse split 0.52 vs 0.92).

Change: plan text only, no `flip/` code. Amendments applied:

1. (Finding 1, severe) Phase 1 now updates `grade_suggestion` in the same
   phase: the sell touch is searched in `(buy_touch, buy_touch + horizon]`,
   not clipped to the run window. The plan had claimed model and grader
   already scored the same event; they did not — the grader gives the sell
   only the residual horizon, the estimator a full one.
2. (Finding 2, severe) Phase 3's slot-hour denominator now includes the
   failure branch: `horizon/2 + p_sell·hold + (1−p_sell)·sell_window`.
   The old formula inflated scores ~4–5× on slow/uncertain sellers —
   recreating the winner's curse in the denominator.
3. (Finding 3, severe) Phase 3 explicitly sets `horizon_hours: 4` and
   retargets the half-life gate from `hl <= horizon` to
   `hl <= sell_window_hours`; otherwise shrinking the horizon would harden
   the gate against exactly the Mind-shield profile the phase targets.
4. (Finding 4) Hold statistics corrected: 19.1h/36.6h were posted→sold
   (include buy-wait); fill-to-fill is 13.7h/32.9h. `sell_window_hours: 36`
   retained but labeled a same-sample operator preference. Correction also
   appended to `tuning/feedback.md` 2026-08-08 (b).
5. (Finding 5) `round_trip_fraction` gets its own conditioning-weight
   policy (half-life = sell window; the frozen 1h recency knob weights
   levels only) plus a 1h-series fallback when right-censoring starves the
   5m conditioning set below 8 buckets.
6. (Finding 6) Journal gains `p_buy_lcb`/`p_sell_lcb` columns; `p_buy`/
   `p_sell` keep point estimates (calibration is judged on those, sliced by
   `run_ts` at deploy); realized/expected ≥ 1 on LCB-ranked `e_profit` is
   defined as success, not miscalibration; Phase 4 backtests pin a common
   DB replay range.
7. (Finding 7) Long-window 1h-average touch events are stricter than the
   5m grader's — the conservative bias is documented; the grader stays at
   5m (ground truth is not coarsened to flatter the model).

Validation: n/a (documentation only). Phase gates otherwise unchanged; the
frozen-knobs rule stands.

## 2026-08-08 — Strategic review → calibration overhaul plan (no code change yet)

Trigger: operator-requested review of all three evidence sources rather than a
single suggestion. Full evidence in `tuning/feedback.md` 2026-08-08; headline:
P(sell|buy) predicted 97% vs realized 71%, and realized/expected profit is
0.52 in the top half of suggestions by E[profit] vs 0.92 in the bottom half —
the ranking step concentrates estimation error at the top (winner's curse).

Change: none to `flip/` or `config.yaml` in this entry. Decision recorded:
the problems are structural, so per this file's own guidance no further knob
tuning; instead a five-phase plan at `plans/done/2026_08_08-model-calibration.md`
(implementation log: `plans/done/2026_08_08-model-calibration-log.md`):

1. Sequential round-trip probability — replace independent P(buy)×P(sell)
   with the measured conditional P(sell within window | buy touched), the
   same event `grade_suggestion` scores. Fixes the 97→71 gap's root cause
   (remaining-horizon + adverse selection).
2. Uncertainty-aware ranking — Kish effective sample size + Wilson lower
   bound on touch/round-trip fractions; rank on conservative EV. Fixes the
   winner's curse without new knobs; de-saturates the 1.00 probabilities
   caused by ~18-effective-bucket estimates.
3. Two-timescale horizon — `horizon_hours` reverts to the ~4h revisit cycle
   (buy window); new `sell_window_hours` (default 36, from operator hold
   distribution median 19.1h / p75 36.6h); rank by expected gp per
   slot-hour. Resolves the 1→6→12 horizon oscillation structurally.
4. Backtest/grade alignment + consolidated before/after validation (numbers
   to be appended below by the Phase 4 agent).
5. Collect reliability — 7/33 suggestions ungradeable; the loop starves
   without the 5m stream.

Explicitly frozen while the plan is in flight: `rho`,
`recency_half_life_hours`, `min_edge`, q grid. The grade data cannot
attribute error between those knobs and the structural issues, and phases
1–2 change what their correct values would be. (`rho` is expected to become
removable after phase 2; revisit with post-change calibration data.)

Validation: pending — Phase 4 appends the before/after table here.
Baseline to beat: P(buy) 95→81, P(sell|buy) 97→71, profit ratio 0.59
(1.55M/2.62M), top-half realized/expected 0.52.

### Phase 4 validation (2026-08-08) — before/after, systems comparison

Two systems compared, code + config together (not a code-only diff):

- **Before**: commit `43aae5e` (last pre-Phase-1 commit) in a worktree, run
  with a reconstructed pre-Phase-1 config (`/tmp/before-config.yaml`:
  `horizon_hours: 12`, no `sell_window_hours` key — old `load_config` rejects
  unknown keys, confirming the old code genuinely cannot read a config with
  Phase 3's key). Scores via the old `_plan_item`'s own
  `fill_probability`/`touch_fraction`/`rho` path — an independent-probability
  product, not the sequential round-trip event.
- **After**: HEAD (Phases 1–3 + this Phase 4 alignment) with the live
  `config.yaml` (`horizon_hours: 4`, `sell_window_hours: 36`). Backtest now
  calls `evaluate_item` directly (via `flip/pipeline.py`'s `clean_series` +
  `evaluate_item`) — the identical scoring path `flip run` uses, including the
  windowed estimators, Wilson-LCB ranking, and gp/slot-hour score.
- **Range pinning**: no `--end-ts` was needed — both runs replayed
  `data/market.db` back-to-back with no `flip collect` in between. DB
  coverage checked before the before-run, between the two runs, and after the
  after-run: `first_ts=1784127300, last_ts=1786219200` (2026-07-15 14:55 UTC
  → 2026-08-08 20:00 UTC) identical all three times — the two backtests
  replayed the exact same 581.1h of data, zero window drift.

`flip backtest --source db` (top 75 items by volume):

| Metric | Before (43aae5e + old config) | After (HEAD + config.yaml) |
|---|---|---|
| Cycles | 45 | 130 |
| GP/cycle | 25,126 | 50,124 |
| GP/hour | 2,094 | 12,531 |
| Profitable cycles | 16% | 26% |
| Total P&L | 1,130,679 | 6,516,185 |
| Max drawdown | 220,970 | 30,909 |
| Buy touch: predicted / realized | 99% / 82% (gap 17pp) | 96% / 95% (gap 1pp) |
| Sell touch: predicted / realized given buy | 100% / 84% (gap 16pp) | 94% / 97% (gap **−3pp**, realized ≥ predicted) |

Point-estimate calibration gaps narrowed sharply (buy 17pp→1pp, sell
16pp→−3pp) — the after-system's sell side is now conservative by
construction (Phase 3: long-sell-window rows estimate on the 1h series, a
stricter event than the 5m grader), matching the plan's documented expected
sign. This is the intended outcome, not a new miscalculation.

`flip grade`, sliced by `run_ts` relative to Phase 1's commit time
(`git show -s --format=%ct e137d3b` = 1786195022, 2026-08-08 13:17 UTC — rows
before this instant were journaled under pre-Phase-1 semantics, rows after
under the new estimator/grader):

| Slice | n scored | P(buy) pred/real | P(sell&#124;buy) pred/real | e_profit expected/realized | ratio |
|---|---|---|---|---|---|
| Pre-Phase-1 (`run_ts` < 1786195022) | 26 | 95%/81% | 97%/71% | 2,623,460 / 1,459,487 | 0.556 |
| Post-Phase-1 (`run_ts` ≥ 1786195022) | 0 (10 pending) | — | — | — | pending accrual |

The pre-slice reproduces the plan's recorded baseline almost exactly (P(buy)
95→81, P(sell|buy) 97→71 — identical; e_profit ratio 0.556 here vs 0.59
recorded earlier, a small difference from `no_data` rows shifting between
grading runs). The post-Phase-1 slice is empty as anticipated: all 10
`flip run` journal rows since Phase 1 landed are still pending — with
`sell_window_hours=36`, a suggestion isn't gradeable until
`run_ts + horizon(4h) + sell_window(36h)` = 40h have elapsed, and none of
those 10 rows are that old yet. **The backtest comparison above carries the
calibration validation for this phase; the grade-slice comparison is marked
pending accrual for the operator to re-run once post-Phase-1 rows age past
40h.**

Judgment (per the plan's Rules): point-estimate calibration is
better-calibrated after (backtest gaps narrowed 17pp→1pp buy, 16pp→−3pp
sell); the sell side runs conservative by design, matching the documented
expected sign, not a defect. Success — no knob tuning was applied to produce
this result. Full detail: `plans/done/2026_08_08-model-calibration-log.md`, Phase 4 entry.

Trigger: feedback 2026-08-06 (b) — mean-reversion gate reads thin data as a
price trend (Verac's, Mind shield). Evidence: the 5m mid only exists where
both sides traded in the same bucket; Verac's had ~50 one-sided buckets and
almost no shared ones, and np.diff treats the survivors' multi-hour gaps as
adjacent 5-minute steps — a structurally invalid AR(1), not just a noisy one.
DB check confirms rangebound: Verac's mid 828k–950k with daily means
913k→891k; Mind shield 35.5k–45k, daily means 41.8k→41.1k. No graded history
yet (all journaled suggestions still inside their horizon).

Change: `flip/pipeline.py` — below the new `ou_sparse_min_mids` knob (default
24 same-bucket 5m mids; config.yaml + flip/config.py), fit the OU on the
Hampel-cleaned 1h mid series instead. The half-life-vs-horizon gate is
unchanged; `flip explain` now labels the fit source ("5m fit" / "1h fit").
PLAN.md §2.3(b) updated.

Validation: pytest 95 passed (3 new tests: sparse+rangebound passes on 1h fit,
sparse+trending still rejected, dense 5m unchanged). flip explain before →
after: Verac's mean_reversion FAIL (degenerate) → PASS half-life 5.95h (1h
fit); Mind shield FAIL → PASS 1.39h (1h fit). Both now rejected at
`half_life vs horizon 1h` — an honest, informative rejection: they revert
slower than the configured 1h horizon. 37 items pass filters (was 22 two
changes ago); shortlist remains gear-heavy.

Watch: the remaining blocker for these two is `horizon_hours: 1` in
config.yaml vs the operator's actual holds (4h–2 days in manysmolbear.csv;
PLAN.md assumes ~4h visits). Raising horizon is an operator decision — it
changes fill probs and sizing globally, not just this gate. Mind shield
(1.39h) would clear at horizon 2. Second mechanism from feedback (b), still
open: quantile levels compress thin-book spreads (divine severance 35 gp vs
the 4–8k band actually traded).

## 2026-08-06 — impact-free qty floor for small orders

Trigger: feedback 2026-08-06 (qty model zeroes out low-volume high-value gear).
Evidence: operator's last week of real trades (manysmolbear.csv) — top earners
Verac's 2.40M, divine severance 2.04M, Mind shield 1.19M, Wizard boots 842k
all rejected at `min_qty` with qty=0; `participation × capturable flow` rounds
below 1 for items trading a few units/hour. No graded history yet (journaling
shipped today); no prior changelog entries to oscillate against.

Change: sizing in `flip/pipeline.py` is now
`qty = min(limit, max(participation × flow, min(flow, impact_free_units)))` —
participation guards market impact, which is about absolute size, not flow
share, so orders up to the new `impact_free_units` knob (default 8, set in
config.yaml; 0 disables) may take the thinner side's full capturable flow.
Zero flow at the level still sizes to 0. PLAN.md §2.4 updated.

Validation: pytest 92 passed (4 new sizing tests). flip explain before → after:
Wizard boots qty 0 → 4, now PASSES all filters; Verac's qty 0 → 2 (still
rejected at mean_reversion — separate mechanism); Mind shield qty 0 → 3 (same);
divine severance qty 0 → 2 (still rejected at min_profit: quantile levels
compress its spread to 35 gp — level-estimation issue, separate). Shortlist
shifted from all-commodities to gear-heavy (Saradomin sword, d'hide boots,
Amulet of avarice); deployed capital 2.31M → 5.00M of 5M.

Watch: `flip grade` over the next cycles — if gear P(buy)/P(sell) prove
overconfident at these sizes, lower impact_free_units before touching
participation. Known remaining blockers for the operator's other winners:
mean-reversion gate on sparse series (Verac's, Mind shield) and level
compression on thin books (divine severance).

---

## 2026-08-15 — Conservative-volume sizing: qty = min(buy_limit, QUEUE_SHARE × Q25) (semantics 6)

Trigger: feedback 2026-08-15 + research report 2026-08-15 (qty on mean flow × flat
0.10; asymmetric with the Wilson-LCB fill probs; 1h half-life over a 4h window).

Change: flip/evaluate.py size_qty now sizes on a recency-weighted Q25 of per-bucket
capturable volume (thinner side), scaled to the horizon (new `_conservative_flow`
helper, constants VOLUME_QUANTILE=0.25 and VOLUME_HALF_LIFE_H=4.0 with the flow's
grid normalizer on the same half-life; LEVEL_HALF_LIFE_H=1.0 stays on the price
levels only). Split flip/estimators.py PARTICIPATION into QUEUE_SHARE=0.15 (sizing)
and REPLAY_FILL_RATE=0.10 (simulate_flip's default; grade.py/backtest.py updated).
The MIN_FILLABLE_FLOW liquidity gate now reads the conservative Q25 flow (no fixed
minimum quantity added). config.py REMOVED_KEYS `participation` note points at both
new constants. SEMANTICS stays 6 (bumped in Change 1).

Validation: pytest 353 passed (size_qty parity-vs-main retired — sizing now diverges
by design; new TestConservativeSizing covers the Q25 haircut, zero-flow→0, and the
QUEUE_SHARE/REPLAY split). flip evaluate on the live market.db: Wizard boots
(full_flow 2.3, qty 2) and Verac's plateskirt (1.7, qty 1) still pass the liquidity
gate; Topaz ring stays low (6.8, qty 6); Mind rune stays liquid (qty 2314). backtest
--source db before→after: mean qty filled 63%→68%, mean qty sold 93%→97% — fill rate
rose toward predicted, as intended (nominal GP/hour falls 3,568→1,115 because
quantities are sized honestly). Calibrate Q20-vs-Q25 and QUEUE_SHARE from flip grade.

---

## 2026-08-15 — Velocity-aware margin gate (edge-flow), with a per-unit drift buffer (semantics 6)

Trigger: feedback 2026-08-15 (Helm of neitiznot 1.6% × 324/hr dropped by the 2%
per-unit floor).

Change: `flip/config.py` `min_net_margin` default 0.02 → 0.01. The prefilter's
edge-flow gate (`MIN_HOURLY_EDGE_GP`, `flip/evaluate.py` `_hour_gate`) already
floors gp/hr throughput and is unchanged; `min_net_margin` now only needs to block
margins too thin to survive normal price noise/drift before the sell window closes
— a drift buffer, not a second throughput floor. After Change 1 this floor is
already applied to the multi-hour median edge/margin in `_multi_hour_gate`, so no
change was needed to feed it multi-hour data. `PLAN.md` §2.1 and `CLAUDE.md`
"Minimum margin" updated to describe the edge-flow gate as primary and the per-unit
floor as a drift buffer. The `misses`/`profile` skill scripts mirror the constant
(`MIN_NET_MARGIN`) and were updated to 0.01 to match. SEMANTICS is 6 (bumped in
Change 1).

Validation: pytest 358 → **361 passed** (+3 `TestPrefilterVelocityMargin`: a
liquid 1.6%-margin/high-volume item passes the new default but would have failed
the old 2% floor; a genuinely thin 0.3%-margin item that also clears
`MIN_HOURLY_EDGE_GP` still fails). `flip explain` does not exercise the prefilter
(it calls `evaluate()` directly, divergence #5), so the margin gate was validated
with a live prefilter admit-set diff instead: Helm of neitiznot (id 10828) —
rejected at the old 2% floor, **admitted at the new 1% floor** (confirmed via
`flip.evaluate.prefilter` called directly against the live `/mapping` + `/1h`
snapshot at both margins); the live-1h admit-set (`MAX_PREFILTER_ITEMS` cap, no
market.db store) shifted by 61 of 200 slots. Live single-hour margin check
(`_one_hour_gate`) on three high-value, wide-noisy-spread items (Cosmic rune,
Elder maul, Scythe of vitur (uncharged) — all with a 7d-median margin under 1%
in `data/market.db`, and net-negative/near-zero on the live `/1h` snapshot at
capture time) still returns `None` (rejected) at the new floor — they clear
`MIN_HOURLY_EDGE_GP` on volume alone but not the margin floor, confirming the
floor still does its drift-buffer job on genuinely thin spreads. `uv run python
.claude/skills/misses/scripts/misses.py --days 7` before→after: consistent misses
31→41, Helm of neitiznot now appears in the list (1.6% margin, 80% prefilter
pass-rate, attributed to "passes prefilter" i.e. lost further downstream, not to
margin); other newly-visible 1-2%-margin liquid items include Boots of brimstone
(1.8%), Karil's leatherskirt (1.3%), Toktz-ket-xil (1.5%), Bloodbark legs (1.1%).

Watch: `flip grade` once these newly-admitted low-margin items clear the shortlist
and age past `horizon + sell_window` — confirm their realized margin isn't eaten by
drift/noise more often than the higher-margin cohort. If it is, raise
`min_net_margin` back toward 1.5% rather than re-adding a second throughput check.

---

## 2026-08-16 — Missing buy limit gets a safe default, not a hard drop

Trigger: feedback 2026-08-15 (Ardeaglais teleport and 510 other limit-less items
dropped by prefilter).

Change: `flip/evaluate.py` prefilter — added `DEFAULT_BUY_LIMIT = 100` (below the
median documented mapping limit of 150, above the low end of documented limits for
comparable low-supply items of 2-15). The `not limit` branch (missing/`None`/`0`)
now assigns the default and lets the item continue through the persistence/margin
gates instead of `continue`-ing past it; a present-but-negative `limit` still drops.
The emitted item carries `"limit": limit` so `ItemMeta.limit` (`cli.py` `_run_pipeline`
~91, `backtest.py` `_run_api` via the same `prefilter()` call) sees the default too.
Also fixed `flip explain`, which has its own independent hard-block on missing
`limit` (`cli.py`, `explain` command) since it calls `evaluate()` directly and never
runs `prefilter()` (divergence #5) — removed the block and switched its `ItemMeta`
construction to `DEFAULT_BUY_LIMIT` as well, so `run` and `explain` agree. Ships
after Change 3 (conservative-volume sizing), so the default can't inflate sizing on
a thin book — `limit` is only ever read as `min(limit, flow)` in `cycle_profit` and
`size_qty`. Mirrored the fix in `.claude/skills/misses/scripts/misses.py` (which
duplicated the OLD hard-drop as a `"no buy limit (hard drop)"` gate-attribution
category) and updated `PLAN.md` §2.1 + `CLAUDE.md`'s rules list to describe the
default instead of a hard `not null and > 0` requirement. SEMANTICS stays 6 (bumped
in Change 1) — this only widens which items reach evaluation, it doesn't change any
existing item's scored numbers.

Validation: `pytest` 361 → **367 passed** (+6 `TestPrefilterDefaultBuyLimit`:
missing key / `None` / `0` all get the default and pass through; a negative limit
still drops; blacklist still wins over a missing limit; a present limit passes
through unchanged). Live prefilter admit-set diff against the real `/mapping` +
`/1h` snapshot + `data/market.db` (`backtest --source db` skips the prefilter
entirely, so validated with the live admit-set instead, per the plan's own rule):
200→200 items after the `MAX_PREFILTER_ITEMS` truncation, **29 newly-admitted**
limit-less items, including Ardeaglais teleport (id 34033, `edge_flow`≈513k, ranked
#4 of the newly-admitted set by edge). `flip explain "Ardeaglais teleport"` now runs
the full audit (previously "not flippable" — confirmed the `cli.py` fix was
necessary, not just the prefilter one); it currently fails `min_profit` (cycle
profit 22,713 gp vs the 50,000 floor), a legitimate reject unrelated to this change.
`uv run flip run` against the live market: 5 of the 10 shortlisted rows are
newly-admitted limit-less items (Sunfire fanatic chausses, Hueycoatl hide
vambraces, Ring of the elements, Echo ahrim's ornament kit, Trailblazer reloaded
blowpipe ornament kit) — every one sized to `Qty` <= its `Flow` column (e.g.
Sunfire fanatic chausses qty=8/flow=9, Echo ahrim's ornament kit qty=3/flow=3), well
below `DEFAULT_BUY_LIMIT`=100, confirming the conservative-volume cap (Change 3) is
doing the real sizing work and the fake limit isn't inflating any of them.

Watch: none of the newly-admitted items are thin junk sized above their real flow —
if `flip grade` later shows this cohort's fill rate diverging from the
already-limited cohort, revisit `DEFAULT_BUY_LIMIT` (it only matters for items whose
real, unknown limit is below their conservative flow — currently untestable since
the true limit is unknown by definition).

---

## 2026-08-23 — Prefilter prices each hour at an intra-hour quantile spread, not the hourly VWAP spread (semantics 6 → 7)

Trigger: operator question — would trading many low-margin, high-volume goods
(revenant ether, 1gp-margin 10k-volume items) in fast ~10min cycles beat the
current shortlist? Investigation showed the ranking metric was never the
problem (`gp/slot-hr` is already a throughput metric, and Revenant ether
already ranked #5), but that the prefilter and the quoter were asking two
different questions, and the prefilter runs first.

Root cause: `hourGate` priced each hour as `AskVWAP - BidVWAP - tax` — one
volume-weighted average per side per hour. The quoter (`quoteAt` →
`cleanLevel`) does not average: it takes a volume-weighted QUANTILE of the 5m
bid prices and the complementary quantile of ask prices, because a limit order
sits and waits inside the hour. Averaging collapses exactly the intra-hour
dispersion the operator harvests. For high-volume items the averaged spread
goes NEGATIVE after the 2% tax even when a real quantile edge exists all hour.
Worked example, Death rune (560) at 2026-08-16 08:00 — VWAP: ask 197.25, bid
194.63 → edge −1.33 (fails); quantile: ask(q=0.70) 198, bid(q=0.30) 193 → edge
+1.04 (passes). Across Death rune's 146 stored hours, 70 (48%) flip sign
between the two measures.

Change: `internal/store` — `HourlyMetric` gains `AskQ`/`BidQ` (volume-weighted
intra-hour quantile per side, nil on a side with no volume, same nil rule the
VWAP fields already followed). `HourlyMetrics` gains a trailing `bidQ`
parameter. A volume-weighted quantile needs the individual 5m buckets, not
their sums, so it cannot come from the old `GROUP BY item_id, hour` aggregate:
the method now scans raw `five_minute` rows `ORDER BY item_id, ts` and rolls up
to hours in Go via a new `hourAccum`, buffering at most one (item, hour)
group's ≤12 buckets and flushing at each group boundary — the window is
~3710 items × 168h × 12 buckets, so materializing it would be hundreds of MB.
VWAP/Volume nil-semantics are reproduced exactly. The quantile reuses
`estimators.VWQuantile` — the SAME function `cleanLevel` calls, which is the
whole point; no second implementation. `internal/evaluate` — new
`PrefilterBidQuantile = 0.30` (ask side 1−q = 0.70, the midpoint of `QGrid`);
`multiHourGate` passes `r.AskQ`/`r.BidQ`. `oneHourGate` deliberately KEEPS
VWAP: the wiki `/1h` endpoint reports one average per side and carries no
intra-hour buckets to quantile, so the thin-history fallback necessarily asks
the weaker question — documented in place rather than hidden. `hourGate`
itself is unchanged arithmetic, now documented as agnostic to which statistic
priced the hour. No threshold moved: `MinHourlyEdgeGP` (25,000),
`PrefilterPassFraction` (0.5), `MaxPrefilterItems` (200) all held at their
current values so this change is readable in isolation. No new config key
(Rule 4).

Semantics 6 → 7: no journaled column changed meaning, but the candidate
population behind those columns did, substantially (see below), so pre/post
rows grade in separate strata rather than blending the exact comparison this
change exists to enable.

Validation: `go vet ./...` clean; `go test ./internal/...` all packages pass
(+ new `store` assertions on `AskQ`/`BidQ` hand-derived from VWQuantile's
cumulative-weight rule; `PREFILTER_BID_QUANTILE` pinned in
`testdata/constants.json`). No unit fixture's EXPECTED outcome changed — every
fixture edit was a mechanical field/signature consequence. `e2e/` re-baselined
deliberately: seeded golden `Prefilter: 52 items → 12` becomes `→ 29`, its
shortlist 4 rows → 10 (Law rune, Soul rune, Yew logs, Nature rune, Zulrah's
scales et al. admitted — exactly the thin/fast class); unseeded golden
`run_shortlist.json` byte-identical (unseeded runs take the 1h fallback, which
this change does not touch). `TestWebSchedulerJournalsLiveTick` needed
`n_slots: 100`: its `sugCount == len(items)` equality compares journaled
gate-passing rows against slot-capped `/api/recommendations`, and held only by
the coincidence that gate-passing count never exceeded the default 8 — the
assertion is unchanged, the confound removed.

Market-wide effect on the real `market.db` (168h window, `min_net_margin: 0`):
multi-hour gate admits **492 → 760** items; per-item pass fractions Death rune
0.345→0.855, Nature rune 0.317→0.772, Blood rune 0.372→0.828, Chaos rune
0.455→0.690, Adamant arrow 0.324→0.834, Coal 0.145→**0.503** (marginal), Rev
ether 0.600→0.945. Live `flip run`: `passed` 98 → 106; Death rune enters at
**#2 (80,607 gp/slot-hr)**, Chaos rune #18, Zulrah's scales #15.

Supporting outcome evidence (`flip grade`, 414 suggestions / 49 runs, pre-change
semantics 6, bucketed by price as a proxy for the thin/fast class): cheap
(<500gp) n=45, fill 67%, realized/expected **1.32**, **69,027 gp/slot-hr**; mid
n=50, 42%, 0.21, 56,446; expensive n=231, 35%, 0.37, 19,225. The cheap/fast
tier is the only one that beats its own forecast and it carries ~3.6× the
expensive tier's realized throughput — but n=45 is thin and price tier is a
rough proxy, so this motivates the change without sizing its payoff.

Watch: (1) `MaxPrefilterItems` = 200 is now much more binding — 760 items pass
the gate and the rank-200 `edge_flow` cutoff rose 219,355 → **703,334** (3.2×).
Truncation, not the gate, is now the real selector, and it ranks by
`volume × margin`, which structurally favors high-volume items. Ten previously
shortlisted gear items dropped out of the top 20; the two live runs are ~30min
apart so market drift and truncation crowding cannot be fully separated from
this pair alone — re-check with a controlled single-fetch comparison before
concluding. (2) Coal at 0.503 sits a hair above `PrefilterPassFraction`; it
will oscillate in and out. (3) Once semantics-7 rows age past
`horizon + sell_window`, grade per semantics 7 to confirm the newly-admitted
thin/fast cohort actually fills at the rate the cheap-tier evidence implies —
that is the real test of this change, and it is not yet run.

---

## 2026-08-23 — Slot time is measured per item, not charged as a flat horizon/2 (semantics 7 → 8)

> **Qualified 2026-08-26** (`plans/done/2026_08_26-order-size-time.md` asked this question
> explicitly, and the answer is not the flattering one). This entry reads as
> an unqualified improvement. It was an improvement on average and a
> REGRESSION for large orders, because the first-touch estimate that
> replaced the flat `horizon/2` times the first unit of an order, not the
> last. Measured on the operator's own filled buy orders over 2026-08 (443
> terminal rows, realized buy-leg hours capped at the horizon —
> `plans/done/2026_08_26-order-size-time-log.md` phase 0):
>
> | order size | flat `horizon/2` | first touch |
> | --- | --- | --- |
> | all (n=440) | 1.9x over-charged | **1.6x under-charged** |
> | < 1,000 units (n=309) | 2.1x over | **1.5x under** |
> | 1k–10k (n=56) | 3.2x over | **1.0x — right** |
> | >= 10k (n=75) | **1.2x over** | 3.0x under |
>
> So for orders of ten thousand units or more, the constant this entry
> removed was CLOSER to the truth than the estimate that replaced it. The
> per-item estimate is still the right shape — it is right on the nose in
> the 1k–10k band and it is what makes the metric a rate at all — but the
> quantity it estimated was the wrong one for a large order. Fixed in
> semantics 9 → 10, which charges the time to fill the WHOLE order.

Trigger: `flip grade` over semantics 6 (13,501 scored rows, `no_data` dropped,
grouped BY ITEM first — the web scheduler re-suggests the same item every tick,
so 13,501 rows come from only 188 items and the rows are not independent):

| tier | items | median fill | median stuck (`buy_only`) | median realized/expected |
|---|---|---|---|---|
| cheap, <500gp | 36 | 71% | 13% | 0.86 |
| mid, <50k | 37 | 44% | 28% | 0.40 |
| expensive | 115 | 36% | 33% | −0.23 |

115 of the 188 items the tool recommends are in the tier that completes both
legs least often and gets stuck holding inventory most often. (The −0.23 is
harsh as a P&L number — the grader marks a `buy_only` position to the last bid
it saw, i.e. an instant dump at the worst price, and the operator still holds
the item — but it is a fair reading of risk.) These items are not
mis-prefiltered: they pass every check in `Evaluate`. What was wrong was the
time in the rate.

Change: `internal/estimators` gains `TouchStats`, which returns
`TouchWithin`'s estimate **plus** `WaitH`, the recency-weighted median hours
from a censor-safe start to the FIRST bucket that touches the level, over that
same start population (`TouchWithin` is now a thin wrapper on it, so the wait
can never be derived from a different population than the probability; no
second fill walker — the rolling extreme still decides the hit, a `nextTouch`
backward pass only dates it). `internal/evaluate`'s `quoteAt` uses it to price
both legs the same way:

```
slot_hours = p_buy_lcb  × buy_wait_h + (1 − p_buy_lcb)  × horizon_hours
           + p_sell_lcb × hold_h     + (1 − p_sell_lcb) × sell_window_hours
```

The buy term was `horizon_hours / 2` for every item. `horizon_hours` is an
operator *deadline*, not an estimate of an item's speed, so `gp/slot-hr` was a
rate over a constant: a rune that fills in five minutes was charged the same
0.75 slot-hours as gear that sits for ninety, and the ranking between them was
off by the ratio of their true fill times — under-rating fast items and
over-rating slow ones, in opposite directions. Both legs now charge their
median completion time when they complete and their full window when they do
not, with the same LCB in the slot cost as in the numerator. No new config key
(Rule 4) and no new constant: the fallback when history shows no touch at all
is the existing `horizon_hours`. `Quote.BuyWaitH` is published through
`flip explain` (`buy_wait_h`, JSON + table) so the new term stays auditable.
Deliberately NOT changed: the sell leg is still charged unconditionally rather
than scaled by `p_buy`. A slot whose buy never fills is really freed at the
horizon, so this over-charges low-`p_buy` items — the conservative direction,
and a separate change from measuring the buy leg's time.

Validation:

- **Unit + parity suite green.** Two frozen fixtures deliberately regenerated,
  both surgical diffs: `internal/evaluate/testdata/evaluate_cases.json` (only
  `slot_hours`/`score` moved, plus the new `buy_wait_h` field now pinned per
  case) and `internal/backtest/testdata/replay_core_parity.json`. Law rune
  slot-hours **10.07 → 8.88** (buy wait 0.17h, `p_buy` 1.0) with score
  2547 → 2888; Dragon claws **25.94 → 27.43** (buy wait 1.33h, `p_buy` 0.37)
  with score 1648 → 1558. Three new `TestTouchStats*` cases pin the dating
  (uniform-wait series, the nil-when-no-touch contract, and a brute-force
  cross-check against a naive per-start rescan).
- **`e2e/` green**, goldens re-baselined with the reason in `_comment`: on both
  golden cases only the `score` column moved — **ids and order unchanged** —
  with Water rune 3141 → 3874 and Dragon claws 824 → 779. New
  `TestExplainSlotHoursIsPerItem` reproduces `slot_hours` from `explain
  --json`'s own published fields and asserts the fast commodity is charged
  less buy-leg time than the big-ticket item, which is exactly what the old
  flat model could not satisfy.
- **Live `flip run` A/B** (two runs a minute apart, same 200 evaluated / 114
  passed both sides, `--no-journal`): top-20 tier mix goes from 4 cheap / 16
  expensive to **9 cheap / 11 expensive**. Revenant ether #8 → **#3**, Chaos
  rune #12 → #10; Nature rune, Rune arrow, Gold ore, Air rune and Ancient
  essence enter, while Soulflame horn, Dragon harpoon, Amulet of fury, Arcane
  prayer scroll and Blood moon chestplate leave. That is the graded evidence's
  own recommendation applied to the shortlist.
- **`flip backtest --source db`** (608 cycles both sides): GP/cycle
  10,494 → 9,928 (−5.4%), total 6.38M → 6.04M, max drawdown flat
  (237,562 → 238,356); buy-touch realized 87% → **88%** (mean qty filled
  83% → **84%**), sell-touch realized 82% → **83%** (mean qty sold
  77% → **78%**). Read the P&L line with care and do not treat it as a
  regression: this replay advances one cycle per `horizon_hours` for every
  item and selects in fixed item order, so it gives **no credit whatsoever for
  a slot freed early** — the change cannot show its benefit here by
  construction. What it does reach is the q-grid: `Score()` picks the quote on
  the grid, so pricing time per item makes a tighter, faster spread beat a
  wider, slower one (fixture trace: Nature rune 145/151 → 146/149). Raw GP per
  fixed-length cycle falls slightly; the share of intended flips that actually
  complete rises on all four fill measures.

Open: semantics 7 (the prefilter quantile change) has no graded rows yet — the
oldest run needs `horizon + sell_window` = 2.5h and lands at 17:49 UTC today,
and only ~22 runs from a single 2h window exist. Grade it once it has a day or
two behind it, before reading stratum 8 against stratum 6.

Follow-up, same day — **the predicted buy wait is now journaled**
(journal schema v3 -> v4). `suggestions` gained a nullable
`expected_buy_wait_h` column, written by both journaling paths (`flip run`
and the live web scheduler). Without it `flip grade` could calibrate the
sell leg (`expected_hold_h`, journaled since v1) and had nothing at all to
check the buy leg against — the one term this change introduced. The
REALIZED wait needed no column: `internal/grade` already dates the buy touch
and the run_id is the moment the buy window opens, so the two subtract.
`grade` now prints `Buy wait: predicted X realized Y` beside the hold line,
and carries `buy_wait_pred`/`buy_wait_real` in `--json` plus
`expected_buy_wait_h`/`realized_buy_wait_h` in `--csv` (appended at the END
of the header, so every existing column keeps its index). Migration is
additive `ALTER TABLE ... ADD COLUMN` gated on `PRAGMA user_version`, the
same path v2 took; every row journaled before it reads back NULL and grade
skips it rather than guessing. Coverage: `TestMigrationV3ToV4AddsBuyWait
ColumnWithoutDataLoss` (a hand-built v3 database migrates with its rows
intact and a NULL prediction), a `buy_wait_calibration` case pinning the
population rule (a `buy_only` row counts, a `no_fill` row does not), and
e2e `TestGradeBuyWaitCalibration` (a seeded market that touches the bid 30
minutes into a 4h horizon grades as a 0.5h realized wait against a 0.1h
prediction).

First live read, before any of this was journaled — four semantics-8
suggestions the operator actually placed: Steel cannonball buy filled in
**2.6 min against a ~5 min prediction** (the model was right); Blood rune
buy @335 sat **60+ min unfilled** at p_buy 1.00 (`market.db` shows its bid
never below 337 after 16:50 — the level had drifted up, but the
recency-weighted history still scored 335 as certain); Air rune sell @6 sat
60+ min at the ask behind a 50,000-unit queue. Two failure modes worth
naming, neither introduced by this change but both now feeding a term that
ranks the shortlist: a quote can be stale relative to the current level, and
a touch is not a fill for an order at the back of the queue. Note also that
`buy_wait_h` bottoms out at exactly one 5m bucket (0.0833h) for every liquid
item — the finest the data resolves — so the term separates fast from slow
but not fast from fast.

Watch: (1) items whose history shows NO buy touch fall back to a full-horizon
buy leg, which is now a heavier charge than the old flat horizon/2 — intended,
but it means an item with sparse history is demoted rather than treated as
average. (2) The sell leg's unconditional charge (above) means a low-`p_buy`
item is penalised in both legs; if stratum 8 shows fast items now filling but
under-profiting, folding `p_buy` into the sell leg is the next lever, not a
re-tune of this one.
# 2026-08-28 — measurement/replay integrity

- Journal decisions now accept bounded opaque IDs and make identified
  retries idempotent; legacy accepts receive a two-second duplicate guard.
- Offer UUID backfills refuse to reuse a UUID, and replay exposes canonical
  timestamped buy fills, rolling four-hour limit accounting, ranked resource
  allocation, period bounds, and deterministic per-item P&L in JSON.
- The RuneLite API client stamps each decision request with a UUID.

# 2026-08-30 — the backtest now charges realized slot occupancy

Trigger: `plans/done/2026_08_30-sweep-slot-accounting.md`. `flip backtest` charged a cycle
for its buy window and nothing else — the decision grid advances by
`horizonS` alone and `GPPerHour` divides by `cfg.HorizonHours` — so
`sell_window_hours` appeared in no cost anywhere. Lengthening the sell
window bought P&L at a price of zero, which makes any horizon sweep read
off this harness untrustworthy.

Change, additive only. `estimators.RealizedSlotHours` +
`Outcome.RealizedSlotHours` now hold the one rule for how long a trade tied
up a slot: the buy leg to order completion (or the whole horizon if it did
not complete), then the sell leg to position completion (or the whole sell
window). The rule is three-state on the buy side — a buy that never touched
frees its slot at the horizon and has NO sell leg, while one that touched
but did not complete still holds a slot through the sell window for the
partial position. `internal/backtest` accumulates it into two new `Result`
fields, `SlotHours` and `GPPerSlotH`, printed beside the existing summary
line and emitted in `--json`. `panel.realizedSlotHours` — which already had
this rule, and whose doc comment carries the evidence for it — became a
pass-through onto the shared function, which is what stops the two
harnesses drifting.

**No strategy code changed.** `Quote.SlotHours`, the PREDICTED occupancy
with its deliberate asymmetry, is untouched, and nothing here is an argument
for charging `SellH`. Semantics unchanged.

Validation: `go vet` clean, `go test ./internal/...` and the e2e suite
green. The backtest no-op holds exactly — on a pinned run
(`--source db --end-ts 1788110100 --start-ts 1787500000`) the JSON gains
exactly `slot_hours` and `gp_per_slot_h` and every pre-existing field is
bit-identical, including `GPPerHour` 29920.840236686392 and the 64-item
list. The panel no-op holds exactly too: all three artefact files
byte-identical, so `plans/done/2026_08_26-sell-leg-fill-log.md`'s baselines remain valid.

### The sweep the metric was built for, and what it actually said

The plan predicted `GPPerHour` would climb with the sell window while
`GPPerSlotH` would not, and said plainly that if both climbed the premise
was wrong and that should be recorded here rather than shipping a metric
nobody needed. So, recorded: **on the rank test the prediction failed.**
With `H = 1h` fixed, `S` swept over {0.5, 1, 2, 4} on one pinned span
(164 identical cycles, same universe of 75), both metrics rank the arms
`4 > 2 > 1 > 0.5` and not one arm moves a position.

The magnitudes are where the effect turned out to live:

| step | gp/hour | gp/slot-hr |
| --- | --- | --- |
| S 0.5 -> 1 | +44.8% | +41.9% |
| S 1 -> 2 | +25.8% | +3.3% |
| S 2 -> 4 | +22.3% | +1.2% |
| S 0.5 -> 4 | +122.7% | +48.4% |

Past `S = 1`, about 95% of the apparent gain is bought with slot time the
old denominator did not charge. `RealSellTouch` rises 0.853 -> 0.960 and
`MeanSellFrac` 0.694 -> 0.934 across the sweep — the extra chances a longer
sell window buys — while `SlotHours` rises 987 -> 1482, the charge for them.
The metric was kept because it changes the CONCLUSION ("longer is
monotonically much better" becomes "S = 1 captures nearly all of it") even
without changing the ordering, and because this sweep pins `H`, which is the
case most favourable to `GPPerHour`; the cross-horizon comparability that is
`GPPerSlotH`'s actual claim is not exercised by it at all.

Two things a future sweep must not forget. `MeanBuyFrac` FALLS with `S`
(0.726 -> 0.645) because `S` reaches order sizing via `Quote.sellLegHours`
and `RoundTrip`, so an opposite-sign effect is still inside these numbers —
`gp/slot-hr` is a fairer denominator, not a controlled experiment. And
`GPPerHour / GPPerSlotH` on the default-tier run is 11.37, which is the
replay's mean CONCURRENTLY occupied slot count against a configured
`n_slots: 8`: cycles redeploy every `H` whether or not the last cycle's
trades are done, so `SlotHours` is a sum over deployed trades and is not a
wall-clock quantity. Fixing that is a persistent-portfolio simulator, still
out of scope.

Also noted: the sweep needed a new env-gated in-process driver
(`internal/backtest/sweep_sellwindow_test.go`, gated on `SWEEP_SLOT_OUT`,
skips in a normal test run) because the shipped surface cannot express it.
`config.tierWindows` splits a tier 50/50, so `--horizon` can only produce
`S == H`, and `horizon_hours`/`sell_window_hours` are in `RemovedKeys`.
Three of the four arms are configurations no operator can run. That is not
a case for re-opening the operator surface, but it is why the driver exists.

Evidence: `plans/done/2026_08_30-sweep-slot-accounting-log.md`.
