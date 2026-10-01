package harness

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func mustMkdirAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

// -- market.db ---------------------------------------------------------
//
// Schema copied verbatim from internal/store's Schema. market.db is the
// re-derivable cache: MarketStore's own docstring says coverage/missing-
// window detection is DERIVED from `five_minute` directly, no bookkeeping
// table, so this is the one table this file needs to seed.

const marketSchema = `
CREATE TABLE IF NOT EXISTS five_minute (
    ts        INTEGER NOT NULL,
    item_id   INTEGER NOT NULL,
    avg_high_price     INTEGER,
    avg_low_price      INTEGER,
    high_price_volume  INTEGER NOT NULL DEFAULT 0,
    low_price_volume   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (ts, item_id)
) WITHOUT ROWID;
`

// FiveMinuteRow is one row of market.db's five_minute table.
type FiveMinuteRow struct {
	TS              int64
	ItemID          int
	AvgHighPrice    *int64
	AvgLowPrice     *int64
	HighPriceVolume int64
	LowPriceVolume  int64
}

// OpenMarketDB opens (creating if absent) a market.db at path with
// internal/store's schema applied. Caller must Close it.
func OpenMarketDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open market.db %s: %v", path, err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatalf("set WAL on market.db: %v", err)
	}
	if _, err := db.Exec(marketSchema); err != nil {
		t.Fatalf("apply market.db schema: %v", err)
	}
	return db
}

// SeedMarket opens (or creates) market.db at the workdir's default path and
// inserts rows via INSERT OR REPLACE (matching MarketStore.insert_window's
// own upsert semantics), then closes the connection so the CLI subprocess
// can open it cleanly afterward.
func (w *Workdir) SeedMarket(t *testing.T, rows []FiveMinuteRow) {
	t.Helper()
	db := OpenMarketDB(t, w.DBPath())
	defer db.Close()
	SeedMarketRows(t, db, rows)
}

// SeedMarketRows inserts rows into an already-open market.db connection.
// All rows go through a single transaction -- without it, each INSERT OR
// REPLACE is its own SQLite commit (fsync), which measured at ~2.5s for the
// full 18,980-row fixture across the 13 tests that seed it.
func SeedMarketRows(t *testing.T, db *sql.DB, rows []FiveMinuteRow) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin five_minute insert tx: %v", err)
	}
	defer tx.Rollback() // no-op once committed

	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO five_minute
		(ts, item_id, avg_high_price, avg_low_price, high_price_volume, low_price_volume)
		VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare five_minute insert: %v", err)
	}
	defer stmt.Close()
	for _, r := range rows {
		if _, err := stmt.Exec(r.TS, r.ItemID, r.AvgHighPrice, r.AvgLowPrice, r.HighPriceVolume, r.LowPriceVolume); err != nil {
			t.Fatalf("insert five_minute row %+v: %v", r, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit five_minute insert tx: %v", err)
	}
}

// jsonlMarketRow mirrors tools/capture's marketRow -- the exact column set
// of internal/store's five_minute table, one JSON object per line in
// testdata/market/five_minute.jsonl.
type jsonlMarketRow struct {
	TS              int64  `json:"ts"`
	ItemID          int    `json:"item_id"`
	AvgHighPrice    *int64 `json:"avg_high_price"`
	AvgLowPrice     *int64 `json:"avg_low_price"`
	HighPriceVolume int64  `json:"high_price_volume"`
	LowPriceVolume  int64  `json:"low_price_volume"`
}

// LoadMarketJSONL reads testdata/market/five_minute.jsonl (or any file in
// that shape) into []FiveMinuteRow, for filtering/rebasing before seeding
// (e.g. shifting timestamps relative to a test's FLIP_NOW).
func LoadMarketJSONL(t *testing.T, path string) []FiveMinuteRow {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open market jsonl %s: %v", path, err)
	}
	defer f.Close()

	var rows []FiveMinuteRow
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var r jsonlMarketRow
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatalf("parse market jsonl line %q: %v", string(line), err)
		}
		rows = append(rows, FiveMinuteRow{
			TS:              r.TS,
			ItemID:          r.ItemID,
			AvgHighPrice:    r.AvgHighPrice,
			AvgLowPrice:     r.AvgLowPrice,
			HighPriceVolume: r.HighPriceVolume,
			LowPriceVolume:  r.LowPriceVolume,
		})
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan market jsonl %s: %v", path, err)
	}
	return rows
}

