// Package journal owns the irreplaceable operator record: data/journal.db.
//
// This is the counterpart to internal/store's re-derivable market cache, and
// the two packages exist to enforce opposite durability guarantees. Nothing
// in market.db has an author — every row can be re-fetched from the wiki API
// given enough time, so that package is free to derive coverage on the fly
// and never worries about losing a row. journal.db is the opposite: every
// row here is a record of something an operator's own account did or
// observed — a `flip run` invocation and the shortlist it produced, an
// imported GE offer, a manual reclassification of a trade — and none of it
// can be reconstructed once lost. That distinction, not file layout, is why
// runs/suggestions/ge_offers/flip_overrides live together in one file that
// is never the target of a "just delete and rebuild" operation. It is also
// why market data gained no Account owner in this schema: ownership belongs
// to facts somebody produced, not to a cache anyone may rebuild.
//
// # Every personal row has an explicit Account owner
//
// journal.db is a SHARED journal, not one file per operator. Every personal
// table carries a `user_id` column referencing users(user_id), every
// relationship between two personal rows is a COMPOSITE foreign key
// containing user_id at both ends, and the ordinary personal read and write
// paths go through UserJournal (see ForUser), which carries one Account
// identity and has no default, first-Account, or global fallback. The
// composite keys are the part that survives a bug: even hand-written SQL
// cannot attach one Account's suggestion to another Account's run, because
// there is no runs(run_id) key to point at any more — only runs(user_id,
// run_id).
//
// Two Accounts may legitimately reuse each other's client-chosen
// identifiers — the same offer UUID, observation event id, or decision id —
// so every uniqueness constraint and every conflict target is scoped by
// user_id as well.
//
// UserJournal hands out typed, Account-bound repositories and nothing else: it
// has no method that returns a connection pool, so the handle you get by NAMING
// an Account cannot be turned into SQL of the caller's own. Offer, observation,
// notified-fill, and override SQL lives here behind Offers and Overrides, and
// no other package holds a *sql.DB over this file; internal/tradelog/flipcopilot
// parses the Flip Copilot plugin's own files and hands the resulting records to
// these repositories. Six deliberately unscoped repositories are the
// exception: Accounts reaches identity data before an Account can be named;
// Sessions and AccountActions resolve a presented credential to the Account it
// names; DeviceAuthorizations and PluginAuthorizations begin without an
// Account until Browser approval resolves one; and PluginCredentials resolves
// the Account from a presented credential. They are exposed only as
// Journal.Accounts, Journal.Sessions, Journal.AccountActions,
// Journal.DeviceAuthorizations, Journal.PluginAuthorizations, and
// Journal.PluginCredentials, respectively; each owns its SQL and this package
// exposes no connection pool at all.
//
// # Run IDs are opaque; time lives in its own columns
//
// runs.run_id is a database-generated AUTOINCREMENT integer and carries no
// time meaning whatsoever. The proof-of-concept schema used a Unix-second
// run id as identity AND as event time, which silently merged two runs made
// in the same second and forced the recommendation scheduler to offset ids
// per tier — producing values that were not generation timestamps at all.
// Instead:
//
//   - created_at_ms is the run's event time (the invocation clock for a
//     `flip run`, the request time for a recommendation), and is what
//     ordering, `since` filters, and grading readiness read.
//   - score_generated_at_ms is the separate, nullable moment the scores
//     themselves were computed. Unknown stays NULL; it is never inferred
//     from an id.
//   - allocation happens inside the same transaction that writes the run's
//     suggestions, so an id is never chosen from a clock and never reused.
//     Ids are constrained to the JSON safe-integer range, because they are
//     serialized to JavaScript clients that cannot represent int64.
//
// # Tables
//
// The personal tables are runs (one row per scored invocation, carrying the
// git SHA, a semantics version, and the full resolved operator config as
// JSON), suggestions (that run's shortlist), decisions (the operator's own
// accept/skip choices), ge_offers / ge_offer_observations (the imported
// current GE offer state and the append-only history of what RuneLite
// observed), flip_overrides and notified_fills (manual flip/not-flip
// reclassifications and desktop-notification dedup), and plugin_devices.
// Calibration queries must slice by runs.semantics, never by comparing run
// timestamps against git history, so that suggestion rows whose column
// *meaning* changed across a rewrite are never blended with newer ones.
//
// plugin_devices is the real parent every `device_id` provenance column points
// at. PluginAuthorizations binds a Browser-approved PKCE request to one
// Account and Linked device; PluginCredentials consumes its code and creates
// a Plugin session with one access-token digest atomically. The v11 device
// grant and refresh-token paths remain historical compatibility code. Local CLI
// and imported rows have NULL device provenance, which is the honest value —
// they came from the operator's own filesystem, not from a Linked device.
//
// decisions is the operator's own half of the record: one row per
// accept/skip choice the RuneLite plugin's panel produced, tied to its
// same-owner run like suggestions, plus the buy/sell/qty/net_unit numbers
// that were actually on screen at the moment of the choice -- not
// re-derived from suggestions afterward, because the operator's gold/skip
// state means a live GET /api/recommendations response can size the same
// item differently than what `suggestions` journaled for that run (see
// journalScoreRun's own doc comment in internal/tradelog/web/shortlist.go
// for why suggestions journals the SCORE, not any one caller's SIZE).
// offer_uuid starts NULL and is filled in later by
// BackfillDecisionOfferUUID once the accepted offer reaches a GE slot and
// is pushed to POST /api/offers -- see that function's doc comment for the
// exact match rule.
//
// # Invariants
//
// A handful of invariants matter enough to restate here, because getting
// any one of them wrong corrupts the record silently rather than loudly:
//
//   - Foreign keys must actually be enforced on every connection this
//     package opens. SQLite defaults PRAGMA foreign_keys to OFF, and it is a
//     per-connection setting, not a per-database one — a suggestions (or
//     decisions) row naming a run this database never gained, or naming a
//     run owned by a DIFFERENT Account, must be rejected rather than
//     silently accepted.
//   - The deliberate secondary indexes are runs(user_id, created_at_ms,
//     run_id), for chronological traversal of one Account's runs now that
//     ids are not time and two Accounts' runs interleave in id order;
//     decisions(user_id, run_id); ge_offers(user_id, item_id,
//     completed_at_ms); ge_offer_observations(user_id, offer_uuid,
//     observed_at_ms, offer_seq), for reconstructing one offer in
//     client-observation order; and security_events(occurred_at_ms,
//     event_id), for chronological security audit traversal. There is
//     deliberately no run-id-only index: no query looks up a run without
//     knowing whose it is.
//   - Ordinary opening creates the owned schema for a FRESH database and
//     refuses a proof-of-concept one. A journal that still carries the old
//     unowned personal tables is not silently upgraded at startup, because
//     assigning an owner to existing rows is a decision an operator makes
//     explicitly (with a backup and a report) through
//     `flip accounts migrate-owner`, not a side effect of running any
//     command. Open returns *OwnerMigrationRequiredError and mutates
//     nothing.
//   - An old binary opening a journal.db written by a newer one (a
//     downgrade) must fail loudly with *SchemaVersionError, rather than
//     silently reading a partial or misinterpreted view of a schema it
//     doesn't fully understand.
package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// DefaultJournalPath is where the operator ledger lives: journal.db
// (irreplaceable), never market.db (re-derivable).
const DefaultJournalPath = "data/journal.db"

