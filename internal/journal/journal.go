// Package journal owns the irreplaceable operator record: data/journal.db.
//
// This is the counterpart to internal/store's re-derivable market cache, and
// the two packages exist to enforce opposite durability guarantees. Nothing
// in market.db has an author — every row can be re-fetched from the wiki API
// given enough time, so that package is free to derive coverage on the fly
// and never worries about losing a row. journal.db is the opposite: every
// row here is a record of something this program itself did or observed —
// a `flip run` invocation and the shortlist it produced, an imported GE
// offer, an operator's manual reclassification of a trade — and none of it
// can be reconstructed once lost. That distinction, not file layout, is why
// runs/suggestions/ge_offers/flip_overrides live together in one file that
// is never the target of a "just delete and rebuild" operation.
//
// Two tables carry the run/shortlist record: `runs` (one row per `flip run`
// invocation, keyed by its unix-timestamp run ID, carrying the git SHA, a
// semantics version, and the full resolved operator config as JSON) and
// `suggestions` (that run's shortlist, foreign-keyed to runs.run_id).
// Calibration queries must slice by runs.semantics, never by comparing run
// timestamps against git history, so that suggestion rows whose column
// *meaning* changed across a rewrite are never blended with newer ones.
// `ge_offers`/`ge_offer_observations`/`flip_overrides` (the imported current
// GE offer state, the append-only history of what RuneLite observed, and the
// operator's manual flip/not-flip reclassifications) live in this same file
// for the same reason: they are operator-observed facts, not re-derivable
// cache.
//
// `decisions` (v3) is the operator's own half of the record: one row per
// accept/skip choice the RuneLite plugin's panel produced, foreign-keyed to
// runs.run_id like suggestions, plus the buy/sell/qty/net_unit numbers that
// were actually on screen at the moment of the choice -- not re-derived
// from suggestions afterward, because the operator's gold/skip state means
// a live GET /api/recommendations response can size the same item
// differently than what `suggestions` journaled for that run_id (see
// journalScoreRun's own doc comment in internal/tradelog/web/shortlist.go
// for why suggestions journals the SCORE, not any one caller's SIZE).
// offer_uuid starts NULL and is filled in later by
// BackfillDecisionOfferUUID once the accepted offer reaches a GE slot and
// is pushed to POST /api/offers -- see that function's doc comment for the
// exact match rule. A decisions row naming a run_id this database never
// gained is refused the same way an orphan suggestions row is (see the FK
// invariant below); InsertDecision's own doc comment explains the bounded
// wait that exists because the row it's waiting on can genuinely still be
// in flight when the decision arrives.
//
// A handful of invariants matter enough to restate here, because getting
// any one of them wrong corrupts the record silently rather than loudly:
//
//   - runs rows are inserted with "ON CONFLICT(run_id) DO NOTHING" — a
//     second `flip run` landing in the same wall-clock second as an earlier
//     one reuses the existing row rather than erroring or silently
//     overwriting a possibly-different config/semantics under the same ID.
//   - Foreign keys must actually be enforced on every connection this
//     package opens. SQLite defaults PRAGMA foreign_keys to OFF, and it is a
//     per-connection setting, not a per-database one — a suggestions (or
//     decisions) row naming a run_id that doesn't exist in runs must be
//     rejected, not silently accepted as an orphan with no config, no git
//     SHA, and no semantics to grade it under.
//   - The deliberate secondary indexes are
//     ge_offer_observations(offer_uuid, observed_at_ms, offer_seq), for
//     reconstructing one offer in client-observation order, and
//     security_events(occurred_at_ms, event_id), for chronological security
//     audit traversal. The other tables remain small or already cluster their
//     reads by a primary key.
//   - Migrations are additive ALTER TABLE ... ADD COLUMN at connect,
//     guarded by PRAGMA user_version: an old binary opening a journal.db
//     written by a newer one (a downgrade) must fail loudly with
//     ErrSchemaTooNew, rather than silently reading a partial or
//     misinterpreted view of a schema it doesn't fully understand.
package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// SchemaVersion is bumped whenever this package adds a migration. PRAGMA
// user_version on the database file is set to this value after every
// connect. If the file's stored version is ever higher than SchemaVersion,
// this code is older than the database it is opening (a downgrade) and
// Open returns ErrSchemaTooNew rather than proceeding.
//
// v2 added ge_offers.spent (nullable) -- see migrate()'s v1->v2 step.
// v3 added the decisions table (see the package doc comment and
// InsertDecision) -- purely a new CREATE TABLE, so unlike v2 it needs no
// gated ALTER TABLE step in migrate(): `schema` below applies
// unconditionally, via CREATE TABLE IF NOT EXISTS, on every Open call
// regardless of the database's prior stored version, so a v1 or v2 database
// picks up `decisions` for free the same way a brand-new database does.
// SchemaVersion is still bumped to 3 so PRAGMA user_version stamps it and an
// old binary that doesn't know about `decisions` refuses to open a v3
// database (SchemaVersionError) instead of silently running against a
// schema it can't fully interpret.
// v4 added suggestions.expected_buy_wait_h (nullable) -- see migrate()'s
// v3->v4 step.
// v5 added decisions.decision_id (nullable) -- see migrate()'s v4->v5 step.
// v6 added ge_offer_observations and its reconstruction index -- see
// migrate()'s v5->v6 step.
// v7 added the identity/bootstrap tables (users, password_credentials,
// security_events, bootstrap_state) -- see identitySchema and migrate()'s
// v6->v7 step. All seven v6 tables above keep their exact v6 shape; v7 adds
// new tables only, in preparation for the account-scoped ownership columns
// a later migration adds to them (see plans/userlogin/contracts/schema.md
// step 02). internal/auth owns the password-hashing and identity-typing
// code that operates on these tables' values; internal/accounts owns the
// transactional write paths against them (today, the controlled bootstrap
// of the first administrator).
const SchemaVersion = 7

