# Configurable trade-horizon tiers

## Context

Today the tool prices every flip under exactly one round-trip deadline. `config.yaml`
sets `horizon_hours: 1.5` (how long a buy offer may sit) and `sell_window_hours: 1.5`
(how long the sell may take after the buy fills) — one global operating point, baked
into the single scored set the web scheduler publishes every 300 seconds.

The operator does not always want the same deadline. Sometimes the question is "what
can I round-trip before I log out in half an hour?" and sometimes it is "what should I
park in a slot for the next eight hours?" Those are different questions and they have
different answers, but the tool can only answer one at a time and only by editing
config and restarting.

This change makes the round-trip deadline a **tier** — a list of them in config, all
scored on every scheduler tick, selected per request by the API and per invocation by
the CLI, with a dropdown in the RuneLite panel so the operator can switch on the fly.

A tier is stated as a single number of minutes covering **both legs**, split 50/50:

| tier | buy window | sell window |
|---|---|---|
| 30 | 0.25h | 0.25h |
| 60 | 0.5h | 0.5h |
| 240 | 2h | 2h |
| 480 | 4h | 4h |

Tiers are rough targets, not contracts — a 30-minute flip that takes 40 minutes, or 1,
is fine.

### Decisions taken during design

- **50/50 split.** A tier of T minutes means `horizon_hours = sell_window_hours = T/120`.
- **`trade_horizon_minutes` replaces `horizon_hours` / `sell_window_hours`** on the
  operator surface. Both old keys move to `RemovedKeys` and fail loudly.
- **Default tier is 30.** It governs the API's no-param case and bare CLI invocations.
- **No estimator math changes.** The window currently doubles as the recency half-life
  (`fill.go:150`, `fill.go:607`), so the 30-minute tier has an effective sample of ~9
  starts and its probabilities are heavily shrunk by the Wilson lower bound. That is
  shipping as-is: a sparse 30-minute tier is a *measurement* of the market, not a bug.
  Decoupling the half-life is a documented follow-up for `/tune`, not part of this change.
- **`flip grade` needs no tier input** — it already reads `horizon_hours` /
  `sell_window_hours` off each suggestion row (`grade.go:168`, `grade.go:230`) rather
  than from live config. It will group its output by tier.
- **Switching tier in the plugin clears the skip set** (`startNewSession()`), not just
  the pin.

### Known consequences, accepted

- Dropping `1.5 / 1.5` from the tier list discards the operating point the config
  comment records as locally gp/slot-hr-maximising in the 2026-08-16 sweep. Live
  behaviour changes the day this ships, and a shortlist regression will not be
  separable from the new default.
- `journal.db` grows ~4× (four `runs` rows per tick instead of one).
- Scheduler tick CPU grows ~4×. The dominant cost — ~400 HTTP GETs and a 3.2M-row
  prefilter scan — is horizon-independent and shared, so wall clock stays well inside
  the 300s budget.

---

## 1. Config (`internal/config/config.go`)

Replace the two time keys in `OperatorKeys` with:

```yaml
trade_horizon_minutes: [30, 60, 240, 480]
default_trade_horizon_minutes: 30
```

- New fields `TradeHorizonMinutes []int` and `DefaultTradeHorizonMinutes int`.
- Add both old keys to `RemovedKeys` pointing at `trade_horizon_minutes`.
- **Add the first numeric validation this package has ever had** (`LoadConfig` today
  validates key membership only): list non-empty, every entry > 0, deduped and sorted
  ascending, default present in the list. A zero or negative window reaches
  `windowBuckets` and divides in `replay.go:409`, so this guard is overdue regardless.
- `HorizonHours` / `SellWindowHours` **stay as struct fields** — they simply stop being
  YAML-settable. Every downstream reader (`Evaluate`, `SizeQty`, `backtest`, `grade`)
  keeps working unchanged.
- New method:
  ```go
  // TierConfig returns a copy of cfg priced at the given tier.
  func (c *Config) TierConfig(minutes int) (*Config, error)
  ```
  Shallow-copies and sets both legs to `float64(minutes) / 120.0`; errors listing the
  valid tiers if `minutes` is not configured. This is the single conversion point.
- `ToJSONMap` **keeps emitting `horizon_hours` and `sell_window_hours`** (plus the new
  keys). `grade.go:638`'s `configNumber(config_json, "horizon_hours")` depends on them
  for decision calibration.
- Bump `cliSemantics` 12 → 13 in `cmd/flip/common.go`, with a changelog entry in that
  file's comment block — the config surface and default window both changed meaning.

## 2. Pipeline split (`cmd/flip/pipeline.go`)

