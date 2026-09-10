# Flip Frontend — Implementation Log

Shared handoff log for the agent team implementing `plans/done/2026_08_06-flip-frontend.md`.
Each phase agent appends one entry when done. Do not rewrite prior entries.

Entry format:

```
## Phase N: <title> — <model> — <date>

**Status**: complete | blocked
**What was built**: files created/changed and the behavior delivered
**Deviations from plan**: anything done differently than the plan says, and why
**Verified**: how acceptance criteria were checked (tests run, manual checks)
**Handoff notes**: what the next phase's agent needs to know
```

---

## Phase 1: Walking skeleton — import → DB → API → page — sonnet — 2026-08-06

**Status**: complete

**What was built**:
- `flip/offers.py` — new `OfferStore` (SQLite, separate from `MarketStore` but same `data/market.db` file) owning a `ge_offers` table, plus `parse_plugin_json`, `load_plugin_file`, and `import_offers`. Import reads the backup file first (if present) then the live file, upserting by `uuid` via `INSERT ... ON CONFLICT(uuid) DO UPDATE`, so the live file's state always wins on overlapping uuids and offers pruned from the live file (but previously seen) persist in the DB. `parse_plugin_json` flattens `trades[].h.sO[]` into flat offer dicts using the verified field mapping (see Handoff notes below).
- `flip/web.py` — `create_app(db_path, live_path, backup_path)` builds a FastAPI app. `@app.on_event("startup")` runs the import; failures are logged as a warning, not raised, so the server still comes up (with whatever's already in the DB) and the plugin path can be fixed via Refresh. Routes: `GET /api/offers` (all rows, newest-completed-first), `POST /api/import` (re-import; returns 400 with a clear message on `OfferImportError`, e.g. missing plugin file). Serves `web/dist` at `/` via `StaticFiles(html=True)` if the build exists, else a clear 500 telling you to run `npm run build`.
- `flip/cli.py` — new `flip web` Typer command: `--host`, `--port`, `--db-path`, `--plugin-file` (default `~/.runelite/flipping/manysmolbear.json`), `--backup-file` (default `~/.runelite/flipping/manysmolbear.backup.json`; pass `''` to skip). Runs via `uvicorn.run(...)`.
- `web/` — Vite React app (`npm create vite@latest web -- --template react`, plain JSX). `src/App.jsx` fetches `/api/offers` on load, renders the ledger table (item, side, price, qty filled/total, state, posted time, completed time), highlights `BUYING`/`SELLING` rows (amber background + "in-flight" badge), and has a Refresh button that `POST`s `/api/import` then reloads. `vite.config.js` proxies `/api` to `127.0.0.1:8000` for `npm run dev`. Built with `npm run build` → `web/dist`, committed source only.
- `pyproject.toml` / `uv.lock` — added `fastapi` and `uvicorn[standard]` via `uv add`.
- `.gitignore` — added `web/node_modules/` and `web/dist/` (`data/` was already ignored, so `market.db` needed no new entry).
- `tests/test_offers.py` — 14 unit tests covering field mapping (including `tradeStartedAt` sometimes absent → `None`), upsert idempotency, state-in-place updates, pruned-offer persistence, in-flight states, missing/invalid plugin file errors, and `import_offers` live-wins-over-backup semantics on conflicting uuids.

**Deviations from plan**:
- `MarketStore`/`flip/store.py` left completely untouched as instructed; `ge_offers` lives in its own small `OfferStore` class in `flip/offers.py` rather than being bolted onto `MarketStore`, since it has a different natural API shape (upsert-by-uuid vs. window-insert) and no phase 1 code needed to touch `MarketStore` at all.
- Did not add `flip_overrides` table — out of scope for Phase 1 (Phase 6).
- CLI's `--backup-file ''` sentinel (empty string disables backup import) is a minor addition beyond the plan's literal text but needed for a sane "skip backup" override; default behavior matches the plan exactly.

**Verified**:
- `uv run pytest` — full suite: 109 passed (14 new + 95 pre-existing).
- Ran `uv run flip web --port 8123 --db-path /tmp/phase1_verify.db` in the background against the real `~/.runelite/flipping/manysmolbear.json` (+ `.backup.json`). Confirmed:
  - `GET /api/offers` returned 1521 unique offers (live has 1520, backup has 1459, 1458 overlap by uuid → 1521 unique total), each row shaped as expected (item_name, is_buy, price, qty_filled/qty_total, state, timestamps).
  - `POST /api/import` re-ran cleanly (`offers_processed: 2979` = backup 1459 + live 1520 rows processed, all upserts), and a follow-up `GET /api/offers` still showed exactly 1521 rows — confirms idempotency (no duplicates from re-import).
  - `GET /` served the built SPA's `index.html` referencing the built JS/CSS bundle.
  - Started a second instance with `--plugin-file /tmp/does_not_exist.json`: server started fine (no crash), `POST /api/import` returned HTTP 400 with `{"detail":"Plugin file not found: ..."}`, `GET /api/offers` kept serving whatever was already in that DB.
  - Confirmed the real `data/market.db` was never touched (used `--db-path` overrides for all manual runs); it still has only the pre-existing `five_minute`/`collected_windows`/`suggestions` tables, no `ge_offers`.
  - Both background servers were killed after verification; temp DB/log files removed.
- Did not manually verify the in-flight visual distinction in an actual browser (no browser tooling available in this environment) — verified instead by confirming `BUYING`/`SELLING` states import correctly (unit test `test_in_flight_states_imported`) and reading the `App.jsx` rendering logic (`IN_FLIGHT_STATES` set drives both a CSS class and a badge span).

**Handoff notes for Phase 2**:
- `ge_offers` schema (SQLite, `WITHOUT ROWID`, PK `uuid`):
  `uuid TEXT PK, item_id INTEGER, item_name TEXT, is_buy INTEGER (0/1), price INTEGER, qty_filled INTEGER (cQIT), qty_total INTEGER (tQIT), slot INTEGER (nullable), state TEXT ('BOUGHT'|'SOLD'|'CANCELLED_BUY'|'CANCELLED_SELL'|'BUYING'|'SELLING'), completed_at_ms INTEGER (nullable, plugin's `t`), posted_at_ms INTEGER (nullable — absent for ~15% of real offers, plugin's `tradeStartedAt`), imported_at INTEGER (unix seconds, server-side import time, not from the plugin)`.
- Timestamps are stored as **epoch milliseconds** exactly as the plugin provides them (`completed_at_ms`, `posted_at_ms`), *not* converted to seconds — Phase 2/3/4 will need to divide by 1000 when comparing against the plan's second-based `start`/`end` query params, and Phase 4's day-bucketing needs to go through local-time conversion from ms.
- `posted_at_ms` (`tradeStartedAt`) is `None` for offers pre-dating some plugin version/session boundary (222 of 1520 in the real live file) — matching logic can't always rely on it; `completed_at_ms` (`t`) is present on every observed record including in-flight ones (it doubles as "last updated" for `BUYING`/`SELLING`).
- Quantity semantics for matching: `qty_filled` (`cQIT`) is the actually-filled quantity — for `CANCELLED_BUY`/`CANCELLED_SELL` this can be nonzero (partial fill before cancel) and per the plan should participate in FIFO matching at that filled quantity; `qty_total` (`tQIT`) is the originally requested total, not useful for P/L directly.
- `OfferStore.all_offers()` returns rows ordered by `COALESCE(completed_at_ms, posted_at_ms, 0) DESC` — Phase 2's matching layer will want its own query/ordering (probably ascending by completion time per item for FIFO) rather than reusing this method as-is; feel free to add new read methods to `OfferStore` alongside it.
- `flip/web.py`'s `create_app()` takes `db_path`/`live_path`/`backup_path` as explicit params (not a global `Config`) specifically so tests can point it at tmp paths; Phase 2 should follow the same pattern for any new endpoints rather than reaching for module-level state.
- No `Config` integration was done for the web app (it doesn't read `config.yaml`); `flip web` has its own CLI flags. If Phase 2+ wants config-file support for e.g. tax settings, that's new plumbing, not already there.
- Frontend has no router/build tooling beyond Vite defaults — no React Router, no state library. Phase 2's trade log can either extend `App.jsx` with local tab state or introduce routing; nothing is locked in.

---

## Phase 2: Flip matching + the trade log — opus — 2026-08-06

**Status**: complete

**What was built**:
- `flip/matching.py` — the read-time, never-stored matching layer. Public API:
  - `match_offers(offers, excluded_uuids=None) -> MatchResult` — normalizes the raw `OfferStore.all_offers()` rows into participating `Fill`s, then FIFO-pairs completed buy fills to LATER completed sell fills per `item_id`. Returns `MatchResult(lots, unmatched_buys, unmatched_sells)`. Pure function, no DB/IO.
  - `MatchedLot` — one FIFO slice: `item_id/name, qty, buy_price, sell_price, buy_posted_at_ms, buy_completed_at_ms, sell_completed_at_ms, buy_uuid, sell_uuid`, plus derived props `buy_cost`, `tax`, `sell_revenue_net`, `profit`, `standing_ms`, and `to_dict()`. Quantity splits across price boundaries are exact and qty-weighted (a single buy can span multiple sells and vice-versa; each slice carries its own buy/sell prices).
  - `Unmatched` — leftover buy or sell qty exposed for Phase 4/6 (personal purchases / collected-item sales). Not shown in the flip log.
  - `sell_tax_per_unit(price, item_name="")` — the GE tax primitive (see rules below).
  - `filter_lots_by_range(lots, start_ms, end_ms)` — Phase 3 hook; filters lots by `sell_completed_at_ms` (profit-recognition anchor).
  - `summarize(lots) -> {items: [...per-item groups with lots + per-item totals...], totals: {...grand...}}` — items sorted by profit desc.
- `flip/web.py` — added `GET /api/flips`. Runs `match_offers` over the FULL ledger (FIFO cost basis must see all history), then applies optional `item` filter (exact int id OR case-insensitive name substring) and returns `summarize(...)`. Already accepts `start`/`end` (epoch SECONDS) query params, converts to ms, and calls `filter_lots_by_range` — wired but reserved for Phase 3 (documented as such). Follows Phase 1's explicit-params pattern (no module state).
- `web/src/FlipLog.jsx` (new) — the trade log view: item-header rows (per-item name, lot count, qty, profit) that expand to show lots with all seven columns (buy price, sell price, qty, buy posted, sell completed, standing, P/L). Grand total banner (profit, lot count, tax paid). Item filter box → `?item=`. Standing time renders "unknown" when null.
- `web/src/App.jsx` — refactored into a two-tab SPA (Flip Log default + Raw Ledger, the Phase 1 view preserved verbatim as a `Ledger` component). Local `useState` tab toggle, no router. `web/src/App.css` — styles for tabs/filter/totals/expandable groups. Rebuilt with `npm run build` (dist committed-source only, gitignored).
- Tests: `tests/test_matching.py` (28 tests) + `tests/test_web_flips.py` (5 tests). Cover tax (floor, 5M cap, <50 exemption boundary, exempt-item list, non-exempt darts), the plan's exact 6@785150+3@787500 vs 3@825454+7@808500 split, cancels-with-fills participating / zero-fill & in-flight excluded, FIFO oldest-first, sell-only-matches-earlier-buys time gate, buy-only/sell-only → zero lots, sell-before-buy → unmatched, cross-contamination (buy 5 sell 8 → 5 flipped + 3 unmatched sells), `excluded_uuids` drop, standing-time None handling, and the API endpoint (grouping, seven columns, filters, reserved range param).

**GE tax rules implemented** (researched against OSRS Wiki, 2026-08; documented in `matching.py` docstring):
- 2% rate (post-2025-05-29; data is post-2%). Per unit sold at price `p`: `tax = 0 if p < 50 else min(floor(p*0.02), 5_000_000)`. Flooring AND the 5M cap are **per item (per unit)**, matching the wiki wording ("applies individually to each item sold", "capped at 5 million coins per item"). Lot tax = per-unit tax × qty.
- Fully-exempt items handled by name (`EXEMPT_ITEM_NAMES`): bonds, bronze/iron/steel arrows & darts, mind runes, cheap food, basic teleports/jewelry/tools. Note **Rune dart / Amethyst dart are NOT exempt** (only bronze/iron/steel darts) and **Fire rune is NOT exempt** (only mind runes) — but Fire rune trades at ~6 gp so its floored tax is 0 anyway.

**Deviations from plan**:
- None structural. The plan floated "per-item vs per-offer flooring" as open — I chose per-item (per-unit) flooring+cap per the wiki and empirical match (see below). Documented in code.
- Matching runs over full history even when a range is requested (only the resulting lots are range-filtered), because FIFO cost basis is order-dependent and must see pre-window buys. This is deliberate and is the correct anchor for Phase 3.

**Verified**:
- `uv run pytest` — full suite **142 passed** (33 new + 109 prior). (The one FastAPI `on_event` DeprecationWarning is pre-existing Phase 1 code.)
- `npm run build` succeeds (dist/index.html + hashed JS/CSS).
- Ran `uv run flip web --port 8231 --db-path /tmp/phase2_verify.db` against the REAL `~/.runelite/flipping/manysmolbear.json` (+ backup) in a throwaway db. `data/market.db` never touched (confirmed: still only `five_minute`/`collected_windows`/`suggestions`, no `ge_offers`). `GET /api/flips` → 747 lots, grand profit 23,662,319, tax 7,224,391; `?item=verac` narrows to one item; `GET /` serves the SPA (HTTP 200). Spot-checked a lot: sell 49999 → tax floor(999.98)=999 ✓.
- **Empirical reconciliation vs Flipping Utilities' own CSV `# Total profit` (CSV is a `-1w` window; my figures are over ALL imported JSON history — larger by construction):**

  | item | FU CSV (1w) | mine (ALL JSON) | reconciliation |
  |------|------------:|----------------:|----------------|
  | Fire rune | 50,000 | 50,000 (win-filtered) | **exact** — sells @6gp, tax floors to 0; validates arithmetic + <50 rule |
  | Mithril ore (last-week trade) | 91,000 | 91,000 (hand-traced) | **exact** — buy 13000@150, sell 13000@160, tax 13000×floor(160×.02)=39,000 → 91,000. Confirms per-item floored tax. |
  | Verac's armour set | 2,398,230 | 3,118,222 | larger: full JSON has more history; FU truncates cost-basis at the window edge, my FIFO carries earlier (cheaper) buys forward |
  | Wizard boots | 841,694 | 853,913 | close; window/methodology edge effects |
  | Rune dart | 790,657 | 345,715 | differs: FU pairs differently at window boundary; over full history my FIFO reuses different cost basis |
  | Amethyst dart | 495,300 | 1,778,925 | larger: far more full-history volume than the 1w window |
  | Dragonstone bolts (e) | 288,297 | 790,646 | larger: full-history volume |
  | Mithril ore (all) | 91,000 | 352,703 | larger: full history (last-week slice alone = 91,000 exact, above) |

  **Key discovery that validates the tax math**: FU's CSV "price" column for SELL rows is the *post-tax net* per-unit price (e.g. CSV shows Mithril sell 157 where the JSON `p`=160; 160−floor(160×.02)=160−3=157). This independently confirms my 2% floored-per-unit tax. The remaining per-item differences are legitimately explained by (a) the CSV's 1-week window vs the JSON's full history, and (b) FU's own matching truncating cost basis at the window boundary while my FIFO uses true full-history cost basis. I could reproduce FU's exact figures only for isolated single-round-trip items (Fire rune, the last-week Mithril trade) — expected, since those have no cross-window cost-basis ambiguity.

**Handoff notes for Phase 3 (date ranges) and beyond**:
- **Where lot timestamps live / units**: all lot times are epoch **MILLISECONDS** (inherited from `ge_offers`, unconverted): `buy_posted_at_ms`, `buy_completed_at_ms`, `sell_completed_at_ms`, and `standing_ms` (a duration). The API's `start`/`end` params are epoch **SECONDS** (per plan) — `web.py` already multiplies by 1000 before calling `filter_lots_by_range`. Phase 3 just needs to surface the UI control and pass the params through; the endpoint plumbing is done.
- **How to range-filter correctly**: do NOT restrict `match_offers`' input to the window — that would corrupt FIFO cost basis (a lot sold in-window may have been bought before it). Always match over full history, then `filter_lots_by_range(result.lots, start_ms, end_ms)`. The anchor is `sell_completed_at_ms` (profit recognition), consistent with the plan's Phase 3 note.
- **Phase 6 overrides**: `match_offers(offers, excluded_uuids=...)` already drops any uuid in the set before matching and re-flows FIFO deterministically. Phase 6 loads `flip_overrides` and passes the `not_flip` uuids here; forced offers stay in. Tested (`TestExcludedUuids`).
- **Phase 4 timeseries**: `MatchResult.unmatched_buys` / `unmatched_sells` are the non-flip spend/income sources (each an `Unmatched` with price, qty, completed/posted ms). Flip profit series = sum of `MatchedLot.profit` bucketed by `sell_completed_at_ms` local day; it sums exactly to the log's grand total over the same range (both derive from the same lots).
- **Phase 5 top-items**: aggregate `summarize(lots)["items"]` — each group already carries `qty`, `profit`, `buy_cost`, `tax`. ROI = profit/buy_cost, profit-per-unit = profit/qty.
- **Tax knob**: `TAX_RATE`, `TAX_CAP_PER_ITEM`, `TAX_MIN_PRICE`, `EXEMPT_ITEM_NAMES` are module constants in `matching.py` if a future phase wants historical (1%) tax or config-driven rates. No config wiring done (out of scope).

## Code review fixes (post-Phase 2) — opus — 2026-08-06

Fixed all 10 CONFIRMED findings from the high-effort review. Full suite green
(158 passed), frontend rebuilt, both empirical P/L anchors re-verified.

1. **Unified GE tax (was duplicated & disagreeing).** Removed the name-keyed
   `TAX_RATE`/`TAX_CAP_PER_ITEM`/`TAX_MIN_PRICE`/`EXEMPT_ITEM_NAMES`/
   `sell_tax_per_unit` reimplementation from `matching.py`. The single tax
   arithmetic is now `flip/model.py::ge_tax` (config-knob driven). Added
   `flip/tax.py` as the one documented home of the rule set + the wiki-researched
   exemptions, now **id-keyed** (`EXEMPT_ITEMS` id→name, `DEFAULT_EXEMPT_IDS`);
   names resolved to ids from the ledger where present, else canonical OSRS ids
   (annotated `# not in local data`, name kept as fallback). Extended
   `Config.tax_exempt_item_ids` default to `DEFAULT_EXEMPT_IDS` (was just
   `[13190]`), so the suggestion engine and web P/L agree. `matching.py` now has
   a config-driven `TaxRules` wrapper (`from_config`, `per_unit`) threaded through
   `match_offers(..., tax_rules=)` and stored on each `MatchedLot`; `web.py` builds
   it via `TaxRules.from_config(cfg)`. `sell_tax_per_unit(price, item_id=-1)` kept
   as a thin wrapper. Verified: Fire rune lot tax=0, Mithril isolated round-trip
   profit=91,000, bond(13190)/mind rune(558) exempt by id. Tests:
   `TestTaxThreading`, updated `TestSellTax` to ids.
2. **Refresh now re-fetches the flip log.** `App.jsx` holds a `refreshToken`
   counter bumped after a successful import; `FlipLog` accepts the prop and adds
   it to its load `useEffect` deps. (Previously passed `refreshing`, a bool that
   toggled back to false and never re-fetched.)
3. **Malformed offer no longer crashes import.** `parse_plugin_json` now
   `offer.get("uuid")` and skips entries with no uuid (can't be upserted; uuid is
   the PK) instead of `offer["uuid"]` KeyError. Tests:
   `test_offer_missing_uuid_is_skipped`, `test_import_tolerates_missing_uuid`.
4. **`flip web` honors config.** Added `-c/--config` (loads `Config` via
   `_config`, consistent with run/collect/grade); `--db-path` is now optional and
   overrides `cfg.db_path` when given. Config also feeds the tax rules. Verified
   via `web --help`.
5. **README Web UI section.** Added between the tuning and Tests sections:
   `npm install && npm run build` in `web/`, then `uv run flip web` (+ `-c`,
   `--db-path`), noting `web/dist` is gitignored and the missing-build 500.
6. **Unknown-completion fills excluded from matching.** Fills with
   `completed_at_ms is None` can't honor "sell matches earlier buys", so they're
   surfaced directly as `Unmatched` with `reason="unknown_completion"` (new
   `reason` field on `Unmatched`) and never enter FIFO. `_sort_key` simplified
   (no more `inf` for completion). Tests: `TestUnknownCompletion`.
7. **Range filter simplified.** Since matched lots now always have a known
   sell-completion time (finding 6), single-bound range filtering can't silently
   drop a lot. Consolidated into `filter_lots` (see finding 10);
   `filter_lots_by_range` kept as a back-compat shim. Test:
   `test_range_with_single_bound`.
8. **Whitespace-only item filter fixed.** Filtering now strips first; empty-
   after-strip means no filter (not "match-all via empty substring"). Lives in
   `_lot_matches_item` inside `filter_lots`. Tests: `test_whitespace_only_item_is_no_filter`,
   `test_flips_whitespace_item_returns_all`.
9. **Shared formatting helpers.** Extracted `web/src/format.jsx`
   (`fmtGp`/`fmtProfit`/`fmtTime`/`fmtStanding`); both `App.jsx` and `FlipLog.jsx`
   import from it (removed verbatim duplicates). `.jsx` because `fmtProfit`
   returns JSX.
10. **One filter helper.** `filter_lots(lots, item=None, start_ms=None,
    end_ms=None)` in `matching.py` now owns both item and range filtering; the
    `/api/flips` handler is a thin call. Tests: `TestFilterLots`.

**Verification.** `uv run pytest` → 158 passed. `cd web && npm run build` → ok;
`npm run lint` (oxlint) clean. Empirical anchors re-checked via a scratch DB
import of `~/.runelite/flipping/manysmolbear.json` (never touching
`data/market.db`): Fire rune lot tax=0 (price<50 rule), Mithril isolated
13000@150→13000@160 round-trip profit=91,000 (tax 3/unit × 13000 = 39,000). Not
committed to git.

---

## Phase 3: Global filters — sonnet — 2026-08-06

**Status**: complete

**What was built**:
- `flip/web.py` — no new backend logic needed: `GET /api/flips`'s `start`/
  `end`/`item` params were already fully wired through `matching.filter_lots`
  by Phase 2's code-review pass (finding 10). Only changed the two `Query(...)`
  docstrings, which still said "reserved for Phase 3" — now describe the
  actual inclusive-bound behavior on sell-completion time.
- `web/src/filters.js` (new) — pure functions owning the URL <-> filter-state
  contract: `readFilters(search)`, `writeFilters(filters, {replace})`,
  `resolveRange(filters, now)`. URL scheme: `?range=7d` / `?range=30d` (preset,
  recomputed relative to "now" on every read/render, so a bookmarked "7d" link
  always means "last 7 days from whenever opened", not a frozen window),
  `?range=all` or absent `range` (no bound), or `?start=<epoch_s>&end=<epoch_s>`
  for a custom range (either bound optional) with no `range` param. `&item=`
  is orthogonal and always preserved. No router library — reads/writes
  `location.search` directly via `URLSearchParams` + `history.pushState`.
- `web/src/FilterBar.jsx` (new; named to avoid a case-insensitive filesystem
  collision with `filters.js` — `Filters.jsx` and `filters.js` resolve to the
  same path on macOS/HFS+ and broke the Vite build) — the global control:
  7d/30d/All preset buttons plus custom `datetime-local` start/end inputs
  (local time, converted to/from epoch seconds) with an Apply button, and an
  item text input with a `<datalist>` (searchable/autocomplete select, native
  HTML — no new dependency) populated from `itemOptions`.
- `web/src/App.jsx` — now owns the single source of truth: `filters` state
  initialized from `readFilters()`, written back via `writeFilters()` on every
  change, and re-read on `popstate` (browser back/forward). Derives concrete
  `range = resolveRange(filters)` (epoch-second bounds) passed to both
  `FlipLog` and the raw `Ledger`. `itemOptions` is derived client-side from
  the already-fetched `/api/offers` response (distinct item names) — no new
  endpoint. Renders `<FilterBar>` above the tabs so it scopes both views.
- `web/src/FlipLog.jsx` — no longer owns item-filter state independently;
  takes `range`/`item`/`onItemChange` as props from `App`. Its own text input
  is now a local draft (`itemInput`) that calls `onItemChange` on submit (so
  typing doesn't fight the URL-synced global item filter, but submitting
  updates it) and resyncs from the `item` prop on external changes (e.g. the
  FilterBar's own item input or Clear). Builds the `/api/flips` query string
  from `item` + `range.start`/`range.end` (epoch seconds, passed straight
  through — no ms conversion needed client-side). Empty-result rendering
  changed from a single "No matched flips." message to "No matched flips in
  this range." and the grand-total banner is now only rendered when there are
  items (previously always rendered, showing "0" awkwardly for empty results).
- `web/src/App.jsx`'s `Ledger` component — added **client-side** range
  filtering (see Deviations below): filters offers by
  `completed_at_ms ?? posted_at_ms` (falls back to posted time for in-flight
  offers with no completion yet; offers with neither are kept rather than
  silently dropped) against `range.start`/`range.end` (converted ms->s for
  comparison). Empty-after-filter renders "No offers in this range." instead
  of the table. The item filter does NOT apply to the ledger (per plan: "item
  filter... applying to the trade log only").
- `web/src/App.css` — new `.filters`/`.filter-group`/`.filter-label`/
  `.range-presets`/`.preset`/`.preset.active`/`.custom-range` rules for the
  FilterBar, following the existing `.tab`/`.tab.active` visual pattern.
- `tests/test_web_flips.py` — added `test_flips_start_end_seconds_converted_to_ms`,
  `test_flips_start_boundary_is_inclusive`, `test_flips_end_boundary_is_inclusive`,
  `test_flips_range_combined_with_item_filter`,
  `test_flips_empty_range_returns_empty_not_error` (5 new tests). These
  exercise the existing `filter_lots` wiring end-to-end through the API,
  confirming: seconds->ms conversion at the boundary, inclusive start/end
  bounds against the fixture's known sell-completion timestamps (2000ms and
  3000ms), range+item combined, and an empty-but-valid range returning
  `{"items": [], "totals": {"profit": 0, ...}}` with HTTP 200 rather than an
  error. Total suite: 163 passed (158 prior + 5 new).

**Deviations from plan**:
- **Raw ledger range filtering is client-side**, not a new `/api/offers` query
  param. The plan explicitly left this choice open ("your call — pick the
  simpler consistent one and note it in the log"). Chose client-side because:
  the ledger is already fetched in full on load/refresh (Phase 1 design,
  unchanged), it's the debug view (not performance-sensitive at ~1500 rows),
  and it avoids adding a second range-filtering code path on the backend for
  a view whose "correct" time anchor (`completed_at_ms ?? posted_at_ms`) is
  fuzzier than the flip log's well-defined sell-completion anchor. If the
  ledger ever needs server-side filtering (e.g. much larger histories), the
  natural extension is a `start`/`end` param on `GET /api/offers` mirroring
  `/api/flips`'s convention.
- **Item filter's searchable select uses a native `<input list=... >` +
  `<datalist>`** rather than a custom dropdown component or a new library.
  Satisfies "searchable select populated from items present in the current
  range" with zero new dependencies, consistent with the project's
  no-router/no-state-library stance from Phase 1. One nuance: `itemOptions` is
  derived from the full raw ledger (all items ever seen), not strictly
  "items present in the current range" as the plan's literal wording
  suggests — re-deriving it per-range would require either a new endpoint or
  refetching `/api/flips` with no item filter just to harvest names, both of
  which seemed like overkill for an autocomplete list. The typed filter text
  still combines correctly with the range server-side regardless of which
  names are offered as suggestions, so behavior is correct even though the
  suggestion list can include items with zero lots in the active range.
- **Preset ranges recompute "now" on every render/read**, not frozen at
  selection time. This means a bookmarked `?range=7d` URL always shows "the
  last 7 days as of whenever it's opened" rather than a fixed historical
  window — judged more useful than a frozen preset and consistent with how
  "Last 7 days" typically behaves in other tools. Custom ranges (`start`/
  `end` explicit) are, by contrast, frozen exactly as entered.
- Renamed the planned `Filters.jsx` component to `FilterBar.jsx` mid-build:
  it and `filters.js` collided on the case-insensitive default macOS
  filesystem, which Vite/rollup resolved inconsistently (picked up `.js` for
  a `.jsx`-only import), breaking `npm run build` with a `MISSING_EXPORT`
  error. Purely a naming fix, no behavior change.

**Verified**:
- `uv run pytest` — full suite **163 passed** (158 prior + 5 new).
- `cd web && npm run lint` (oxlint) — clean. `npm run build` — succeeds
  (`dist/index.html` + hashed JS/CSS, ~200KB JS gzipped to ~63KB).
- Ran `uv run flip web --port 8319 --db-path <scratch>` against the REAL
  `~/.runelite/flipping/manysmolbear.json` (+ backup) in a throwaway db
  (confirmed `data/market.db` untouched afterward — still only
  `five_minute`/`collected_windows`/`suggestions` tables). Curled:
  - `GET /api/flips` (no range): 82 items, profit 23,662,319, 747 lots —
    exact match to Phase 2's reported all-history figures (sanity check that
    nothing in the docstring-only change altered behavior).
  - `?start=<7d ago>`: 24 items, profit 8,999,209, 199 lots.
  - `?start=<30d ago>`: 76 items, profit 22,836,485, 668 lots.
  - Monotonic shrink confirmed: 7d ⊆ 30d ⊆ all-time on both item count and
    lot count, as expected for a range narrowing on a fixed history.
  - `?start=<now+1_000_000>` (a range with zero possible matches): returned
    `{"items": [], "totals": {"profit": 0, "lot_count": 0, ...}}` with HTTP
    200 — confirmed the empty-range-is-not-an-error acceptance criterion at
    the API level.
  - `?start=<30d ago>&item=verac`: narrowed to exactly `["Verac's armour
    set"]`, profit 3,118,222 (matches Phase 2's all-history Verac's figure
    minus older-than-30d lots) — combined filter sanity check.
  - `GET /` served the built SPA (HTTP 200); `GET /api/offers` returned 1521
    rows unchanged.
- **Not independently verified in an actual browser** (no browser tooling in
  this environment, same constraint noted in Phase 1/2's logs): the
  `datetime-local` custom-range round trip (local time -> epoch seconds ->
  `history.pushState` -> `readFilters` on reload), the `popstate` listener
  firing correctly on back/forward, and the `<datalist>` autocomplete
  rendering are verified by code review and the passing lint/build, not by
  clicking through the UI. The API-level behavior they depend on (start/end/
  item plumbing) is verified per above.

**Handoff notes for Phase 4 (profit graph)**:
- **How to consume the global range**: `App.jsx` holds `filters` (URL-shaped:
  `{range, start, end, item}`) and derives `range = resolveRange(filters)`
  (concrete `{start, end}` in epoch SECONDS, or `null`/`null` for "all") via
  `web/src/filters.js`. Phase 4's graph component should be rendered as a
  sibling of `FlipLog`/`Ledger` inside `App.jsx` and receive the same `range`
  object as a prop — do not re-derive it independently, and do not read
  `location.search` directly from the graph component; go through the props
  App already threads down, so there's one source of truth. If the graph
  needs its own tab, add it to the `tab` state's option set the same way
  `ledger` was added in Phase 1/2.
- **`GET /api/timeseries` should accept the same `start`/`end` epoch-seconds
  convention** as `/api/flips` (already established) — no new convention
  needed. Do NOT add an `item` param to timeseries; per the plan and
  architectural decisions, the item filter is trade-log-only, and the global
  range is the only thing that scopes the graph.
- **`filters.js` exports are reusable as-is**: `resolveRange(filters, now)`
  takes an optional `now` (defaults to `Date.now()`) specifically so it's
  testable and so any future series/graph code computing bucket boundaries
  can reuse the identical "resolve preset to concrete seconds" logic rather
  than reimplementing the 7d/30d arithmetic.
- **URL param scheme is stable and additive**: `range`/`start`/`end`/`item`
  are already claimed. Phase 4 should NOT need new URL params for the graph
  itself (toggles for flip/non-flip series, daily/cumulative mode) unless
  those also need to be shareable/bookmarkable — if so, prefix new params
  distinctly (e.g. `graphMode=cumulative`) to avoid ever colliding with the
  range/item scheme, and extend `readFilters`/`writeFilters` rather than
  parsing `location.search` separately elsewhere.
- **Empty-range UX pattern to reuse**: both `FlipLog` ("No matched flips in
  this range.") and `Ledger` ("No offers in this range.") now render a plain
  message instead of an empty table/error when the filtered result set is
  empty. The graph should follow the same pattern (e.g. "No activity in this
  range." instead of an empty/broken chart) per the plan's Phase 4 note that
  "days with no activity plot as zero, not gaps" — that's about bucketing
  within an otherwise non-empty range; a genuinely empty range (e.g. all
  activity is outside it) should still hit this same empty-state message
  rather than rendering a chart with all-zero buckets.
- **Item options / `itemOptions`** in `App.jsx` are derived from the full
  offer ledger (`offers.map(o => o.item_name)`), not range-scoped — noted as
  a deviation above. If a future phase wants a true "items present in the
  current range" list (e.g. for a per-item breakdown in the graph or top
  earners), it should derive from `/api/flips`' own (range-filtered)
  response rather than reusing `itemOptions` as-is.

---

## Phase 4: Profit graph — sonnet — 2026-08-06

**Status**: complete

**What was built**:
- `flip/matching.py` — `build_timeseries(lots, unmatched_buys, unmatched_sells,
  start_ms=None, end_ms=None, tax_rules=DEFAULT_TAX_RULES) -> dict`. Pure
  function, reuses the matching layer's own outputs (no re-derivation of tax
  or pairing):
  - `flip_profit` per day = sum of `MatchedLot.profit` (already net of tax),
    bucketed by `sell_completed_at_ms` — same anchor `filter_lots`/`/api/flips`
    use, so the two are guaranteed consistent by construction (both walk the
    same `lots` list with the same field).
  - `non_flip_income` per day = sum of unmatched-sell revenue net of tax
    (`price*qty - tax_rules.per_unit(price, item_id)*qty`), bucketed by
    `completed_at_ms`.
  - `non_flip_spend` per day = sum of unmatched-buy cost (`price*qty`,
    untaxed — GE tax only applies to sells), bucketed by `completed_at_ms`.
  - Day bucketing is **local calendar day** via a new `_local_day_key(ms)`
    helper (`datetime.fromtimestamp(ms/1000).strftime("%Y-%m-%d")`) —
    `fromtimestamp` (no explicit tz) converts to whatever timezone the
    `flip web` server process is running in. Documented in the function's
    docstring and here: **"local" means the machine running the server**,
    not the browser's timezone and not UTC. For this project (single-user
    localhost tool where the server and the browser are the same machine)
    those coincide in practice.
  - `_daterange_keys(start_ms, end_ms)` zero-fills every local day from
    `start_ms`'s day to `end_ms`'s day inclusive (via `timedelta(days=1)`
    increments, safe across DST) — only invoked when BOTH bounds are given
    and `start_ms <= end_ms`; with an open/missing bound or an inverted
    range the day list is just the sorted keys that actually have data (an
    unbounded "zero-fill" is undefined — there's no fixed end to fill to).
  - **Unmatched fills with unknown completion time** (`reason ==
    "unknown_completion"`, see Phase 2's code-review finding 6) can't be
    placed in any day bucket. Decision (per this phase's task description,
    "decide and document their handling"): they are **excluded from the day
    series** but their total is surfaced separately as top-level
    `unrecognized_income`/`unrecognized_spend` fields on the response, so the
    money is never silently dropped — just not plotted on a specific day. In
    practice every observed real record has a completion timestamp (Phase
    2's log note), so this path is empirically dead code today but kept as a
    defensive, documented policy. The frontend shows a small note below the
    chart when either is nonzero.
  - Response shape: `{"days": [{"date": "YYYY-MM-DD", "flip_profit": int,
    "non_flip_income": int, "non_flip_spend": int}, ...], "unrecognized_income":
    int, "unrecognized_spend": int}`.
- `flip/web.py` — `GET /api/timeseries?start=&end=` (epoch SECONDS, same
  convention as `/api/flips`, converted to ms before calling
  `build_timeseries`). Deliberately **no `item` param** per the plan's
  Architectural decisions (item filter is trade-log-only; the global range is
  the only thing scoping the graph). Runs `match_offers` over the full ledger
  (same as `/api/flips` — FIFO cost basis needs full history) and passes
  `result.lots`/`result.unmatched_buys`/`result.unmatched_sells` straight into
  `build_timeseries` with the same `tax_rules` instance `/api/flips` uses (so
  a config-driven tax-rate change affects both endpoints identically).
- `web/src/Graph.jsx` (new) — the Graph tab. Fetches `/api/timeseries` on
  `range`/`refreshToken` change (mirrors `FlipLog`'s fetch pattern). Renders:
  - A **hand-rolled SVG line chart** (`LineChart` inner component) — no
    charting library dependency. See "Chart library choice" below.
  - Three independently toggleable series via checkboxes (flip profit,
    non-flip income, non-flip spend), each with a colored legend swatch.
  - A **daily / cumulative** mode switch (running sum per series when
    cumulative, following the existing `.preset`/`.preset.active` button
    styling from `FilterBar`).
  - Y-axis gridlines + labels (using `fmtGp`), an emphasized zero-line (chart
    autoscales to include 0 so profit/loss are visually anchored), x-axis
    date labels (using the new `fmtDate` from `format.jsx`, capped at ~10
    labels regardless of day count to stay readable over `all`-range spans),
    and per-point `<title>` tooltips (native SVG hover tooltip, zero JS
    dependency) showing the exact day + value.
  - Empty-range state: `days.length === 0` renders `"No activity in this
    range."`, following the established pattern from `FlipLog`/`Ledger`
    (Phase 3's handoff note).
  - A small note below the chart surfacing `unrecognized_income`/
    `unrecognized_spend` when nonzero (see the unknown-completion handling
    above) — visible but non-intrusive, doesn't block the chart.
- `web/src/format.jsx` — added `fmtDate(dateStr)`, parsing a bare
  `"YYYY-MM-DD"` bucket key into y/m/d components and constructing `new
  Date(y, m-1, d)` explicitly (NOT `new Date(dateStr)`, which parses bare
  ISO date strings as UTC midnight and can display the wrong day depending on
  the viewer's timezone offset) before calling `toLocaleDateString`.
- `web/src/App.jsx` — added a third tab, "Graph", alongside "Flip Log" and
  "Raw Ledger", following the exact same `tab === '...'` conditional-render
  pattern Phase 1/2 established. `<Graph refreshToken={refreshToken}
  range={range} />` — receives the same `range` prop `FlipLog` gets (derived
  once in `App` via `resolveRange(filters)`), per Phase 3's handoff note: no
  new URL params were needed, and the graph does not read `location.search`
  itself.
- `web/src/App.css` — added `.graph-controls`, `.graph-legend`,
  `.legend-item`/`.legend-swatch`, `.graph-mode`, `.graph-svg`, `.grid-line`,
  `.zero-line`, `.axis-label` rules for the new chart. `.graph-mode` reuses
  the existing `.preset`/`.preset.active` classes rather than introducing new
  toggle styling.
- Tests:
  - `tests/test_matching.py` — new `TestBuildTimeseries` class (7 tests):
    flip-series-sums-to-lot-profit (mirrors the API-level consistency test
    below at the pure-function level), the 23:59-vs-00:01 local-day boundary
    test (two sells 2 minutes apart straddling local midnight land in
    different day buckets), zero-fill of inactive days within a bounded
    range (asserts the exact zero-object shape for gap days, not just a
    truthy zero), non-flip income/spend computed separately from flip profit
    on the same day (with hand-verified tax arithmetic), unknown-completion
    fills excluded from `days` but surfaced via
    `unrecognized_income`/`unrecognized_spend`, empty-input handling, and
    range filtering excluding out-of-bound activity while keeping in-bound
    days. Added a `_local_ms(y, mo, d, h, mi, s)` fixture helper that builds
    epoch-ms from an explicit LOCAL datetime (mirrors `_local_day_key`'s own
    conversion) so these tests are not tied to the CI runner's timezone.
  - `tests/test_web_flips.py` — 5 new tests: **the required flip-series ==
    flips-total consistency test**, both unbounded
    (`test_timeseries_flip_series_equals_flips_total`) and range-bounded
    (`test_timeseries_flip_series_equals_flips_total_ranged`, using the
    shared fixture's known 2000ms/3000ms sell-completion timestamps); a
    response-shape test asserting the exact key set per day; an
    empty-vs-degenerate-range test (`start=0&end=0` is a valid one-day
    bounded range that zero-fills to a single zero day — not the same as
    "empty"; `start=100&end=0`, an inverted/impossible range, correctly
    yields `days: []`); and a smoke test confirming an `item` query param is
    silently ignored (no `item` filtering on this endpoint, matches the
    plan).
  - Full suite: **175 passed** (163 prior + 12 new: 7 in `test_matching.py`,
    5 in `test_web_flips.py`).

**Chart library choice**: hand-rolled SVG, no new npm dependency. Rationale:
the data volume is small (at most a few hundred daily points even for an
`all`-time range spanning months), the visual requirement is a straightforward
multi-series line chart with toggles and a mode switch — nothing needing
pan/zoom/streaming/large-N performance that would justify uPlot's or Chart.js's
weight — and the project has deliberately stayed dependency-light throughout
(no router, no state library, native `<datalist>` over a picker component in
Phase 3). A ~150-line `<svg>` component keeps the built bundle small (see
Verified below) and keeps the whole rendering pipeline (scale math, gridlines,
tooltips via native `<title>`) auditable in one file rather than behind a
library API.

**Deviations from plan**:
- None structural. The plan explicitly left the unknown-completion handling
  and the chart-library choice open for this phase to decide and document —
  both are covered above.
- The response includes two extra top-level fields
  (`unrecognized_income`/`unrecognized_spend`) beyond the plan's literal "per-
  day values for three series" — added specifically to make the
  unknown-completion policy auditable (money is visible somewhere, even when
  it can't be placed in a day bucket) rather than silently dropped. This is
  additive and doesn't change the three-series-per-day shape the plan
  describes.

**Verified**:
- `uv run pytest` — full suite **175 passed** (163 prior + 12 new). No
  regressions in any prior phase's tests.
- `cd web && npm run lint` (oxlint) — clean. `npm run build` — succeeds
  (`dist/index.html` + hashed JS/CSS, bundle 203.53 kB / gzip 63.94 kB — only
  ~3.5 kB gzipped larger than Phase 3's build, consistent with "no new
  dependency").
- Ran `uv run flip web --port 8419 --db-path <scratch>` against the REAL
  `~/.runelite/flipping/manysmolbear.json` (+ backup) in a throwaway db
  (confirmed via `md5` before/after that `data/market.db` was untouched).
  Curled and cross-checked against `/api/flips` for the same params:
  - Unbounded: `/api/flips` totals.profit = 23,662,319; `/api/timeseries`
    series sum (36 days) = 23,662,319 — **exact match**.
  - `?start=<7d ago>`: `/api/flips` totals.profit = 8,999,209;
    `/api/timeseries` series sum (8 days) = 8,999,209 — **exact match**.
  - `?start=<30d ago>`: `/api/flips` totals.profit = 22,836,485;
    `/api/timeseries` series sum (31 days) = 22,836,485 — **exact match**.
  - `unrecognized_income`/`unrecognized_spend` were both 0 against the real
    data (confirms Phase 2's note that every observed record has a
    completion timestamp — the unknown-completion path is real but
    empirically unexercised).
  - Manually inspected all 36 days of real output: no negative-day
    surprises (`non_flip_spend`/`non_flip_income` are always >= 0 by
    construction — they sum non-negative `price*qty` terms; `flip_profit`
    can legitimately go negative for a lot but summed real-data days here
    were all positive), no gaps (36 consecutive calendar dates,
    2026-07-02..2026-08-06), day totals plausible relative to lot/offer
    volume (some `non_flip_income` days in the millions, consistent with
    large collected-item sales visible in the raw ledger).
  - Degenerate-range check: `?start=100&end=0` (start after end) → `{"days":
    [], "unrecognized_income": 0, "unrecognized_spend": 0}`, no error.
  - `GET /` served the built SPA (HTTP 200).
  - Server process confirmed killed after verification; scratch db removed.
- **Not independently verified in an actual browser** (no browser tooling in
  this environment, same constraint as every prior phase's log): the SVG
  chart's visual rendering (line paths, gridline alignment, tooltip hover,
  checkbox toggling re-rendering the chart, daily/cumulative switch
  recomputing running sums correctly on screen) is verified by code review,
  the passing lint/build, and the underlying data being correct (verified via
  curl above) — not by viewing it. The polyline/gridline/tick math was
  hand-traced against the `days` array shape for a couple of scratch
  examples but not screenshotted.

**Handoff notes for Phase 5 (top earners)**:
- **Aggregation helpers to reuse**: Phase 5's `/api/top-items` should follow
  the exact same shape as this phase and Phase 2 — call `match_offers` once
  over the full ledger with the shared `tax_rules` instance, then run a pure
  aggregation function (like `build_timeseries` here, or `summarize` from
  Phase 2) over `result.lots`. **`summarize(lots)` already computes
  per-item `qty`, `profit`, `buy_cost`, `tax`** (grouped, sorted by profit
  desc) — Phase 5 likely wants a thin wrapper/variant of `summarize` (or a
  new `rank_items(lots, sort_by=...)` alongside it in `matching.py`) rather
  than a new independent aggregation, since ROI = `profit/buy_cost` and
  profit-per-unit = `profit/qty` are one-line derivations from fields
  `summarize` already produces per item. Apply `filter_lots(lots,
  start_ms=..., end_ms=...)` (no `item` filter, since top-items is
  unfiltered-by-item by definition) before aggregating, exactly like this
  phase's `/api/timeseries` does — same full-history-match /
  filter-the-output split.
- **`GET /api/top-items` should take the same `start`/`end` epoch-seconds
  convention**, no `item` param (same reasoning as `/api/timeseries`: the
  item filter is trade-log-only per the plan's Architectural decisions).
- **Do not re-derive tax**: every `MatchedLot` already carries `.tax` and
  `.profit` (net of tax) as computed properties threaded through the shared
  `TaxRules` instance — Phase 5 should sum/read those fields directly, never
  recompute `sell_tax_per_unit` independently, to guarantee consistency with
  `/api/flips` and `/api/timeseries` (the same discipline this phase followed
  for the flip-profit series).
- **Low-volume ROI distortion** (an explicit Phase 5 acceptance criterion):
  `summarize`'s per-item groups already carry `len(g["lots"])` (lot count)
  and `qty` for free — a "minimum flips" threshold or tie-break can be built
  directly from those without new data.
- **No new URL params needed** for a static top-items table (unlike Graph's
  toggles/mode, which are local component state, not URL-synced, per Phase
  3's guidance that only genuinely shareable state needs URL params) — but if
  Phase 5 adds a sort-column control that should be bookmarkable, follow
  Phase 4's precedent here (Graph's mode/visibility are intentionally
  ephemeral local state, not written to the URL, since they're view
  preferences rather than "what data am I looking at") and decide explicitly
  rather than defaulting either way.
- **`fmtDate(dateStr)` in `format.jsx`** is available if Phase 5 or any
  future phase needs to render a bare `YYYY-MM-DD` bucket key — use it rather
  than `new Date(dateStr)` directly (see the UTC-parsing pitfall documented
  in this phase's "What was built" above).

---

## Phase 5: Top earners — sonnet — 2026-08-06

**Status**: complete

**What was built**:
- `flip/matching.py` — two additions, both thin wrappers over the existing
  `summarize(lots)` (no parallel aggregator, per Phase 4's handoff note):
  - `summarize` now also stamps `lot_count` (== `len(g["lots"])`) onto each
    per-item group and reuses it for the grand total, so callers no longer
    need to recompute it from `len(lots)` themselves.
  - `rank_items(lots) -> list[dict]` calls `summarize(lots)["items"]` and adds
    two derived ratios per item: `roi = profit / buy_cost` and
    `profit_per_unit = profit / qty`. Both are zero-guarded: `buy_cost == 0`
    (a lot bought at price 0 — degenerate but not impossible with the real
    data model) yields `roi = None`, never a `ZeroDivisionError` or a
    misleading `0`/`inf`; `qty` is guarded symmetrically for defensiveness
    even though a lot can't exist with `qty == 0` by construction. Drops the
    bulky per-lot `lots` list from each row (top-items is an aggregate view,
    not the trade log) and returns items in `summarize`'s default
    profit-descending order — sorting/tie-breaking beyond that is a
    presentation concern left to the frontend.
- `flip/web.py` — `GET /api/top-items?start=&end=` (same epoch-SECONDS
  convention as `/api/flips`/`/api/timeseries`, deliberately no `item` param
  — this view IS the per-item breakdown). Follows the exact same
  match-full-history-then-filter-the-output split as `/api/flips` and
  `/api/timeseries`: `match_offers` runs over the complete ledger (FIFO cost
  basis needs full history), `filter_lots(result.lots, start_ms=, end_ms=)`
  scopes to the range (no `item` filter passed), then `rank_items(lots)`
  aggregates. Response: `{"items": [...]}`, each row carrying `item_id`,
  `item_name`, `qty`, `profit`, `buy_cost`, `tax`, `lot_count`, `roi`,
  `profit_per_unit`.
- `web/src/TopEarners.jsx` (new) — the Top Earners tab. Fetches
  `/api/top-items` on `range`/`refreshToken` change (mirrors
  `FlipLog`/`Graph`'s fetch pattern exactly). Renders a table with six
  sortable columns (item, total profit, ROI, profit/unit, units, flips);
  clicking a header sorts by that column, clicking the active column again
  toggles asc/desc (numeric columns default to descending on first click,
  item name defaults to ascending — whichever reads naturally). Nulls (a
  zero-buy-cost item's `roi`) always sort last regardless of direction so
  they never masquerade as best/worst. **Low-volume guard** (the plan's
  explicit acceptance criterion): rows with `lot_count < 5`
  (`MIN_LOTS_FOR_RELIABLE_RATIO`) get a dimmed row (`opacity: 0.55`) and a
  "low volume" badge next to the item name — visible and still sortable, not
  hidden or excluded, so the operator can judge for themselves; a caption
  above the table documents the threshold and the rationale. **Default sort
  is total profit**, not ROI, as the second half of the guard (documented
  inline in the component and in the caption) — a single 2-gp flip with
  1000% ROI can't dominate the view on load. Uses `fmtProfit`/`fmtGp` from
  `format.jsx` (no re-implementation) plus a new `fmtPercent` helper (see
  below). Empty range renders the same established `<p>` empty-state pattern
  as `FlipLog`/`Graph`/`Ledger` ("No matched flips in this range.").
- `web/src/format.jsx` — added `fmtPercent(v)`: renders a ratio as a signed
  percentage with color (reusing the `.pos`/`.neg` classes `fmtProfit`
  already established), or `-` for `null` (never `0%`/`Infinity%`, which
  would misreport a zero-buy-cost item as "no profit" or crash the sort).
- `web/src/App.jsx` — added a fourth tab, "Top Earners", between "Graph" and
  "Raw Ledger", following the exact same `tab === '...'` conditional-render
  pattern every prior phase used. `<TopEarners refreshToken={refreshToken}
  range={range} />` receives the same `range` prop `FlipLog`/`Graph` get
  (derived once in `App` via `resolveRange(filters)`) — no new URL params, no
  independent `location.search` reads, consistent with Phase 4's precedent
  that view-local sort state (like Graph's mode/visibility toggles) stays
  local component state rather than URL-synced, since it's a display
  preference rather than "what data am I looking at." Explicitly decided
  (per Phase 4's handoff note asking this phase to decide and document): sort
  column/direction is NOT URL-synced.
- `web/src/App.css` — added `table.top-earners th.sortable` (cursor/hover),
  `.sort-arrow`, `.low-volume-row` (opacity dim), `.badge.low-volume`
  (reuses the existing `.badge` base class from Phase 1's in-flight badge,
  just recolored).
- Tests:
  - `tests/test_matching.py` — new `TestRankItems` class (4 tests):
    `roi`/`profit_per_unit` arithmetic hand-verified against the tax formula
    (buy 10@100, sell 10@150 → tax floor(150×0.02)=3/unit → profit 470, roi
    0.47, profit/unit 47); the **zero-buy-cost edge case** (buy price 0 →
    `buy_cost == 0` → `roi is None`, no `ZeroDivisionError`, while
    `profit_per_unit` still computes since qty is nonzero); `lots` list
    omitted from each row; multiple items ranked independently with each
    row's `roi` cross-checked against its own `profit/buy_cost`.
  - `tests/test_web_flips.py` — new top-items section (6 tests):
    shape/field-presence check; **the required consistency test**
    (`test_top_items_consistent_with_flips_totals`) asserting every field
    (`profit`, `buy_cost`, `qty`, `tax`, `lot_count`) matches `/api/flips`'
    per-item totals exactly, unbounded and range-bounded
    (`test_top_items_consistent_with_flips_totals_ranged`, using the shared
    fixture's known start=3 boundary); range scoping (narrower range ⊆ wider
    range, exact qty match to the existing `/api/flips` boundary test's
    expected value of 6); empty-range → `{"items": []}` with HTTP 200, not an
    error; `item` query param silently ignored (matches `/api/timeseries`'
    own precedent for range-only endpoints).
  - Full suite: **185 passed** (175 prior + 10 new: 4 in `test_matching.py`,
    6 in `test_web_flips.py`).

**Low-volume ROI guard — the design choice, explicit per the plan's
acceptance criteria**: two independent, additive mitigations rather than one:
(1) a visual dim + "low volume" badge on any item with fewer than 5 matched
lots, so a thin sample is flagged wherever it appears in a sort, including a
ROI-descending sort where it might otherwise look like the best trade in the
log; (2) the table's default/initial sort is total profit, not ROI, so a
tiny-sample outlier never dominates the first thing a user sees on opening
the tab. Neither approach *excludes* low-volume rows or reorders them out of
a user-requested ROI sort — the plan's phrasing ("don't distort... ranking
misleadingly") was read as "make the distortion visible and avoid defaulting
into it," not "hide the data." The threshold (5 lots) is a constant
(`MIN_LOTS_FOR_RELIABLE_RATIO` in `TopEarners.jsx`) with no backing research
into statistical significance — it's a reasonable low bar for "not a single
lucky flip," not a rigorously chosen number; a future phase or the operator
could tune it.

**Deviations from plan**: none structural. `summarize` was extended in place
(added `lot_count`) rather than left untouched, per the plan's explicit
instruction to "extend summarize's per-item output if a field is missing
rather than writing a parallel aggregator" — the only field missing was
`lot_count`, so that's the only addition. `rank_items` is new but is
positioned as a thin wrapper, not a parallel aggregator, consistent with that
instruction. Sort state (column + direction) was deliberately kept as local
component state, not URL-synced — see the App.jsx note above; Phase 4's
handoff explicitly left this open and asked for an explicit decision, which
is documented here rather than defaulted silently.

**Verified**:
- `uv run pytest` — full suite **185 passed** (175 prior + 10 new). No
  regressions in any prior phase's tests.
- `cd web && npm run lint` (oxlint) — clean. `npm run build` — succeeds
  (`dist/index.html` + hashed JS/CSS, bundle 206.55 kB / gzip 64.65 kB — only
  ~0.7 kB gzipped larger than Phase 4's build, consistent with "no new
  dependency," reusing the existing `<table>`/`.badge`/`.muted` CSS
  vocabulary).
- Ran `uv run flip web --port <scratch> --db-path <scratch>.db` against the
  REAL `~/.runelite/flipping/manysmolbear.json` (+ backup) in throwaway dbs
  (confirmed via `md5` before/after each run that `data/market.db` was
  untouched — always `2ac653befe9732016f181fed02b133ba`). Curled:
  - **Ranking sanity check (the plan's explicit ask)**: unbounded
    `/api/top-items` sorted by profit descending — Verac's armour set ranked
    3rd (profit 3,118,222, exact match to Phase 2's logged all-history
    figure) and Amethyst dart ranked 5th (profit 1,778,925, exact match to
    Phase 2's logged figure) among 82 items with matched flips. Both are
    prominently high-profit items as expected from Phase 2's empirical
    reconciliation table; "the dart flips... should rank high" is satisfied
    (Amethyst dart top 5; the plan doesn't specify which dart item, and
    Amethyst dart is the one with substantial full-history volume per Phase
    2's log — Rune dart, also in that table, ranked lower by total profit at
    345,715 all-time, which is internally consistent, not a bug).
  - **Consistency test at the API level**: `/api/flips?item=verac` grand
    total (profit 3,118,222, qty 73, buy_cost 58,408,013, 43 lots) matched
    `/api/top-items`' Verac's row field-for-field exactly.
  - **Range scoping**: `?start=<7d ago>` → 24 items, summed profit 8,999,209
    — exact match to `/api/flips?start=<7d ago>`'s grand total (also an exact
    match to Phase 3's own logged 7d figure, confirming nothing regressed).
  - **Empty range**: `?start=0&end=0` → `{"items": []}`, HTTP 200.
  - **Zero-division / low-volume guard against real data**: 82 items total,
    50 with `lot_count < 5` (a majority of traded items are thin samples in
    this dataset, which is exactly the scenario the guard exists for); 0
    items had `roi == null` in the real data (no zero-buy-cost lots present)
    and 0 had NaN/Infinity — the zero-buy-cost path is verified by the unit
    test (`test_zero_buy_cost_does_not_divide_by_zero`) rather than observed
    live, since the real ledger doesn't happen to contain a free item.
  - All scratch servers and db files cleaned up after verification.
- **Not independently verified in an actual browser** (no browser tooling in
  this environment, same constraint as every prior phase's log): the actual
  click-to-sort interaction, asc/desc toggling, the low-volume dim/badge
  rendering, and the empty-state message are verified by code review, the
  passing lint/build, and the underlying data being correct (verified via
  curl above) — not by clicking through the UI.

**Handoff notes for Phase 6 (manual reclassification) — the final phase**:
- **Where this phase assumed classification is immutable**: `/api/top-items`
  (like `/api/flips` and `/api/timeseries` before it) calls `match_offers`
  with no `excluded_uuids` — it always matches over the FULL, unfiltered
  offer pool. Phase 6 will need to load `flip_overrides` and thread the
  `not_flip` uuid set into `match_offers(offers, excluded_uuids=...)` here
  too (the parameter already exists and is tested — see Phase 2's handoff
  note — this phase just didn't wire it, since overrides don't exist yet).
  Every other aspect of `rank_items`/`summarize` is override-agnostic: once
  `excluded_uuids` correctly re-flows FIFO matching upstream, `summarize`'s
  per-item grouping and `rank_items`' derived ratios recompute correctly
  from whatever `lots` it's given, with no changes needed in
  `matching.py` or the `/api/top-items` handler beyond passing the excluded
  set through identically to how `/api/flips` will need to.
- **No frontend assumption of immutability to undo**: `TopEarners.jsx` reads
  whatever `/api/top-items` returns and has no client-side caching or
  derived state that would go stale after an override — a refetch (via
  `refreshToken`, already wired) is sufficient. If Phase 6 adds an "undo
  override" action from within this table (unlikely per the plan — overrides
  are described as acting on trade-log rows and the raw ledger, not
  top-items), note that `TopEarners.jsx` currently has no per-lot detail to
  attach such a control to (deliberately dropped `lots` from the response,
  see above) — it would need `item_id`-level actions instead, or the row
  detail would need to be added back.
- **`lot_count < 5` low-volume threshold** lives only in `TopEarners.jsx`
  (`MIN_LOTS_FOR_RELIABLE_RATIO`), not in the API — if overrides shift lot
  counts significantly (e.g. excluding a bulk personal purchase that was
  incorrectly matched as many small flips), the guard will naturally
  recompute on refetch with no code change needed.
- **`summarize`'s new `lot_count` field** is available to any other Phase 6
  UI that wants a per-item flip count (e.g. an override-impact preview)
  without recomputing `len(lots)` itself.

---

## Phase 6: Manual reclassification — opus — 2026-08-06

**Status**: complete

**What was built**:
- `flip/offers.py` — new **`OverrideStore`** sibling class (deliberately NOT
  bolted onto `OfferStore`) owning a new `flip_overrides` table
  (`uuid TEXT PK, override TEXT CHECK IN ('not_flip','force_flip'),
  updated_at INTEGER`, `WITHOUT ROWID`). Because `import_offers` only ever
  touches `OfferStore`/`ge_offers`, overrides are structurally immune to
  re-import — no upsert or delete path in the import code can reach them.
  API: `set_override(uuid, override|None, updated_at)` (None deletes the row =
  restore default; invalid value raises `ValueError`; upsert-on-conflict),
  `all_overrides() -> {uuid: override}`, `not_flip_uuids() -> set`. Also added
  `OfferStore.offer_exists(uuid)` for the PUT route's 404 validation, and a
  module-level `VALID_OVERRIDES` tuple.
- `flip/matching.py` — the delicate part. Refactored `normalize_fills` to
  share `_to_fill`/`_is_participating` helpers and added **`excluded_fills`**:
  the participating fills that a `not_flip` override pulled OUT of the pool.
  `match_offers` now, in addition to dropping excluded uuids from FIFO (the
  pre-existing `excluded_uuids` hook), **surfaces each excluded participating
  fill as an `Unmatched` with `reason="not_flip"`** on the correct side (buy →
  non-flip spend, sell → non-flip income). This is the mechanism that makes the
  plan's acceptance criterion true: a `not_flip` offer's value does not vanish
  from the log — it MOVES into the non-flip series. `build_timeseries` needed
  zero changes: it already sums `unmatched_buys`/`unmatched_sells` regardless
  of `reason`, so `not_flip` value flows into `non_flip_spend`/`non_flip_income`
  automatically. In-flight / zero-fill offers are not participating, so an
  override on one is a no-op (same as excluding nothing) — verified.
- `flip/web.py` — **`PUT /api/overrides/{uuid}`** with body
  `{"override": "not_flip"|"force_flip"|null}`: validates the body has an
  `override` key and a valid value (422 otherwise), validates the uuid exists
  in `ge_offers` (404 otherwise), then upserts/clears via `OverrideStore`.
  Threaded the `not_flip` uuid set into ALL three derived endpoints IDENTICALLY
  via a shared `_load_offers_and_overrides()` helper — `/api/flips`,
  `/api/timeseries`, `/api/top-items` each pass `excluded_uuids=not_flip` to
  `match_offers`, so the log, graph, and top earners can never disagree under
  an override. `/api/offers` now stamps each row with its `override` (or
  `None`) so the raw ledger can badge/dim and drive the toggle controls. The
  flip-log lots already carry `buy_uuid`/`sell_uuid` (Phase 2), so no new field
  was needed to expose a lot's constituent offer uuids.
- `web/src/overrides.js` (new) — one `setOverride(uuid, value)` PUT helper so
  every view triggers the identical refetch afterward.
- `web/src/App.jsx` — `handleOverride` PUTs then reloads `/api/offers` and
  **bumps the existing `refreshToken`** (the same App-level trigger the Refresh
  button uses), so FlipLog/Graph/TopEarners all refetch and re-flow together
  after any override. Added `overrideMap` (uuid→override, derived from the
  ledger) passed to FlipLog. The raw Ledger gained a "Classification" column
  with `OverrideControls` (not flip / force flip / clear toggle buttons), a
  `not flip`/`force flip` badge on the item cell, and row dimming
  (`tr.overridden`). Controls only render for participating states
  (BOUGHT/SOLD/CANCELLED_* with qty_filled>0) — in-flight/zero-fill show "—".
- `web/src/FlipLog.jsx` — each lot row gained a "Reclassify" column with
  "buy ✕" / "sell ✕" buttons that mark the lot's underlying buy/sell offer
  `not_flip` (which removes the lot from the log and re-flows FIFO). A lot
  whose buy or sell carries a `force_flip` override is badged + dimmed.
- `web/src/App.css` — `tr.overridden`, `.badge.override`, `.ov-btn` (+`.active`
  /`.clear`/`:disabled`), `.override-controls`/`.lot-actions`, reusing the
  existing `.badge` vocabulary.
- Tests: `tests/test_overrides.py` (13) + `tests/test_web_overrides.py` (12).
  Full suite **206 passed** (185 prior + 21 net new; two prior test files also
  gained no-op-compatible coverage). See Verified.

**force_flip semantics — the honest decision (per the plan's explicit ask)**:
The default heuristic already includes EVERY completed/participating offer in
matching, so there is no offer that `force_flip` needs to "pull in" that isn't
already in. `force_flip` therefore has **no distinct matching behavior beyond
clearing a `not_flip`** today. I implemented it as **stored-but-equivalent**:
it's a valid, persisted, badge-rendered override value, and toggling it OFF a
`not_flip` (the realistic use) re-includes the offer — but as far as
`match_offers` is concerned, `force_flip` == "no override" (only `not_flip` is
ever passed as `excluded_uuids`). This is faithful to the plan's guidance
("if force_flip has no distinct semantics yet beyond clearing a not_flip,
implement it as stored-but-equivalent and document that honestly rather than
inventing behavior"). The table/schema/UI are all ready if a future heuristic
ever *excludes* some completed offers by default (e.g. an auto-classifier),
at which point `force_flip` would gain real force — it would feed a
`force_flip` uuid set that re-admits offers the heuristic dropped. Nothing
would need re-architecting; the storage and threading are already in place.

**Deviations from plan**:
- None structural. Two documented judgment calls: (1) `OverrideStore` is a
  separate class from `OfferStore` (both on `market.db`) — same rationale
  Phase 1 used for keeping `ge_offers` out of `MarketStore`: a different
  natural API shape and a hard guarantee that import can't touch overrides.
  (2) force_flip semantics above.
- One subtlety worth flagging for the operator (see Verification): excluding a
  *matched* buy does NOT simply add its cost to non-flip spend by that exact
  amount — because the FIFO re-flow can pull a *previously-unmatched* buy INTO
  matching to replace it. The net non-flip-spend change is (excluded buy cost)
  − (newly-matched previously-unmatched buy cost). This is the correct,
  deterministic consequence of "overrides re-flow FIFO"; the clean +cost case
  is covered by direct unit tests, and the money-conservation invariant
  (`/api/flips` total == `/api/timeseries` flip sum) holds under overrides and
  is tested.

**Verified**:
- `uv run pytest` — full suite **206 passed** (185 prior + 21 new). New tests
  cover: OverrideStore set/clear/upsert/invalid/reopen persistence; override
  survives re-import at the store level; **FIFO re-flow determinism** —
  excluding the oldest of two buys re-pairs the sell with the next buy with
  EXACT asserted lots/prices/profit (480→380), and the excluded buy surfaces as
  `reason="not_flip"` unmatched; excluded sell → non-flip income; timeseries
  moves excluded-buy value into `non_flip_spend`; PUT 200/404/422/missing-key;
  `/api/offers` override stamping; not_flip re-flows the log AND moves value;
  **flips-total == timeseries-flip-sum AND == top-items-sum all consistent
  under an active override**; clear restores baseline; override survives
  `POST /api/import` end-to-end.
- `cd web && npm run lint` (oxlint) — clean. `npm run build` — succeeds
  (bundle 209.29 kB / gzip 65.43 kB, ~0.8 kB gzipped over Phase 5, no new dep).
- **Scratch-DB run against the REAL `~/.runelite/flipping/manysmolbear.json`**
  (`--db-path` pointed at a throwaway scratch db; `data/market.db` md5
  confirmed unchanged before/after: `2ac653befe9732016f181fed02b133ba`):
  - Baseline `/api/flips`: 82 items, profit 23,662,319, 747 lots (matches all
    prior phases).
  - PUT `not_flip` on a real matched Verac's buy (780000/unit): Verac profit
    3,118,222 → 3,048,222, lots 43 → 33, that buy_uuid confirmed absent from
    every remaining lot. `/api/timeseries` flip-sum moved 23,662,319 →
    23,592,319 and **exactly equaled** the new `/api/flips` grand total
    (23,592,319) — money conserved and consistent under the override.
    `/api/offers` reported `override: "not_flip"` on that uuid.
  - PUT `null` (clear): Verac restored exactly to 3,118,222 / 43 lots.
  - Set `not_flip`, then `POST /api/import` (2979 offers processed): override
    still `not_flip` afterward and still excluded from matching. 404 on unknown
    uuid, 422 on bad value — both confirmed live.
- **Not independently verified in a browser** (no browser tooling, same
  constraint as every prior phase): the actual click behavior of the ledger
  toggle buttons, the flip-log "buy ✕"/"sell ✕" buttons, the dim/badge
  rendering, and the automatic refetch-of-all-views after an override are
  verified by code review + passing lint/build + the underlying API behavior
  being correct (verified via curl above), not by clicking. The refetch path
  reuses the exact `refreshToken` mechanism whose correctness Phase 2's
  code-review fix #2 established.

**Closing notes for the operator (before daily use)**:
- **Overrides live in `data/market.db`'s `flip_overrides` table** and survive
  both re-import and server restarts. To wipe all manual classifications,
  `DELETE FROM flip_overrides;` (or clear each in the UI).
- **`not_flip` is the meaningful control.** It excludes an offer from flip
  matching, moving its value into the non-flip income/spend series. It is a
  per-*offer* action, so marking a lot's buy `not_flip` from the flip log
  affects EVERY lot that buy contributed to (a single buy fill can span many
  FIFO lots) — expect the log to re-flow more broadly than the one row you
  clicked. This is correct FIFO behavior, not a bug.
- **`force_flip` currently only un-does a `not_flip`** (see semantics above) —
  it does not force in anything the default heuristic already excludes, because
  the heuristic excludes nothing completed. Treat it as a no-op-except-clear
  today. It's wired end-to-end so it'll gain teeth for free if a future auto-
  classifier ever starts dropping completed offers by default.
- **Excluding a matched offer can change OTHER items' numbers too** only via
  its own item's FIFO chain (matching is per-item), but within that item the
  re-flow can be non-obvious (a cheaper previously-unmatched buy may get pulled
  into matching). The grand totals stay internally consistent across all three
  views by construction (shared `excluded_uuids` threading) — verified.
- This is the final phase; the feature set from `plans/done/2026_08_06-flip-frontend.md` is
  complete. Not committed to git (per instructions).

---

## Code review fixes (post-Phase 6) — opus — 2026-08-06

Fixed all 10 findings from the post-Phase-6 review. Full suite green (217
passed, up from 206: +11 regression tests), `npm run lint` (oxlint) clean,
`npm run build` succeeds. Not committed to git. `data/market.db` never touched
(md5 `2ac653befe9732016f181fed02b133ba` before/after the scratch-DB
verification run).

1. **Zero-fill boundary for open-ended ranges (`build_timeseries`).** The
   7d/30d presets send `end=null` (`filters.js resolveRange`), which reached
   `build_timeseries` as `end_ms=None`, so the old "zero-fill only when BOTH
   bounds given" rule left gaps on the default graph views. New boundary rules
   (documented in the docstring): both bounds -> fill `[start, end]`; only
   `start_ms` (the preset case) -> fill from start's day up to **today**
   (server-local, via `_today_end_ms()`, consistent with the documented
   local-day bucketing); only `end_ms` -> fill from the first active day to
   end's day; neither -> fill first active day to last active day; inverted
   range -> just the data days. Added `_today_end_ms` / `_day_key_to_ms`
   helpers. A defensive union keeps any data day outside the computed fill
   window from being dropped. Tests: `test_zero_fill_end_none_fills_to_today`
   (a quiet interior day plots as zero for the preset case),
   `test_zero_fill_both_none_spans_first_to_last_active`,
   `test_zero_fill_end_only_fills_from_first_active`.

2. **Null ROI/profit sorts last regardless of direction (`TopEarners.jsx`).**
   `compareRows` now takes `sortDir` and applies the asc/desc negation
   INTERNALLY, with the null-last check outside it -- so under the default
   `desc` sort a null-ROI row can no longer be flipped to the top. Callers no
   longer negate.

3. **force_flip given its one honest, real semantic.** Investigated the
   deterministic-ordering constraint and judged it cleanly met, so I
   implemented the real semantic rather than removing the button. The default
   heuristic excludes exactly one population: participating fills with
   `completed_at_ms is None` (unknown completion). `match_offers` gained a
   `force_flip_uuids` param: a forced offer in that population with a KNOWN
   `posted_at_ms` (`tradeStartedAt`) is re-admitted to FIFO, **ordered by its
   posted time** (a deterministic anchor). A forced offer with NEITHER a
   completion NOR a posted time has no deterministic FIFO place, so it stays
   excluded (surfaced as `unknown_completion`) -- the UI tooltip now says so
   explicitly. `not_flip` wins over `force_flip` if a uuid is somehow in both.
   Threaded the `force_flip` uuid set through `_load_offers_and_overrides` into
   all three derived endpoints (`/api/flips`, `/api/timeseries`,
   `/api/top-items`) identically, so the views stay consistent under it. The
   button is kept; its tooltip now describes the real behavior (and a distinct
   "no effect" tooltip when the offer has neither timestamp). Tests:
   `TestForceFlip` (4 unit tests) + `TestForceFlipEndpoint` (2 API tests,
   incl. cross-view consistency). NOTE this SUPERSEDES the Phase 6 log entry's
   "stored-but-equivalent, no distinct matching behavior" note: force_flip now
   has real teeth for the unknown-completion population. (Empirically still a
   no-op on the real ledger, which has zero unknown-completion participating
   offers -- but the semantics and tests are real.)

4. **Shared `useApiData` hook with stale-response guard.** New
   `web/src/useApiData.js` (AbortController + `cancelled` flag). FlipLog,
   TopEarners, and Graph all use it now -- previously only Graph had a
   stale-guard, so rapid range changes could land an out-of-order response in
   the other two. Each tab builds its URL via a small pure `*Url(range)`
   helper and passes `[url, refreshToken]` as the deps.

5. **Custom-range validation (`FilterBar.jsx`).** `applyCustomRange` now
   rejects an inverted range (`start > end`) with an inline `.range-error`
   message instead of silently applying it and rendering empty views. Cleared
   on preset select / valid apply.

6. **Unrecognized totals labeled all-time.** `Graph.jsx` now labels
   `unrecognized_income`/`unrecognized_spend` as "all-time; no completion
   timestamp, so not range-scoped". Added a docstring paragraph to
   `build_timeseries` acknowledging the range-independence side effect. No
   accounting-policy change.

7. **not_flip x unknown-completion intersection tested.** Added
   `TestNotFlipUnknownCompletionIntersection`: an offer that is BOTH
   unknown-completion AND not_flip-overridden lands in `unmatched` exactly once
   (reason `not_flip` wins, since exclusion is applied up front before the
   unknown-completion branch), and the flip/timeseries consistency invariant
   holds (its value becomes `unrecognized_spend`, counted once, never
   double-counted or dropped).

8. **Shared SQLite base class.** Extracted `_SqliteStore` in `flip/offers.py`
   (connect/WAL/mkdir/context-manager boilerplate, `_schema` class attr);
   `OfferStore` and `OverrideStore` now subclass it. `flip/store.py`'s
   `MarketStore` left untouched as instructed.

9. **Shared test fixture builders.** New `tests/conftest.py` with
   `plugin_json` / `plugin_offer` (FU-shaped dump builders) and `offer_row`
   (normalized post-parse row builder). Migrated the duplicated builders out of
   `test_offers.py`, `test_web_flips.py`, `test_web_overrides.py`,
   `test_matching.py`, and `test_overrides.py`. Kept `test_offers.py`'s local
   `_offer` wrapper (its defaults -- fully-populated timestamps, slot 1 -- the
   parse-mapping tests rely on genuinely differ). Imported as top-level
   `from conftest import ...` (no `tests/__init__.py`, so relative import
   isn't available; pytest puts the test dir on sys.path).

10. **Deleted `filter_lots_by_range` shim.** No production callers remained;
    its one legacy test (`test_filter_by_sell_completion`) now calls
    `filter_lots` directly.

**Deliberate deviation from the prescription**: finding 3 offered an
"honest alternative" of removing the force_flip button if deterministic
ordering couldn't be met cleanly. It CAN be met cleanly (order the
unknown-completion population by `posted_at_ms`, exclude the no-anchor
remainder), so I shipped the real semantic and kept the button, per the
finding's primary path. Everything else was implemented as prescribed.

**Verification**: `uv run pytest` -> 217 passed. `cd web && npm run lint`
clean; `npm run build` succeeds (209.55 kB / gzip 65.66 kB). Scratch-DB import
of the real `~/.runelite/flipping/manysmolbear.json` confirmed baseline 747
lots unchanged and `data/market.db` md5 unchanged.
