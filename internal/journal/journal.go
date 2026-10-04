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
// these repositories. Five deliberately unscoped repositories are the
// exception: Accounts reaches identity data before an Account can be named;
// Sessions and AccountActions resolve a presented credential to the Account it
// names; PluginAuthorizations begin without an Account until Browser approval
// resolves one; and PluginCredentials resolves the Account from a presented
// credential. They are exposed only as Journal.Accounts, Journal.Sessions,
// Journal.AccountActions, Journal.PluginAuthorizations, and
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
// a Plugin session with one access-token digest atomically. Local CLI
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
//   - Foreign keys must actually be enforced on every connection a caller can
//     reach. The one exception is the short-lived pool that runs schema
//     initialization and upgrades, which has them off on purpose (see
//     upgradeStep) and is closed before Open returns. SQLite defaults PRAGMA
//     foreign_keys to OFF, and it is a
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
//     event_id), for chronological security audit traversal; and two
//     partial unique indexes on ge_offer_observations, (user_id, device_id,
//     offer_uuid, offer_seq) where device_id is not null and (user_id,
//     offer_uuid, offer_seq) where device_id is null. There is
//     deliberately no run-id-only index: no query looks up a run without
//     knowing whose it is.
//   - Opening creates the current schema for an empty journal and upgrades an
//     older one in place (see "Schema versions and upgrades" below). A journal
//     NEWER than the binary, and a non-empty one with no version at all, fail
//     before the connection changes the file.
//
// # Schema versions and upgrades
//
// Every merged schema change bumps SchemaVersion; a version's schema is never
// changed in place. Opening a journal stored at an older version runs the
// ordered upgradeSteps (upgrade.go) from the stored version to SchemaVersion.
// Openers of an older journal take turns on an advisory lock file; the one
// holding it first writes a checked VACUUM INTO backup next to the journal
// (journal.db.v{old}-pre-v{new}-{UTC timestamp}), then runs every missing step
// and stamps the new user_version inside the immediate transaction that also
// creates a fresh schema, so any failure rolls the whole upgrade back. One
// stderr line names the journal, the versions and the backup. Backups are never
// pruned automatically.
//
// testdata/schema_v{N}.sql is a golden, executable dump of a fresh version-N
// journal. TestSchemaGoldenMatchesFreshJournal fails when the schema changed
// without a bump, and the upgrade test builds a journal from the previous
// version's dump to prove the latest step. Process operating practice and the
// reasoning are in docs/adr/0011-upgrade-journal-on-open.md.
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

// SchemaVersion is the current journal schema. New databases are created at
// this version and older ones are upgraded to it on open. Every merged schema
// change bumps it and adds an upgrade step; see upgrade.go.
const SchemaVersion = 14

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
// Linked-device parent Plugin authorizations and sessions use.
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
// from the first version that has them; the Plugin authorization and session
// tables later add behavior on that same parent. Local CLI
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
    origin          TEXT NOT NULL DEFAULT 'imported' CHECK (origin IN ('posted', 'adopted', 'imported')),
    departed        INTEGER NOT NULL DEFAULT 0 CHECK (departed IN (0, 1)),
    pairing         TEXT NOT NULL DEFAULT 'none' CHECK (pairing IN ('none', 'paired', 'ambiguous')),
    duplicate_of    TEXT,
    first_state     TEXT,
    first_qty_filled INTEGER CHECK (first_qty_filled IS NULL OR first_qty_filled >= 0),
    PRIMARY KEY (user_id, uuid),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id),
    FOREIGN KEY (user_id, duplicate_of) REFERENCES ge_offers (user_id, uuid),
    CHECK ((pairing = 'paired') = (duplicate_of IS NOT NULL)),
    CHECK ((origin = 'adopted') = (first_state IS NOT NULL AND first_qty_filled IS NOT NULL)),
    CHECK ((first_state IS NULL) = (first_qty_filled IS NULL))
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS offers_user_item
    ON ge_offers (user_id, item_id, completed_at_ms);