const schema = `
CREATE TABLE IF NOT EXISTS runs (
    run_id      INTEGER PRIMARY KEY,   -- unix ts of the run
    git_sha     TEXT NOT NULL,
    semantics   INTEGER NOT NULL,      -- see plans/done/2026_08_08-rewrite.md Definitions
    config_json TEXT NOT NULL          -- full resolved operator config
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
    p_buy         REAL NOT NULL,        -- point estimate
    p_sell        REAL NOT NULL,        -- point estimate
    p_buy_lcb     REAL,
    p_sell_lcb    REAL,
    ess_buy       REAL,
    ess_sell      REAL,
    q             REAL NOT NULL,
    horizon_hours REAL NOT NULL,
    sell_window_hours REAL,
    expected_hold_h   REAL,
    PRIMARY KEY (run_id, item_id)
) WITHOUT ROWID;

-- Added in v3 (see SchemaVersion). One row per operator accept/skip choice
-- (see the package doc comment and InsertDecision). Deliberately NOT
-- WITHOUT ROWID, unlike suggestions/ge_offers/flip_overrides above/below:
-- those all have a natural covering key (run_id+item_id, uuid), but a
-- decision has none -- the same item can legitimately be skipped more than
-- once across responses within one run_id, or skipped and later accepted --
-- so this table relies on its ordinary rowid, which
-- BackfillDecisionOfferUUID's subquery uses to pick exactly one row.
CREATE TABLE IF NOT EXISTS decisions (
    decided_at  INTEGER NOT NULL,   -- unix ms
    run_id      INTEGER NOT NULL REFERENCES runs(run_id),
    item_id     INTEGER NOT NULL,
    action      TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
    buy         INTEGER NOT NULL,   -- on-screen numbers at the moment of the choice
    sell        INTEGER NOT NULL,
    qty         INTEGER NOT NULL,
    net_unit    REAL NOT NULL,
    offer_uuid  TEXT                -- filled in later; see BackfillDecisionOfferUUID
);

-- This is the v1 (baseline) shape deliberately, not v2: ge_offers.spent is
-- added by migrate()'s v1->v2 ALTER TABLE, never by editing this literal so
-- a fresh database and a migrated old one take the exact same code path to
-- gain the column (see migrate()'s comment).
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
    imported_at       INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS flip_overrides (
    uuid        TEXT PRIMARY KEY,
    override    TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at  INTEGER NOT NULL
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS notified_fills (
    uuid          TEXT PRIMARY KEY,
    notified_at   INTEGER NOT NULL
) WITHOUT ROWID;
`

const observationSchema = `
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
`

// identitySchema is step 01 of plans/userlogin/contracts/schema.md: the
// account identity and bootstrap tables. Added in v7 (see SchemaVersion).
// None of the seven pre-existing v6 tables are touched here -- step 02 of
// that same contract is what later adds their user_id ownership columns,
// as its own migration.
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

// Journal is the connection and schema owner for journal.db.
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
// touch it, not just the first one.
type Journal struct {
	JournalPath string
	db          *sql.DB
}