// SchemaVersion is bumped whenever this package changes the schema. PRAGMA
// user_version on the database file is set to this value after every
// connect. If the file's stored version is ever higher than SchemaVersion,
// this code is older than the database it is opening (a downgrade) and
// Open returns *SchemaVersionError rather than proceeding.
//
// Versions 1..6 were the proof-of-concept personal schema (unowned runs,
// suggestions, decisions, ge_offers, ge_offer_observations, flip_overrides,
// notified_fills). Version 7 added the identity/bootstrap tables (users,
// password_credentials, security_events, bootstrap_state) beside them, and
// is therefore the last and only dependency-complete proof-of-concept
// shape: the one an operator's real journal is in today.
//
// v8 replaces all seven personal tables with their Account-owned shapes and
// adds plugin_devices (see plans/userlogin/contracts/schema.md step 02).
// There is no in-place v7 -> v8 migration at connect time, and deliberately
// so: conversion has to choose an owner, preserve historical time meaning,
// and produce a verified backup, which is `flip accounts migrate-owner`'s
// job, not a startup side effect. Open creates v8 directly for a fresh
// database and returns *OwnerMigrationRequiredError for a v1..v7 one.
//
// v9 adds browser_sessions (plans/userlogin/contracts/schema.md step 03):
// durable, cookie-backed Browser sessions for issue #29 (T2). Unlike v7->v8,
// this is a plain additive CREATE TABLE with no existing rows to reinterpret,
// so it applies at connect time like any other ordinary migration -- there is
// nothing here for an operator to back up or convert first.
//
// v10 adds account_actions (plans/userlogin/contracts/schema.md step 04):
// single-use, purpose-scoped Account actions for issue #71. Additive in the
// same way v9 was -- a new table, no existing row reinterpreted -- so it too
// is an ordinary connect-time upgrade.
//
// v11 adds device_authorizations, plugin_sessions, plugin_refresh_tokens and
// plugin_access_tokens (plans/userlogin/contracts/schema.md step 05): the
// device-authorization grant a Plugin polls with, and the Plugin session
// (with its rotating refresh and access credentials) an approved grant is
// exchanged for. Issue #87's whole scope. Additive in the same way v9 and
// v10 were -- four new tables, nothing existing reinterpreted.
// v12 adds plugin_authorizations for the loopback S256 PKCE flow. The v11
// device grants remain historical rows; no migration reinterprets them.
const SchemaVersion = 12

// firstOwnedSchemaVersion is the lowest stored user_version that already
// carries the Account-owned personal schema (v8, see SchemaVersion's doc
// comment). Every legacy-detection check below (hasLegacyPersonalSchema)
// only means anything for a database stamped BELOW this: the owned schema
// intentionally reuses the same seven table names the v1..v6
// proof-of-concept schema used (see hasLegacyPersonalSchema's own doc
// comment), so table-name presence alone cannot tell "genuinely legacy" and
// "owned, just older than today's SchemaVersion" apart. Before this
// constant existed, that distinction was implicit in "a database at
// SchemaVersion never reaches the check" -- true only as long as
// SchemaVersion never advanced past its very first owned value. Issue #29's
// v8->v9 bump (a purely additive browser_sessions table, nothing to do with
// ownership) is what exposed that: a real v8 journal, opened by v9 code,
// used to be misreported as needing `accounts migrate-owner` all over
// again. See TestOpenTreatsAnOlderOwnedSchemaAsAnOrdinaryUpgrade.
const firstOwnedSchemaVersion = 8

// MaxSafeInteger is the largest integer a JSON number can carry without
// losing precision in a JavaScript client (2^53 - 1). Database-generated
// run and decision identities are constrained to it -- in the schema, so
// raw SQL is bound by it too, and again at allocation for a legible error
// -- because they are serialized to the browser SPA and the RuneLite
// plugin, and an id that silently changes value in transit is worse than a
// refused write.
const MaxSafeInteger int64 = 9007199254740991

// identitySchema is step 01 of plans/userlogin/contracts/schema.md: the
// account identity and bootstrap tables. Every personal table's user_id
// references users(user_id) from here.
//
// email is the display copy of whatever the operator typed (trimmed only);
// email_key is internal/auth's normalized form (trimmed + lowercased, see
// auth.NormalizeEmail) and is what UNIQUE and every login lookup use, so
// two case- or whitespace-variant spellings of the same address can never
// register two accounts.
//
// security_events.metadata_json is allowlisted structured context a caller
// chooses to record (never raw request bodies, email addresses, credential
// material, or IP/cookie values -- see the schema contract) and so is
// validated with json_valid rather than trusted freeform text.
const identitySchema = `
CREATE TABLE IF NOT EXISTS users (
    user_id              TEXT NOT NULL PRIMARY KEY,
    email                TEXT NOT NULL,
    email_key            TEXT NOT NULL UNIQUE,
    display_name         TEXT NOT NULL,
    status               TEXT NOT NULL CHECK (status IN ('pending', 'active', 'deactivated', 'disabled')),
    role                 TEXT NOT NULL CHECK (role IN ('user', 'admin')),
    email_verified_at_ms INTEGER,
    created_at_ms        INTEGER NOT NULL,
    updated_at_ms        INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS password_credentials (
    user_id       TEXT NOT NULL PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    password_hash TEXT NOT NULL,
    changed_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS security_events (
    event_id        TEXT NOT NULL PRIMARY KEY,
    occurred_at_ms  INTEGER NOT NULL,
    actor_user_id   TEXT REFERENCES users(user_id) ON DELETE SET NULL,
    subject_user_id TEXT REFERENCES users(user_id) ON DELETE SET NULL,
    event_type      TEXT NOT NULL,
    outcome         TEXT NOT NULL,
    request_id      TEXT,
    metadata_json   TEXT NOT NULL CHECK (json_valid(metadata_json))
);

CREATE INDEX IF NOT EXISTS security_events_time
    ON security_events (occurred_at_ms, event_id);

CREATE TABLE IF NOT EXISTS bootstrap_state (
    singleton        INTEGER PRIMARY KEY CHECK (singleton = 1),
    completed_at_ms  INTEGER NOT NULL,
    initial_owner_id TEXT REFERENCES users(user_id) ON DELETE SET NULL
);
`