CREATE TABLE IF NOT EXISTS ge_offer_observations (
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    event_id          TEXT NOT NULL,
    device_id         TEXT,
    offer_uuid        TEXT NOT NULL,
    offer_seq         INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms    INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled        INTEGER CHECK (qty_filled IS NULL OR qty_filled >= 0),
    spent             INTEGER CHECK (spent IS NULL OR spent >= 0),
    state             TEXT NOT NULL,
    kind              TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal', 'departed')),
    unresolved_reason TEXT CHECK (unresolved_reason IS NULL
                           OR unresolved_reason IN ('identity_mismatch', 'inconsistent_progress', 'ambiguous_duplicate')),
    submitted_parent  TEXT CHECK (submitted_parent IS NULL
                           OR (json_valid(submitted_parent) AND length(submitted_parent) <= 4096)),
    received_at_ms    INTEGER NOT NULL CHECK (received_at_ms >= 0),
    PRIMARY KEY (user_id, event_id),
    CHECK (kind = 'departed' OR qty_filled IS NOT NULL),
    CHECK (submitted_parent IS NULL OR unresolved_reason IS NOT NULL),
    FOREIGN KEY (user_id, offer_uuid) REFERENCES ge_offers (user_id, uuid) ON DELETE CASCADE,
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
) WITHOUT ROWID;

-- Network evidence is unique per Linked device; a device never needs to
-- coordinate its own offer_seq counter with any other device. Imported rows
-- (device_id NULL) have no device to partition by, so they keep the
-- pre-#119 global-per-offer uniqueness instead -- the two partial indexes
-- below replace the single table-wide UNIQUE(user_id, offer_uuid, offer_seq)
-- this table used to declare.
CREATE UNIQUE INDEX IF NOT EXISTS observations_user_device_offer_seq
    ON ge_offer_observations (user_id, device_id, offer_uuid, offer_seq) WHERE device_id IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS observations_user_offer_seq_no_device
    ON ge_offer_observations (user_id, offer_uuid, offer_seq) WHERE device_id IS NULL;

CREATE INDEX IF NOT EXISTS observations_user_offer_time
    ON ge_offer_observations (user_id, offer_uuid, observed_at_ms, offer_seq);

