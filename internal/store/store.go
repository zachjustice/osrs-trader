// Package store is the re-derivable market cache in data/market.db. Its one
// source table is five_minute; hourly is derived from it (see HourlyMetrics).
//
// A market.db file is disposable. It exists to answer "what did the wiki API
// say about this item at this five-minute bucket", and nothing in it cannot
// be re-fetched from the wiki given enough time. That single fact drives
// every other decision in this package: there is deliberately no
// bookkeeping table recording which windows were collected. Coverage and
// missing-window detection instead derive straight from five_minute itself
// —
//
//	SELECT ts, COUNT(*) FROM five_minute WHERE ts BETWEEN ? AND ?
//	GROUP BY ts HAVING COUNT(*) >= :min_rows
//
// — because a bookkeeping table can drift from the data it describes,
// accumulating phantom rows for windows that were offered but never got
// data. A window with fewer than MinWindowRows rows in five_minute simply is
// not present; there is no separate bit to fall out of sync.
//
// hourly_rolled is the one marker table, and it cannot drift the same way:
// its rows say which hours of hourly are current, triggers on five_minute
// delete an hour's row in the same transaction as any write to that hour,
// and a missing row only means "roll this hour up again".
//
// Open drops collected_windows and suggestions, which files created before
// the Go port still carry: nothing reads them, and a stale coverage table
// beside five_minute misleads anyone inspecting the file. Operator-authored
// records belong in journal.db (internal/journal), never in this disposable
// file.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
)

// BucketSeconds is the width of one five_minute row's time bucket.
const BucketSeconds int64 = 300

// MinWindowRows is the minimum row count for a five-minute window to count
// as "covered" in the derived coverage/missing-window path. A window with
// at least this many rows in five_minute is present; anything below it is a
// gap to re-offer.
const MinWindowRows = 1

const schema = `
CREATE TABLE IF NOT EXISTS five_minute (
    ts        INTEGER NOT NULL,
    item_id   INTEGER NOT NULL,
    avg_high_price     INTEGER,
    avg_low_price      INTEGER,
    high_price_volume  INTEGER NOT NULL DEFAULT 0,
    low_price_volume   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (ts, item_id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS hourly (
    hour       INTEGER NOT NULL,
    item_id    INTEGER NOT NULL,
    ask_vwap   REAL,
    bid_vwap   REAL,
    ask_q      REAL,
    bid_q      REAL,
    ask_volume INTEGER NOT NULL,
    bid_volume INTEGER NOT NULL,
    PRIMARY KEY (hour, item_id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS hourly_rolled (
    hour         INTEGER PRIMARY KEY,
    bid_quantile REAL NOT NULL
);

CREATE TRIGGER IF NOT EXISTS five_minute_insert_unrolls AFTER INSERT ON five_minute BEGIN
    DELETE FROM hourly_rolled WHERE hour = NEW.ts - NEW.ts % 3600;
END;
CREATE TRIGGER IF NOT EXISTS five_minute_update_unrolls AFTER UPDATE ON five_minute BEGIN
    DELETE FROM hourly_rolled WHERE hour IN (OLD.ts - OLD.ts % 3600, NEW.ts - NEW.ts % 3600);
END;
CREATE TRIGGER IF NOT EXISTS five_minute_delete_unrolls AFTER DELETE ON five_minute BEGIN
    DELETE FROM hourly_rolled WHERE hour = OLD.ts - OLD.ts % 3600;
END;
`

// Store is the connection and schema owner for market.db.
//
// It holds the database/sql connection pool open for its lifetime rather
// than opening per-call: modernc.org/sqlite is pure Go (no cgo, no
// process-wide global state to worry about), and unlike journal.db this
// package never needs a pragma that has to survive on every pooled
// connection — WAL mode is a file-level setting, not a per-connection one,
// so the default pool is fine here.
type Store struct {
	DBPath string
	db     *sql.DB
}

// Open opens (creating if absent) a market.db at dbPath with this package's
// schema applied. The caller must Close it.
func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("store: mkdir %s: %w", filepath.Dir(dbPath), err)
	}
	// _busy_timeout=5000 makes a writer wait up to 5s for a lock instead of
	// failing immediately: `flip collect` can be writing a 5m window while
	// the web server reads the prefilter's 168h history out of the same file.
	db, err := sql.Open("sqlite", dbPath+"?_busy_timeout=5000")
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", dbPath, err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: set WAL on %s: %w", dbPath, err)
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: apply schema to %s: %w", dbPath, err)
	}
	if err := dropRetiredTables(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: drop retired tables from %s: %w", dbPath, err)
	}
	return &Store{DBPath: dbPath, db: db}, nil
}

