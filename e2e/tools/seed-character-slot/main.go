// Command seed-character-slot adds one purchased slot to a disposable QA
// journal for the compiled browser journey. No production route grants slots.
package main

import (
	"database/sql"
	"fmt"
	"os"
	"time"

	_ "modernc.org/sqlite"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "usage: seed-character-slot JOURNAL USER_ID SLOT_ID")
		os.Exit(2)
	}
	db, err := sql.Open("sqlite", os.Args[1])
	if err == nil {
		defer db.Close()
		_, err = db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms)
			VALUES (?, ?, 'purchased', ?)`, os.Args[3], os.Args[2], time.Now().UnixMilli())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