-- An Offer's merge-evidence facts only ever move one way, so the schema
-- refuses the reverse rather than trusting every write path to remember:
-- origin is fixed at insert, departed never returns to 0, and once pairing
-- leaves 'none' neither it nor duplicate_of changes again. Each trigger is
-- an UPDATE trigger only: INSERT is governed by the CHECKs above, and a
-- DELETE (an Account's cascade) removes the facts rather than changing them.
CREATE TRIGGER IF NOT EXISTS ge_offers_origin_immutable
    BEFORE UPDATE OF origin ON ge_offers
    WHEN NEW.origin IS NOT OLD.origin
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.origin is immutable');
END;

CREATE TRIGGER IF NOT EXISTS ge_offers_departed_one_way
    BEFORE UPDATE OF departed ON ge_offers
    WHEN OLD.departed = 1 AND NEW.departed = 0
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.departed cannot be cleared');
END;

CREATE TRIGGER IF NOT EXISTS ge_offers_pairing_set_once
    BEFORE UPDATE OF pairing, duplicate_of ON ge_offers
    WHEN OLD.pairing <> 'none'
     AND (NEW.pairing IS NOT OLD.pairing OR NEW.duplicate_of IS NOT OLD.duplicate_of)
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing is set once');
END;

-- An adopted Offer's establishing progress (first_state, first_qty_filled) is
-- recorded with the Parent that first establishes it and never rewritten.
CREATE TRIGGER IF NOT EXISTS ge_offers_first_progress_set_once
    BEFORE UPDATE OF first_state, first_qty_filled ON ge_offers
    WHEN NEW.first_state IS NOT OLD.first_state OR NEW.first_qty_filled IS NOT OLD.first_qty_filled
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.first_progress is set once');
END;

-- Observations are an immutable ledger: a row is inserted once and only
-- ever removed by its Account's or Offer's cascade, never rewritten.
CREATE TRIGGER IF NOT EXISTS ge_offer_observations_immutable
    BEFORE UPDATE ON ge_offer_observations
BEGIN
    SELECT RAISE(ABORT, 'ge_offer_observations rows are immutable');
END;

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

// pluginSessionSchema is the Plugin session an approved PKCE code is
// exchanged for, and the access credential a Plugin presents on ordinary
// requests.
// internal/journal's plugin_credentials.go is where the transactions that
// give these tables their concurrency properties live.
//
// token_hash is a one-way digest (internal/auth's PluginAccessToken.Hash),
// never a redeemable value, so nothing here can be replayed by a reader of
// the file alone.
//
//   - plugin_sessions is one Plugin's authenticated session with one Linked
//     device, unlike browser_sessions never nullable-owned: a Plugin session
//     is born already naming both, because it only ever comes from an
//     approved code that has already resolved them. UNIQUE(user_id,
//     session_id) exists so plugin_access_tokens can carry a real composite
//     FK back to it, exactly as runs(user_id, run_id) backs suggestions --
//     session_id alone is already a PRIMARY KEY, but a bare `session_id`
//     foreign key would let SQL attach one Account's token to another
//     Account's session. revoke_reason is never set without revoked_at_ms
//     (the CHECK says so); the reverse is allowed, because a revocation the
//     family registry issues (revocation.go's credentialFamilyRevokers) is
//     not required to explain itself the way a targeted "log out this
//     device" action will.
//   - plugin_access_tokens is the credential a Plugin presents on ordinary
//     requests. It has no revoked_at_ms of its own: "Check account, device,
//     and session state on every bearer request; token expiry alone does not
//     implement immediate revocation." An access token's validity is never
//     decided by this table alone; a caller must also check its session's
//     revoked_at_ms.
//
// FOREIGN KEY (user_id, device_id/session_id) is a COMPOUND key at both of
// these joints, for the reason every other composite key in this schema
// exists: it enforces the same Account at both ends, so hand-written SQL
// cannot attach one Account's session to another Account's device, or one
// Account's access token to another Account's session.
const pluginSessionSchema = `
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

CREATE TABLE IF NOT EXISTS plugin_access_tokens (
    token_hash        TEXT NOT NULL PRIMARY KEY,
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id        TEXT NOT NULL,
    created_at_ms     INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms     INTEGER NOT NULL CHECK (expires_at_ms >= created_at_ms),
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS plugin_access_tokens_expiry
    ON plugin_access_tokens (expires_at_ms);
`

// pluginAuthorizationSchema holds loopback PKCE requests. A request has no
// owner until an authenticated Browser Principal decides it. Only digests of
// the authorization code and subsequent access token reach this database.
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

// SchemaVersionError reports a journal this binary cannot open: one newer than
// SchemaVersion, one with no version but existing objects, or an older one
// with no upgrade path to SchemaVersion. Opening refuses it before applying
// WAL or changing any schema object.
type SchemaVersionError struct {
	JournalPath   string
	StoredVersion int
}

func (e *SchemaVersionError) Error() string {
	switch {
	case e.StoredVersion == 0:
		return fmt.Sprintf("%s has no schema version but is not empty; this binary only creates a journal in an empty file. Refusing to change the journal.", e.JournalPath)
	case e.StoredVersion > SchemaVersion:
		return fmt.Sprintf("%s has schema version %d, newer than this binary's version %d. Refusing to change the journal.", e.JournalPath, e.StoredVersion, SchemaVersion)
	default:
		return fmt.Sprintf("%s has schema version %d and this binary (version %d) has no upgrade path from it. Refusing to change the journal.", e.JournalPath, e.StoredVersion, SchemaVersion)
	}
}

// UpgradeError reports an open that read an older journal to copy it and then
// failed to upgrade it. BackupPath names the backup left on disk; it is empty
// when none is kept (a copy that could not be checked is removed). Opening again
// repeats the copy, so a long-lived caller that retries Open (flip web, lazily,
// per request) should back off on this error; any other open failure costs
// nothing but the attempt.
type UpgradeError struct {
	JournalPath string
	BackupPath  string
	Err         error
}

func (e *UpgradeError) Error() string {
	if e.BackupPath == "" {
		return e.Err.Error()
	}
	return fmt.Sprintf("%s (backup of %s: %s)", e.Err.Error(), e.JournalPath, e.BackupPath)
}

func (e *UpgradeError) Unwrap() error { return e.Err }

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

// Open opens journal.db, creating the current schema when the file is empty
// and upgrading an older journal to SchemaVersion first (after a checked
// backup; see upgrade.go). A journal newer than this binary, or a non-empty
// one with no version, is refused without mutation.
func Open(journalPath string) (*Journal, error) {
	return OpenWith(journalPath, Options{})
}

// Options tune how a journal is opened; the zero value is Open's behaviour.
type Options struct {
	// UpgradeLockWait bounds how long opening an older journal waits for another
	// process that is backing it up and upgrading it (zero: 30 seconds). A
	// one-shot command is best served by waiting for it to finish; a long-lived
	// server whose own clients wait on the open only so long wants less.
	UpgradeLockWait time.Duration
}

// OpenWith is Open with options.
func OpenWith(journalPath string, opts Options) (*Journal, error) {
	spec := productionSchema()
	if opts.UpgradeLockWait > 0 {
		spec.lockWait = opts.UpgradeLockWait
	}
	return openWith(journalPath, spec)
}

func openWith(journalPath string, spec schemaSpec) (*Journal, error) {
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
	// an existing journal exactly as it found it, down to its journal mode,
	// so the version check cannot come after that switch.
	stored, err := inspectStoredVersion(journalPath, spec)
	if err != nil {
		return nil, err
	}
	// A journal already at the current version needs none of what follows.
	var outcome upgradeOutcome
	if stored != spec.version {
		outcome, err = upgradeJournal(journalPath, stored, spec)
		if err != nil {
			return nil, err
		}
	}
	upgradedFrom, backupPath := outcome.from, outcome.backup

	// The upgrade has committed: report it now, before anything below can
	// fail. Only the opener that actually ran the steps reports one -- an opener
	// that waited for another process's upgrade finds the journal already
	// current.
	if upgradedFrom != 0 {
		fmt.Fprintf(upgradeNotice, "journal: upgraded %s from schema version %d to %d (backup: %s)\n",
			journalPath, upgradedFrom, spec.version, backupPath)
	}

	// _busy_timeout=5000 is not decoration: independent processes can write
	// this operator record at the same time. Without a busy timeout SQLite
	// returns SQLITE_BUSY on the first contended write instead of waiting.
	dsn := sqliteDSN(journalPath, fkPragma, walPragma, busyPragma)

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("journal: open %s: %w", journalPath, err)
	}
	// Prove the DSN works now, rather than on a caller's first query. For a
	// journal that was not initialized above this first connection is also the
	// one that switches it to WAL, which the busy timeout does not cover.
	if err := waitOutContention(db.Ping); err != nil {
		db.Close()
		return nil, afterUpgrade(upgradedFrom, spec.version, backupPath, fmt.Errorf("journal: open %s: %w", journalPath, err))
	}
	// Re-read the version through the pool callers will use: a journal that
	// was current when inspected skipped initialization, and the file could
	// have been replaced since.
	got, err := userVersionOf(db)
	if err != nil {
		db.Close()
		return nil, afterUpgrade(upgradedFrom, spec.version, backupPath, fmt.Errorf("journal: read schema version of %s: %w", journalPath, err))
	}
	if got > spec.version {
		// Another process, on a newer binary, upgraded it past this one since.
		db.Close()
		return nil, afterUpgrade(upgradedFrom, spec.version, backupPath, &SchemaVersionError{JournalPath: journalPath, StoredVersion: got})
	}
	if got != spec.version {
		db.Close()
		return nil, afterUpgrade(upgradedFrom, spec.version, backupPath,
			fmt.Errorf("journal: %s is at schema version %d after opening, want %d", journalPath, got, spec.version))
	}
	// Foreign keys are what separates two Accounts' rows, and the DSN is the
	// only thing that turns them on for every connection the pool opens. Hold
	// several connections at once -- the pool has to open a new physical
	// connection for each -- and read the pragma on every one, so a driver that
	// stopped honoring the DSN fails Open instead of silently dropping
	// enforcement.
	if err := requireForeignKeys(db, foreignKeyProbeConns); err != nil {
		db.Close()
		return nil, afterUpgrade(upgradedFrom, spec.version, backupPath, fmt.Errorf("journal: %s: %w", journalPath, err))
	}
	j := &Journal{JournalPath: journalPath, db: db}
	return j, nil
}

