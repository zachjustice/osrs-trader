# CLAUDE.md

## What this is

OSRS Grand Exchange flip research CLI (`flip`). It fetches Grand Exchange
price data, scores items on expected fill probability and profit, and prints
a ranked shortlist of flips. `gp/slot-hr` is the ranking metric since GE
slots (not gold) are the bottleneck. It's primary purpose is research and
decision-support: the user places buy/sell offers by hand. `PLAN.md` is the
canonical spec of the model (data source, pipeline stages, tax rules, output
format) — read it before changing scoring/filtering logic.

## Commands

```sh
uv sync                                  # install deps
uv run flip run                          # shortlist with defaults
uv run flip run -c config.yaml           # with operator config
uv run flip explain "Nature rune"        # per-filter audit for one item
uv run flip backtest                     # coarse calibration check (~2wk of 1h data, API)
uv run flip backtest --source db         # fine 5m replay from collected DB (offline)
uv run flip collect                      # snapshot current 5m window into data/market.db
uv run flip collect --status             # coverage summary, no fetching
uv run flip grade                        # replay journaled suggestions vs what happened
uv run flip web                          # trade-log SPA + API on data/journal.db

uv run pytest                            # full test suite
uv run pytest tests/test_evaluate.py     # single file
uv run pytest tests/test_evaluate.py::test_name -q   # single test
```

## Web frontend
`flip web`)
```
cd web
npm install
npm run
```

Note that `web/dist` is gitignored; without it `flip web` still starts but `/` 500s.

## Architecture

### Data flow

This section describes what happens when the user runs `flip run`.

The tool gets price data from the OSRS Wiki API. It gets three things: the
item list, the latest prices, and one hour of price history for each item.

The tool then runs a cheap first check on every item. This check is the
prefilter. The check looks only at one hour of data. The check rejects an
item if the item did not trade enough volume in the last hour. The check
also rejects an item if the price gap between buy and sell is too small. For
example, the check rejects an item if it traded fewer than 5 units in the
last hour. This check keeps the next, more expensive steps fast. Only items
that pass the prefilter move to the next step.

For each item that passes the prefilter, the tool gets full price history.
The tool then cleans the price data. Cleaning removes bad price spikes. A
bad spike is a single trade at a price far from the other trades near it.

The tool then scores each item. This step is the evaluate step. The evaluate
step does two things for each item:

1. It estimates the current buy price and sell price.
2. It estimates the chance that a buy order will fill within the buy
   window, and the chance that a sell order will then fill within the sell
   window.

From these estimates, the tool computes the expected profit and the
expected profit per slot-hour. A GE slot is a trade slot. The user has a
fixed number of slots. The tool ranks items by profit per slot-hour, not by
raw profit, because slots limit how many trades the user can run at once.

After scoring, the tool checks each item against a list of rules. If an
item fails one rule, the tool drops the item from the shortlist. The main
rules are:

- **Minimum profit.** The item must clear `min_profit_per_slot`. This is a
  gold-amount floor.
- **Minimum margin.** The item must clear `min_net_margin`. This is the
  after-tax profit as a fraction of the buy price.
- **Data coverage.** The tool must have enough price history for the item.
  If too many time buckets have no trades, the tool drops the item.
- **Staleness.** The most recent trade must be recent enough. If the last
  trade is too old, the tool drops the item.
- **Volume concentration.** No single time bucket may hold too large a
  share of the item's recent volume. This rule guards against one large
  trade skewing the estimate.
- **Drift guard.** If the price trend is falling too fast, the tool drops
  the item. A falling price can erase the profit before the sell order
  fills.
- **Blacklist.** The user can list item IDs to always exclude, in
  `config.yaml`.
- **Members status.** If the user's config excludes members-only items, the
  tool drops those items.

The tool sorts the items that pass every rule by profit per slot-hour. It
takes the top items, up to `shortlist_size`, and prints them as a table. The
tool also checks any items the user already holds and advises whether to
sell them now.

Last, the tool writes a record of this run to `data/journal.db`: the config
used, the git commit, and the printed shortlist. `flip grade` reads this
record later to check whether the predictions came true.

### Config surface (`config.py`)

`Config`/`load_config` expose a **fixed, slim operator surface**
(`OPERATOR_KEYS`) — the only keys a YAML file may set (gold, slots,
horizons, profit/margin floors, blacklist, holdings, paths). Every strategy
value that used to be a tunable knob (Hampel window/k, participation, Wilson
z, q-grid, thresholds, tax constants, ...) is now a **named code constant in
its owning module** (`series.py`, `estimators.py`, `evaluate.py`, `tax.py`).
`REMOVED_KEYS` makes a stale config carrying an old knob (e.g. `rho:`,
`recency_half_life_hours:`) fail loudly with a pointer to where the value
went, instead of silently no-op'ing. When tuning the strategy, change the
code constant in its owning module (or the operator key in `config.yaml`),
never add a new knob to `Config` without strong justification.

### Storage: two SQLite DBs with different durability guarantees

- **`data/market.db`** (`store.py`) — re-derivable market cache. Owns exactly
  one table, `five_minute`. Coverage/missing-window detection is derived by
  querying it directly (no separate bookkeeping table). Safe to delete and
  rebuild via `flip collect --backfill-hours`.
- **`data/journal.db`** (`journal.py`) — the **irreplaceable operator
  record**. `runs` (one row per `flip run`, keyed by unix-ts `run_id`,
  carrying git sha + a `semantics` version + the resolved config as JSON) and
  `suggestions` (that run's shortlist, FK'd to `run_id`). Also owns
  `ge_offers`/`flip_overrides` (imported from the RuneLite Flipping Utilities
  plugin) — everything under `flip/tradelog/` reads/writes `journal_path`,
  never `db_path`, so a market-cache rebuild can never lose operator data.
  `runs` rows insert `ON CONFLICT(run_id) DO NOTHING`; no secondary indexes
  (row counts are in the dozens — don't add any). Calibration queries
  (`grade.py`) slice by `runs.semantics`, never by comparing timestamps to
  git history, so suggestion rows whose column *meaning* changed across a
  rewrite are never blended with newer ones.

### Web UI (`flip web`, `flip/tradelog/`)

FastAPI + a React SPA (`web/`) served over `journal.db`. On startup it
imports the RuneLite Flipping Utilities plugin JSON
(`~/.runelite/flipping/manysmolbear.json` + `.backup.json`) into `ge_offers`
and derives the FIFO flip log at read time; the Refresh button re-imports.

## Improvement loop

`flip run` journals its shortlist; once a suggestion's
`horizon + sell_window` has elapsed and `flip collect` has 5m coverage over
it, `flip grade` scores it against what actually happened. Use the `/tune`
skill (`.claude/skills/tune/`) to close the loop: it ingests operator
feedback (`tuning/feedback.md`), gathers evidence (`flip grade`, `flip
explain`, backtests), makes one targeted change (an operator key or a named
strategy constant), validates with tests + a backtest, and records the
result in `tuning/CHANGELOG.md`. Prefer this workflow over ad hoc parameter
edits so changes stay evidenced and reversible.

## Conventions

- Module docstrings in this codebase carry real design rationale (which
  divergences from a prior implementation are intentional, which invariants
  a table/module must uphold) — read them before editing a file, they are
  not boilerplate.
- Every strategy/fill computation must stay auditable through `flip explain`
  — don't add scoring logic that bypasses the `evaluate()` check table.
