package journal

import (
	"context"
	"database/sql"
	"fmt"
)

// upgradeV20ToV21 adds Characters and Character capacity: the Character links,
// the Primary character, durable Character slots and assignments. Every
// existing Account starts with no Characters; its free slot is created by its
// first link. No row is backfilled, so the step only creates tables. The
// statements are frozen at version 21.
func upgradeV20ToV21(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	for _, stmt := range []string{
		`CREATE TABLE characters (
    character_id              TEXT NOT NULL PRIMARY KEY,
    user_id                   TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    account_hash              INTEGER NOT NULL CHECK (account_hash <> -1),
    display_name              TEXT CHECK (display_name IS NULL OR length(display_name) BETWEEN 1 AND 64),
    membership                TEXT NOT NULL CHECK (membership IN ('member', 'f2p', 'unknown')),
    membership_observed_at_ms INTEGER CHECK (membership_observed_at_ms IS NULL OR membership_observed_at_ms >= 0),
    linked_at_ms              INTEGER NOT NULL CHECK (linked_at_ms >= 0),
    UNIQUE (user_id, character_id),
    UNIQUE (user_id, account_hash),
    CHECK ((membership = 'unknown') = (membership_observed_at_ms IS NULL))
)`,
		`CREATE TABLE primary_characters (
    user_id      TEXT NOT NULL PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    character_id TEXT NOT NULL,
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
)`,
		`CREATE TABLE character_slots (
    slot_id       TEXT NOT NULL PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    kind          TEXT NOT NULL CHECK (kind IN ('free', 'purchased')),
    created_at_ms INTEGER NOT NULL CHECK (created_at_ms >= 0),
    UNIQUE (user_id, slot_id)
)`,
		`CREATE UNIQUE INDEX character_slots_one_free
    ON character_slots (user_id) WHERE kind = 'free'`,
		`CREATE TABLE character_assignments (
    assignment_id  TEXT NOT NULL PRIMARY KEY,
    user_id        TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    slot_id        TEXT NOT NULL,
    character_id   TEXT NOT NULL,
    assigned_at_ms INTEGER NOT NULL CHECK (assigned_at_ms >= 0),
    ended_at_ms    INTEGER CHECK (ended_at_ms IS NULL OR ended_at_ms >= assigned_at_ms),
    FOREIGN KEY (user_id, slot_id) REFERENCES character_slots (user_id, slot_id),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
)`,
		`CREATE UNIQUE INDEX character_assignments_one_per_character
    ON character_assignments (user_id, character_id) WHERE ended_at_ms IS NULL`,
		`CREATE UNIQUE INDEX character_assignments_one_per_slot
    ON character_assignments (user_id, slot_id) WHERE ended_at_ms IS NULL`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("add characters: %w", err)
		}
	}
	return nil
}
