# flip-research

OSRS Grand Exchange flip research CLI. Outputs a short, ranked shortlist of
items to flip this cycle with concrete buy/sell prices and quantities.
Research only — you place every offer by hand. See `PLAN.md` for the model.

The model splits the trade into two windows: a **buy window** (`horizon_hours`,
default 4 — how long a buy offer sits before you revisit) and a longer **sell
window** (`sell_window_hours`, default 36 — how long the sell may take after the
buy fills). It measures the sequential round-trip fill directly (P(buy), then
P(sell|buy) within the sell window), haircuts both to a lower confidence bound,
and ranks by expected **gp per slot-hour** — GE slots are the binding
constraint, so a fast modest flip can beat a slow fat one. The shortlist shows
`gp/slot-hr` and the expected `Hold` (buy→sell) alongside E[profit].

## Setup

```sh
uv sync
```

## Usage

```sh
uv run flip run                          # uses config.yaml automatically if present
uv run flip run -c other.yaml            # or point at a different config
uv run flip run --gold 120000000 --csv out.csv
uv run flip explain "Nature rune"        # per-filter pass/fail audit for one item
uv run flip explain 561
uv run flip backtest                     # coarse calibration check (~2 weeks of 1h data)
uv run flip backtest --source db         # fine 5m replay from your collected DB (offline)
```

Every command that takes `-c/--config` loads `config.yaml` from the current
directory by default when it exists; pass `-c` to use a different file (e.g.
`config-slow.yaml`) or run without one to fall back to code defaults.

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
The threshold is the `MIN_WINDOW_ROWS` code constant in `flip/store.py` (1,
i.e. only fully empty windows); raise it there to also re-collect partially
degraded windows — a healthy full-market window has thousands of rows.

Schedule it yourself. On macOS, a launchd user agent is preferred because it
fires missed runs on wake (cron does not); create `~/Library/LaunchAgents/dev.zachjustice.flip-collect.plist`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>dev.zachjustice.flip-collect</string>
    <key>ProgramArguments</key>
    <array>
        <string>/opt/homebrew/bin/uv</string>
        <string>run</string>
        <string>flip</string>
        <string>collect</string>
    </array>
    <key>WorkingDirectory</key>
    <string>/Users/zach/Code/osrs-trader</string>
    <key>StartInterval</key>
    <integer>300</integer>
    <key>StandardOutPath</key>
    <string>/Users/zach/Code/osrs-trader/data/collect.log</string>
    <key>StandardErrorPath</key>
    <string>/Users/zach/Code/osrs-trader/data/collect.log</string>
</dict>
</plist>
```

Then load it:

```sh
launchctl load ~/Library/LaunchAgents/dev.zachjustice.flip-collect.plist
```

On Linux, use cron (every 5 minutes):

```cron
*/5 * * * * cd ~/Code/osrs-trader && uv run flip collect
```

Once the DB spans at least `lookback_hours + 2×horizon_hours`, run
`flip backtest --source db` for a 5m-granularity replay — fully offline except
the cached `/mapping` call.

## Improvement loop

Every `flip run` records a `runs` row (git sha, semantics version, resolved
config snapshot) plus its shortlist into the operator journal
`data/journal.db` — kept separate from the re-derivable market cache
`data/market.db` so it survives a cache rebuild. (Upgrading from the old
single-file layout? Run `flip migrate-journal` once — it copies the historical
suggestions and ledgers into `journal.db`, idempotently.) Once a suggestion's
`horizon + sell_window` has elapsed — and `flip collect` has 5m coverage over
it — grade it against what the market actually did:

```sh
uv run flip grade                        # per-suggestion outcomes + calibration
uv run flip grade --since-hours 168      # last week only
```

`grade` replays each suggestion: did the bid side touch the suggested buy within
the buy window, and did the ask side then touch the suggested sell within the
sell window after that? Calibration is reported grouped by the journal's
`semantics` version, so pre-rewrite rows (which stored no sell window) are
compared only against like rows, never blended with newer ones. The summary
compares predicted vs realized fill rates, expected vs realized profit, and
predicted vs realized hold — the objective signal for tuning.

To close the loop, use the `/tune` skill in Claude Code:

```
/tune the Nature rune suggestion won't work — the buy is above anything it traded at today
/tune                                    # no feedback: calibration-driven review
```

`/tune` logs your feedback in `tuning/feedback.md`, gathers evidence
(`flip grade`, `flip explain`, backtests), makes one targeted change — either
an operator key in the 12-key `config.yaml`, or one of the named strategy
constants that now live in `flip/` (participation, Hampel window, thresholds,
tax rules, …) — validates it with tests and a backtest, and records it in
`tuning/CHANGELOG.md`.

## Web UI

`flip web` serves a small React trade-log SPA (built into `web/dist`, which is
gitignored) alongside its API. Build the frontend once, then start the server:

```sh
cd web && npm install && npm run build && cd ..
uv run flip web                              # http://127.0.0.1:8000, config.yaml applied if present
uv run flip web --journal-path data/other.db # explicit journal DB overrides config
```

On startup it imports the Flip Copilot RuneLite plugin's own offer-history
JSON (`~/.runelite/flipcopilot/trades.json` plus its `.backup.json`, the
latter kept for shape-parity only — nothing writes it yet) into `ge_offers`
and derives the FIFO flip log at read time. The Refresh button re-imports
and re-fetches. If `web/dist` is missing, `flip web` still starts but
serving `/` returns a 500 telling you to run `npm run build`.

## Tests

```sh
uv run pytest
```
