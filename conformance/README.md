# conformance

Black-box conformance suite for `flip` (the CLI) and `flip web` (the FastAPI
server). It execs a `flip` binary and speaks HTTP to a running server —
never a Python import — so the same suite runs unchanged against the Go
rewrite once one exists. It is the cross-language contract; `tests/` at the
repo root stays the Python-only white-box suite and is not a rewrite gate.

This is its own Go module, sibling to `flip/`. It has one dependency,
`modernc.org/sqlite` (pure Go, no cgo), so `go test ./...` needs nothing
beyond a Go toolchain.

## Running

```sh
cd conformance
go test ./...                       # FLIP_BIN defaults to "uv run flip"
FLIP_BIN="./bin/flip" go test ./...  # point at the Go rewrite once it exists
go test ./... -count=1               # force re-run, no test cache
go test ./... -run TestRunShortlist -count=5   # flake check
```

`FLIP_BIN` is split on spaces, so a multi-word command works. When it is
unset, `harness.flipBin()` doesn't just run `uv run flip` — every test
execs the CLI with `cwd` set to a throwaway per-test `Workdir` (that
isolation, not shared with any other test, is what makes `./config.yaml`,
`./data/*.db`, and `./.cache/` hermetic), and `uv run` alone only resolves a
project from the *current* directory. So the default walks up from the test
binary's own working directory to find the repo root (a directory
containing both `pyproject.toml` and a `flip/` subdirectory) and runs
`uv run --project <root> flip` — that flag makes `uv` resolve dependencies
from the repo while leaving the subprocess's actual working directory
exactly as set on `exec.Cmd.Dir`.

