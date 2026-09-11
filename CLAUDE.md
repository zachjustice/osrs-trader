# CLAUDE.md

## What this is

OSRS Grand Exchange flip research CLI (`flip`). It fetches Grand Exchange
price data, scores items on expected fill probability and profit, and prints
a ranked shortlist of flips. `gp/slot-hr` is the ranking metric since GE
slots (not gold) are the bottleneck. It's primary purpose is research and
decision-support: the user places buy/sell offers by hand. `PLAN.md` is the
canonical spec of the model (data source, pipeline stages, tax rules, output
format) — read it before changing scoring/filtering logic.

## Key terms

Concept definitions live in `CONTEXT.md` — read it alongside this file.
The notes below are implementation pointers: which code symbol, file, or
config key each concept maps to, plus the four ADRs (`docs/adr/`) that
record why the load-bearing ones work the way they do.

**Slot, buy_limit, gp/slot-hr, Margin/net_unit/min_net_margin, Prefilter,
Horizon/buy window, Sell window, Shortlist** — defined in `CONTEXT.md`; no
implementation notes beyond the rest of this file.

**Tax.** Tax rules live in `internal/taxes`.

**Capturable volume / full_flow.** Computed by `conservativeFlow` in
`internal/evaluate/sizing.go`: a low quantile (about Q25, not a mean) of
recency-weighted per-bucket volume, chosen to stay consistent with the
Wilson-LCB fill probabilities. It is a market MEASUREMENT — the liquidity
gate reads it, the shortlist shows it, and it bounds the sizing search —
but it is no longer what the order size is computed from.

**queue_share.** Code constants in `internal/estimators/estimators.go`:
`BuyQueueShare` (15%, `estimators.NewFillCurve`) and `SellQueueShare`
(22%, `estimators.NewSellFillCurve`). ADR-0002 covers why they're split
and why the sell figure is still provisional; audit with
`flip calibrate-fill`, which is evidence, not proof either is a population
estimate.

**Fill model / fill ladder.** `estimators.FillCurve` (buy leg) /
`estimators.SellFillCurve` (sell leg), each pinned against `SimulateFlip`
and sharing its population with the leg's touch probability — buy shares
`startGrid` with `TouchStats`, sell shares `newSellConditioning` with
`RoundTrip`. `estimators.FillLadder` is the compact per-quote summary,
since trade size isn't fixed until sizing runs.

ADR-0001 covers why expected profit is paid on expected fills rather than
order size, and why the buy leg's `slot_hours` charges the time to fill
the whole order while the sell leg's (`Quote.sellLegHours`, reported but
not charged via `Quote.SellH`) doesn't. `plans/done/2026_08_26-order-size-time.md`
and `plans/done/2026_08_26-sell-leg-fill.md` (with `-log.md` companions)
carry the calibration evidence behind that ADR.

**Order size.** `evaluate.SizeQty` searches a geometric grid of candidate
quantities against `Quote.Score()`, the same function the shortlist is
ranked by — ADR-0003 covers why this is a search rather than a closed
form. Concretely: Law rune peaks near 3,600 units and scores MINUS 8,466
gp/slot-hr at its full 18,000 limit, because the last two-thirds of a
limit-sized order is inventory the sell window won't take back; Nature
rune's sell side is the deeper one, so nothing binds and it still orders
its full 18,000. A larger size must beat the incumbent by
`SizeSearchMinGain` to displace it.

**Offer History File.** Written by the plugin's `OfferTracker`
(`runelite-plugin/.../offers/`) at `~/.runelite/flipcopilot/trades.json`,
in the same `trades[]`/`h.sO[]` shape the third-party Flipping Utilities
plugin used — Flip Copilot replaces it as the offer-history source, so
`internal/tradelog/offers`'s parser needed no changes, only the default
path. `flip web` imports it into `journal.db`'s `ge_offers` table on
startup and on Refresh.

