# Architecture

`flip` is a Go CLI (`cmd/flip`) with internal packages arranged by concern.
This document describes current ownership boundaries; consult
[`docs/model.md`](model.md) for scoring semantics and [`CONTEXT.md`](../CONTEXT.md)
for domain terms.

## Packages

- `internal/wiki` fetches and caches OSRS Wiki market data.
- `internal/store` owns the re-derivable `data/market.db` market cache.
- `internal/series` holds market-series construction, cleaning, and robust
  numeric routines.
- `internal/estimators` owns touch, round-trip, fill-curve, and simulation
  primitives.
- `internal/evaluate` owns prefiltering, quotes, checks, sizing, and allocation.
  It also owns the Personal-preference checks and the `Profile` they read.
  It depends on `internal/preferences` only to build a `PersonalProfile`
  from a validated record.
- `internal/snapshot` owns shared Market Snapshots: one immutable,
  Account-free scored view of the market per configured tier, and the
  `Store` that publishes each scheduler tick's tiers as one generation and
  answers whether a tier's snapshot is usable, plus the personal overlay
  (`Snapshot.Recommend`) that derives one Account's Recommendations from a
  request-owned copy. It depends on `internal/evaluate`, never on
  `internal/journal` or `internal/preferences`.
- `internal/taxes` is the single implementation of GE tax data and arithmetic.
- `internal/auth` owns identity typing, email normalization, Argon2id password
  hashing, the chosen-password policy every endpoint that stores a credential
  shares (`ValidatePassword`, `MinPasswordChars`/`MaxPasswordChars`), the
  database-independent `ActionPurpose` and `ActionToken` primitives for
  single-use Account credentials, and the `AuthorizationCode` and
  `PluginAccessToken` Plugin credentials, with no database handle of its own.
  Those types set the secret/digest boundary the storage layer depends on:
  the plaintext exists only in the caller that issued it, `internal/journal`
  stores only what `Hash` returns, and every type refuses to render its
  plaintext through `String`, `GoString`, and `MarshalText`. Each is a
  256-bit machine secret hashed as plain SHA-256, because the threat is an
  offline preimage search against a stolen `journal.db`.
- `internal/accounts` owns what an operator supplies to create an account --
  the bootstrap request/result types, display-name normalization, identifier
  generation, and validation errors -- built on `internal/auth`'s primitives,
  with no SQL or database handle of its own.