// upgradeJournal creates the schema of an empty journal or upgrades an older
// one.
//
// An older journal is first backed up, and the backup checked, before anything is
// allowed to change it. Openers of it are serialized by the upgrade lock for the
// length of that backup and the upgrade, so exactly one backs it up and the rest
// -- after waiting up to Options.UpgradeLockWait (30 seconds by default), then
// failing rather than holding a caller indefinitely behind someone else's
// backup -- find it upgraded. The backup
// is taken outside any SQLite lock (see takeBackup).
//
// The schema work itself runs on its own pool, opened WITHOUT foreign_keys (and
// verified to have them off), so an upgrade step can rebuild a parent table
// without ON DELETE CASCADE firing on its DROP (see upgradeStep), and so no
// connection with foreign keys off can ever reach the pool callers use.
func upgradeJournal(journalPath string, stored int, spec schemaSpec) (upgradeOutcome, error) {
	if stored != 0 {
		return upgradeOlderJournal(journalPath, spec)
	}
	// Inspected as empty: create the schema, with no backup to take. If another
	// process has since created it at an older version, upgrade that properly.
	if _, err := runInitialize(journalPath, spec, false); errors.Is(err, errNeedsBackup) {
		return upgradeOlderJournal(journalPath, spec)
	} else if err != nil {
		return upgradeOutcome{}, err
	}
	return upgradeOutcome{}, nil
}

