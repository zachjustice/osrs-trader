# Agent guide

## Orientation

`flip` is an OSRS Grand Exchange research CLI and RuneLite companion. It helps
an operator choose manual passive offers; it does not automate play. Read
[`CONTEXT-MAP.md`](CONTEXT-MAP.md) when it exists; otherwise read
[`CONTEXT.md`](CONTEXT.md) for domain language.

Before changing scoring, filtering, allocation, or replay, read
[`docs/model.md`](docs/model.md) and the relevant ADRs in [`docs/adr/`](docs/adr/).
Before changing package boundaries, storage, configuration, web integration,
or test seams, read [`docs/architecture.md`](docs/architecture.md). Historical
experiments and superseded designs are in `plans/done/`; they are evidence, not
the current contract.

## Commands

```sh
go build -o bin/flip ./cmd/flip
go test ./internal/...
go vet ./...

cd e2e && go test ./...
cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...
cd e2e && go run ./tools/qa                   # disposable manual-QA deployment

bin/flip accounts list
bin/flip explain "Nature rune"
bin/flip collect
bin/flip collect --status
bin/flip grade --user "$USER_ID"
bin/flip calibrate-fill --user "$USER_ID"
bin/flip backtest --source db --universe prefilter
printf '%s' "$PASSWORD" | bin/flip accounts bootstrap \
    --email operator@example.com --display-name Operator --password-stdin
```

The ancillary research commands read one Account's shortlist history and take
the same validated owner:

```sh
go run ./cmd/profile -user "$USER_ID" "Nature rune"
go run ./cmd/misses -user "$USER_ID"
```

`journal.db` is shared and every personal row has an Account owner, so any
command that reads or writes one requires an explicit `--user` (get ids from
`flip accounts list`). Market-only work -- `collect`, `backtest`, and `explain`
-- has no owner and takes none.

`flip web` is absent from that list because it takes no `--user` at all, and
never will: it is configured entirely through `FLIP_WEB_*` environment
variables (deployment origin, TLS cert/key, CSRF/cookie keys, trusted
proxies -- see `internal/tradelog/web.LoadSecurityConfig`), and fails closed
before binding a port if any of them is missing or malformed, except for the
explicit insecure-local adapter documented below. Account lifecycle mail is
configured separately through `FLIP_MAIL_*` (`internal/mail.LoadOptionalConfig`)
and is optional at startup and mandatory per route: setting none of those
variables starts normally and answers the email-dependent routes 503, while
setting some but not all of the required ones fails closed like any other
malformed setting (`FLIP_MAIL_SMTP_CA_FILE`, which adds a private CA to the
SMTP trust store, is the only optional member; there is deliberately no
setting that skips certificate verification). It reaches the
shared `journal.db` two ways, neither of them a `--user`-selected owner: the
unscoped identity/session repositories issue #29 (T2) added, and -- for a
personal route -- a repository scoped to the **authenticated caller's**
Principal, resolved per request (`journalForPrincipal`).

