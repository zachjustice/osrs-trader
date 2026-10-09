# Plan: address the review of 1b8d3c4 (#204 cutover defects)

## Problem

The two-axis review of `1b8d3c4` found one functional defect, some drift
between docs, tests and code, and gaps in #204's process criteria.

- **The CSRF fix misses the sign-in path (blocks cutover).** The server serves
  `/authorize` under `same-origin` only when it loads as a new page. After
  signing in, `AccountForm.jsx:29` calls `go(previewPath(handle))`. Because
  `/authorize` is a client route, `router.js` switches to it with `pushState`.
  The page keeps the `/login` page's `<meta name="referrer"
  content="no-referrer">`, so the Approve/Deny form POSTs still send
  `Origin: null`, and gorilla/csrf rejects them. Verified: nothing in
  `web/src` touches the referrer meta. This hits every first Connect and every
  Connect after logging out of the website. Playwright can't see it because it
  runs against Vite with mocked APIs. The Go e2e can't see it because its
  HTTP client sets `Origin` itself.
- **Header and doc drift.** `/authorize`'s policy is pinned only by a unit
  test. `vite.config.js`, the e2e isolation doc comment and the
  `handlePageShell` doc still say every page is `no-referrer`.
- **Fragile shell rewrite.** `bytes.Replace` on an exact attribute string does
  nothing, silently, if `index.html` changes, and the test uses a hand-written
  shell.
- **Plugin drift.** Mid-game Connect scenarios live in `OfferTrackerTest`, but
  the guide says `LoginReconciliationTest`. The exit budget reads
  `System.nanoTime()` directly, so it has no test. Moving to account-hash
  identity re-keys partitions, and nothing documents that.
- **#204 process.** Defects weren't filed as linked issues. HTTPS setup isn't
  written down. #203's "never on an HTTP authentication result" is now
  contradicted.

## Decisions

**D1. How `/authorize` gets its referrer policy on client-side navigation.**
Recommended: the policy becomes part of each client route, and `go()` loads a
new page whenever the current and target policies differ. Then the
server-rewritten shell is the only thing that ever sets `same-origin`, and
leaving `/authorize` in-app also returns to `no-referrer`. Rejected options:

- Rewriting the `<meta>` from the router on each navigation. Browsers do
  honour a changed referrer meta, but the header and the meta would then
  disagree, and the guarantee would rest on a client-side side effect.
- A global `same-origin` policy. That undoes #194's "no request sends a
  referrer" for every other page.

**D2. Partitions bound by username before the account-hash change.**
Recommended: no migration. The only installation logs in with a Jagex account,
which never bound anything by name, so migration code would be speculative.
Document the re-key and pin it with a test. Revisit only if a non-Jagex
installation exists.

**D3. #203's contract.** Recommended: amend it (a comment on #203) to allow
reconciliation on a Connect made while already in the game. Don't revert the
behaviour; #204's "game login reconciles without Grand Exchange interaction"
needs it.

## Changes

### PR 1: `/authorize` referrer policy on every path (web + server)

Fixes the CSRF defect, the header and doc drift, and the shell-rewrite smells.

1. **`web/src/routes.js`**: add `referrer: 'same-origin'` to `/authorize`, and
   say in the header comment that the default is `no-referrer` and must match
   `handlePageShell`.
2. **`web/src/router.js`**: export `referrerPolicy(pathname)`. `go()` calls
   `location.assign(to)` when the target isn't a route *or* its policy differs
   from `referrerPolicy(location.pathname)`. Otherwise it calls `navigate()` as
   today. Update `go()`'s comment.
   - Check every caller of `navigate()`. Nothing may `navigate()` straight into
     or out of `/authorize`; route those through `go()`.
3. **`web/vite.config.js`**: replace the static header with a small inline
   plugin that reads `routes.js`:
   - `configureServer` middleware sets `Referrer-Policy` per path;
   - `transformIndexHtml` rewrites the meta for `same-origin` routes.

   The dev server then behaves like `flip web`, so Playwright can see the
   defect.
4. **`internal/tradelog/web/web.go`**:
   - Merge `serveAuthorizeShell` and `serveNotFoundShell` into one
     `serveShell(w, r, status, referrerPolicy)`.
   - When the policy isn't `no-referrer`, fail closed if the meta wasn't found
     to rewrite: respond 500 and log. Don't serve a shell whose meta
     contradicts its header.
   - Rewrite the `handlePageShell` doc comment: one shell for every
     registered page, `/authorize` under `same-origin` and the rest under
     `no-referrer`.
5. **`internal/tradelog/web/policy_test.go`**: keep the existing test, and add
   one that runs the rewrite against the real `web/index.html` so the
   attribute string can't drift unnoticed. Add a case where the meta is
   missing and assert the 500.
6. **Playwright, `web/tests/authorize.pw.js`**: add a test that
   - starts at `/login?return_to=/authorize?request_id=…`,
   - signs in and clicks Approve,
   - intercepts `POST /api/auth/authorize/approve` and asserts its `origin`
     header is the page origin (not `"null"`).

   Add the same check for Deny, and a direct `goto(path)` case. This test
   must fail before step 2 and pass after.
7. **Playwright, `web/tests/isolation.pw.js:374`**: the journey at line 44 goes
   through `/authorize`, so "no request sends a referrer" will now fail.
   Narrow it to:
   - no request to another origin carries a referrer;
   - requests made from any page other than `/authorize` carry none;
   - `/authorize`'s own requests carry only a same-origin referrer.

   Keep the `document.referrer === ''` assertion wherever it still holds.
8. **Go e2e (`e2e/cli_web_account_isolation_test.go`)**, per #194's rule that
   header checks belong at the Go e2e level:
   - assert `GET /authorize` returns `Referrer-Policy: same-origin`;
   - assert its shell's meta says `same-origin` and still comes before the
     first script, stylesheet or icon;
   - change the doc comment at lines 23-24 from "asks for no referrer" to name
     the `/authorize` exception and why.
9. Run `go test ./internal/...`, the e2e suite, and `cd web && npx playwright
   test`. Then do a manual check with the operator: Connect while signed out,
   sign in, Approve.

### PR 2: plugin tests, exit budget, identity docs

1. **Reconciliation tests**: move `connectedInGame*`
   (`OfferTrackerTest.java:197,220,238`) into `LoginReconciliationTest`, so
   `runelite-plugin/CLAUDE.md:389` stays true. If they depend on
   `OfferTrackerTest`'s fixtures in a way that doesn't fit that harness, leave
   them and change the guide to name both classes. Fix the
   `OfferTrackerTest.java:79` comment either way.
2. **Exit budget seam (`OfferTracker.java:627-683`)**:
   - Add `LongSupplier nanoClock = System::nanoTime` next to `clock` and use
     it for the deadline and the remaining-time sums.
   - Skip `prepareDeferredObservationsOnClient()`/`persistSequenceGate()` and
     the push entirely when the deadline has already passed. Their fsyncs
     can't be interrupted, so don't start them with no budget left.
   - Tests: compaction using part of the budget leaves the rest for the push;
     compaction using all of it means no push is attempted.
   - Note in the Javadoc that the fsyncs are unbounded, and that the game
     thread blocks for up to 8s while the client is exiting.
3. **Identity re-key (D2)**:
   - Document in the `PartitionedOfferEvidence` class Javadoc and the guide's
     partition section that the character key is
     `characterIdentity(accountHash, username)`, and that a partition bound by
     username before 1b8d3c4 reports a different character.
   - Add a test pinning that mismatch.
4. **Known limit**: one guide line saying that a Connect made after the plugin
   was enabled mid-session has nothing to replay until each slot changes.
5. Run `cd runelite-plugin && ./gradlew test`.

### PR 3: HTTPS setup steps (#204 criterion 1)

- **`e2e/README.md`**: add a "Local HTTPS for RuneLite" section:
  - `mkcert -install`, then `mkcert <host>`;
  - the `FLIP_WEB_*` settings that point `flip web` at the cert and key;
  - importing mkcert's root CA into the JVM RuneLite actually runs (its
    bundled JRE's `cacerts` via `keytool -importcert`, or a trust store passed
    through the launcher's JVM arguments);
  - pointing the plugin at the HTTPS origin.
- State plainly that the plugin has no skip-verification option and the server
  no relaxed TLS. Don't add either.
- Check the setting names against `config` / `flip web --help` before writing
  them down.

### Issue-tracker actions (needs operator approval; these are outward-facing)

- File one issue per defect fixed in 1b8d3c4 (the six in its message), each
  linked to #204 and closed with a pointer to the commit.
- File the sign-in-path CSRF defect as its own open issue, linked to #204 and
  closed by PR 1.
- Comment on #203 with the amended rule (D3).

## Not doing

| Finding | Why not |
| --- | --- |
| Divergent Change (one commit, five fixes) | Already on `main`; the follow-ups above are split by concern instead. |
| GameState checks in five places across two classes | A real smell, but a refactor of its own; worth a separate issue if the lifecycle changes again. |
| Primitive Obsession in `characterIdentity` | The String is digested as soon as it's used; a type adds little beyond the D2 docs. |
| `connected()` returning a flag | Documented; a single caller. |
| JSON 404 when `index.html` is missing | Goes away with `serveShell` in PR 1. |

## Order

Merge PR 1 first; #204's cutover can't go ahead without it. PR 2 and PR 3 are
independent of PR 1 and of each other. File the issues before cutover resumes,
as #204's last criterion requires.