// upgradeOlderJournal backs up an older journal and upgrades it; see
// upgradeJournal.
func upgradeOlderJournal(journalPath string, spec schemaSpec) (upgradeOutcome, error) {
	var outcome upgradeOutcome
	unlock, held, unlockedWhy, err := lockUpgrade(journalPath, spec.lockWait)
	if err != nil {
		return outcome, err
	}
	defer unlock()
	// A *.partial a crash stranded is not a backup and holds a full copy of the
	// journal, so every attempt to upgrade -- including one that is about to fail,
	// and lock or no lock -- clears the quiet ones (see stalePartialAge). Opens of a
	// current journal never reach here and pay nothing for it.
	removeStalePartials(journalPath)
	toldUnlocked := false
	for attempt := 0; ; attempt++ {
		// Another opener may have upgraded it while this one waited.
		stored, err := inspectStoredVersion(journalPath, spec)
		if err != nil {
			return outcome, outcome.wrap(journalPath, err) // bare unless a copy was already read
		}
		if stored == spec.version {
			return outcome, nil
		}
		if stored == 0 {
			// Empty after all (the schema another process was creating did not
			// land): there is nothing to back up, so this is a plain create.
			_, err := runInitialize(journalPath, spec, false)
			if errors.Is(err, errNeedsBackup) {
				if attempt < 3 {
					continue // another process created it at an older version: look again
				}
				return outcome, outcome.wrap(journalPath, fmt.Errorf("journal: %s kept changing while it was being opened; try again: %w", journalPath, err))
			}
			return outcome, outcome.wrap(journalPath, err)
		}
		if !held && !toldUnlocked {
			// Said only once an upgrade is really going ahead without the lock.
			toldUnlocked = true
			fmt.Fprintf(upgradeNotice, "journal: upgrading %s without a file lock (%s); a concurrent opener may leave a redundant backup\n",
				journalPath, unlockedWhy)
		}
		backup, copied, err := takeBackup(journalPath, stored, spec)
		// A copy was read from the journal even if it is discarded below, so a
		// later failure still counts as costly to repeat.
		outcome.backup, outcome.copied = backup, outcome.copied || copied
		if errors.Is(err, errJournalChanged) {
			// A process that does not take the upgrade lock upgraded the journal
			// under us; look at it again.
			outcome.backup = ""
			if attempt < 3 {
				continue
			}
			// Still racing after several looks. Each look read the whole journal,
			// so this is wrapped (and backed off) like any failure after a copy.
			return outcome, outcome.wrap(journalPath, fmt.Errorf("journal: %s kept changing while it was being backed up; try again", journalPath))
		}
		if err != nil {
			return outcome, outcome.wrap(journalPath, err)
		}
		from, err := runInitialize(journalPath, spec, true)
		if err != nil {
			return outcome, outcome.wrap(journalPath, err)
		}
		outcome.from = from
		if from == 0 {
			// A process that does not take the upgrade lock upgraded the journal
			// between the copy and the transaction. The copy stays (backups are
			// never deleted automatically); say where it is.
			fmt.Fprintf(upgradeNotice, "journal: %s needed no upgrade after it was backed up (another process upgraded or recreated it first); the backup is at %s\n",
				journalPath, outcome.backup)
		}
		return outcome, nil
	}
}