// -- journal.db ----------------------------------------------------------
//
// A hand-kept replica of internal/journal's schema (journal.go), including
// WITHOUT ROWID and the matching PRAGMA user_version. It is a replica and
// not an import because this is a separate module that must exercise the
// real binary, never link the package (see CLAUDE.md). That makes it
// drift-prone, so every table in the real schema must appear below and
// JournalSchemaVersion must equal journal.SchemaVersion; OpenJournalDB
// fails loudly rather than silently when it detects the two have diverged.
//
// v8 is the Account-owned schema: every personal table carries a user_id,
// every relationship between two personal rows is a composite foreign key
// containing it, run identity is database-allocated and carries no time
// meaning, and all timestamps are explicit `_ms` columns. Seeded rows
// therefore need an owner -- see DefaultOwnerID and ensureDefaultOwner.
// This helper seeds only the current schema.

const journalSchema = `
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
    PRIMARY KEY (user_id, uuid),
    FOREIGN KEY (user_id, device_id) REFERENCES plugin_devices (user_id, device_id),
    FOREIGN KEY (user_id, duplicate_of) REFERENCES ge_offers (user_id, uuid),
    CHECK ((pairing = 'paired') = (duplicate_of IS NOT NULL))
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

CREATE UNIQUE INDEX IF NOT EXISTS observations_user_device_offer_seq
    ON ge_offer_observations (user_id, device_id, offer_uuid, offer_seq) WHERE device_id IS NOT NULL;

CREATE UNIQUE INDEX IF NOT EXISTS observations_user_offer_seq_no_device
    ON ge_offer_observations (user_id, offer_uuid, offer_seq) WHERE device_id IS NULL;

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

// DefaultOwnerID is the Account every personal row this harness seeds
// belongs to, and the one the CLI helpers pass as --user.
//
// It is a fixed UUID rather than a per-test random one so a test can name
// it in an expected CLI argument or an assertion without threading it
// through, and so the same value appears in the journal a test seeds and in
// the command line the binary is run with.
const DefaultOwnerID = "00000000-0000-4000-8000-000000000001"

// SeedAccountRow inserts one account directly, for tests that need a SECOND
// Portfolio to prove one Account's records never reach another's reads.
func SeedAccountRow(t *testing.T, db *sql.DB, userID string) {
	t.Helper()
	if _, err := db.Exec(
		`INSERT OR IGNORE INTO users
		 (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES (?, ?, ?, 'Other operator', 'active', 'user', 1, 1)`,
		userID, userID+"@example.com", userID+"@example.com",
	); err != nil {
		t.Fatalf("seed account %s: %v", userID, err)
	}
}

// ownerOr resolves a seeded row's Owner field, defaulting to the account
// every helper here uses when a test does not care which one it is.
func ownerOr(owner string) string {
	if owner == "" {
		return DefaultOwnerID
	}
	return owner
}

// ensureDefaultOwner inserts DefaultOwnerID's `users` row if it is absent.
// Every helper that seeds an owned row calls it first: under the owned
// schema a personal row without an existing account is refused by a foreign
// key, and a test that seeds offers is not trying to make a statement about
// account creation.
//
// It is deliberately NOT called by OpenJournalDB: the account-listing tests
// assert on the exact set of accounts in a journal, and a helper that
// conjured one up merely because a database was opened would make those
// assertions describe the harness instead of the product.
func ensureDefaultOwner(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(
		`INSERT OR IGNORE INTO users
		 (user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		 VALUES (?, 'owner@example.com', 'owner@example.com', 'Owner', 'active', 'user', 1, 1)`,
		DefaultOwnerID,
	); err != nil {
		t.Fatalf("seed default owner: %v", err)
	}
}

// SeedDefaultOwner creates DefaultOwnerID's account in the workdir's
// journal, for tests that run an owner-scoped command without seeding any
// personal rows first.
func (w *Workdir) SeedDefaultOwner(t *testing.T) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	ensureDefaultOwner(t, db)
}

// Run is one journal.db `runs` row.
//
// RunID and CreatedAtMs are separate on purpose, and both are required:
// identity is a database-allocated integer with no time meaning, and the
// run's event time is its own column. A fixture that let one stand in for
// the other could not tell a regression apart from a passing test.
type Run struct {
	// Owner is the Account this run belongs to; empty means DefaultOwnerID.
	Owner       string
	RunID       int64
	CreatedAtMs int64
	// ScoreGeneratedAtMs is the run's separate, nullable score-generation
	// time; nil means NULL (unknown), matching an ordinary CLI run.
	ScoreGeneratedAtMs *int64
	// Source is 'import', 'cli' or 'recommendation'; empty means 'cli'.
	Source     string
	GitSHA     string
	Semantics  int
	ConfigJSON map[string]any // marshaled with sort_keys equivalent (Go maps marshal keys sorted)
}

// Suggestion is one journal.db `suggestions` row. Pointer fields are the
// nullable columns (p_buy_lcb, p_sell_lcb, ess_buy, ess_sell,
// sell_window_hours, expected_hold_h, expected_buy_wait_h).
type Suggestion struct {
	// Owner is the Account this suggestion belongs to; empty means
	// DefaultOwnerID. It must match its run's owner -- the composite
	// foreign key refuses anything else, which is the point.
	Owner            string
	RunID            int64
	ItemID           int
	Name             string
	BuyPrice         int64
	SellPrice        int64
	Qty              int64
	NetUnit          float64
	EProfit          float64
	PBuy             float64
	PSell            float64
	PBuyLCB          *float64
	PSellLCB         *float64
	EssBuy           *float64
	EssSell          *float64
	Q                float64
	HorizonHours     float64
	SellWindowHours  *float64
	ExpectedHoldH    *float64
	ExpectedBuyWaitH *float64
}

// GEOffer is one journal.db `ge_offers` row (post-parse offer shape --
// matches fixtures.OfferRow's fields, same as internal/tradelog/offers's
// parse_plugin_json output). Spent is nil unless a test explicitly sets it
// (matching a pre-v2 row, or a v2 row the plugin never sent "sp" for).
type GEOffer struct {
	// Owner is the Account this offer belongs to; empty means DefaultOwnerID.
	Owner         string
	UUID          string
	ItemID        int
	ItemName      string
	IsBuy         bool
	Price         int64
	QtyFilled     int64
	QtyTotal      int64
	Slot          *int
	State         string
	CompletedAtMs *int64
	PostedAtMs    *int64
	ImportedAtMs  int64
	Spent         *int64
}

// GEOfferObservation is one append-only cumulative observation row. Tests
// seed it only after its GEOffer parent so the real foreign-key contract stays
// visible at the black-box boundary.
type GEOfferObservation struct {
	EventID      string
	OfferUUID    string
	OfferSeq     int64
	ObservedAtMs int64
	QtyFilled    int64
	Spent        *int64
	State        string
	Kind         string
	ReceivedAtMs int64
}

// FlipOverride is one journal.db `flip_overrides` row.
type FlipOverride struct {
	// Owner is the Account whose judgment this override records; empty
	// means DefaultOwnerID. An override belongs to one Portfolio, exactly
	// like the GEOffer it classifies, so a test about two Accounts holding
	// the same offer uuid must be able to say whose is whose.
	Owner     string
	UUID      string
	Override  string // "not_flip" | "force_flip"
	UpdatedAt int64
}

// JournalSchemaVersion is journal.SchemaVersion, replicated. Bumping the
// real one without bumping this is the drift OpenJournalDB refuses. It is
// exported so a test that asserts on a journal's stamped version names this
// replica rather than a literal that has to be found and edited by hand at
// every schema bump.
const JournalSchemaVersion = 13

// OpenJournalDB opens (creating if absent) a journal.db at path with
// internal/journal's schema applied, foreign_keys ON (internal/journal sets this on
// every connect since SQLite defaults it OFF), and user_version stamped to
// JournalSchemaVersion. Caller must Close it.
//
// The stamp is monotonic. This helper is routinely called mid-test against
// a journal.db a running server already owns and has already migrated, so
// writing the version unconditionally would DOWNGRADE that stamp the moment
// the replica falls behind journal.SchemaVersion -- and the next
// journal.Open would re-run an already-applied `ALTER TABLE ... ADD COLUMN`
// and fail on a duplicate column. Instead: stamp only a database at a lower
// version, and treat a higher one as proof this replica is stale.
func OpenJournalDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open journal.db %s: %v", path, err)
	}
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatalf("set foreign_keys on journal.db: %v", err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatalf("set WAL on journal.db: %v", err)
	}
	if _, err := db.Exec(journalSchema); err != nil {
		t.Fatalf("apply journal.db schema: %v", err)
	}
	var stored int
	if err := db.QueryRow("PRAGMA user_version").Scan(&stored); err != nil {
		t.Fatalf("read user_version on journal.db: %v", err)
	}
	if stored > JournalSchemaVersion {
		t.Fatalf("journal.db at %s is at user_version %d, ahead of e2e/harness's replica (%d): "+
			"internal/journal.SchemaVersion was bumped without updating journalSchema and "+
			"JournalSchemaVersion in e2e/harness/seed.go", path, stored, JournalSchemaVersion)
	}
	if stored < JournalSchemaVersion {
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", JournalSchemaVersion)); err != nil {
			t.Fatalf("set user_version on journal.db: %v", err)
		}
	}
	return db
}

// SeedRuns opens (or creates) journal.db at the workdir's default path and
// inserts run rows, ON CONFLICT(run_id) DO NOTHING (matching
// Journal.insert_run's own semantics).
func (w *Workdir) SeedRuns(t *testing.T, runs []Run) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	SeedRunsRows(t, db, runs)
}

func SeedRunsRows(t *testing.T, db *sql.DB, runs []Run) {
	t.Helper()
	ensureDefaultOwner(t, db)
	stmt, err := db.Prepare(`INSERT INTO runs
		(run_id, user_id, created_at_ms, score_generated_at_ms, source, git_sha, semantics, config_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(run_id) DO NOTHING`)
	if err != nil {
		t.Fatalf("prepare runs insert: %v", err)
	}
	defer stmt.Close()
	for _, r := range runs {
		if r.CreatedAtMs <= 0 {
			t.Fatalf("seed run %+v: CreatedAtMs is required -- a run id is not a timestamp", r)
		}
		cfgJSON, err := json.Marshal(r.ConfigJSON)
		if err != nil {
			t.Fatalf("marshal run config_json: %v", err)
		}
		source := r.Source
		if source == "" {
			source = "cli"
		}
		owner := ownerOr(r.Owner)
		SeedAccountRow(t, db, owner)
		if _, err := stmt.Exec(
			r.RunID, owner, r.CreatedAtMs, r.ScoreGeneratedAtMs, source, r.GitSHA, r.Semantics, string(cfgJSON),
		); err != nil {
			t.Fatalf("insert run %+v: %v", r, err)
		}
	}
}

// SeedSuggestions opens (or creates) journal.db at the workdir's default
// path and inserts suggestion rows via INSERT OR REPLACE (matching
// Journal.insert_suggestions). The referenced run_id rows must already
// exist (foreign_keys = ON) -- seed Runs first.
func (w *Workdir) SeedSuggestions(t *testing.T, suggestions []Suggestion) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	SeedSuggestionsRows(t, db, suggestions)
}

func SeedSuggestionsRows(t *testing.T, db *sql.DB, suggestions []Suggestion) {
	t.Helper()
	ensureDefaultOwner(t, db)
	stmt, err := db.Prepare(`INSERT OR REPLACE INTO suggestions
		(user_id, run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
		 p_buy, p_sell, p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, q,
		 horizon_hours, sell_window_hours, expected_hold_h, expected_buy_wait_h)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare suggestions insert: %v", err)
	}
	defer stmt.Close()
	for _, s := range suggestions {
		if _, err := stmt.Exec(
			ownerOr(s.Owner), s.RunID, s.ItemID, s.Name, s.BuyPrice, s.SellPrice, s.Qty, s.NetUnit, s.EProfit,
			s.PBuy, s.PSell, s.PBuyLCB, s.PSellLCB, s.EssBuy, s.EssSell, s.Q,
			s.HorizonHours, s.SellWindowHours, s.ExpectedHoldH, s.ExpectedBuyWaitH,
		); err != nil {
			t.Fatalf("insert suggestion %+v: %v", s, err)
		}
	}
}

// SeedOffers opens (or creates) journal.db at the workdir's default path and
// upserts ge_offers rows (INSERT OR REPLACE by uuid, mirroring the
// importer's upsert-by-uuid behavior).
func (w *Workdir) SeedOffers(t *testing.T, offers []GEOffer) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	SeedOffersRows(t, db, offers)
}

