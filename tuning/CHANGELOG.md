# Tuning changelog

Every algorithm change made through `/tune` gets an entry: what triggered it,
what changed, the evidence, and the before/after validation numbers. Read this
before making a new change — if a parameter has oscillated (raised in one
entry, lowered in another), that's a sign the feedback is noise or the real
problem is structural, not a threshold.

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

## 2026-08-06 (b) — OU half-life fallback to 1h mids on sparse 5m series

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