// dropRetiredTables drops the pre-port collected_windows and suggestions
// tables. journal.db has a live suggestions table with a user_id column, so a
// db_path pointed at the journal by mistake keeps it rather than losing every
// Suggestion; only the ownerless market.db shape is dropped.
func dropRetiredTables(db *sql.DB) error {
	if _, err := db.Exec(`DROP TABLE IF EXISTS collected_windows`); err != nil {
		return err
	}
	var owned int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('suggestions') WHERE name = 'user_id'`).Scan(&owned); err != nil {
		return err
	}
	if owned > 0 {
		return nil
	}
	_, err := db.Exec(`DROP TABLE IF EXISTS suggestions`)
	return err
}

// OpenExistingReadOnly opens an existing market.db for reading only: it
// creates nothing, applies no schema and leaves the journal mode alone, so a
// research report cannot change the file it describes. With no WAL beside the
// file no connection is writing it, so it is opened immutable and SQLite
// creates no -wal or -shm sidecar either; with one, a live collector may
// still commit, and reads go through the WAL as usual.
func OpenExistingReadOnly(dbPath string) (*Store, error) {
	info, err := os.Stat(dbPath)
	if err != nil {
		return nil, fmt.Errorf("store: read-only open %s: %w", dbPath, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("store: %s is not a regular file", dbPath)
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("store: read-only open %s: %w", dbPath, err)
	}
	u := url.URL{Scheme: "file", Path: absPath}
	query := u.Query()
	query.Set("mode", "ro")
	query.Set("_busy_timeout", "5000")
	if _, err := os.Stat(dbPath + "-wal"); errors.Is(err, fs.ErrNotExist) {
		query.Set("immutable", "1")
	} else if err != nil {
		return nil, fmt.Errorf("store: inspect WAL %s-wal: %w", dbPath, err)
	}
	u.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("store: read-only open %s: %w", dbPath, err)
	}
	var name string
	if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'five_minute'`).Scan(&name); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: %s has no five_minute table: %w", dbPath, err)
	}
	return &Store{DBPath: dbPath, db: db}, nil
}

// Close closes the underlying connection pool.
func (s *Store) Close() error {
	return s.db.Close()
}

// Row is one five_minute row's price/volume fields (item_id and ts are
// carried separately by the callers that need them — InsertWindow keys by
// ts once for the whole window, LoadItemSeries/LoadAllSeries key by
// item_id).
type Row struct {
	AvgHighPrice    *int64
	AvgLowPrice     *int64
	HighPriceVolume int64
	LowPriceVolume  int64
}

// SeriesPoint is one bucket of an item's loaded price series, field-named to
// match the wiki API's own JSON shape (avgHighPrice, ...) since callers
// downstream feed this straight into the same cleaning/scoring code that
// consumes live API responses.
type SeriesPoint struct {
	Timestamp       int64
	AvgHighPrice    *int64
	AvgLowPrice     *int64
	HighPriceVolume int64
	LowPriceVolume  int64
}

// HourlyMetric is one item's one hour of rolled-up (ask_vwap, bid_vwap,
// ask_q, bid_q, volume). A nil side means that side had no trades that
// hour.
//
// AskQ/BidQ are the volume-weighted intra-hour quantile prices (see
// HourlyMetrics), the same statistic evaluate.cleanLevel takes off the
// cleaned 5m series when it prices a live quote. AskVWAP/BidVWAP remain the
// plain volume-weighted average for that side over the hour, unchanged.
type HourlyMetric struct {
	TS      int64
	AskVWAP *float64
	BidVWAP *float64
	AskQ    *float64
	BidQ    *float64

	AskVolume int64
	BidVolume int64
	Volume    int64
}

// CoverageSummary is the derived coverage report over the full five_minute
// span, as returned by DerivedCoverageSummary.
type CoverageSummary struct {
	FirstTS             *int64
	LastTS              *int64
	WindowCount         int64
	ExpectedWindowCount int64
	Coverage            float64
	RowCount            int64
}