// ownedSchema is step 02 of plans/userlogin/contracts/schema.md: every
// personal table in its final Account-owned shape, plus plugin_devices, the
// Linked-device parent later device authorization and Plugin sessions use.
//
// Three structural rules run through all of it, and each one is load-bearing
// rather than stylistic:
//
//   - user_id REFERENCES users(user_id) ON DELETE CASCADE gives every row
//     exactly one owner, and makes deleting an Account remove its record
//     rather than orphan it.
//   - every relationship between two personal rows is a COMPOSITE foreign
//     key carrying user_id at both ends. suggestions do not reference
//     runs(run_id); they reference runs(user_id, run_id). That is what makes
//     cross-Account attachment impossible in SQL rather than merely absent
//     from the Go code.
//   - CHECK constraints restate the enum, boolean, range and JSON
//     invariants the repository already validates, so a value that reached
//     the file some other way (a migration, a repair, a future writer) is
//     still refused by the database itself.
//
// plugin_devices exists so device provenance columns point at a real parent
// from the first version that has them; the v11 device-authorization and
// Plugin-credential tables later add behavior on that same parent. Local CLI
// and imported rows leave device_id NULL.
const ownedSchema = `
CREATE TABLE IF NOT EXISTS plugin_devices (
    device_id       TEXT NOT NULL PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL CHECK (created_at_ms >= 0),
    last_seen_at_ms INTEGER CHECK (last_seen_at_ms IS NULL OR last_seen_at_ms >= 0),
    revoked_at_ms   INTEGER CHECK (revoked_at_ms IS NULL OR revoked_at_ms >= 0),
    UNIQUE (user_id, device_id)
);

CREATE TABLE IF NOT EXISTS runs (
    run_id                INTEGER PRIMARY KEY AUTOINCREMENT
                          CHECK (run_id > 0 AND run_id <= 9007199254740991),
    user_id               TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    created_at_ms         INTEGER NOT NULL CHECK (created_at_ms >= 0),
    score_generated_at_ms INTEGER CHECK (score_generated_at_ms IS NULL OR score_generated_at_ms >= 0),
    source                TEXT NOT NULL CHECK (source IN ('import', 'cli', 'recommendation')),
    git_sha               TEXT NOT NULL,
    semantics             INTEGER NOT NULL,
    config_json           TEXT NOT NULL CHECK (json_valid(config_json)),
    request_key           TEXT,
    request_hash          TEXT,
    response_json         TEXT CHECK (response_json IS NULL OR json_valid(response_json)),
    preferences_version   INTEGER,
    UNIQUE (user_id, run_id)
);

CREATE INDEX IF NOT EXISTS runs_user_time
    ON runs (user_id, created_at_ms, run_id);

CREATE UNIQUE INDEX IF NOT EXISTS runs_user_request
    ON runs (user_id, request_key) WHERE request_key IS NOT NULL;

CREATE TABLE IF NOT EXISTS suggestions (
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    run_id        INTEGER NOT NULL,
    item_id       INTEGER NOT NULL,
    name          TEXT NOT NULL,
    buy_price     INTEGER NOT NULL CHECK (buy_price >= 0),
    sell_price    INTEGER NOT NULL CHECK (sell_price >= 0),
    qty           INTEGER NOT NULL CHECK (qty >= 0),
    net_unit      REAL NOT NULL,
    e_profit      REAL NOT NULL,
    p_buy         REAL NOT NULL CHECK (p_buy BETWEEN 0 AND 1),
    p_sell        REAL NOT NULL CHECK (p_sell BETWEEN 0 AND 1),
    p_buy_lcb     REAL CHECK (p_buy_lcb IS NULL OR p_buy_lcb BETWEEN 0 AND 1),
    p_sell_lcb    REAL CHECK (p_sell_lcb IS NULL OR p_sell_lcb BETWEEN 0 AND 1),
    ess_buy       REAL CHECK (ess_buy IS NULL OR ess_buy >= 0),
    ess_sell      REAL CHECK (ess_sell IS NULL OR ess_sell >= 0),
    q             REAL NOT NULL,
    horizon_hours REAL NOT NULL CHECK (horizon_hours > 0),
    sell_window_hours   REAL CHECK (sell_window_hours IS NULL OR sell_window_hours > 0),
    expected_hold_h     REAL CHECK (expected_hold_h IS NULL OR expected_hold_h >= 0),
    expected_buy_wait_h REAL CHECK (expected_buy_wait_h IS NULL OR expected_buy_wait_h >= 0),
    PRIMARY KEY (user_id, run_id, item_id),
    FOREIGN KEY (user_id, run_id) REFERENCES runs (user_id, run_id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS ge_offers (
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    uuid            TEXT NOT NULL,
    device_id       TEXT,
    item_id         INTEGER NOT NULL,
    item_name       TEXT NOT NULL,
    is_buy          INTEGER NOT NULL CHECK (is_buy IN (0, 1)),
    price           INTEGER NOT NULL CHECK (price >= 0),
    qty_filled      INTEGER NOT NULL CHECK (qty_filled >= 0),
    qty_total       INTEGER NOT NULL CHECK (qty_total >= 0),
    slot            INTEGER,
    state           TEXT NOT NULL,
    completed_at_ms INTEGER CHECK (completed_at_ms IS NULL OR completed_at_ms >= 0),
    posted_at_ms    INTEGER CHECK (posted_at_ms IS NULL OR posted_at_ms >= 0),
    imported_at_ms  INTEGER NOT NULL CHECK (imported_at_ms >= 0),
    spent           INTEGER CHECK (spent IS NULL OR spent >= 0),
    PRIMARY KEY (user_id, uuid),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS offers_user_item
    ON ge_offers (user_id, item_id, completed_at_ms);

CREATE TABLE IF NOT EXISTS ge_offer_observations (
    user_id        TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    event_id       TEXT NOT NULL,
    device_id      TEXT,
    offer_uuid     TEXT NOT NULL,
    offer_seq      INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled     INTEGER NOT NULL CHECK (qty_filled >= 0),
    spent          INTEGER CHECK (spent IS NULL OR spent >= 0),
    state          TEXT NOT NULL,
    kind           TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal')),
    imported_at_ms INTEGER NOT NULL CHECK (imported_at_ms >= 0),
    PRIMARY KEY (user_id, event_id),
    UNIQUE (user_id, offer_uuid, offer_seq),
    FOREIGN KEY (user_id, offer_uuid) REFERENCES ge_offers (user_id, uuid) ON DELETE CASCADE,
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS observations_user_offer_time
    ON ge_offer_observations (user_id, offer_uuid, observed_at_ms, offer_seq);

CREATE TABLE IF NOT EXISTS decisions (
    row_id        INTEGER PRIMARY KEY AUTOINCREMENT
                  CHECK (row_id > 0 AND row_id <= 9007199254740991),
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    device_id     TEXT,
    decided_at_ms INTEGER NOT NULL CHECK (decided_at_ms >= 0),
    run_id        INTEGER NOT NULL,
    item_id       INTEGER NOT NULL,
    action        TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
    buy           INTEGER NOT NULL CHECK (buy >= 0),
    sell          INTEGER NOT NULL CHECK (sell >= 0),
    qty           INTEGER NOT NULL CHECK (qty >= 0),
    net_unit      REAL NOT NULL,
    offer_uuid    TEXT,
    decision_id   TEXT NOT NULL CHECK (length(decision_id) BETWEEN 1 AND 128),
    FOREIGN KEY (user_id, run_id) REFERENCES runs (user_id, run_id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, offer_uuid) REFERENCES ge_offers (user_id, uuid),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS decisions_user_decision
    ON decisions (user_id, decision_id);

CREATE INDEX IF NOT EXISTS decisions_user_run
    ON decisions (user_id, run_id);

CREATE TABLE IF NOT EXISTS flip_overrides (
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    uuid          TEXT NOT NULL,
    override      TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at_ms INTEGER NOT NULL CHECK (updated_at_ms >= 0),
    PRIMARY KEY (user_id, uuid),
    FOREIGN KEY (user_id, uuid) REFERENCES ge_offers (user_id, uuid) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS notified_fills (
    user_id        TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    uuid           TEXT NOT NULL,
    notified_at_ms INTEGER NOT NULL CHECK (notified_at_ms >= 0),
    PRIMARY KEY (user_id, uuid),
    FOREIGN KEY (user_id, uuid) REFERENCES ge_offers (user_id, uuid) ON DELETE CASCADE
) WITHOUT ROWID;
`

