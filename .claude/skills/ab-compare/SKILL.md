---
name: ab-compare
description: Measure the before/after effect of a flip strategy change — diff the shortlist, the prefilter admit-set, and backtest fill-rate. Use when validating a /tune change or a change from an issue, before writing a CHANGELOG entry, or when asked whether a change actually moved the numbers.
disable-model-invocation: true
---

# ab-compare — before/after change validator

Runs the same measurements before and after a strategy change and diffs them, so a
change is never recorded without evidence. Follows the plan's "validate with the
right tool" rule.

## Pick the right instrument

- **Prefilter / admission changes** (multi-hour prefilter, default buy limit,
  margin gate): the `--source db` backtest **cannot see them** — it bypasses the
  prefilter and drops limit-less items. Use `flip backtest --source api` **and** a
  prefilter admit-set diff.
- **Sizing / scoring changes** (quantity, floors, ranking; not fill/capture models):
  `flip backtest --source db` before/after is valid; compare fill-rate and expected/realized.
- **Fill / capture model changes** (`QueueShare`, `BuyQueueShare`/`SellQueueShare`,
  `FillCurve`/`SellFillCurve`): `flip backtest --source db` is **not valid** — replay
  uses flat `estimators.ReplayFillRate` (0.10) unchanged by capture, so raising capture
  increases size while fills stay at 10%, causing grades to fall. Use `flip calibrate-fill`
  to score predicted vs realized fill against operator `ge_offers` history. **Never couple
  `ReplayFillRate` to model capture**; `internal/estimators` split them deliberately to
  prevent sizing changes from silently altering backtest results.

## Workflow

1. **Baseline (current code).** Save to a scratch dir:
   - Capture Recommendations through an authenticated Web App or Plugin for
     shortlist item ids + gp/slot-hr. Hold market inputs, Character context and
     preferences fixed across captures. If comparable captures are unavailable,
     use relevant package tests and report the shortlist comparison as unmeasured;
     `explain` audits one item and cannot measure shortlist ranking.
   - `bin/flip backtest --source db -c config.yaml` (add `--source api` for a
     prefilter change) -> fill-rate, expected/realized.
   - `bin/flip explain "<item>" --user "$USER_ID" -c config.yaml` for each named
     earner and junk; add `--character` when the Account has several Characters.
2. **Apply the change.** Prefer a git worktree so baseline artifacts survive:
   isolate the edit; keep `data/` shared and read-only. Rebuild with
   `go build -o bin/flip ./cmd/flip` before re-capturing.
3. **Re-capture** the same measurements on the changed code.
4. **Diff and report:**
   - Shortlist: items added / dropped / re-ranked.
   - Prefilter admit-set: count and membership change for the named items.
   - Backtest: fill-rate and expected/realized, before -> after.
   - `flip explain`: which check flipped for each named item.
5. **Guardrails.** Confirm no thin junk (e.g. Topaz ring) rises and no valued thin
   gear (Wizard boots, Verac's) drops. If the change does not move its target
   metric, say so — do not record a no-op.

## Named items to always check

Earners to keep: the items from the current `misses` run and any the operator
values (Wizard boots, Verac's). Junk to keep out: Topaz ring (17% ask coverage,
wide noisy spread — the reference false positive).

## Output

A short before/after table per instrument, plus a one-line verdict: did the change
move its target metric, and did any guardrail trip. Paste the verdict into the
`tuning/CHANGELOG.md` validation line.
