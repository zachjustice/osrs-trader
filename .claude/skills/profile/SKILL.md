---
name: profile
description: Print a research card for one Grand Exchange item — robust margin, volume, consistency, buy-limit-aware gp/hr per slot, and prefilter pass-rate over a recent window. Use to decide whether an item is a good flip, to investigate one item, or to sanity-check an item before or after a strategy change.
disable-model-invocation: true
---

# profile — single-item research card

One command turns a recent window of collected data into a decision card for one
item. Read-only.

## Quick start

```sh
go run ./cmd/profile --user "$USER_ID" --days 7 "Snakeskin bandana"
```

Accepts an item name or id. Needs `data/market.db` from `bin/flip collect` and
the cached mapping. Warm the mapping with
`bin/flip explain "Snakeskin bandana" --user "$USER_ID" --gold 10000000 --slots 8 --members --f2p-world=false`
or pass `--mapping PATH`. Adjust values to the current Character and world;
use exactly one of `--members` or `--no-members`.
Add `--character "$CHARACTER_ID"` when the Account has several Characters.
Put tool flags before the item name.

## What it reports

- Buy limit, median buy price, net/unit after tax, margin %, volume/hr.
- Consistency: fraction of windows with a positive spread, and days positive.
- Prefilter pass-rate over rolling 1-hour windows.
- Buy-limit-aware sizing: units per 4-hour cycle, which constraint binds (buy limit
  vs volume), and sustainable `gp/hr` per slot.
- Whether the item was ever recommended.

## Method

- **Median** stats over the window (spike-resistant). `gp/hr` uses
  `min(buy_limit, QueueShare of volume x 4h) x net_unit / 4h` — the
  sustainable ceiling under the 4-hour buy limit, not a recycling illusion.
- Thresholds and tax are imported directly from `internal/evaluate`,
  `internal/estimators`, `internal/config`, and `internal/taxes` — the same
  code the live `flip` binary runs.

## Workflow

1. Run the tool to get the card.
2. Run `bin/flip explain "<item>" --user "$USER_ID" -c config.yaml`
   for the per-check audit and the chosen price and quantity.
3. Use the `misses` skill for the market-wide view.

## Options

`--days` (default 7) · `--db` · `--journal` · `--mapping` · `--cache-dir`.
