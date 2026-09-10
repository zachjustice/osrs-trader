# Plan: Flip Trading Frontend

> Source PRD: /grill-me interview, 2026-08-06 — localhost frontend for flip trade log, profit graph, and top earners, sourced from Flipping Utilities data.

## Architectural decisions

Durable decisions that apply across all phases:

- **Data source**: Flipping Utilities' rich per-account file `~/.runelite/flipping/manysmolbear.json` (plus `manysmolbear.backup.json` on first import). The CSV export is lossy and is not used. Each offer record supplies: buy/sell flag (`b`), price (`p`), quantity filled (`cQIT`/`tQIT`), state (`st`: BOUGHT / SOLD / CANCELLED_BUY / CANCELLED_SELL / BUYING / SELLING), completion timestamp (`t`, ms), posted timestamp (`tradeStartedAt`, ms), slot, and a stable `uuid`.
- **Storage**: new tables in the existing `data/market.db`:
  - `ge_offers` — imported offers, primary key = plugin `uuid`, upserted on every import so plugin-side pruning never loses history.
  - `flip_overrides` — manual reclassifications keyed by offer `uuid` (`not_flip` / `force_flip`), surviving re-imports.
- **Matching is derived, never stored**: flip pairing (FIFO buy→sell per item, adjusted by overrides) is computed at read time from `ge_offers` + `flip_overrides`. Re-imports and matching-algorithm changes can never corrupt history.
- **Classification model**: matched buy→sell lots = flips; unmatched buys = personal purchases; unmatched sells = collected-item sales. Overrides pull offers out of (or into) the matching pool.
- **P/L rule**: profit = matched sell revenue net of 2% GE tax (floored per item, 5M gp cap per offer, low-value/exempt items untaxed) minus buy cost. Profit is recognized at sell-completion time (realized only; open positions contribute nothing).
- **API routes** (all range-scoped endpoints take `start` / `end` epoch-seconds query params; `item` where noted):
  - `GET /api/offers` — raw imported ledger
  - `GET /api/flips` — matched lots (`item` filter supported)
  - `GET /api/timeseries` — per-day flip profit, non-flip income, non-flip spend
  - `GET /api/top-items` — per-item ROI, total profit, profit per unit flipped
  - `POST /api/import` — re-import from the plugin JSON
  - `PUT /api/overrides/{uuid}` — set/clear a manual classification
- **App layout**: FastAPI app in `flip/web.py`, launched by a new `flip web` CLI command. React + Vite SPA in `web/`; production build output served statically by FastAPI at `/`. This is the repo's only Node toolchain.
- **Filters**: one global date-range control (7d / 30d / custom) scopes the log, graph, and top earners together; the item filter applies to the trade log only.

## Model & effort guide

Per-phase annotations below use these tiers:

| Tier | Meaning |
|------|---------|
| **Opus, high effort** | Correctness-critical logic; subtle edge cases; needs careful test-first work and self-review |
| **Sonnet, medium effort** | Standard full-stack feature work following established patterns |
| **Sonnet/Haiku, low effort** | Mechanical work over an existing foundation; patterns already set |

Regardless of tier, run `/code-review` after Phases 2 and 6 — they carry the money-math and classification semantics.

---

## Phase 1: Walking skeleton — import → DB → API → page

**User stories**: Snapshot import into SQLite; import on start; refresh button.

**Model & effort**: Sonnet, medium effort. Cross-cutting scaffolding (CLI command, FastAPI app, Vite setup, schema) but no subtle logic. The one carefulness spot: field mapping from FU's terse JSON keys — verify against the real file, not assumptions.

### What to build

`flip web` starts a FastAPI server that imports the Flipping Utilities JSON (live + backup) into a new `ge_offers` table on startup, then serves a minimal React page listing the raw offer ledger — item, side, price, quantity, state, posted time, completed time — with a Refresh button that triggers `POST /api/import` and reloads. Proves the entire pipeline (plugin file → SQLite → API → browser) before any flip logic exists; the ledger view survives later phases as a debug view.

### Acceptance criteria

- [ ] `uv run flip web` starts the server, imports the plugin JSON, and serves the SPA on a localhost port
- [ ] `ge_offers` rows are upserted by `uuid`; running import twice produces no duplicates
- [ ] Offers pruned from the live plugin file remain in the DB after re-import
- [ ] In-flight offers (`BUYING` / `SELLING`) are imported and visibly distinguished from completed ones
- [ ] Refresh button re-imports and the table updates without a server restart
- [ ] Import handles a missing/unreadable plugin file with a clear error, not a crash

---

## Phase 2: Flip matching + the trade log

**User stories**: Flips-only trade log with buy price, sell price, qty, time posted, time completed, total time standing, P/L; buys/sells paired automatically; personal purchases and collected-item sales excluded.

**Model & effort**: **Opus, high effort.** This is the correctness core: FIFO lot matching with partial fills and quantity splits, cancelled-offer handling (a `CANCELLED_BUY` with `tQIT > 0` is a real partial fill), the GE tax formula (floor per item, 5M cap, exemptions), and cross-contamination cases like flipping an item while also selling collected stock of it. Build test-first; validate totals against Flipping Utilities' own per-item profit figures from the CSV.

### What to build