This is the compact current/final parent-offer snapshot used for FIFO
matching, not the fill-timing record: the plugin separately writes a
durable observation outbox, batched once per UTC five-minute boundary,
into `journal.db`'s append-only `ge_offer_observations` ledger — every
cumulative fill/spent/state change RuneLite saw, plus unchanged
active-offer snapshots, timestamped by client observation time rather than
exact game-server trade time. Server acknowledgements alone remove outbox
events; permanent rejections move first to
`offer-observations.dead-letter.jsonl`.

**Recommendations.** `GET /api/recommendations`: the plugin sends its own
gold, slot count, and this session's skipped/held item IDs; the server
drops those from the last scheduler tick's scored set and re-sizes the
rest against the caller's numbers. It never re-fetches or re-scores on its
own — only the scheduler's tick does that.

## Commands

```sh
go build -o bin/flip ./cmd/flip          # build the binary
go test ./internal/...                   # unit + parity tests
go vet ./...                             # typecheck everything

cd e2e && go test ./...                  # acceptance suite (builds cmd/flip to a temp binary once)
cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...   # same suite against a prebuilt binary

bin/flip run                             # shortlist with defaults
bin/flip run -c config.yaml              # with operator config
bin/flip explain "Nature rune"           # per-filter audit for one item
bin/flip backtest                        # coarse calibration check (~2wk of 1h data, API)
bin/flip backtest --source db --universe prefilter   # causal 5m replay with historical admission
bin/flip backtest --source db --universe top-volume # causal 5m replay, per-cycle volume rank
bin/flip collect                         # snapshot current 5m window into data/market.db
bin/flip collect --status                # coverage summary, no fetching
bin/flip grade                           # replay journaled suggestions vs what happened
bin/flip web                             # trade-log SPA + API on data/journal.db
```

Do not run a bare `go build ./...` at the repo root: `cmd/flip` would write a
binary named `flip` on top of the repo root directory. Use `go vet ./...` to
typecheck and `-o bin/flip` to build.

## Test suites

`internal/*_test.go` is the unit/parity suite: fast, in-process, one file
per package, and includes the fixture-pinned tests (Hampel filter,
Theil-Sen, the OU fit, weighted quantiles) whose expected values live in
each package's `testdata/*.json`. These fixtures are frozen contracts, not
derived values — if the underlying math needs to change, regenerate the
affected fixture deliberately from the new behavior itself (or an
independent reference), so the change shows up as a visible diff rather
than a silent drift.

`e2e/` is the black-box acceptance suite. It is a separate Go
module that execs a `flip` binary (`FLIP_BIN`; unset, it builds `cmd/flip`
once into a temp binary at the start of the run) and speaks HTTP to a real
`flip web` subprocess — never a Go import — so it exercises the actual
compiled behavior a user would see. Point `FLIP_BIN` at a prebuilt binary
(`bin/flip`) to skip that build step. Golden values
in `e2e/testdata/golden/` are baselined against a known-good `flip`
binary; re-baseline them (see `e2e/README.md`) if you intentionally
change behavior.
Parity assertions use **ordering + tolerance**, not byte-equality: item IDs
and their order must match, numerics within an epsilon, since floating-point
arithmetic can legitimately differ in the last bits depending on evaluation
order.

Three env seams exist ONLY to make that suite hermetic: `FLIP_API_BASE`
(wiki base URL), `FLIP_NOW` (freezes `clock.Now()`), and `--json` on
`run`/`explain`/`grade`/`collect --status`. They are deliberately
environment/flag-level, not config keys — Rule 4 ("no new knobs") still
holds. When you change CLI output, HTTP response shapes, or filter
semantics, update `e2e/` in the same change: that is the suite this
codebase is graded against.

## Implementation

