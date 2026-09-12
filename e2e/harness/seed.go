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
// A hand-kept replica of internal/journal's `schema` const (journal.go),
// including WITHOUT ROWID and the matching PRAGMA user_version. It is a
// replica and not an import because this is a separate module that must
// exercise the real binary, never link the package (see CLAUDE.md). That
// makes it drift-prone, so every table in `schema` must appear below and
// journalSchemaVersion must equal journal.SchemaVersion; OpenJournalDB
// fails loudly rather than silently when it detects the two have diverged. v2 added ge_offers.spent (nullable); v3 added the
// decisions table (operator accept/skip choices, foreign-keyed to runs); v4
// added suggestions.expected_buy_wait_h (nullable, the predicted buy-leg
// time -- the twin of expected_hold_h); v5 added decisions.decision_id
// (nullable, the caller-supplied idempotency key -- see
// InsertDecisionRecorded); v6 added ge_offer_observations and its per-offer
// reconstruction index; v7 added the identity/bootstrap tables (users,
// password_credentials, security_events, bootstrap_state -- see
// plans/userlogin/contracts/schema.md step 01). See internal/journal's
// migrate() doc comment and package doc comment for what each is. Migrated
// columns appear inline here: this seeds an already-current database, so it
// never runs the gated ALTER path the real journal takes to reach the same
// shape. This helper is current-schema only; genuine pre-current fixtures
// for migration testing live in internal/journal/journal_test.go, built
// independently so that test isn't tautological.

const journalSchema = `
CREATE TABLE IF NOT EXISTS runs (
    run_id      INTEGER PRIMARY KEY,
    git_sha     TEXT NOT NULL,
    semantics   INTEGER NOT NULL,
    config_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS suggestions (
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

CREATE TABLE IF NOT EXISTS decisions (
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

CREATE TABLE IF NOT EXISTS ge_offers (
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

CREATE TABLE IF NOT EXISTS ge_offer_observations (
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

CREATE INDEX IF NOT EXISTS ge_offer_observations_offer_time
    ON ge_offer_observations (offer_uuid, observed_at_ms, offer_seq);

CREATE TABLE IF NOT EXISTS notified_fills (
    uuid          TEXT PRIMARY KEY,
    notified_at   INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS flip_overrides (
    uuid        TEXT PRIMARY KEY,
    override    TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at  INTEGER NOT NULL
) WITHOUT ROWID;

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

// Run is one journal.db `runs` row.
type Run struct {
	RunID      int64
	GitSHA     string
	Semantics  int
	ConfigJSON map[string]any // marshaled with sort_keys equivalent (Go maps marshal keys sorted)
}

// Suggestion is one journal.db `suggestions` row. Pointer fields are the
// nullable columns (p_buy_lcb, p_sell_lcb, ess_buy, ess_sell,
// sell_window_hours, expected_hold_h, expected_buy_wait_h).
type Suggestion struct {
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
	ImportedAt    int64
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
	ImportedAt   int64
}

// FlipOverride is one journal.db `flip_overrides` row.
type FlipOverride struct {
	UUID      string
	Override  string // "not_flip" | "force_flip"
	UpdatedAt int64
}

// journalSchemaVersion is journal.SchemaVersion, replicated. Bumping the
// real one without bumping this is the drift OpenJournalDB refuses.
const journalSchemaVersion = 7

// OpenJournalDB opens (creating if absent) a journal.db at path with
// internal/journal's schema applied, foreign_keys ON (internal/journal sets this on
// every connect since SQLite defaults it OFF), and user_version stamped to
// journalSchemaVersion. Caller must Close it.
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
	if stored > journalSchemaVersion {
		t.Fatalf("journal.db at %s is at user_version %d, ahead of e2e/harness's replica (%d): "+
			"internal/journal.SchemaVersion was bumped without updating journalSchema and "+
			"journalSchemaVersion in e2e/harness/seed.go", path, stored, journalSchemaVersion)
	}
	if stored < journalSchemaVersion {
		if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", journalSchemaVersion)); err != nil {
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
	stmt, err := db.Prepare(`INSERT INTO runs (run_id, git_sha, semantics, config_json)
		VALUES (?, ?, ?, ?) ON CONFLICT(run_id) DO NOTHING`)
	if err != nil {
		t.Fatalf("prepare runs insert: %v", err)
	}
	defer stmt.Close()
	for _, r := range runs {
		cfgJSON, err := json.Marshal(r.ConfigJSON)
		if err != nil {
			t.Fatalf("marshal run config_json: %v", err)
		}
		if _, err := stmt.Exec(r.RunID, r.GitSHA, r.Semantics, string(cfgJSON)); err != nil {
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
	stmt, err := db.Prepare(`INSERT OR REPLACE INTO suggestions
		(run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
		 p_buy, p_sell, p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, q,
		 horizon_hours, sell_window_hours, expected_hold_h, expected_buy_wait_h)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare suggestions insert: %v", err)
	}
	defer stmt.Close()
	for _, s := range suggestions {
		if _, err := stmt.Exec(
			s.RunID, s.ItemID, s.Name, s.BuyPrice, s.SellPrice, s.Qty, s.NetUnit, s.EProfit,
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
	stmt, err := db.Prepare(`INSERT OR REPLACE INTO ge_offers
		(uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, slot,
		 state, completed_at_ms, posted_at_ms, imported_at, spent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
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
			o.UUID, o.ItemID, o.ItemName, isBuy, o.Price, o.QtyFilled, o.QtyTotal, o.Slot,
			o.State, o.CompletedAtMs, o.PostedAtMs, o.ImportedAt, o.Spent,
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
	stmt, err := db.Prepare(`INSERT INTO ge_offer_observations
		(event_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind, imported_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare ge_offer_observations insert: %v", err)
	}
	defer stmt.Close()
	for _, observation := range observations {
		if _, err := stmt.Exec(
			observation.EventID, observation.OfferUUID, observation.OfferSeq,
			observation.ObservedAtMs, observation.QtyFilled, observation.Spent,
			observation.State, observation.Kind, observation.ImportedAt,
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
	stmt, err := db.Prepare(`INSERT OR REPLACE INTO flip_overrides (uuid, override, updated_at)
		VALUES (?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare flip_overrides insert: %v", err)
	}
	defer stmt.Close()
	for _, o := range overrides {
		if o.Override != "not_flip" && o.Override != "force_flip" {
			t.Fatalf("invalid override value %q (must be not_flip or force_flip)", o.Override)
		}
		if _, err := stmt.Exec(o.UUID, o.Override, o.UpdatedAt); err != nil {
			t.Fatalf("insert flip_override %+v: %v", o, err)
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
