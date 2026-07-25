# flip-research

OSRS Grand Exchange flip research CLI. Outputs a short, ranked shortlist of
items to flip this cycle with concrete buy/sell prices and quantities.
Research only — you place every offer by hand. See `PLAN.md` for the model.

## Setup

```sh
uv sync
```

## Usage

```sh
uv run flip run                          # shortlist with defaults
uv run flip run -c config.yaml           # with your config
uv run flip run --gold 120000000 --csv out.csv
uv run flip explain "Nature rune"        # per-filter pass/fail audit for one item
uv run flip explain 561 -c config.yaml
uv run flip backtest                     # coarse calibration check (~2 weeks of 1h data)
uv run flip backtest --source db         # fine 5m replay from your collected DB (offline)
```

First run fetches ~150–200 timeseries (a minute or so); responses are cached
under `.cache/` so re-runs are fast. Set your own contact in `user_agent` if
you fork this.

## Collecting 5m data

The API only retains ~30h of 5-minute data, so finer-grain backtesting needs
you to snapshot and persist it yourself. `flip collect` grabs the full-market
`/5m` window into a SQLite DB at `data/market.db` (gitignored).

```sh
uv run flip collect                      # one-shot: current window + self-heal gaps
uv run flip collect --status             # coverage summary, no fetching
uv run flip collect --backfill-hours 720 # seed 30 days of history (~8.6k windows)
```

`collect` is idempotent (`INSERT OR REPLACE`) and gap-self-healing: each run
fetches the latest fully-closed window (requested by explicit timestamp, so a
still-open bucket is never captured) plus any windows missing from the backfill
horizon
(`backfill_hours`, default 24). The `/5m?timestamp=` endpoint has deep
retention (5+ years), so `--backfill-hours 720` seeds ~30 days in one pass at
≤5 concurrent requests.

A window that comes back empty or degraded (a transient 200-with-no-data
hiccup) is *not* marked collected, so it keeps being re-offered for backfill
instead of masking a permanent hole that `--status` would report as covered.
The threshold is `min_window_rows` (default 1, i.e. only fully empty windows);
raise it to also re-collect partially degraded windows — a healthy full-market
window has thousands of rows.

Schedule it yourself, e.g. every 5 minutes via cron:

```cron
*/5 * * * * cd ~/Code/osrs-trader && uv run flip collect
```

Once the DB spans at least `lookback_hours + 2×horizon_hours`, run
`flip backtest --source db` for a 5m-granularity replay — fully offline except
the cached `/mapping` call.

## Tests

```sh
uv run pytest
```
