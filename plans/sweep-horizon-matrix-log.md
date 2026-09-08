# Independent buy/sell horizon matrix evidence

This is the completed independent buy/sell horizon experiment. Commit
`60b4dd366fcc366ba8eecf44c6821f8377695275` was the measured strategy. The
experiment driver that produced the raw cells had SHA-256
`1b922f036597753c6bc7c812a63abb55bbd3c5e4203a06628de5ebd819929e36`.
The driver and this record land together in the measurement-only commit that
contains this file. No production scoring, estimator, operator key, shipped
tier, or default changed.

## Method and coverage

Each cell copied the fully resolved configuration, then set `HorizonHours` and
`SellWindowHours` independently. The standard causal backtest path retained
the shipped estimator coupling: the buy recency half-life equals `H`, and the
sell recency half-life equals `S`. All causal cells used source `db`, universe
`prefilter`, top-n 200, score ranking, and realized slot-hour accounting.

The requested starts were not valid for this six-value grid. DB replay filters
the globally anchored decision grid rather than re-anchoring it at
`--start-ts`; `1786591500` and `1787441100` therefore produced different
effective starts for the 1.5h, 2.5h, and 3h buy steps. The driver fails this
condition in preflight. The starts were moved to the nearest later common 30h
grid points, and span 2's cap/end moved by the same four hours. The resulting
decision periods are both 226 hours and disjoint by 14 hours. The widest 3h
buy + 3h sell outcome closes three hours before each common end.

| span | start | last decision | common end | widest close | decision hours |
|---|---:|---:|---:|---:|---:|
| 1 | 1786598700 | 1787412300 | 1787444700 | 1787433900 | 226 |
| 2 | 1787462700 | 1788276300 | 1788308700 | 1788297900 | 226 |

At the final invariant replay, the database's derived overall coverage was
`1785972300..1788875100`, 9,674 of 9,677 five-minute windows (99.9690%). The
full required lookback-through-outcome ranges contained 4,836/4,837 windows
for span 1 and 4,834/4,837 for span 2. The missing epochs were `1787043900`
in both spans and `1787648400,1787648700` in span 2. Data extended well beyond
both pinned common ends, so later collection did not alter any resolved end or
cached identity.

Commands, from the repository root:

```sh
SWEEP_HORIZON_MATRIX_OUT=/private/tmp/horizon-matrix-independent-60b4dd3-causal \
SWEEP_HORIZON_MATRIX_WORKERS=2 \
go test ./internal/backtest -run '^TestSweepIndependentHorizonMatrix$' \
  -count=1 -timeout 8h -v

SWEEP_HORIZON_MATRIX_OUT=/private/tmp/horizon-matrix-independent-60b4dd3-top-volume \
SWEEP_HORIZON_MATRIX_UNIVERSE=top-volume \
SWEEP_HORIZON_MATRIX_WORKERS=2 \
go test ./internal/backtest -run '^TestSweepIndependentHorizonMatrix$' \
  -count=1 -timeout 8h -v
```

The causal run took 4,705 seconds and the control took 6,460 seconds. A second
invocation of each reused all 72 exact-identity cells and reran the machine
invariant checks in about three seconds. Each identity pins the span, H, S,
measured commit, driver digest, source/universe/top-n/ranking settings,
recency-coupling rule, resolved data end, and complete resolved configuration.

## Cross-arm invariants

All 36 causal cells within a span had exactly the same requested start,
last-decision timestamp, universe size, and admission summary. Every
`MaxWindowTS` stayed at or before the common end. Holding H fixed produced the
same final decision timestamp and cycle count for every S. Cycle counts were
905 / 453 / 151 / 114 / 91 / 76 for H = 0.25 / 0.5 / 1.5 / 2 / 2.5 / 3 in
each span; they are recorded only and are never compared as sample sizes
because the decision step changes with H.