Every test gets a fresh temp CWD (`harness.NewWorkdir`), a fresh fake-wiki
`httptest.Server` (`harness.NewFakeWiki`), and (via `Workdir.Env`) the
hermeticity env: `FLIP_API_BASE` pointed at the fake wiki, `FLIP_NOW` frozen
to a specific unix timestamp, `COLUMNS=200` (Rich wraps `run`'s 12-column
table at 80 chars otherwise), `NO_COLOR=1`, `TERM=dumb`, and `HOME=<workdir>`
(the plugin's Offer History File resolves under `$HOME/.runelite/flipcopilot/`).

`Workdir.Env` also *removes* `FORCE_COLOR`, `CLICOLOR_FORCE`, `CLICOLOR`, and
`COLORTERM` from the inherited environment, and `Result.Stdout`/`Stderr` have
ANSI escapes stripped (`RawStdout`/`RawStderr` keep the original bytes). Both
matter: Rich checks `FORCE_COLOR` *before* `NO_COLOR`, so a developer with it
set in their shell would otherwise get different results from one without —
and Rich styles numbers separately from surrounding words, so `700 committed`
arrives as `\x1b[1;2m700\x1b[0m\x1b[2m committed`, failing a
contiguous-substring assertion on a line that is actually correct.

### Hermeticity

No test touches the real wiki API. The suite passes with all outbound HTTP
proxied to a dead port:

```sh
ALL_PROXY=http://127.0.0.1:1 HTTPS_PROXY=http://127.0.0.1:1 \
  NO_PROXY=127.0.0.1,localhost go test ./... -count=1
```

There is also a built-in canary: `testdata/wiki`'s trimmed `/mapping` has 52
items where the live API has ~4,650, so any leak to the real endpoint shows up
immediately as a wrong prefilter count and a blown golden.

## Layout

- `harness/` — the reusable machinery: `Workdir` (sandboxed CWD + config.yaml
  + trades.json), `FakeWiki` (httptest server serving `testdata/wiki/`, with
  fault-injection knobs), `Run`/`StartServer` (subprocess exec + HTTP
  client), `SeedMarket`/`SeedRuns`/`SeedSuggestions`/`SeedOffers`/
  `SeedOverrides` (direct SQLite writes matching `flip/store.py` and
  `flip/journal.py`'s DDL verbatim), `PluginOffer`/`PluginJSON`/`OfferRow`
  (fixture builders ported from `tests/conftest.py`), and
  `ApproxEqual`/`SameOrder`/`ParseCSV` (the parity assertions: ordering +
  tolerance, never byte-equality — floating point differs legitimately
  between Python and Go).
- `testdata/wiki/` — the recorded wiki-API corpus (`tools/capture`'s
  output). `mapping.json`, `latest.json`, `1h.json`,
  `timeseries/{id}-{5m,1h}.json`, `5m/{latest,<ts>}.json`, `meta.json`
  (`captured_at`, `item_count`, `item_ids`).
- `testdata/market/five_minute.jsonl` — one JSON object per `five_minute`
  row, derived from the captured 5m timeseries. Feed it to
  `harness.LoadMarketJSONL` + `Workdir.SeedMarket` to rebuild a small
  `market.db` per test without re-hitting the network.
- `testdata/plugin/` — `trades.json` variants (`happy.json`,
  `in_flight.json`, `malformed.json`, `partial_fill.json`) in the plugin's
  exact `{"trades":[{"id","name","h":{"sO":[...]}}]}` shape.
- `testdata/golden/` — per-case expected shortlist/explain/grade JSON,
  baselined against the Python implementation as each `*_test.go` file is
  written. Holds `run_shortlist.json` (unseeded market.db, exercising the
  prefilter's 1h single-snapshot fallback) and `run_shortlist_seeded.json`
  (market.db pre-loaded via `SeedMarket`, exercising the store-backed
  multi-hour persistence gate a real operator actually runs under); more get
  added as cases are ported.
- All `testdata/wiki/` JSON is stored **compact** (no indentation) — it is
  machine-captured and never hand-edited, and pretty-printing it cost ~1.9MB.
  `FakeWiki` serves these files as raw bytes, so formatting is invisible to
  every test; `tools/capture` writes compact so re-captures stay small.
  `testdata/plugin/` and `testdata/golden/` stay pretty-printed — those are
  hand-maintained and meant to be read.
- `tools/capture/` — the one-shot recorder (below).

## Re-running `tools/capture`

`tools/capture` hits the **real** wiki API (`https://prices.runescape.wiki`)
for ~50 hand-picked item ids and rewrites `testdata/wiki/` +
`testdata/market/five_minute.jsonl`. It is not run in CI — run it by hand
when the fixture set needs refreshing (e.g. an item's mapping data changed,
or more history is needed):

```sh
cd conformance
go run ./tools/capture
```

It fetches `/mapping`, `/latest`, `/1h`, `/timeseries` (both `5m` and `1h`)
per id, and `/5m` once for the current window — then derives ~35 historical
`/5m` windows from the just-captured 5m timeseries (rather than issuing
dozens more live `/5m?timestamp=...` requests) and derives
`testdata/market/five_minute.jsonl` from the same timeseries data. It sends
a descriptive `User-Agent` and sleeps briefly between requests to stay
polite to the wiki API. It writes `testdata/wiki/meta.json`'s `captured_at`
unix timestamp; tests should pin `FLIP_NOW` to that value (or a value
derived from it) so staleness/coverage gates behave as they did at capture
time.

The item id list is hardcoded at the top of `tools/capture/main.go`, each
special case commented with why it's there (a sub-50gp item, a
`tax.DEFAULT_EXEMPT_IDS` item, a very-high-price item that hits the 5M tax
cap, members-only vs F2P, thin vs dense markets, etc). If the network is
unavailable, the tool fails loudly (a non-200 response panics with the URL
and body) rather than producing partial or fabricated fixture data.

## Re-baselining goldens

Once `*_test.go` files exist and reference `testdata/golden/*.json`, baseline
a golden by running the Python implementation (`FLIP_BIN="uv run flip"`,
the default) and capturing its output for the case in question — e.g.:

```sh
uv run flip explain "Nature rune" --json > conformance/testdata/golden/explain_nature_rune.json
```

then commit the file. Numeric fields in a golden are compared with
`harness.ApproxEqual` (an epsilon), never byte-equal, since the Go rewrite's
quantile/estimator arithmetic will legitimately differ in the last few bits.