It serves `GET /api/tax-config`, `GET /api/auth/csrf`,
`POST /api/auth/login`, issue #89's `GET /api/auth/authorize` (the fixed
public client `flip-runelite`'s loopback PKCE authorization entry point,
which never consults a Browser session and only ever persists one unowned,
30-minute pending request -- being the one route where a caller with no
credential writes, it is budgeted per client address and discards expired
pending requests as it creates new ones, so that table's size tracks recent
traffic rather than uptime), `GET /api/me` (issue #93's bearer-accepting
policy lets a Plugin session answer this route too -- see below),
`POST /api/auth/logout` (issue #95's bearer-accepting policy lets a Plugin
session end itself here too -- see below),
`GET /api/sessions`, `DELETE /api/sessions/{id}` (issue #95: both now cover a
caller's Plugin sessions alongside its Browser ones), issue #95's
`GET /api/devices` and `DELETE /api/devices/{id}` (a caller's Linked
devices), `PUT /api/me/profile`,
`POST /api/me/email`, `PUT /api/me/password`, the public
`POST /api/auth/register`, `POST /api/auth/email/verification`,
`POST /api/auth/email/verify`, `POST /api/auth/email/change-confirm`,
`POST /api/auth/password/reset-request` and
`POST /api/auth/password/reset`, and -- to a caller whose Account is
active and email-verified -- the owned offer ledger issue #31 (T4)
restored: `GET /api/offers`, `GET /api/last-buy/{item_id}` and
`PUT /api/overrides/{uuid}`, plus issue #139's `GET /api/preferences` (issue #141 also admits a Plugin whose scope includes
`recommendations:read`, through the registry's `PolicyBrowserOrPluginScope`; the
caller's one Personal preferences record plus `version`, `updated_at_ms` and
the configured tiers as `available_horizons`; no query or body, `no-store`,
and no market fetch or recommendation run -- the server now resolves the
operator configuration at startup for those tiers and for the template new
Accounts copy, failing closed on one that cannot seed a valid record) and issue #140's
`PUT /api/preferences` (verified Browser plus CSRF only, every Plugin bearer
denied; the complete strictly decoded document plus the `version` last read,
422 for any shape or bound violation, 409 for a stale version, every success
incrementing `version` by one and answered with the GET shape, `no-store`, and
no market fetch or recommendation run); and issue #90's verified-Browser,
read-only `GET /api/auth/authorize/preview`, which previews a pending Plugin
authorization without changing it and resolves any device hint only within the
authenticated Principal's Account; and issue #92's public
`POST /api/auth/token`, the form-encoded `authorization_code` exchange that
turns one approved code plus its S256 verifier into a 12-hour Plugin
credential. That route takes no CSRF token and refuses a cookie, an
`Authorization` header, a query string, a JSON body, a repeated parameter, and
any `scope`, `client_secret`, device id or owner id: the submitted code is
the only credential it accepts, and it issues no refresh token. Every failure
a code holder can cause is one sanitized `invalid_grant`. Issue #93 is what makes the token it mints
actually authenticate: a bearer middleware (`internal/tradelog/web/policy.go`'s
`authorizePlugin`, backed by `journal.PluginCredentials.Authenticate`) hashes
the presented token and reloads its access row, Plugin session, Linked
device, and Account from CURRENT journal state on every request -- nothing
about eligibility is cached in the 12-hour token itself, so a session
revocation, a device revocation, or an Account status change takes effect on
the very next request. A malformed, unknown, expired, or revoked credential
is one 401 exactly as indistinguishable as the token endpoint's own
`invalid_grant`; a valid credential whose canonical scope does not cover the
route is 403 `insufficient_scope`. The resulting Plugin Principal reaches
`GET /api/me` (any scope; the response carries `auth_kind:"plugin"` and the
Linked device id, never a digest or family internal) and the fixed-scope
`offers:write` uploads, `POST /api/offers` and `POST /api/offer-observations`
-- both of which now read and write through that Principal
(`journalForPrincipal`), never `Config.UserID`. Issue #120 gives `POST /api/offers` its
target grammar: exactly `{offers}` of normalized Parents (with `origin`), at most
1,000 and 1 MiB, merged monotonically by `journal.Offers.MergeParents` -- fixed
identity (item, side, price, total quantity, slot; origin is kept from first
establishment, not compared), furthest fill/spend, one open-to-terminal
transition, earliest non-null timestamps -- and answered `{accepted,unresolved}` after commit; a contradicting
Parent changes nothing and counts as unresolved. The Account, Plugin session,
and Linked device are rechecked inside the write transaction, and both upload
routes share the per-device (12/min, burst 4) and per-Account (60/min) budgets.
The shipped `[{id,name,offer}]` format is served only by the loopback adapter
(`handleLegacyPushOffers`, reached when no Plugin Principal authorized the
request) and is refused on the authenticated route. Issue #121 does the same
for `POST /api/offer-observations`: exactly `{batch_id, sent_at_ms, offers,
observations}` (at most 1,000 Parents, 5,000 Observations, 1 MiB), stored by
`journal.Offers.MergeObservationBatch` in one transaction that merges the
Parents, keeps every new Observation immutably -- event IDs unique per Account,
`offer_seq` per (Account, Linked device, Offer), an identical retry
acknowledged from the stored row and changed content or device under a used
identifier rejected -- and merges each trusted one as cumulative, never
additive, progress. It answers `{batch_id, acknowledged_event_ids,
unresolved_events, rejected_events}` in input order only after commit; an
unresolved event is retained and acknowledged but not trusted, and every
whole-request failure carries no acknowledgement. The shipped batch (Parents
without `origin`) is served only by the loopback adapter
(`handleLegacyOfferObservations`), still acknowledging only after commit.
Issue #122 adds the `departed` Observation kind -- a permanent fact that an
Offer left its slot, separate from how it ended: it may omit `qty_filled`, sets
only `ge_offers.departed` (never state, fill, spend or writer), and never
blocks later terminal evidence from merging -- and `GET /api/slots`
(`trades:read`, no query or body): exactly eight entries, slot 0 through 7,
each listing the non-departed, unpaired Offers in that slot as Parents
(`journal.Offers.SlotOccupants`); a terminal Offer not yet departed still
occupies, and more than one entry marks missing departure evidence.
Issue #123 pairs, as a Parent first establishes an Offer, an `adopted` Offer
with a posted or imported one of the same slot and fixed identity
(`internal/journal/offer_pairing.go`): exactly one eligible candidate makes the
new Offer a permanent `paired` duplicate (`duplicate_of`) that every derived
read excludes and whose later evidence also advances the counted Offer;
several make it `ambiguous`, its Observations unresolved as
`ambiguous_duplicate`.
Issue #158 adds `POST /api/recommendations` (verified Browser plus CSRF, or a
Plugin holding `recommendations:read` with no CSRF, through
`PolicyBrowserOrPluginScope`): a strict body of `gold`, `slots` and optional
`skip`, `holding` and `horizon_minutes` (422 for anything else, before any
personal read or write), answered from the shared Market Snapshot for the
tier by the Account's one Personal preferences version
(`snapshot.Snapshot.Recommend`: the named personal checks, the merged
exclusions, and joint live allocation), and saved -- the Recommendation,
exactly the returned Suggestions and the serialized response, in one
transaction (`journal.UserJournal.RecordServedRecommendation`) -- before the
stored bytes are sent; no usable snapshot is a 503 and any failure a generic
500, neither saving anything. For it, the production `flip web` now runs a
scheduler whose tick (`Server.RunMarketTick` over `tlweb.Market`, `cmd/flip`'s
`marketScorer`) fetches once and publishes every tier's snapshot, reading and
writing no journal row. Issue #160 applies the Account's Portfolio: the handler
reads only the caller's counted Offers and Slot occupancy through
`journalForPrincipal`; trailing four-hour buys cap `remaining_buy_limit` and
`qty`, and acquired holdings and current non-departed open Offers join `skip`
and `holding` as exclusions; `slots` is capped only when it exceeds 8 minus the
occupied physical Slots; and `open_offers`, `last_buy_price` and
`last_sell_price` come from the Account's own Offers, where departed Offers
keep their fills and prices but neither occupy a Slot nor count as open.
Issue #163 adds `POST /api/decisions` (verified Browser plus CSRF, or a Plugin
holding `decisions:write` -- `recommendations:read` alone is 403 -- through
`PolicyBrowserOrPluginScope`): a strict body of `decision_id`,
`recommendation_id`, `item_id`, `action` (`accept`|`skip`), `buy`, `sell`, `qty`
and `net_unit`, 422 for anything else. `journal.UserJournal.RecordDecision`
resolves the Account's saved Suggestion by `recommendation_id` and `item_id`
(an unknown, foreign or never-suggested one -- a Quote alone included -- is one
indistinguishable 404), applies the on-screen compatibility rule (`buy` and
`sell` equal the Suggestion's, `qty` from 0 up to its `qty`, `net_unit` equal
to its own; otherwise 422), stores the submitted values as sent, and is
idempotent per Account by `decision_id` (first use `{recorded:true}`,
identical retry 200 `{recorded:false}`, any changed payload 409); the time is
the server's and the Linked device the Plugin Principal's, and a failed write
never claims the id. 60 requests per minute per Account, 429 with
`Retry-After`. Local-mode `POST /api/decisions` is a separate handler and is
unaffected.
Issue #161 adds `GET /api/quote/{item_id}` (verified Browser, or a Plugin
holding `recommendations:read`, through `PolicyBrowserOrPluginScope`; no CSRF
on either): one Account's Quote for one item, from a strict request -- a
positive integer path id and exactly one each of the `horizon` (a configured
tier), `gold` (nonnegative safe integer) and `slots` (0-8) query parameters,
no other member and no body, 422 otherwise before any read. It needs a usable
Market Snapshot for the tier (503 otherwise, even for an item it would
evaluate on demand), reads the item from that Snapshot when it holds it and
otherwise calls `Market.EvaluateItem` (`cmd/flip`'s `marketScorer`: the shared
fetch and `evaluate.EvaluateGlobal` for that one item, publishing nothing),
404 for an id `/mapping` does not list and 503 when the item's own history
cannot be fetched. The caller's Personal preferences and Portfolio apply on
request-owned copies (`evaluate.ApplyPersonalProfile`: blacklist, members, the
fixed `prefilter` gate and the Account's `min_net_margin`, then the
evaluator's checks with `min_profit` re-run; `rejected` names the first
failure and a rejected item is still priced). It writes nothing -- no
Recommendation, Suggestion or Snapshot change. Issue #162 bounds its on-demand
path (`quote_evaluations.go`): each such Quote spends the Account's 30/min,
burst-10 allowance (429 with `Retry-After`), cached or not; results are cached
per (Snapshot generation, tier, item) -- market facts only, never keyed by
Account, personalized per request on a copy -- with identical concurrent misses
coalesced, at most two evaluations running per server, at most 256 retained
per generation, rotation on every `RunMarketTick`, and `Server.Close`
canceling in-flight work. Null plan fields mean no market
proposal; zero `qty`, `e_profit` and `score` beside a `full_qty` mean no
capacity (`live_capped`). The loopback adapter keeps its own frozen
`handleLegacyQuote`.
`recommendations:read` (recommendation/quote reads and creation) is the fixed
mapping's last scope; beyond `offers:write`'s two routes, `GET /api/slots`,
`GET /api/preferences`, `GET /api/quote/{item_id}`, `POST /api/recommendations`
and `POST /api/decisions`, no route carries a Plugin policy yet
-- wiring each remaining route (the derived-history reads below included, which
are Verified Browser only) is still its own owning slice's job. A request presenting both a cookie and
a bearer header is refused 400 before either credential is even inspected,
regardless of route. Issue #95 draws the line between a revocable access
period and a durable installation identity: `POST /api/auth/logout` now
also accepts that same Plugin bearer credential (still `PolicyBrowserOrPlugin`,
no particular scope), ending only the presenting session and its access
credentials atomically, with no CSRF token at all -- a bearer request has no
cookie for CSRF to protect -- and never touching the Linked device or any
other session; a Browser caller's logout is unchanged. `GET /api/sessions`
now lists a caller's live Plugin sessions alongside its Browser ones,
merged and sorted newest-first, each carrying its Linked device's id and
display name and nothing else Plugin-internal; `DELETE /api/sessions/{id}`
now also revokes an owned Plugin session, and a foreign or missing id is the
same 404 whichever namespace it would have belonged to. New Browser-only
`GET /api/devices` lists every owned Linked device -- revoked ones included,
in a deterministic order, with only safe timestamps -- and Browser-plus-CSRF
`DELETE /api/devices/{id}` soft-revokes one, cascading to every Plugin
session minted for it in one transaction while
retaining the device row and its provenance, so a later re-approval can
still restore it. A live bearer request also advances (at most once per a
short bounded interval) the last-seen timestamp on its session and Linked
device, without ever extending the fixed 12-hour session lifetime or
clearing a revocation. Browser navigation to a valid Plugin URL
redirects to `/authorize` with only its opaque request handle; API callers
still receive JSON. It also serves public `/login`, `/register`, and
`/verify-email` shells and static assets; pending-capable `/authorize`,
`/account`, `/account/sessions`, and trading-workspace `/` shells (a pending
Account's `/` renders verification guidance; its personal APIs stay
verified-only); and administrator-only Swagger UI/document. Issue #185 makes
the verified `/` a recommendation workspace (`web/src/pages/Workspace.jsx`):
it requests `POST /api/recommendations` only on a deliberate submit (a fresh
Idempotency-Key each) or Retry (the identical serialized body under the same
key; any input change ends that logical request), with its fixtures recorded
by `e2e/cli_web_workspace_recommendations_test.go`. Issue #187 adds a separate
Quote lookup there (`web/src/pages/QuoteLookup.jsx`): one `GET /api/quote/{item_id}`
on a deliberate lookup, sharing no state with the run and never sending a
recommendation or Decision request. Issue #190 adds the verified `/settings`
page (`web/src/pages/Settings.jsx`): it edits every Personal preferences field
but `notifications` (sent back unchanged), validates each at its field, saves
the complete document with `PUT /api/preferences` at the loaded version, and on
a 409 keeps the attempt beside freshly fetched current values for the operator
to reconcile -- never overwriting automatically. The Account's theme and
timezone apply app-wide only once the current Account generation's preferences
load (`web/src/display.js`; system theme and browser timezone until then), and
personal timestamps render through `web/src/Time.jsx`. Its fixtures are
recorded by `e2e/cli_web_settings_preferences_test.go`.
Issue #32 restores the derived history to a verified Browser
(`PolicyVerifiedBrowser`; `internal/tradelog/web/flips.go`):
`GET /api/flips` (`{items,totals}`, optional exact `item` name),
`GET /api/timeseries` (`{days,unrecognized_income,unrecognized_spend}`) and
`GET /api/top-items` (`{items}`, nullable `roi`/`profit_per_unit`). Each reads
the caller's counted Offers and both override classifications through
`journalForPrincipal` BEFORE FIFO matching, matches the full owned history,
and only then filters by the optional `start_ms`/`end_ms` (nonnegative safe
integers, `start_ms <= end_ms`, half-open `[start_ms,end_ms)` for lots and
dated unmatched cashflow alike); the retired `start`/`end`, any other query
field and any body are 422. The daily series stays server-local and
zero-filled under a fixed 10,000-day budget (`maxTimeseriesDays`), checked
before per-day work: larger is 503 `timeseries_too_large`, never truncated.
Unknown-time unmatched cashflow stays two all-history totals. A path no
registered route matches is denied by the centralized registry
(`internal/tradelog/web/policy.go`).
Do not reopen a denial
with a flag, header, query parameter, or config key naming an owner: an
owned row is not an authorized request, and HTTP input must never select an
owner. A later feature lifts a denial by adding a real check for it to pass,
plus a handler bound to the caller instead of `Config.UserID`, not by
relaxing the registry.

