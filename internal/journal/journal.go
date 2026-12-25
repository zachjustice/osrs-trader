// Package journal owns the irreplaceable operator record: data/journal.db.
//
// Unlike internal/store's rebuildable market cache, every row here records
// something an operator's account did or observed (a Recommendation shown,
// an imported GE offer, a manual reclassification) and cannot be
// reconstructed. That is why these tables share one file that is never
// deleted and rebuilt, and why market data has no Account owner.
//
// # Account ownership and Character Portfolios
//
// Account rows carry user_id; each Character's trading rows carry user_id
// and character_id, and Portfolio relationships use composite foreign keys
// of both, so even hand-written SQL cannot attach one Character's Offer,
// Suggestion or Decision to another's. Client-chosen ids (Offer UUIDs,
// Observation event ids, Decision ids, Recommendation request keys) may
// repeat across Characters of one Account.
//
// UserJournal is the Account repository: identity, Linked devices,
// Characters and pending Character connections (found by handle digest only
// within the detecting Account). A CharacterPortfolio resolves
// through it only for an owned Character and scopes evidence before deriving
// Holdings, pairing, matching, statistics or Exposures; its methods accept no
// owner or Character id. HTTP handlers resolve the path's Character through
// the Principal's Account; CLI commands resolve --user and --character at the
// edge.
//
// Repositories return only typed, Account-bound repositories, never a
// connection pool, so no other package holds a *sql.DB over this file
// (internal/tradelog/legacyoffers parses plugin files and hands records here).
// Five unscoped repositories exist because they run before an Account is
// known: Journal.Accounts (identity), Journal.Sessions and
// Journal.AccountActions (resolve a presented credential),
// Journal.PluginAuthorizations (pending until Browser approval) and
// Journal.PluginCredentials (resolve a presented credential).
//
// HoldingQuantities derives unsold purchases from counted Offers and trusted
// cumulative evidence, treating paired UUIDs as one physical Offer. Sales
// consume only earlier purchases; departure and local omission never erase
// held stock. Recommendation config JSON may carry personal_context; readers
// keep unknown members and tolerate its absence.
//
// # Recommendation IDs are opaque
//
// recommendation_id is an AUTOINCREMENT integer with no time meaning (the
// prototype's Unix-second ids merged same-second Recommendations). It is
// allocated in the transaction that writes the suggestions and kept within
// the JSON safe-integer range for JavaScript clients. created_at_ms is the
// event time that ordering, `since` filters and grading read;
// score_generated_at_ms is when scores were computed, NULL when unknown,
// never inferred from an id.
//
// # Tables
//
// recommendations (one per scored invocation, with git SHA, semantics
// version and resolved config JSON), suggestions, decisions,
// ge_offers / ge_offer_observations (current offer state and append-only
// RuneLite history), flip_overrides, notified_fills and plugin_devices.
// Calibration slices by recommendations.semantics, never by timestamp
// against git history, so rows whose column meaning changed never blend.
//
// plugin_devices is the parent of every device_id column; local CLI and
// imported rows have NULL device provenance. PluginAuthorizations binds a
// Browser-approved PKCE request to one Account and Linked device;
// PluginCredentials consumes its code and creates a Plugin session with one
// access-token digest atomically.
//
// decisions stores the buy/sell/qty/net_unit actually on screen at each
// accept/skip, not values re-derived from suggestions, which journal the
// SCORE rather than any caller's SIZE. offer_uuid is filled later by
// backfillDecisionOffer (see its doc for the match rule).
//
// # Invariants
//
// These fail silently, not loudly, if broken:
//
//   - Every connection enforces foreign keys (SQLite's PRAGMA foreign_keys is
//     per-connection and defaults OFF), so a row naming a missing or
//     foreign-owned Recommendation is rejected.
//   - Every connection keeps its recently used prepared statements, keyed by
//     SQL text and closed with it (stmt_cache.go). Bind values as arguments:
//     SQL that varies per call is prepared every time and evicts the kept ones.
//   - Portfolio indexes start with (user_id, character_id), as do partial
//     Observation sequence keys; Security-event indexes are Account-wide.
//   - A journal NEWER than the binary, or non-empty with no version, fails
//     before the file changes.
//
// # Schema versions and upgrades
//
// Every merged schema change bumps SchemaVersion; a version's schema never
// changes in place. Opening an older journal writes a checked VACUUM INTO
// backup (journal.db.v{old}-pre-v{new}-{UTC timestamp}, never deleted
// automatically), then runs the missing upgradeSteps (upgrade.go) and stamps
// user_version in one immediate transaction, logging one stderr line.
// testdata/schema_v{N}.sql goldens catch an unbumped change and seed the
// upgrade test. See docs/adr/0011-upgrade-journal-on-open.md.
package journal

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"modernc.org/sqlite"
)

// DefaultJournalPath is where the operator ledger lives: journal.db
// (irreplaceable), never market.db (re-derivable).
const DefaultJournalPath = "data/journal.db"

// SchemaVersion is the current journal schema. New databases are created at
// this version and older ones are upgraded to it on open. Every merged schema
// change bumps it and adds an upgrade step; see upgrade.go.
const SchemaVersion = 59

// MaxSafeInteger is the largest integer a JSON number can carry without
// losing precision in a JavaScript client (2^53 - 1). Database-generated
// Recommendation and decision identities are constrained to it -- in the schema, so
// raw SQL is bound by it too, and again at allocation for a legible error
// -- because they are serialized to the browser SPA and the RuneLite
// plugin, and an id that silently changes value in transit is worse than a
// refused write.
const MaxSafeInteger int64 = 9007199254740991