// InsertWindow upserts one five-minute window's worth of per-item rows.
// INSERT OR REPLACE (not INSERT OR IGNORE, and not INSERT ... ON CONFLICT DO
// NOTHING): five-minute windows are only ever inserted once fully closed and
// are then immutable in the normal case, but if a stale or partial row for
// this (ts, item_id) already exists — e.g. from an older collector run that
// snapshotted a still-open bucket — a re-collect heals it instead of
// silently keeping the truncated values.
//
// All rows for the window go through a single transaction with one prepared
// statement: at collection scale (thousands of items per window) this is
// the difference between sub-second and multi-second inserts.
func (s *Store) InsertWindow(ts int64, data map[int64]Row) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: begin insert_window tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	stmt, err := tx.Prepare(`INSERT OR REPLACE INTO five_minute
		(ts, item_id, avg_high_price, avg_low_price, high_price_volume, low_price_volume)
		VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, fmt.Errorf("store: prepare insert_window: %w", err)
	}
	defer stmt.Close()

	inserted := 0
	for itemID, row := range data {
		if _, err := stmt.Exec(ts, itemID, row.AvgHighPrice, row.AvgLowPrice, row.HighPriceVolume, row.LowPriceVolume); err != nil {
			return 0, fmt.Errorf("store: insert_window row (ts=%d item_id=%d): %w", ts, itemID, err)
		}
		inserted++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit insert_window tx: %w", err)
	}
	return inserted, nil
}

// LoadItemSeries loads one item's five_minute rows, ordered by ts ascending.
// A nil startTS/endTS omits that bound.
func (s *Store) LoadItemSeries(itemID int64, startTS, endTS *int64) ([]SeriesPoint, error) {
	query := `SELECT ts, avg_high_price, avg_low_price, high_price_volume, low_price_volume
		FROM five_minute WHERE item_id = ?`
	args := []any{itemID}
	if startTS != nil {
		query += " AND ts >= ?"
		args = append(args, *startTS)
	}
	if endTS != nil {
		query += " AND ts <= ?"
		args = append(args, *endTS)
	}
	query += " ORDER BY ts ASC"

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: load_item_series: %w", err)
	}
	defer rows.Close()

	var out []SeriesPoint
	for rows.Next() {
		var p SeriesPoint
		if err := rows.Scan(&p.Timestamp, &p.AvgHighPrice, &p.AvgLowPrice, &p.HighPriceVolume, &p.LowPriceVolume); err != nil {
			return nil, fmt.Errorf("store: scan load_item_series row: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// LoadAllSeries loads five_minute rows for the given itemIDs (or every item
// if itemIDs is nil), keyed by item_id, each item's rows ordered by ts
// ascending.
func (s *Store) LoadAllSeries(itemIDs []int64, startTS, endTS *int64) (map[int64][]SeriesPoint, error) {
	query := `SELECT item_id, ts, avg_high_price, avg_low_price, high_price_volume, low_price_volume
		FROM five_minute WHERE 1=1`
	var args []any
	if itemIDs != nil {
		query += " AND item_id IN (" + placeholders(len(itemIDs)) + ")"
		for _, id := range itemIDs {
			args = append(args, id)
		}
	}
	if startTS != nil {
		query += " AND ts >= ?"
		args = append(args, *startTS)
	}
	if endTS != nil {
		query += " AND ts <= ?"
		args = append(args, *endTS)
	}
	query += " ORDER BY item_id ASC, ts ASC"

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: load_all_series: %w", err)
	}
	defer rows.Close()

	out := make(map[int64][]SeriesPoint)
	for rows.Next() {
		var itemID int64
		var p SeriesPoint
		if err := rows.Scan(&itemID, &p.Timestamp, &p.AvgHighPrice, &p.AvgLowPrice, &p.HighPriceVolume, &p.LowPriceVolume); err != nil {
			return nil, fmt.Errorf("store: scan load_all_series row: %w", err)
		}
		out[itemID] = append(out[itemID], p)
	}
	return out, rows.Err()
}

// HourlyMetrics rolls five_minute up to whole hours per item over
// [startTS, endTS], for the multi-hour prefilter: it judges an item's
// persistence over a window of recent hours instead of one live 1h wiki
// snapshot. The VWAP per side is Σ(price·vol)/Σ(vol) over the hour's
// buckets (a side with no trades that hour yields a nil AskVWAP/BidVWAP);
// Volume is both sides summed. AskQ/BidQ are the volume-weighted intra-hour
// quantile at bidQ (bid side) / 1-bidQ (ask side) — see the HourlyMetric
// doc comment for why the prefilter gate wants this alongside the VWAP.
// Only hours that actually have data appear — the caller counts them as the
// item's history depth and falls back to the live 1h gate below its own
// minimum-history floor.
//
// A market-wide read (nil itemIDs) serves the window's complete hours from
// the hourly rollup and reads five_minute only for the partial hours at
// either end. The scheduler reads 168 hours of the whole market every
// cycle: about 3.6M five_minute rows and 80 MB of pages, which a host short
// of memory cannot keep in page cache, and on the production host that read
// stretched from seconds to minutes under memory pressure (#465). The rollup
// holds one row per item-hour, about a twelfth of that. Each complete hour is
// rolled up once, on the first read that needs it, and again only after a
// write touches one of its buckets: triggers on five_minute clear the hour's
// hourly_rolled marker in the writer's own transaction, whichever process
// or tool writes, so the rollup cannot serve an hour that has changed since.
// The metrics are the raw rollup's exactly; the REAL columns round-trip
// float64 unchanged.
//
// A read restricted to itemIDs (one item's evidence) reads five_minute
// directly, so it never pays for rolling up the whole market.
func (s *Store) HourlyMetrics(startTS, endTS int64, itemIDs []int64, bidQ float64) (map[int64][]HourlyMetric, error) {
	return s.hourlyMetrics(startTS, endTS, itemIDs, bidQ, s.rollUp)
}

func (s *Store) hourlyMetrics(startTS, endTS int64, itemIDs []int64, bidQ float64, rollUp func(int64, int64, float64) error) (map[int64][]HourlyMetric, error) {
	firstFull := floorHour(startTS)
	if firstFull < startTS {
		firstFull += 3600
	}
	lastFull := floorHour(endTS+1) - 3600
	if itemIDs != nil || firstFull > lastFull {
		return s.rawHourlyMetrics(startTS, endTS, itemIDs, bidQ)
	}
	for {
		if err := rollUp(firstFull, lastFull, bidQ); err != nil {
			return nil, err
		}
		out, valid, err := s.readHourlySnapshot(startTS, endTS, firstFull, lastFull, bidQ)
		if err != nil {
			return nil, err
		}
		if valid {
			return out, nil
		}
	}
}

// readHourlySnapshot validates the rollup and reads both partial ends and
// complete hours under one SQLite snapshot. A writer after validation cannot
// change the hourly rows visible to this transaction.
func (s *Store) readHourlySnapshot(startTS, endTS, firstFull, lastFull int64, bidQ float64) (map[int64][]HourlyMetric, bool, error) {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, fmt.Errorf("store: begin hourly read: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // commit or the returned read error takes precedence
	valid, err := rolledMarkersMatch(ctx, tx, firstFull, lastFull, bidQ)
	if err != nil {
		return nil, false, err
	}
	if !valid {
		return nil, false, nil
	}
	out := make(map[int64][]HourlyMetric)
	if startTS < firstFull {
		if err := appendRawHours(ctx, tx, out, startTS, firstFull-1, nil, bidQ); err != nil {
			return nil, false, err
		}
	}
	if err := appendRolledHours(ctx, tx, out, firstFull, lastFull); err != nil {
		return nil, false, err
	}
	if lastFull+3600 <= endTS {
		if err := appendRawHours(ctx, tx, out, lastFull+3600, endTS, nil, bidQ); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("store: commit hourly read: %w", err)
	}
	return out, true, nil
}

func rolledMarkersMatch(ctx context.Context, q queryer, firstHour, lastHour int64, bidQ float64) (bool, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT hour, bid_quantile FROM hourly_rolled WHERE hour BETWEEN ? AND ? ORDER BY hour`,
		firstHour, lastHour)
	if err != nil {
		return false, fmt.Errorf("store: validate hourly_rolled: %w", err)
	}
	defer rows.Close()
	expected := firstHour
	for rows.Next() {
		var hour int64
		var q float64
		if err := rows.Scan(&hour, &q); err != nil {
			return false, fmt.Errorf("store: scan hourly_rolled: %w", err)
		}
		if hour != expected || q != bidQ {
			return false, nil
		}
		expected += 3600
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("store: validate hourly_rolled: %w", err)
	}
	return expected == lastHour+3600, nil
}

