package harness

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// V7OwnerID is the Account selected by SeedV7Journal. It is a fixed UUID so
// compiled-binary tests can pass it through --user without learning anything
// about the implementation's identifier generator.
const V7OwnerID = "11111111-1111-4111-8111-111111111111"

// v6JournalSchema is the proof-of-concept journal exactly as schema version 6
// left it -- every column ALTER TABLE ever added, in the shape a real
// operator's data lives in today, and NOT the current journalSchema with its
// identity tables removed. The difference matters: a migration test against a
// resketched approximation proves nothing about the database the command
// actually has to run against.
//
// Its twin is internal/journal/journal_test.go's v6Schema; the two are
// deliberately built independently so neither test is tautological about the
// other.
const v6JournalSchema = `
CREATE TABLE runs (
    run_id      INTEGER PRIMARY KEY,
    git_sha     TEXT NOT NULL,
    semantics   INTEGER NOT NULL,
    config_json TEXT NOT NULL
);
CREATE TABLE suggestions (
    run_id        INTEGER NOT NULL REFERENCES runs(run_id),
    item_id       INTEGER NOT NULL,
    name          TEXT NOT NULL,
    buy_price     INTEGER NOT NULL,
    sell_price    INTEGER NOT NULL,
    qty           INTEGER NOT NULL,
    net_unit      REAL NOT NULL,
    e_profit      REAL NOT NULL,
    p_buy         REAL NOT NULL,
    p_sell        REAL NOT NULL,
    p_buy_lcb     REAL,
    p_sell_lcb    REAL,
    ess_buy       REAL,
    ess_sell      REAL,
    q             REAL NOT NULL,
    horizon_hours REAL NOT NULL,
    sell_window_hours REAL,
    expected_hold_h   REAL,
    expected_buy_wait_h REAL,
    PRIMARY KEY (run_id, item_id)
) WITHOUT ROWID;
CREATE TABLE decisions (
    decided_at  INTEGER NOT NULL,
    run_id      INTEGER NOT NULL REFERENCES runs(run_id),
    item_id     INTEGER NOT NULL,
    action      TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
    buy         INTEGER NOT NULL,
    sell        INTEGER NOT NULL,
    qty         INTEGER NOT NULL,
    net_unit    REAL NOT NULL,
    offer_uuid  TEXT,
    decision_id TEXT
);
CREATE TABLE ge_offers (
    uuid              TEXT PRIMARY KEY,
    item_id           INTEGER NOT NULL,
    item_name         TEXT NOT NULL,
    is_buy            INTEGER NOT NULL,
    price             INTEGER NOT NULL,
    qty_filled        INTEGER NOT NULL,
    qty_total         INTEGER NOT NULL,
    slot              INTEGER,
    state             TEXT NOT NULL,
    completed_at_ms   INTEGER,
    posted_at_ms      INTEGER,
    imported_at       INTEGER NOT NULL,
    spent             INTEGER
) WITHOUT ROWID;
CREATE TABLE flip_overrides (
    uuid        TEXT PRIMARY KEY,
    override    TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at  INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE notified_fills (
    uuid          TEXT PRIMARY KEY,
    notified_at   INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE ge_offer_observations (
    event_id       TEXT PRIMARY KEY,
    offer_uuid     TEXT NOT NULL REFERENCES ge_offers(uuid),
    offer_seq      INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled     INTEGER NOT NULL CHECK (qty_filled >= 0),
    spent          INTEGER,
    state          TEXT NOT NULL,
    kind           TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal')),
    imported_at    INTEGER NOT NULL,
    UNIQUE (offer_uuid, offer_seq)
) WITHOUT ROWID;
CREATE INDEX ge_offer_observations_offer_time
    ON ge_offer_observations (offer_uuid, observed_at_ms, offer_seq);
`