// identitySchema is the account identity and bootstrap tables. Every
// personal table's user_id references users(user_id) from here.
//
// email is the display copy of whatever the operator typed (trimmed only);
// email_key is internal/auth's normalized form (trimmed + lowercased, see
// auth.NormalizeEmail) and is what UNIQUE and every login lookup use, so
// two case- or whitespace-variant spellings of the same address can never
// register two accounts.
//
// live_mode is 1 for every Account a person registered and 0 for an
// operator's Test Account. ProvisionTestAccounts selects the Accounts it
// rotates by it, never by address, and `flip accounts list` shows it.
//
// activation_needs_password is 1 once a pending address has been signed up
// for by more than one browser. No stored password can then be attributed to
// the mailbox owner, so every verification link asks for one. It lives here
// rather than on an action because cleanup deletes expired actions, and it
// means nothing after activation.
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
    updated_at_ms        INTEGER NOT NULL,
    live_mode            INTEGER NOT NULL DEFAULT 1 CHECK (live_mode IN (0, 1)),
    activation_needs_password INTEGER NOT NULL DEFAULT 0 CHECK (activation_needs_password IN (0, 1))
);

-- An active Account is a verified one, so status = 'active' alone is the
-- verified gate. Triggers rather than a CHECK: adding a CHECK means
-- rebuilding users, and with it every table that cascades from it.
CREATE TRIGGER IF NOT EXISTS users_active_insert_verified
    BEFORE INSERT ON users
    WHEN NEW.status = 'active' AND NEW.email_verified_at_ms IS NULL
BEGIN
    SELECT RAISE(ABORT, 'an active Account needs email_verified_at_ms');
END;

CREATE TRIGGER IF NOT EXISTS users_active_update_verified
    BEFORE UPDATE OF status, email_verified_at_ms ON users
    WHEN NEW.status = 'active' AND NEW.email_verified_at_ms IS NULL
BEGIN
    SELECT RAISE(ABORT, 'an active Account needs email_verified_at_ms');
END;
` + pendingUnverifiedInvariant + `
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

// pendingUnverifiedInvariant is the other half of the verification payload:
// a pending Account has no verification time, because only activation
// records one. Disabled and legacy deactivated Accounts are left free, since
// either can be reached from pending or from active.
const pendingUnverifiedInvariant = `
CREATE TRIGGER IF NOT EXISTS users_pending_insert_unverified
    BEFORE INSERT ON users
    WHEN NEW.status = 'pending' AND NEW.email_verified_at_ms IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'a pending Account cannot have email_verified_at_ms');
END;

CREATE TRIGGER IF NOT EXISTS users_pending_update_unverified
    BEFORE UPDATE OF status, email_verified_at_ms ON users
    WHEN NEW.status = 'pending' AND NEW.email_verified_at_ms IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'a pending Account cannot have email_verified_at_ms');
END;
`

// ownedSchema is every personal table in its Account-owned shape, plus
// plugin_devices, the Linked-device parent Plugin authorizations and
// sessions use.
//
// Three structural rules run through all of it, and each one is load-bearing
// rather than stylistic:
//
//   - user_id REFERENCES users(user_id) ON DELETE CASCADE gives every row
//     exactly one owner, and makes deleting an Account remove its record
//     rather than orphan it.
//   - every relationship between two personal rows is a COMPOSITE foreign
//     key carrying user_id at both ends. suggestions do not reference
//     recommendations(recommendation_id); they reference recommendations(user_id, recommendation_id). That is what makes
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

CREATE TABLE IF NOT EXISTS recommendations (
    recommendation_id                INTEGER PRIMARY KEY AUTOINCREMENT
                          CHECK (recommendation_id > 0 AND recommendation_id <= 9007199254740991),
    user_id               TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id          TEXT NOT NULL,
    created_at_ms         INTEGER NOT NULL CHECK (created_at_ms >= 0),
    score_generated_at_ms INTEGER CHECK (score_generated_at_ms IS NULL OR score_generated_at_ms >= 0),
    source                TEXT NOT NULL CHECK (source IN ('import', 'cli', 'recommendation')),
    git_sha               TEXT NOT NULL,
    semantics             INTEGER NOT NULL,
    config_json           TEXT NOT NULL CHECK (json_valid(config_json)),
    request_key           TEXT,
    request_hash          TEXT,
    response_json         TEXT CHECK (response_json IS NULL OR json_valid(response_json)),
    served_assignment_id  TEXT CHECK (served_assignment_id IS NULL OR request_key IS NOT NULL),
    UNIQUE (user_id, character_id, recommendation_id),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
);

CREATE INDEX IF NOT EXISTS recommendations_character_time
    ON recommendations (user_id, character_id, created_at_ms, recommendation_id);

CREATE UNIQUE INDEX IF NOT EXISTS recommendations_character_request
    ON recommendations (user_id, character_id, request_key) WHERE request_key IS NOT NULL;