- `internal/mail` owns the bounded Account-lifecycle mail delivery boundary
  (issue #73): a narrow `Transport` interface, a hermetic `Sink` test
  double, and `SMTPTransport`, the authenticated-TLS-SMTP production
  adapter (go-mail). It has no SQL or database handle and does not depend on
  `internal/tradelog/web`, `internal/journal`, or the HTTP layer -- like
  `internal/auth`, it is a delivery primitive later features compose, not a
  caller of them.
- `internal/preferences` owns the typed Personal preferences value (issue
  #139): its validation rules -- which the read side uses to refuse a corrupt
  stored row and the write side (#140) reuses for a proposed one -- and the
  deployment template built from resolved operator configuration. It has no
  SQL or database handle of its own.
- `internal/journal` owns the durable `data/journal.db` Recommendation and suggestion
  record and is the only way to reach a personal row, via `Journal.ForUser`
  (Account-scoped), or its deliberately unscoped `Journal.Accounts`,
  `Journal.Sessions`, `Journal.AccountActions`,
  `Journal.PluginAuthorizations`, and `Journal.PluginCredentials`
  identity/credential repositories.
- `internal/dbboundary` is the reflection guard behind the rule that a
  database handle never leaves its owning package; it has no production
  caller, only test-time assertions in `internal/journal` and `internal/store`.
- `internal/grade` grades journaled suggestions against market observations.
- `internal/backtest` performs causal historical replay.
- `internal/tradelog` owns imported offers, matching, overrides, and the web
  server; `web/` is its React client and `runelite-plugin/` is the companion
  RuneLite integration.

## Storage boundaries

`data/market.db` is a cache with one market-observation responsibility and can
be rebuilt by collection. `data/journal.db` is the operator record and must
not be treated as disposable. It contains Recommendations, suggestions, operator
decisions, imported offer snapshots, overrides, append-only offer
observations, linked-device provenance, the account identity, credential,
security-event, bootstrap-state, PKCE-authorization, Plugin-session,
Plugin-access-token, and Personal preferences (`user_preferences`) tables. A PKCE exchange writes a Plugin session and an
access-token digest, with no refresh credential, plus one allowlisted security
event. The boundary is the database, not the table or the
aggregate: `internal/store`
owns every query against `market.db`, `internal/journal` owns every query
against `journal.db`, and no other package composes SQL against a database it
does not own. `cmd/misses` and `cmd/profile` open `market.db` directly instead
of going through `internal/store`; this is known tech debt, not a pattern to
extend.

`journal.db` is SHARED, and ownership follows the same line as durability:
every personal table carries a `user_id` referencing `users`, and every
relationship between two personal rows is a composite foreign key containing
it, so SQL itself cannot attach one Account's record to another's. Market
observations gained no owner, because a cache anyone may rebuild has no
author. Application code never reaches a personal row through a raw handle;
it holds a `journal.UserJournal`, which cannot be constructed without an
account and has no default, first-account, or global fallback, and exposes no
connection pool of its own; no method on it takes an owner argument, so there
is no unscoped query to write.

Five aggregates have no owner to bind a repository to in advance, and are
reached through unscoped repositories rather than through a raw pool. The
identity tables are the first -- an account list must be readable before an
operator can name an owner, and the bootstrap write creates the very row a
scoped handle would need (`Journal.Accounts`). `browser_sessions` and
`account_actions` are the other two, for one shared reason: the owner is
exactly what a caller is trying to establish by presenting a credential, so
there is none to scope by until the presented token names one
(`Journal.Sessions`, `Journal.AccountActions`). PKCE authorization requests
begin without an owner until approval uses the authenticated Browser Principal
and resolves the Account and Linked device (`Journal.PluginAuthorizations`). Plugin credentials are the presented bearer
that resolves their Account (`Journal.PluginCredentials`).
All five repositories own personal-table SQL all the same, so their tables are
named in `internal/journal`'s consumer guard, which fails the moment any
package outside it composes SQL against one.

Every query against the offer, override, and observation tables lives in
`internal/journal` alongside the rest of the journal's SQL; no application
package holds a `*sql.DB` over `journal.db`, and `Journal` exposes no
accessor that would hand one out. Tests that need to seed a row no
repository writes open their own connection against the same path, with
`_foreign_keys=on` -- the pragma is per-connection and defaults off, so a
bare connection would accept a seed naming an owner that does not exist.

A repository method is a transaction: no caller outside `internal/journal`
ever begins or commits one, and a write spanning several tables is a single
method on the repository that owns the invariant, not several calls
coordinated by the caller. The bootstrap write is the clearest example --
one method, one transaction, over the four identity tables and the
Account's Personal preferences: an account, its credential, its
version-1 `user_preferences` row, an allowlisted audit event, and the
singleton completion marker land together or not at all. Registration creates
the preferences row in its own Account-creating transaction the same way.

Personal preferences (issue #139) are exactly one `user_preferences` row per
Account, keyed by `user_id` with `ON DELETE CASCADE`. A new Account copies the
deployment template -- the five trading values from resolved operator
configuration (`journal.WithOperatorConfig`, which every opener that has a
configuration passes), plus fixed display and notification defaults -- so a
later template change affects only Accounts created afterward. The v15
upgrade gives every pre-existing Account a version-1 row from the same
template; after it a missing row is an integrity error, and no read creates
one. The display and notification JSON columns are a storage representation,
decoded strictly: unknown members, missing members, or a value outside the
rules fail the read rather than being repaired.

Issue #141 widens `GET /api/preferences` to a new route policy,
`PolicyBrowserOrPluginScope`: a verified Browser, or a Plugin bearer whose
canonical scope includes `recommendations:read` (recorded per pattern in
`s.pluginScopes` by `registerBrowserOrPluginScope`, like `registerPluginScope`).
It is a policy of its own rather than a loosening of `PolicyBrowserOrPlugin`
(any scope) or `PolicyPlugin` (no Browser alternative). Any `Authorization`
header selects the bearer branch (current-state reload; 401, or 403
`insufficient_scope`), otherwise the Browser branch applies; a cookie plus a
bearer is still refused 400 before either is read, and the Account comes only
from the resulting Principal. Writes stay Browser-only.

Issue #140's `PUT /api/preferences` replaces that row as one complete,
strictly decoded document (verified Browser plus CSRF only; every Plugin
bearer is denied). Decoding is closed: an omitted, null, repeated or unknown
member at any level, trailing JSON, a string where a number belongs, a
fractional or overflowing integer, and any value outside the
`internal/preferences` bounds are a 422 that changes nothing. The write is one
`UPDATE ... WHERE user_id = ? AND version = ?` (`UserPreferences.Replace`):
the client's version must still be current or the answer is a 409 and nothing
changes -- the server never merges fields -- and every success, identical
values included, increments `version` by one and stamps `updated_at_ms` from
server time. Concurrent saves are not otherwise coordinated; the version
check exists so a stale write fails visibly instead of being lost silently.
There is no YAML import: the owner copies their YAML trading values in once
by hand with this route (curl sequence in the PR that added it).

`account_actions` (issue #71) is the second such invariant, and the reason
the rule is phrased about transactions rather than about tables. A single-use
Account action is a credential that leaves the system through email and comes
back days later, so `internal/journal` stores only `auth.ActionToken.Hash()`
and never a redeemable token, scopes every redemption by the expected purpose
as well as the digest, and collapses malformed, unknown, wrong-purpose,
expired, superseded, revoked and already-consumed tokens into one
`ErrInvalidAction` so a submitter cannot probe Account state with a link.
Issuing supersedes the Account's older live actions of that purpose in the
same transaction that writes the replacement; redeeming consumes the token
and commits the Account or credential change it authorizes in one
transaction, so neither side can stand alone. The change is named
declaratively -- `ActivateVerifiedAccount`, `ReplacePasswordHash`,
`ReplaceEmailWithTarget`, `ConsumeOnly` -- from a closed set this package
implements, rather than through a callback holding a transaction, because
lending out a `*sql.Tx` would put statements against `users` and
`password_credentials` back into whichever handler called it. Supersession
and revocation carry no column of their own: both collapse `expires_at_ms`
(never later than it already was), which leaves `consumed_at_ms` meaning
exactly one thing, that a bearer redeemed it.

Credential-family revocation (issue #72) is the third such invariant, and it
generalizes the second. Every Account lifecycle change that moves a credential
or an identity -- a password reset, a password change, a confirmed email
change -- must also end every access path established under the old one, in
the same transaction, or there is an instant at which the new password is live
and an old session still is. `internal/journal` names the families a change
closes in one ordered registry (`credentialFamilyRevokers` in
`revocation.go`); each revoker writes on the connection whose transaction the
redemption already opened, so partial revocation is not representable.
Lifecycle code never names a family: it wraps the change it authorizes in
`RevokingEveryCredential`, and the registry fans the revocation out. Browser
sessions, Plugin sessions, and approved PKCE codes are registered today. Every
unrevoked Browser session and Plugin session for that Account is tombstoned,
including the caller's.

The PKCE-authorization family is the one a reader is most likely to think
redundant, so it is worth stating why it is not. The other two end credentials
that EXIST; an approved-but-unredeemed code is a bearer credential holding the
right to mint a brand new one. Nothing about a password reset disables the
Account or revokes the linked device, so whoever holds that code could
exchange it for a fresh Plugin session after the reset -- exactly the access
the reset was meant to end. Revocation moves such a code to `revoked`. Only
approved codes are in scope, and the owner predicate is what makes that
precise rather than a choice: a pending request has no `user_id` at all until
Browser approval resolves one, so `WHERE user_id = ?` cannot reach it.
Outstanding Account actions are swept in the same transaction, of every
purpose rather than only the one that initiated the change, and the success
security event is written there too, so a revoker that fails rolls back the
credential change, the token consumption, the other families' revocations,
and the event together.

`internal/tradelog/flipcopilot` parses the Flip Copilot plugin's offer-history
file -- it has no SQL and no database handle of its own. The shared server
reads no server-local file and has no import route; the operator's Offer
History File is carried into an Account once by the throwaway
`cmd/import-offer-history` script (delete it after use), which parses with
this package and writes only through `journal.Offers.MergeImported`. CLI commands
that touch personal data require an explicit validated `--user`; no
configuration key supplies one.

`recommendations.recommendation_id` (called `run_id` before schema version 16,
and still `run_id` on the shipped Plugin and local-mode wire) is an opaque database-allocated integer with no time meaning.
Event time is `created_at_ms` and score-generation time is the separate,
nullable `score_generated_at_ms`; unknown stays null rather than being
inferred from an identifier. Ordering, `since` filters, grading readiness and
market-series windows all read `created_at_ms`. All journal timestamps are
Unix milliseconds with an `_ms` suffix.

The deliberate journal indexes exist because ids are no longer time and two
Accounts' Recommendations interleave in id order; see the `CREATE INDEX` statements in
`internal/journal/journal.go` for the current set. There is deliberately no
recommendation-id-only index: no query looks up a Recommendation without knowing whose it is.

Opening an empty journal creates the current schema. Opening a journal stored
at an older version upgrades it: every merged schema change bumps
`journal.SchemaVersion`, and the journal package keeps an ordered list of Go
upgrade steps keyed by the version each upgrades from. The upgrade first writes
a `VACUUM INTO` backup named `journal.db.v{old}-pre-v{new}-{UTC timestamp}` next
to the journal and reopens it to check `quick_check` and `user_version`, then
runs every missing step and stamps the new version in the immediate transaction
that schema initialization already uses, so a failure rolls it all back. One
stderr line reports the upgrade; backups are never deleted automatically. A
journal newer than the binary, and a non-empty one with no version, are still
refused without changing the file. After an upgrade, stop `flip collect` and
`flip web`, rebuild, and restart them: a long-lived process running the old
binary has already passed its version check. A checked-in golden file,
`internal/journal/testdata/schema_v{N}.sql`, is an executable dump of a fresh
journal; a test fails when the schema changes without a bump, and the e2e
harness builds its journals by executing it. Schema v14 (issue #133) added
`ge_offers.first_state` and `first_qty_filled`; the v13 to v14 step rebuilds
`ge_offers` for the new table CHECKs and gives each already-adopted Offer its
current state and fill as its establishing progress. See
[ADR 0011](adr/0011-upgrade-journal-on-open.md).

The RuneLite plugin writes a compact offer-history file and a durable
observation outbox. The web server imports the former and records the latter
in the journal ledger. A compact parent offer is not a replacement for the
time-stamped observation history.

That server runs now, and issue #29 (T2) gave it its first real credential:
a durable, cookie-backed Browser session over `browser_sessions`
(`github.com/alexedwards/scs/v2` with a SQLite store adapter,
`internal/tradelog/web/sessions.go`, on `internal/journal`'s
`Sessions` repository). `internal/tradelog/web`'s route registry
(`policy.go`) now serves `GET /api/tax-config`, `GET /api/auth/csrf`,
`POST /api/auth/login`, `GET /api/me`, `POST /api/auth/logout`,
`GET /api/sessions`, `DELETE /api/sessions/{id}`, `PUT /api/me/profile`,
`POST /api/me/email`, `PUT /api/me/password`, the public
`POST /api/auth/register`, `POST /api/auth/email/verification`,
`POST /api/auth/email/verify`, `POST /api/auth/email/change-confirm`, and
the public
`POST /api/auth/password/reset-request`/`POST /api/auth/password/reset`.
Issue #30 (T3) added the session routes on the same Principal and
durable-session lifecycle: pending Accounts may inspect only their active
session metadata and revoke one by opaque id, with owner scoping inside
`internal/journal`. Issue #74, issue #75, and issue #76 added the profile,
email-change, and password self-service routes the same way: `PUT
/api/me/profile` and `PUT /api/me/password` require only `PolicyBrowser`,
so a pending Account may already change its own display name or password
before completing email verification, while `POST /api/me/email` also
requires only `PolicyBrowser` and its confirmation,
`POST /api/auth/email/change-confirm`, is `PolicyPublic` since the redeemed
token, not a session, names the Account. Issue #78's forgotten-password
recovery is `PolicyPublic` for the same reason on both routes: a caller who
forgot their password is not signed in, and the token redeemed by
`POST /api/auth/password/reset`, not a session, names the Account it acts
on. Issue #193 registers the `PolicyPublic` page shells `/forgot-password`,
`/reset-password` (the emailed link's landing page, whose fragment token is
removed before any request) and the static, unlinked `/reactivate`, all served
with `Referrer-Policy: no-referrer` like the other credential shells. Issue
#77's registration and email-verification routes are
`PolicyPublic` on the same logic: `POST /api/auth/register` creates the
pending Account no session could yet name, `POST /api/auth/email/verification`
only re-sends the link to an address a pending Account already holds, and
`POST /api/auth/email/verify` is named by the token it redeems rather than
by a caller -- it opens no session and revokes none, so a session opened
while the Account was pending simply observes the activation on its next
request. Each
registered route carries an explicit `RoutePolicy` (`Public`, `Browser`,
`BrowserPage`, `VerifiedBrowser`, `Plugin`, `BrowserOrPlugin`,
`BrowserOrPluginScope`, `Admin`, `AdminPage`); `register()` panics on the zero value, so an
unclassified route fails the moment any test constructs a `Server`.
`SecureHandler()` -- the entry point `cmd/flip/web.go` binds to a real
listener -- resolves a real Principal for the Browser, page, and administrator
policies (reloading current Account status/role/verification on every
request, never trusting session-cached claims). The "authenticate, then safe
503" policy that stood in for target routes awaiting their owning slice
(`VerifiedUnavailable`) is gone: its last route, `GET /api/quote/{item_id}`,
left it with issue #161 (after `POST /api/recommendations` with #158 and
`POST /api/decisions` with #163).

Issue #31 (T4) is the first slice to make a personal route genuinely
reachable. `VerifiedBrowser` requires a live Browser session **and** an
active, email-verified Account (401 for a missing/expired/revoked/ineligible
session, 403 `email_verification_required` for a pending one), and it
carries the owned offer ledger: `GET /api/offers`,
`GET /api/last-buy/{item_id}` and `PUT /api/overrides/{uuid}`
(`internal/tradelog/web/offers_api.go`). Those handlers obtain their
repository from `journalForPrincipal` -- `journal.ForUser` over the
**authenticated caller's** id, per request -- never from the server's
`Config.UserID`, which a production process does not set at all. So no path,
query, header or body field can select an owner. Two orderings there are
contract rather than style: authentication precedes personal-resource
parsing, and the override write resolves its target inside the caller's
Portfolio **before** decoding the body, so a missing UUID and one held only
by another Account produce byte-identical 404s whatever the body contained.
Writes additionally take the shared gorilla/csrf protection (composed
innermost, so eligibility is checked before the token), a 4 KiB body cap,
and the shared 30/minute/Account mutation limiter.

Issue #33 (T6) adds the page-specific policies and makes `Admin` real. Missing
authentication redirects only protected HTML navigation to `/login` with a
validated same-origin relative `return_to`; APIs and Swagger's document keep
JSON 401/403 responses regardless of `Accept`. Pending Accounts may reach
`/account`, `/account/profile`, `/account/password`, `/account/email`,
`/account/sessions` and `/account/devices`, while `/` and issue #188's `/history`
ledger require verification (their shells load for a pending Account, which
the client shows verification guidance instead of personal data; issue #190's
`/settings` does the same). The public
`/change-email/confirm` shell (issue #191) is served with
`Referrer-Policy: no-referrer`; its page strips the fragment token from the
history entry before sending the confirmation. Swagger's
UI and document additionally require the current administrator role. The
public `/login` shell and `/assets/*` contain no personal state, and no SPA
catch-all exposes another build file or unclassified page.

Issue #89 adds `GET /api/auth/authorize`, `PolicyPublic`, the loopback PKCE
authorization entry point the RuneLite Plugin's external browser navigates to
(`internal/tradelog/web/authorize_api.go`). It is the request half of
Authorization Code + S256 PKCE for the fixed public client `flip-runelite`
only: it strictly validates `response_type=code`, the exact client id, an
S256 challenge and method, a non-blank `state`/`device_name`, an optional
canonical scope subset, and an optional UUID `requested_device_id`, then
persists the result as one unowned, 30-minute pending row through
`journal.PluginAuthorizations.Create` (issue #103) -- no approval, device,
session, or code. It never reads a Browser session at all, so an anonymous
and a signed-in caller behave identically. Issue #90 added Browser preview:
`GET /api/auth/authorize/preview` requires a verified Browser Principal and
reads one still-pending request without approving, denying, binding an owner,
creating or restoring a device, or issuing a session or code. Its response
names the authenticated Principal's Account, and any `requested_device_id`
hint is resolved only within that Principal's Account, so a foreign or unknown
device produces the same `none` hint. Browser navigation to the entry URL
redirects to the explicitly registered `/authorize` shell with only the
opaque request handle; API clients still receive the JSON entry response.
The React page reads the preview API and carries the handle through the
public `/login`, `/register`, and `/verify-email` shells. A pending Account
can reach `/authorize` to see verification guidance, while the preview API
continues to require a verified Account. Issue #91 adds CSRF-protected
`POST /api/auth/authorize/approve` and `/deny`, both restricted to a
verified Browser Principal. `journal.PluginAuthorizations` decides each
request under one immediate SQLite transaction: approval rechecks the saved
callback, scope, expiry, Account eligibility, capacity, and owned device
hint, then binds a Linked device and a two-minute, digest-only code; denial
records a terminal decision without a device or code. The decision and its
allowlisted security event commit before either handler sends a 303 to the
saved loopback callback. The callback query contains only `code` and the
original `state`, or `error=access_denied` and that state. An approved code
reserves one slot in the shared 20-session cap until it is exchanged,
revoked, or expires; Browser login and Plugin approval count that reservation
under the same journal lock.
The `GET /api/auth/authorize` redirect_uri parser is the entry point's own
security boundary, not `Create`'s: it accepts only a literal
`127.0.0.1` or `::1` host, a nonzero port, and the exact fixed `/callback`
path, and rejects userinfo, a fragment, a query string, an opaque
(no-authority) form, and any scheme other than plain loopback `http` --
`Create` validates everything else (client id, challenge syntax, non-blank
state/device name, canonical scope) on its own, so there is exactly one place
that decides what a canonical request looks like. A duplicate of a known
protocol parameter is rejected; an unrecognized parameter is ignored.

Taking no credential makes this the first route where an unauthenticated
caller causes a write, so two mechanisms together bound what that caller can
cost the shared journal. A per-client-address budget (`limits.go`'s
`authorizeStart`, keyed by `resolveClientAddr`'s nearest untrusted hop, so a
reverse proxy's own address is never the key) caps admitted requests at ten
per minute, and is taken after validation and before the only write, so a
malformed request spends no budget because it stores no row. `Create` then
discards, in the same transaction as each insert, up to
`pluginAuthorizationCleanupBatch` (256) of the oldest rows -- of ANY status --
matching `request_expires_at_ms <= now AND (code_expires_at_ms IS NULL OR
code_expires_at_ms <= now)` (issue #106), ordered by `request_expires_at_ms`,
the column `plugin_authorizations_expiry` indexes. A pending or denied row
never has a code, so it is eligible the moment its own request window closes
-- the exact complement of the window `readPluginAuthorization` admits, and by
construction neither carries a user_id, device, or (for pending) a decision
to lose. An approved, consumed, or revoked row keeps its `code_expires_at_ms`
and is eligible only once BOTH deadlines have passed, regardless of when the
code was itself consumed or revoked: a code issued just before request expiry
still keeps its row for its own two-minute lifetime, and a consumed code
stays identifiable for replay handling across that same window. Approval can
only happen before request expiry and a code lives two minutes, so every row
is eligible no later than 32 minutes after it was created, and this table
needs no separate long-lived retention period of its own. The batch is bounded
because this endpoint takes no credential, so its own caller must never be
the one who decides how large a single cleanup transaction gets; a backlog
past that bound drains across later calls instead. Every other expiring table
here -- dead `browser_sessions`, expired `account_actions`, spent plugin
sessions and tokens -- is still issue #13's daily bounded retention pass to
answer, which is expected to reuse this same predicate for this table rather
than run a second sweep against it.

Issue #92 closes the flow with `POST /api/auth/token`, `PolicyPublic` and no
CSRF (`internal/tradelog/web/token_api.go`): a form-encoded
`authorization_code` grant from the fixed public client, taking exactly
`grant_type`, `client_id`, `code`, `redirect_uri`, and `code_verifier`. It
refuses a browser cookie, an `Authorization` header (401 `invalid_client`,
since a public client has no secret and this build supports no client
authentication), a query string, a JSON body, a repeated parameter, an
oversized body, and every recognized OAuth parameter it does not honor
(`client_secret`, `scope`, and any device or owner id) -- while ignoring genuinely unrecognized parameters, as RFC 6749
§3.2 requires. It issues no refresh credential.
`journal.PluginCredentials.ExchangeCode` does the whole exchange in one
immediate transaction: a conditional UPDATE consumes the code and is
simultaneously every predicate recheck -- digest, client, complete redirect
URI byte for byte (the loopback dynamic-port allowance applies only when the
authorization request is accepted, never here), the S256 challenge recomputed
from the presented verifier, `status = 'approved'`, the code's own two-minute
deadline, and an active email-verified Account with an unrevoked Linked device
-- so concurrent exchanges have exactly one winner by construction. It then
revalidates the stored scope against the fixed allowlist, rechecks shared
session capacity (after the consumption, which releases the code's own
reservation), creates the 12-hour Plugin session and one opaque access digest,
and records a `plugin.token_exchange` security event carrying only the request
and device identifiers and a coarse outcome. Every code-holder-visible failure
-- replay, an unknown or malformed code, a wrong verifier, a redirect
mismatch, an expired code, a revoked device, an ineligible Account -- is one
sanitized `invalid_grant`, and none of them creates a family. The 200 response
is exactly `{access_token, token_type:"Bearer", expires_in:43200, scope}`,
with `expires_in` derived from the session the journal stored, and is written
only after that transaction commits.

Issue #32 (T5) moves the derived-history reads -- `GET /api/flips`,
`GET /api/timeseries`, `GET /api/top-items` (`internal/tradelog/web/flips.go`)
-- onto `VerifiedBrowser` and deletes the unconditionally-denying
`VerifiedBrowserDeferred` policy that had held them while their handlers
still read through `Config.UserID`. Each handler now resolves the caller's
Principal first, then validates its query, then reads that Account's counted
Offers and both override classifications through `journalForPrincipal`
**before** FIFO matching -- `matching.MatchOffers` is pure, so which rows
reach it is the whole of the ownership guarantee -- and matches the full
owned history before filtering, so an in-range sell keeps the cost basis of
an earlier buy. The query grammar is shared: optional `start_ms`/`end_ms`,
each a canonical integer from 0 to 2^53-1 with `start_ms <= end_ms`, applied
as the half-open `[start_ms, end_ms)` to realized lots and to dated
unmatched cashflow alike (`matching.InInterval`); `/api/flips` alone takes an
exact `item` name. Anything else -- the retired seconds-granularity
`start`/`end`, an owner selector, a repeated parameter, a body -- is 422.
Unknown-time unmatched cashflow stays two all-history totals, never dated.
`/api/timeseries` keeps its server-local, zero-filled calendar days (an
exclusive end at local midnight adds no day; equal bounds give none) under a
fixed internal budget of 10,000 days (`maxTimeseriesDays`) checked from the
window's endpoints before any per-day work: a complete series larger than
that, or reaching past year 9999, is 503 `timeseries_too_large`, never a
truncated 200. Nothing reopens a denial with a flag, header, query
parameter, or config key naming an owner, because an owned row is not an
authorized request.

Issue #93 makes `Plugin` real: `authorizePlugin` (`policy.go`) hashes a
presented `Authorization: Bearer` token and reloads its access row, Plugin
session, Linked device, and Account from CURRENT journal state on every
request through the new `journal.PluginCredentials.Authenticate`, never
trusting anything cached in the token itself -- a session or device
revocation, or an Account status change, takes effect on the caller's very
next request. Every outcome `Authenticate` cannot distinguish (malformed,
unknown, expired, revoked) collapses into one `ErrInvalidPluginAccessToken`,
which the middleware answers with a single 401 `authentication_required`; a
resolved credential whose canonical scope does not cover the route's own
required scope (`registerPluginScope`'s `s.pluginScopes[pattern]`, checked
against `journal.HasPluginScope`) is 403 `insufficient_scope` -- scope is
deliberately NOT part of `Authenticate` itself, since it is a property of the
endpoint being called, not of the token. The resulting Principal is attached
through `withPluginAuth` (`auth.go`), which carries the same `*journal.User`
`withPrincipal` already does (so `journalForPrincipal` scopes a Plugin
request exactly like a Browser one, with no separate code path to keep in
sync) alongside the Plugin-only facts a Browser session has none of --
Linked-device id, Plugin-session id, and canonical scope
(`pluginAuthFromContext`). `POST /api/offers` and `POST /api/offer-observations`
carry the fixed `offers:write` scope and now read/write through that
Principal (`ownedJournal`), never `Config.UserID`. `POST /api/offers` merges
normalized Parents through `journal.Offers.MergeParents` (`offer_merge.go`):
one immediate transaction that rechecks the Account, Plugin session, and
Linked device before writing, applies the monotonic merge rules of
api.md step 06 (origin is kept from the Offer's first establishment and not
compared, so an imported Offer re-uploaded as posted still merges), and reports
contradicting Parents as unresolved without changing the Offer; the shipped `[{id,name,offer}]` body is accepted only by
the loopback adapter. `POST /api/offer-observations` stores a batch through
`journal.Offers.MergeObservationBatch` (`offer_observations.go`) in the same
kind of rechecked immediate transaction: Parents merge as above, each new
Observation is inserted once (event ID per Account, sequence per Account,
Linked device, and Offer; an identical retry is answered from the stored row,
a changed one rejected) as trusted or unresolved evidence, and trusted ones
advance their Offer through the same merge. The per-event results are
returned only after commit, so an acknowledged event is always durable; the
shipped batch shape is again loopback-only. A `departed` Observation (issue
#122) is stored like any other but is never merged as progress: it only sets
`ge_offers.departed`, which the schema never lets return to 0, so terminal
evidence arriving after it still finalizes the Offer and nothing returns a
departed Offer to its slot. `GET /api/slots` (`slots.go`, `trades:read`) reads
`journal.Offers.SlotOccupants`: eight entries, each the Offers with that slot
that have not departed and are not duplicates. A duplicate comes from issue
#123's pairing (`offer_pairing.go`): when a Parent first establishes an Offer,
inside the same upload transaction, an adopted Offer and a posted or imported
one with the same slot and fixed identity, compatible progress, and no
departure reported by the posting device are paired one-to-one and
permanently -- the earlier Offer stays counted, the new one gets
`duplicate_of`, and its later evidence also advances the counted Offer, so the
result does not depend on which device's upload arrived first. Several
candidates mark the new Offer `ambiguous` and its Observations unresolved.
Every derived read filters to `pairing = 'none'`. Pairing is decided once
from the evidence then present, so late evidence is a known limit: when
evidence that would have changed the decision arrives after it -- the posting
device's later progress or departure in a later batch than its `posted`
Observation, or a further candidate that would have made the adoption
ambiguous -- the adoption stays a duplicate of the Offer it paired with (a
crash-and-return queue makes this possible). It then adds nothing to Flip
totals and lends that Offer its progress, where delivering that evidence
first would have kept them apart or ambiguous. Un-pairing would have to move
Decisions and overrides between the two UUIDs, so pairing stays permanent;
`TestPairingKnownLimitPosterEvidenceAfterAdoption` and
`TestPairingKnownLimitLateCandidateAfterAdoption` pin this.
An arrival's side of each pairing rule is read from what its whole batch
leaves once stored (a savepoint dry run), so a rejected or unresolved
Observation counts in neither order. An adopted Offer records its
establishing Parent's progress on `ge_offers`
(`first_state`, `first_qty_filled`: set exactly when `origin = 'adopted'`,
write-once, never touched by later Parents or a paired duplicate's merged
evidence), and a posted arrival is compared with the earlier of that and the
Offer's trusted progress Observations, so a later Parent cannot change the
pairing decision. A second known limit: two devices each adopting the same
posted order make three UUIDs for one order, which one-to-one pairing cannot express, so which
two are counted depends on arrival order and the order is counted twice
(`TestPairingKnownLimitRepeatedAdoption`).
Timing and calibration read evidence through `journal.Offers.TimingObservations`
(`timing_evidence.go`, issue #125), never the raw ledger: trusted observations
in `(offer_uuid, device_id, offer_seq)` order (imported null-device evidence
first, in its own sequence order), cut into segments wherever an interval spans
two Linked devices or one device's `observed_at_ms` goes backwards. Each Offer's
longest segment is its series; unresolved samples and every observation of a
duplicate Offer are dropped. Calibration measures the horizon boundary from
the series' own `posted` observation, not the merged Parent's earliest
`posted_at_ms` (which may be another device's clock); an imported series keeps
the Parent's history-file time, and a device-backed series with no `posted`
row falls back to the legacy reconstruction and is counted `unanchored`. All of
it is counted in `TimingExclusions`, which `flip calibrate-fill` prints
(`evidence_exclusions` in `--json`). Server receipt time is never substituted,
and no stored timestamp is rewritten.
Both upload routes charge one shared per-device and
per-Account budget (`limits.go`); `GET /api/me` moved to a
new `PolicyBrowserOrPlugin` -- exactly one of a Browser cookie or a bearer
token, since `checkCredentialConflict` already refuses a request presenting
both -- requiring no particular scope, since identity is not a capability,
and its response now carries `auth_kind:"plugin"` and the Linked-device id
instead of `"browser"`/`null` when a bearer authorized the request. `GET /api/slots` is the first
`trades:read` route. `recommendations:read` admits a Plugin to
`GET /api/preferences` (issue #141) and `POST /api/recommendations` (issue
#158) and `GET /api/quote/{item_id}` (issue #161, below); `decisions:write`
admits a Plugin to `POST /api/decisions` (issue #163, below). Issue #93 built
the verifier and the scope-matrix vocabulary (`journal.PluginScope*`,
`HasPluginScope`), not a blanket Plugin policy for every route api.md
eventually names.
Issue #161's `GET /api/quote/{item_id}` (`quote_api.go`) answers one Account's
Quote for one item and writes nothing. Its market half is the tier's published
Market Snapshot when `Snapshot.Item` holds the item, otherwise
`Market.EvaluateItem` -- the production `marketScorer` fetches `/mapping`,
`/latest`, `/1h`, the item's stored hourly history and its own two timeseries,
and runs `evaluate.EvaluateGlobal` under `snapshot.MarketConfig`, returning
the item's `evaluate.MeasureItem` evidence beside it. Neither path touches the
shared candidate pool: the on-demand result belongs to the request, so quoting
an item outside the Prefilter never adds it to a later Recommendation. A
usable Snapshot for the tier is required either way (the response's
`score_generated_at_ms` is the Snapshot's, or the on-demand evaluation's own).
Issue #162 bounds the on-demand path (`quote_evaluations.go`). Every Quote
for an item the Snapshot does not hold spends the Account's Quote allowance --
30 per minute with burst 10, shared across its Browser and Plugin sessions,
enough for one cold request per Slot at once plus a once-a-minute refresh of
each -- whether it is then answered from the cache or evaluated; exhaustion
returns 429 with `Retry-After` before any market work. A Snapshot hit spends
nothing. Behind the allowance, each `Server` holds one cache of
`Market.EvaluateItem` results keyed by (Snapshot generation, tier, item) and
never by Account: an entry is the global-profile `ItemScore` alone, and every
personal check and Portfolio cap is applied afterwards to a deep copy, so a
fact one Account warmed answers another with that other's own values.
Identical concurrent misses share one evaluation (singleflight), which runs on
its own goroutine under the Server's lifetime context rather than any one
request's: a caller that leaves stops waiting, and only the last one leaving
cancels the work. At most two evaluations run at once per `Server`. A
generation retains at most 256 results; past that a miss is still evaluated
and answered but not retained, so nothing cached is ever evicted by another
Account's traffic. `RunMarketTick` rotates the cache after every tick,
published or failed, and a miss in flight across a tick answers its own
waiters without being retained. `Server.Close` cancels every in-flight
evaluation and waits for each to release its waiters, answering them 503.
The Account's checks come from `evaluate.ApplyPersonalProfile`, which puts the
Prefilter's admission checks in front of the evaluator's -- blacklist,
members, the fixed `prefilter` gate (the global profile's zero-floor volume and
edge-flow gates, so an item outside the Prefilter says so), then the
Account's own `min_net_margin` -- and re-runs `min_profit`; the Portfolio
overlay is the one Recommendations use (`recommendationPortfolio`,
`compatibleFreeSlots`, `evaluate.CapQuoteToBudget`). Acquired holdings and
current non-departed open Offers give the item zero live capacity, as they do
in Recommendations. A departed Offer no longer blocks capacity, though its
fills still count toward holdings and the trailing buy limit. The market's
priced plan and `full_qty` remain visible when live capacity is zero;
`qty`, `e_profit` and `score` are zero and `live_capped` is true.
Issue #163's `POST /api/decisions` (`decisions.go`) is the first
`decisions:write` route, under `PolicyBrowserOrPluginScope` with CSRF on the
Browser branch only. All of its logic that touches personal rows is one
journal transaction, `UserJournal.RecordDecision`: it resolves the Account's
saved Suggestion by `(recommendation_id, item_id)` -- a miss is one
`ErrSuggestionNotFound`, so an unknown Recommendation, another Account's, an
item it did not return and a merely Quoted item are indistinguishable --
applies the **on-screen compatibility rule** (`buy` and `sell` equal the
Suggestion's `buy_price`/`sell_price`; `qty` from 0 up to its `qty`, since an
operator may place a smaller order but never a larger one; `net_unit` equal to
its `net_unit`), then checks the Account's unique `decision_id` (same
payload: nothing written, `recorded:false`; any other payload:
`ErrDecisionIDConflict`, 409) and inserts the *submitted* values. Decision time
and a Plugin's Linked device are server-supplied from the clock and the
Principal. A failure at the insert or the commit rolls the whole transaction
back, so the id is never claimed. Its allowance is 60 per minute per Account
(`limits.go`, its own registry, retries counted). The older
`InsertDecision`/`InsertDecisionRecorded` stay for the local-mode adapter and
tests.
Issue #164 links an accepted Decision to its Offer inside the evidence's own
transaction: `MergeParents` and `MergeObservationBatch` (not `MergeImported`)
call `Offers.linkAcceptedDecisions` after merging, for each BUY Parent that
merged, which applies the existing match rule (`backfillDecisionOffer`: the
Account's newest unlinked `accept` for the item, never a paired or ambiguous
duplicate, never an Offer UUID already linked, never a skip or another
Account's row). The link and the Offer commit together under the same
`BEGIN IMMEDIATE`, so a concurrent upload that takes over the Offer's latest
writer cannot interleave with it. Only `offer_uuid` is written: the Decision's
`device_id` stays the Linked device that decided, whichever device later
writes the Offer. The authenticated handlers no longer backfill after commit;
only the loopback adapter still does (`backfillDecisionOfferUUIDs`).
Issue #95 gives an Account holder visibility into and control over every
Plugin access period and Linked device, drawing a hard line between the two:
a Plugin session is a revocable access period, while a Linked device
(`plugin_devices`) is the durable installation identity that access is
layered on top of, and revoking one never deletes the other.
`POST /api/auth/logout` moved to `PolicyBrowserOrPlugin`: a Plugin bearer
caller ends its OWN session (`journal.PluginCredentials.Revoke`, the same
method Browser-initiated session deletion below uses), takes no CSRF token at all (`csrfUnlessPlugin` skips
`gorilla/csrf` once `pluginAuthFromContext` shows a bearer, not a cookie,
authorized the request), and leaves its Linked device and every other
session untouched; a Browser caller's logout is unchanged. `GET /api/sessions`
now lists a caller's live Plugin sessions alongside its Browser ones,
merged and sorted newest-first, each carrying its Linked device's id and
display name (`journal.PluginCredentials.ListActive`) but never a
credential or digest; `DELETE /api/sessions/{id}` tries the Browser
namespace first and falls back to `journal.PluginCredentials.RevokeActiveByID`
for a Plugin session id, so a foreign or missing id in either namespace
answers the same 404. New Browser-only routes `GET /api/devices` and
CSRF-protected `DELETE /api/devices/{id}` (`devices_api.go`,
`internal/journal/plugin_devices.go`) list every owned Linked device --
revoked ones included, in a deterministic order -- and soft-revoke one,
cascading to every Plugin session minted for it in
one transaction while retaining the device row as a tombstone, so a later
re-approval (`PluginAuthorizations.Approve`'s `RequestedDeviceID` path) can
still restore it. A bearer request that clears `authorizePlugin` also calls
`journal.PluginCredentials.TouchLastSeen`, which bounds how often it writes
by throttling to once per `pluginLastSeenThrottleMs` and only ever touches
an unrevoked row, so ordinary Plugin polling cannot turn every authenticated
request into a write, extend the fixed 12-hour session lifetime, or revive a
revocation.

`internal/tradelog/web`'s own `Handler()` (no policy layer) is what this
package's tests still exercise directly for handler correctness, while the
routes a verified or Plugin-authenticated caller can now actually reach are
additionally tested through `SecureHandler()` with real cookie-backed
sessions and real minted bearer credentials (`offers_api_test.go`,
`plugin_bearer_test.go`, `plugin_revocation_test.go`) and against the
compiled binary over HTTPS (`e2e/cli_web_offers_test.go`,
`e2e/cli_web_plugin_bearer_test.go`, `e2e/cli_web_plugin_revocation_test.go`).
Login is
rate limited independently by client address and a keyed hash of normalized
email (`internal/ratelimit`, `internal/tradelog/web/limits.go`), and
`internal/auth`'s own bounded Argon2id work queue (four concurrent jobs,
real and dummy alike) makes login timing-indistinguishable between an
absent Account and a wrong password.

A production `flip web` process is configured entirely by `FLIP_WEB_*`
environment variables (`internal/tradelog/web.LoadSecurityConfig`): a
canonical HTTPS origin, a CSRF signing key, a general-purpose cookie-hash
key (its first real use is the login rate limiter's keyed email hash, not
signing the session cookie itself -- SCS's tokens are opaque and
server-verified, not signed), and an explicit trusted-proxy list, plus the
TLS certificate/key and bind address. Every setting is required and validated
before anything else runs -- no journal open, no listener bind -- and
binding to loopback does not relax any check; there is no development mode
inside this production adapter that skips one. A trusted immediate peer's `X-Forwarded-Host`/
`X-Forwarded-Proto`/`X-Forwarded-For` are honored (nearest-untrusted-hop
selection for the client address); an untrusted peer's forwarded headers
are never consulted, and malformed forwarding data from a trusted peer is
rejected rather than guessed at. Every response's `{detail, code}` JSON
error shape, the `Cache-Control: no-store`/`Vary: Cookie, Authorization`
headers on personal and auth responses, and the 413-on-oversized-body
behavior are shared across every handler (`errors.go`).

One explicitly temporary exception exists for the unfinished RuneLite port.
Setting `FLIP_WEB_LOCAL_USER_ID` selects a separate insecure-local adapter:
the value is validated as an existing Account before binding, the listener is
forced to a numeric loopback address, transport is plain HTTP, and every
personal request is scoped to that configured Account. The adapter restores
the legacy `GET /api/recommendations` route and scheduler for the current
plugin, and serves its own frozen copies of `GET /api/quote/{item_id}` and
`POST /api/decisions` (`insecure_local_*.go`) so the shared handlers can be
rewritten into authenticated, personal contracts without moving the shipped
Plugin; the e2e `cli_web_local_plugin_routes_test.go` pins all three byte for
byte. It never passes through `SecureHandler` and is not part of the shared
service contract. Unsetting the variable restores the production path above.
Delete the adapter when issues #6, #9, and #11 provide Plugin credentials,
personal recommendations, and the RuneLite login/storage port.

Issue #73 built `internal/mail`, the Account lifecycle mail delivery
boundary the registration/recovery feature (issue #5) will call, ahead of
that feature's endpoints -- a prefactor, not a wired capability. Its
`Transport` interface has exactly two implementations: `Sink`, a hermetic
double that records recipient, purpose, and rendered link in memory for
tests, and `SMTPTransport`, the production adapter, which speaks
authenticated, mandatory-TLS SMTP through go-mail and bounds itself to
`Config.MaxConcurrentSends` simultaneous sends with no queue -- a `Send`
call beyond that bound or against an unreachable server fails immediately
with a typed `ErrMailBusy` or `ErrMailUnavailable` rather than blocking or
retrying. `LinkBuilder.Link` takes only a purpose and a token, never a
request, so a rendered action link can only ever use the origin fixed at
construction; a request's Host, Origin, Referer, or forwarding headers have
no parameter through which to reach it. The token is placed in the URL
fragment, after the fixed page path, never in the path or query string.
`Config` (`FLIP_MAIL_*` environment variables: SMTP host/port/credentials,
sender, canonical origin, abuse-limiter hash key, and concurrency bound) is
deployment configuration outside `config.OperatorKeys`, loaded and
validated fail-closed the same way `internal/tradelog/web`'s
`SecurityConfig` is -- duplicated rather than shared, because `internal/mail`
must not depend on the HTTP composition layer above it. `Limiters` reuses
`internal/ratelimit`'s bounded, keyed registries exactly as
`internal/tradelog/web`'s login limiter does: three sends per rolling hour
independently by trusted client address and by an HMAC-keyed hash of the
normalized email, both of which a caller must check before attempting
delivery.

Issue #75 is the first feature to wire that boundary to real endpoints, and
it fixed the composition: `mail.Service` bundles the transport, link builder
and limiters derived from one configuration, `web.Config.Mail` carries it,
and `cmd/flip/web.go` builds it through `mail.LoadOptionalConfig`. Mail is
optional at startup and mandatory per route: a deployment that sets NO
`FLIP_MAIL_*` variable starts normally, says so on stdout, and answers the
routes that must prove something through email with a uniform 503 (api.md
step 04), while one that sets only some of them fails closed exactly like a
malformed `FLIP_WEB_*` setting. The one optional variable is
`FLIP_MAIL_SMTP_CA_FILE`, a PEM bundle trusted IN ADDITION to the platform
roots for a relay behind a private CA; there is no setting anywhere that
skips certificate verification, which is also what lets the compiled-server
e2e suite point `flip web` at a real STARTTLS capture server
(`e2e/harness/smtp.go`) without weakening the production path. Not every
lifecycle message carries a link: `mail.Kind` therefore became its own
vocabulary -- the link-carrying kinds are spelled exactly as their
`auth.ActionPurpose`, plus `KindEmailChanged`, the token-free advisory a
committed email change sends to the address it replaced, which `validate`
refuses to attach a link to.

The two endpoints themselves (`internal/tradelog/web/email_change_api.go`)
split proof from effect. `POST /api/me/email` is Browser + CSRF, admits a
pending Account, verifies the current password through `internal/auth`'s
bounded Argon2id queue, and changes nothing: it issues a 30-minute
`change_email` action -- superseding every earlier one regardless of target
-- and mails its canonical-origin link to the proposed address only, after
that action commits. A proposed address somebody already holds (including
the caller's own current one) produces the identical generic 202, sends
nothing, but still supersedes the caller's outstanding `change_email`
actions exactly as the free branch does, and consumes the same limiter
budget, so neither the response nor the rate at which responses change can
be read as an answer to "is this address registered". `POST /api/auth/email/change-confirm`
is Public + CSRF, because whoever follows a link out of a mailbox is not
signed in as anyone; it redeems through
`journal.AccountActions.ConfirmEmailChange`, one transaction that replaces
the authoritative address, revokes every credential family and every
outstanding action, and appends the `account.email_changed` security event,
returning the address it replaced so the token-free advisory can reach it.
That advisory is best-effort by contract -- the identity change is already
durable, so a delivery failure is reported operationally and never rolled
back. Every unusable token -- malformed, unknown, expired, superseded,
consumed, wrong purpose, ineligible Account, or a target another Account
claimed first -- is one generic 422 `invalid_action`, and two Accounts
racing for one address are settled by `users.email_key`'s UNIQUE constraint
inside that transaction, never by an application-level reservation.

Issue #76's `PUT /api/me/password` (`internal/tradelog/web/password_api.go`)
proves the current password the same way `POST /api/me/email` does, and is
the deliberate opposite of it in what happens next: there is no token and no
mailbox in the path, because the caller is already holding the credential
being replaced, so proof and effect belong in one request. What keeps that
honest under concurrency is an ordering rather than a lock. The current
password is verified and the replacement hashed OUTSIDE the journal's
transaction -- Argon2id work must not hold one open -- and the row is then
updated conditionally on the very hash that was proven
(`journal.PasswordChange.ExpectedHash`), so the credential proven is the
credential replaced or nothing is written at all: a reset landing or an email
confirmation closing every credential family in between makes the UPDATE
match no row and returns `ErrPasswordCredentialChanged`. Nothing a caller
submits distinguishes one failure from another -- a wrong current password,
an Account with no `password_credentials` row, and a credential that moved
mid-request are one generic 401 `invalid_credentials` -- and the lookup is
keyed by the caller's Account id (`Accounts.LookupCredentialByUserID`), never
by the address they happen to be registered under, which issue #75 can move.
Success revokes the caller's OWN Browser session along with every other one,
every other credential family, and every outstanding Account action, and
expires the session cookie to match the tombstone the transaction wrote:
a password change is how somebody evicts a session they do not control, and
one that spared the session making it would leave the operator unable to say
which live sessions predate the new password. Submitting the current password
as the replacement is therefore permitted and still performs that full
revocation. Like `PUT /api/me/profile` the route requires only
`PolicyBrowser`: somebody who suspects the password they registered with is
compromised must be able to replace it without first completing a mail round
trip, so a pending, unverified Account is admitted (`policy_test.go`, and
e2e `TestWebPendingAccountCanChangePassword`). One rule the route enforces is
deliberately not the route's own: the 15-128 Unicode character bound is
`auth.ValidatePassword`, beside `MaxPasswordBytes` in `internal/auth`, because
api.md step 04 states it once for every endpoint that stores a chosen password
-- registration, the public reset, and reactivation still to come -- and a
policy with four enforcers needs one home, exactly as issue #74's display-name
policy has one in `internal/accounts`. It returns no normalized value, only a
typed reason the handler maps to a response detail: a password is stored byte
for byte, so there is nothing to normalize and surrounding spaces are content.

## Configuration and interfaces

`internal/config` exposes a fixed operator YAML surface. Strategy parameters
are named constants in their owning packages; removed configuration keys fail
with migration guidance rather than silently doing nothing. Add a config key
only when an operator-controlled concern genuinely requires it.

`Evaluate` is the shared scoring/audit seam for the web scheduler, explain, and replay
paths. Changes to scoring must remain visible through its check table and
through `flip explain`.

The web scheduler scores on its cadence; recommendation requests resize and
filter that scored set for the caller but do not independently fetch or score.
Each tick fetches once (`cmd/flip`'s `fetchStage`: the mapping, the Prefilter's
measurements under `evaluate.GlobalAdmissionProfile`, and every globally
admitted item's history) and scores each configured tier once per item into a
shared Market Snapshot (`snapshot.Score`, `evaluate.EvaluateGlobal`). The scorer
is handed `snapshot.MarketConfig`, the tier's configuration with every
Account-dependent value cleared, so no gold, Slots, blacklist, floor or holding
can reach a snapshot. The local compatibility route applies its fixed
Account's stored Personal preferences with `Snapshot.ForProfile`, reads that
Account's current Portfolio, and allocates on each request. Offer uploads do
not recompute the shared state.

`Server.RunPipelineTick` publishes every tier's snapshot as one generation of
`snapshot.Store`, numbered by the tick, without opening the journal. A generation is
installed with one pointer swap and read with one load (`Store.View`), so a
reader never sees tiers from two ticks, and a tick whose number is not newer
than the published generation discards its result. Only the current
generation is retained. Snapshots are deep-copied on construction and on every
read (`evaluate.Evaluation.Clone` and its siblings), so every caller holds a
request-owned copy it may filter, cap and allocate. `Store.Lookup` returns a
tier's snapshot only when the tier is configured, a tick has completed, the
latest tick neither failed nor omitted a tier, and its score time is no more
than twice `LiveShortlistIntervalSeconds` old (exactly twice is still usable);
otherwise it returns a `snapshot.UnavailableError` naming the reason.

The production `flip web` runs a scheduler too (issue #158), with no owner
and no journal access: `Server.RunMarketTick` asks its `Market`
(`cmd/flip`'s `marketScorer`: one `fetchStage`, one `snapshot.Score` per
tier) for every tier's snapshot and publishes them as one generation, or
records the failed tick. Nothing personal is computed or journaled on a
tick. `POST /api/recommendations` (`recommendations_api.go`) is the reader:
a verified Browser plus CSRF, or a Plugin holding `recommendations:read`,
sends a strictly decoded body (`gold`, `slots`, optional `skip`, `holding`,
`horizon_minutes`; 422 before anything personal is read), and the handler
reads the Account's Personal preferences once, looks up the tier's snapshot
(503 when unavailable), and reads only that Account's counted Offers and
Slot occupancy through `journalForPrincipal`. Departed historical Offers
retain their fills and last prices, but neither count as open nor reserve a
Slot. Filled buys less filled sells define acquired holdings; those ids join
request `holding`, `skip`, and current open Offer ids as new-buy exclusions.
Recent buys in the trailing four hours cap each item's remaining buy limit
before ranking. The request's Slots are already net free: a claim exceeding
eight less the number of occupied physical Slots is capped, and a plausible
claim is used as sent. `Snapshot.Recommend` applies those constraints with
the named Personal checks and joint live allocation, then saves the Recommendation
(`source = recommendation`, `created_at_ms` the request time,
`score_generated_at_ms` the snapshot's, `preferences_version`, the applied
configuration, Git revision and `journal.SemanticsServedRecommendation`),
exactly the returned
Suggestions at their final capped values, and the serialized response in
one transaction (`journal.UserJournal.RecordServedRecommendation`, which
renders the response once the database has allocated its id). The 200 is the
committed bytes; any failure is a generic 500 that leaves no row. No market
fetch or model pass happens on the request path. The compiled-binary suite
points `flip web` at a closed local port unless a test supplies a fake
market API (`harness.OfflineAPIBase`), so ordinary tests never reach the
real Wiki.

Grading reads those rows by their semantics (issue #165). A served
Recommendation (`journal.ServedSemantics`) is one Account's poll, so
`internal/grade` grades every saved Suggestion -- its window opening at
`created_at_ms`, its freshness `created_at_ms - score_generated_at_ms` -- but
marks a row a polling copy when an earlier request by the same Account saved
the same item, tier and semantics from the same `score_generated_at_ms`, and
calibration counts each such exposure once (`flip grade`'s `polling_copy`,
`polling_copies`, `score_age_ms`). Imported, CLI and legacy scheduler rows keep
their own semantics and are never collapsed; Decisions keep their existing
per-identity rules, so two Decisions on two polls of one snapshot are two
samples, and a predicted LCB is only ever a stored one. `flip calibrate-fill`
reads Offers alone, and `panel.LoadTicks` never treats a served poll as a
scoring tick.

The local compatibility route reads the snapshot and saves one Recommendation on
the first request for a generation and tier. It returns that database-allocated
id as `run_id` on later requests for the same generation and tier. The saved
Suggestion rows contain the budget-uncapped score, and the Recommendation
records request time separately from snapshot score time. A snapshot nobody
requests leaves no personal journal rows. Handler/API changes
require updated Swagger annotations and regenerated files under
`internal/tradelog/web/docs/`.

## Verification contracts

The internal tests include frozen numerical fixtures. Change a fixture only
after deliberately validating the changed behavior. The separate `e2e` Go
module executes the real binary; when CLI output or filter semantics change,
update it in the same change. `e2e/cli_web_test.go`,
`e2e/cli_web_login_test.go`, and `e2e/cli_web_sessions_test.go` drive a real,
compiled `flip web` process over HTTPS (`e2e/harness/web.go`'s `StartWeb`: a
throwaway self-signed certificate, a free loopback port, a cookie-jar HTTP
client) to prove the public surface, the fail-closed startup checks, the
canonical-origin guard, trusted-proxy forwarded-header handling, and now the
full login/identity/session lifecycle -- cookie attributes,
indistinguishable credential failures, pending-Account access, active-session
listing and targeted revocation, durability across a restart, CSRF
enforcement, capacity recovery, and rate limiting -- at the process boundary.
`e2e/cli_web_token_test.go` drives the loopback PKCE flow whole against that
same compiled process, and is the one test that models the Plugin's side of it
rather than only the server's: a real HTTP listener on an ephemeral numeric
loopback port receives the browser's own 303, the test client validates the
`state` it generated against the one that came back before it will exchange
anything, and the exchange itself is a cookie-free form POST from a different
client than the browser that consented. It also pins the exact two-minute code
deadline across a process restart under `FLIP_NOW`, and that a refused
exchange -- wrong verifier, mismatched redirect, or a cookie-bearing caller --
consumes nothing.
`e2e/cli_web_plugin_dto_contract_test.go` (issue #166) is the guard between the
server and the RuneLite Plugin's Java DTOs: it drives a compiled `flip web` as a
bearer-authenticated Plugin and compares its recommendation, Quote, Decision and
error bodies with the golden files in
`runelite-plugin/src/test/resources/contract`, which the Plugin's own
`PluginDtoContractTest` holds its DTOs to. A server response type, a golden body
and a DTO therefore change together or not at all. The page suite has the
equivalent guard in `e2e/cli_web_authorize_cold_start_test.go` (issue #98; see
`e2e/README.md`).
`e2e/harness/seed.go` keeps no copy of `internal/journal`'s schema (e2e is a
separate module that cannot import `internal/journal`); it executes the golden
file `internal/journal/testdata/schema_v{N}.sql`, which that package's own test
pins to what a fresh journal creates. Every denied route's underlying
handler behavior, including the two-Account isolation cases, is still proven by
`internal/tradelog/web`'s own httptest tests against real SQLite, since
`SecureHandler()` denies them before they run. Its parity checks
compare order and numerical tolerance, not byte-identical floating point.

The hermetic e2e seams are `FLIP_API_BASE`, `FLIP_NOW`,
`FLIP_MARKET_TICK_SECONDS` (a shorter production scheduler cadence, so a
black-box test can watch a real tick; `flip web` ignores an unset or malformed
value), and JSON output flags; they are test seams, not configuration options.

The rule that personal SQL lives only in `internal/journal` is enforced from
the source rather than by review: `consumers_test.go` parses every non-test
file in the module and fails on a string literal that queries a personal table
from anywhere else, or on a personal-table query that names one of the legacy
second-granularity timestamp columns in any query. It reads
literals, not comments -- discussing the old spellings is not using them, and
a guard that could not tell the difference would be turned off. A package that reaches past
the repository has not broken any behavior test -- it has reintroduced the
unowned query, and would keep passing until two Accounts shared a journal.

`internal/journal` and `internal/store` export concrete repository types;
a consumer that needs a narrower seam declares its own interface rather than
the producing package pre-cutting one. Their tests run against real SQLite
rather than a fake repository, because the guarantees under test -- composite
foreign keys, the per-connection `_foreign_keys` pragma, and conflict targets
scoped by owner -- are only provable against the real engine. A fake would
let a handler test pass while owner scoping was silently broken.