A read-time matching layer that FIFO-pairs completed buy fills to later sell fills per item, producing matched lots. `GET /api/flips` returns them; the SPA renders the trade log — one row per matched lot with exact buy price, sell price, quantity, buy posted time, sell completed time, time standing, and P/L net of tax — grouped and expandable under each item, with per-item and grand totals. Unmatched buys and sells are excluded from this log (they surface in Phase 4's series).

### Acceptance criteria

- [ ] Partial fills split correctly: a 6 @ 785,150 + 3 @ 787,500 buy matched against 3 @ 825,454 + 7 @ 808,500 sells yields lots whose quantities sum consistently on both sides (one lot may span a price boundary as a qty-weighted split)
- [ ] Cancelled offers with nonzero filled quantity participate in matching at their filled quantity; zero-fill cancels and in-flight offers do not
- [ ] P/L applies the 2% sell tax (per-item floor, 5M cap, exempt items) — spot-checked items match Flipping Utilities' reported per-item profit
- [ ] Buy-only items (e.g. Shark) and sell-only items (e.g. collected gear) produce zero flip rows
- [ ] Log shows item-grouped expandable rows with all seven requested columns plus totals
- [ ] Matching logic is covered by unit tests using fixtures drawn from the real Verac's / Rune dart histories

---

## Phase 3: Global filters

**User stories**: Filter the trade log per item; filter by day/time; one range scoping all views.

**Model & effort**: Sonnet, low–medium effort. Query-param plumbing and UI state; the only care point is defining which timestamp anchors a lot to the range (use sell-completion time, consistent with profit recognition).

### What to build

A global date-range control (presets 7d / 30d / all, plus custom start–end) that scopes every API call, and an item filter (searchable select over items present in range) applying to the trade log. Filter state lives in the URL query string so views are shareable/bookmarkable.

### Acceptance criteria

- [ ] Date range narrows the flip log by sell-completion time; presets and custom ranges both work
- [ ] Item filter narrows the log to one item, combined correctly with the date range
- [ ] Filter state round-trips through the URL (reload preserves the view)
- [ ] Empty-range and no-match states render sensibly, not as errors

---

## Phase 4: Profit graph

**User stories**: Graph of profit over the last N days; toggle flips vs not-flips; see flip P/L separately from general GE income/spend.

**Model & effort**: Sonnet, medium effort. The series math reuses Phase 2's derivations; main work is the timeseries endpoint's daily bucketing and the chart UI. Watch timezone bucketing (bucket by local day).

### What to build

`GET /api/timeseries` returns per-day values for three series over the selected range: realized flip profit (at sell completion, net of tax), non-flip income (unmatched-sell revenue net of tax), and non-flip spend (unmatched-buy cost). The SPA renders them as a chart with independent series toggles and both daily and cumulative display modes, honoring the global date range.

### Acceptance criteria

- [ ] Flip profit series sums exactly to the trade log's total P/L over the same range
- [ ] Non-flip income and spend are separate, independently toggleable series
- [ ] Daily and cumulative modes both render; days with no activity plot as zero, not gaps
- [ ] Buckets align to local-time day boundaries

---

## Phase 5: Top earners

**User stories**: Top earners by ROI, by total profit, and by profit per unit flipped.

**Model & effort**: Sonnet/Haiku, low effort. Pure aggregation over Phase 2's matched lots plus a sortable table; no new semantics.

### What to build

`GET /api/top-items` aggregates matched lots per item within the global range: total profit, ROI (profit ÷ total buy cost), profit per unit flipped (profit ÷ units sold), plus units and flip count for context. The SPA renders a table sortable by each metric.

### Acceptance criteria

- [ ] Table shows per-item total profit, ROI, and profit per unit, sortable by each
- [ ] Figures are consistent with the trade log for the same range (e.g. Verac's totals match)
- [ ] Low-volume items don't distort ROI ranking misleadingly (e.g. minimum-flips indicator or tie-breaking by total profit)
- [ ] Honors the global date range

---

## Phase 6: Manual reclassification

**User stories**: Correct misclassified trades — mark a trade "not a flip" (personal buy/sale) or force one into flips; corrections persist across re-imports.

**Model & effort**: **Opus, medium–high effort.** The UI is simple but the semantics touch the money math: removing an offer from the matching pool re-flows FIFO matching downstream, which silently changes other lots' P/L. The interaction between overrides and derived matching needs deliberate tests; a wrong design here corrupts trust in every number upstream phases produce.

### What to build

Reclassification controls on trade-log rows and on the raw offer ledger: exclude an offer from flip matching (`not_flip`) or include an excluded one (`force_flip`), persisted to `flip_overrides` via `PUT /api/overrides/{uuid}`. All derived views — log, graph, top earners — recompute immediately. Overridden offers are visually marked, and an override can be cleared.

### Acceptance criteria

- [ ] Marking a matched buy or sell `not_flip` removes its lots from the log and moves its value into the non-flip income/spend series
- [ ] FIFO re-flow after an override is deterministic and covered by tests (downstream lots re-pair predictably)
- [ ] Overrides persist across `POST /api/import` and server restarts
- [ ] Overrides are clearable, restoring default classification
- [ ] Overridden rows are visually distinguishable in both the log and the ledger