`runPipeline` (`pipeline.go:78`) currently fetches and scores in one pass. Split it,
because the whole fetch half is horizon-independent and must be shared across tiers:

```go
// horizon-independent: mapping/latest/1h fetch, Prefilter, FetchAllTimeseries,
// series construction and Clean()
func fetchStage(ctx, cfg, logf) (*fetched, error)

// per-tier: Evaluate + Allocate/AllocateLive over the already-fetched series
func scoreStage(f *fetched, tierCfg *config.Config, gold, slots, recentBuys) ([]evaluate.Pick, []evaluate.Evaluation)
```

`evaluate.Prefilter` (`prefilter.go:182`) reads neither window — its gates are all
per-hour-normalised and its lookback is the fixed `PrefilterWindowHours` constant — so
one prefilter pass genuinely serves every tier. `runPipeline` becomes
`fetchStage` + one `scoreStage` at the resolved tier, preserving today's CLI shape.

`evaluate.AdviseHolding` (`holding.go:41`) changes to take the window as an explicit
parameter rather than reading `cfg.HorizonHours`, so no code path silently picks a tier.

> Noted but **not fixed** here: `holding.go:49` prices the *sell* question over the
> *buy* horizon. Under a 50/50 split the legs are equal so it is invisible. Leave it,
> record it.

## 3. CLI (`cmd/flip/run.go`, `explain`, `backtest`)

Add `--horizon <minutes>` to `run`, `explain`, and `backtest`. Each resolves via
`cfg.TierConfig(...)`, defaults to `DefaultTradeHorizonMinutes`, and errors listing
valid tiers otherwise. Output stays one table per invocation — no CSV/`--json` shape
change, so the acceptance goldens are untouched.

`flip grade` gains no flag. It groups its report by tier, the same way it already slices
by `semantics` — a 30-minute fill rate and a 480-minute fill rate measure different
things and pooling them describes no tier.

## 4. Web scheduler (`internal/tradelog/web/shortlist.go`)

`RunPipelineTick` (`shortlist.go:253`) does one `fetchStage`, then loops the configured
tiers calling `scoreStage`. Server state becomes tier-keyed:

```go
liveShortlists     map[int]liveShortlistState
liveShortlistPicks map[int][]pickWithEval
```

The existing `tickGen` staleness guard (`shortlist.go:294`) still publishes all tiers
atomically under one `s.mu`. `refreshLiveBudget` (`shortlist.go:184`) must re-allocate
**every** tier, not just one.

