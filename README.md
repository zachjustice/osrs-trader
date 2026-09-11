# flip-research

OSRS Grand Exchange flip research CLI. Outputs a short, ranked shortlist of
items to flip this cycle with concrete buy/sell prices and quantities.
Research only — you place every offer by hand. See [`docs/model.md`](docs/model.md)
for the current model and [`docs/adr/`](docs/adr/) for its durable decisions.

The model splits the trade into two windows: a **buy window** (how long a buy
offer sits before you revisit) and a **sell window** (how long the sell may
take after the buy fills). Both are derived from a **trade-horizon tier** —
`trade_horizon_minutes` lists round-trip deadlines in minutes, each covering
BOTH legs and split 50/50, so the 240 tier is a 2h buy window and a 2h sell
window. Pick one per request with `--horizon` on the CLI or `?horizon=` on the
API; the shipped list is `[30, 60, 240, 480]` defaulting to 30. It measures the sequential round-trip fill directly (P(buy), then
P(sell|buy) within the sell window), haircuts both to a lower confidence bound,
and ranks by expected **gp per slot-hour** — GE slots are the binding
constraint, so a fast modest flip can beat a slow fat one. The shortlist shows
`gp/slot-hr` and the expected `Hold` (buy→sell) alongside E[profit].

## Setup

```sh
go build -o bin/flip ./cmd/flip
```

## Usage

```sh
bin/flip run                          # uses config.yaml automatically if present
bin/flip run -c other.yaml            # or point at a different config
bin/flip run --gold 120000000 --csv out.csv
bin/flip explain "Nature rune"        # per-filter pass/fail audit for one item
bin/flip explain 561
bin/flip backtest                     # coarse calibration check (~2 weeks of 1h data)
bin/flip backtest --source db         # fine 5m replay from your collected DB (offline)
```

Every command that takes `-c/--config` loads `config.yaml` from the current
directory by default when it exists; pass `-c` to use a different file, or run
without one to fall back to code defaults. A separate config per trading speed
is no longer needed — one file lists every tier and `--horizon` picks one.

First run fetches ~150–200 timeseries (a minute or so); responses are cached
under `.cache/` so re-runs are fast. Set your own contact in `user_agent` if
you fork this.

## Collecting 5m data

The API only retains ~30h of 5-minute data, so finer-grain backtesting needs
you to snapshot and persist it yourself. `flip collect` grabs the full-market
`/5m` window into a SQLite DB at `data/market.db` (gitignored).

```sh
bin/flip collect                      # one-shot: current window + self-heal gaps
bin/flip collect --status             # coverage summary, no fetching
bin/flip collect --backfill-hours 720 # seed 30 days of history (~8.6k windows)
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
The threshold is the `MinWindowRows` code constant in `internal/store` (1,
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
        <string>/Users/zach/Code/osrs-trader/bin/flip</string>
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
*/5 * * * * cd ~/Code/osrs-trader && bin/flip collect
```

Once the DB spans at least `lookback_hours` plus one full round trip (the
selected tier), run
`flip backtest --source db` for a 5m-granularity replay — fully offline except
the cached `/mapping` call.

## Improvement loop

Every `flip run` records a `runs` row (git sha, semantics version, resolved
config snapshot) plus its shortlist into the operator journal
`data/journal.db` — kept separate from the re-derivable market cache
`data/market.db` so it survives a cache rebuild. Once a suggestion's
`horizon + sell_window` has elapsed — and `flip collect` has 5m coverage over
it — grade it against what the market actually did:

```sh
bin/flip grade                        # per-suggestion outcomes + calibration
bin/flip grade --since-hours 168      # last week only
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
an operator key in the 13-key `config.yaml`, or one of the named strategy
constants that live in `internal/*` (participation, Hampel window,
thresholds, tax rules, …) — validates it with tests and a backtest, and
records it in `tuning/CHANGELOG.md`.

## Web UI

`flip web` serves a small React trade-log SPA (built into `web/dist`, which is
gitignored) alongside its API. Build the frontend once, then start the server:

```sh
cd web && npm install && npm run build && cd ..
bin/flip web                              # http://127.0.0.1:8000, config.yaml applied if present
bin/flip web --journal-path data/other.db # explicit journal DB overrides config
```

On startup it imports the Flip Copilot RuneLite plugin's own offer-history
JSON (`~/.runelite/flipcopilot/trades.json` plus its `.backup.json`, the
latter kept for shape-parity only — nothing writes it yet) into `ge_offers`
and derives the FIFO flip log at read time. The Refresh button re-imports
and re-fetches. If `web/dist` is missing, `flip web` still starts but
serving `/` returns a 500 telling you to run `npm run build`.

`trades.json` is the compact current/final parent-offer snapshot. Detailed
fill timing is separate: the plugin durably queues every cumulative
fill/spent/state observation and an unchanged snapshot of each active offer at
UTC five-minute boundaries, then sends one cross-offer batch to
`POST /api/offer-observations`. The server stores these raw client observation
times in the append-only `ge_offer_observations` ledger. They are not exact
game-server trade timestamps and are not pre-aggregated to the current horizon
tiers.

## Public flip shortlist

The public, build-free site lives in the separate
[`zachjustice/osrs-flips`](https://github.com/zachjustice/osrs-flips)
repository and is published at <https://zachjustice.github.io/osrs-flips/>.
It shows the model's current flip recommendations, and each item links to its
OSRS Wiki price chart. Estimated profit/hour is the model's expected profit
divided by expected slot time. Max profit is the theoretical after-tax unit
margin multiplied by the item's full GE buy limit; actual fills and returns can
be lower.

`.github/workflows/pages.yml` keeps the generator and model configuration in
this private repository. At minute 17 each hour (or on manual dispatch), it
builds the CLI, runs the exact 240-minute tier, and replaces only
`data/flips.json` in `osrs-flips` through a repository-scoped deploy key. A
failed or empty run leaves the last successful public site and data unchanged.

## Tests

```sh
go test ./internal/...          # unit + parity tests
go vet ./...                    # typecheck everything
cd e2e && go test ./...         # black-box acceptance suite
```
