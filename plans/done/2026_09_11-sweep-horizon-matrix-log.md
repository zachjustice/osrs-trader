# Independent buy/sell horizon matrix — second run, direction flip

This is the second full independent buy/sell horizon experiment. The first is
`plans/done/2026_09_08-sweep-horizon-matrix-log.md`, measured at commit
`60b4dd366fcc366ba8eecf44c6821f8377695275`. This run was measured at commit
`2b2c44019b9d4fb42a0df7c93516fddca8adc82c`, using the same driver file
(`internal/backtest/sweep_horizon_matrix_test.go`, SHA-256
`e5d2827fad07486151291b288657a238defd9ae1b19f66df7f6ee56b886b0aa3`) and the
same grid, spans, and cell definitions as the first run. No production
scoring, estimator, operator key, shipped tier, or default changed by this
run.

Between the two runs, commit `2ed544c` ("Select the DB backtest universe per
cycle, from prior data only") made the prefilter arm's per-cycle candidate
admission use only prior data, closing a look-ahead leak in how the historical
admission schedule was built. Three further commits landed before this run
(`eb23336`, `9e6ada4`, `6c268eb`, all reworking the top-volume schedule's
construction) were audited and confirmed not to touch the prefilter arm's
admission/window logic — see "Direction flip" below.

## Method and coverage

Same grid (`H,S ∈ {0.25,0.5,1.5,2,2.5,3}`, 36 cells), same two 226-hour causal
spans, same `--source db --top-n 200` and realized slot-hour accounting as the
first run. Both arms ran against a static `.backup` snapshot of the operator's
live `market.db` in an isolated git worktree, not the live store, to avoid the
prior attempts' non-termination against a store under concurrent write by
`flip collect`.

| span | start | last decision | common end | decision hours |
|---|---:|---:|---:|---:|
| 1 | 1786598700 | 1787412300 | 1787444700 | 226 |
| 2 | 1787462700 | 1788276300 | 1788308700 | 226 |

Database coverage at replay: `1785972300..1789176600`/`1789212900`,
10,679/10,682 five-minute windows (99.9719%) for both arms.

Wall time: prefilter arm 2,932.6s (49 minutes), top-volume control arm
5,057.8s (84 minutes) — the top-volume arm was the slower one this time,
opposite the first run.

Prefilter admission schedules:

| span | epochs | epoch range | admitted/epoch | union | schedule SHA-256 |
|---|---:|---|---|---:|---|
| 1 | 227 | 1786597200..1787410800 | 200..200 | 260 | `93f792634663578417b2aa0f1f30fb3c773ff1a89535e6acd6c6e5a98809bbb0` |
| 2 | 227 | 1787461200..1788274800 | 200..200 | 268 | `2dfd55c14d0d510dd75e515bd489beb0fc2c677bafb8892fd5f1986706db5e99` |

Top-volume universes (fixed per span): span 1 union 256 items, SHA-256
`f4f5f419b2ccabdf349c48235bd25b8a90210c8d110dde55c8bd35d58ec96b36`; span 2
union 268 items, SHA-256 `2dfd55c14d0d510dd75e515bd489beb0fc2c677bafb8892fd5f1986706db5e99`.

## Prefilter gp/slot-hr matrices

Buy window H is the row, sell window S is the column.

Span 1:

| H \ S | 0.25 | 0.5 | 1.5 | 2 | 2.5 | 3 |
|---:|---:|---:|---:|---:|---:|---:|
| 0.25 | -1543.9 | -67.2 | 3489.8 | 4781.0 | 5810.1 | 5931.7 |
| 0.5 | -1881.2 | -563.2 | 5797.2 | 6001.5 | 7943.7 | **8543.7** |
| 1.5 | -1450.0 | -421.5 | 1792.3 | 4331.1 | 5265.7 | 5314.6 |
| 2 | -1172.7 | -601.0 | 3216.3 | 3192.6 | 4057.7 | 4679.5 |
| 2.5 | -819.4 | -2566.4 | 3551.4 | 3929.5 | 5292.5 | 3421.2 |
| 3 | -1196.2 | -743.1 | 3118.1 | 1562.8 | 3370.5 | 2316.8 |

Span 2:

| H \ S | 0.25 | 0.5 | 1.5 | 2 | 2.5 | 3 |
|---:|---:|---:|---:|---:|---:|---:|
| 0.25 | -736.9 | 331.2 | 3429.5 | 4623.7 | 4750.3 | 5029.3 |
| 0.5 | -511.9 | 453.6 | 3292.1 | 4224.8 | 4241.9 | **5445.6** |
| 1.5 | -835.5 | 1501.5 | 4100.6 | 4915.1 | 3803.0 | 4004.4 |
| 2 | -1393.9 | 806.2 | 3742.5 | 4371.1 | 3575.1 | 3161.3 |
| 2.5 | -934.2 | 1746.4 | 2326.2 | 3479.6 | 4164.2 | 4413.3 |
| 3 | -396.0 | 634.5 | 3313.6 | 3812.0 | 4694.5 | 5252.2 |

Pooled, `sum(P&L across spans) / sum(realized slot-hours across spans)`:

| H \ S | 0.25 | 0.5 | 1.5 | 2 | 2.5 | 3 |
|---:|---:|---:|---:|---:|---:|---:|
| 0.25 | -1130.2 | 134.3 | 3459.4 | 4702.1 | 5279.6 | 5480.7 |
| 0.5 | -1206.2 | -26.8 | 4513.1 | 5096.7 | 6059.3 | **6973.0** |
| 1.5 | -1109.0 | 602.9 | 3074.5 | 4639.3 | 4533.6 | 4650.9 |
| 2 | -1288.9 | 186.5 | 3500.3 | 3826.4 | 3820.0 | 3927.6 |
| 2.5 | -883.3 | -186.7 | 2949.2 | 3700.4 | 4714.7 | 3934.8 |
| 3 | -738.3 | -28.7 | 3218.3 | 2798.2 | 4053.4 | 3808.5 |

Both spans select the same winner: `(H=0.5, S=3)`, at 8,543.7 in span 1 and
5,445.6 in span 2 — the exact cell replicates, but its magnitude does not
(a 57% spread between spans). Pooled: 6,973.0.

## Prefilter complete pooled ranking

| rank | H | S | diagonal | gp/slot-hr | rank | H | S | diagonal | gp/slot-hr |
|---:|---:|---:|:---:|---:|---:|---:|---:|:---:|---:|
| 1 | 0.5 | 3 |  | 6973.0 | 19 | 2 | 1.5 |  | 3500.3 |
| 2 | 0.5 | 2.5 |  | 6059.3 | 20 | 0.25 | 1.5 |  | 3459.4 |
| 3 | 0.25 | 3 |  | 5480.7 | 21 | 3 | 1.5 |  | 3218.3 |
| 4 | 0.25 | 2.5 |  | 5279.6 | 22 | 1.5 | 1.5 | yes | 3074.5 |
| 5 | 0.5 | 2 |  | 5096.7 | 23 | 2.5 | 1.5 |  | 2949.2 |
| 6 | 2.5 | 2.5 | yes | 4714.7 | 24 | 3 | 2 |  | 2798.2 |
| 7 | 0.25 | 2 |  | 4702.1 | 25 | 1.5 | 0.5 |  | 602.9 |
| 8 | 1.5 | 3 |  | 4650.9 | 26 | 2 | 0.5 |  | 186.5 |
| 9 | 1.5 | 2 |  | 4639.3 | 27 | 0.25 | 0.5 |  | 134.3 |
| 10 | 1.5 | 2.5 |  | 4533.6 | 28 | 0.5 | 0.5 | yes | -26.8 |
| 11 | 0.5 | 1.5 |  | 4513.1 | 29 | 3 | 0.5 |  | -28.7 |
| 12 | 3 | 2.5 |  | 4053.4 | 30 | 2.5 | 0.5 |  | -186.7 |
| 13 | 2.5 | 3 |  | 3934.8 | 31 | 3 | 0.25 |  | -738.3 |
| 14 | 2 | 3 |  | 3927.6 | 32 | 2.5 | 0.25 |  | -883.3 |
| 15 | 2 | 2 | yes | 3826.4 | 33 | 1.5 | 0.25 |  | -1109.0 |
| 16 | 2 | 2.5 |  | 3820.0 | 34 | 0.25 | 0.25 | yes | -1130.2 |
| 17 | 3 | 3 | yes | 3808.5 | 35 | 0.5 | 0.25 |  | -1206.2 |
| 18 | 2.5 | 2 |  | 3700.4 | 36 | 2 | 0.25 |  | -1288.9 |

Every shipped diagonal tier tested here (`0.25,0.25`, `0.5,0.5`, `2,2`) is in
the bottom third or middle of the ranking (34th, 28th, 15th of 36). The best
diagonal cell, `(2.5,2.5)`, ranks 6th at 4,714.7 — 32% below the pooled winner.

## Top-volume control: opposite plateau, agrees with itself across spans

The matched control's pooled winner is `(H=3, S=2.5)` at 13,052.3, with
`(3,3)`, `(2.5,2)`, `(1.5,3)`, `(2.5,3)`, `(2,3)`, `(2.5,2.5)`, `(1.5,2.5)`,
`(1.5,2)` all within 8% of the top (a broad long-buy/long-sell plateau,
`H≥1.5, S≥2`). Both spans agree on this region (span 1 top cell `(1.5,3)` at
12,680.1; span 2 top cell `(3,2.5)` at 13,876.0 — see per-arm summaries for
full matrices). Full matrices and rankings:
`data/horizon-sweep-results/topvolume/summary.md`.

The prefilter arm and the top-volume control do not just disagree in
magnitude here, they disagree in shape: prefilter wants a short buy window and
a long sell window; top-volume wants both windows long. Per this experiment's
own framing, prefilter is the one to trust, since it reflects the causal
admission universe the strategy actually operates under; top-volume is only
liquidity-matched, not decision-matched.

## Direction flip from the first run

The first run (commit `60b4dd3`, before the causal-admission fix) found the
prefilter arm's pooled winner at `(H=3, S=2)` — long buy, mid-length sell —
with the whole top-eight region concentrated at `H=2.5..3`. This run finds the
pooled winner at `(H=0.5, S=3)` — short buy, long sell — with `H≥1.5` cells
now mediocre-to-bad. This is a change in shape, not just magnitude.

Between the two runs, `2ed544c` made the prefilter arm's per-cycle candidate
admission use only prior data (previously it could see future data when
building the historical admission schedule). Three further commits that
landed before this run — `eb23336` (top-volume schedule construction, now via
a single sliding scan instead of one query per epoch), `9e6ada4` (add the
`universe_sha256` identity field), and `6c268eb` (key the top-volume schedule
on hourly epochs via a shared `scheduleEpochRange` helper) — were each audited
by diff review. None touch the prefilter arm's admission or window logic in a
way that could leak future data or otherwise change its causal behavior: two
are confined to the top-volume-only code path, and the third's shared helper
computes byte-identical epoch bounds to the inline code it replaced whenever
both timestamp pins are supplied, which the prefilter path always does. This
leaves `2ed544c` as the leading, and only currently identified, explanation
for the flip. This audit covered only these three commits, not a full
re-audit of `2ed544c` itself or of every commit between the two runs.

Interestingly, this run's shape (`H` short, `S` long) resembles the *first*
run's matched top-volume control shape less than it resembles nothing tested
before — the first run's top-volume control also preferred `H=2.5..3`, so this
is a genuinely new pattern, not one arm converging on what the other arm
always said.

## Decision and limitation

No config or default changed. This run is evidence toward, not proof of, an
off-diagonal optimum: it rests on the same two 226-hour spans as the first
run, the exact winning cell replicates exactly across both spans but its
margin swings by more than half between them, and a previous run on this same
grid already flip-flopped in direction once as a result of a causal-integrity
fix. Given that history, a third independent span is warranted before treating
`(H=0.5, S=3)` (or any specific cell) as a basis for a config change. One is
available in `data/market.db` now, immediately after span 2's end, running to
the current data edge with the outcome-slack tail collected live over roughly
the next day (see below).

If a third span is run and confirms `(H=0.5, S=3)` — or a nearby off-diagonal
cell in the same short-buy/long-sell region — as a stable top-1/top-3 result,
the natural next step is reopening `trade_horizon_minutes`, which was
deliberately closed to a single H=S value in `plans/done/2026_08_29-trade-horizon-tiers.md`,
into an operator surface of explicit `(buy, sell)` tier pairs (not two
independently-combining lists, to keep the config surface limited to cells
that have actually been swept).

Raw artifacts (72 `result.json` files, 72 identities, and summaries) for both
arms are archived at `data/horizon-sweep-results/{prefilter,topvolume}/` on
the operator's machine (this path is gitignored; not part of the repository).