// runInitialize runs schema initialization on its own short-lived pool.
func runInitialize(journalPath string, spec schemaSpec, backedUp bool) (int, error) {
	initDB, err := sql.Open("sqlite", sqliteDSN(journalPath, walPragma, busyPragma))
	if err != nil {
		return 0, fmt.Errorf("journal: open %s: %w", journalPath, err)
	}
	from, err := (&Journal{JournalPath: journalPath, db: initDB}).initializeWaitingOutContention(spec, backedUp)
	// Closing the last connection of a WAL database runs a checkpoint. An error
	// from it is safe to drop: what the upgrade committed is durable in the WAL,
	// and the pool opened next reads it from there.
	_ = initDB.Close()
	return from, err
}

// foreignKeyProbeConns is how many simultaneous connections Open checks for
// foreign-key enforcement.
const foreignKeyProbeConns = 3

// requireForeignKeys holds n connections of db open together and requires
// PRAGMA foreign_keys to be on for each.
func requireForeignKeys(db *sql.DB, n int) error {
	ctx := context.Background()
	conns := make([]*sql.Conn, 0, n)
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for i := 1; i <= n; i++ {
		c, err := db.Conn(ctx)
		if err != nil {
			return fmt.Errorf("open connection %d to check foreign keys: %w", i, err)
		}
		conns = append(conns, c)
		var on int
		if err := c.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&on); err != nil {
			return fmt.Errorf("read foreign_keys on connection %d: %w", i, err)
		}
		if on != 1 {
			return fmt.Errorf("foreign keys are not enforced on connection %d; refusing to open the journal", i)
		}
	}
	return nil
}

// afterUpgrade adds to a failure that happened after an upgrade had already
// committed the fact that it did, and where its backup is: the notice that said
// so is long gone from a log by the time an operator reads the error, and the
// next open will find the journal current and say nothing.
func afterUpgrade(upgradedFrom, to int, backupPath string, err error) error {
	if upgradedFrom == 0 {
		return err
	}
	return fmt.Errorf("%w (the journal had already been upgraded from schema version %d to %d; backup: %s)", err, upgradedFrom, to, backupPath)
}