| span | admission epochs | epoch range | admitted/epoch | union | schedule SHA-256 |
|---|---:|---|---|---:|---|
| 1 | 227 | 1786597200..1787410800 | 200..200 | 260 | `805e4e275945532200511b78f953d091fe4c863570910812a901d20da11e244e` |
| 2 | 227 | 1787461200..1788274800 | 200..200 | 263 | `256838e38bbb8a521f6253920f189028d5a24c74b95ef119ff73e9f3724dae18` |

The matched top-volume control used one fixed 199-item universe in both spans
and passed the corresponding timestamp, decision-grid, size, and outcome-end
checks.

## Causal gp/slot-hr matrices

Buy window H is the row and sell window S is the column.

Span 1:

| H \ S | 0.25 | 0.5 | 1.5 | 2 | 2.5 | 3 |
|---:|---:|---:|---:|---:|---:|---:|
| 0.25 | 1578.4 | 3173.8 | 5195.2 | 5237.5 | 5246.9 | 5648.8 |
| 0.5 | 2154.6 | 4666.2 | 7580.7 | 8488.9 | 8654.3 | 8265.3 |
| 1.5 | 4011.5 | 9509.1 | 15139.9 | 15836.0 | 15142.2 | 14812.1 |
| 2 | 3967.5 | 10516.3 | 17791.3 | 16685.0 | 15614.2 | 16502.3 |
| 2.5 | 3876.5 | 11029.1 | 20534.7 | 19770.9 | 21900.1 | 20062.2 |
| 3 | 4466.7 | 14691.3 | 20435.7 | 20810.8 | **21905.5** | 20831.0 |

Span 2:

| H \ S | 0.25 | 0.5 | 1.5 | 2 | 2.5 | 3 |
|---:|---:|---:|---:|---:|---:|---:|
| 0.25 | 2191.1 | 4038.6 | 4945.4 | 5199.4 | 5438.1 | 5593.5 |
| 0.5 | 2047.0 | 4824.9 | 8055.5 | 8135.1 | 8327.3 | 8583.9 |
| 1.5 | 4183.7 | 9348.8 | 15685.8 | 15168.6 | 14938.9 | 15177.1 |
| 2 | 3671.6 | 10157.2 | 17773.4 | 17831.1 | 17509.0 | 16249.4 |
| 2.5 | 4140.2 | 12361.9 | 21831.9 | 21091.3 | 20995.0 | 21072.7 |
| 3 | 3605.4 | 10997.1 | 22333.2 | **22650.9** | 21182.6 | 20111.8 |

Pooled, using `sum(P&L across spans) / sum(realized slot-hours across spans)`:

| H \ S | 0.25 | 0.5 | 1.5 | 2 | 2.5 | 3 |
|---:|---:|---:|---:|---:|---:|---:|
| 0.25 | 1901.9 | 3611.0 | 5067.4 | 5218.0 | 5344.1 | 5621.1 |
| 0.5 | 2097.6 | 4749.2 | 7824.5 | 8305.9 | 8487.2 | 8427.3 |
| 1.5 | 4100.3 | 9426.5 | 15427.3 | 15484.8 | 15036.6 | 14997.2 |
| 2 | 3814.2 | 10335.0 | 17782.0 | 17262.7 | 16559.5 | 16375.3 |
| 2.5 | 4013.6 | 11712.2 | 21198.2 | 20440.1 | 21438.8 | 20571.7 |
| 3 | 4019.2 | 12819.0 | 21378.3 | **21734.6** | 21540.6 | 20479.6 |

For the pooled winner `(3,2)`, this is
`(11,853,489 + 13,007,287) / (569.6 + 574.2) = 21,734.6` gp/slot-hr using
unrounded slot-hours in the actual calculation. It is not the mean of
20,810.8 and 22,650.9.

## Complete causal rankings

Rates are gp/slot-hr. These rankings contain all 36 cells per result; the
matrices above retain their row/column positions.

