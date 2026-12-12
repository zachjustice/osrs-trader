# Agent guide: RuneLite plugin

Flip Copilot is the plugin half of `flip` (ADR 0019). It reads Grand Exchange
state from the game, shows the server's Recommendations in the Sidebar and in
game, and records Offer Observations for the server. The server owns scoring,
flip matching and access. The plugin reports game state and shows the answers.

Vocabulary: plugin UI terms are in the root `CONTEXT.md`, Offer evidence terms
in `docs/contexts/portfolio/CONTEXT.md`, and Plugin session, Linked device and
Character in `docs/contexts/accounts/CONTEXT.md`.

Each class's doc comment holds its behavior: retries, status handling, caching
and cadence. The Plugin session's invariants are in `auth/package-info.java`.
Read those before you change a class, and record behavior there. This guide
holds only commands, rules that span files, and gotchas.

## Commands

```sh
./gradlew build                                 # what CI runs (JDK 11)
./gradlew test --tests '*PluginSessionTest'
./gradlew runClient                             # dev RuneLite client with the plugin sideloaded
./gradlew panelPreview -Pout=panel.png -Pmode=quote   # modes: ui/PanelPreview.java
```

- `panelPreview` paints the Sidebar to a PNG, so you can check a layout change
  without a game client.
- After a client update moves a widget id or varc, open the screen in
  `runClient` and press F9. The plugin writes the GE and chatbox widget trees
  to the log as `[DUMP]` lines.
- To point the plugin at a local `flip web`, follow
  [`docs/local-https-runelite.md`](../docs/local-https-runelite.md).

## Rules

- **Fill and Focus are hotkey-only** (ADR-0004). Sidebar buttons talk only to
  the server, the Plugin session and the Browser.
- **The chatbox title keeps the game's text.** Other plugins, such as Flipping
  Utilities, match it exactly, so changing it silently breaks them. The
  Suggestion line is a child widget the plugin creates beside the title
  (`fill/OfferFiller.java`).
- **Personal reads pass `FlipCopilotPlugin.personalAllowed()`.** It opens only
  after Character detection has named this login's Character and recording has
  opened that Character's partition. Route every new advice or Portfolio read
  through it, so nothing goes out under an unverified Character.
- **Game-session state is one `GameSession` value.** Login, validation,
  unsupported mode, the Character check, membership and coins change only
  through its pure transitions, published by `updateAndGet`. Add a state or
  transition there, not a flag on the plugin.
- **A reply applies only under the binding it was sent for**: its session
  generation (or epoch) and `PluginSession.isCurrent`. A new reset (tier
  change, binding change, logout) must bump the generation. Replies already in
  flight are then dropped instead of painting old numbers under the new state.
- **Links open only on the connected origin.** Billing and "Confirm on website"
  open the path the server returns for them. That keeps the bearer out of the
  Browser, and the plugin never handles a payment.
- **Secrets stay in memory.** Codes, verifiers, state, bearers and the account
  hash never reach a log, a file, a status or a `toString`.
  `SessionRedactionTest` and `AuthorizationRedactionTest` check the
  credentials.
- **A DTO changes with its fixture.** Change the DTO, its fixture in
  `src/test/resources/contract/` and the server's type together. The README in
  that folder lists the four checks.

## Threads and processes

Game state (widgets, varcs, GE slots) belongs to the client thread, where
`GameTick` and other game events fire. Sidebar state belongs to the Swing EDT,
where hotkeys and button clicks arrive. Use `ClientThread.invokeLater` before
you touch game state and `SwingUtilities.invokeLater` before you touch
Sidebar state.

One installation can run several RuneLite windows. They share
`~/.runelite/flipcopilot`, which holds the saved connection and each
Character's evidence partition. Every shared file has a sibling lock file that
is never replaced or removed. Data files change by atomic rename, and a lock on
a renamed file excludes nothing. Test changes here with the real-JVM tests
(`CrossProcessConnectionTest`, `CrossProcessOfferEvidenceTest`).

## Game client gotchas

During login and world hops, the client clears its GE slot array and sends
EMPTY offer callbacks as placeholders. Treat a slot as real only when a live
offer callback arrives while `LOGGED_IN` (`offers/SlotReconciliation.java`).

## Sidebar

- Read `ui/PanelTheme.java` before you add a widget. Every widget follows its
  two colour rules.
- Show one value per row, right-aligned to the shared gutter (`GUTTER_PX`).
- Give every label, value and header a tooltip in ASD-STE100 Simplified
  Technical English: one idea per sentence, active voice, present tense, common
  words. Pass the text through `PanelTheme.tooltip`.
- When a request fails, keep the last good display and show the Offline notice
  above it. The operator may still be reading those numbers.
- Access and billing messages and their remedies live in `ui/AccessGuide.java`.

## Tests

Tests script time and threads instead of sleeping. Use `SessionHarness` for
anything that goes through the Plugin session (a scripted loopback server with
hand-run executors and clock) and `AuthorizationHarness` for the Browser
authorization flow.