// openBusyTimeout and openBusyRetryDelay bound how long Open waits out
// another process opening this same journal at the same moment.
//
// The DSN's _busy_timeout covers statements SQLite retries through its busy
// handler, but NOT the DSN's own `PRAGMA journal_mode=WAL`: converting a
// brand-new database to WAL needs an exclusive lock, and a contended attempt
// is answered with SQLITE_BUSY straight away rather than waited out. That
// makes the very first physical connection -- the one Conn() opens inside
// initialize() -- the one place in this package a busy timeout does not protect.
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

func (j *Journal) initializeWaitingOutContention(spec schemaSpec, backedUp bool) (int, error) {
	upgradedFrom := 0
	err := waitOutContention(func() (err error) {
		upgradedFrom, err = j.initialize(spec, backedUp)
		return err
	})
	return upgradedFrom, err
}

// errNeedsBackup reports that initialize found an older journal it had not been
// told to back up first.
var errNeedsBackup = errors.New("journal: an older journal appeared while it was being opened")

// waitOutContention runs fn, retrying it while it fails with SQLITE_BUSY or
// SQLITE_LOCKED, for at most openBusyTimeout.
func waitOutContention(fn func() error) error {
	deadline := time.Now().Add(openBusyTimeout)
	for {
		err := fn()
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

// IsBusy reports whether err says the journal was locked by another connection
// or process (SQLITE_BUSY or SQLITE_LOCKED): a condition that passes.
func IsBusy(err error) bool { return busyError(err) }

// initialize creates a fresh schema or upgrades an older one, and reports the
// version it upgraded from (0 when it upgraded nothing).
//
// With backedUp false it refuses -- errNeedsBackup -- to upgrade a journal that
// turns out to be older than the opener expected when it decided no backup was
// needed (it inspected an empty file, and another process has since created the
// schema at an older version).
func (j *Journal) initialize(spec schemaSpec, backedUp bool) (upgradedFrom int, err error) {
	ctx := context.Background()
	conn, err := j.db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf("journal: schema connection: %w", err)
	}
	defer conn.Close()

	// This pool exists to run steps with foreign keys off; do not rely on the
	// driver's default. The pragma cannot change inside a transaction, so it
	// is set and read back before BEGIN.
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return 0, fmt.Errorf("journal: disable foreign keys for schema initialization: %w", err)
	}
	var fkOn int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkOn); err != nil {
		return 0, fmt.Errorf("journal: read foreign_keys for schema initialization: %w", err)
	}
	if fkOn != 0 {
		return 0, fmt.Errorf("journal: could not disable foreign keys for schema initialization")
	}

	// The version read, fresh-schema creation and every upgrade step share one
	// immediate transaction. IMMEDIATE serializes concurrent Open calls before
	// either reads user_version, so a second opener of an older journal sees
	// the first one's result and upgrades nothing; a failed initialization or
	// step rolls back together with the version stamp.
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return 0, fmt.Errorf("journal: begin schema initialization: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	var stored int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&stored); err != nil {
		return 0, fmt.Errorf("journal: read user_version: %w", err)
	}
	switch {
	case stored == 0:
		empty, err := schemaIsEmpty(ctx, conn)
		if err != nil {
			return 0, err
		}
		if !empty {
			return 0, &SchemaVersionError{JournalPath: j.JournalPath, StoredVersion: stored}
		}
		if err := spec.create(ctx, conn); err != nil {
			return 0, err
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", spec.version)); err != nil {
			return 0, fmt.Errorf("journal: set user_version: %w", err)
		}
	case stored > spec.version:
		return 0, &SchemaVersionError{JournalPath: j.JournalPath, StoredVersion: stored}
	case stored < spec.version:
		if !backedUp {
			return 0, errNeedsBackup
		}
		steps, ok := spec.stepsFrom(stored)
		if !ok {
			return 0, &SchemaVersionError{JournalPath: j.JournalPath, StoredVersion: stored}
		}
		// Violations that were already in the journal are not this upgrade's
		// to fix; only ones its steps add make it roll back.
		before, err := foreignKeyViolations(ctx, conn)
		if err != nil {
			return 0, err
		}
		for _, step := range steps {
			if err := step.run(ctx, conn); err != nil {
				return 0, fmt.Errorf("journal: upgrade %s from schema version %d: %w", j.JournalPath, step.from, err)
			}
		}
		after, err := foreignKeyViolations(ctx, conn)
		if err != nil {
			return 0, err
		}
		added := 0
		for v, n := range after {
			if n > before[v] {
				added += n - before[v]
			}
		}
		if added > 0 {
			return 0, fmt.Errorf("journal: upgrade %s adds %d foreign key violation(s); rolled back", j.JournalPath, added)
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", spec.version)); err != nil {
			return 0, fmt.Errorf("journal: set user_version: %w", err)
		}
		upgradedFrom = stored
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return 0, fmt.Errorf("journal: commit schema initialization: %w", err)
	}
	committed = true
	return upgradedFrom, nil
}

