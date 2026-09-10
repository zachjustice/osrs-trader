# Recency half-life sweep evidence

This is the implementation and measurement record for
`plans/done/2026_08_30-sweep-recency-half-life.md`. Phase 1/1b landed in `61f3d27`. This log
records Phase 2 and the resulting Phase 3 decision. No shipped estimator,
constant, config key, or default changed.

## Method

The env-gated driver is
`internal/experiment/panel/recency_sweep_test.go`. It rebuilt the panel for
every cell because the recency half-life can change the chosen buy, sell,
quantity, rejection, and therefore the realized label. It used:

- pinned market boundary `end_ts=1788311100`;
- one common set of 2,085 journal ticks, from `1786848563` through
  `1788307486`;
- the widest tested outcome span, 1h, for every cell;
- windows `{0.25h, 0.5h}` crossed with recency half-lives
  `{0.25h, 0.5h, 1.5h, 4h, 24h}` on both legs;
- one output directory and `arm.txt` identity beside each `panel.gob`;
- three expanding-origin evaluation folds, separated by the common 1h
  embargo.

The folds were disjoint:

| fold | evaluation timestamps | ticks |
|---|---:|---:|
| window-1 | 1788107522..1788122821 | 206 |
| window-2 | 1788132720..1788234601 | 287 |
| window-3 | 1788238204..1788307486 | 375 |

Run command:

```sh
PANEL_OUT=/private/tmp/recency-half-life-1788311100 \
PANEL_END_TS=1788311100 \
go test ./internal/experiment/panel \
  -run TestRecencyHalfLifeSweep -count=1 -timeout 20m -v
```

The driver is resumable, but only reuses a gob when its cell directory's
`arm.txt` exactly matches the requested window, both half-lives, and coupled
status. The first run hit Go's default 10-minute test timeout during the final
cell; the completed nine identity-checked cells were reused and only the last
cell was rebuilt under the explicit timeout. A final all-cached run reproduced
the report in 1.9 seconds.

## Results

Absolute deltas are the primary comparison. Percentages are shown too, but a
low control window can magnify them.

### 0.25h operator window

| fold | coupled 0.25h | 0.5h | 1.5h | 4h | 24h |
|---|---:|---:|---:|---:|---:|
| window-1 | 10,989 | 10,507 (-482) | **11,080 (+91)** | 9,743 (-1,246) | 9,941 (-1,048) |
| window-2 | 5,334 | 8,111 (+2,777) | 9,125 (+3,792) | 9,098 (+3,764) | **9,406 (+4,072)** |
| window-3 | 2,278 | 3,572 (+1,294) | 4,460 (+2,182) | **4,487 (+2,209)** | 3,865 (+1,587) |
| **pooled** | **5,454** | **6,792 (+1,339, +24.5%)** | **7,626 (+2,173, +39.8%)** | **7,376 (+1,922, +35.2%)** | **7,275 (+1,821, +33.4%)** |

The 1.5h half-life was the best pooled arm and was positive against the
coupled control in all three folds. Each fold still chose a different absolute
winner, so the axis did not identify a stable global optimum.

### 0.5h operator window

| fold | 0.25h | coupled 0.5h | 1.5h | 4h | 24h |
|---|---:|---:|---:|---:|---:|
| window-1 | 15,402 (-2,121) | 17,522 | 17,337 (-185) | 16,862 (-661) | **18,244 (+721)** |
| window-2 | 11,518 (-3,106) | 14,624 | 14,811 (+186) | 15,652 (+1,028) | **16,501 (+1,876)** |
| window-3 | 8,131 (-1,274) | 9,405 | 11,415 (+2,010) | 11,053 (+1,648) | **11,539 (+2,134)** |
| **pooled** | **10,992 (-2,002, -15.4%)** | **12,995** | **13,888 (+894, +6.9%)** | **13,892 (+898, +6.9%)** | **14,694 (+1,699, +13.1%)** |

The 1.5h floor improved the pooled result, but it did not beat the coupled
control in every disjoint fold: window-1 moved -185 gp/slot-hr (-1.06%),
window-2 +186 (+1.27%), and window-3 +2,010 (+21.38%). A 24h half-life won all
three 0.5h folds, while it lost window-1 at the 0.25h operator window. The
preferred half-life therefore depends on the operator window or on downstream
selection effects; the sweep does not support calling one value a measured
market constant.

## Diagnostics

Changing the half-life moved more than Wilson shrinkage:

| window | half-life | labelled | y_buy | rejected | tradable | qty p25/p50/p75 | `n_conditioning` p25/p50/p75 |
|---|---:|---:|---:|---:|---:|---:|---:|
| 0.25 | coupled 0.25 | 78,731 | 36,311 | 61,879 | 21,052 | 0/1/3,390 | 35/76/130 |
| 0.25 | 1.5 | 78,731 | 35,567 | 63,569 | 19,405 | 0/1/3,848 | 34/75/127 |
| 0.5 | coupled 0.5 | 80,906 | 47,657 | 46,939 | 36,035 | 0/2/10,349 | 37/80/136 |
| 0.5 | 1.5 | 80,903 | 46,758 | 50,124 | 32,870 | 0/1/10,349 | 37/79/132 |

Label coverage was effectively fixed, but the 1.5h arm rejected more rows and
changed roughly 20-26% of deployed selections. Mean per-tick selection overlap
with the coupled control was 0.736-0.783 at the 0.25h window and 0.790-0.803 at
the 0.5h window. Median raw `n_conditioning` did not increase; it moved 76 ->
75 and 80 -> 79. The gain is therefore not evidence that the arm merely found
more sell-conditioning observations. Price quartiles were nearly unchanged,
while quantity and admission moved materially.

## Guardrails and decision

Topaz ring and Wizard boots had no rows in this journal-derived candidate
panel. One Verac's row existed and was rejected under every cell. None of the
three guardrails was selected, but absence is not a positive safety result.
This is a limitation of the journal candidate population, not something the
sweep can repair after the fact.

**Decision: keep the shipped coupling.** The target metric moved and a 1.5h
floor is the only serious follow-up candidate: it was best pooled at 0.25h and
improved the pooled 0.5h result. It did not clear the plan's strict ship gate,
because it lost one disjoint 0.5h fold and the named thin-item guardrails were
not measurable. A later shipping change must broaden those guardrails or add
new independent history; it must not cite the pooled percentage alone.

The experiment artifacts remain in
`/private/tmp/recency-half-life-1788311100`. They are intentionally not checked
in; the driver and this evidence record are.
