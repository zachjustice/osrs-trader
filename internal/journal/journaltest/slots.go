package journaltest

import (
	"database/sql"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// Purchased Character slots come from the paid-access stage, which this build
// does not have, so tests seed them here: straight into the journal, as that
// stage's own writes will, without a route that a deployment could reach.
// Each helper takes an open journal db with foreign keys on.

// SeedPurchasedSlot gives the Account a purchased Character slot no Character
// has held.
func SeedPurchasedSlot(tb testing.TB, db *sql.DB, userID auth.UserID, slotID string, createdAtMs int64) {
	tb.Helper()
	if _, err := db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES (?, ?, 'purchased', ?)`,
		slotID, string(userID), createdAtMs); err != nil {
		tb.Fatalf("journaltest: seed purchased slot %s: %v", slotID, err)
	}
}

// RetireSlot takes a purchased slot out of the Account's capacity, as a
// capacity reduction will: the Character on it loses its assignment, and the
// slot keeps its identity, its assignment history and its cooldown.
func RetireSlot(tb testing.TB, db *sql.DB, userID auth.UserID, slotID string, atMs int64) {
	tb.Helper()
	tx, err := db.Begin()
	if err != nil {
		tb.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE character_assignments SET ended_at_ms = max(?, assigned_at_ms)
		WHERE user_id = ? AND slot_id = ? AND ended_at_ms IS NULL`, atMs, string(userID), slotID); err != nil {
		tb.Fatalf("journaltest: end slot %s's assignment: %v", slotID, err)
	}
	mustChangeOne(tb, tx, `UPDATE character_slots SET retired_at_ms = ?
		WHERE user_id = ? AND slot_id = ? AND kind = 'purchased' AND retired_at_ms IS NULL`, atMs, string(userID), slotID)
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
}

// RestoreSlot returns a retired slot to the Account's capacity, with the
// identity, last holder and cooldown it had. It assigns nothing.
func RestoreSlot(tb testing.TB, db *sql.DB, userID auth.UserID, slotID string) {
	tb.Helper()
	mustChangeOne(tb, db, `UPDATE character_slots SET retired_at_ms = NULL
		WHERE user_id = ? AND slot_id = ? AND retired_at_ms IS NOT NULL`, string(userID), slotID)
}

func mustChangeOne(tb testing.TB, db interface {
	Exec(query string, args ...any) (sql.Result, error)
}, query string, args ...any) {
	tb.Helper()
	res, err := db.Exec(query, args...)
	if err != nil {
		tb.Fatalf("journaltest: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		tb.Fatalf("journaltest: changed %d slots, want 1 (%v)", n, err)
	}
}