// sessionSchema is step 03 of plans/userlogin/contracts/schema.md:
// browser_sessions, the durable store behind issue #29's Browser login.
//
// token_hash, never a usable token, is what every lookup and write goes
// through: the SQLite store adapter (internal/tradelog/web/sessions.go)
// asks SCS to hash the presented cookie value before it ever reaches this
// table (scs.SessionManager.HashTokenInStore), so a stolen copy of
// journal.db contains nothing that can authenticate a request. session_id
// is a separate, safe-to-display identifier for the session-listing endpoint
// (issue #30, T3) -- it is generated once at creation and never
// derived from the token.
//
// user_id is nullable ONLY for the short-lived pre-authentication state a
// caller accumulates before login (CSRF token issuance, an abandoned login
// attempt): a save that attaches an owner must also carry
// authenticated_at_ms in the same statement, so a row can never claim
// authenticated status without recording when that happened, and never the
// reverse.
//
// revoked_at_ms is a tombstone, not a delete: logout and login's own
// pre-auth rotation both revoke through the same column, and the store
// adapter's Commit refuses to clear it, so a save racing a revocation can
// never resurrect the row it lost the race to (see that file's doc
// comment). The two indexes are what the store's own capacity check
// (COUNT active sessions for one Account) and expiry sweep need --
// (user_id, expires_at_ms) for the former, (expires_at_ms) alone for a
// future owner-agnostic cleanup job.
const sessionSchema = `
CREATE TABLE IF NOT EXISTS browser_sessions (
    session_id          TEXT NOT NULL PRIMARY KEY,
    user_id              TEXT REFERENCES users(user_id) ON DELETE CASCADE,
    token_hash           TEXT NOT NULL UNIQUE,
    data                 BLOB NOT NULL,
    created_at_ms        INTEGER NOT NULL CHECK (created_at_ms >= 0),
    last_seen_at_ms      INTEGER NOT NULL CHECK (last_seen_at_ms >= 0),
    expires_at_ms        INTEGER NOT NULL CHECK (expires_at_ms >= 0),
    authenticated_at_ms  INTEGER CHECK (authenticated_at_ms IS NULL OR authenticated_at_ms >= 0),
    revoked_at_ms        INTEGER CHECK (revoked_at_ms IS NULL OR revoked_at_ms >= 0),
    user_agent_label     TEXT NOT NULL,
    CHECK ((user_id IS NULL AND authenticated_at_ms IS NULL)
        OR (user_id IS NOT NULL AND authenticated_at_ms IS NOT NULL))
);

CREATE INDEX IF NOT EXISTS browser_sessions_user_expiry
    ON browser_sessions (user_id, expires_at_ms);

CREATE INDEX IF NOT EXISTS browser_sessions_expiry
    ON browser_sessions (expires_at_ms);
`

