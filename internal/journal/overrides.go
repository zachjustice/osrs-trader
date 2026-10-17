package journal

import (
	"database/sql"
	"fmt"
)

// ValidOverrides are the only override values flip_overrides.override may
// hold (also enforced by a CHECK constraint in the schema itself).
var ValidOverrides = []string{"not_flip", "force_flip"}

func isValidOverride(v string) bool {
	for _, o := range ValidOverrides {
		if v == o {
			return true
		}
	}
	return false
}

// Overrides owns one Character's flip_overrides rows. Kept separate from
// Offers so that import code (Offers-only) can never touch
// overrides -- they persist across re-imports and server restarts.
type Overrides struct {
	db        *sql.DB
	owner     string
	character string
}

// Overrides returns a fresh repository over this Character's flip_overrides
// rows.
func (u *Portfolio) Overrides() *Overrides {
	return &Overrides{db: u.j.db, owner: string(u.userID), character: u.characterID}
}

// SetOverride sets or clears an override. override == nil deletes the row
// (restores the default heuristic classification). A non-nil value not in
// ValidOverrides is rejected.
func (s *Overrides) SetOverride(uuid string, override *string, updatedAtMs int64) error {
	if override == nil {
		if _, err := s.db.Exec("DELETE FROM flip_overrides WHERE user_id = ? AND character_id = ? AND uuid = ?",
			s.owner, s.character, uuid); err != nil {
			return fmt.Errorf("offers: clear override uuid=%s: %w", uuid, err)
		}
		return nil
	}
	if !isValidOverride(*override) {
		return fmt.Errorf("offers: invalid override %q; expected one of %v or null", *override, ValidOverrides)
	}
	_, err := s.db.Exec(
		`INSERT INTO flip_overrides (user_id, character_id, uuid, override, updated_at_ms)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(user_id, character_id, uuid) DO UPDATE SET
		   override = excluded.override,
		   updated_at_ms = excluded.updated_at_ms`,
		s.owner, s.character, uuid, *override, updatedAtMs,
	)
	if err != nil {
		return fmt.Errorf("offers: set override uuid=%s: %w", uuid, err)
	}
	return nil
}

// AllOverrides returns {uuid: override} for every stored override.
func (s *Overrides) AllOverrides() (map[string]string, error) {
	rows, err := s.db.Query("SELECT uuid, override FROM flip_overrides WHERE user_id = ? AND character_id = ?",
		s.owner, s.character)
	if err != nil {
		return nil, fmt.Errorf("offers: all_overrides: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var uuid, override string
		if err := rows.Scan(&uuid, &override); err != nil {
			return nil, fmt.Errorf("offers: scan override row: %w", err)
		}
		out[uuid] = override
	}
	return out, rows.Err()
}

// NotFlipUUIDs returns the uuids marked not_flip -- the exclusion set for
// FIFO matching.
func (s *Overrides) NotFlipUUIDs() (map[string]bool, error) {
	rows, err := s.db.Query("SELECT uuid FROM flip_overrides WHERE user_id = ? AND character_id = ? AND override = 'not_flip'",
		s.owner, s.character)
	if err != nil {
		return nil, fmt.Errorf("offers: not_flip_uuids: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			return nil, fmt.Errorf("offers: scan not_flip uuid: %w", err)
		}
		out[uuid] = true
	}
	return out, rows.Err()
}