The repo root is a Go module, `github.com/zachjustice/osrs-trader`. The CLI
lives in `cmd/flip` + `internal/*`, one package per concern (config, series,
estimators, evaluate, store, journal, grade, backtest, taxes, wiki,
tradelog). `plans/done/2026_08_22-go-migration.md` and `plans/done/2026_08_08-rewrite.md` are historical
design records — package map, pinned dependency set, parity-fixture
technique, and the portability hazards that actually produced bugs; useful
background, not a live contract.

Go carries five direct dependencies: `modernc.org/sqlite` (pure Go, no cgo),
`gopkg.in/yaml.v3`, `github.com/spf13/cobra`, and `github.com/swaggo/swag` +
`github.com/swaggo/http-swagger` (OpenAPI generation/serving for `flip
web`'s API, see below). Everything numeric that would otherwise come from
numpy/scipy — the Hampel filter, Theil-Sen, the OU fit, weighted quantiles —
is hand-written and pinned against the frozen fixtures described above. Do
not add a Go dependency to avoid writing a median; swaggo was a deliberate,
scoped exception for spec generation, not a precedent for pulling in
libraries generally.

## Web frontend (`flip web`)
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
prefilter. The check reads a history of recent hours from `data/market.db`
(about the last week) and keeps an item only if it was good in most of those
hours. "Good" means the hour cleared the same gates as before: enough volume,
enough edge flowing per hour, and enough after-tax margin. Judging many hours
instead of one means a single quiet hour cannot hide an item that is good
most of the time, and a single lucky hour cannot admit one that usually is
not. If `market.db` has too little history for an item, the tool falls back to
the old one-hour check on that item, so short history never drops an item on
its own. This check keeps the next, more expensive steps fast. Only items that
pass the prefilter move to the next step.

For each item that passes the prefilter, the tool gets full price history.
The tool then cleans the price data. Cleaning removes bad price spikes. A
bad spike is a single trade at a price far from the other trades near it.

The tool then scores each item. This step is the evaluate step. The evaluate
step does two things for each item:

1. It estimates the current buy price and sell price.
2. It estimates the chance that a buy order will fill within the buy
   window, and the chance that a sell order will then fill within the sell
   window.
3. It chooses how many units to order. It tries a grid of candidate sizes
   and keeps the one with the best profit per slot-hour. For each size it
   asks the buy fill model how many units it would really get inside the
   buy window and how long the whole order would take to fill, and it asks
   the sell fill model how many of those units the market would really take
   back inside the sell window. All three matter. A bigger order gets fewer
   of the units it asks for, sells a smaller share of what it gets, and
   holds the slot longer.

From these estimates, the tool computes the expected profit and the
expected profit per slot-hour, paid on acquired and cleared units rather
than requested ones (ADR-0001), and ranks items by that per-slot-hour
value rather than raw profit, since slots — not gold — are the bottleneck
(see `CONTEXT.md`).

After scoring, the tool checks each item against a list of rules. If an
item fails one rule, the tool drops the item from the shortlist. The main
rules are:

- **Minimum profit.** The item must clear `min_profit_per_slot`, a
  gold-amount floor on one full 4-hour buy-limit cycle's profit, not one
  flip's worth. That cycle profit is charged per ADR-0001: the branch
  where the buy fills and the sell does not scores at
  `evaluate.StuckMarkoutFrac` (−2.45% of the buy price) rather than zero,
  so a thin-margin item can fail this gate on a negative cycle profit —
  and the same charge feeds the `gp/slot-hr` the sort uses, so the gate
  and the ranking judge the same number. The unit count is what the cycle
  would ACQUIRE, not what it would ask for — see **Expected fill** below.
- **Expected fill.** The order must expect to acquire at least one whole
  unit, given the buy price is touched at all. A game item is indivisible,
  so an order that expects 0.2 units is one that essentially never
  completes, whatever its margin. This is a separate rule from minimum
  profit because it is a different failure with a different fix — the
  market is too thin at this price, not the trade is unprofitable — and
  because with a `min_profit_per_slot` of zero an item that expects no fill
  has a cycle profit of exactly zero, which would otherwise CLEAR the gate.
- **Minimum margin.** The prefilter gates mainly on the sell rate: edge flowing
  per hour (volume × after-tax margin) must clear `MinHourlyEdgeGP`, so a
  liquid item with a thin per-unit margin can still pass. `min_net_margin` is
  a smaller per-unit floor kept as a drift buffer — it blocks only margins too
  thin to survive noise before the sell window closes, not fast items with a
  small but real edge.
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
- **Missing buy limit.** An item with no known buy limit gets a small safe
  default, not an automatic drop.

The tool sorts the items that pass every rule by profit per slot-hour. It
takes the top items, up to `shortlist_size`, and prints them as a table. The
tool also checks any items the user already holds and advises whether to
sell them now.

Last, the tool writes a record of this run to `data/journal.db`: the config
used, the git commit, and the printed shortlist. `flip grade` reads this
record later to check whether the predictions came true.

### Config surface (`internal/config`)

`Config`/`LoadConfig` expose a **fixed, slim operator surface**
(`OperatorKeys`) — the only keys a YAML file may set (gold, slots,
horizons, profit/margin floors, blacklist, holdings, paths). Every strategy
value that used to be a tunable knob (Hampel window/k, participation, Wilson
z, q-grid, thresholds, tax constants, ...) is a **named code constant in its
owning package** (`internal/series`, `internal/estimators`,
`internal/evaluate`, `internal/taxes`). `RemovedKeys` makes a stale config
carrying an old knob (e.g. `rho:`, `recency_half_life_hours:`) fail loudly
with a pointer to where the value went, instead of silently no-op'ing. When
tuning the strategy, change the code constant in its owning package (or the
operator key in `config.yaml`), never add a new knob to `Config` without
strong justification.

### Storage: two SQLite DBs with different durability guarantees

- **`data/market.db`** (`internal/store`) — re-derivable market cache. Owns
  exactly one table, `five_minute`. Coverage/missing-window detection is
  derived by querying it directly (no separate bookkeeping table). Safe to
  delete and rebuild via `flip collect --backfill-hours`.
- **`data/journal.db`** (`internal/journal`) — the **irreplaceable operator
  record**. `runs` (one row per score run — a `flip run` invocation, or one
  tick of the live web scheduler, which journals every
  `LiveShortlistIntervalSeconds` (300s) — keyed by unix-ts `run_id`, carrying
  git sha + a `semantics` version + the resolved config as JSON) and
  `suggestions` (that run's shortlist, FK'd to `run_id`, carrying BOTH
  per-leg time predictions the slot cost is built from: `expected_hold_h`
  for the sell leg and `expected_buy_wait_h` (v4) for the buy leg — the
  realized side of each is derived at grade time from the touch timestamps,
  so neither has a stored counterpart). `decisions` (v3)
  records the operator's own half of the loop: one row per accept/skip
  choice made against a run's suggestions, FK'd to `run_id`, plus the
  buy/sell/qty/net_unit numbers that were actually on screen at the moment
  of the choice — so `/tune` can see systematic skips and join a prediction
  to its outcome. Also owns `ge_offers`/`flip_overrides` (imported from the
  Flip Copilot RuneLite plugin's own offer history) — everything under
  `internal/tradelog/` reads/writes `journal_path`, never `db_path`, so a
  market-cache rebuild can never lose operator data. `ge_offer_observations`
  (v6) is the append-only raw RuneLite observation ledger keyed by stable
  event id and per-offer sequence; it supplements the compact `ge_offers`
  parent rows and is never reduced to current horizon tiers at ingestion.
  `ge_offers` carries a nullable `spent` column, the gold `GrandExchangeOffer.getSpent()` reports
  as actually moved; `internal/tradelog/matching`'s `FillPrice()` helpers
  prefer it over the typed offer price when present, since the gap between
  the two is a real signal — the operator's order filled at a worse price
  than the market needed. `runs` rows insert `ON CONFLICT(run_id) DO
  NOTHING`; no secondary indexes — `runs`' rowid-aliasing `INTEGER PRIMARY
  KEY` and `suggestions`' `(run_id, item_id)` `WITHOUT ROWID` key already
  cluster both tables by `run_id`, the only column `internal/grade` ever
  ranges over (`AllRuns`, `LoadSuggestions`), so a secondary index would
  only duplicate ordering the primary key already gives a range scan for
  free; don't add one. Calibration queries (`internal/grade`) slice by
  `runs.semantics`, never by comparing timestamps to git history, so
  suggestion rows whose column *meaning* changed across a rewrite are never
  blended with newer ones.

### Web UI (`flip web`, `internal/tradelog/`)

A Go `net/http` server (`internal/tradelog/web`) + a React SPA (`web/`)
served over `journal.db`. On startup it
imports the Flip Copilot RuneLite plugin's own offer-history JSON
(`~/.runelite/flipcopilot/trades.json` + `.backup.json`, the latter kept for
shape-parity only — nothing writes it yet) into `ge_offers` and derives the
FIFO flip log at read time; the Refresh button re-imports.

**API docs.** Every handler in `internal/tradelog/web` carries a
swaggo/swag `@Summary`/`@Router`/... comment block. `GET /swagger/index.html`
serves a browsable OpenAPI UI on the same host/port as the API itself (e.g.
`http://127.0.0.1:8000/swagger/index.html`); `GET /swagger/doc.json` serves
the raw spec. The generated spec lives in `internal/tradelog/web/docs/`
(`docs.go`, `swagger.json`, `swagger.yaml`) and is checked in like any other
generated Go source, since `web.go` imports it for its side effect of
registering the spec. When you add, remove, or change a handler's
path/params/request/response shape, update its `@`-annotations (and, for a
response shaped by a `map[string]any` or by a type with a custom
`MarshalJSON` — see `internal/tradelog/matching`'s `MatchedLot` — the
matching doc-only struct in `internal/tradelog/web/docs_types.go`), then
regenerate with `go generate ./cmd/flip` (wraps `swag init`; requires the
`swag` CLI — `go install github.com/swaggo/swag/cmd/swag@latest`).

## Improvement loop

`flip run` and the live web scheduler's periodic tick both journal a
shortlist — the scheduler is the path the operator actually trades from, so
grading it is the point — and once a suggestion's `horizon + sell_window`
has elapsed and `flip collect` has 5m coverage over it, `flip grade` scores
it against what actually happened. Use the `/tune`
skill (`.claude/skills/tune/`) to close the loop: it ingests operator
feedback (`tuning/feedback.md`), gathers evidence (`flip grade`, `flip
explain`, backtests), makes one targeted change (an operator key or a named
strategy constant), validates with tests + a backtest, and records the
result in `tuning/CHANGELOG.md`. Prefer this workflow over ad hoc parameter
edits so changes stay evidenced and reversible.

## Conventions

- Package/file doc comments in this codebase carry real design rationale
  (which divergences from a prior design are intentional, which invariants a
  table/package must uphold) — read them before editing a file, they are
  not boilerplate.
- Every strategy/fill computation must stay auditable through `flip explain`
  — don't add scoring logic that bypasses `internal/evaluate`'s `Evaluate`
  check table.

## Agent skills

### Issue tracker

Issues live in GitHub Issues (zachjustice/osrs-trader), via the `gh` CLI.
See `docs/agents/issue-tracker.md`.

### Triage labels

Default five canonical labels (`needs-triage`, `needs-info`,
`ready-for-agent`, `ready-for-human`, `wontfix`). See
`docs/agents/triage-labels.md`.

### Domain docs

Single-context: one `CONTEXT.md` + `docs/adr/` at the repo root. See
`docs/agents/domain.md`.