Temporary localhost exception: setting `FLIP_WEB_LOCAL_USER_ID` to an
existing Account id selects the deliberately insecure RuneLite compatibility
adapter. It binds plain HTTP only to a numeric loopback address (default
`127.0.0.1:8000`), hardcodes that Account as the Principal, starts the legacy
scheduler, and restores `GET /api/recommendations` outside the production
route registry. Unset the variable for the normal HTTPS/authenticated server.
Do not widen this mode beyond loopback or treat it as part of the target API;
its TODO is removal with issues #6, #9, and #11.

Never run `go build ./...` at the repository root: it would write a `flip`
binary over the root `flip` directory. Build with `-o bin/flip` and use
`go vet ./...` for whole-repository type checking.

## Working rules

- Keep model behavior auditable through `evaluate.Evaluate` and `flip explain`.
- Treat `config.OperatorKeys` as the fixed operator configuration surface.
  Strategy constants belong in their owning packages; `RemovedKeys` must fail
  loudly rather than silently reintroducing an old knob.
- Package and file doc comments often record invariants and intentional
  divergences. Read them before editing the package.
- Preserve the `market.db` cache versus `journal.db` operator-record boundary.
  Ownership follows that same line: personal rows carry a `user_id` and are
  reachable only through `journal.ForUser`; the market cache has no owner.
  Do not write SQL against a personal table outside `internal/journal`, and no
  query may name a legacy seconds-granularity timestamp column (`imported_at`,
  `updated_at`, `notified_at`, `decided_at`) -- the current schema has
  only the `_ms` fields those became.
  `internal/journal/consumers_test.go` enforces both against the module's
  string literals; prose about the old spellings is fine, a query is not.
