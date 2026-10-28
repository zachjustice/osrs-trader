---
name: misses
description: Find consistent, liquid, profitable Grand Exchange items the flip algorithm never recommended, and attribute each to the prefilter gate that drops it. Use for retrospective "strategic misses" analysis, when asked why good items are missing from the shortlist, or to audit the recommender against collected market data.
disable-model-invocation: true
---

# misses — retrospective strategic-miss finder

Finds items that flip consistently over a recent window but were never in the
journaled shortlist, and says which gate dropped each one. Read-only.

## Quick start

```sh
go run ./cmd/misses --user "$USER_ID" --days 7 --top 30
```

Needs `data/market.db` (collected 5m data), `data/journal.db` (recommendations),
and the cached item mapping. Warm the mapping with
`bin/flip explain "Nature rune" --user "$USER_ID" --gold 10000000 --slots 8 --members --f2p-world=false`
or pass `--mapping PATH`. Adjust values to the current Character and world;
use exactly one of `--members` or `--no-members`.
Add `--character "$CHARACTER_ID"` when the Account has several Characters.

## What it reports

- A ranked table of consistent misses by buy-limit-aware `gp/hr` per slot, with
  net/unit, margin %, volume/hr, and prefilter pass-rate.
- An attribution summary: how many misses each gate drops — vol < 5/hr,
  edge-flow < 25k, margin < 1%, or "passes prefilter" (lost later to
  min_profit, the 200-item cap, or one-hour noise). A missing buy limit no
  longer hard-drops an item (Change 4, 2026-08-15): it gets a safe
  `DEFAULT_BUY_LIMIT`, so it falls through to the gates above instead.

## Method (why the numbers are trustworthy)

- Uses **median** margins and volumes over the window, so one price spike cannot
  manufacture a miss. Requires a positive spread on every covered day.
- "Consistent" = positive spread in >=80% of windows, >=8 units/hr, positive every
  day, and clears the prefilter in >=50% of rolling 1-hour windows.
- Tax and gate thresholds are imported directly from `internal/evaluate`
  (`MinHourlyVolume`, `MinHourlyEdgeGP`), `internal/estimators`
  (`QueueShare`), `internal/config` (`MinNetMargin` default), and
  `internal/taxes` — the same code the live `flip` binary runs, so this tool
  can never drift out of sync with the strategy.

## Workflow

1. Run the tool for the window you care about (`--days`).
2. For each interesting miss, confirm the gate with the `profile` skill and
   `bin/flip explain "<item>" --user "$USER_ID" -c config.yaml`.
3. If one gate dominates the attribution, that gate is the tuning target — take it
   to `/tune`.

## Options

`--days` window (default 7) · `--top` rows (default 30) · `--db` · `--journal` ·
`--mapping` (path to a mapping JSON if not cached) · `--cache-dir`.