func SeedOffersRows(t *testing.T, db *sql.DB, offers []GEOffer) {
	t.Helper()
	ensureDefaultOwner(t, db)
	stmt, err := db.Prepare(`INSERT OR REPLACE INTO ge_offers
		(user_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, slot,
		 state, completed_at_ms, posted_at_ms, imported_at_ms, spent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare ge_offers insert: %v", err)
	}
	defer stmt.Close()
	for _, o := range offers {
		isBuy := 0
		if o.IsBuy {
			isBuy = 1
		}
		if _, err := stmt.Exec(
			ownerOr(o.Owner), o.UUID, o.ItemID, o.ItemName, isBuy, o.Price, o.QtyFilled, o.QtyTotal, o.Slot,
			o.State, o.CompletedAtMs, o.PostedAtMs, o.ImportedAtMs, o.Spent,
		); err != nil {
			t.Fatalf("insert ge_offer %+v: %v", o, err)
		}
	}
}

// SeedOfferObservations opens journal.db and appends raw ledger rows for
// already-seeded parent offers.
func (w *Workdir) SeedOfferObservations(t *testing.T, observations []GEOfferObservation) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	ensureDefaultOwner(t, db)
	stmt, err := db.Prepare(`INSERT INTO ge_offer_observations
		(user_id, event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, received_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare ge_offer_observations insert: %v", err)
	}
	defer stmt.Close()
	for _, observation := range observations {
		if _, err := stmt.Exec(
			DefaultOwnerID, observation.EventID, observation.OfferUUID, observation.OfferSeq,
			observation.ObservedAtMs, observation.QtyFilled, observation.Spent,
			observation.State, observation.Kind, observation.ReceivedAtMs,
		); err != nil {
			t.Fatalf("insert ge_offer_observation %+v: %v", observation, err)
		}
	}
}

// SeedOverrides opens (or creates) journal.db at the workdir's default path
// and upserts flip_overrides rows.
func (w *Workdir) SeedOverrides(t *testing.T, overrides []FlipOverride) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	SeedOverridesRows(t, db, overrides)
}