// actionSchema is step 04 of plans/userlogin/contracts/schema.md:
// account_actions, the single-use credential behind every Account lifecycle
// transition that has to be proven through email -- verifying an address,
// resetting a forgotten password, adopting a new one.
//
// Like browser_sessions this table stores token_hash and never a token, so
// a stolen copy of journal.db redeems nothing. The difference is that a
// session token is minted and presented by the same browser, while an
// action token leaves the system entirely: it travels through mail, sits in
// an inbox, and comes back days later. Everything unusual about this shape
// follows from that.
//
//   - purpose is the token's whole authority, and it is a column rather
//     than an implication of the target fields so that redemption can be
//     scoped by it: a verification link submitted to the password-reset
//     endpoint matches no row at all. The CHECK lists all four values
//     internal/auth declares, including the reactivate the privacy feature
//     will issue, so the shared table reaches its final shape once instead
//     of being altered per lifecycle feature.
//   - target_email/target_email_key say WHICH address an action is about,
//     and are constrained to the purposes that have one: an email change is
//     defined by its proposed target, and a verification by the address it
//     was sent to, so a link issued for an address that has since changed
//     cannot verify the new one. A password reset and a reactivation act on
//     the identity that already exists and must carry no target. The pair
//     is all-or-nothing for the same reason users.email/email_key are: a
//     display form without its lookup key is an address nothing can compare.
//   - there is no superseded or revoked column, and that is deliberate
//     rather than an omission. Superseding an older action and revoking
//     every outstanding one both collapse expires_at_ms to the moment it
//     happened (never later than it already was), which leaves consumed_at_ms
//     meaning exactly one thing -- a bearer redeemed this -- and leaves a
//     superseded token immediately eligible for the same post-expiry purge
//     as any other dead one. Redemption treats expired, superseded and
//     revoked identically anyway; api.md step 04 requires a submitter not be
//     able to tell them apart.
//   - expires_at_ms >= created_at_ms is what keeps that collapse honest. An
//     action may be ended the instant it was created, but never earlier: a
//     clock that ran backwards between creating an action and ending it is
//     refused loudly here rather than stored as a row whose own history
//     does not make sense.
//
// The (user_id, purpose, expires_at_ms) index is the one schema.md names,
// and it is what supersession and revocation read: both select one
// Account's live actions, either of one purpose or of all of them.
const actionSchema = `
CREATE TABLE IF NOT EXISTS account_actions (
    action_id        TEXT NOT NULL PRIMARY KEY,
    user_id          TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    token_hash       TEXT NOT NULL UNIQUE,
    purpose          TEXT NOT NULL CHECK (purpose IN
                         ('verify_email', 'reset_password', 'change_email', 'reactivate')),
    target_email     TEXT,
    target_email_key TEXT,
    created_at_ms    INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms    INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    consumed_at_ms   INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= 0),
    CHECK ((target_email IS NULL) = (target_email_key IS NULL)),
    CHECK ((purpose IN ('verify_email', 'change_email')) = (target_email IS NOT NULL))
);

CREATE INDEX IF NOT EXISTS account_actions_user_purpose_expiry
    ON account_actions (user_id, purpose, expires_at_ms);
`

// deviceSchema is step 05 of plans/userlogin/contracts/schema.md: the
// device-authorization grant a Plugin polls with, and the Plugin session --
// with its rotating refresh and access credentials -- an approved grant is
// exchanged for. This is issue #87's whole scope: durable, transaction-safe
// storage with no HTTP route, OAuth library, or protocol behavior of its
// own; internal/journal's device_grants.go and plugin_credentials.go are
// where the transactions that give these tables their concurrency
// properties live.
//
// Every secret column here is a one-way digest, never a redeemable value --
// see internal/auth's DeviceCode, PluginRefreshToken, PluginAccessToken and
// UserCode, whose Hash methods are the only way a caller produces one of
// these strings. device_code_hash, the two token_hash columns, and
// user_code_hash are exactly the columns a caller ever compares against;
// nothing here can be replayed by a reader of the file alone. user_code_hash
// is the one exception worth restating: it is a SERVER-KEYED digest
// (UserCode.Hash's key argument), not a plain one, because the code it
// digests is short enough for a person to type and therefore short enough
// for an offline reader to enumerate outright without that key -- see
// UserCode.Hash's doc comment.
//
//   - device_authorizations is the grant itself. user_id and device_id start
//     NULL (nothing is resolved until Browser approval) and the schema
//     enforces they are set together, never one without the other:
//     "Browser approval resolves it against the authenticated user's
//     devices before setting user_id/device_id" (schema.md step 05).
//     requested_device_id carries no FK at all -- schema.md is explicit that
//     it "is an untrusted reauthorization hint, not a foreign key or
//     identity proof" -- so a caller may submit any string there and it is
//     read, never joined. status is the CHECK-constrained protocol state
//     machine (pending/approved/denied/consumed); device_grants.go's
//     transactions are what make "exactly one pending grant becomes
//     approved or denied" and "an approved grant is consumed exactly once"
//     true under concurrency, not this DDL alone.
//   - plugin_sessions is one Plugin's authenticated session with one Linked
//     device, unlike browser_sessions never nullable-owned: a Plugin session
//     is born already naming both, because it only ever comes from an
//     approved grant that has already resolved them. UNIQUE(user_id,
//     session_id) exists so plugin_refresh_tokens and plugin_access_tokens
//     can each carry a real composite FK back to it, exactly as
//     runs(user_id, run_id) backs suggestions -- session_id alone is already
//     a PRIMARY KEY, but a bare `session_id` foreign key would let SQL
//     attach one Account's refresh token to another Account's session.
//     revoke_reason is never set without revoked_at_ms (the CHECK says so);
//     the reverse is allowed, because a revocation the family registry
//     issues (revocation.go's credentialFamilyRevokers) is not required to
//     explain itself the way a targeted "log out this device" action will.
//   - plugin_refresh_tokens is the rotating half of the family: each row's
//     parent_token_hash names the row it superseded (NULL for a family's
//     first refresh credential, minted alongside its plugin_session), and
//     used_at_ms marks a token consumed by rotation WITHOUT deleting it --
//     schema.md step 05 requires spent digests stay readable "so replay
//     stays detectable" for the rest of the family's life, which is exactly
//     why there is no ON DELETE CASCADE path that could remove one before
//     its session expires. parent_token_hash carries no FK: the chain is
//     read by application code (plugin_credentials.go), and a family's first
//     row would otherwise need a self-reference exception this schema does
//     not carve out.
//   - plugin_access_tokens is the short-lived credential a Plugin presents
//     on ordinary requests. It has no revoked_at_ms of its own -- schema.md
//     step 05 says why: "Check account, device, and family state on every
//     bearer request; token expiry alone does not implement immediate
//     revocation." An access token's validity is never decided by this
//     table alone; a caller must also check its session's revoked_at_ms.
//
// FOREIGN KEY (user_id, device_id/session_id) is a COMPOUND key at every one
// of these joints, for the reason every other composite key in this schema
// exists: it enforces the same Account at both ends, so hand-written SQL
// cannot attach one Account's session to another Account's device, or one
// Account's refresh token to another Account's session.
const deviceSchema = `
CREATE TABLE IF NOT EXISTS device_authorizations (
    authorization_id      TEXT NOT NULL PRIMARY KEY,
    device_code_hash      TEXT NOT NULL UNIQUE,
    user_code_hash        TEXT NOT NULL UNIQUE,
    client_id             TEXT NOT NULL,
    device_name           TEXT NOT NULL,
    scope                 TEXT NOT NULL,
    requested_device_id   TEXT,
    user_id               TEXT REFERENCES users(user_id) ON DELETE CASCADE,
    device_id             TEXT,
    status                TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'denied', 'consumed')),
    created_at_ms         INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms         INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    poll_interval_seconds INTEGER NOT NULL CHECK (poll_interval_seconds > 0),
    last_polled_at_ms     INTEGER CHECK (last_polled_at_ms IS NULL OR last_polled_at_ms >= 0),
    consumed_at_ms        INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= 0),
    library_data_json     TEXT NOT NULL CHECK (json_valid(library_data_json)),
    CHECK ((user_id IS NULL) = (device_id IS NULL)),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);

CREATE INDEX IF NOT EXISTS device_authorizations_expiry
    ON device_authorizations (expires_at_ms);

CREATE TABLE IF NOT EXISTS plugin_sessions (
    session_id      TEXT NOT NULL PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    device_id       TEXT NOT NULL,
    scope           TEXT NOT NULL,
    created_at_ms   INTEGER NOT NULL CHECK (created_at_ms >= 0),
    last_seen_at_ms INTEGER CHECK (last_seen_at_ms IS NULL OR last_seen_at_ms >= 0),
    expires_at_ms   INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    revoked_at_ms   INTEGER CHECK (revoked_at_ms IS NULL OR revoked_at_ms >= 0),
    revoke_reason   TEXT CHECK (revoke_reason IS NULL OR revoked_at_ms IS NOT NULL),
    UNIQUE (user_id, session_id),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);

CREATE INDEX IF NOT EXISTS plugin_sessions_user_device
    ON plugin_sessions (user_id, device_id);

CREATE TABLE IF NOT EXISTS plugin_refresh_tokens (
    token_hash        TEXT NOT NULL PRIMARY KEY,
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id        TEXT NOT NULL,
    parent_token_hash TEXT,
    created_at_ms     INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms     INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    used_at_ms        INTEGER CHECK (used_at_ms IS NULL OR used_at_ms >= 0),
    revoked_at_ms     INTEGER CHECK (revoked_at_ms IS NULL OR revoked_at_ms >= 0),
    library_data_json TEXT NOT NULL CHECK (json_valid(library_data_json)),
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS plugin_refresh_tokens_user_session
    ON plugin_refresh_tokens (user_id, session_id);

CREATE TABLE IF NOT EXISTS plugin_access_tokens (
    token_hash        TEXT NOT NULL PRIMARY KEY,
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id        TEXT NOT NULL,
    created_at_ms     INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms     INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    library_data_json TEXT NOT NULL CHECK (json_valid(library_data_json)),
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS plugin_access_tokens_expiry
    ON plugin_access_tokens (expires_at_ms);
`

