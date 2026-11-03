package harness

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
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
// The harness keeps no copy of internal/journal's schema. This is a separate
// module that must exercise the real binary and never link the package (see
// AGENTS.md), so it builds a journal by executing the checked-in golden file
// internal/journal/testdata/schema_v{N}.sql -- the executable dump of a fresh
// journal that internal/journal's own test pins to the real schema. A schema
// change therefore reaches every e2e journal with no edit here.
//
// The schema is Account-owned: seeded rows therefore need an owner -- see
// DefaultOwnerID and ensureDefaultOwner. This helper seeds only the current
// schema.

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
	SeedCharacterRows(t, db, DefaultOwnerID)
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

// Recommendation is one journal.db `recommendations` row.
//
// RecommendationID and CreatedAtMs are separate on purpose, and both are required:
// identity is a database-allocated integer with no time meaning, and the
// Recommendation's event time is its own column. A fixture that let one stand in for
// the other could not tell a regression apart from a passing test.
type Recommendation struct {
	// Owner is the Account this Recommendation belongs to; empty means DefaultOwnerID.
	Owner            string
	RecommendationID int64
	CreatedAtMs      int64
	// ScoreGeneratedAtMs is the Recommendation's separate, nullable score-generation
	// time; nil means NULL (unknown), matching an ordinary CLI Recommendation.
	ScoreGeneratedAtMs *int64
	// Source is 'import', 'cli' or 'recommendation'; empty means 'cli'.
	Source     string
	GitSHA     string
	Semantics  int
	ConfigJSON map[string]any // marshaled with sort_keys equivalent (Go maps marshal keys sorted)
	// RequestKey, RequestHash, ResponseJSON and PreferencesVersion are the
	// columns only a Recommendation served by POST /api/recommendations
	// fills; nil leaves them NULL, as every other source does.
	RequestKey         *string
	RequestHash        *string
	ResponseJSON       *string
	PreferencesVersion *int64
}

// Suggestion is one journal.db `suggestions` row. Pointer fields are the
// nullable columns (p_buy_lcb, p_sell_lcb, ess_buy, ess_sell,
// sell_window_hours, expected_hold_h, expected_buy_wait_h).
type Suggestion struct {
	// Owner is the Account this suggestion belongs to; empty means
	// DefaultOwnerID. It must match its Recommendation's owner -- the composite
	// foreign key refuses anything else, which is the point.
	Owner            string
	RecommendationID int64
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
	// Origin is "posted", "adopted" or "imported"; empty means imported, the
	// schema default. An adopted Offer is seeded first seen open and unfilled.
	Origin string
	// DuplicateOf, when set, seeds the Offer as a paired duplicate of that
	// UUID, which must already be seeded.
	DuplicateOf string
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
	// DeviceID is the Linked device that observed it; empty is imported,
	// null-device evidence. A named device is created if absent.
	DeviceID string
	// UnresolvedReason, when set, retains the row as untrusted evidence.
	UnresolvedReason string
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

// OpenJournalDB opens (creating if absent) a journal.db at path with
// foreign_keys ON (internal/journal sets this on every connect since SQLite
// defaults it OFF). A journal with no schema yet is built by executing the
// golden file and stamping the version in its header.
//
// This helper is routinely called mid-test against a journal.db a running
// server already owns and has already created or upgraded, so it never
// touches an existing schema: it only requires that the stamped version is
// the golden file's, and fails loudly on a mismatch -- which means the binary
// under test is not the one this checkout builds.
func OpenJournalDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path))
	db, err := sql.Open("sqlite", path+"?_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open journal.db %s: %v", path, err)
	}
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatalf("set foreign_keys on journal.db: %v", err)
	}
	golden := loadJournalGolden(t)
	// A journal that already has a schema -- the usual mid-test call, against a
	// file a running server is writing -- is only read, never write-locked.
	var storedNow, objectsNow int
	if err := db.QueryRow("PRAGMA user_version").Scan(&storedNow); err != nil {
		t.Fatalf("read user_version on journal.db: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'`).Scan(&objectsNow); err != nil {
		t.Fatalf("inspect journal.db schema: %v", err)
	}
	if objectsNow > 0 || storedNow != 0 {
		if storedNow != golden.version {
			t.Fatalf("journal.db at %s is at user_version %d but the golden schema in %s is version %d: "+
				"the binary under test does not match this checkout", path, storedNow, journalGoldenGlob, golden.version)
		}
		return db
	}
	// Empty: decide that again and create the schema in ONE immediate
	// transaction, because a server may be lazily initializing the same file
	// and the golden SQL deliberately has no IF NOT EXISTS.
	// WAL is a journal-mode change that needs its own lock and cannot happen
	// inside a transaction, so it is set only here, where a schema is created.
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatalf("set WAL on journal.db: %v", err)
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("journal.db connection: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("begin on journal.db: %v", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	var stored, objects int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&stored); err != nil {
		t.Fatalf("read user_version on journal.db: %v", err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'`).Scan(&objects); err != nil {
		t.Fatalf("inspect journal.db schema: %v", err)
	}
	if stored == 0 && objects == 0 {
		if _, err := conn.ExecContext(ctx, golden.sql); err != nil {
			t.Fatalf("apply journal golden schema: %v", err)
		}
		if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", golden.version)); err != nil {
			t.Fatalf("set user_version on journal.db: %v", err)
		}
	} else if stored != golden.version {
		t.Fatalf("journal.db at %s is at user_version %d but the golden schema in %s is version %d: "+
			"the binary under test does not match this checkout", path, stored, journalGoldenGlob, golden.version)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatalf("commit journal.db schema: %v", err)
	}
	committed = true
	return db
}