CREATE TABLE IF NOT EXISTS suggestions (
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id  TEXT NOT NULL,
    recommendation_id        INTEGER NOT NULL,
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
    PRIMARY KEY (user_id, character_id, recommendation_id, item_id),
    FOREIGN KEY (user_id, character_id, recommendation_id)
        REFERENCES recommendations (user_id, character_id, recommendation_id) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS ge_offers (
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id    TEXT NOT NULL,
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
    PRIMARY KEY (user_id, character_id, uuid),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id),
    FOREIGN KEY (user_id, character_id, duplicate_of) REFERENCES ge_offers (user_id, character_id, uuid),
    CHECK ((pairing = 'paired') = (duplicate_of IS NOT NULL)),
    CHECK ((origin = 'adopted') = (first_state IS NOT NULL AND first_qty_filled IS NOT NULL)),
    CHECK ((first_state IS NULL) = (first_qty_filled IS NULL))
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS offers_character_item
    ON ge_offers (user_id, character_id, item_id, completed_at_ms);

-- An item's last buy or sell price is the counted Offer that moved last
-- (Offers.LastBuyPrice). Advice and last-buy read it on every request, so
-- this index answers it with one seek instead of a sort of the item's
-- history.
CREATE INDEX IF NOT EXISTS offers_character_item_last_move
    ON ge_offers (user_id, character_id, item_id, is_buy, COALESCE(completed_at_ms, posted_at_ms, 0))
    WHERE pairing = 'none';

CREATE TABLE IF NOT EXISTS ge_offer_observations (
    user_id           TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id      TEXT NOT NULL,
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
    PRIMARY KEY (user_id, character_id, event_id),
    CHECK (kind = 'departed' OR qty_filled IS NOT NULL),
    CHECK (submitted_parent IS NULL OR unresolved_reason IS NOT NULL),
    FOREIGN KEY (user_id, character_id, offer_uuid) REFERENCES ge_offers (user_id, character_id, uuid) ON DELETE CASCADE,
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
) WITHOUT ROWID;

-- Network evidence is unique per Linked device; a device never needs to
-- coordinate its own offer_seq counter with any other device. Imported rows
-- (device_id NULL) have no device to partition by, so they keep the
-- pre-#119 global-per-offer uniqueness instead -- the two partial indexes
-- below replace the single table-wide UNIQUE(user_id, offer_uuid, offer_seq)
-- this table used to declare.
CREATE UNIQUE INDEX IF NOT EXISTS observations_character_device_offer_seq
    ON ge_offer_observations (user_id, character_id, device_id, offer_uuid, offer_seq) WHERE device_id IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS observations_character_offer_seq_no_device
    ON ge_offer_observations (user_id, character_id, offer_uuid, offer_seq) WHERE device_id IS NULL;

CREATE INDEX IF NOT EXISTS observations_character_offer_time
    ON ge_offer_observations (user_id, character_id, offer_uuid, observed_at_ms, offer_seq);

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
` + offerPairingTargetInvariant + offerUpdateReplacePairingGuard + `
-- An adopted Offer's establishing progress (first_state, first_qty_filled) is
-- recorded with the Parent that first establishes it and never rewritten.
CREATE TRIGGER IF NOT EXISTS ge_offers_first_progress_set_once
    BEFORE UPDATE OF first_state, first_qty_filled ON ge_offers
    WHEN NEW.first_state IS NOT OLD.first_state OR NEW.first_qty_filled IS NOT OLD.first_qty_filled
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.first_progress is set once');
END;

-- Every write path validates an Offer before it reaches the merge; these keep
-- a write that skipped it from storing a state the merge cannot rank or a
-- fill beyond the total.
CREATE TRIGGER IF NOT EXISTS ge_offers_insert_valid
    BEFORE INSERT ON ge_offers
    WHEN NEW.state NOT IN ('BUYING', 'SELLING', 'BOUGHT', 'SOLD', 'CANCELLED_BUY', 'CANCELLED_SELL')
      OR NEW.qty_filled > NEW.qty_total
BEGIN
    SELECT RAISE(ABORT, 'ge_offers needs a known state and qty_filled <= qty_total');
END;

CREATE TRIGGER IF NOT EXISTS ge_offers_update_valid
    BEFORE UPDATE OF state, qty_filled, qty_total ON ge_offers
    WHEN NEW.state NOT IN ('BUYING', 'SELLING', 'BOUGHT', 'SOLD', 'CANCELLED_BUY', 'CANCELLED_SELL')
      OR NEW.qty_filled > NEW.qty_total
BEGIN
    SELECT RAISE(ABORT, 'ge_offers needs a known state and qty_filled <= qty_total');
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
    character_id  TEXT NOT NULL,
    device_id     TEXT,
    decided_at_ms INTEGER NOT NULL CHECK (decided_at_ms >= 0),
    recommendation_id        INTEGER NOT NULL,
    item_id       INTEGER NOT NULL,
    action        TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
    buy           INTEGER NOT NULL CHECK (buy >= 0),
    sell          INTEGER NOT NULL CHECK (sell >= 0),
    qty           INTEGER NOT NULL CHECK (qty >= 0),
    net_unit      REAL NOT NULL,
    offer_uuid    TEXT,
    decision_id   TEXT NOT NULL CHECK (length(decision_id) BETWEEN 1 AND 128),
    FOREIGN KEY (user_id, character_id, recommendation_id)
        REFERENCES recommendations (user_id, character_id, recommendation_id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, character_id, offer_uuid) REFERENCES ge_offers (user_id, character_id, uuid),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS decisions_character_decision
    ON decisions (user_id, character_id, decision_id);

CREATE INDEX IF NOT EXISTS decisions_character_recommendation
    ON decisions (user_id, character_id, recommendation_id);
` + decisionOfferNeedsAccept + `
CREATE TABLE IF NOT EXISTS flip_overrides (
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id  TEXT NOT NULL,
    uuid          TEXT NOT NULL,
    override      TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at_ms INTEGER NOT NULL CHECK (updated_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, uuid),
    FOREIGN KEY (user_id, character_id, uuid) REFERENCES ge_offers (user_id, character_id, uuid) ON DELETE CASCADE
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS notified_fills (
    user_id        TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id   TEXT NOT NULL,
    uuid           TEXT NOT NULL,
    notified_at_ms INTEGER NOT NULL CHECK (notified_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, uuid),
    FOREIGN KEY (user_id, character_id, uuid) REFERENCES ge_offers (user_id, character_id, uuid) ON DELETE CASCADE
) WITHOUT ROWID;
` + recommendationRequestInvariant

// decisionOfferNeedsAccept keeps a linked Offer the payload of an accepted
// Decision: it is evidence that the operator acted on the Recommendation, so
// a skip never carries one. Triggers, like actionConsumedInsideInterval, so
// an upgrade adds the rule without rebuilding the table.
const decisionOfferNeedsAccept = `
CREATE TRIGGER IF NOT EXISTS decisions_insert_offer_needs_accept
    BEFORE INSERT ON decisions
    WHEN NEW.offer_uuid IS NOT NULL AND NEW.action <> 'accept'
BEGIN
    SELECT RAISE(ABORT, 'only an accepted decision can link an offer');
END;

CREATE TRIGGER IF NOT EXISTS decisions_update_offer_needs_accept
    BEFORE UPDATE OF action, offer_uuid ON decisions
    WHEN NEW.offer_uuid IS NOT NULL AND NEW.action <> 'accept'
BEGIN
    SELECT RAISE(ABORT, 'only an accepted decision can link an offer');
END;
`

// sessionSchema is browser_sessions, the durable store behind the Browser
// login.
//
// token_hash, never a usable token, is what every lookup and write goes
// through: the SQLite store adapter (internal/tradelog/web/sessions.go)
// asks SCS to hash the presented cookie value before it ever reaches this
// table (scs.SessionManager.HashTokenInStore), so a stolen copy of
// journal.db contains nothing that can authenticate a request. session_id
// is a separate, safe-to-display identifier for the session-listing
// endpoint -- it is generated once at creation and never derived from the
// token.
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

// actionSchema is account_actions, the single-use credential behind every
// Account lifecycle transition that has to be proven through email --
// verifying an address, resetting a forgotten password, adopting a new one.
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
//   - superseded_by_action_id names the replacement that superseded a row,
//     and a non-null value makes the row unredeemable. Supersession records
//     the replacement rather than collapsing the expiry because a
//     replacement whose mail was definitely refused must be withdrawn and
//     the link it superseded -- possibly one already sitting in the inbox --
//     can come back exactly as it was (AccountActions.WithdrawUndelivered).
//     A new email proposal permanently supersedes the earlier target.
//   - delivery_state records whether transport acceptance is pending, accepted
//     (including uncertain delivery), or definitively refused. Refused rows
//     stay dead even when a later refusal exposes their predecessor.
//     Revocation collapses the validity interval to zero, superseded rows
//     included, so a stale clock cannot revive a link. consumed_at_ms means one
//     thing -- a bearer redeemed this -- and redemption treats expired,
//     superseded and revoked identically, so a submitter cannot tell them
//     apart.
//   - resend_key is the hash of the signup browser's cookie, on the actions
//     that browser's registrations issued. It authorizes another email, never
//     a redemption, and outlives the link (accounts.SignupResendWindow).
//   - registration_hash is the password of a repeat signup, held here because
//     only that signup's link may install it in password_credentials.
//     Activation and revocation clear both columns.
//   - A consumption lies inside [created_at_ms, expires_at_ms), the same
//     interval Redeem checks, so a stored redemption cannot predate its
//     action or land at or after its end; and no later end may collapse
//     over a redemption already recorded (actionConsumedInsideInterval).
//   - expires_at_ms >= created_at_ms is what keeps that collapse honest. An
//     action may be ended the instant it was created, but never earlier: a
//     clock that ran backwards between creating an action and ending it is
//     refused loudly here rather than stored as a row whose own history
//     does not make sense.
//
// The (user_id, purpose, expires_at_ms) index is what supersession and
// revocation read: both select one Account's live actions, either of one
// purpose or of all of them.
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
    superseded_by_action_id TEXT CHECK (superseded_by_action_id <> action_id),
    delivery_state TEXT NOT NULL DEFAULT 'accepted' CHECK (delivery_state IN ('pending', 'accepted', 'refused')),
    resend_key TEXT CHECK (resend_key IS NULL OR purpose = 'verify_email'),
    registration_hash TEXT CHECK (registration_hash IS NULL OR purpose = 'verify_email'),
    CHECK ((target_email IS NULL) = (target_email_key IS NULL)),
    CHECK ((purpose IN ('verify_email', 'change_email')) = (target_email IS NOT NULL))
);

CREATE INDEX IF NOT EXISTS account_actions_user_purpose_expiry
    ON account_actions (user_id, purpose, expires_at_ms);
` + actionConsumedInsideInterval

// actionConsumedInsideInterval keeps consumed_at_ms inside the interval an
// action was redeemable in. Triggers, like pendingUnverifiedInvariant, so an
// upgrade adds the rule without rebuilding the table.
const actionConsumedInsideInterval = `
CREATE TRIGGER IF NOT EXISTS account_actions_insert_consumed_inside_interval
    BEFORE INSERT ON account_actions
    WHEN NEW.consumed_at_ms IS NOT NULL
        AND (NEW.consumed_at_ms < NEW.created_at_ms OR NEW.consumed_at_ms >= NEW.expires_at_ms)
BEGIN
    SELECT RAISE(ABORT, 'consumed_at_ms must lie in [created_at_ms, expires_at_ms)');
END;

CREATE TRIGGER IF NOT EXISTS account_actions_update_consumed_inside_interval
    BEFORE UPDATE OF created_at_ms, expires_at_ms, consumed_at_ms ON account_actions
    WHEN NEW.consumed_at_ms IS NOT NULL
        AND (NEW.consumed_at_ms < NEW.created_at_ms OR NEW.consumed_at_ms >= NEW.expires_at_ms)
BEGIN
    SELECT RAISE(ABORT, 'consumed_at_ms must lie in [created_at_ms, expires_at_ms)');
END;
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
//     FK back to it, exactly as recommendations(user_id, recommendation_id) backs suggestions --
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
` + pluginRefreshSchema

// pluginRefreshSchema holds the rotating refresh credentials of each Plugin
// session (ADR 0012). Like plugin_access_tokens it stores digests only.
//
//   - A row is live until consumed_at_ms is set, and the partial unique index
//     allows one live row per session: two rotations of one credential
//     cannot both leave a successor, whatever the transaction ordering.
//   - A consumed row is kept for the family's lifetime, with the digest of
//     the refresh_request_id that consumed it, so a later presentation is
//     recognized: the same request ID is an interrupted retry and anything
//     else is reuse. Neither digest can be redeemed by a reader of the file.
//   - The row has no expiry of its own. Its session's expires_at_ms (the idle
//     deadline) and created_at_ms (the absolute limit) bound it, so a refresh
//     credential cannot outlive the session it belongs to.
//   - UNIQUE (user_id, session_id, token_hash) exists only so recovery rows
//     can name a credential of their own session by composite key.
const pluginRefreshSchema = `
CREATE TABLE IF NOT EXISTS plugin_refresh_tokens (
    token_hash            TEXT NOT NULL PRIMARY KEY,
    user_id               TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id            TEXT NOT NULL,
    created_at_ms         INTEGER NOT NULL CHECK (created_at_ms >= 0),
    consumed_at_ms        INTEGER CHECK (consumed_at_ms IS NULL OR consumed_at_ms >= 0),
    consumed_request_hash TEXT,
    CHECK ((consumed_at_ms IS NULL) = (consumed_request_hash IS NULL)),
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS plugin_refresh_tokens_one_live
    ON plugin_refresh_tokens (session_id) WHERE consumed_at_ms IS NULL;

CREATE UNIQUE INDEX IF NOT EXISTS plugin_refresh_tokens_family_hash
    ON plugin_refresh_tokens (user_id, session_id, token_hash);
` + pluginRecoverySchema

// pluginRecoverySchema holds the encrypted result of each committed refresh
// rotation for ADR 0012's interrupted-refresh recovery.
//
//   - consumed_hash names the operation: the digest of the refresh credential
//     the rotation consumed (whose row also holds its request ID digest).
//     successor_hash is the digest of the refresh credential it issued; a
//     result is usable only while that successor is still unconsumed.
//   - ciphertext is the issued access and refresh credentials under
//     AES-256-GCM (auth.SealPluginRecovery). The key derives from a
//     deployment key outside this file (key_version names which; key_check
//     tells a replaced key from tampering) and from the consumed credential
//     and request ID, neither stored here in plaintext, so a copy of
//     journal.db cannot reveal a usable credential.
//   - expires_at_ms is created_at_ms plus the 24-hour recovery window.
//     Recovery checks it, the successor and the family on every read, so an
//     expired row that cleanup has not reached yet is never used. Cleanup is
//     bounded and runs inside refresh transactions.
//   - access_expires_at_ms is the issued access credential's own expiry;
//     recovery recalculates the remaining lifetime from it and never moves it.
//   - Both credential keys include session_id, so a row can only name
//     credentials of its own session, never another session of the Account.
const pluginRecoverySchema = `
CREATE TABLE IF NOT EXISTS plugin_refresh_recoveries (
    consumed_hash        TEXT NOT NULL PRIMARY KEY,
    user_id              TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    session_id           TEXT NOT NULL,
    successor_hash       TEXT NOT NULL UNIQUE,
    access_expires_at_ms INTEGER NOT NULL CHECK (access_expires_at_ms >= 0),
    created_at_ms        INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms        INTEGER NOT NULL CHECK (expires_at_ms > created_at_ms),
    key_version          INTEGER NOT NULL CHECK (key_version > 0),
    key_check            TEXT NOT NULL,
    ciphertext           BLOB NOT NULL,
    FOREIGN KEY (user_id, session_id) REFERENCES plugin_sessions (user_id, session_id) ON DELETE CASCADE,
    FOREIGN KEY (user_id, session_id, consumed_hash) REFERENCES plugin_refresh_tokens (user_id, session_id, token_hash) ON DELETE CASCADE,
    FOREIGN KEY (user_id, session_id, successor_hash) REFERENCES plugin_refresh_tokens (user_id, session_id, token_hash) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS plugin_refresh_recoveries_expiry
    ON plugin_refresh_recoveries (expires_at_ms);

CREATE INDEX IF NOT EXISTS plugin_refresh_recoveries_session
    ON plugin_refresh_recoveries (user_id, session_id);
`

// pluginAuthorizationSchema holds loopback PKCE requests. A request has no
// owner until an authenticated Browser Principal decides it. Only digests of
// the authorization code and subsequent access token reach this database.
//
// A decision lies in [created_at_ms, request_expires_at_ms) and a consumption
// in [decided_at_ms, code_expires_at_ms), the windows Approve, Deny and
// ExchangeCode check. A code decided just before its request expires may be
// consumed after that, inside its own lifetime
// (pluginAuthorizationTimingInvariant).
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
` + pluginAuthorizationTimingInvariant

// pluginAuthorizationTimingInvariant bounds each decision by its request's
// expiry and each consumption by its code's. Triggers, like
// actionConsumedInsideInterval, so an upgrade adds the rule without
// rebuilding the table.
const pluginAuthorizationTimingInvariant = `
CREATE TRIGGER IF NOT EXISTS plugin_authorizations_insert_timing
    BEFORE INSERT ON plugin_authorizations
    WHEN NEW.decided_at_ms >= NEW.request_expires_at_ms OR NEW.consumed_at_ms >= NEW.code_expires_at_ms
BEGIN
    SELECT RAISE(ABORT, 'plugin authorization decided after its request or consumed after its code expired');
END;

CREATE TRIGGER IF NOT EXISTS plugin_authorizations_update_timing
    BEFORE UPDATE OF request_expires_at_ms, decided_at_ms, code_expires_at_ms, consumed_at_ms ON plugin_authorizations
    WHEN NEW.decided_at_ms >= NEW.request_expires_at_ms OR NEW.consumed_at_ms >= NEW.code_expires_at_ms
BEGIN
    SELECT RAISE(ABORT, 'plugin authorization decided after its request or consumed after its code expired');
END;
`

// offerPairingTargetInvariant keeps pairing one level deep: a paired Offer
// names another Offer that is counted (pairing='none'), and an Offer some
// duplicate names stays counted. A missing target is left to the foreign
// key. Research exports defer foreign keys and may insert a duplicate
// before its target. Allow the first counted insert, never a replacement.
// Check references to the new key even if an earlier row in the same
// UPDATE already vacated it. Ownership moves also recheck the destination
// of an already paired Offer; ge_offers_pairing_set_once refuses later pairing changes. INSERT
// triggers cover INSERT OR REPLACE, which does not run UPDATE triggers.
// UPDATE OR REPLACE can also delete a colliding row when a key changes, so
// that path guards established targets and pairs before SQLite replaces them.
// Triggers, so an upgrade adds the rule without rebuilding ge_offers.
const offerPairingTargetInvariant = `
CREATE TRIGGER IF NOT EXISTS ge_offers_insert_pairing_target
    BEFORE INSERT ON ge_offers
    WHEN NEW.duplicate_of IS NOT NULL
     AND (NEW.duplicate_of = NEW.uuid OR EXISTS (SELECT 1 FROM ge_offers t
         WHERE t.user_id = NEW.user_id AND t.character_id = NEW.character_id
           AND t.uuid = NEW.duplicate_of AND t.pairing <> 'none'))
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.duplicate_of needs a distinct counted Offer');
END;

CREATE TRIGGER IF NOT EXISTS ge_offers_insert_target_stays_counted
    BEFORE INSERT ON ge_offers
    WHEN (NEW.pairing <> 'none' OR EXISTS (SELECT 1 FROM ge_offers target
         WHERE target.user_id = NEW.user_id AND target.character_id = NEW.character_id AND target.uuid = NEW.uuid))
     AND EXISTS (SELECT 1 FROM ge_offers d
         WHERE d.user_id = NEW.user_id AND d.character_id = NEW.character_id AND d.duplicate_of = NEW.uuid)
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing target stays counted and cannot be replaced');
END;

CREATE TRIGGER IF NOT EXISTS ge_offers_insert_pairing_set_once
    BEFORE INSERT ON ge_offers
    WHEN EXISTS (SELECT 1 FROM ge_offers old
        WHERE old.user_id = NEW.user_id AND old.character_id = NEW.character_id AND old.uuid = NEW.uuid
          AND old.pairing <> 'none'
          AND (NEW.pairing IS NOT old.pairing OR NEW.duplicate_of IS NOT old.duplicate_of))
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing is set once');
END;

CREATE TRIGGER IF NOT EXISTS ge_offers_update_pairing_target
    BEFORE UPDATE OF pairing, duplicate_of, user_id, character_id ON ge_offers
    WHEN NEW.duplicate_of IS NOT NULL
     AND (OLD.pairing = 'none' OR NEW.user_id <> OLD.user_id OR NEW.character_id <> OLD.character_id)
     AND (NEW.duplicate_of = NEW.uuid OR EXISTS (SELECT 1 FROM ge_offers t
         WHERE t.user_id = NEW.user_id AND t.character_id = NEW.character_id
           AND t.uuid = NEW.duplicate_of AND t.pairing <> 'none'))
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.duplicate_of needs a distinct counted Offer');
END;

CREATE TRIGGER IF NOT EXISTS ge_offers_pairing_target_stays_counted
    BEFORE UPDATE OF pairing, user_id, character_id, uuid ON ge_offers
    WHEN NEW.pairing <> 'none'
     AND (OLD.pairing = 'none' OR NEW.user_id <> OLD.user_id
          OR NEW.character_id <> OLD.character_id OR NEW.uuid <> OLD.uuid)
     AND EXISTS (SELECT 1 FROM ge_offers d
         WHERE d.user_id = NEW.user_id AND d.character_id = NEW.character_id AND d.duplicate_of = NEW.uuid)
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing target stays counted');
END;
`

// offerUpdateReplacePairingGuard blocks a changed key from evicting a row
// whose pairing facts must survive UPDATE OR REPLACE.
const offerUpdateReplacePairingGuard = `
CREATE TRIGGER IF NOT EXISTS ge_offers_update_replace_pairing_guard
    BEFORE UPDATE OF user_id, character_id, uuid ON ge_offers
    WHEN (NEW.user_id IS NOT OLD.user_id OR NEW.character_id IS NOT OLD.character_id OR NEW.uuid IS NOT OLD.uuid)
     AND EXISTS (SELECT 1 FROM ge_offers target
         WHERE target.user_id = NEW.user_id AND target.character_id = NEW.character_id AND target.uuid = NEW.uuid
           AND (target.pairing <> 'none' OR EXISTS (SELECT 1 FROM ge_offers d
               WHERE d.user_id = target.user_id AND d.character_id = target.character_id
                 AND d.duplicate_of = target.uuid)))
BEGIN
    SELECT RAISE(ABORT, 'ge_offers.pairing target or established pair cannot be replaced');
END;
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

// Journal is the connection and schema owner for journal.db.
//
// It deliberately exposes no personal read or write of its own: recommendations,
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
	JournalPath         string
	db                  *journalDB
	readOnlySnapshotDir string
	// legacyCharacter is the mapping the upgrade to version 22 attributes
	// existing trading records to (see WithLegacyCharacterMapping).
	legacyCharacter *LegacyCharacterMapping
	// history keeps each Character's last PersonalHistory read for as long
	// as its offer_revision stands. Nil (a read-only snapshot) reads afresh.
	history *historyCache
}

// journalFileMode is the mode a journal.db this package CREATES is born
// with. Since v7 this file holds password_credentials.password_hash, so the
// default 0666&^umask (0644 on a typical machine) would leave an operator's
// credential readable by every account on the host. Since v8 it also holds
// several Accounts' trading records in one file, which sharpens the same
// point. SQLite derives the -wal and -shm files' mode from the main
// database file's, so setting it once here covers all three.
const journalFileMode fs.FileMode = 0o600

// Option configures a journal open.
type Option func(*openOptions) error

type openOptions struct {
	legacyCharacter *LegacyCharacterMapping
}

// Open opens journal.db, creating the current schema when the file is empty
// and upgrading an older journal to SchemaVersion first (after a checked
// backup; see upgrade.go). A journal newer than this binary, or a non-empty
// one with no version, is refused without mutation.
func Open(journalPath string, opts ...Option) (*Journal, error) {
	return openWith(journalPath, productionSchema(), opts...)
}

// OpenExistingReadOnly opens a current journal without creating, upgrading,
// or changing its journal mode. Maintenance previews use this boundary so an
// inspection cannot change the file it describes.
func OpenExistingReadOnly(journalPath string) (*Journal, error) {
	info, err := os.Stat(journalPath)
	if err != nil {
		return nil, fmt.Errorf("journal: read-only open %s: %w", journalPath, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("journal: %s is not a regular file", journalPath)
	}
	walPath := journalPath + "-wal"
	walInfo, err := os.Stat(walPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("journal: inspect WAL %s: %w", walPath, err)
	}
	openPath, snapshotDir, immutable := journalPath, "", true
	if err == nil {
		if !walInfo.Mode().IsRegular() {
			return nil, fmt.Errorf("journal: %s is not a regular file", walPath)
		}
		openPath, snapshotDir, err = stageReadOnlyJournal(journalPath, info, walInfo, copyReadOnlyFile)
		if err != nil {
			return nil, err
		}
		immutable = false
	}
	cleanup := func() {
		if snapshotDir != "" {
			_ = os.RemoveAll(snapshotDir)
		}
	}
	absPath, err := filepath.Abs(openPath)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("journal: read-only open %s: %w", journalPath, err)
	}
	u := url.URL{Scheme: "file", Path: absPath}
	query := u.Query()
	query.Set("mode", "ro")
	query.Set("_busy_timeout", "5000")
	if immutable {
		query.Set("immutable", "1")
	}
	u.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("journal: read-only open %s: %w", journalPath, err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		db.Close()
		cleanup()
		return nil, fmt.Errorf("journal: read-only inspect %s: %w", journalPath, err)
	}
	if version != SchemaVersion {
		db.Close()
		cleanup()
		return nil, fmt.Errorf("journal: read-only preview requires schema version %d; %s has version %d. For an older journal, upgrade a working copy before archiving and hashing it", SchemaVersion, journalPath, version)
	}
	if immutable {
		if _, err := os.Stat(walPath); err == nil {
			db.Close()
			return nil, fmt.Errorf("journal: WAL appeared during read-only preview of %s; retry", journalPath)
		} else if !errors.Is(err, fs.ErrNotExist) {
			db.Close()
			return nil, fmt.Errorf("journal: inspect WAL %s: %w", walPath, err)
		}
	}
	return &Journal{JournalPath: journalPath, db: newJournalDB(db), readOnlySnapshotDir: snapshotDir}, nil
}

// stageReadOnlyJournal keeps SQLite's WAL and its database together while
// allowing SQLite to create any shared-memory sidecar only beside the copy.
func stageReadOnlyJournal(path string, dbBefore, walBefore os.FileInfo, copyFile func(string, string) error) (stagedPath, dir string, err error) {
	dir, err = os.MkdirTemp("", "flip-journal-preview-")
	if err != nil {
		return "", "", fmt.Errorf("journal: stage read-only preview: %w", err)
	}
	privateDir := dir
	defer func() {
		if err != nil {
			_ = os.RemoveAll(privateDir)
		}
	}()
	stagedPath = filepath.Join(dir, "journal.db")
	for _, pair := range [][2]string{{path, stagedPath}, {path + "-wal", stagedPath + "-wal"}} {
		if err = copyFile(pair[0], pair[1]); err != nil {
			return "", "", fmt.Errorf("journal: stage %s: %w", pair[0], err)
		}
	}
	dbAfter, dbErr := os.Stat(path)
	walAfter, walErr := os.Stat(path + "-wal")
	if dbErr != nil || walErr != nil || !sameJournalFile(dbBefore, dbAfter) || !sameJournalFile(walBefore, walAfter) {
		err = fmt.Errorf("journal: %s or its WAL changed during preview copy; retry", path)
		return "", "", err
	}
	return stagedPath, dir, nil
}

func sameJournalFile(before, after os.FileInfo) bool {
	return before != nil && after != nil && os.SameFile(before, after) &&
		before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

func copyReadOnlyFile(srcPath, dstPath string) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, journalFileMode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(dst, src)
	return errors.Join(copyErr, dst.Close())
}

func openWith(journalPath string, spec schemaSpec, opts ...Option) (*Journal, error) {
	o := openOptions{}
	for _, opt := range opts {
		if err := opt(&o); err != nil {
			return nil, err
		}
	}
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
	if err := checkLegacyCharacterMapping(journalPath, stored, spec.version, o.legacyCharacter); err != nil {
		return nil, err
	}
	// An older journal is backed up, and the backup checked, before anything
	// is allowed to change it. The backup is a safety net, not an exact
	// snapshot: a write by another process between here and the upgrade
	// transaction may be missing from it.
	backupPath := ""
	for attempt := 0; stored != 0 && stored < spec.version; attempt++ {
		backupPath, err = backupJournal(journalPath, stored, spec)
		if err != nil {
			return nil, err
		}
		if backupPath != "" {
			break
		}
		// The journal changed version under this opener (another process
		// upgraded it); inspect it again and back up what is there now.
		if attempt >= 5 {
			return nil, fmt.Errorf("journal: %s kept changing schema version while being backed up", journalPath)
		}
		if stored, err = inspectStoredVersion(journalPath, spec); err != nil {
			return nil, err
		}
		if err := checkLegacyCharacterMapping(journalPath, stored, spec.version, o.legacyCharacter); err != nil {
			return nil, err
		}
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

	connector, err := sqlite.NewConnector(dsn)
	if err != nil {
		return nil, fmt.Errorf("journal: open %s: %w", journalPath, err)
	}
	db := sql.OpenDB(newStmtCacheConnector(connector, stmtCacheCapacity))
	db.SetMaxIdleConns(journalIdleConns)

	j := &Journal{JournalPath: journalPath, db: newJournalDB(db),
		legacyCharacter: o.legacyCharacter, history: newHistoryCache()}
	upgradedFrom, err := j.initializeWaitingOutContention(spec)
	if err != nil {
		db.Close()
		if backupPath != "" {
			// The upgrade did not happen, but the safety net is on disk;
			// say where it is rather than leave it unreported.
			err = fmt.Errorf("%w (backup written before this attempt: %s)", err, backupPath)
		}
		return nil, err
	}
	// Only the opener that actually ran the steps reports an upgrade: one that
	// lost the race to another process finds the journal already current.
	if upgradedFrom != 0 {
		fmt.Fprintf(upgradeNotice, "journal: upgraded %s from schema version %d to %d (backup: %s)\n",
			journalPath, upgradedFrom, spec.version, backupPath)
	}
	return j, nil
}

// journalIdleConns is how many pooled connections stay open between uses.
// database/sql keeps two by default, so with more callers than that at once
// every extra one opened a fresh SQLite connection, reparsing the schema under
// SQLite's process-wide page-cache mutex, and closed it again on return. Under
// the 2026-10-30 rehearsal's load that churn was most of a request's cost
// (#464). flip web runs at most eight requests at once, and one may hold a
// transaction's connection while reading through the pool, so sixteen covers
// them with the scheduler and a backup beside. An idle connection keeps its
// page cache, so this also caps what idle connections hold.
const journalIdleConns = 16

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
// Independent `flip` processes do open this file at the same moment, racing
// to create a fresh journal. Waiting the contention out here keeps that race
// from surfacing a raw driver lock error to an operator.
const (
	openBusyTimeout    = 5 * time.Second
	openBusyRetryDelay = 25 * time.Millisecond
)

func (j *Journal) initializeWaitingOutContention(spec schemaSpec) (int, error) {
	deadline := time.Now().Add(openBusyTimeout)
	for {
		upgradedFrom, err := j.initialize(spec)
		if err == nil || !busyError(err) || !time.Now().Before(deadline) {
			return upgradedFrom, err
		}
		time.Sleep(openBusyRetryDelay)
	}
}

// busyError reports whether err is SQLite saying another connection holds a
// lock, read from the driver's numeric result code rather than by matching on
// message text. The interface is declared here rather than importing the
// driver package so this code stays driver-agnostic; SQLITE_BUSY (5) and
// SQLITE_LOCKED (6) are the primary codes every extended variant is built
// from. A no-wait writer turned away by this process's write queue is busy
// in the same sense.
func busyError(err error) bool {
	if errors.Is(err, errWriteQueueBusy) {
		return true
	}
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

// initialize creates a fresh schema or upgrades an older one, and reports the
// version it upgraded from (0 when it upgraded nothing).
func (j *Journal) initialize(spec schemaSpec) (upgradedFrom int, err error) {
	ctx := context.Background()
	conn, err := j.db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf("journal: schema connection: %w", err)
	}
	defer conn.Close()

	// Foreign keys are off for the whole initialization so an upgrade step can
	// rebuild a parent table without ON DELETE CASCADE firing on its DROP (see
	// upgradeStep). The pragma is a no-op inside a transaction, so it is set
	// before BEGIN, and restored before this connection goes back to the pool.
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return 0, fmt.Errorf("journal: disable foreign keys for schema initialization: %w", err)
	}
	defer func() {
		// SQLite ignores this pragma while a transaction is open, so a
		// "successful" restore proves nothing: read it back, and never hand a
		// connection with foreign keys off to the pool -- discard it instead.
		// The initialization's own outcome stands.
		var on int
		_, restoreErr := conn.ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
		if restoreErr != nil || conn.QueryRowContext(context.Background(), "PRAGMA foreign_keys").Scan(&on) != nil || on != 1 {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()

	// The version read, fresh-schema creation and every upgrade step share one
	// immediate transaction. IMMEDIATE serializes concurrent Open calls before
	// either reads user_version, so a second opener of an older journal sees
	// the first one's result and upgrades nothing; a failed initialization or
	// step rolls back together with the version stamp.
	requested := time.Now()
	if err := j.db.writes.join(ctx); err != nil {
		return 0, fmt.Errorf("journal: begin schema initialization: %w", err)
	}
	defer j.db.writes.leave()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return 0, fmt.Errorf("journal: begin schema initialization: %w", err)
	}
	hold := holdWriteLock(requested)
	committed := false
	defer func() { hold.release(committed) }()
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
			if err := step.run(ctx, conn, upgradeEnv{legacyCharacter: j.legacyCharacter}); err != nil {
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
	hold.commit()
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
		{"character", characterSchema},
		{"character connection", characterConnectionSchema},
		{"usage", usageSchemaV58},
		{"billing", billingSchema},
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
	db, err := sql.Open("sqlite", journalPath+"?_busy_timeout=5000")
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
func (j *Journal) Close() error {
	err := j.db.Close()
	if j.readOnlySnapshotDir != "" {
		err = errors.Join(err, os.RemoveAll(j.readOnlySnapshotDir))
	}
	return err
}
