package main

// market.go seeds a local deployment's market.db, so a rehearsal can run the
// scheduler's Prefilter over production-sized history. The server reads the
// last evaluate.PrefilterWindowHours of five_minute rows up to its own clock,
// which is the real one, so the copy moves every row forward by the same
// whole hours the fake Wiki moves its corpus: the history then ends where
// the corpus was captured, in the run's present.

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// marketSeedWindow covers the Prefilter's 168-hour window with a day to
// spare for the run's own length.
const marketSeedWindow = 8 * 24 * time.Hour

// fiveMinuteDDL is market.db's five_minute table (internal/store's schema);
// the server applies the rest of its schema when it opens the file.
const fiveMinuteDDL = `CREATE TABLE five_minute (
    ts        INTEGER NOT NULL,
    item_id   INTEGER NOT NULL,
    avg_high_price     INTEGER,
    avg_low_price      INTEGER,
    high_price_volume  INTEGER NOT NULL DEFAULT 0,
    low_price_volume   INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (ts, item_id)
) WITHOUT ROWID`

// seedMarket copies src's five_minute rows from the marketSeedWindow before
// capturedAt into a new market.db at dst, each moved forward by shift
// seconds rounded down to a whole hour, so hourly rollups keep their
// boundaries.
func seedMarket(src, dst string, capturedAt, shift int64) error {
	if _, err := os.Stat(src); err != nil {
		return err
	}
	src, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	shift -= shift % 3600
	db, err := sql.Open("sqlite", dst)
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	from := capturedAt - int64(marketSeedWindow/time.Second)
	if _, err := db.Exec(fiveMinuteDDL); err != nil {
		return err
	}
	uri := (&url.URL{Scheme: "file", Path: src, RawQuery: "mode=ro"}).String()
	if _, err := db.Exec("ATTACH DATABASE ? AS src", uri); err != nil {
		return err
	}
	for _, stmt := range []string{
		fmt.Sprintf(`INSERT INTO five_minute
			SELECT ts + %d, item_id, avg_high_price, avg_low_price, high_price_volume, low_price_volume
			FROM src.five_minute WHERE ts BETWEEN %d AND %d ORDER BY ts, item_id`, shift, from, capturedAt),
		"DETACH DATABASE src",
	} {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}