// pluginAuthorizationSchema is additive to v11. A request has no owner until
// an authenticated Browser Principal decides it. Only digests of the
// authorization code and subsequent access token reach this database.
const pluginAuthorizationSchema = `
CREATE TABLE IF NOT EXISTS plugin_authorizations (
    request_id           TEXT NOT NULL PRIMARY KEY,
    client_id            TEXT NOT NULL CHECK (client_id = 'flip-runelite'),
    redirect_uri         TEXT NOT NULL,
    code_challenge       TEXT NOT NULL,
    scope                TEXT NOT NULL,
    state                TEXT NOT NULL,
    device_name          TEXT NOT NULL,
    requested_device_id  TEXT,
    user_id              TEXT REFERENCES users(user_id) ON DELETE CASCADE,
    device_id            TEXT,
    status               TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'denied', 'consumed', 'revoked')),
    created_at_ms        INTEGER NOT NULL CHECK (created_at_ms >= 0),
    request_expires_at_ms INTEGER NOT NULL CHECK (request_expires_at_ms > created_at_ms),
    decided_at_ms        INTEGER CHECK (decided_at_ms IS NULL OR decided_at_ms >= created_at_ms),
    code_hash            TEXT UNIQUE,
    code_expires_at_ms   INTEGER CHECK (code_expires_at_ms IS NULL OR code_expires_at_ms > decided_at_ms),
    consumed_at_ms       INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= decided_at_ms),
    CHECK ((user_id IS NULL) = (device_id IS NULL)),
    CHECK ((status = 'pending' AND user_id IS NULL AND decided_at_ms IS NULL AND code_hash IS NULL AND code_expires_at_ms IS NULL AND consumed_at_ms IS NULL)
        OR (status = 'denied' AND user_id IS NULL AND decided_at_ms IS NOT NULL AND code_hash IS NULL AND code_expires_at_ms IS NULL AND consumed_at_ms IS NULL)
        OR (status = 'approved' AND user_id IS NOT NULL AND decided_at_ms IS NOT NULL AND code_hash IS NOT NULL AND code_expires_at_ms IS NOT NULL AND consumed_at_ms IS NULL)
        OR (status = 'consumed' AND user_id IS NOT NULL AND decided_at_ms IS NOT NULL AND code_hash IS NOT NULL AND code_expires_at_ms IS NOT NULL AND consumed_at_ms IS NOT NULL)
        OR (status = 'revoked' AND user_id IS NOT NULL AND decided_at_ms IS NOT NULL AND code_hash IS NOT NULL AND code_expires_at_ms IS NOT NULL AND consumed_at_ms IS NULL)),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);
CREATE INDEX IF NOT EXISTS plugin_authorizations_expiry ON plugin_authorizations (request_expires_at_ms);
CREATE INDEX IF NOT EXISTS plugin_authorizations_user_status ON plugin_authorizations (user_id, status);
`

// legacyPersonalTables are the proof-of-concept personal tables whose
// presence in a database stamped below SchemaVersion proves it holds
// unowned operator records. They are named here rather than inferred from
// `sqlite_master` shapes because detection has to be decidable without
// interpreting any of the rows: this check runs on every ordinary open, and
// the only thing it may conclude is "refuse and point at the converter".
var legacyPersonalTables = []string{
	"runs", "suggestions", "decisions", "ge_offers",
	"ge_offer_observations", "flip_overrides", "notified_fills",
}

