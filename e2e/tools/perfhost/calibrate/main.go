// Command calibrate times a fixed piece of flip's kind of work -- SQLite
// through modernc.org/sqlite, flip's driver, on one Go thread -- and prints
// the seconds it took. calibrate.sh runs it inside the perf host's CPU limit
// to match that limit to production's speed on any machine.
package main

import (
	"database/sql"
	"fmt"
	"os"
	"time"

	_ "modernc.org/sqlite"
)

func main() {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	start := time.Now()
	for range 15 {
		var n int64
		if err := db.QueryRow(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 300000)
			SELECT sum(i % 7) + count(DISTINCT i % 1000) FROM n`).Scan(&n); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	fmt.Printf("%.3f\n", time.Since(start).Seconds())
}
