---
name: profile
description: Print a research card for one Grand Exchange item — robust margin, volume, consistency, buy-limit-aware gp/hr per slot, and prefilter pass-rate over a recent window. Use to decide whether an item is a good flip, to investigate one item, or to sanity-check an item before or after a strategy change.
---

# profile — single-item research card

One command turns a recent window of collected data into a decision card for one
item. Read-only.

## Quick start

```sh
uv run python .claude/skills/profile/scripts/profile.py "Snakeskin bandana" --days 7
```

Accepts an item name or id. Needs `data/market.db` and the cached mapping (run
`uv run flip run` once if `.cache` is empty).

## What it reports

- Buy limit, median buy price, net/unit after tax, margin %, volume/hr.
- Consistency: fraction of windows with a positive spread, and days positive.
- Prefilter pass-rate over rolling 1-hour windows.
- Buy-limit-aware sizing: units per 4-hour cycle, which constraint binds (buy limit
  vs volume), and sustainable `gp/hr` per slot.
- Whether the item was ever recommended.

## Method

- **Median** stats over the window (spike-resistant). `gp/hr` uses
  `min(buy_limit, 10% of volume x 4h) x net_unit / 4h` — the sustainable ceiling
  under the 4-hour buy limit, not a recycling illusion.
- Thresholds and tax mirror `flip/evaluate.py` and `flip/tax.py`.

## Workflow

1. Run the script to get the card.
2. Run `uv run flip explain "<item>" -c config.yaml` (the script prints this line)
   for the per-check audit and the chosen price and quantity.
3. Use the `misses` skill for the market-wide view.

## Options

`--days` (default 7) · `--db` · `--journal` · `--mapping` · `--cache-dir`.