// OpenJournalDBAtVersion builds a journal.db at path from the golden schema
// dump of an OLDER version and stamps that version, for tests that hand the
// binary a journal it must upgrade. It refuses an existing schema. Caller
// must Close it.
func OpenJournalDBAtVersion(t *testing.T, path string, version int) *sql.DB {
	t.Helper()
	mustMkdirAll(t, filepath.Dir(path))
	root, err := findRepoRoot()
	if err != nil {
		t.Fatalf("locate repo root for the journal golden schema: %v", err)
	}
	golden := filepath.Join(root, "internal", "journal", "testdata", fmt.Sprintf("schema_v%d.sql", version))
	raw, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden schema for version %d: %v", version, err)
	}
	if m := journalGoldenHeader.FindSubmatch(raw); m == nil || string(m[1]) != strconv.Itoa(version) {
		t.Fatalf("%s does not declare `-- version: %d`", golden, version)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open journal.db %s: %v", path, err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatalf("set WAL on journal.db: %v", err)
	}
	if _, err := db.Exec(string(raw)); err != nil {
		t.Fatalf("apply v%d golden schema: %v", version, err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		t.Fatalf("stamp v%d: %v", version, err)
	}
	return db
}

// journalGoldenGlob locates internal/journal's golden schema dumps from the
// repo root.
const journalGoldenGlob = "internal/journal/testdata/schema_v*.sql"

var journalGoldenHeader = regexp.MustCompile(`\A-- version: (\d+)\n`)

type journalGolden struct {
	version int
	sql     string
	err     error
}

// journalGoldenOnce loads the golden dump once per process: OpenJournalDB is
// called many times per test.
var journalGoldenOnce = sync.OnceValue(readJournalGolden)

// loadJournalGolden returns the newest golden schema dump's declared version
// and its SQL. Older dumps sit beside it for internal/journal's upgrade test;
// "newest" is by the number in the file name, which that package's own test
// requires to equal the header and SchemaVersion.
func loadJournalGolden(t *testing.T) journalGolden {
	t.Helper()
	g := journalGoldenOnce()
	if g.err != nil {
		t.Fatalf("journal golden schema: %v", g.err)
	}
	return g
}

func readJournalGolden() journalGolden {
	root, err := findRepoRoot()
	if err != nil {
		return journalGolden{err: fmt.Errorf("locate repo root: %w", err)}
	}
	files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(journalGoldenGlob)))
	if err != nil || len(files) == 0 {
		return journalGolden{err: fmt.Errorf("none matching %s under %s (%v)", journalGoldenGlob, root, err)}
	}
	best, bestVersion := "", -1
	for _, f := range files {
		var v int
		if _, err := fmt.Sscanf(filepath.Base(f), "schema_v%d.sql", &v); err == nil && v > bestVersion {
			best, bestVersion = f, v
		}
	}
	raw, err := os.ReadFile(best)
	if err != nil {
		return journalGolden{err: err}
	}
	m := journalGoldenHeader.FindSubmatch(raw)
	if m == nil {
		return journalGolden{err: fmt.Errorf("%s has no `-- version: N` header", best)}
	}
	version, _ := strconv.Atoi(string(m[1]))
	return journalGolden{version: version, sql: string(raw)}
}

