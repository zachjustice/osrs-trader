# Refactor plan — address code-review findings 1–9

Target: `main` @ `c48f50b` (post-rewrite flip engine). Source: the four-reviewer
design review (data structures, interfaces, database, architecture). All nine
findings are forward-looking maintainability / misuse-resistance items. **None is
a correctness bug** — the engine is parity-gated and its DB integrity is verified.

## Status — EXECUTED (branch `refactor-review-findings`)

All nine findings landed as 14 tiny, individually-green commits (safest-first):
`#9` (dde4e9d) → `#2` (f297e68) → `#6a` (08f21d4) → `#6b` (37252f4) → `#8`
(5147f2d) → `#3a` (9e81e89) → `#3b` (edfd4b2) → `#4` (6608332) → `#5` (5f59e4c)
→ `#1a` (a3577b3) → `#1b` (88987f1) → `#1c` (d8e1e19) → `#7` (3ad927f) → `#6c`
(d9d3194).

Verification (per the plan's oracle): `uv run pytest` green throughout
(325 → 332; new tests for #2, #4, #7, #8, and the allocate-pair / config-tax
contracts). The deterministic behaviour baseline — `backtest --source db
--end-ts 1786238400` and `grade --csv` against the frozen snapshot — stayed
**byte-identical** across every commit; the only grade diff was appended rows as
the 40h grading gate advanced with wall-clock time (expected, not a defect).
Decisions applied: #9 documented (no behaviour change), #4 a real `Side` enum.
Nothing in the "Out of Scope" list was touched.

Two operator decisions are fixed for this plan:
- **#9 (float→int truncation): document as intentional.** Keep `int()` flooring;
  add comments. Zero behaviour change.
- **#4 (stringly-typed `Side`): introduce a `Side` enum.**

---

## Problem Statement

The rewrite delivered a coherent engine, but four independent reviewers converged
on a small set of design rough edges that will make the *next* change harder or
more error-prone:

- The tax module is documented as the single source of truth, but every call site
  still threads `cfg.tax_*` into `ge_tax()`, and the four tax keys exist both as
  live `Config` fields *and* in `REMOVED_KEYS` — a self-contradiction that also
  journals "removed" knobs into `runs.config_json`.
- `MarketSeries` is `frozen=True` but wraps mutable numpy arrays and hands out
  array views from `slice()`, so the "raw data is never mutated" contract that the
  whole cleaned-vs-raw design depends on is unenforced.
- The canonical `simulate_flip` / `round_trip` functions take adjacent, same-typed
  positional args (two prices, two windows) that can be transposed silently.
- `Side` is a string with a silent `else`-fallthrough, and two vocabularies
  (`bid`/`ask` vs `buy`/`sell`) coexist untyped.
- `allocate()` returns bare `Quote`s, forcing the CLI to reverse-map each back to
  its `Evaluation` by object identity then by value — a fragile hack.
- A few pieces of logic are duplicated and can drift (two 1h-VWAP rollups that
  *already* differ on zero-volume buckets; `_decay` ×3; `MAD_SCALE` ×2).
- `flip run`'s run-row and suggestions insert are two separate commits, so a crash
  between them can leave an orphan `runs` row.
- The `Latest` "no snapshot" (`None`) vs "absent from snapshot"
  (`Latest(None,None,None,None)`) states are one accidental construction apart.
- Prices are floored (not rounded) float→int in a couple of undocumented spots.

## Solution

Address all nine as a sequence of tiny, individually-green commits, ordered
safest-first. Seven are strictly behaviour-preserving (the 325-test suite plus a
captured behaviour baseline are the safety net). Two touch behaviour-adjacent code
(the VWAP unify and, by decision, none — #9 is documentation-only), and get an
explicit golden/baseline re-check. Each finding maps to one to three commits;
each commit leaves the suite green and the behaviour baseline byte-identical.

## Commits

Execution order is safest / most-isolated first, riskiest last. "Green" below
means `uv run pytest` passes and the behaviour baseline (see Testing Decisions) is
unchanged.

**Commit 0 — capture the behaviour baseline (no code change).**
Before any edit, capture current `main`'s outputs against the frozen snapshot via
`tests/fixtures/config_snapshot.yaml`: `flip backtest --source db --end-ts
1786238400 --trace`, `flip grade --csv`, `flip collect --status`, and `flip
explain` for the three fixture items (554, 9731, 1221), into a scratch directory.
This is the regression oracle for every behaviour-preserving commit. (It is NOT
`tests/golden/`, which is the pre-rewrite reference the engine intentionally
diverges from.)

**Commit 1 — [#9] Document the truncation.**
Add comments at the two `int(buy_f)` / `int(sell_f)` conversions in `evaluate`
and at the fill-accumulator `int(...)` in `estimators`, stating the flooring is
deliberate, parity-gated behaviour, and that switching to `round()` is a modelling
change requiring golden regeneration and a calibration re-gate. No behaviour
change.

**Commit 2 — [#2] Make `MarketSeries` arrays read-only.**
Add `__post_init__` to `MarketSeries` that sets `.flags.writeable = False` on the
four arrays (this is legal on a frozen dataclass — it mutates the array object,
not the field binding). Run the full suite: any post-construction in-place write
surfaces here (none expected — the constructors, `clean`, and `to_1h` all build
fresh arrays before constructing). Add a `test_series` case asserting a
constructed series' arrays and a `slice()` view are non-writeable.

**Commit 3 — [#6a] De-duplicate `MAD_SCALE`.**
Keep the single definition in `series` (a leaf); import it into `estimators`
(which already imports `series`); delete the `estimators` copy and the stale
"cannot import estimators" comment. Identical constant → green.

**Commit 4 — [#6b] De-duplicate `_decay`.**
Keep the single definition in `estimators`; import it into `evaluate` (which
already imports `estimators`); delete `evaluate`'s copy. Identical function →
green. (No new module is needed — the existing import edges already point the
right way.)

**Commit 5 — [#8] Add `Latest.missing()`.**
Add a classmethod that returns the all-`None` "absent from snapshot" sentinel with
a name, and route the two CLI construction sites through it; expand the
class docstring. Add a `test_evaluate` case: `Latest.missing()` fails the
staleness check, `latest=None` skips it. (Classmethod chosen over a new `present`
bool field to avoid reshaping the dataclass and every construction site; the bool
is noted as a heavier future alternative.)

**Commit 6 — [#3a] Keyword-only windows on `simulate_flip`.**
Insert `*` so `buy_window_h`, `sell_window_h`, `qty`, `participation` are
keyword-only; update the two call sites (grade, backtest) to pass them by keyword.
Green.

**Commit 7 — [#3b] Keyword-only windows on `round_trip`.**
Same for `round_trip`; update the three `evaluate` call sites. Green.

**Commit 8 — [#4] Introduce a `Side` enum.**
Replace the `Side` string-literal alias in `series` with an `enum.Enum`
(`BID`/`ASK`). Convert `touch_within` and `MarketSeries.coverage` to explicit
`is Side.BID` / `is Side.ASK` branches ending in a `raise` on anything else
(killing the silent fallthrough). Convert `capturable_volume` to take `Side`,
mapping its former `"buy"`→`BID` / `"sell"`→`ASK`. Update all call sites in
`evaluate` and every test that passes a string side (`test_estimators`,
`test_series`, `test_parity`, `test_evaluate`). Add a test that an unrecognised
side raises. Because an enum cannot compare equal to the old strings, this is one
atomic commit across ~5 files; branch logic is unchanged so behaviour is
identical.

**Commit 9 — [#5] `allocate` returns `(Evaluation, Quote)` pairs.**
Change `allocate` to return `list[tuple[Evaluation, Quote]]`, carrying each picked
item's source `Evaluation` alongside its (possibly scaled) `Quote` — the function
already iterates the `Evaluation`s, so the linkage is free. Delete the CLI's
identity-then-value re-pairing block and consume the pairs directly. Update the
`allocate` tests. Verify the `run`/`explain` baseline is byte-identical (the old
re-pairing paired correctly for these items; the new path is correct by
construction). Backtest is unaffected (it uses its own budget loop, not
`allocate`).

**Commit 10 — [#1a] Drop `cfg` tax args at the engine call sites.**
Change the five `ge_tax(sell, item_id, cfg.tax_rate, …)` calls in `evaluate`,
`grade`, and `backtest` to `ge_tax(sell, item_id)` — the function defaults already
are the `flip.tax` constants, so values are identical. Verify baseline unchanged.

**Commit 11 — [#1b] Source `matching`'s tax from `flip.tax`.**
Update the tradelog `TaxRules` / `from_config` so it draws the rate/cap/min/exempt
set from `flip.tax` constants instead of `cfg.tax_*`. The matching and web tests
stay green (same values).

**Commit 12 — [#1c] Delete the four tax fields from `Config`.**
Remove `tax_rate` / `tax_cap_per_item` / `tax_min_price` / `tax_exempt_item_ids`
from `Config`. `_config_as_dict` (via `asdict`) then stops journaling them into
future `runs.config_json`. Keep their four `REMOVED_KEYS` entries so a stale YAML
that still lists them fails loudly — now consistent, since they are no longer
Config fields. Update `test_config` / `test_tax`. Green. (Existing journal rows
are historical and untouched.)

**Commit 13 — [#7] Atomic run journaling.**
Remove the internal `commit()` from `insert_run` and `insert_suggestions`; add a
single combined path (recommended: a `Journal.record_run(run_id, sha, sem, cfg,
rows)` that inserts the run then the suggestions inside one transaction and commits
once), and call it from `flip run`. Confirm `migrate_journal` still commits once at
the end of its loop (it does). Update `test_journal` sites that relied on
auto-commit. Add a test: if the suggestions insert raises mid-run, the `runs` row
is rolled back (no orphan). Green.

**Commit 14 — [#6c] Unify the 1h VWAP rollup.**
Extract the per-hour VWAP kernel shared by `MarketSeries.to_1h` and
`backtest._aggregate_1h`, with the zero-volume-bucket policy as a parameter so each
caller keeps its *current* behaviour (`to_1h`: mean fallback; `_aggregate_1h`:
drop the bucket). Regenerate the backtest (`--trace`), grade, and explain outputs
against the snapshot and diff vs the Commit-0 baseline — must be byte-identical.
This is the one behaviour-adjacent sub-item; the parameterised policy keeps it
behaviour-preserving, and the re-check proves it.

**Commit 15 — Final re-gate (no code change, or a doc note).**
`uv run pytest` (≥325), regenerate all outputs against the snapshot, diff vs the
Commit-0 baseline (byte-identical). Optionally append a short note to
`plans/done/2026_08_08-rewrite-log.md` recording that the review findings were addressed.

## Decision Document

- **Tax ownership (finding #1):** `flip.tax` becomes the sole runtime source of
  tax data. Callers invoke `ge_tax(sell_price, item_id)` and rely on its module-
  constant defaults; the `Config` no longer carries tax fields. The
  operator-facing contract is unchanged (tax was already declared "not a knob");
  the `REMOVED_KEYS` guard still rejects any tax key that appears in a YAML file.
  The tradelog FIFO matcher also sources its tax parameters from `flip.tax`.
- **`Side` type (finding #4):** a single `Side` enum with `BID`/`ASK` members
  replaces both the `bid`/`ask` string literal and the separate `buy`/`sell`
  string vocabulary. `buy` maps to `BID` (the low side you buy into), `sell` to
  `ASK`. All side-taking functions branch explicitly and reject unknown values.
- **`allocate` contract (finding #5):** `allocate` returns pairs of
  `(Evaluation, chosen Quote)`; the item→quote linkage is part of the return type,
  not reconstructed by the caller.
- **`MarketSeries` immutability (finding #2):** the four backing arrays are marked
  non-writeable at construction, making `frozen=True` an honest, enforced
  guarantee and hardening the raw-vs-cleaned invariant.
- **Keyword-only windows (finding #3):** the window (and `qty`/`participation`)
  parameters of `simulate_flip`/`round_trip` are keyword-only; the two prices and
  `t0` stay positional (changing those is larger churn for less benefit).
- **`Latest.missing()` (finding #8):** the "absent from snapshot" state gets a
  named constructor rather than a new dataclass field; the `None` vs missing
  distinction is preserved.
- **Run atomicity (finding #7):** run-row and suggestions are written in one
  transaction; per-method auto-commit is removed in favour of a single commit per
  logical write. No schema change.
- **Truncation (finding #9):** flooring is kept and documented as intentional,
  parity-gated behaviour; `round()` is explicitly deferred (out of scope).
- **De-duplication (finding #6):** `MAD_SCALE` and `_decay` are single-sourced via
  existing import edges (no new module). The two 1h-VWAP rollups share one kernel
  parameterised by zero-volume policy, preserving each caller's behaviour.

## Testing Decisions

- **What a good test checks here:** external behaviour, not internals. The primary
  safety nets are (a) the existing unit suite (`test_config` 37, `test_estimators`
  29, `test_evaluate` 21, `test_series` 19, `test_journal` 16, `test_grade` 16,
  `test_backtest` 13, `test_cli_collect` 11, `test_parity` 8, `test_tax` 7), and
  (b) the **Commit-0 behaviour baseline** — the current engine's own
  backtest/grade/explain/coverage output against the frozen snapshot. Every
  behaviour-preserving commit must keep both green and byte-identical.
- **Baseline oracle, not `tests/golden/`:** `tests/golden/` is the *pre-rewrite*
  reference the engine deliberately diverges from (the eight numbered divergences).
  Regressions in these refactors are caught against the fresh Commit-0 capture of
  current `main`, which the code must reproduce exactly.
- **New tests to add, with prior art:**
  - #2: arrays / slice views are non-writeable — extend `test_series`.
  - #4: enum sides work; an unknown side raises — extend `test_estimators`
    (touch/capturable) and lean on `test_parity`, which already exercises both
    estimators on real fixtures.
  - #8: `Latest.missing()` fails staleness, `None` skips — extend `test_evaluate`.
  - #5: `allocate` returns `(Evaluation, Quote)` pairs; shortlist rendering
    unchanged — extend `test_evaluate` (+ the run/explain baseline).
  - #7: a mid-run suggestions failure rolls back the run (fault-injection via
    monkeypatch) — extend `test_journal`.
  - #1: `Config` exposes no `tax_*` attributes; a `tax_rate:` YAML still fails —
    extend `test_config`; tax equivalence stays covered by `test_tax` + parity.
  - #6c: the shared VWAP kernel preserves each caller's zero-volume policy — extend
    `test_series` (to_1h) and `test_backtest` (aggregate_1h), plus the baseline
    diff.
- Findings #3, #9, #6a, #6b need no new behavioural tests (mechanical / documentation);
  the existing suite covers them.

## Out of Scope

- Everything in the review's Tier-3 list that is **not** findings 1–9: splitting
  `evaluate.py` into scoring/sizing/allocation, decoupling `backtest` from the
  `rich` console (returning a results dataclass), the `load_item_series` full-scan
  comment/index, making `size_qty`'s `limit` keyword-only, typing
  `advise_holding`'s `holding`, the `slice` docstring/asymmetry, documenting the
  `index_of` clamp, caching the Wilson LCB, factoring `from_api`/`from_db`, the
  `Outcome` field-validity note, and deleting the unused `recency_weights`.
- Finding #9's `round()` alternative (decided: document-only).
- Any change to the golden masters, the DB schemas, the operator config *values*,
  or the calibration behaviour. These are pure refactors — outputs must not move.
- New features, new data sources, a second exchange.

## Further Notes

- No git remote exists on this repo, so this plan lives as a Markdown file rather
  than a GitHub issue.
- Line numbers are intentionally omitted from the commit descriptions (they drift);
  the module and function names are the stable anchors. The exact current sites
  were verified while writing this plan: five engine `ge_tax` call sites plus the
  tradelog matcher; `simulate_flip`/`round_trip`/`touch_within`/`capturable_volume`
  in `estimators`; `Side` and the VWAP/`MAD_SCALE` code in `series`; the two
  `Latest(None,None,None,None)` sites and the `allocate` re-pairing block in `cli`;
  `_decay` copies in `estimators` and `evaluate`.
- Suggested execution grouping if done over several sittings: Commits 1–5 (trivial
  hardening/dedup) → 6–8 (interface tightening) → 9 (allocate) → 10–12 (tax) → 13
  (atomicity) → 14–15 (VWAP + re-gate). Each commit is independently revertible.