| rank | span 1 H,S | span 1 rate | span 2 H,S | span 2 rate | pooled H,S | pooled rate |
|---:|:---:|---:|:---:|---:|:---:|---:|
| 1 | 3,2.5 | 21905.5 | 3,2 | 22650.9 | 3,2 | 21734.6 |
| 2 | 2.5,2.5 | 21900.1 | 3,1.5 | 22333.2 | 3,2.5 | 21540.6 |
| 3 | 3,3 | 20831.0 | 2.5,1.5 | 21831.9 | 2.5,2.5 | 21438.8 |
| 4 | 3,2 | 20810.8 | 3,2.5 | 21182.6 | 3,1.5 | 21378.3 |
| 5 | 2.5,1.5 | 20534.7 | 2.5,2 | 21091.3 | 2.5,1.5 | 21198.2 |
| 6 | 3,1.5 | 20435.7 | 2.5,3 | 21072.7 | 2.5,3 | 20571.7 |
| 7 | 2.5,3 | 20062.2 | 2.5,2.5 | 20995.0 | 3,3 | 20479.6 |
| 8 | 2.5,2 | 19770.9 | 3,3 | 20111.8 | 2.5,2 | 20440.1 |
| 9 | 2,1.5 | 17791.3 | 2,2 | 17831.1 | 2,1.5 | 17782.0 |
| 10 | 2,2 | 16685.0 | 2,1.5 | 17773.4 | 2,2 | 17262.7 |
| 11 | 2,3 | 16502.3 | 2,2.5 | 17509.0 | 2,2.5 | 16559.5 |
| 12 | 1.5,2 | 15836.0 | 2,3 | 16249.4 | 2,3 | 16375.3 |
| 13 | 2,2.5 | 15614.2 | 1.5,1.5 | 15685.8 | 1.5,2 | 15484.8 |
| 14 | 1.5,2.5 | 15142.2 | 1.5,3 | 15177.1 | 1.5,1.5 | 15427.3 |
| 15 | 1.5,1.5 | 15139.9 | 1.5,2 | 15168.6 | 1.5,2.5 | 15036.6 |
| 16 | 1.5,3 | 14812.1 | 1.5,2.5 | 14938.9 | 1.5,3 | 14997.2 |
| 17 | 3,0.5 | 14691.3 | 2.5,0.5 | 12361.9 | 3,0.5 | 12819.0 |
| 18 | 2.5,0.5 | 11029.1 | 3,0.5 | 10997.1 | 2.5,0.5 | 11712.2 |
| 19 | 2,0.5 | 10516.3 | 2,0.5 | 10157.2 | 2,0.5 | 10335.0 |
| 20 | 1.5,0.5 | 9509.1 | 1.5,0.5 | 9348.8 | 1.5,0.5 | 9426.5 |
| 21 | 0.5,2.5 | 8654.3 | 0.5,3 | 8583.9 | 0.5,2.5 | 8487.2 |
| 22 | 0.5,2 | 8488.9 | 0.5,2.5 | 8327.3 | 0.5,3 | 8427.3 |
| 23 | 0.5,3 | 8265.3 | 0.5,2 | 8135.1 | 0.5,2 | 8305.9 |
| 24 | 0.5,1.5 | 7580.7 | 0.5,1.5 | 8055.5 | 0.5,1.5 | 7824.5 |
| 25 | 0.25,3 | 5648.8 | 0.25,3 | 5593.5 | 0.25,3 | 5621.1 |
| 26 | 0.25,2.5 | 5246.9 | 0.25,2.5 | 5438.1 | 0.25,2.5 | 5344.1 |
| 27 | 0.25,2 | 5237.5 | 0.25,2 | 5199.4 | 0.25,2 | 5218.0 |
| 28 | 0.25,1.5 | 5195.2 | 0.25,1.5 | 4945.4 | 0.25,1.5 | 5067.4 |
| 29 | 0.5,0.5 | 4666.2 | 0.5,0.5 | 4824.9 | 0.5,0.5 | 4749.2 |
| 30 | 3,0.25 | 4466.7 | 1.5,0.25 | 4183.7 | 1.5,0.25 | 4100.3 |
| 31 | 1.5,0.25 | 4011.5 | 2.5,0.25 | 4140.2 | 3,0.25 | 4019.2 |
| 32 | 2,0.25 | 3967.5 | 0.25,0.5 | 4038.6 | 2.5,0.25 | 4013.6 |
| 33 | 2.5,0.25 | 3876.5 | 2,0.25 | 3671.6 | 2,0.25 | 3814.2 |
| 34 | 0.25,0.5 | 3173.8 | 3,0.25 | 3605.4 | 0.25,0.5 | 3611.0 |
| 35 | 0.5,0.25 | 2154.6 | 0.25,0.25 | 2191.1 | 0.5,0.25 | 2097.6 |
| 36 | 0.25,0.25 | 1578.4 | 0.5,0.25 | 2047.0 | 0.25,0.25 | 1901.9 |

