package harness

import (
	"crypto/sha1"
	"database/sql"
	"fmt"
	"testing"
)

// CharacterOf is the Character SeedCharacter links to userID. It is derived
// from the Account, so two Accounts never share one and a test can name the
// Character before seeding it.
func CharacterOf(userID string) string {
	sum := sha1.Sum([]byte("character:" + userID))
	sum[6] = sum[6]&0x0f | 0x50
	sum[8] = sum[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

// CharacterPath is a Portfolio route under userID's seeded Character: suffix
// is what follows /api/characters/{character_id}, such as "/offers".
func CharacterPath(userID, suffix string) string {
	return "/api/characters/" + CharacterOf(userID) + suffix
}

// SeedCharacter links userID's one Character (CharacterOf) the way the
// Account's first detection would: Primary, on the free slot. The Account
// must already exist; seeding it again is a no-op.
func (w *Workdir) SeedCharacter(t *testing.T, userID string) string {
	t.Helper()
	db := OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	return SeedCharacterRows(t, db, userID)
}

// SeedCharacterRows is SeedCharacter over an open journal.
func SeedCharacterRows(t *testing.T, db *sql.DB, userID string) string {
	t.Helper()
	character := CharacterOf(userID)
	for _, stmt := range []string{
		`INSERT OR IGNORE INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
			VALUES (?2, ?1, 1, 'Seeded', 'unknown', 1)`,
		`INSERT OR IGNORE INTO primary_characters (user_id, character_id) VALUES (?1, ?2)`,
		`INSERT OR IGNORE INTO character_slots (slot_id, user_id, kind, created_at_ms) VALUES ('free:' || ?1, ?1, 'free', 1)`,
		`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms)
			SELECT 'seeded:' || ?2, ?1, 'free:' || ?1, ?2, 1
			WHERE NOT EXISTS (SELECT 1 FROM character_assignments WHERE user_id = ?1 AND ended_at_ms IS NULL)`,
	} {
		if _, err := db.Exec(stmt, userID, character); err != nil {
			t.Fatalf("seed character for %s: %v", userID, err)
		}
	}
	return character
}