// SeedRecommendations opens (or creates) journal.db at the workdir's default path and
// inserts Recommendation rows, ON CONFLICT(recommendation_id) DO NOTHING.
func (w *Workdir) SeedRecommendations(t *testing.T, recommendations []Recommendation) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	SeedRecommendationsRows(t, db, recommendations)
}

func SeedRecommendationsRows(t *testing.T, db *sql.DB, recommendations []Recommendation) {
	t.Helper()
	ensureDefaultOwner(t, db)
	stmt, err := db.Prepare(`INSERT INTO recommendations
		(recommendation_id, user_id, character_id, created_at_ms, score_generated_at_ms, source, git_sha, semantics, config_json,
		 request_key, request_hash, response_json, preferences_version)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(recommendation_id) DO NOTHING`)
	if err != nil {
		t.Fatalf("prepare recommendations insert: %v", err)
	}
	defer stmt.Close()
	for _, r := range recommendations {
		if r.CreatedAtMs <= 0 {
			t.Fatalf("seed Recommendation %+v: CreatedAtMs is required -- a Recommendation id is not a timestamp", r)
		}
		cfgJSON, err := json.Marshal(r.ConfigJSON)
		if err != nil {
			t.Fatalf("marshal Recommendation config_json: %v", err)
		}
		source := r.Source
		if source == "" {
			source = "cli"
		}
		owner := ownerOr(r.Owner)
		SeedAccountRow(t, db, owner)
		SeedCharacterRows(t, db, owner)
		if _, err := stmt.Exec(
			r.RecommendationID, owner, CharacterOf(owner), r.CreatedAtMs, r.ScoreGeneratedAtMs, source, r.GitSHA, r.Semantics, string(cfgJSON),
			r.RequestKey, r.RequestHash, r.ResponseJSON, r.PreferencesVersion,
		); err != nil {
			t.Fatalf("insert Recommendation %+v: %v", r, err)
		}
	}
}

// SeedSuggestions opens (or creates) journal.db at the workdir's default
// path and inserts suggestion rows via INSERT OR REPLACE (matching
// Journal.insert_suggestions). The referenced recommendation_id rows must already
// exist (foreign_keys = ON) -- seed Recommendations first.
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
		(user_id, character_id, recommendation_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
		 p_buy, p_sell, p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, q,
		 horizon_hours, sell_window_hours, expected_hold_h, expected_buy_wait_h)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare suggestions insert: %v", err)
	}
	defer stmt.Close()
	for _, s := range suggestions {
		owner := ownerOr(s.Owner)
		if _, err := stmt.Exec(
			owner, CharacterOf(owner), s.RecommendationID, s.ItemID, s.Name, s.BuyPrice, s.SellPrice, s.Qty, s.NetUnit, s.EProfit,
			s.PBuy, s.PSell, s.PBuyLCB, s.PSellLCB, s.EssBuy, s.EssSell, s.Q,
			s.HorizonHours, s.SellWindowHours, s.ExpectedHoldH, s.ExpectedBuyWaitH,
		); err != nil {
			t.Fatalf("insert suggestion %+v: %v", s, err)
		}
	}
}

// Decision is one journal.db `decisions` row: one operator choice on one
// saved Suggestion. DecisionID is the Account-scoped idempotent identity
// and is required, as the schema requires it.
type Decision struct {
	// Owner is the Account this Decision belongs to; empty means
	// DefaultOwnerID. It must own RecommendationID.
	Owner            string
	DecidedAtMs      int64
	RecommendationID int64
	ItemID           int
	Action           string // "accept" or "skip"
	Buy, Sell, Qty   int64
	NetUnit          float64
	OfferUUID        *string
	DecisionID       string
}

