# RuneLite plugin: break-even highlight + live shortlist sidebar

## Context

This repo's `flip` CLI already computes a ranked, tax-aware GE flip shortlist
(`flip run`) and journals it, but it's a manual batch tool the user re-runs by
hand. The user wants a RuneLite plugin, modeled on Flipping Copilot, that
surfaces this same strategy live in-client: color the sell-price box
red/blue/neutral against break-even, show "best trade right now" in a
sidebar, and let the user page through candidates and fill suggested
price/qty via hotkey. The goal is to expose the *existing* Python strategy
live, not reimplement it — `flip/tax.py` and `flip/evaluate.py` stay the
single source of truth per this repo's conventions (CLAUDE.md "Config
surface", "every strategy computation must stay auditable").

This plan covers exactly the 8 features requested as a first phase. Buy-side
highlighting, cross-item gold/slot allocation, and other Flipping-Copilot
parity features are explicitly out of scope for this pass.

Work is broken into a sequence of commits. Each one is independently
buildable and produces a visible, testable change when loaded into a live
RuneLite client — no commit lands server-only plumbing with nothing to check
in-game.

## Decisions made during grilling

- **Integration mode (hybrid):** the sidebar's shortlist comes over HTTP
  (slow-changing, polling is fine); the price-box highlight computes
  break-even locally in Java against a small ported/cached copy of the tax
  formula, so it reacts instantly per keystroke with no network call in the
  hot path.
- **Shortlist freshness:** add a background scheduler *inside* `flip web`
  that reruns the evaluate pipeline automatically (recommend every 5 min,
  matching the existing `flip collect` cadence) and caches the latest result
  in `app.state`. The user already runs `flip collect` on their own cron, so
  market.db freshness is not this plugin's concern.
- **Last-buy-price source:** query journal.db over HTTP (new endpoint backed
  by `ge_offers`), not a second independent tracker and not parsing the
  Flipping Utilities JSON a second time in Java.
- **Highlight scope:** sell offers only, in **two** widget locations — the
  main GE screen's 8-slot overview (recolor each active offer's already-set
  price, purely informational) and the individual "Set up offer" sell
  screen's live price-entry box (recolors as you type). No buy-side
  highlighting in this pass.
- **No-cost-basis fallback:** if there's no recorded last-buy for an item,
  show no highlight (neutral), not a guessed color.
- **Skip semantics:** session-only. Skip just advances a local pointer
  through the current cached shortlist — nothing persists across refreshes.
  When the scheduler produces a new shortlist (new `run_id`), the displayed
  candidate stays put if it's still somewhere in the fresh list (the pointer
  follows it to its new position); it only resets to #1 when there's no
  prior candidate (first poll) or that item has genuinely dropped out of the
  shortlist. Revised from the original "always reset to #1 on a new run_id"
  behavior: that made the operator's on-screen candidate change out from
  under them mid-read, on every scheduler tick, with no action on their
  part.
- **Fill vs. submit:** hotkeys/buttons fill the price or quantity input box
  only. The user still clicks OSRS's own confirm. No auto-submit, since a
  misfire would place a real offer.
- **Tax constants:** fetched once (and refreshed periodically) from a new
  `/api/tax-config` endpoint rather than hardcoded in Java, so `flip/tax.py`
  stays the single source of truth if OSRS's tax rule ever changes again.
- **Plugin location:** new top-level `runelite-plugin/` directory in this
  repo, alongside `flip/` and `web/`.
- **No CORS/auth needed:** the Java plugin uses a native HTTP client
  (OkHttp, already a RuneLite dependency), not a browser — CORS is
  irrelevant, and the server only binds `127.0.0.1`.

## Commit plan

### Commit 1 — Plugin skeleton

New `runelite-plugin/` Gradle project: `FlipCopilotPlugin` (extends
`Plugin`), empty `FlipCopilotConfig`, a sidebar panel that just shows static
placeholder text (e.g. "Flip Copilot loaded"). No server dependency, no
network calls.

**Test in RuneLite:** `./gradlew build`, sideload into a dev client, enable
the plugin, confirm it appears in the plugin list and its sidebar icon opens
a panel showing the placeholder text, with no errors in the RuneLite log.

### Commit 2 — Tax constants over HTTP

Server: add `GET /api/tax-config` to `flip/tradelog/web.py`, returning
`{tax_rate, tax_cap_per_item, tax_min_price, exempt_item_ids}` read straight
from `flip/tax.py`'s `TAX_RATE`, `TAX_CAP_PER_ITEM`, `TAX_MIN_PRICE`,
`DEFAULT_EXEMPT_IDS` (`flip/tax.py:96-98,90`). Add
`tests/test_web_tax_config.py` following the `TestClient`-over-`create_app()`
pattern in `tests/test_web_flips.py`.

Plugin: on startup, fetch `/api/tax-config` (configurable host/port,
default `127.0.0.1:8000`) and display the fetched tax rate in the sidebar
panel in place of the commit-1 placeholder text.

**Test in RuneLite:** `uv run pytest tests/test_web_tax_config.py`; then
`uv run flip web`, reload the plugin, confirm the panel shows the real tax
rate (2%) fetched live from the local server, and shows a clear
"server unreachable" state if `flip web` isn't running.