// SchemaVersionError is returned when journal.db's stored PRAGMA
// user_version is newer than this code's SchemaVersion — i.e. this is an
// old binary opening a database written by a newer one (a downgrade).
// Failing loudly beats silently reading a partial or mismatched view.
type SchemaVersionError struct {
	JournalPath   string
	StoredVersion int
}

func (e *SchemaVersionError) Error() string {
	return fmt.Sprintf(
		"%s was written by a newer schema (user_version=%d) than this code supports "+
			"(SCHEMA_VERSION=%d). Refusing to open a journal.db that a downgrade could "+
			"silently corrupt or misread -- upgrade this checkout before touching it.",
		e.JournalPath, e.StoredVersion, SchemaVersion,
	)
}

// OwnerMigrationRequiredError is returned when journal.db still holds the
// proof-of-concept personal tables, whose rows have no Account owner.
//
// Ordinary opening refuses that database and changes NOTHING about it --
// not one row, not the schema, not the stored version. Assigning an owner
// to an existing operator record is a deliberate, backed-up, reported
// conversion an operator runs once (`flip accounts migrate-owner`), never
// something a `flip run` or a server start does on their behalf. The
// alternative -- quietly stamping every legacy row with the only Account in
// the file -- would be unrecoverable the moment it guessed wrong.
type OwnerMigrationRequiredError struct {
	JournalPath   string
	StoredVersion int
}

func (e *OwnerMigrationRequiredError) Error() string {
	return fmt.Sprintf(
		"%s holds the proof-of-concept personal schema (user_version=%d), whose runs, "+
			"suggestions, decisions, offers and overrides have no account owner. This code "+
			"reads only the account-owned schema (SCHEMA_VERSION=%d) and will not assign an "+
			"owner on its own. Convert it explicitly, with a backup:\n"+
			"    flip accounts list\n"+
			"    flip accounts migrate-owner --user <id> --backup <path> --dry-run\n"+
			"    flip accounts migrate-owner --user <id> --backup <path>\n"+
			"Nothing in the journal has been changed.",
		e.JournalPath, e.StoredVersion, SchemaVersion,
	)
}

// Journal is the connection and schema owner for journal.db.
//
// It deliberately exposes no personal read or write of its own: runs,
// suggestions, decisions, offers and their relatives are reachable only
// through ForUser, so that "which Account is this for?" is answered once,
// at the edge, instead of being an argument every call site could forget.
// What stays here is what has no owner to scope by -- schema, connection
// lifetime, and the identity tables themselves.
//
// database/sql hands out a *pool* of physical connections, and PRAGMA
// foreign_keys is a per-connection setting SQLite defaults to OFF — a
// pragma executed once against whichever connection happened to be checked
// out would silently stop applying the moment the pool opened a second
// physical connection. Rather than constrain the pool to a single
// connection (which would serialize every query, including the read-heavy
// tradelog web API that also opens this file), Open sets `_foreign_keys=on`
// (and `_journal_mode=WAL`) in the DSN itself: modernc.org/sqlite applies
// DSN pragmas at physical-connection-open time, so every connection the
// pool ever creates gets foreign_keys ON before this package's code can
// touch it, not just the first one. With composite ownership keys that
// pragma is now what separates two Accounts, not merely what catches a
// typo.
type Journal struct {
	JournalPath string
	db          *sql.DB
}

// journalFileMode is the mode a journal.db this package CREATES is born
// with. Since v7 this file holds password_credentials.password_hash, so the
// default 0666&^umask (0644 on a typical machine) would leave an operator's
// credential readable by every account on the host. Since v8 it also holds
// several Accounts' trading records in one file, which sharpens the same
// point. SQLite derives the -wal and -shm files' mode from the main
// database file's, so setting it once here covers all three.
const journalFileMode fs.FileMode = 0o600

// Open opens (creating if absent) a journal.db at journalPath, applies this
// package's schema, and runs the connect-time version check. The caller
// must Close it.
//
// A fresh database is created directly in the current owned schema. A
// database holding the proof-of-concept personal schema is refused, without
// modification, as *OwnerMigrationRequiredError; one written by a newer
// binary is refused as *SchemaVersionError.
func Open(journalPath string) (*Journal, error) {
	if err := os.MkdirAll(filepath.Dir(journalPath), 0o755); err != nil {
		return nil, fmt.Errorf("journal: mkdir %s: %w", filepath.Dir(journalPath), err)
	}
	// Claim the file before the driver can, so a journal this process brings
	// into existence is private from its first byte rather than after a
	// window in which it was readable. O_EXCL, and an EXIST that is not an
	// error, are what keep this to creation only: an operator's existing
	// journal.db keeps whatever mode they gave it -- silently re-permissioning
	// a file this package did not create is not this function's call to make.
	if f, err := os.OpenFile(journalPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, journalFileMode); err == nil {
		if err := f.Close(); err != nil {
			return nil, fmt.Errorf("journal: create %s: %w", journalPath, err)
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("journal: create %s: %w", journalPath, err)
	}

	// Decide whether this file may be opened AT ALL before opening it for
	// real, because the real DSN below switches the database into WAL mode
	// -- a durable change to the file header. A refusal has to leave a
	// proof-of-concept journal exactly as it found it, down to its journal
	// mode, so the version check cannot come after that switch.
	if err := refuseUnopenableSchema(journalPath); err != nil {
		return nil, err
	}

	// modernc.org/sqlite accepts the bare filesystem path (optionally
	// prefixed "file:") followed by its own query-string pragmas; it does
	// not URL-escape the path itself, so build the DSN by simple
	// concatenation rather than through net/url (which would mangle a path
	// containing "/").
	// _busy_timeout=5000 is not decoration: independent processes can write
	// this operator record at the same time. Without a busy timeout SQLite
	// returns SQLITE_BUSY on the first contended write instead of waiting.
	dsn := journalPath + "?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000"

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("journal: open %s: %w", journalPath, err)
	}

	j := &Journal{JournalPath: journalPath, db: db}
	if err := j.migrateWaitingOutContention(); err != nil {
		db.Close()
		return nil, err
	}
	return j, nil
}