// SeedDecisions opens journal.db and inserts decisions rows. Their
// Recommendations (and any named Offer) must already be seeded.
func (w *Workdir) SeedDecisions(t *testing.T, decisions []Decision) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	ensureDefaultOwner(t, db)
	stmt, err := db.Prepare(`INSERT INTO decisions
		(user_id, character_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare decisions insert: %v", err)
	}
	defer stmt.Close()
	for _, d := range decisions {
		owner := ownerOr(d.Owner)
		if _, err := stmt.Exec(
			owner, CharacterOf(owner), d.DecidedAtMs, d.RecommendationID, d.ItemID, d.Action, d.Buy, d.Sell, d.Qty, d.NetUnit,
			d.OfferUUID, d.DecisionID,
		); err != nil {
			t.Fatalf("insert decision %+v: %v", d, err)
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
		(user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, slot,
		 state, completed_at_ms, posted_at_ms, imported_at_ms, spent, origin, pairing, duplicate_of,
		 first_state, first_qty_filled)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare ge_offers insert: %v", err)
	}
	defer stmt.Close()
	for _, o := range offers {
		owner := ownerOr(o.Owner)
		SeedAccountRow(t, db, owner)
		SeedCharacterRows(t, db, owner)
		isBuy := 0
		if o.IsBuy {
			isBuy = 1
		}
		origin := o.Origin
		if origin == "" {
			origin = "imported"
		}
		var firstState, firstQty any
		if origin == "adopted" {
			firstState, firstQty = "SELLING", 0
			if o.IsBuy {
				firstState = "BUYING"
			}
		}
		pairing := "none"
		var duplicateOf any
		if o.DuplicateOf != "" {
			pairing, duplicateOf = "paired", o.DuplicateOf
		}
		if _, err := stmt.Exec(
			owner, CharacterOf(owner), o.UUID, o.ItemID, o.ItemName, isBuy, o.Price, o.QtyFilled, o.QtyTotal, o.Slot,
			o.State, o.CompletedAtMs, o.PostedAtMs, o.ImportedAtMs, o.Spent, origin, pairing, duplicateOf,
			firstState, firstQty,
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
		(user_id, character_id, event_id, device_id, offer_uuid, offer_seq, observed_at_ms, qty_filled, spent, state, kind,
		 unresolved_reason, received_at_ms)
		VALUES (?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?)`)
	if err != nil {
		t.Fatalf("prepare ge_offer_observations insert: %v", err)
	}
	defer stmt.Close()
	for _, observation := range observations {
		if observation.DeviceID != "" {
			if _, err := db.Exec(`INSERT OR IGNORE INTO plugin_devices (device_id, user_id, name, created_at_ms)
				VALUES (?, ?, ?, 1)`, observation.DeviceID, DefaultOwnerID, observation.DeviceID); err != nil {
				t.Fatalf("insert plugin_device %s: %v", observation.DeviceID, err)
			}
		}
		if _, err := stmt.Exec(
			DefaultOwnerID, CharacterOf(DefaultOwnerID), observation.EventID, observation.DeviceID, observation.OfferUUID, observation.OfferSeq,
			observation.ObservedAtMs, observation.QtyFilled, observation.Spent,
			observation.State, observation.Kind, observation.UnresolvedReason, observation.ReceivedAtMs,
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
	stmt, err := db.Prepare(`INSERT OR REPLACE INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms)
		VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		t.Fatalf("prepare flip_overrides insert: %v", err)
	}
	defer stmt.Close()
	for _, o := range overrides {
		if o.Override != "not_flip" && o.Override != "force_flip" {
			t.Fatalf("invalid override value %q (must be not_flip or force_flip)", o.Override)
		}
		owner := ownerOr(o.Owner)
		if _, err := stmt.Exec(owner, CharacterOf(owner), o.UUID, o.Override, o.UpdatedAt); err != nil {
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

// User is one journal.db `users` row, seeded directly at the DB level so
// CLI tests over `flip accounts list` exercise the read path independent
// of any write path.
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

// Preferences is one `user_preferences` row. The JSON members
// are written verbatim, so a test can also seed what the binary would refuse
// to read.
type Preferences struct {
	UserID                string
	Version               int64
	DefaultHorizonMinutes int
	Members               bool
	BlacklistIDsJSON      string
	MinProfitPerSlot      int64
	MinNetMargin          float64
	DisplayJSON           string
	NotificationsJSON     string
	UpdatedAtMs           int64
}

// SeedPreferences inserts `user_preferences` rows directly. Every Account the
// binary creates gets one in the same transaction; an Account seeded through
// SeedUsers does not, so a test that reads preferences seeds the row it
// implies here.
func (w *Workdir) SeedPreferences(t *testing.T, rows []Preferences) {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	for _, p := range rows {
		members := 0
		if p.Members {
			members = 1
		}
		if _, err := db.Exec(`INSERT INTO user_preferences
			(user_id, version, default_horizon_minutes, members, blacklist_ids_json,
			 min_profit_per_slot, min_net_margin, display_json, notifications_json, updated_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			p.UserID, p.Version, p.DefaultHorizonMinutes, members, p.BlacklistIDsJSON,
			p.MinProfitPerSlot, p.MinNetMargin, p.DisplayJSON, p.NotificationsJSON, p.UpdatedAtMs,
		); err != nil {
			t.Fatalf("insert user_preferences for %s: %v", p.UserID, err)
		}
	}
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