- Every merged journal schema change bumps `journal.SchemaVersion`; a version's
  schema is never changed in place. Opening an older journal upgrades it (a
  checked `VACUUM INTO` backup, then the ordered Go steps in
  `internal/journal/upgrade.go`, in one transaction), while a journal newer
  than the binary, or non-empty with no version, is refused unchanged. A schema
  change therefore means: bump the version, add an upgrade step, and regenerate
  the golden file with `go test ./internal/journal -run TestSchemaGolden
  -update` (keep the previous version's golden file for the upgrade test).
  After an upgrade, stop and restart `flip collect` and `flip web` on the new
  binary. See `docs/adr/0011-upgrade-journal-on-open.md`.
- Recommendation identity (`recommendations.recommendation_id`) is an opaque
  database-allocated integer; never add arithmetic that treats an id as a
  time. Every journal timestamp is an explicit Unix-millisecond column with
  an `_ms` suffix, and a Recommendation carries its request time
  (`created_at_ms`) and its scoring time
  (`score_generated_at_ms`, nullable) separately -- unknown stays null rather
  than being inferred from an identifier. The journal's indexes are keyed by
  Account and time for that reason, and there is deliberately no
  recommendation-id-only index: no query looks up a Recommendation without
  knowing whose it is. See `docs/architecture.md` for the full timestamp
  model.
- Changes to CLI output or filter semantics require matching e2e coverage.
  Frozen numeric fixtures are contracts; regenerate them only from
  deliberately validated behavior. `e2e/cli_web_test.go` drives a real,
  compiled `flip web` process over HTTPS (see `e2e/harness/web.go`'s
  `StartWeb`) to pin the public surface and the route-registry denial
  boundary at the process level, but personal-handler CORRECTNESS --
  Account scoping, FIFO matching, tier semantics -- is still
  `internal/tradelog/web`'s own httptest tests against the raw,
  policy-free `Handler()`, including the two-Account cases in
  `portfolio_test.go` and `history_api_test.go` and the tier semantics in
  `horizon_test.go`; `e2e/cli_web_history_test.go` then pins the derived
  history's contract and two-Account isolation at the process level. The
  guard that compares live JSON against the RuneLite Plugin's Java DTOs is
  `e2e/cli_web_plugin_dto_contract_test.go` (issue #166): a compiled `flip web`
  driven as a bearer-authenticated Plugin, its recommendation, Quote, Decision
  and error responses compared with the golden bodies in
  `runelite-plugin/src/test/resources/contract`, which the Plugin's own
  `PluginDtoContractTest` holds its DTOs to. Change a body, a server response
  type or a DTO only together with the other two sides. The page suite's
  equivalent guard is `e2e/cli_web_authorize_cold_start_test.go` (issue #98):
  it drives the cold-start Plugin approval end to end without a browser and
  records the live bodies `web/tests/authorize.pw.js` mocks into
  `web/tests/fixtures/authorize-responses.json`, failing when they drift;
  regenerate with `-update`, never by hand. The shipped Plugin still
  speaks local mode; its authenticated transport (`FlipApiClient`'s
  `PluginCredential` calls) is tested but not switched on until #11.
- Manual QA of the Account lifecycle runs through `cd e2e && go run ./tools/qa`:
  a disposable journal, the compiled HTTPS server, the suite's own SMTP capture
  server, and a printed Plugin authorization URL plus every delivered link. It
  is a launcher for the ordinary production path, not a weaker server mode --
  do not give it a way to relax TLS, authentication, or the route registry, and
  do not add a "test mode" to `flip web` for it. See `e2e/README.md`.
- For web API changes, update Swagger annotations and regenerate the checked-in
  spec with `go generate ./cmd/flip` when the `swag` CLI is available.
- `web/dist` is generated and gitignored. Build the frontend when visual web
  behavior is in scope; `flip web` serves only its explicitly registered page
  shells and `/assets/*`, never a catch-all filesystem view.

## Agent skills

### Issue tracker

Issues live in GitHub Issues (zachjustice/osrs-trader), via the `gh` CLI. See
[`docs/agents/issue-tracker.md`](docs/agents/issue-tracker.md).

### Triage labels

The canonical labels are `needs-triage`, `needs-info`, `ready-for-agent`,
`ready-for-human`, and `wontfix`. See
[`docs/agents/triage-labels.md`](docs/agents/triage-labels.md).

### PR workflow

Opened PRs are reviewed, fixed, and merged by automation rather than by an agent
working the PR by hand: `ticket-afk.sh`'s local phase loop, which carries one
ticket from implement to merged in a single unattended process. See
[`docs/agents/pr-workflow.md`](docs/agents/pr-workflow.md).

### Domain docs

Read `CONTEXT-MAP.md` when present to locate each context's glossary and ADRs.
Otherwise, `CONTEXT.md` is the glossary and `docs/adr/` records durable
decisions. See [`docs/agents/domain.md`](docs/agents/domain.md).
