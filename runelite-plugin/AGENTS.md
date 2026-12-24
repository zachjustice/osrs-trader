# Agent guide: RuneLite plugin

QFA reports GE state and Offer Observations. The server scores, matches flips
and controls access (ADR 0019). Read class comments and `auth/package-info.java`
for invariants. See root and portfolio/accounts CONTEXT files for terms.

## Commands

From `runelite-plugin`, warm once online. The export selects Homebrew JDK 11 on macOS.
During edits, check risky transitions first using `OfferSetup`, `CharacterHarness`
and `LateReplyTest` for held callbacks and queued Swing work.

```sh
export JAVA_HOME="$(brew --prefix openjdk@11)/libexec/openjdk.jdk/Contents/Home"
"$JAVA_HOME/bin/java" -version
./gradlew prepareOffline
./gradlew --offline panelPreview -Pmode=quote -Pout=build/quote.png
./gradlew --offline test --tests '*.ui.*' --tests '*TradeDisplayTest' --tests '*LateReplyTest' --tests '*AdviceDecisionTest'
./gradlew --offline panelPreview -Pmode=list
./gradlew --offline panelPreview -Pmode=all -Pout=build/previews
./gradlew runClient
```

Inspect affected PNGs at 242 × 600, including details and scroll ends.
Use `runClient` for manual checks. [Before integration](../CONTRIBUTING.md#verify)
run `./gradlew build`, `(cd .. && runelite-plugin/hub/test.sh)` and `bash verify-inputs.test.sh`.

- After a client update moves a widget id or varc, open the screen in
  `runClient` and press F9 to log the GE and chatbox widget trees as `[DUMP]`.
- `runClient` uses the Jagex session in `~/.runelite/credentials.properties`.
  "Try again" or a 401 in `client.log` means it expired. Set the client
  argument `--insecure-write-credentials` (`RuneLite --configure`), delete the
  file, and start RuneLite once from the Jagex Launcher. An existing file is
  never overwritten.
- If `launcher.log` shows `client arguments: [Support/Jagex, ...]`, the Jagex
  Launcher split RuneLite's unquoted install path at its spaces. Symlink the
  install to a space-free path and point `RuneLite.InstallLocation` in the
  `com.jagex.launcher` defaults at it.
- Local `flip web`: [`docs/local-https-runelite.md`](../docs/local-https-runelite.md).

From the repository root, `python3 runelite-plugin/check-offline.py` checks Clove watch paths and a fresh cache (Python 3.11+, JDK 11). Run `bash .github/scripts/check-worker.sh` from a trusted revision for isolated Docker checks.

## Updating build inputs

Use the pinned wrapper, client, lockfile and verification metadata.
`-PuseLocalRuneLite=true` enables local Maven lookup only for `net.runelite`.
Keep it off for CI and pin updates.

1. Check the target RuneLite release and API changes against the plugin's
   widget IDs, varcs and event callbacks. Update `runeLiteVersion` once
   for both client dependencies. For a Gradle update, check JDK 11 support
   and verify the wrapper JAR and distribution against the
   [Gradle release checksums](https://gradle.org/release-checksums/).
   Change the distribution URL and `distributionSha256Sum` together.
2. From this directory in a disposable checkout with a fresh Gradle home,
   generate candidate [locks](https://docs.gradle.org/current/userguide/dependency_locking.html)
   and digests.

   ```sh
   export GRADLE_USER_HOME="$(mktemp -d)"
   ./gradlew dependencies --write-locks --write-verification-metadata sha256
   git diff -- gradle.lockfile gradle/verification-metadata.xml
   ```

3. Review every changed version, classifier, metadata file and digest.
   Compare SHA-256 with upstream checksums or a separate download from
   the RuneLite repository or Maven Central. Remove obsolete entries.
   Investigate a changed digest at the same version before accepting it.
   A generated digest alone provides no independent verification.
4. Run the checks below on the reviewed files. Use a new Gradle home to
   exercise the wrapper download. The negative tests use disposable files
   and reuse the build's dependencies offline.

   ```sh
   export GRADLE_USER_HOME="$(mktemp -d)"
   ./gradlew clean build
   bash verify-inputs.test.sh
   (cd .. && go build -o bin/flip ./cmd/flip && cd e2e &&
     FLIP_BIN="$PWD/../bin/flip" go test -count=1 -run '^TestCompiledWebPluginSessionTransport$' .)
   ```

## Rules

- **Fill requires a deliberate click on a Suggestion line in an open
  Price or Quantity Prompt** (ADR-0004). The player opens
  the prompt, accepts the value and confirms the Offer. Sidebar buttons talk
  only to the server, the Plugin session and the Browser.
- **The chatbox title keeps the game's text**; other plugins match it exactly.
  The Suggestion line is a sibling widget (`fill/OfferFiller.java`).
- **Personal reads pass `QfaPlugin.personalAllowed()`**, which opens
  only once this login's Character is detected and its partition is open.
- **Game-session state is one `GameSession` value**, changed only through its
  pure transitions via `updateAndGet`. Add a state or transition there, not a
  flag on the plugin.
- **A reply applies only under the binding it was sent for** (session
  generation and `PluginSession.isCurrent`). Every reset (tier change, binding
  change, logout) bumps the generation.
- **Links open only on the connected origin**, at the path the server returns,
  so the bearer stays out of the Browser and payments stay off the plugin.
- **Access credentials stay in memory.** Keep codes, verifiers, access tokens
  and the account hash out of files, logs, statuses and `toString`. RuneLite's
  LinkBrowser can log the authorization URL with its short-lived state and
  S256 challenge. Only the verified Linked device ID goes into configuration
  as a hint. See `auth/package-info.java` for the refresh credential.
- **A DTO changes with its fixture** in `src/test/resources/contract/` and the
  server's type; see that folder's README.

## Threads and processes

Game state (widgets, varcs, GE slots) belongs to the client thread; Sidebar
state to the Swing EDT. Hop with `ClientThread.invokeLater` or
`SwingUtilities.invokeLater`.

RuneLite windows share the saved connection under
`getPluginDirectory()/connections` (internal name `flip-copilot`). Leave
`legacyDataDirectory` unset. The first Connect starts a new session and
leaves old files untouched. Treat the refresh credential and pending request
ID in this directory as secrets, including in backups.

**Manual Hub review required.** `ConnectionStore` uses
`Filepath.Unchecked.getPath` only on the plugin root and its descendants.
RuneLite 1.13.10 lacks creation attributes and no-follow metadata on
`Filepath`. NIO creates the private directory, lock and temporary files with
POSIX modes or a Windows ACL at creation, checks ownership, permissions and
links, and reads file identity for the logout cache. Keep path construction,
channel reads, atomic moves, directory flushes and deletion on `Filepath`.

Offer evidence starts empty under `getPluginDirectory()/offers`. Recording
and delivery use only checked `Filepath` operations, including directory
flushes and atomic replacement. Leave the legacy directory untouched.
Each Character partition uses a separate lock file that is never replaced or removed, because data files
change by atomic rename and a lock on a renamed file excludes nothing. Test
with `CrossProcessConnectionTest` and `CrossProcessOfferEvidenceTest`.

## Game client gotchas

On login and world hops the client sends EMPTY offer callbacks as
placeholders. A slot is real only after a live callback while `LOGGED_IN`
(`offers/SlotReconciliation.java`).

## Sidebar

- Every widget follows the colour rules in `ui/PanelTheme.java`.
- One value per row, right-aligned to `GUTTER_PX`.
- Every label, value and header gets a tooltip in ASD-STE100 Simplified
  Technical English, passed through `PanelTheme.tooltip`.
- On a failed request, keep the last good display and show the Offline notice
  above it.
- Access and billing messages live in `ui/AccessGuide.java`.

## Tests

Script time and threads; never sleep. Use `SessionHarness` for anything through
the Plugin session and `AuthorizationHarness` for Browser authorization.