## Marginal effects

The pooled consecutive buy-window deltas, holding S fixed, are:

| H step \ S | 0.25 | 0.5 | 1.5 | 2 | 2.5 | 3 |
|:---|---:|---:|---:|---:|---:|---:|
| 0.25→0.5 | +195.7 | +1138.2 | +2757.0 | +3087.9 | +3143.1 | +2806.2 |
| 0.5→1.5 | +2002.8 | +4677.4 | +7602.9 | +7178.9 | +6549.5 | +6569.9 |
| 1.5→2 | -286.1 | +908.5 | +2354.7 | +1777.9 | +1522.8 | +1378.2 |
| 2→2.5 | +199.4 | +1377.3 | +3416.1 | +3177.4 | +4879.4 | +4196.3 |
| 2.5→3 | +5.6 | +1106.7 | +180.1 | +1294.5 | +101.8 | -92.0 |

The pooled consecutive sell-window deltas, holding H fixed, are:

| H \ S step | 0.25→0.5 | 0.5→1.5 | 1.5→2 | 2→2.5 | 2.5→3 |
|---:|---:|---:|---:|---:|---:|
| 0.25 | +1709.1 | +1456.5 | +150.6 | +126.1 | +277.0 |
| 0.5 | +2651.6 | +3075.3 | +481.4 | +181.3 | -59.9 |
| 1.5 | +5326.2 | +6000.8 | +57.4 | -448.1 | -39.4 |
| 2 | +6520.7 | +7447.1 | -519.4 | -703.2 | -184.1 |
| 2.5 | +7698.6 | +9485.9 | -758.1 | +998.7 | -867.1 |
| 3 | +8799.7 | +8559.3 | +356.4 | -194.0 | -1061.0 |

Both spans show the same large benefit from increasing H through 1.5h and
usually through 2.5h when S is at least 0.5h. At H=2.5..3, the last buy step
is mixed or small except at S=2. Sell-window gains are large through 1.5h;
beyond 1.5h they become small, mixed, or negative. This is why the stable
region has a longer buy leg than the pooled winning sell leg.

## Leaders, diagonal, and stability

| cell | pooled rank/rate | span | rate | buy touch/fraction | sell touch/fraction | drawdown | deployed slot-h |
|:---:|:---:|:---:|---:|:---:|:---:|---:|---:|
| 3,2 | 1 / 21734.6 | 1 | 20810.8 | .964 / .889 | .928 / .871 | 221077 | 569.6 |
| 3,2 |  | 2 | 22650.9 | .960 / .894 | .946 / .876 | 50084 | 574.2 |
| 3,2.5 | 2 / 21540.6 | 1 | 21905.5 | .963 / .882 | .942 / .900 | 339966 | 621.3 |
| 3,2.5 |  | 2 | 21182.6 | .950 / .880 | .934 / .887 | 466912 | 633.2 |
| 2.5,2.5 | 3 / 21438.8 | 1 | 21900.1 | .962 / .870 | .941 / .897 | 182167 | 699.1 |
| 2.5,2.5 |  | 2 | 20995.0 | .950 / .860 | .943 / .898 | 156218 | 726.6 |
| 3,1.5 | 4 / 21378.3 | 1 | 20435.7 | .968 / .906 | .915 / .834 | 280472 | 538.6 |
| 3,1.5 |  | 2 | 22333.2 | .963 / .906 | .935 / .851 | 266314 | 531.6 |
| 2.5,1.5 | 5 / 21198.2 | 1 | 20534.7 | .966 / .887 | .936 / .861 | 262554 | 576.3 |
| 2.5,1.5 |  | 2 | 21831.9 | .957 / .895 | .935 / .855 | 126146 | 603.3 |