### Commit 3 — Break-even highlight on the "Set up offer" screen

Server: add `GET /api/last-buy/{item_id}` → `{item_id, last_buy_price: int |
null}`. Query: most recent `ge_offers` row for that `item_id` with
`is_buy = 1`, ordered by `completed_at_ms` desc (schema at
`flip/journal.py:84-98`) — deliberately not the fuller FIFO lot-matching in
`matching.py`, since the user asked for "last buy price," not an averaged
cost basis. Add `tests/test_web_last_buy.py`, reusing the `_offer`/
`plugin_json` fixtures already in `conftest.py`.

Plugin: hook the "Set up offer" sell screen. When it opens for an item,
fetch `/api/last-buy/{item_id}` once and cache it client-side. Port
`flip/tax.py:101-118`'s arithmetic (floor, 5M cap, 50gp floor, exemption
set) into Java using the tax constants already cached from commit 2, compute
break-even sell price from the last-buy price, and recolor the live
price-entry box on every keystroke: `price > breakeven` → blue,
`== breakeven` → no highlight, `< breakeven` → red, no last-buy on record →
no highlight.

**Test in RuneLite:** `uv run pytest tests/test_web_last_buy.py`; then with
`flip web` running, open a sell offer for an item you've bought before and
watch the price box change color as you type through break-even; open one
you've never bought and confirm it stays neutral.

### Commit 4 — Extend highlight to the main GE overview screen

Plugin only: apply the same last-buy/break-even lookup and color rule to the
main GE screen's 8-slot overview, recoloring each active sell offer's
already-set price against its own item. Purely informational (the price
can't be edited from this view).

**Test in RuneLite:** with one or more active sell offers on the main GE
screen, confirm each slot's price is colored per the same rule as commit 3,
including the neutral case for items with no recorded last-buy.

### Commit 5 — Live shortlist sidebar (single best candidate)

Server: refactor `_run_pipeline` (`flip/cli.py:73-123`) to take an optional
console callback instead of calling `console.print` directly at
`flip/cli.py:82`, so it has no CLI-coupled side effects when called from
`flip web`. Add a background `asyncio` task in `create_app`'s
`@app.on_event("startup")` (`flip/tradelog/web.py:56-68`) that reruns the
pipeline on an interval (new code constant, default 5 min) and caches
`{run_id, generated_at, shortlist_pairs}` on `app.state`. Add
`GET /api/live-shortlist` returning the top candidate(s) with `item_id`,
`name`, `buy`, `sell`, `qty`, `net_unit`, `e_profit`, `score` (mirrors
`_print_shortlist`'s columns, `flip/cli.py:138-160`). Add
`tests/test_web_live_shortlist.py`; run the full suite
(`uv run pytest`) to confirm the callback refactor doesn't change `flip
run`'s own output/behavior.

Plugin: sidebar poller (~10–15s) fetching `/api/live-shortlist`, showing
candidate #1's name/buy/sell/qty/score. No skip yet.

**Test in RuneLite:** start `uv run flip web`, wait one scheduler tick,
`curl localhost:8000/api/live-shortlist` and compare against a manual
`uv run flip run`'s printed shortlist for the same config; then confirm the
plugin sidebar shows the same top candidate and updates after the next
tick.

### Commit 6 — Skip to next candidate

Plugin only: sidebar Skip button + configurable hotkey that advances a local
index into the cached shortlist. On a new `run_id` from the poller, the
pointer follows the currently-displayed item to its new position if it's
still in the fresh list, and only resets to 0 if that item has dropped out
(session-only skip, per the grilling decision above, revised so a refresh
never yanks the display away from what the operator is looking at).

**Test in RuneLite:** click Skip (and the hotkey) to cycle through the
cached candidates; wait for the next scheduler tick and confirm the
displayed candidate is unchanged if it's still in the fresh shortlist, and
only jumps to #1 if it dropped out.

### Commit 7 — Fill suggested price / quantity

Plugin only: buttons and configurable hotkeys that populate the GE offer
widget's price and quantity text fields with the current candidate's
suggested values. Fill only — no auto-submit; the user still confirms in
OSRS's own UI. Widget IDs for the GE offer-setup screen need verification
against the current game client at implementation time.

**Test in RuneLite:** with a "Set up offer" screen open, trigger the
fill-price and fill-quantity hotkeys/buttons and confirm the boxes populate
with the sidebar's suggested values without submitting anything.

### Commit 8 — Focus shortcuts

Plugin only: hotkeys that just move focus into (open the chat-input prompt
for) the price field and the quantity field, independent of filling a
value.

**Test in RuneLite:** with a "Set up offer" screen open, trigger each
focus hotkey and confirm the corresponding input is focused/ready for
manual typing.

## Notes

- `runelite-plugin/`'s Gradle build and `flip web`'s pytest suite are
  independent toolchains; each commit above should pass its own
  build/tests before moving to the next.
- Every commit from #2 onward assumes `uv run flip web` is running locally
  during manual RuneLite testing.
