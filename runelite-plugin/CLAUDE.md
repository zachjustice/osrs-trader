# CLAUDE.md (runelite-plugin/)

## What this is

Flip Copilot is a RuneLite plugin. RuneLite is a third-party OSRS game
client. The plugin shows the `flip` CLI's live shortlist inside the game
client and reads Grand Exchange offer data from the game.
Domain vocabulary is in the root `CONTEXT.md`.

## Rule: no automatic fills

See ADR-0004 (`docs/adr/0004-never-auto-fill-a-ge-box.md`) for why. Fill
and Focus run only from a hotkey press or a button click — do not add code
that fills a box or opens a prompt without a direct user action.

## Screens and UI parts

Use these names for game screens and plugin UI parts. Do not use other
names for these same parts. Concept definitions are in `CONTEXT.md`; the
notes below are the exact strings and code hooks needed to match them at
runtime.

**Game screens and dialogs.** GE Overview, Slot, Offer Setup screen,
Chatbox, Price Prompt, Quantity Prompt, Item Search screen, and
search-suggestion row are defined in `CONTEXT.md`, including the exact
game title text the plugin matches against ("Set up offer", "Set a price
for each item:", "How many do you wish to buy?").

**Sidebar.** See `CONTEXT.md` for what it shows. Skip and Refresh are the
only trading buttons, because both only ask the server for a fresh shortlist —
neither writes to a live Grand Exchange box. The connection card's buttons
(`ui/ConnectionCard.java`) only talk to the Plugin session, the Browser and the
server; they never touch the game. Filling a price or a quantity
stays hotkey-only (ADR-0004): a button that writes into a live Grand
Exchange box is one stray click from a real offer. Do not add a fill
button. `ui/PanelTheme.java` holds the Sidebar's colours and fonts and
states the two rules every widget follows: blue always marks the low side
of a spread and orange the high side, and gold always marks money the
operator is being asked to commit. Read it before you add a widget.

**Trade card.** See `CONTEXT.md` for what it shows. It also shows the item
icon, the item name, and the Spread Rail above its four label/value groups
(order to place, what the model expects if it fills, the wiki's live
prices, the operator's own last trades). Every group shares one horizontal
gutter (`GUTTER_PX`) so all values right-align to a single column. Put one
value on one row. Do not put two values on one row.

The card also renders for an item with no fitted buy/sell plan at all (too
little price history, or genuinely no profitable spread) -- the order-to-place
and if-it-fills rows show a dim dash instead of hiding the whole card, so the
operator viewing an unprofitable item's offer still sees its insta prices,
their own last trades, and (if the item fails a shortlist check) the
rejection reason. Max buy limit does not depend on a fitted plan and always
shows a real number.

The "Buy at" row's colour carries a second meaning beyond the buy/sell-side
rule below: blue when the trade is estimated profitable, gold (`EVEN`) at
breakeven, red (`LOSS`) when unprofitable -- the same colours
`SellOfferHighlighter` already paints in-game against break-even, reused here
against the current recommended sell price instead. See `ui/PanelTheme.java`'s
rule 1 for why this doesn't conflict with "blue always means the buy side."

**Stats card.** See `CONTEXT.md` for what it shows. A picker at the right
of its header sets the time range: All, Session, 1hr, 12hr, 24hr, and 1
week. Session starts at each login; a world hop does not start a new
session.

The card counts flips only. A flip is one buy matched to one sell of the
same item. The server does this match and the plugin does not repeat it: the
plugin reads `GET /api/flips` and keeps the lots in `ui/StatsLedger.java`,
sorted by sell time with running totals. A range is then a search, not a
scan, so a change of range makes no request. The plugin reads the server
again at startup and whenever a session connects. A sale of an item the
operator did not buy, such as loot, is not a flip. The card does not count it.

**Spread Rail.** See `CONTEXT.md` for what it shows (`ui/SpreadRail.java`).
Grey ticks mark the wiki's insta-buy and insta-sell prices; a gold tick
marks the break-even price. The rail paints a legend below itself that
names each tick it drew, and only the ticks it drew. The rail's axis spans
only the marks it draws (`SpreadRail.range`).

Break-even on the trade card is worked out from the operator's held buy
price (`offers/Holdings.java`), else from the card's own buy price. Held wins
because a sell is judged against what was paid; the client's price, not the
server's `last_buy_price`, because the server learns of a new buy late. The
fallback keeps a buying card informative, and after a full sell it keeps an
old, far-off break-even from stretching the rail. A card showing the fallback
is a recommendation the operator never used, so nothing treats it as their
profit: the in-game highlighters colour only against `LastBuyPriceCache` and
draw nothing without a last buy.

**Help text.** Every label, value, and section header in the Sidebar carries
a tooltip. Write each tooltip in ASD-STE100 Simplified Technical English:
one idea to a sentence, active voice, present tense, common words. Pass the
text through `PanelTheme.tooltip`, which puts each sentence on its own line.
Give a new row help text when you add it.

**Message card.** See `CONTEXT.md`. Triggers: no candidates, no quote for
the open offer, or a quote still loading. Shows a title and one line
telling the operator what to do next. A `free_exhausted` answer replaces the
candidate with the sell actions left for buys counted against the Free
allowance, or with "Upgrade to see more", the reset time and an Upgrade button
that opens the website's billing page. The first exhausted answer drops every
held buy advice (pin, shortlist, Quotes, highlighter prices) and moves the
session generation on, so a buy answer asked earlier cannot return.

**Access and billing.** `ui/AccessGuide.java` is the one place each access
and billing state gets its message and remedies; the Message card shows its
remedies as buttons and the Connection card its note and first remedy. The
plugin keeps the Character's latest access (`FlipCopilotPlugin.currentAccess`)
from detection and from every advice answer, including the `character_inactive`
403, so a payment, grace expiry or website reassignment shows on the next
request. An inactive Character loses all advice, sell guidance included, the
same way exhaustion drops buy advice. A billing notice beside usable advice
(payment pending or failed, renewal grace with its deadline) sits above the
trade card without replacing it. Upgrade and Fix payment ask
`POST /api/characters/{character_id}/billing-contexts` for this window's own
Character and open only the returned billing path on the connected origin: the
Browser never holds the bearer and the plugin handles no payment. A pending
payment offers no upgrade.

**Offline notice.** See `CONTEXT.md`. A healthy connection shows no badge.
A failed poll only shows this notice; it never blanks the trade card,
because the operator may still be reading those numbers.

Run `./gradlew panelPreview -Pout=<file>.png -Pmode=candidate|quote|empty|slots-filled|offline|stats`
to paint the Sidebar to a PNG and check a layout change without a game
client (also `offline-session`, `not-connected`, `decision-refused`, `unresolved`, `exhausted-sell`, `exhausted-upgrade`, `access-inactive`, `billing-grace`). `-Pmode=session-connect|session-approve|session-connected|session-device|session-paused|session-reconnect`
paints the connection card in each state.

## Behavior terms

**Trade horizon.** See `CONTEXT.md`; tiers are `ui/TradeHorizonTier.java`'s
30/60/240/480 minutes. The picker sits in the actions row, next to
Refresh, because the pick changes what the trade card shows — it is not
in the Stats card header, since the Stats range only changes how you read
what already happened.

The plugin holds the tier list as constants; the server has no endpoint
that lists its tiers, and a tier the server does not have gets a 422 on
purpose — do not make the plugin pick a near tier instead.

A tier change is a new question, so the plugin drops the whole showing
session before it asks again: the skip set, the pin, the shortlist, the
viewing item's quote, and the quote cache. The plugin also bumps
the session generation (`RecommendationSession.generation()`), so a reply
already in flight under the old tier is dropped when it lands instead of
writing the old tier's numbers under the new tier's label.

**Candidate, Skip pointer, Viewing item, Fill, Focus** — defined in
`CONTEXT.md` (Fill's rationale is ADR-0004).

**Suggestion line.** See `CONTEXT.md`. The plugin drops the parentheses
when the user has not set a fill hotkey.

**Break-even price.** See `CONTEXT.md`. The plugin colors game text blue
above this price, red below it, and gold at this price.
`SellOfferHighlighter` and `GeOverviewHighlighter` paint this on the Offer
Setup screen and the GE Overview's 8 slots.

On the buy side there is no cost basis yet, so the same colors mark a
different price: `BuyOfferHighlighter` colors the buy price on the Offer
Setup screen against the after-tax proceeds of the algorithm's current
recommended sell price for that item (`GET /api/quote/{item_id}`, cached by
`QuoteCache`) -- blue below that price, red above, gold at it, no color if
the algorithm has no live quote for the item. Lower is the profitable
direction for a buy price, so the color rule is the mirror image of the
sell side's.

**Last buy price.** See `CONTEXT.md`. Used to compute the sell-side
break-even price.

`LastBuyPriceCache` and the Stats card read through `PersonalPortfolio`: `GET /api/last-buy/{item_id}` and `GET /api/flips`
(no query) with the session bearer and nothing that names an owner. Prices
are cached until a reset or a buy the client saw complete; the Flips reply
becomes the `StatsLedger`, so a Stats range still makes no request. An
Account, Linked device or origin change clears both and drops replies in
flight. A current 401 renews the connection, 403 pauses, and 503, 429 or a
network failure keep the last good display behind the Offline notice. A read's
in-flight marker settles under the Portfolio epoch whatever its bearer, so a
reply landing after a renewal never blocks the next read; only the current
bearer's data applies. `GET /api/tax-config` stays public: it carries no
credential, even while connected. With no Server address set, nothing is read
and the rules cache stays empty.

**Recommendations.** See root `CLAUDE.md` and `CONTEXT.md`. The plugin asks
the server for a Recommendation on the events that can change one (the panel
opening, a skip, an offer placed, filled or cancelled, a login) and, as a
catch-all, every ten minutes.

**Authenticated transport.** `FlipApiClient` is the plugin's only server
transport, and every call but the public `GET /api/tax-config` carries a
`PluginCredential` bearer. There is no unauthenticated request path and no
host/port setting: the one server setting is the origin. The calls
(`PersonalRecommendations`, `PersonalQuotes`, `PersonalPortfolio`,
`EvidenceDelivery` and `SessionSlotReader` are their callers):

- `fetchRecommendations(credential, RecommendationPoll, cb)` POSTs the strict
  body (`RecommendationRequest`: `gold`, `slots`, and `skip`, `holding`,
  `horizon_minutes` only when set) and replies with a `RecommendationSet`
  (`recommendation_id`, `score_generated_at_ms`, `requested_at_ms`, all
  Unix-millisecond fields). Build a **new `RecommendationPoll` for every
  logical poll** (a fresh `Idempotency-Key`) and pass the **same one again** only
  to retry that poll after a transport failure, 429 or 503: the server then
  returns the stored answer instead of saving a second Recommendation. The
  same key with other inputs is a 409.
- `fetchQuote(credential, item, horizon, gold, slots, cb)` requires all three
  query members; there is no overload that omits one.
- `postDecision(credential, DecisionSubmission, cb)` requires a `decision_id`
  and the `recommendation_id` from the `RecommendationSet` that showed the
  numbers. Retry by sending the same `DecisionSubmission`.
- Failures are `TransportException`s: `SCOPE` (403, the credential lacks
  `recommendations:read` or `decisions:write`), `CHARACTER_INACTIVE` (403
  `character_inactive` from an advice route, carrying the Character and its
  access; the session keeps running), `CONFLICT` (409, start a new
  poll or decision), `RATE_LIMITED` (429, wait `retryAfterSeconds()`),
  `UNAVAILABLE` (503, no usable Market Snapshot yet), `NOT_FOUND` (404), plus
  the earlier kinds. `code()` carries the server's machine-readable code.

The response and request DTOs are held to
`src/test/resources/contract/*.json` by `PluginDtoContractTest`; the same
bodies are compared with a compiled server by
`e2e/cli_web_plugin_dto_contract_test.go`. Change a DTO, a fixture and the
server's response type together.

**Browser authorization.** `auth/BrowserAuthorization` is the RuneLite half
of Authorization Code + S256 PKCE for the public client
`flip-runelite` (one-hour access; the server half is `GET /api/auth/authorize`
and `POST /api/auth/token`).
`connect(origin)` binds one ephemeral numeric-loopback listener (`127.0.0.1`,
then `[::1]`; never a wildcard), opens the authorization URL through
`LinkBrowser`, accepts one validated `GET /callback`, exchanges the code over
HTTPS, and keeps the access credential only in memory
(the refresh credential is saved privately per origin). Read `auth/package-info.java` for
the invariants. Rules a change must keep:

- A bind failure creates no attempt. `LinkBrowser` reports no failure to
  open, so every `AWAITING_BROWSER` status carries `copyableUrl()` while the
  listener is up.
- Repeated Connect supersedes the old attempt. Cancel, the two-minute
  deadline, logout, shutdown, denial and success each close the listener and
  drop the verifier and state. A late callback, deadline, launcher failure or
  exchange reply from an ended attempt does nothing.
- The access credential is memory-only; expiry (`credential()` turns null),
  `invalidate()`, `logout()` and an origin change drop it. The refresh
  credential, verified Linked device, revision and pending
  `refresh_request_id` live in one private file per origin
  (`SavedConnections`/`ConnectionStore`). Startup and an origin change resume
  through one locked refresh and bind only if `/api/me` names the saved
  device; shutdown keeps the file, Log out removes it for the installation.
- An interrupted refresh is recovered, never re-sent under a new ID. A
  pending `refresh_request_id` on disk is resumed as is after a timeout, lost
  answer, failed replacement write or restart; the server returns the same
  successor for 24 hours. A failed pending write sends nothing. An unusable
  success, a 429/5xx (including the server's `503 temporarily_unavailable` for
  an unavailable recovery key) or a failed read or write keeps the file and its
  pending ID (`UNREACHABLE`, Check again). A recovered answer without
  `access_token`/`expires_in` (`TokenRefresher.Outcome.Kind.REFRESH_ONLY`) is
  saved like a full one, then rotated once more under a fresh ID before
  `/api/me`; `SavedConnections.MAX_SENDS` bounds this. `invalid_grant` for a
  resumed pending ID is `Outcome.RECOVERY_INTERRUPTED` (recovery is no longer
  possible), distinct from `SIGNED_OUT`. An ordinary saved connection resumes for
  30 days of idleness; interrupted recovery lasts up to 24 hours and can end
  earlier on revocation.
  In-process renewal before expiry, after sleep and on a current 401 is in
  `PluginSession`; Log out is below.
- Every RuneLite process of one installation shares the saved connection,
  each with its own in-memory access credential; a peer's refresh never ends
  another's, and a new process joins by refresh, never another approval or
  family. The sibling lock file is never replaced or removed; each operation
  rereads the file once it holds the lock and runs whole under it. A lock held
  elsewhere defers the work (`UNREACHABLE`); one that cannot be taken is a
  storage failure, never an unlocked refresh. Connect reads its baseline
  revision (`SavedConnections.revision`) on the storage executor before the
  Browser opens and holds no lock while it is open; it saves before binding,
  and only if that revision is still current. Otherwise the save is
  `Result.OBSOLETE`: its own unused server session is ended with its own access
  credential and the session resumes the newer connection. A device-mismatch
  cleanup removes only the revision it resumed and rereads a newer one. A
  connection saved where none is starts at a random revision, so a removed and
  recreated file never repeats one a peer remembers. `SharedConnectionTest`
  drives two sessions over one installation;
  `CrossProcessConnectionTest` runs real JVMs (`ConnectionPeer`) through
  simultaneous starts, deaths at each persistence boundary, delayed answers,
  late approvals, stale cleanup and failed locks; `PrivateStorageTest` holds the
  Windows ACL and POSIX model choice.
- The Linked device ID in `LinkedDeviceHints` is an untrusted hint.
  `BrowserAuthorization` reads it and never writes it; `PluginSession`, after
  `/api/me` verified the device, is the only writer.
- Never log or print a code, verifier, state or token. The one accepted
  exception is RuneLite's own `LinkBrowser` log line, which holds the
  authorization URL and so its `state` and `code_challenge`: state
  is a two-minute CSRF nonce. Tests drive the flow
  with `AuthorizationHarness` (real listener, scripted scheduler, Browser,
  exchanger and clock) and never sleep.

**Plugin session.** `auth/PluginSession` wraps `BrowserAuthorization` in the
session lifecycle every personal API consumer uses. The **Server address**
setting (`serverOrigin`) names the origin it connects to and is the plugin's
only server setting. Empty is a disconnected session with no origin
(`Phase.DISCONNECTED`, `SessionView.origin()` null): the Sidebar says to set
the address, Connect is unavailable, nothing is read from or sent to a server,
and nothing is recorded. There is no unauthenticated mode.
Rules a change must keep:

- `ServerOrigin` is the only origin rule: https, or explicit http on
  `127.0.0.1`/`[::1]`; no user info, query, fragment or path; equivalent
  spellings are equal. A change of origin drops the credential, bumps the
  generation and selects that origin's own device hint.
- After every authorization the session calls `GET /api/me` and binds only a
  complete Plugin identity (`PluginIdentity.parse`). It remembers the verified
  device ID per origin and offers it as the hint next time. A different device
  in the answer is `DEVICE_CHANGED`: nothing is bound until the operator picks
  Use new device or Keep old device.
- A personal request takes its bearer from `authorization()` (null unless
  `CONNECTED`), reports a 401 with `reportUnauthorized` and a 403 with
  `reportForbidden`, and applies its reply only if `isCurrent`. A minute before
  expiry (half the lifetime of a bearer issued for under two minutes), on first
  use after sleep, and on a current 401, the session pauses personal traffic
  and renews through `SavedConnections`. Concurrent calls share that operation;
  a stale 401 cannot sign out its successor. While it renews or waits to retry,
  `RESUMING`/`UNREACHABLE` snapshots still name the verified Account and device
  (`SessionView.renewing()`): the plugin keeps that binding, its last good
  display, the Offer Tracker's recording and held Decisions, and resets only on
  a terminal or changed binding. An unusable answer keeps the saved credential
  and pending request ID and retries with bounded jittered backoff;
  `Retry-After` is the earliest moment for the timer and Check again alike. A
  refresh refused with another 4xx (not 408 or 429) is `INCOMPATIBLE_SERVER`:
  same retention, with advice to check the Server address and versions. A new
  bearer is bound only after `/api/me` verifies the original Account and Linked
  device. A 401 for that successor within a minute is `AUTHENTICATION_FAILED`:
  the saved credential stays, personal traffic waits, and the next check waits
  a backoff that grows with each such refusal. Only a definitive
  `invalid_grant` or mismatched identity removes it and requires Reconnect.
- Every async exit carries its attempt or generation. Operator actions and
  Browser statuses run on the session's own background thread (never a
  direct executor: statuses arrive under the authorization lock); Sidebar
  snapshots (`SessionView`) go out through `SwingUtilities.invokeLater`.

Tests drive the whole flow with `SessionHarness`: a scripted loopback server
for `/api/auth/token` and `/api/me`, the real listener and OkHttp calls, the
device hint in a temporary file, and hand-run executors, scheduler, clock and
Browser. `PluginSessionTest` holds the scenarios; `SessionRedactionTest`
proves the bearer reaches no log, file, snapshot or `toString`.

Log out (`PluginSession.logout()`) is installation-wide. It bumps the
generation and clears the credential and the Account from the Sidebar first.
On the storage executor, under the shared lock (waiting out a peer's refresh,
up to `SavedConnections.LOGOUT_LOCK_ATTEMPTS` lock waits),
`SavedConnections.logout` durably writes the non-secret logout tombstone
(`<key>.logout.json`, a revision above every earlier one), then removes the
saved credential whatever its revision. Once the Sidebar shows the logout,
`OkHttpTokenRevocation` sends that credential to `POST /api/auth/revoke`
(`client_id`, `token`, `token_type_hint=refresh_token`; no bearer, cookie or
redirect), which ends its family without an access credential, even when it
is the consumed predecessor of an interrupted refresh. With nothing saved,
`OkHttpSessionLogout` sends the captured bearer to `POST /api/auth/logout`
instead. No credential is kept to retry. The answer never re-enables personal
traffic; a failure only sets `LOGOUT_UNCONFIRMED` ("revoke this Linked device
under Devices on the website"), and only while no later action has bumped the
generation. The Linked device hint and durable queues stay, so the next Connect
offers the same device.

Other processes compare the tombstone with the one they last saw under the
lock (`SavedConnections.loggedOutSince`, an unlocked read cached by file
attributes): `authorization()` returns null and logs that process out before
any further personal request, binding refuses, and a resume reports
`Resume.Kind.LOGGED_OUT` before sending anything. A request already in flight
may finish; its reply is no longer current. A Connect whose baseline predates
the tombstone saves nothing (`Result.LOGGED_OUT`) and ends its own server
session; one begun after it saves above the tombstone. A saved connection at or
below the tombstone (a logout that died before removing it) is removed
unrefreshed. `SharedLogoutTest` drives two sessions through expired and missing
access, interrupted refresh, a peer's refresh holding the lock, stale and later
Connects, offline logout and restarts; `CrossProcessConnectionTest` repeats the
lock, observation, stale Connect and crash cases across real JVMs.

**Personal Recommendations and Decisions.** `PersonalRecommendations` is the
only caller of `POST /api/recommendations` and `POST /api/decisions` with the
session's bearer. `PersonalRecommendationsTest` drives
it through `SessionHarness`. Rules a change must keep:

- Each logical poll is a new `RecommendationPoll` (a fresh `Idempotency-Key`);
  only a transport retry (network failure, 429, 503, 5xx, at most
  `MAX_ATTEMPTS` sends) passes the same one again. A newer poll cancels the
  older one's retry and its reply is dropped. A Decision retries the same
  `DecisionSubmission`, so its `decision_id` survives; a 409 or 404 reaches
  `Listener.onDecisionRefused` (the Sidebar's "Decision not saved" notice) and
  is never sent again.
- The poll sends what the game shows: inventory coins, free Slots, standing buy
  item ids (`holding`), the session skip set and the selected tier. It waits
  for the first complete Grand Exchange and coin read after login instead of
  guessing; zero gold, zero free Slots and an empty Suggestion list are valid
  and show the Message card (`showNoCandidates` / `showAllSlotsFilled`).
- A Decision echoes the `recommendation_id` of the answer that showed the
  numbers (`RecommendationSession.PendingDecision.sourceId`, kept per pin; a pin
  that dropped out of the newest answer keeps its older one) and the buy,
  sell, quantity and net values on the card.
- A reply applies only if `PluginSession.isCurrent` (Account, Linked device,
  origin), the plugin's session generation and the tier match, and no newer poll
  exists. A Decision retry also needs `isCurrent`, so it never goes out under
  another Account's bearer.
- 401 goes to `reportUnauthorized` (silent renewal). A Decision refused with
  401 (current or already-replaced bearer), or made while the bearer renews, is
  held with its origin, Account and device and sent by `resumePending` under
  the verified successor, same `decision_id`, within `MAX_ATTEMPTS`, only while
  that binding, the session generation and the tier still match. A
  `character_inactive` 403 goes to `Listener.onInactive`; any other 403 goes to
  `reportForbidden` (the session pauses; nothing personal goes out until it
  resumes), 429 waits `Retry-After`, and 503 or a network failure shows the
  Offline notice over the last good card (`showPersonalUnreachable`).
- A change of bound Account, Linked device or origin, or a logout,
  drops the showing session (`resetShownRecommendations`, driven by
  `bindingOf`). A Connect in progress changes nothing until another Account
  binds; an in-place renewal changes nothing at all.
- The pinned and viewing quotes come from `PersonalQuotes` (below).
- Nothing here reads the game client or touches a Grand Exchange prompt. Fill
  and Focus stay direct-action-only (ADR-0004).

**Personal Quotes.** `PersonalQuotes` is the only caller of `GET
/api/quote/{item_id}` with the session's bearer. `QuoteCache` (the in-game
highlighters and the shifted-offer overlay) reads through it
(`QuoteCache.PersonalSource`), and so do the Viewing item's and the pinned
item's Quotes in `FlipCopilotPlugin`. `PersonalQuotesTest` drives it through `SessionHarness` with a
hand-moved clock. Rules a change must keep:

- The request carries `horizon`, `gold` and `slots` from the game (coins and
  free Slots, never guessed: nothing goes out until the first complete read
  after login) and the bearer. It never carries an owner.
- A Quote is cached 60 seconds per item, horizon, gold and slots (the Account
  is the cache's binding). A hit makes no call and identical requests in
  flight are one call. Distinct items go out concurrently. A shown view asks on
  every redraw and so refreshes at most once a minute.
- The server's allowance is 30 a minute, burst 10, per Account, and the plugin
  cannot tell which Quotes spend it. A local token bucket (`BURST`,
  `REFILL_MS`) keeps a changing live context inside it; a request it holds
  back is not queued, the next `get` asks again.
- A 429 suppresses every Quote call, for every item, for `Retry-After` (60
  seconds when absent). A 503, other 5xx or network failure keeps the last good
  Quote for that item and horizon, waits `FAILURE_COOLDOWN_MS` and shows the
  Offline notice; any other refusal (404) waits out the cache window. 401 goes
  to `reportUnauthorized`, 403 to `reportForbidden` (no more Quotes until the
  session resumes).
- `reset()` (a tier change, or `resetShownRecommendations`) drops the cache and
  every reply in flight. A change of Account, Linked device or origin seen by
  `get` does the same and also forgets the back-off and the bucket. A reply
  applies only under the epoch and `PluginSession.isCurrent` it was sent under.
- A view never waits on a Quote that is not coming. When `get` returns null
  with nothing in flight, either `failure()` says why (a request outside the
  server's bounds is refused before it spends a token) or one redraw is
  scheduled for when the bucket or a 429 lets the request out. A `reset()`
  that drops a reply in flight redraws once.
- A Quote never reads the game client or touches a Grand Exchange prompt.

**Character detection.** `CharacterDetector` is the only caller of `POST
/api/character-detections`; the server links an Account's first Character
from it and answers every later one (see `character_detections_api.go`).
`CharacterDetectorTest` drives it through `SessionHarness`;
`CharacterDetectionLoginTest` drives the real plugin wiring and Sidebar.
Rules a change must keep:

- A login transition or plugin startup while `LOGGED_IN` establishes the game
  session. Detection waits for a validated game tick, then waits up to
  `CHARACTER_NAME_WAIT_TICKS` for the local player's name before sending
  `display_name: null`. A hop or return from connection loss retires advice
  and rearms detection for the same Stats session. A login screen ends that
  session; a new login starts a new Stats range.
- Eligibility and account hash are checked throughout the observed game
  session, including one that started before the plugin. Only
  `RuneScapeProfileType.STANDARD` outside seasonal, Deadman, beta, tournament
  and no-save worlds reports, and never with hash -1. A switch to an
  unsupported mode retires advice and recording; returning to an ordinary
  world rechecks the Character. A changed hash does the same without needing
  a game-state transition.
- Membership comes from the settled membership-days signal, separate from the
  world's slot restriction. A positive signal reports `member`; zero must
  persist for `MEMBERSHIP_ZERO_WAIT_TICKS` before reporting `f2p`, since login
  and hops can briefly show zero for members. Until it settles, detection and
  advice wait.
- The hash goes out as the canonical decimal string and nowhere else:
  `CharacterDetectionRequest.toString` omits it, and no file, credential,
  Linked device or Plugin session holds a current Character.
- Each observation is answered once for its current game context and binding.
  A renewal sends nothing more; a new binding clears the card's Character and
  sends again; the login screen forgets it. 401 and 403 go to the session and
  the next connected view sends again; 429, 503, 5xx and network failures
  retry after `Retry-After` or 15 seconds, at most `MAX_ATTEMPTS` sends; any
  other refusal or a malformed answer (including a `website_path` off the
  connected origin) is not retried.
- The Connection card names the Character only while `CONNECTED`; an
  unlinked one reads "Not linked", says to confirm it on the website and offers
  Confirm on website. That opens the answer's `website_path`, which carries
  the pending connection's handle, on the connected origin only: a path that
  resolves elsewhere opens nothing.
- An answer naming a Character, assigned or inactive, points this window's
  `FlipApiClient` at it (`DetectedCharacter`, in memory only), so an inactive
  Character still records and delivers its Offers; a new observation, the login screen
  or a new binding clears it before anything else. Every Portfolio request
  goes under `/api/characters/{character_id}`, none goes before detection
  names a Character, and a 200 whose `character_id` is not the requested one
  is `MALFORMED_RESPONSE`. `CharacterScopedTransportTest` pins every route.

**Offer Tracker.** See `CONTEXT.md`. It records only into a connected
partition (`PartitionedOfferEvidence`): one per canonical origin, Account
and app Character ID, under
`~/.runelite/flipcopilot/authenticated`, so several Characters record side by
side on one installation and every event keeps the Character it was recorded
for. A Character's partition carries across re-links, so the Sidebar's held
buy (`offers/Holdings`) and its break-even survive a new Linked device.
Recording starts only from the Character detection named for this login
(`OfferTracker.connectedInGame`); with no connected session, before detection
or for a Character the website has not linked, it keeps nothing and writes no
file. It reads, writes and uploads no
other file: the Offer History File (`trades.json`), its write-ahead log and the
old unowned outbox, dead-letter and sequence files belong to the removed
no-login mode, and the plugin ignores any an earlier install left behind
(`OfferTrackerTest.recordingNeverTouchesTheFilesTheRemovedLocalModeKept`).
Observation times are client observation times, not exact game-server fill
times. Only a server acknowledgement removes a partition's queued event; a
permanent rejection is written in full to the partition's dead letter first.
See the root `CLAUDE.md` for the observation ledger.

**Evidence delivery.** `offers/EvidenceDelivery` drains every Character
partition of the live credential's Account to
`POST /api/characters/{character_id}/offer-observations`, each to the Character
it was recorded for, never the one detected now: queues drain while another
Character is in the game or the game is logged out, and a Character whose
assignment ended still receives its history. Ordinary checks wait five minutes
plus fresh random jitter of 0–30 seconds after the entire previous pass finishes,
including all batches or an empty check. This gives new Offer Observations time
to accumulate after delivery and spreads clients' upload load. Startup and
connection attempt queued delivery immediately. Game login/logout, completion,
cancellation, collection, replacement and reconciliation-discovered history also
start prompt delivery; ordinary posting and partial fills batch. Every completed
immediate or retry pass restarts the ordinary wait. Retries remain bounded at
2, 5 and 15 seconds, with Retry-After taking precedence; the ordinary timer
neither interrupts a pending retry nor resets its budget. After exhaustion,
the next ordinary attempt waits five minutes plus fresh jitter, or longer to
honor Retry-After. Empty checks send no HTTP request. Shutdown cancels scheduled
delivery and leaves the durable queue for restart or reconnection.
`EvidenceDeliveryTest` drives it through `SessionHarness` with a real
`OfferTracker`; `EvidenceBatchTest` holds the server's real limits;
`CrossProcessOfferEvidenceTest` runs real JVMs (`OfferEvidencePeer`) on one
partition. Rules a change must keep:

- The partitions come from the live credential's Account only. Another
  Account's partition is never read, sent, removed or dead-lettered; it stays
  paused and intact until its own Account connects, and with no connected
  session (a revoked or logged-out one) nothing is read. Which device uploads
  a queued event is the credential's, not the event's: a revoked device's
  leftovers go out under its successor.
- A batch is a prefix of one partition's queue within 1 MiB, 1,000 Parents and
  5,000 Observations (`EvidenceBatch`), with one recorded Parent per Offer.
  Nothing queued is edited: retries and new cuts send the same event IDs,
  Parents, sequences and timestamps.
- The `MAX_BATCHES_PER_PASS` budget is the device's, shared by its Characters:
  a pass takes one batch from each partition in turn and the next pass starts
  after the partition served last, so no backlog starves another Character. A
  refusal about one partition (404, 409, 413/422, a malformed answer, an
  unreadable file) stops only that partition for the pass and the pass ends
  `RETRY` or `STORAGE_FAILED`.
- Only IDs a committed acknowledgement names leave the queue, only the queue
  the batch was read from, and only while `PluginSession.isCurrent` still holds
  for the session that sent the batch. An unresolved event is kept in
  `offer-observations.unresolved.jsonl` (`retained_not_counted`) before it
  leaves; nothing reads that file back into Offer state, and the Sidebar only
  shows its count. A rejection, and a head event too large to send alone, is
  written in full to the partition's dead letter first. A failed write keeps
  the event queued.
- 401 → `reportUnauthorized`, 403 → `reportForbidden`, 429 waits
  `Retry-After`; 503 and other 5xx, network failure, timeout, shutdown and a
  session change end the pass and keep everything queued. A pass sends at most
  `MAX_BATCHES_PER_PASS` batches within `PASS_BUDGET_MS`; game logout only
  starts one, on the deliverer's own thread.
- RuneLite processes share partitions. Queue appends, reads and rewrites, the
  sequence checkpoint and the snapshot hold the partition's file lock
  (`OfferObservationOutbox.lock`, a sibling `offer-evidence.lock` that is never
  replaced), which the recorder holds across an append and its checkpoint and
  the deliverer while reading a batch and while removing its IDs. A batch is
  read, sent and applied under the partition's delivery lease
  (`tryDeliveryLease`), which one process holds at a time; a partition another
  process is delivering is skipped (`MORE_PENDING`). The unresolved and
  dead-letter files are written only under that lease, each acknowledgement's
  records as one list (one write, one force) outside the file lock, so the
  client thread's next append never waits on those fsyncs. A checkpoint covers
  every queued sequence before its event can leave, so a death between an
  append and its checkpoint never loses a sequence.

**Login reconciliation.** When detection names the Character after a game
login, hop, return from connection loss or first Connect while in the game,
the Offer Tracker starts a delivery pass without waiting on it, then
reads `GET /api/characters/{character_id}/slots` through `offers/SessionSlotReader`, and
`offers/SlotReconciliation` reconciles the eight slots against it.
Two classes cover it, each with the harness that fits: `LoginReconciliationTest`
(the real session, slot reader and a game-state stand-in that fails on any
other client call) holds the reconciliation scenarios, including the mid-game
Connect ones, a return after play without the Plugin and two installations on
one scripted server; `OfferTrackerTest` holds the tracker-level cases
(`connectedInGame*`, `isRecording`, the Character partitions). Rules a change
must keep:

- A slot is initialized only by a live offer callback while logged in. The
  array the client holds at login and EMPTY callbacks while loading or hopping
  are placeholders, not empty slots. Nothing is recorded until all eight are
  initialized and the read has answered; an unreconciled slot records nothing.
  A mid-game Connect initializes each slot from its latest live callback since
  the last context boundary (`OfferTracker.connectedInGame`), never from the
  client's array or a callback delivered while the game is not `LOGGED_IN`.
- The first Connect while in the game may start recording, because no login
  transition follows it. A hop and return from connection loss retire the
  recording; detection then starts a fresh slot read without starting a new
  Stats session. A later authentication result for the same identity
  (`OfferTracker.connected` returns false), a delivery retry and a Connect
  while recording (`isRecording`) start no additional read.
- A hop (`HOPPING`), login screen, Character retirement and unsupported-mode
  exit clear saved callbacks, so reconciliation replays only callbacks from
  the current eligible context. A Plugin enabled mid-session has
  no callback history at all. A slot with no valid live callback
  stays uninitialized until its own callback arrives, and nothing is recorded
  until all eight are initialized and the read has answered. A Connect does not
  make all eight slots available at once.
- The partition is the detected Character's app ID. Its marker also keeps a
  digest of the local recording key (`account:<hash>`, never sent); a
  detection that pairs the directory with another key is refused, not merged.
  Reconciliation sees only that Character's local Offers and Slots, so another
  Character played on this installation in between is neither continued nor
  departed. Creating a partition's marker holds the Account's
  `account-character-binding.lock`; another process holding it is
  `bindingBusy`, retried from the client thread without waiting on it.
- `FlipCopilotPlugin.personalAllowed()` is the one gate: `currentLiveContext()`
  (so every Recommendation poll and Quote, including the in-game highlighters'
  through `QuoteCache`), `reportDecision`, `fetchFlipStats` and the
  `LastBuyPriceCache` source all ask it, and a slot read only ever starts from a
  recording game context. It opens once `recordIfInGame` has started recording the
  detected Character for this login and connection (`characterUnchecked`,
  `characterVerified`), so nothing personal goes out before detection or for a
  partition that cannot be opened. A check for another Character than the one
  the Sidebar's personal state was asked for drops the shortlist, Quotes, last
  buys and Stats first (`resumePersonal`, which bumps the session generation
  and resets the Portfolio and Quotes so a reply asked before the change is
  dropped), then asks again. A hop retires personal state until the Character
  is detected and recording has reopened in the new world.
  `CharacterChangeTest` drives the real plugin wiring through these cases.
- A candidate is compatible when slot, item, side, typed price and total
  quantity match and the game's fill, spend and state do not regress it.
  An occupied slot continues the furthest-progressed compatible listed Offer,
  else this device's own non-departed one, else a new UUID with
  `origin=adopted`, and records a `snapshot` in this device's own sequence for
  that Offer (0 when it has none). Terminal but uncollected Offers occupy
  their slot.
- Every listed or local Offer in the slot that was not continued gets a
  `departed` observation with no `qty_filled` or `spent`; an empty slot
  departs them all. Reconciliation never infers a fill, outcome, cancellation,
  collection or completion time, never merges UUIDs, and never touches the game
  client beyond its game state.
- A failed read continues compatible local Offers only; adoption and
  departures in the other slots wait, and `SessionSlotReader` retries in the
  background (`FIRST_RETRY_MS` doubling to `MAX_RETRY_MS`, or `Retry-After`)
  until a read succeeds, then those slots reconcile against what the game
  shows then. A 401 starts session renewal; the same read keeps backing off
  without sending and retries under the verified successor. The renewal is
  not a new identity (`OfferTracker.sessionChanged` keeps the partition and
  the recording), so no second read starts; a renewal that ends the binding
  cancels the read.
- Game-state reads and slot snapshots run on the client thread; the read and
  its retries run off it and answer on it. Logout, a disconnect or an identity
  change cancels the read, and a late answer for an ended login does nothing.

## Thread rules

The game runs its own events on one thread: the client thread. RuneLite
fires `GameTick` and `VarClientIntChanged` on the client thread. Swing runs
on a different thread: the EDT (Event Dispatch Thread). Hotkey presses and
button clicks arrive on the EDT.

Move code from the EDT to the client thread with `ClientThread.invokeLater`
before you read or change game state, such as a widget or a varc value.
Move code from the client thread to the EDT with
`SwingUtilities.invokeLater` before you read or change Sidebar state, such
as the skip pointer or the candidate list.