// openBusyTimeout and openBusyRetryDelay bound how long Open waits out
// another process opening this same journal at the same moment.
//
// The DSN's _busy_timeout covers statements SQLite retries through its busy
// handler, but NOT the DSN's own `PRAGMA journal_mode=WAL`: converting a
// brand-new database to WAL needs an exclusive lock, and a contended attempt
// is answered with SQLITE_BUSY straight away rather than waited out. That
// makes the very first physical connection -- the one Conn() opens inside
// migrate() -- the one place in this package a busy timeout does not protect.
//
// Independent `flip` processes do open this file at the same moment; several
// concurrent `flip accounts bootstrap` invocations racing to create a fresh
// journal is the case that found this. Waiting the contention out here is
// what keeps that race resolvable by the bootstrap transaction (where one
// contender wins and the rest are told the journal is already bootstrapped)
// instead of surfacing a raw driver lock error to an operator.
const (
	openBusyTimeout    = 5 * time.Second
	openBusyRetryDelay = 25 * time.Millisecond
)

func (j *Journal) migrateWaitingOutContention() error {
	deadline := time.Now().Add(openBusyTimeout)
	for {
		err := j.migrate()
		if err == nil || !busyError(err) || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(openBusyRetryDelay)
	}
}

// busyError reports whether err is SQLite saying another connection holds a
// lock, read from the driver's numeric result code rather than by matching on
// message text. The interface is declared here rather than importing the
// driver package so this code stays driver-agnostic; SQLITE_BUSY (5) and
// SQLITE_LOCKED (6) are the primary codes every extended variant is built
// from.
func busyError(err error) bool {
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return false
	}
	switch coded.Code() & 0xFF {
	case 5, 6:
		return true
	}
	return false
}

func (j *Journal) migrate() error {
	ctx := context.Background()
	conn, err := j.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("journal: migration connection: %w", err)
	}
	defer conn.Close()

	// The version read, every applicable DDL statement, and the version stamp
	// share one immediate transaction on one physical connection. IMMEDIATE
	// serializes concurrent Open calls before either reads user_version; a
	// failure at any later statement rolls the whole schema change back, and
	// a refusal below commits nothing at all.
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("journal: begin migration: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	var stored int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&stored); err != nil {
		return fmt.Errorf("journal: read user_version: %w", err)
	}
	if stored > SchemaVersion {
		return &SchemaVersionError{JournalPath: j.JournalPath, StoredVersion: stored}
	}
	if stored < firstOwnedSchemaVersion {
		legacy, err := hasLegacyPersonalSchema(ctx, conn)
		if err != nil {
			return err
		}
		if legacy {
			return &OwnerMigrationRequiredError{JournalPath: j.JournalPath, StoredVersion: stored}
		}
	}
	if _, err := conn.ExecContext(ctx, identitySchema); err != nil {
		return fmt.Errorf("journal: apply identity schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, ownedSchema); err != nil {
		return fmt.Errorf("journal: apply owned schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, sessionSchema); err != nil {
		return fmt.Errorf("journal: apply session schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, actionSchema); err != nil {
		return fmt.Errorf("journal: apply action schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, deviceSchema); err != nil {
		return fmt.Errorf("journal: apply device schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, pluginAuthorizationSchema); err != nil {
		return fmt.Errorf("journal: apply plugin authorization schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion)); err != nil {
		return fmt.Errorf("journal: set user_version: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("journal: commit migration: %w", err)
	}
	committed = true
	return nil
}

// refuseUnopenableSchema inspects an existing journal.db WITHOUT changing
// it, and returns the typed refusal if this code must not open it.
//
// Its whole reason to exist is that a refusal has to be inert. The
// connection Open uses for real carries `_journal_mode=WAL` in its DSN, and
// modernc.org/sqlite applies DSN pragmas at physical-connection-open time --
// so by the time migrate() could read user_version on that pool, a
// delete-mode proof-of-concept journal would already have been rewritten
// into a WAL one. That is a small change, and it is still a change to a
// file this code has just decided it does not understand. This probe opens
// with no journal-mode pragma and issues only reads.
//
// A fresh or already-current database returns nil here and is handled by
// migrate(), which repeats both checks inside the schema transaction -- the
// probe is a precondition, not the authority.
func refuseUnopenableSchema(journalPath string) error {
	ctx := context.Background()
	db, err := sql.Open("sqlite", journalPath+"?_busy_timeout=5000")
	if err != nil {
		return fmt.Errorf("journal: inspect %s: %w", journalPath, err)
	}
	defer db.Close()

	// One physical connection inside one read transaction, because the
	// version and the table list must be read from ONE snapshot. Spread
	// across a pool they are not: another process creating this journal
	// right now can commit between the two reads, and the pair "version 0,
	// tables present" reads exactly like a proof-of-concept journal while
	// actually being a fresh one somebody else just finished.
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("journal: inspect %s: %w", journalPath, err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return fmt.Errorf("journal: inspect %s: %w", journalPath, err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "COMMIT") }()

	var stored int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&stored); err != nil {
		return fmt.Errorf("journal: read user_version of %s: %w", journalPath, err)
	}
	if stored > SchemaVersion {
		return &SchemaVersionError{JournalPath: journalPath, StoredVersion: stored}
	}
	if stored >= firstOwnedSchemaVersion {
		return nil
	}
	legacy, err := hasLegacyPersonalSchema(ctx, conn)
	if err != nil {
		return err
	}
	if legacy {
		return &OwnerMigrationRequiredError{JournalPath: journalPath, StoredVersion: stored}
	}
	return nil
}

// hasLegacyPersonalSchema reports whether this database already holds any of
// the unowned proof-of-concept personal tables.
//
// The check is by table NAME only, and that is enough precisely because it
// is paired with the version gate in migrate(): the owned schema uses the
// same seven names, but a database carrying it is stamped at SchemaVersion
// and never reaches here. A file stamped below it that nonetheless has a
// `runs` table can only be the proof-of-concept shape.
func hasLegacyPersonalSchema(ctx context.Context, conn *sql.Conn) (bool, error) {
	for _, table := range legacyPersonalTables {
		var name string
		err := conn.QueryRowContext(ctx,
			"SELECT name FROM sqlite_master WHERE type='table' AND name=?", table,
		).Scan(&name)
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("journal: inspect schema for %s: %w", table, err)
		}
	}
	return false, nil
}

// Close closes the underlying connection pool.
func (j *Journal) Close() error {
	return j.db.Close()
}