The exact winner is not stable: span 1 selects `(3,2.5)` while span 2 selects
`(3,2)`. Those two cells rank first/fourth and fourth/first across the spans,
so the common region is stable even though the exact S value is not. Every
span's top eight cells, and the pooled top eight, are in `H=2.5..3,
S=1.5..3`. The pooled top three differ by only 1.38%.

The span-1 and pooled winners are off the `H=S` diagonal; the span-2 winner is
also off-diagonal. `(2.5,2.5)` is the best tested diagonal in both spans, but
it ranks second in span 1 and seventh in span 2. Its pooled rate is only 1.36%
below `(3,2)`, which describes a broad plateau rather than a sharply identified
point.

## Comparison with the preliminary shipped-tier diagonal

Commit `60b4dd3` previously measured only the shipped `H=S` diagonal at
0.25h, 0.5h, 2h, and 4h. The overlapping new diagonal cells preserve its main
direction: short windows lose decisively and 2h is much stronger. The old/new
rates were 1584/1578, 4714/4666, and 16437/16685 in span 1; 2258/2191,
5190/4825, and 17923/17831 in span 2. Small differences are expected because
the independent grid required adjusted common starts and a shifted second
span. The old 4h cell was not part of the declared 3h-bounded matrix and is
not silently treated as a matched result here. The earlier log is now titled
and described as the shipped-tier diagonal sweep rather than the completed
end-to-end experiment.

## Matched top-volume control

The fixed-panel control's pooled winner was also `(3,2)`, at 22,201.4
gp/slot-hr. Its span-1 winner was `(3,2)` at 20,564.3, whereas causal
admission selected `(3,2.5)` at 21,905.5. Its span-2 winner was `(3,2)` at
23,897.3, the same cell selected causally. Thus causal admission changes the
leading cell in span 1, but not span 2 or pooled. The complete control matrices
and rankings are retained in the scratch summary rather than mixed into the
primary causal tables.

## Decision and limitation

Do not change the default. This is not a positive result for the current
30-minute default: `(0.25,0.25)` ranks last in span 1, 35th in span 2, and
last pooled. The evidence identifies a stable long-buy region, but not one
exact sell window. The pooled winner's lead is only 0.90% over `(3,2.5)` and
1.38% over `(2.5,2.5)`, causal admission changes one span's winner, the exact
leaders are off-diagonal, and the best tested diagonal `(2.5,2.5)` is not a
shipped tier. Selecting an exact default from the pooled rate would overstate
the result. No separate strategy commit follows this measurement commit.

The replay still has no persistent portfolio. It redeploys on each buy
window's decision grid even when earlier trades could still occupy slots.
Realized slot-hours correctly charge each deployed trade and provide the
comparative denominator, but they do not enforce feasible cross-cycle slot
occupancy. This known limitation is not a blocker for the comparative sweep.

Raw causal artifacts (72 `result.json` files, 72 identities, and summaries):
`/private/tmp/horizon-matrix-independent-60b4dd3-causal`.

Raw matched-control artifacts:
`/private/tmp/horizon-matrix-independent-60b4dd3-top-volume`.

Cached invariant-check transcripts:
`/private/tmp/horizon-matrix-causal-cache-check.txt` and
`/private/tmp/horizon-matrix-control-cache-check.txt`.