func SeedOverridesRows(t *testing.T, db *sql.DB, overrides []FlipOverride) {
	t.Helper()
	ensureDefaultOwner(t, db)
	stmt, err := db.Prepare(`INSERT OR REPLACE INTO flip_overrides (user_id, uuid, override, updated_at_ms)
		VALUES (?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare flip_overrides insert: %v", err)
	}
	defer stmt.Close()
	for _, o := range overrides {
		if o.Override != "not_flip" && o.Override != "force_flip" {
			t.Fatalf("invalid override value %q (must be not_flip or force_flip)", o.Override)
		}
		if _, err := stmt.Exec(ownerOr(o.Owner), o.UUID, o.Override, o.UpdatedAt); err != nil {
			t.Fatalf("insert flip_override %+v: %v", o, err)
		}
	}
}

// AccountAction is one journal.db `account_actions` row, seeded directly so
// a test can prove a lifecycle change left an outstanding action alone
// without ever redeeming it through the API. The token itself is never
// exercised by these fixtures -- only the row's presence and
// ConsumedAtMs -- so TokenHash need not be a real
// internal/auth.ActionToken digest, just something UNIQUE.
type AccountAction struct {
	ActionID string
	Owner    string
	Purpose  string // "verify_email" | "reset_password" | "change_email" | "reactivate"
	// TargetEmail is required for verify_email/change_email and refused for
	// the other two purposes, matching account_actions' own CHECK.
	TargetEmail string
	CreatedAtMs int64
	ExpiresAtMs int64
}

// SeedAccountActions opens (or creates) journal.db at the workdir's default
// path and inserts account_actions rows.
func (w *Workdir) SeedAccountActions(t *testing.T, actions []AccountAction) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	SeedAccountActionsRows(t, db, actions)
}

func SeedAccountActionsRows(t *testing.T, db *sql.DB, actions []AccountAction) {
	t.Helper()
	stmt, err := db.Prepare(`INSERT INTO account_actions
		(action_id, user_id, token_hash, purpose, target_email, target_email_key, created_at_ms, expires_at_ms, consumed_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL)`)
	if err != nil {
		t.Fatalf("prepare account_actions insert: %v", err)
	}
	defer stmt.Close()
	for _, a := range actions {
		var targetEmail, targetEmailKey any
		if a.TargetEmail != "" {
			targetEmail = a.TargetEmail
			targetEmailKey = strings.ToLower(a.TargetEmail)
		}
		if _, err := stmt.Exec(a.ActionID, a.Owner, "seed-hash-"+a.ActionID, a.Purpose,
			targetEmail, targetEmailKey, a.CreatedAtMs, a.ExpiresAtMs); err != nil {
			t.Fatalf("insert account_actions %+v: %v", a, err)
		}
	}
}

// User is one journal.db `users` row (step 01 of
// plans/userlogin/contracts/schema.md), seeded directly at the DB level so
// CLI tests over `flip accounts list` exercise the read path independent
// of any bootstrap/write command.
type User struct {
	UserID      string
	Email       string
	EmailKey    string // lowercased Email if empty, matching internal/auth.NormalizeEmail
	DisplayName string
	Status      string // pending|active|deactivated|disabled
	Role        string // user|admin
	CreatedAtMs int64
	UpdatedAtMs int64
}

// SeedUsers opens (or creates) journal.db at the workdir's default path and
// inserts `users` rows directly.
func (w *Workdir) SeedUsers(t *testing.T, users []User) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	SeedUsersRows(t, db, users)
}

func SeedUsersRows(t *testing.T, db *sql.DB, users []User) {
	t.Helper()
	stmt, err := db.Prepare(`INSERT INTO users
		(user_id, email, email_key, display_name, status, role, created_at_ms, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare users insert: %v", err)
	}
	defer stmt.Close()
	for _, u := range users {
		emailKey := u.EmailKey
		if emailKey == "" {
			emailKey = strings.ToLower(u.Email)
		}
		if _, err := stmt.Exec(
			u.UserID, u.Email, emailKey, u.DisplayName, u.Status, u.Role, u.CreatedAtMs, u.UpdatedAtMs,
		); err != nil {
			t.Fatalf("insert user %+v: %v", u, err)
		}
	}
}

// SeedPasswordCredential opens (or creates) journal.db at the workdir's
// default path and inserts one `password_credentials` row for an
// already-seeded user -- used to prove a credential value never surfaces
// through an unrelated read path (e.g. `flip accounts list --json`).
func (w *Workdir) SeedPasswordCredential(t *testing.T, userID, passwordHash string, changedAtMs int64) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES (?, ?, ?)`,
		userID, passwordHash, changedAtMs,
	); err != nil {
		t.Fatalf("insert password_credentials for %s: %v", userID, err)
	}
}