// v6ProofOfConceptRows fills every one of the seven v6 tables, with nullable
// columns both left NULL and given values, so PersonalRowSnapshot has
// something to detect a change in. The values are arbitrary but
// self-consistent: every foreign key between runs, suggestions, decisions,
// ge_offers and ge_offer_observations resolves.
const v6ProofOfConceptRows = `
INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES
    (1750000000, 'abc123', 13, '{"available_gold": 5000000}'),
    (1750003600, 'def456', 14, '{"available_gold": 7500000}');
INSERT INTO suggestions (run_id, item_id, name, buy_price, sell_price, qty, net_unit,
    e_profit, p_buy, p_sell, p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, q,
    horizon_hours, sell_window_hours, expected_hold_h, expected_buy_wait_h) VALUES
    (1750000000, 561, 'Nature rune', 94, 99, 12000, 3.5, 42000.0, 0.81, 0.77,
        0.62, 0.58, 31.5, 28.25, 0.35, 4.0, 4.0, 1.25, 0.75),
    (1750003600, 565, 'Blood rune', 310, 322, 4000, 6.1, 24400.0, 0.7, 0.66,
        NULL, NULL, NULL, NULL, 0.4, 4.0, NULL, NULL, NULL);
INSERT INTO ge_offers (uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
    slot, state, completed_at_ms, posted_at_ms, imported_at, spent) VALUES
    ('offer-nature-buy', 561, 'Nature rune', 1, 94, 12000, 12000, 3, 'BOUGHT',
        1750001800000, 1750000100000, 1750002000, 1128000),
    ('offer-blood-open', 565, 'Blood rune', 1, 310, 0, 4000, NULL, 'BUYING',
        NULL, 1750003700000, 1750003800, NULL);
INSERT INTO ge_offer_observations (event_id, offer_uuid, offer_seq, observed_at_ms,
    qty_filled, spent, state, kind, imported_at) VALUES
    ('event-1', 'offer-nature-buy', 0, 1750000100000, 0, NULL, 'BUYING', 'posted', 1750002000),
    ('event-2', 'offer-nature-buy', 1, 1750001800000, 12000, 1128000, 'BOUGHT', 'terminal', 1750002000);
INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit,
    offer_uuid, decision_id) VALUES
    (1750000050000, 1750000000, 561, 'accept', 94, 99, 12000, 3.5, 'offer-nature-buy', '22222222-2222-4222-8222-222222222222'),
    (1750003650000, 1750003600, 565, 'skip', 310, 322, 4000, 6.1, NULL, NULL);
INSERT INTO flip_overrides (uuid, override, updated_at) VALUES
    ('offer-nature-buy', 'force_flip', 1750002100);
INSERT INTO notified_fills (uuid, notified_at) VALUES
    ('offer-nature-buy', 1750002200);
`

// V6PersonalTables are the seven tables that hold the operator's own trading
// record at schema version 6. A migration that touches any of their rows has
// damaged irreplaceable data.
var V6PersonalTables = []string{
	"runs",
	"suggestions",
	"decisions",
	"ge_offers",
	"ge_offer_observations",
	"flip_overrides",
	"notified_fills",
}

// SeedV6Journal writes a version-6 proof-of-concept journal.db at path,
// populated across all seven personal tables and WITHOUT the identity tables
// a v7 migration adds. It exists so a test can run the real binary against
// the database shape a real operator has, rather than against a fresh one.
func SeedV6Journal(t *testing.T, path string) {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path))
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open v6 journal.db %s: %v", path, err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatalf("set foreign_keys on v6 journal.db: %v", err)
	}
	if _, err := db.Exec(v6JournalSchema); err != nil {
		t.Fatalf("apply v6 schema: %v", err)
	}
	if _, err := db.Exec(v6ProofOfConceptRows); err != nil {
		t.Fatalf("seed v6 rows: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 6"); err != nil {
		t.Fatalf("stamp v6 user_version: %v", err)
	}
}

// SeedV7Journal writes the dependency-complete ownership-conversion source:
// the exact version-6 personal tables plus the version-7 Account identity
// foundation. The selected Account is pending on purpose; pending email
// verification is unrelated to owning the historical Portfolio.
func SeedV7Journal(t *testing.T, path string) {
	t.Helper()
	SeedV7JournalWithoutAccount(t, path)
	db := OpenJournalDBAsIs(t, path)
	if _, err := db.Exec(`
INSERT INTO users (user_id, email, email_key, display_name, status, role,
    email_verified_at_ms, created_at_ms, updated_at_ms)
VALUES (?, 'operator@example.com', 'operator@example.com', 'Operator',
    'pending', 'admin', NULL, 1749990000000, 1749990000000);
INSERT INTO password_credentials (user_id, password_hash, changed_at_ms)
VALUES (?, 'argon2id-redacted-fixture', 1749990000000);
INSERT INTO security_events (event_id, occurred_at_ms, actor_user_id,
    subject_user_id, event_type, outcome, request_id, metadata_json)
VALUES ('event-bootstrap', 1749990000000, ?, ?, 'bootstrap', 'success', NULL, '{}');
INSERT INTO bootstrap_state (singleton, completed_at_ms, initial_owner_id)
VALUES (1, 1749990000000, ?);
PRAGMA user_version = 7;`, V7OwnerID, V7OwnerID, V7OwnerID, V7OwnerID, V7OwnerID); err != nil {
		t.Fatalf("seed v7 identity rows: %v", err)
	}
}