// journalFileMode is the mode a journal.db this package CREATES is born
// with. Since v7 this file holds password_credentials.password_hash, so the
// default 0666&^umask (0644 on a typical machine) would leave an operator's
// credential readable by every account on the host. SQLite derives the
// -wal and -shm files' mode from the main database file's, so setting it
// once here covers all three.
const journalFileMode fs.FileMode = 0o600

// Open opens (creating if absent) a journal.db at journalPath, applies this
// package's schema, and runs the connect-time migration/version check. The
// caller must Close it.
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
	// failure at any later statement rolls the whole schema change back.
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
	if _, err := conn.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("journal: apply schema: %w", err)
	}
	// Additive ALTER TABLE ... ADD COLUMN migrations go here as
	// SchemaVersion increments, each gated on `stored` so it runs exactly
	// once. `schema` above is always the v1 baseline shape, never edited to
	// add a column directly -- SQLite errors on ADD COLUMN against a column
	// that already exists, so if a later column were folded into `schema`
	// itself, a brand-new database (which gets that column for free from
	// CREATE TABLE) would hit that error the first time its gated ALTER ran.
	// Keeping `schema` frozen means a fresh database and a migrated old one
	// both reach the current shape via the exact same gated ALTER calls.
	//
	// v1 -> v2: ge_offers.spent (nullable) -- the gold
	// GrandExchangeOffer.getSpent() reports as actually moved, distinct
	// from ge_offers.price (the operator's typed offer price); see
	// internal/tradelog/offers and internal/tradelog/matching's
	// FillPrice(). NULL for every row written before this migration, since
	// the plugin cannot reconstruct a real value for those. Purely
	// additive, as journal.db (the irreplaceable operator record) requires:
	// no existing column or row is rewritten or dropped.
	if stored < 2 {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE ge_offers ADD COLUMN spent INTEGER`); err != nil {
			return fmt.Errorf("journal: migrate to schema version 2 (add ge_offers.spent): %w", err)
		}
	}
	// v2 -> v3: no ALTER TABLE step. `decisions` is a whole new table (see
	// schema above), and CREATE TABLE IF NOT EXISTS -- unlike ADD COLUMN --
	// never errors against something that already exists, so the
	// unconditional j.db.Exec(schema) call above already created it on a v1
	// or v2 database exactly the way it would on a brand-new one. This
	// branch is intentionally empty; it exists so the version history above
	// stays legible and so a future ALTER-requiring change to `decisions`
	// (e.g. a new column) has an obvious `stored < N` precedent to extend.
	// v3 -> v4: suggestions.expected_buy_wait_h (nullable) -- the predicted
	// BUY-leg time, the twin of the expected_hold_h column that has been
	// here since v1. Both legs of the slot cost are per-item estimates now
	// (internal/evaluate/quote.go), but only the sell leg's estimate was
	// ever journaled, so `flip grade` could calibrate the hold and had
	// nothing at all to calibrate the buy wait against. The REALIZED buy
	// wait needs no column: internal/grade already dates the buy touch
	// (Outcome.BuyTouchTS) and the run's own run_id is the start, so the
	// two subtract. NULL for every row written before this migration --
	// the value cannot be reconstructed after the fact, and grade skips a
	// NULL rather than guessing. Purely additive, as journal.db (the
	// irreplaceable operator record) requires.
	if stored < 4 {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE suggestions ADD COLUMN expected_buy_wait_h REAL`); err != nil {
			return fmt.Errorf("journal: migrate to schema version 4 (add suggestions.expected_buy_wait_h): %w", err)
		}
	}
	if stored < 5 {
		// Some hermetic clients seed a v4-shaped database with the current
		// table literal inline. Accept that equivalent shape and only ALTER
		// genuinely old files.
		var present int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('decisions') WHERE name='decision_id'`).Scan(&present); err != nil {
			return fmt.Errorf("journal: inspect schema version 5 column: %w", err)
		}
		if present == 0 {
			if _, err := conn.ExecContext(ctx, `ALTER TABLE decisions ADD COLUMN decision_id TEXT`); err != nil {
				return fmt.Errorf("journal: migrate to schema version 5 (add decisions.decision_id): %w", err)
			}
		}
	}
	// v5 -> v6: the append-only RuneLite observation ledger. This migration
	// creates only a new table and index; it never rewrites ge_offers, whose
	// current-state rows are the parents of the new foreign key. Keeping the
	// DDL in this gated step makes a hand-built v5 database and a fresh file
	// reach the same v6 shape through the same statements.
	if stored < 6 {
		if _, err := conn.ExecContext(ctx, observationSchema); err != nil {
			return fmt.Errorf("journal: migrate to schema version 6 (add ge_offer_observations): %w", err)
		}
	}
	// v6 -> v7: the identity/bootstrap tables (see identitySchema's comment).
	// Whole new tables only, so like the v2->v3 and v5->v6 steps above, this
	// is CREATE TABLE IF NOT EXISTS and never errors against a v1..v6
	// database that has never seen them.
	if stored < 7 {
		if _, err := conn.ExecContext(ctx, identitySchema); err != nil {
			return fmt.Errorf("journal: migrate to schema version 7 (add identity/bootstrap tables): %w", err)
		}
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

// Close closes the underlying connection pool.
func (j *Journal) Close() error {
	return j.db.Close()
}

// DB returns the journal's borrowed connection pool. Callers may use it to
// implement table-specific stores, but must not close it; Journal remains the
// sole owner and Close is responsible for the pool's lifetime.
func (j *Journal) DB() *sql.DB {
	return j.db
}

// Run is one `runs` row.
type Run struct {
	RunID     int64
	GitSHA    string
	Semantics int64
	Config    map[string]any
}

// Suggestion is one `suggestions` row. Pointer fields are the nullable
// columns.
type Suggestion struct {
	RunID           int64
	ItemID          int64
	Name            string
	BuyPrice        int64
	SellPrice       int64
	Qty             int64
	NetUnit         float64
	EProfit         float64
	PBuy            float64
	PSell           float64
	PBuyLCB         *float64
	PSellLCB        *float64
	EssBuy          *float64
	EssSell         *float64
	Q               float64
	HorizonHours    float64
	SellWindowHours *float64
	ExpectedHoldH   *float64
	// ExpectedBuyWaitH is the predicted BUY-leg time in hours (evaluate's
	// Quote.BuyWaitH): the recency-median wait until the buy offer is
	// touched. nil when the item's history shows no touch at all, in which
	// case the quote charged the full horizon instead. Added in schema v4;
	// nil on every row journaled before it.
	ExpectedBuyWaitH *float64
}

// suggestionColumns is the column set of `suggestions`, in insert order.
var suggestionColumns = []string{
	"run_id", "item_id", "name", "buy_price", "sell_price", "qty",
	"net_unit", "e_profit", "p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb",
	"ess_buy", "ess_sell", "q", "horizon_hours", "sell_window_hours",
	"expected_hold_h", "expected_buy_wait_h",
}

// InsertRun inserts one `runs` row. ON CONFLICT(run_id) DO NOTHING: a
// re-run in the same second (same run_id) reuses the existing row rather
// than erroring or overwriting a possibly-different config/semantics.
// config is marshaled with sorted keys so the stored JSON is stable across
// runs with an identical config.
func (j *Journal) InsertRun(runID int64, gitSHA string, semantics int64, config map[string]any) error {
	return j.insertRun(j.db, runID, gitSHA, semantics, config)
}

func (j *Journal) insertRun(exec execer, runID int64, gitSHA string, semantics int64, config map[string]any) error {
	cfgJSON, err := marshalSorted(config)
	if err != nil {
		return fmt.Errorf("journal: marshal run config: %w", err)
	}
	_, err = exec.Exec(
		`INSERT INTO runs (run_id, git_sha, semantics, config_json)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(run_id) DO NOTHING`,
		runID, gitSHA, semantics, cfgJSON,
	)
	if err != nil {
		return fmt.Errorf("journal: insert run %d: %w", runID, err)
	}
	return nil
}

// GetRun loads one `runs` row by run_id, or (nil, nil) if it doesn't exist.
func (j *Journal) GetRun(runID int64) (*Run, error) {
	row := j.db.QueryRow(
		"SELECT run_id, git_sha, semantics, config_json FROM runs WHERE run_id = ?",
		runID,
	)
	var r Run
	var cfgJSON string
	if err := row.Scan(&r.RunID, &r.GitSHA, &r.Semantics, &cfgJSON); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("journal: get run %d: %w", runID, err)
	}
	if err := json.Unmarshal([]byte(cfgJSON), &r.Config); err != nil {
		return nil, fmt.Errorf("journal: unmarshal run %d config_json: %w", runID, err)
	}
	return &r, nil
}

// AllRuns loads every `runs` row, ordered by run_id ascending.
func (j *Journal) AllRuns() ([]Run, error) {
	rows, err := j.db.Query("SELECT run_id, git_sha, semantics, config_json FROM runs ORDER BY run_id ASC")
	if err != nil {
		return nil, fmt.Errorf("journal: all_runs: %w", err)
	}
	defer rows.Close()

	var out []Run
	for rows.Next() {
		var r Run
		var cfgJSON string
		if err := rows.Scan(&r.RunID, &r.GitSHA, &r.Semantics, &cfgJSON); err != nil {
			return nil, fmt.Errorf("journal: scan run row: %w", err)
		}
		if err := json.Unmarshal([]byte(cfgJSON), &r.Config); err != nil {
			return nil, fmt.Errorf("journal: unmarshal run %d config_json: %w", r.RunID, err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// InsertSuggestions journals one run's shortlist. run_id must already exist
// in runs (insert the run row first) — PRAGMA foreign_keys=ON rejects an
// orphan insert. All rows go through a single transaction with one reused
// prepared statement.
func (j *Journal) InsertSuggestions(runID int64, rows []Suggestion) error {
	tx, err := j.db.Begin()
	if err != nil {
		return fmt.Errorf("journal: begin insert_suggestions tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed
	if err := j.insertSuggestions(tx, runID, rows); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("journal: commit insert_suggestions tx: %w", err)
	}
	return nil
}

func (j *Journal) insertSuggestions(exec execer, runID int64, rows []Suggestion) error {
	stmt, err := exec.Prepare(fmt.Sprintf(
		`INSERT OR REPLACE INTO suggestions (%s) VALUES (%s)`,
		joinColumns(suggestionColumns), placeholdersN(len(suggestionColumns)),
	))
	if err != nil {
		return fmt.Errorf("journal: prepare insert_suggestions: %w", err)
	}
	defer stmt.Close()

	for _, s := range rows {
		s.RunID = runID
		if _, err := stmt.Exec(
			s.RunID, s.ItemID, s.Name, s.BuyPrice, s.SellPrice, s.Qty,
			s.NetUnit, s.EProfit, s.PBuy, s.PSell, s.PBuyLCB, s.PSellLCB,
			s.EssBuy, s.EssSell, s.Q, s.HorizonHours, s.SellWindowHours, s.ExpectedHoldH,
			s.ExpectedBuyWaitH,
		); err != nil {
			return fmt.Errorf("journal: insert suggestion (run_id=%d item_id=%d): %w", s.RunID, s.ItemID, err)
		}
	}
	return nil
}

// RecordRun inserts the run row and its suggestions in ONE transaction. A
// failure while writing the suggestions rolls back the run too, so a `flip
// run` invocation never leaves a runs row with no suggestions (atomic
// journaling).
func (j *Journal) RecordRun(runID int64, gitSHA string, semantics int64, config map[string]any, rows []Suggestion) error {
	tx, err := j.db.Begin()
	if err != nil {
		return fmt.Errorf("journal: begin record_run tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	if err := j.insertRun(tx, runID, gitSHA, semantics, config); err != nil {
		return err
	}
	if err := j.insertSuggestions(tx, runID, rows); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("journal: commit record_run tx: %w", err)
	}
	return nil
}

// LoadSuggestions loads `suggestions` rows, optionally bounded by
// [startRunID, endRunID] (either bound nil to omit it), ordered by run_id
// ascending then e_profit descending.
func (j *Journal) LoadSuggestions(startRunID, endRunID *int64) ([]Suggestion, error) {
	query := "SELECT " + joinColumns(suggestionColumns) + " FROM suggestions WHERE 1=1"
	var args []any
	if startRunID != nil {
		query += " AND run_id >= ?"
		args = append(args, *startRunID)
	}
	if endRunID != nil {
		query += " AND run_id <= ?"
		args = append(args, *endRunID)
	}
	query += " ORDER BY run_id ASC, e_profit DESC"

	rows, err := j.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("journal: load_suggestions: %w", err)
	}
	defer rows.Close()

	var out []Suggestion
	for rows.Next() {
		var s Suggestion
		if err := rows.Scan(
			&s.RunID, &s.ItemID, &s.Name, &s.BuyPrice, &s.SellPrice, &s.Qty,
			&s.NetUnit, &s.EProfit, &s.PBuy, &s.PSell, &s.PBuyLCB, &s.PSellLCB,
			&s.EssBuy, &s.EssSell, &s.Q, &s.HorizonHours, &s.SellWindowHours, &s.ExpectedHoldH,
			&s.ExpectedBuyWaitH,
		); err != nil {
			return nil, fmt.Errorf("journal: scan suggestion row: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// -- decisions ---------------------------------------------------------------

// Decision is one `decisions` row: the operator's accept/skip choice for one
// item shown on one score run, with the numbers that were actually on
// screen at that moment. OfferUUID is the nullable column, filled in later
// by BackfillDecisionOfferUUID.
type Decision struct {
	DecidedAtMs int64
	RunID       int64
	ItemID      int64
	Action      string // "accept" or "skip"
	Buy         int64
	Sell        int64
	Qty         int64
	NetUnit     float64
	OfferUUID   *string
	DecisionID  *string
}

// decisionRunWaitAttempts/decisionRunWaitInterval bound how long
// InsertDecision waits for run_id's `runs` row to exist before giving up.
// Total worst case: (decisionRunWaitAttempts-1) * decisionRunWaitInterval =
// 80ms -- see InsertDecision's doc comment for why this wait exists and why
// giving up after it is the right call, not a compromise.
const (
	decisionRunWaitAttempts = 5
	decisionRunWaitInterval = 20 * time.Millisecond
)

// ErrRunNotFound is InsertDecision's error when run_id never appeared in
// `runs` within decisionRunWaitAttempts retries. Callers (internal/
// tradelog/web's POST /api/decisions handler) should log this distinctly
// from a genuine write failure -- see InsertDecision's doc comment.
var ErrRunNotFound = errors.New("journal: run_id not found for decision")

// InsertDecision inserts one `decisions` row, first waiting briefly for
// run_id's `runs` row to exist.
//
// That wait is not defensive padding; it closes a real ordering race.
// internal/tradelog/web's RunPipelineTick publishes the live shortlist --
// and with it, the run_id the plugin will send back on this very call --
// BEFORE it journals that tick's `runs` row (see journalScoreRun's own doc
// comment in shortlist.go for why: the journal write happens with the
// server's lock already released, so a slow or failing write can never hold
// up or lose the shortlist itself). The gap between those two moments is
// normally a fraction of a millisecond, but it is real, and an operator
// decision -- or a test -- fast enough can land inside it. A hard INSERT
// with no wait would reject that decision purely on timing, even though the
// run_id it names is about to exist.
//
// If the row never appears at all, decisionRunWaitAttempts is not "try a
// little harder" -- it is the signal that journalScoreRun's own write
// failed outright, a case that function already treats as logged and
// swallowed rather than fatal (RunPipelineTick has no way to surface it,
// and by design must not: the operator's shortlist must never be held up by
// a journal problem). In that case there is nothing for a decision to
// correlate with anyway -- that run's suggestions never landed either, so a
// decisions row naming it would be exactly the "orphan with no config, no
// git SHA, no semantics to grade it under" the foreign key exists to
// prevent (see the package doc comment). Returning ErrRunNotFound and
// dropping the decision matches a loss already accepted for the run it
// belongs to, rather than inventing a worse failure mode -- silently
// dropping the FK, or leaving a dangling reference. The caller logs this
// distinctly so the loss is visible, exactly like journalScoreRun's own
// swallowed failures are.
func (j *Journal) InsertDecision(d Decision) error {
	_, err := j.insertDecision(d, false)
	return err
}

// InsertDecisionRecorded inserts a decision and reports whether a row was written.
func (j *Journal) InsertDecisionRecorded(d Decision) (bool, error) {
	return j.insertDecision(d, true)
}

func (j *Journal) insertDecision(d Decision, dedupeLegacy bool) (bool, error) {
	if d.DecisionID != nil {
		b := []byte(*d.DecisionID)
		if len(b) == 0 || len(b) > 128 || !utf8.Valid(b) || strings.TrimSpace(*d.DecisionID) == "" {
			return false, fmt.Errorf("journal: decision_id must be 1..128 UTF-8 bytes")
		}
	}
	for attempt := 0; ; attempt++ {
		var one int
		err := j.db.QueryRow("SELECT 1 FROM runs WHERE run_id = ?", d.RunID).Scan(&one)
		if err == nil {
			break // run_id exists; proceed to the insert below.
		}
		if err != sql.ErrNoRows {
			return false, fmt.Errorf("journal: check run_id %d exists before insert_decision: %w", d.RunID, err)
		}
		if attempt >= decisionRunWaitAttempts-1 {
			return false, ErrRunNotFound
		}
		time.Sleep(decisionRunWaitInterval)
	}
	if d.DecisionID != nil {
		// The duplicate check and insert must share the same write lock.
		// A process-local mutex would not protect concurrent web requests in
		// separate Journal instances, while BEGIN IMMEDIATE does.
		conn, err := j.db.Conn(context.Background())
		if err != nil {
			return false, fmt.Errorf("journal: decision connection: %w", err)
		}
		defer conn.Close()
		if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
			return false, fmt.Errorf("journal: begin decision tx: %w", err)
		}
		committed := false
		defer func() {
			if !committed {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
			}
		}()
		var one int
		err = conn.QueryRowContext(context.Background(), "SELECT 1 FROM decisions WHERE decision_id = ? LIMIT 1", *d.DecisionID).Scan(&one)
		if err == nil {
			_, _ = conn.ExecContext(context.Background(), "COMMIT")
			committed = true
			return false, nil
		}
		if err != sql.ErrNoRows {
			return false, fmt.Errorf("journal: check decision_id: %w", err)
		}
		_, err = conn.ExecContext(context.Background(), `INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, d.DecidedAtMs, d.RunID, d.ItemID, d.Action, d.Buy, d.Sell, d.Qty, d.NetUnit, d.OfferUUID, d.DecisionID)
		if err != nil {
			return false, fmt.Errorf("journal: insert decision (run_id=%d item_id=%d): %w", d.RunID, d.ItemID, err)
		}
		if _, err = conn.ExecContext(context.Background(), "COMMIT"); err != nil {
			return false, fmt.Errorf("journal: commit decision tx: %w", err)
		}
		committed = true
		return true, nil
	}
	if dedupeLegacy && d.Action == "accept" {
		var one int
		err := j.db.QueryRow(`SELECT 1 FROM decisions WHERE run_id=? AND item_id=? AND action='accept' AND buy=? AND sell=? AND qty=? AND net_unit=? AND decided_at BETWEEN ? AND ? LIMIT 1`, d.RunID, d.ItemID, d.Buy, d.Sell, d.Qty, d.NetUnit, d.DecidedAtMs-2000, d.DecidedAtMs+2000).Scan(&one)
		if err == nil {
			return false, nil
		}
		if err != sql.ErrNoRows {
			return false, fmt.Errorf("journal: check legacy accept duplicate: %w", err)
		}
	}

	_, err := j.db.Exec(
		`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.DecidedAtMs, d.RunID, d.ItemID, d.Action, d.Buy, d.Sell, d.Qty, d.NetUnit, d.OfferUUID, d.DecisionID,
	)
	if err != nil {
		return false, fmt.Errorf("journal: insert decision (run_id=%d item_id=%d): %w", d.RunID, d.ItemID, err)
	}
	return true, nil
}

// decisionColumns is the column set of `decisions`, in select order for
// AllDecisions.
var decisionColumns = []string{
	"decided_at", "run_id", "item_id", "action", "buy", "sell", "qty", "net_unit", "offer_uuid", "decision_id",
}

// AllDecisions loads every `decisions` row, ordered by decided_at ascending
// then rowid ascending (insertion order) -- test/debugging use, mirroring
// AllRuns/LoadSuggestions.
func (j *Journal) AllDecisions() ([]Decision, error) {
	rows, err := j.db.Query(
		"SELECT " + joinColumns(decisionColumns) + " FROM decisions ORDER BY decided_at ASC, rowid ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("journal: all_decisions: %w", err)
	}
	defer rows.Close()

	var out []Decision
	for rows.Next() {
		var d Decision
		if err := rows.Scan(
			&d.DecidedAtMs, &d.RunID, &d.ItemID, &d.Action, &d.Buy, &d.Sell, &d.Qty, &d.NetUnit, &d.OfferUUID, &d.DecisionID,
		); err != nil {
			return nil, fmt.Errorf("journal: scan decision row: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// BackfillDecisionOfferUUID fills offer_uuid on the newest `accept` decision
// for itemID that doesn't have one yet.
//
// This two-step fill exists because the plugin doesn't know an offer's uuid
// at the moment of the operator's click -- OfferTracker only assigns one
// once the offer actually appears in a GE slot. So the plugin's next offer
// push (POST /api/offers) after an accept carries the uuid, and this method
// is the server-side match: called once per BUY offer record in that push
// (see internal/tradelog/web's handlePushOffers).
//
// The match is precise on purpose, per all three of its WHERE clauses:
// item_id must equal, so this can never steal a row belonging to a
// different item; action must be 'accept', so a skip row is never touched;
// offer_uuid must still be NULL, so an already-filled row is never
// overwritten. Among rows that still satisfy all three, the subquery picks
// exactly one -- the newest by decided_at, rowid as a tiebreak for two
// decisions landing in the same millisecond -- and the outer UPDATE matches
// that one row by rowid. Matching by a subquery-selected rowid, rather than
// an UPDATE ... ORDER BY ... LIMIT 1, is what makes this portable: SQLite
// only supports the latter when compiled with an extension modernc.org/
// sqlite does not enable, while every SQLite build supports a scalar
// subquery in a WHERE clause.
//
// Returns whether a row was actually updated. False is not an error -- it
// just means there was no unmatched accept decision for this item right
// now (a sell offer, an offer for an item the operator bought without ever
// seeing a recommendation for it, or an accept whose uuid was already
// filled by an earlier push).
func (j *Journal) BackfillDecisionOfferUUID(itemID int64, offerUUID string) (bool, error) {
	conn, err := j.db.Conn(context.Background())
	if err != nil {
		return false, fmt.Errorf("journal: backfill decision connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		return false, fmt.Errorf("journal: begin backfill decision tx: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	var exists int
	if err := conn.QueryRowContext(context.Background(), "SELECT 1 FROM decisions WHERE offer_uuid = ? LIMIT 1", offerUUID).Scan(&exists); err == nil {
		_, _ = conn.ExecContext(context.Background(), "COMMIT")
		committed = true
		return false, nil
	} else if err != sql.ErrNoRows {
		return false, fmt.Errorf("journal: check offer uuid: %w", err)
	}
	res, err := conn.ExecContext(context.Background(),
		`UPDATE decisions
		 SET offer_uuid = ?
		 WHERE rowid = (
		     SELECT rowid FROM decisions
		     WHERE item_id = ? AND action = 'accept' AND offer_uuid IS NULL
		     ORDER BY decided_at DESC, rowid DESC
		     LIMIT 1
		 )`,
		offerUUID, itemID,
	)
	if err != nil {
		return false, fmt.Errorf("journal: backfill decision offer_uuid item_id=%d: %w", itemID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("journal: backfill decision offer_uuid rows_affected item_id=%d: %w", itemID, err)
	}
	if _, err := conn.ExecContext(context.Background(), "COMMIT"); err != nil {
		return false, fmt.Errorf("journal: commit backfill decision tx: %w", err)
	}
	committed = true
	return n > 0, nil
}

// User is the non-sensitive projection of one `users` row that
// `flip accounts list --json` exposes: never password_credentials or
// security_events, and never any other users column (email_verified_at_ms,
// created_at_ms, updated_at_ms) that operator tooling has no business
// seeing. UserID/Status/Role are internal/auth's typed identity concepts,
// not raw strings, even though this package doesn't otherwise depend on
// auth for anything beyond these three types -- see identitySchema's doc
// comment for the full `users` column set this narrows.
type User struct {
	UserID      auth.UserID
	Email       string
	DisplayName string
	Status      auth.Status
	Role        auth.Role
}

// AllUsers loads every `users` row's non-sensitive User projection, ordered
// by created_at_ms then user_id for a stable listing. Every status/role is
// included, unfiltered -- a pending or disabled account lists exactly like
// an active one, since this is the account list an operator picks an
// explicit owner from, not a login-eligibility view.
func (j *Journal) AllUsers() ([]User, error) {
	rows, err := j.db.Query(
		"SELECT user_id, email, display_name, status, role FROM users ORDER BY created_at_ms ASC, user_id ASC",
	)
	if err != nil {
		return nil, fmt.Errorf("journal: all_users: %w", err)
	}
	defer rows.Close()

	var out []User
	for rows.Next() {
		var u User
		var userID, status, role string
		if err := rows.Scan(&userID, &u.Email, &u.DisplayName, &status, &role); err != nil {
			return nil, fmt.Errorf("journal: scan user row: %w", err)
		}
		u.UserID = auth.UserID(userID)
		u.Status = auth.Status(status)
		u.Role = auth.Role(role)
		out = append(out, u)
	}
	return out, rows.Err()
}

// execer is the subset of *sql.DB / *sql.Tx that insertRun/insertSuggestions
// need, so they can run standalone (autocommit) or inside RecordRun's shared
// transaction.
type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
	Prepare(query string) (*sql.Stmt, error)
}

func joinColumns(cols []string) string {
	out := ""
	for i, c := range cols {
		if i > 0 {
			out += ", "
		}
		out += c
	}
	return out
}

func placeholdersN(n int) string {
	out := ""
	for i := 0; i < n; i++ {
		if i > 0 {
			out += ", "
		}
		out += "?"
	}
	return out
}

// marshalSorted marshals v with map keys in sorted order — Go's
// encoding/json already sorts map[string]any keys when marshaling, so this
// is a thin, explicitly-named wrapper to keep that behavioral requirement
// visible at the call site rather than implicit.
func marshalSorted(v map[string]any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