// foreignKeyViolations tallies what PRAGMA foreign_key_check reports, keyed by
// child table and parent table, so two calls can be compared. The rowid is
// deliberately not part of the key: it is NULL for a WITHOUT ROWID table (most
// of this schema) and changes when a step rebuilds a rowid table, which would
// make a pre-existing orphan look new. The count per key is what keeps an
// added violation visible; a step that repairs one orphan and adds another to
// the same table and parent is the case this cannot see.
func foreignKeyViolations(ctx context.Context, conn *sql.Conn) (map[string]int, error) {
	rows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return nil, fmt.Errorf("journal: foreign_key_check: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var table, parent sql.NullString
		var rowid, fkid sql.NullInt64
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return nil, fmt.Errorf("journal: foreign_key_check: %w", err)
		}
		out[table.String+"|"+parent.String]++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal: foreign_key_check: %w", err)
	}
	return out, nil
}

// createCurrentSchema is what a fresh journal gets: the whole current schema,
// in the order its golden file records.
func createCurrentSchema(ctx context.Context, conn *sql.Conn) error {
	for _, part := range []struct{ name, sql string }{
		{"identity", identitySchema},
		{"owned", ownedSchema},
		{"session", sessionSchema},
		{"action", actionSchema},
		{"plugin session", pluginSessionSchema},
		{"plugin authorization", pluginAuthorizationSchema},
	} {
		if _, err := conn.ExecContext(ctx, part.sql); err != nil {
			return fmt.Errorf("journal: apply %s schema: %w", part.name, err)
		}
	}
	return nil
}

// inspectStoredVersion returns the journal's stored user_version, or an error
// when this binary cannot open the file: a newer journal, a non-empty
// unversioned one, or an older one with no upgrade path. It checks the file
// without enabling WAL first, so a refusal leaves the existing journal
// unchanged.
func inspectStoredVersion(journalPath string, spec schemaSpec) (int, error) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", plainDSN(journalPath))
	if err != nil {
		return 0, fmt.Errorf("journal: inspect %s: %w", journalPath, err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf("journal: inspect %s: %w", journalPath, err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return 0, err
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()
	var stored int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&stored); err != nil {
		return 0, err
	}
	switch {
	case stored == spec.version:
		return stored, nil
	case stored == 0:
		empty, err := schemaIsEmpty(ctx, conn)
		if err != nil {
			return 0, err
		}
		if empty {
			return stored, nil
		}
	case stored < spec.version:
		if _, ok := spec.stepsFrom(stored); ok {
			return stored, nil
		}
	}
	return 0, &SchemaVersionError{JournalPath: journalPath, StoredVersion: stored}
}

func schemaIsEmpty(ctx context.Context, conn *sql.Conn) (bool, error) {
	var count int
	err := conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'`).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("journal: inspect schema: %w", err)
	}
	return count == 0, nil
}

// Close closes the underlying connection pool.
func (j *Journal) Close() error { return j.db.Close() }