// v7IdentitySchema is the Account identity foundation exactly as schema
// version 7 left it. Its twin is internal/journal's identitySchema, and the
// two are deliberately written independently -- a fixture that imported the
// product's own constant could not notice the product changing it.
//
// TestConvertedJournalIsAnOrdinaryOwnedJournal is what keeps the two honest:
// a conversion carries these tables through unchanged, so if this fixture
// has drifted from what the identity feature now writes, the converted
// journal stops matching a freshly created one and that test says so.
const v7IdentitySchema = `
CREATE TABLE users (
    user_id TEXT NOT NULL PRIMARY KEY,
    email TEXT NOT NULL,
    email_key TEXT NOT NULL UNIQUE,
    display_name TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending', 'active', 'deactivated', 'disabled')),
    role TEXT NOT NULL CHECK (role IN ('user', 'admin')),
    email_verified_at_ms INTEGER,
    created_at_ms INTEGER NOT NULL,
    updated_at_ms INTEGER NOT NULL
);
CREATE TABLE password_credentials (
    user_id TEXT NOT NULL PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    password_hash TEXT NOT NULL,
    changed_at_ms INTEGER NOT NULL
);
CREATE TABLE security_events (
    event_id TEXT NOT NULL PRIMARY KEY,
    occurred_at_ms INTEGER NOT NULL,
    actor_user_id TEXT REFERENCES users(user_id) ON DELETE SET NULL,
    subject_user_id TEXT REFERENCES users(user_id) ON DELETE SET NULL,
    event_type TEXT NOT NULL,
    outcome TEXT NOT NULL,
    request_id TEXT,
    metadata_json TEXT NOT NULL CHECK (json_valid(metadata_json))
);
CREATE INDEX security_events_time ON security_events (occurred_at_ms, event_id);
CREATE TABLE bootstrap_state (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    completed_at_ms INTEGER NOT NULL,
    initial_owner_id TEXT REFERENCES users(user_id) ON DELETE SET NULL
);`

// V7IdentityTables are the four Account identity tables schema version 7
// added, in the order a writer has to fill them: every one after the first
// references `users`.
var V7IdentityTables = []string{
	"users",
	"password_credentials",
	"security_events",
	"bootstrap_state",
}