// floorHour is the start of the hour holding ts.
func floorHour(ts int64) int64 {
	h := ts - ts%3600
	if h > ts {
		h -= 3600
	}
	return h
}

// rawHourlyMetrics is HourlyMetrics computed from five_minute alone.
func (s *Store) rawHourlyMetrics(startTS, endTS int64, itemIDs []int64, bidQ float64) (map[int64][]HourlyMetric, error) {
	out := make(map[int64][]HourlyMetric)
	if err := appendRawHours(context.Background(), s.db, out, startTS, endTS, itemIDs, bidQ); err != nil {
		return nil, err
	}
	return out, nil
}

// rollUp brings every hour in [firstHour, lastHour] (aligned, inclusive)
// into the hourly rollup at bidQ, rolling up only the hours whose marker is
// missing or names another quantile.
func (s *Store) rollUp(firstHour, lastHour int64, bidQ float64) error {
	rows, err := s.db.Query(
		`SELECT hour FROM hourly_rolled WHERE hour BETWEEN ? AND ? AND bid_quantile = ?`,
		firstHour, lastHour, bidQ,
	)
	if err != nil {
		return fmt.Errorf("store: read hourly_rolled: %w", err)
	}
	rolled := make(map[int64]struct{})
	for rows.Next() {
		var hour int64
		if err := rows.Scan(&hour); err != nil {
			rows.Close()
			return fmt.Errorf("store: scan hourly_rolled: %w", err)
		}
		rolled[hour] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: read hourly_rolled: %w", err)
	}
	for hour := firstHour; hour <= lastHour; hour += 3600 {
		if _, ok := rolled[hour]; ok {
			continue
		}
		if err := s.rollUpHour(hour, bidQ); err != nil {
			return err
		}
	}
	return nil
}

// rollUpHour replaces one hour's rollup and marks it current. It reads the
// hour's buckets under the write lock (BEGIN IMMEDIATE), so no five_minute
// write can commit between that read and the marker: a later write clears
// the marker through its trigger. One hour is about 4,500 items' buckets,
// so a collector waits a fraction of a second at most.
func (s *Store) rollUpHour(hour int64, bidQ float64) (err error) {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: roll up hour %d: %w", hour, err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("store: roll up hour %d: begin: %w", hour, err)
	}
	defer func() {
		if err != nil {
			conn.ExecContext(ctx, "ROLLBACK") //nolint:errcheck // the roll-up error is the one to report
		}
	}()

	metrics := make(map[int64][]HourlyMetric)
	if err := appendRawHours(ctx, conn, metrics, hour, hour+3599, nil, bidQ); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM hourly WHERE hour = ?`, hour); err != nil {
		return fmt.Errorf("store: roll up hour %d: clear: %w", hour, err)
	}
	stmt, err := conn.PrepareContext(ctx, `INSERT INTO hourly
		(hour, item_id, ask_vwap, bid_vwap, ask_q, bid_q, ask_volume, bid_volume)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("store: roll up hour %d: prepare: %w", hour, err)
	}
	defer stmt.Close()
	for itemID, ms := range metrics {
		for _, m := range ms {
			if _, err := stmt.ExecContext(ctx, m.TS, itemID, m.AskVWAP, m.BidVWAP, m.AskQ, m.BidQ, m.AskVolume, m.BidVolume); err != nil {
				return fmt.Errorf("store: roll up hour %d item %d: %w", hour, itemID, err)
			}
		}
	}
	if _, err := conn.ExecContext(ctx,
		`INSERT OR REPLACE INTO hourly_rolled (hour, bid_quantile) VALUES (?, ?)`, hour, bidQ,
	); err != nil {
		return fmt.Errorf("store: roll up hour %d: mark: %w", hour, err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("store: roll up hour %d: commit: %w", hour, err)
	}
	return nil
}

