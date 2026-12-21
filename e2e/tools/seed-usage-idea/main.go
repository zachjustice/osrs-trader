// Command seed-usage-idea opens a Usage window in a disposable QA journal and
// records one served idea in it, standing in for the Recommendation a QA
// deployment cannot serve without market data. The buy that acts on the idea
// still goes through the compiled Offer upload, which records the use.
package main

import (
	"database/sql"
	"fmt"
	"os"
	"time"

	_ "modernc.org/sqlite"
)

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: seed-usage-idea JOURNAL USER_ID CHARACTER_ID ITEM_ID")
		os.Exit(2)
	}
	now := time.Now().UnixMilli()
	db, err := sql.Open("sqlite", os.Args[1])
	if err == nil {
		defer db.Close()
		_, err = db.Exec(`INSERT INTO usage_windows (user_id, opened_at_ms, ends_at_ms) VALUES (?1, ?2, ?2 + 604800000)`,
			os.Args[2], now)
	}
	if err == nil {
		_, err = db.Exec(`INSERT INTO usage_ideas (user_id, window_opened_at_ms, character_id, item_id, first_served_at_ms, last_served_at_ms)
			VALUES (?1, ?2, ?3, ?4, ?2, ?2)`, os.Args[2], now, os.Args[3], os.Args[4])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