// SeedV7JournalWithAccount writes the same conversion source SeedV7Journal
// does, except that its Account is transplanted from identitySource -- a
// journal some other writer produced -- rather than hand-written here.
//
// It exists for the one question a hand-written fixture cannot answer. The
// Account identity feature and the ownership conversion were built
// separately: one writes the identity tables, the other reads them, carries
// them through unchanged, and hands the result to every ordinary command.
// A fixture that spells the identity rows itself tests the conversion
// against the harness's belief about identity, which is exactly the belief
// an integration gate is supposed to stop trusting. Passing a journal that
// `flip accounts bootstrap` actually created makes the real Account -- its
// generated identifier, its Argon2id credential, its security event, its
// bootstrap marker -- the thing that has to survive.
//
// The transplant is by column name against the source's own column list, so
// a column the identity feature adds arrives here automatically; if the two
// schemas have diverged in a way that makes the copy impossible, the insert
// fails and names the column rather than quietly seeding less.
//
// Returns the transplanted Account's id, for passing to --user.
func SeedV7JournalWithAccount(t *testing.T, path string, identitySource *sql.DB) string {
	t.Helper()
	SeedV7JournalWithoutAccount(t, path)
	target := OpenJournalDBAsIs(t, path)
	if _, err := target.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatalf("enable foreign keys on the transplant target: %v", err)
	}
	for _, table := range V7IdentityTables {
		columns := tableColumns(t, identitySource, table)
		quoted := make([]string, len(columns))
		marks := make([]string, len(columns))
		for i, c := range columns {
			quoted[i] = `"` + strings.ReplaceAll(c, `"`, `""`) + `"`
			marks[i] = "?"
		}
		rows, err := identitySource.Query(
			`SELECT ` + strings.Join(quoted, ", ") + ` FROM "` + table + `"`)
		if err != nil {
			t.Fatalf("read %s from the identity source: %v", table, err)
		}
		var batch [][]any
		for rows.Next() {
			values := make([]any, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				t.Fatalf("scan %s from the identity source: %v", table, err)
			}
			batch = append(batch, values)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatalf("iterate %s from the identity source: %v", table, err)
		}
		rows.Close()
		if table == "users" && len(batch) != 1 {
			t.Fatalf("identity source holds %d Accounts, want exactly the one bootstrap creates", len(batch))
		}
		insert := `INSERT INTO "` + table + `" (` + strings.Join(quoted, ", ") +
			`) VALUES (` + strings.Join(marks, ", ") + `)`
		for _, values := range batch {
			if _, err := target.Exec(insert, values...); err != nil {
				t.Fatalf("transplant %s row into the version-7 source: %v", table, err)
			}
		}
	}
	var userID string
	if err := target.QueryRow(`SELECT user_id FROM users`).Scan(&userID); err != nil {
		t.Fatalf("read the transplanted Account id: %v", err)
	}
	if _, err := target.Exec("PRAGMA user_version = 7"); err != nil {
		t.Fatalf("stamp v7 user_version: %v", err)
	}
	return userID
}

// SeedV7JournalWithoutAccount writes the version-6 personal tables plus the
// version-7 identity TABLES with no rows in them, for a caller that supplies
// its own Account (SeedV7JournalWithAccount) or is testing what happens when
// the selected one is absent.
func SeedV7JournalWithoutAccount(t *testing.T, path string) {
	t.Helper()
	SeedV6Journal(t, path)
	db := OpenJournalDBAsIs(t, path)
	if _, err := db.Exec(v7IdentitySchema); err != nil {
		t.Fatalf("apply v7 identity schema: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 7"); err != nil {
		t.Fatalf("stamp v7 user_version: %v", err)
	}
}

// OpenJournalDBAsIs opens journal.db at path for reading WITHOUT applying any
// schema or stamping any version -- the read-only counterpart to
// OpenJournalDB, for asserting on what the binary under test left behind
// rather than on what the harness itself would have created.
func OpenJournalDBAsIs(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open journal.db %s: %v", path, err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// PersonalRowSnapshot renders every row of tables using SQLite's own quote()
// representation, which preserves NULL, integer, real, text and blob identity
// without converting any value through a Go type on the way to the
// comparison. Two snapshots comparing equal means the bytes are unchanged.
func PersonalRowSnapshot(t *testing.T, db *sql.DB, tables []string) string {
	t.Helper()
	var out strings.Builder
	for _, table := range tables {
		columns := tableColumns(t, db, table)
		quoted := make([]string, len(columns))
		for i, c := range columns {
			quoted[i] = fmt.Sprintf("quote(%q)", c)
		}
		query := fmt.Sprintf("SELECT %s FROM %q", strings.Join(quoted, `||'|'||`), table)
		rows, err := db.Query(query)
		if err != nil {
			t.Fatalf("snapshot %s: %v", table, err)
		}
		var lines []string
		for rows.Next() {
			var line sql.NullString
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatalf("scan %s snapshot: %v", table, err)
			}
			lines = append(lines, line.String)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatalf("iterate %s snapshot: %v", table, err)
		}
		rows.Close()
		// Sorted in Go rather than by SQL: a table without a stable single
		// sort column would otherwise make an unchanged database look changed.
		sort.Strings(lines)
		fmt.Fprintf(&out, "== %s (%d rows)\n", table, len(lines))
		for _, line := range lines {
			out.WriteString(line)
			out.WriteString("\n")
		}
	}
	return out.String()
}

func tableColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		t.Fatalf("inspect %s columns: %v", table, err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan %s column: %v", table, err)
		}
		columns = append(columns, name)
	}
	if len(columns) == 0 {
		t.Fatalf("table %s has no columns (does it exist?)", table)
	}
	return columns
}