// appendRolledHours appends the rollup's hours in [firstHour, lastHour] to
// out, in hour order per item.
func appendRolledHours(ctx context.Context, q queryer, out map[int64][]HourlyMetric, firstHour, lastHour int64) error {
	rows, err := q.QueryContext(ctx,
		`SELECT item_id, hour, ask_vwap, bid_vwap, ask_q, bid_q, ask_volume, bid_volume
		 FROM hourly
		 WHERE hour BETWEEN ? AND ?
		 ORDER BY hour ASC, item_id ASC`,
		firstHour, lastHour,
	)
	if err != nil {
		return fmt.Errorf("store: read hourly: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var itemID int64
		var m HourlyMetric
		var askVWAP, bidVWAP, askQ, bidQ sql.NullFloat64
		if err := rows.Scan(&itemID, &m.TS, &askVWAP, &bidVWAP, &askQ, &bidQ, &m.AskVolume, &m.BidVolume); err != nil {
			return fmt.Errorf("store: scan hourly row: %w", err)
		}
		m.AskVWAP, m.BidVWAP, m.AskQ, m.BidQ = floatPtr(askVWAP), floatPtr(bidVWAP), floatPtr(askQ), floatPtr(bidQ)
		m.Volume = m.AskVolume + m.BidVolume
		out[itemID] = append(out[itemID], m)
	}
	return rows.Err()
}

func floatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

// queryer is the read half shared by the pool and one pinned connection.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// appendRawHours rolls five_minute's rows in [startTS, endTS] up to hours
// and appends them to out.
//
// The aggregation used to run entirely in SQL (one GROUP BY item_id, hour
// scan). A volume-weighted quantile needs the individual 5-minute buckets,
// not just their sum and weighted sum, so it cannot be produced by that
// GROUP BY at all — this selects the raw five_minute rows for the window
// and rolls them up to hours while streaming.
//
// The rows are read in primary-key order, (ts, item_id), not item order.
// Ordering a large window by item made SQLite sort it in an external
// merge, spilling sorted runs to temporary files that share the disk with
// swap on a short host (#456). In key order each item's buckets still
// arrive in ts order, so the rollup keeps one open (item, hour) group per
// item -- at most 12 buckets each -- and closes it when that item's next
// hour begins. The groups, and so every metric, are the same as an
// item-ordered scan's.
//
// A read restricted to itemIDs -- an on-demand Quote's one item -- must not
// scan the window either: the key leads with ts, so a range on ts with an
// item filter visits every item's rows, about 3.6M to return 2,016. Its
// share of a production-sized market.db could not stay in the host's page
// cache, so every Quote after a scheduler tick re-read it from disk and held
// the one vCPU, and that, not the journal, was most of the representative
// profile's p95 (#466). The restricted read instead walks the window's
// distinct timestamps, each one key seek, and seeks each (ts, item) under
// it, so its cost follows the window's buckets times the items asked for.
func appendRawHours(ctx context.Context, q queryer, out map[int64][]HourlyMetric, startTS, endTS int64, itemIDs []int64, bidQ float64) error {
	askQ := 1 - bidQ

	query := `SELECT item_id, ts, avg_high_price, avg_low_price, high_price_volume, low_price_volume
		FROM five_minute f
		WHERE ts BETWEEN ? AND ?`
	args := []any{startTS, endTS}
	if itemIDs != nil {
		// CROSS JOIN keeps the walked timestamps as the outer loop.
		query = `WITH RECURSIVE bucket(ts) AS (
				SELECT (SELECT min(ts) FROM five_minute WHERE ts BETWEEN ?1 AND ?2)
				UNION ALL
				SELECT (SELECT min(ts) FROM five_minute WHERE ts > bucket.ts AND ts <= ?2)
				FROM bucket WHERE bucket.ts IS NOT NULL
			)
			SELECT f.item_id, f.ts, f.avg_high_price, f.avg_low_price, f.high_price_volume, f.low_price_volume
			FROM bucket CROSS JOIN five_minute f ON f.ts = bucket.ts
			WHERE f.item_id IN (` + placeholders(len(itemIDs)) + ")"
		for _, id := range itemIDs {
			args = append(args, id)
		}
	}
	query += " ORDER BY f.ts ASC, f.item_id ASC"

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store: hourly_metrics: %w", err)
	}
	defer rows.Close()

	type openHour struct {
		hour int64
		acc  hourAccum
	}
	open := make(map[int64]*openHour)
	for rows.Next() {
		var itemID, ts int64
		var avgHigh, avgLow sql.NullInt64
		var hv, lv int64
		if err := rows.Scan(&itemID, &ts, &avgHigh, &avgLow, &hv, &lv); err != nil {
			return fmt.Errorf("store: scan hourly_metrics row: %w", err)
		}
		hour := ts - (ts % 3600)
		g := open[itemID]
		switch {
		case g == nil:
			g = &openHour{hour: hour}
			open[itemID] = g
		case g.hour != hour:
			out[itemID] = append(out[itemID], g.acc.metric(g.hour, askQ, bidQ))
			g.hour = hour
			g.acc.reset()
		}
		g.acc.add(avgHigh, avgLow, hv, lv)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for itemID, g := range open {
		out[itemID] = append(out[itemID], g.acc.metric(g.hour, askQ, bidQ))
	}
	return nil
}

// hourAccum accumulates one (item, hour) group's five_minute buckets for
// HourlyMetrics' streaming rollup: enough to reproduce the VWAP the old SQL
// GROUP BY computed, plus the observed (price present, volume >= 1)
// price/weight pairs a volume-weighted quantile needs.
type hourAccum struct {
	askVolTotal, bidVolTotal int64
	askWSum, bidWSum         float64
	askAnyPrice, bidAnyPrice bool
	askPrices, askWeights    []float64
	bidPrices, bidWeights    []float64
}

// reset empties a for the next group, keeping its buffers: metric copies
// nothing out of them, so the next group may overwrite them.
func (a *hourAccum) reset() {
	*a = hourAccum{
		askPrices: a.askPrices[:0], askWeights: a.askWeights[:0],
		bidPrices: a.bidPrices[:0], bidWeights: a.bidWeights[:0],
	}
}

func (a *hourAccum) add(avgHigh, avgLow sql.NullInt64, hv, lv int64) {
	a.askVolTotal += hv
	a.bidVolTotal += lv
	if avgHigh.Valid {
		a.askAnyPrice = true
		a.askWSum += float64(avgHigh.Int64) * float64(hv)
		if hv >= 1 {
			a.askPrices = append(a.askPrices, float64(avgHigh.Int64))
			a.askWeights = append(a.askWeights, float64(hv))
		}
	}
	if avgLow.Valid {
		a.bidAnyPrice = true
		a.bidWSum += float64(avgLow.Int64) * float64(lv)
		if lv >= 1 {
			a.bidPrices = append(a.bidPrices, float64(avgLow.Int64))
			a.bidWeights = append(a.bidWeights, float64(lv))
		}
	}
}

func (a *hourAccum) metric(ts int64, askQ, bidQ float64) HourlyMetric {
	var high, low, highQ, lowQ *float64
	if a.askVolTotal != 0 && a.askAnyPrice {
		v := a.askWSum / float64(a.askVolTotal)
		high = &v
	}
	if a.bidVolTotal != 0 && a.bidAnyPrice {
		v := a.bidWSum / float64(a.bidVolTotal)
		low = &v
	}
	if len(a.askPrices) > 0 {
		v := estimators.VWQuantile(a.askPrices, a.askWeights, askQ)
		highQ = &v
	}
	if len(a.bidPrices) > 0 {
		v := estimators.VWQuantile(a.bidPrices, a.bidWeights, bidQ)
		lowQ = &v
	}
	return HourlyMetric{
		TS: ts, AskVWAP: high, BidVWAP: low,
		AskQ: highQ, BidQ: lowQ,
		AskVolume: a.askVolTotal,
		BidVolume: a.bidVolTotal,
		Volume:    a.askVolTotal + a.bidVolTotal,
	}
}

// HourlyCache holds one rolled-up metric per observed item and complete hour.
// Its bounds and quantile are fixed at load time. Unlike HourlyMetrics, its
// range contract is aligned and half-open so historical callers cannot admit
// a row from the decision hour by accidentally using an inclusive end bound.
type HourlyCache struct {
	startHour int64
	endHour   int64
	bidQ      float64
	metrics   map[int64][]HourlyMetric
}

// LoadHourlyCache reads aligned, complete hours in [startHour, endHour).
// It scans the raw five-minute rows once and retains only their hourly
// rollups, ordered by timestamp within each item.
func (s *Store) LoadHourlyCache(startHour, endHour int64, bidQ float64) (*HourlyCache, error) {
	if err := validateHourlyRange(startHour, endHour); err != nil {
		return nil, fmt.Errorf("store: load_hourly_cache: %w", err)
	}

	rows, err := s.db.Query(
		`SELECT item_id, ts, avg_high_price, avg_low_price, high_price_volume, low_price_volume
		 FROM five_minute
		 WHERE ts >= ? AND ts < ?
		 ORDER BY item_id ASC, ts ASC`,
		startHour, endHour,
	)
	if err != nil {
		return nil, fmt.Errorf("store: load_hourly_cache: %w", err)
	}
	defer rows.Close()

	metrics := make(map[int64][]HourlyMetric)
	askQ := 1 - bidQ
	var acc hourAccum
	var curItem, curHour int64
	haveGroup := false
	flush := func() {
		if !haveGroup {
			return
		}
		metrics[curItem] = append(metrics[curItem], acc.metric(curHour, askQ, bidQ))
	}

	for rows.Next() {
		var itemID, ts int64
		var avgHigh, avgLow sql.NullInt64
		var highVolume, lowVolume int64
		if err := rows.Scan(&itemID, &ts, &avgHigh, &avgLow, &highVolume, &lowVolume); err != nil {
			return nil, fmt.Errorf("store: scan load_hourly_cache row: %w", err)
		}
		hour := ts - (ts % 3600)
		if !haveGroup || itemID != curItem || hour != curHour {
			flush()
			curItem, curHour = itemID, hour
			haveGroup = true
			acc = hourAccum{}
		}
		acc.add(avgHigh, avgLow, highVolume, lowVolume)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: load_hourly_cache rows: %w", err)
	}
	flush()

	return &HourlyCache{
		startHour: startHour,
		endHour:   endHour,
		bidQ:      bidQ,
		metrics:   metrics,
	}, nil
}

// Slice returns cached complete hours in [startHour, endHour). Both bounds
// must be aligned and contained by the range fixed when the cache loaded.
// A nil itemIDs slice selects every cached item; a non-nil empty slice
// selects none.
func (c *HourlyCache) Slice(startHour, endHour int64, itemIDs []int64, bidQ float64) (map[int64][]HourlyMetric, error) {
	if c == nil {
		return nil, fmt.Errorf("store: slice hourly cache: nil cache")
	}
	if err := validateHourlyRange(startHour, endHour); err != nil {
		return nil, fmt.Errorf("store: slice hourly cache: %w", err)
	}
	if startHour < c.startHour || endHour > c.endHour {
		return nil, fmt.Errorf(
			"store: slice hourly cache: range [%d, %d) is outside cached range [%d, %d)",
			startHour, endHour, c.startHour, c.endHour,
		)
	}
	if bidQ != c.bidQ {
		return nil, fmt.Errorf("store: slice hourly cache: bidQ %g does not match cached bidQ %g", bidQ, c.bidQ)
	}

	out := make(map[int64][]HourlyMetric)
	appendSlice := func(itemID int64) {
		metrics := c.metrics[itemID]
		lo := sort.Search(len(metrics), func(i int) bool { return metrics[i].TS >= startHour })
		hi := sort.Search(len(metrics), func(i int) bool { return metrics[i].TS >= endHour })
		if lo < hi {
			out[itemID] = metrics[lo:hi]
		}
	}
	if itemIDs == nil {
		for itemID := range c.metrics {
			appendSlice(itemID)
		}
		return out, nil
	}
	for _, itemID := range itemIDs {
		appendSlice(itemID)
	}
	return out, nil
}

func validateHourlyRange(startHour, endHour int64) error {
	if startHour%3600 != 0 {
		return fmt.Errorf("start hour %d is not aligned to 3600 seconds", startHour)
	}
	if endHour%3600 != 0 {
		return fmt.Errorf("end hour %d is not aligned to 3600 seconds", endHour)
	}
	if endHour < startHour {
		return fmt.Errorf("end hour %d precedes start hour %d", endHour, startHour)
	}
	return nil
}

// BucketVolume is one five_minute row reduced to the only thing a volume
// ranking reads off it: which item traded in which bucket, and how much
// (both sides summed). Both volume columns are NOT NULL DEFAULT 0 and
// (ts, item_id) is the primary key, so Volume is exact and a bucket
// contributes exactly one row per item.
type BucketVolume struct {
	TS     int64
	ItemID int64
	Volume int64
}

// ScanBucketVolumes streams every five_minute row in [startTS, endTS] as a
// BucketVolume, ascending by ts then item ID, calling fn once per row. It
// stops and returns fn's error if fn returns one.
//
// It is deliberately a stream, not a returned slice, and deliberately raw
// rows rather than an aggregate: its caller (internal/backtest's per-epoch
// top-volume schedule) needs hundreds of OVERLAPPING trailing windows over
// the same span, and a full market.db is ~16M rows. One clustered scan the
// caller slides a window across costs one pass and holds only one lookback
// window in memory, where one GROUP BY per window re-read the same rows
// LookbackHours-many times over.
//
// Ordering is what makes that possible: five_minute is WITHOUT ROWID keyed
// on (ts, item_id), so ascending ts is the table's own clustered order and
// the caller can rely on never seeing a bucket it has already passed.
func (s *Store) ScanBucketVolumes(startTS, endTS int64, fn func(BucketVolume) error) error {
	rows, err := s.db.Query(
		`SELECT ts, item_id, high_price_volume + low_price_volume AS vol
		 FROM five_minute
		 WHERE ts BETWEEN ? AND ?
		 ORDER BY ts ASC, item_id ASC`,
		startTS, endTS,
	)
	if err != nil {
		return fmt.Errorf("store: scan_bucket_volumes: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var bv BucketVolume
		if err := rows.Scan(&bv.TS, &bv.ItemID, &bv.Volume); err != nil {
			return fmt.Errorf("store: scan scan_bucket_volumes row: %w", err)
		}
		if err := fn(bv); err != nil {
			return err
		}
	}
	return rows.Err()
}

// -- Derived coverage --------------------------------------------------
//
// A window is "covered" iff at least minRows rows exist for its ts in
// five_minute, so only windows that actually have data count.

func (s *Store) presentWindows(startTS, endTS int64, minRows int) (map[int64]struct{}, error) {
	rows, err := s.db.Query(
		`SELECT ts FROM five_minute
		 WHERE ts BETWEEN ? AND ?
		 GROUP BY ts HAVING COUNT(*) >= ?`,
		startTS, endTS, minRows,
	)
	if err != nil {
		return nil, fmt.Errorf("store: present_windows: %w", err)
	}
	defer rows.Close()

	out := make(map[int64]struct{})
	for rows.Next() {
		var ts int64
		if err := rows.Scan(&ts); err != nil {
			return nil, fmt.Errorf("store: scan present_windows row: %w", err)
		}
		out[ts] = struct{}{}
	}
	return out, rows.Err()
}

// CoveredWindows returns the globally covered five-minute timestamps over
// [startTS, endTS]. Coverage is a property of collection, not of any one
// item's activity: a timestamp is covered when five_minute contains at least
// minRows rows for that timestamp. minRows of 0 or less uses MinWindowRows.
// The bounds are floored to the five-minute grid, matching
// DerivedMissingWindows.
func (s *Store) CoveredWindows(startTS, endTS int64, minRows int) (map[int64]struct{}, error) {
	if minRows <= 0 {
		minRows = MinWindowRows
	}
	start := startTS - (startTS % BucketSeconds)
	end := endTS - (endTS % BucketSeconds)
	if end < start {
		return map[int64]struct{}{}, nil
	}
	return s.presentWindows(start, end, minRows)
}

// CoveredWindowBounds returns the first and last globally covered five-minute
// timestamps. Both bounds are nil when no timestamp meets the row threshold.
// minRows has the same meaning as in CoveredWindows.
func (s *Store) CoveredWindowBounds(minRows int) (firstTS, lastTS *int64, err error) {
	if minRows <= 0 {
		minRows = MinWindowRows
	}
	query := `SELECT MIN(ts), MAX(ts) FROM five_minute`
	var args []any
	if minRows > 1 {
		query = `SELECT MIN(ts), MAX(ts) FROM (
			SELECT ts FROM five_minute
			GROUP BY ts HAVING COUNT(*) >= ?
		)`
		args = append(args, minRows)
	}
	var first, last sql.NullInt64
	if err := s.db.QueryRow(query, args...).Scan(&first, &last); err != nil {
		return nil, nil, fmt.Errorf("store: covered_window_bounds: %w", err)
	}
	if !first.Valid {
		return nil, nil, nil
	}
	firstValue, lastValue := first.Int64, last.Int64
	return &firstValue, &lastValue, nil
}

// DerivedMissingWindows returns the missing five-minute window timestamps
// over [startTS, endTS], derived from five_minute rather than a bookkeeping
// table. A window is missing when fewer than minRows rows exist for it
// (this preserves the degraded-window re-offer semantics with zero
// bookkeeping). minRows of 0 or less uses MinWindowRows.
func (s *Store) DerivedMissingWindows(startTS, endTS int64, minRows int) ([]int64, error) {
	if minRows <= 0 {
		minRows = MinWindowRows
	}
	start := startTS - (startTS % BucketSeconds)
	end := endTS - (endTS % BucketSeconds)
	if end < start {
		return nil, nil
	}
	present, err := s.CoveredWindows(start, end, minRows)
	if err != nil {
		return nil, err
	}
	var missing []int64
	for ts := start; ts <= end; ts += BucketSeconds {
		if _, ok := present[ts]; !ok {
			missing = append(missing, ts)
		}
	}
	return missing, nil
}

// DerivedCoverageSummary reports coverage over the full five_minute span,
// derived from the data. WindowCount counts only windows with at least
// minRows rows, excluding phantom empty windows. ExpectedWindowCount spans
// first->last observed ts on the five-minute grid. minRows of 0 or less
// uses MinWindowRows.
func (s *Store) DerivedCoverageSummary(minRows int) (CoverageSummary, error) {
	if minRows <= 0 {
		minRows = MinWindowRows
	}
	var firstTS, lastTS sql.NullInt64
	if err := s.db.QueryRow("SELECT MIN(ts), MAX(ts) FROM five_minute").Scan(&firstTS, &lastTS); err != nil {
		return CoverageSummary{}, fmt.Errorf("store: coverage first/last ts: %w", err)
	}
	var rowCount int64
	if err := s.db.QueryRow("SELECT COUNT(*) FROM five_minute").Scan(&rowCount); err != nil {
		return CoverageSummary{}, fmt.Errorf("store: coverage row count: %w", err)
	}
	if !firstTS.Valid {
		return CoverageSummary{RowCount: rowCount}, nil
	}

	var windowCount int64
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM (
			SELECT ts FROM five_minute
			WHERE ts BETWEEN ? AND ?
			GROUP BY ts HAVING COUNT(*) >= ?
		)`,
		firstTS.Int64, lastTS.Int64, minRows,
	).Scan(&windowCount); err != nil {
		return CoverageSummary{}, fmt.Errorf("store: coverage window count: %w", err)
	}

	expectedCount := (lastTS.Int64-firstTS.Int64)/BucketSeconds + 1
	var coverage float64
	if expectedCount != 0 {
		coverage = float64(windowCount) / float64(expectedCount)
	}
	first, last := firstTS.Int64, lastTS.Int64
	return CoverageSummary{
		FirstTS:             &first,
		LastTS:              &last,
		WindowCount:         windowCount,
		ExpectedWindowCount: expectedCount,
		Coverage:            coverage,
		RowCount:            rowCount,
	}, nil
}

// ItemSideRows counts one item's five_minute rows and, per side, the rows
// with a usable observation: a price and at least one unit of volume on that
// side, the rule backtest uses to mark a Holding (bid is the low price, ask
// the high). Every row is at a collected timestamp, since a row is what makes
// a timestamp collected.
type ItemSideRows struct {
	ItemID    int64
	Rows      int64
	BidUsable int64
	AskUsable int64
}

// ItemSideAvailability returns ItemSideRows for every item with any row,
// ordered by item id.
func (s *Store) ItemSideAvailability() ([]ItemSideRows, error) {
	rows, err := s.db.Query(
		`SELECT item_id, COUNT(*),
			SUM(avg_low_price IS NOT NULL AND low_price_volume >= 1),
			SUM(avg_high_price IS NOT NULL AND high_price_volume >= 1)
		 FROM five_minute GROUP BY item_id ORDER BY item_id`)
	if err != nil {
		return nil, fmt.Errorf("store: item_side_availability: %w", err)
	}
	defer rows.Close()
	var out []ItemSideRows
	for rows.Next() {
		var r ItemSideRows
		if err := rows.Scan(&r.ItemID, &r.Rows, &r.BidUsable, &r.AskUsable); err != nil {
			return nil, fmt.Errorf("store: scan item_side_availability row: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// LatestCollectedTimestampAtOrBefore returns the greatest five_minute
// timestamp at or before bound. It returns nil when the DB has no row in
// that range. Historical replay uses this to resolve a requested time bound
// to actual collected data rather than treating an arbitrary epoch second as
// if a market bucket existed there.
func (s *Store) LatestCollectedTimestampAtOrBefore(bound int64) (*int64, error) {
	var latest sql.NullInt64
	if err := s.db.QueryRow(
		"SELECT MAX(ts) FROM five_minute WHERE ts <= ?", bound,
	).Scan(&latest); err != nil {
		return nil, fmt.Errorf("store: latest collected timestamp at or before %d: %w", bound, err)
	}
	if !latest.Valid {
		return nil, nil
	}
	ts := latest.Int64
	return &ts, nil
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	b := make([]byte, 0, n*2-1)
	for i := 0; i < n; i++ {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, '?')
	}
	return string(b)
}