**Journalling — one `runs` row per tier.** `suggestions` is `PRIMARY KEY (run_id,
item_id) WITHOUT ROWID`, so four tiers under one `run_id` collide on the primary key.
The package's stated migration invariant (`journal.go:62`) is additive `ALTER TABLE …
ADD COLUMN` only, and SQLite cannot alter a primary key — so instead:

```
run_id = tickTs + tierIndex   // 0..3 seconds apart
```

Each tier's suggestions go under its own `run_id`, and that run's `config_json` records
the tier. **Zero schema change, zero migration, no new columns**, and `grade` works
untouched because `suggestions.horizon_hours` / `sell_window_hours` are already
per-row. Cost: `run_id` is nudged up to 3s from true tick time, irrelevant against
hour-scale grading readiness.

## 5. HTTP API (`internal/tradelog/web/recommendations.go`, `shortlist.go`)

| endpoint | `horizon` param | absent | unconfigured value |
|---|---|---|---|
| `GET /api/recommendations` | optional | default tier | 422 listing valid tiers |
| `GET /api/quote/{item_id}` | **required** | 422 | 422 listing valid tiers |

Minutes, matching config. Never snap to a nearest tier — the caller would silently
receive data priced under a window it did not ask for. This follows the existing
handler, which 422s on bad `gold` and explicitly never guesses.

No response-shape change and no discovery endpoint. The tier enum is documented in the
swagger `@Param` annotation; the plugin carries constants. Drift between the two
surfaces as a 422, which is the loud failure this repo prefers.

`/api/quote` today calls `hooks.EvaluateItem` (`pipeline.go:224`) fresh per request, so
it just needs the tier threaded into that call. Update the `@Param` blocks and run
`go generate ./cmd/flip` — `docs_contract_test.go:19` fails if the checked-in spec drifts.

## 6. RuneLite plugin

Full tier selector, in dependency order:

1. **`ui/TradeHorizonTier.java`** — new enum mirroring `ui/StatsWindow.java` (Swing-free,
   `label()`, `help()`, `toString()` returning the label).
2. **`FlipCopilotConfig.java`** — hidden `@ConfigItem(keyName = "tradeHorizonTier",
   position = 14)`, following the `statsWindow` precedent at `:143-153` and its stated
   rationale that a second settings-panel control is "one more place to disagree with
   the card the operator is looking at".
3. **`api/FlipApiClient.java`** — `fetchRecommendations` (`:128`) and `fetchQuote`
   (`:226`) both gain a tier argument, added via the existing `HttpUrl.Builder`
   pattern. `fetchQuote` currently sends no query string at all and `horizon` is
   required, so **this must land in the same commit** or the four live quote call sites
   (`QuoteCache`, viewing-item panel, pinned-item refresh) 422 and in-game highlighting
   goes dead.
4. **`ui/FlipCopilotPanel.java`** — dropdown **in the actions row next to Refresh**
   (`:240-249`). Generify `stylePicker` (`:942`, currently typed `JComboBox<StatsWindow>`),
   add a `settingTier` re-entrancy guard mirroring `settingWindow` (`:178`), a
   `Consumer<TradeHorizonTier>` param on both constructors (`:192`, `:222`), and a
   `setTier(...)` programmatic setter mirroring `setStatsRange` (`:437`).
5. **`FlipCopilotPlugin.java`** — `selectTradeHorizonTier(...)` mirroring
   `selectStatsWindow` (`:542`) including the `configManager` write-back; read the saved
   tier in `startUp` (`:450`) and push it with `panel.setTier(...)`.
6. **Tier switch clears session state** on the EDT before re-fetching:
   `session.startNewSession()` (skips **and** pin), plus `currentItems`, `currentRunId`,
   `currentRemainingSlots`, `lastGeneratedAt`, `viewingItemQuote`/`viewingItemQuoteFailed`,
   the GE search-suggestion row (`showSuggestedSearchItem`, `:844`), and `QuoteCache`.
   `currentRunId` matters most — a `POST /api/decisions` fired after the switch would
   otherwise attribute the choice to the previous tier's run.
7. **Request-generation guard — required for correctness.** `applyRecommendations`
   (`:684`) applies any response that lands, with no versioning, so an in-flight
   response from the old tier will overwrite the new tier's state. Add a monotonic
   counter checked in `applyRecommendations` and in `fetchPinnedItemQuote`'s callback
   (`:719-741`).
8. **Callers to update:** `ui/PanelPreview.java:56` (constructor arity) and
   `FlipCopilotPluginTest`'s `RecordingApiClient`, which overrides
   `fetchRecommendations` and will fail to compile — which is the point.

---

## Verification

**Regression, and the strongest signal in this plan.** `e2e/harness/workdir.go:34-35`
writes each test's own config, independent of the operator's. Set the acceptance suite
to `trade_horizon_minutes: [180]` / `default_trade_horizon_minutes: 180`, which is
exactly today's `1.5 / 1.5`. **Every `e2e/testdata/golden/run_shortlist*.json` must then
pass byte-identical, unchanged.** Any diff there means the refactor altered scoring, not
the tier surface. Do not re-baseline them.

```sh
go vet ./...
go test ./internal/...                              # incl. frozen fixtures
go build -o bin/flip ./cmd/flip
cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...   # goldens must not move
cd runelite-plugin && ./gradlew test                # RecommendationSessionTest
go generate ./cmd/flip                              # swagger; docs_contract_test must pass
```

**New tests**

- `internal/config` — tier parsing, the new validation (empty list, non-positive entry,
  default not in list), `TierConfig` conversion, and that both removed keys fail loudly.
- `e2e` — `?horizon=` selects a tier and returns a *different* shortlist than another
  tier; absent on `/api/recommendations` serves the default; absent on `/api/quote` 422s;
  an unconfigured value 422s on both.
- `e2e` — after the first tick, `journal.db` holds one `runs` row **per tier** with
  distinct `run_id`s and matching per-row `horizon_hours`.
- `runelite-plugin/RecommendationSessionTest` — a tier switch clears skips and pin.

**Manual end-to-end**

```sh
bin/flip run --horizon 30
bin/flip run --horizon 480          # expect a visibly different, longer-hold list
bin/flip explain "Nature rune" --horizon 30
bin/flip web
curl 'localhost:8000/api/recommendations?gold=8500000&horizon=480'
curl 'localhost:8000/api/recommendations?gold=8500000&horizon=90'   # expect 422
curl 'localhost:8000/api/quote/561'                                 # expect 422
```

Then `./gradlew runClient` and switch the dropdown, confirming the card changes, skips
clear, and no stale response from the previous tier lands.

**Expect the 30-minute tier to be short or empty.** That is the accepted consequence of
leaving the window/half-life coupling alone. Let it run for a few days and read
`flip grade`'s per-tier breakdown before deciding whether the half-life floor is worth
a `/tune` cycle.
