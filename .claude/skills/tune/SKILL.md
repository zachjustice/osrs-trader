---
name: tune
description: Improve the flip trading algorithm from operator feedback and graded suggestion history. Use when the user gives feedback on a suggestion ("this won't work because X", "this filled instantly"), asks to tune parameters, or wants the strategy revised. Invoke as /tune <feedback> or bare /tune to run a calibration-driven review.
---

# Tune the flip algorithm

You are improving a live trading model. The loop is: operator feedback + graded
history → diagnosis → one targeted change → validation → changelog. This skill
expects an Opus/Sonnet-level (or better) model; if the session is running a
smaller model, spawn a general-purpose agent with `model: "opus"` to do steps
2–5 and relay its result.

## 1. Ingest

- If the user passed feedback text, append a dated entry to `tuning/feedback.md`
  (match the format shown there; name the item and reason). If the feedback
  references a specific suggestion, find it via
  `sqlite3 data/journal.db "SELECT * FROM suggestions ORDER BY run_ts DESC LIMIT 20"`.
- Read the unaddressed entries in `tuning/feedback.md` (ones not yet cited by a
  `tuning/CHANGELOG.md` entry) and the last few changelog entries.

## 2. Gather evidence — never tune on one anecdote alone

- `bin/flip grade` — predicted vs realized touch calibration over all
  journaled suggestions. This is the primary objective signal. Its
  `touch_imputed_profit` is a touch diagnostic (whole quantity at the quoted
  prices), not realized profit; sold profit comes from `flip backtest`.
- `bin/flip explain "<item>" -c config.yaml` for each item named in
  feedback — shows every filter's pass/fail and the fitted levels, so you can
  see *which component* produced the bad suggestion.
- If deeper history is needed: `bin/flip backtest --source db -c config.yaml`
  (offline 5m replay) or `--source api` (2 weeks of 1h data).
- If `flip grade` reports mostly `no_data`, tell the user to run
  `bin/flip collect` regularly (data coverage, not the algorithm, is the
  bottleneck) and stop.

## 3. Diagnose

Map the failure to a component before touching anything (`PLAN.md` documents
the model; `cmd/flip` and `internal/*` implement it — `internal/evaluate`,
`internal/series`, `internal/estimators` in particular):

| Symptom | Likely component |
|---|---|
| Buys never fill / fill instantly | q grid, `rho`, `recency_half_life_hours` (fill model) |
| Round trip fills but price keeps falling | drift guard (`drift_guard_frac`, `drift_window_hours`), OU half-life gate |
| Suggested price obviously off the chart | level estimation (VW quantiles, Hampel cleaning, recency decay) |
| Good items missing from the shortlist | prefilter thresholds, risk filters (use `flip explain` to find the failing check) |
| Right items, wrong sizes | `participation`, allocation |
| Realized ≪ expected despite fills | tax handling, `net_unit` computation |

Decide the smallest effective change class:
1. **Config tune** — edit `config.yaml` (operator's live values, first choice)
   and/or defaults in `internal/config`.
2. **Parameter-shape change** — new config knob wired through the pipeline.
3. **Strategy change** — alter estimators/filters in `internal/evaluate` /
   `internal/series` / `internal/estimators`, or add a new component. Only
   with strong evidence (consistent calibration gap or repeated same-mode
   feedback), and update `PLAN.md` to match.

Check `tuning/CHANGELOG.md` for oscillation: if this change reverses a prior
one, say so to the user and prefer a structural fix over re-flipping the knob.

## 4. Change

One coherent change per invocation (a single knob, or a single mechanism).
Keep the strategy explainable — every suggestion must remain auditable via
`flip explain`. Never weaken a risk filter just to make a rejected item
reappear; the feedback may be telling you the filter is right.

## 5. Validate and record

- `go test ./internal/...` — must pass; add/extend tests for any code change.
  Also run `cd e2e && go test ./...` if CLI output, HTTP response
  shapes, or filter semantics changed.
- Re-run the evidence command from step 2 (backtest and/or grade) and compare
  before/after numbers. If the change doesn't move the metric it targeted,
  revert it and say so rather than keeping a no-op.
- Append a `tuning/CHANGELOG.md` entry: trigger (cite the feedback entry and
  grade numbers), the change, and the validation results.
- Report to the user: what changed, the evidence, the before/after numbers, and
  what to watch in the next few graded cycles.
