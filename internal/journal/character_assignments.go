package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/zachjustice/osrs-trader/internal/auth"
)

// ErrNoCharacterCapacity: no slot the Character may take without a
// reassignment is open.
var ErrNoCharacterCapacity = errors.New("journal: no open character slot")

// ErrFreeSlotChanged: a free replacement's previewed holder no longer holds
// the free slot, so committing would make a Character Inactive that the
// caller never showed.
var ErrFreeSlotChanged = errors.New("journal: the free slot's holder changed")

// AssignmentChoice is the explicit capacity choice an Account holder makes.
type AssignmentChoice string

const (
	// AssignOpenSlot takes an open slot the Character may hold without a
	// reassignment: the free slot, a purchased slot no Character has held, or
	// a purchased slot this Character held last.
	AssignOpenSlot AssignmentChoice = "assign"
	// AssignFreeReplacement takes the free slot, ending whichever other
	// Character holds it. The free slot has no cooldown.
	AssignFreeReplacement AssignmentChoice = "free_replace"
)

// Valid reports whether the choice is one the repository applies.
func (c AssignmentChoice) Valid() bool {
	return c == AssignOpenSlot || c == AssignFreeReplacement
}

// AssignmentResult is a Character after an assignment change.
type AssignmentResult struct {
	Character Character
	// ReplacedCharacterID is the Character a free replacement made Inactive,
	// "" when nothing was replaced.
	ReplacedCharacterID string
}

// Assign applies an explicit capacity choice to one of this Account's
// Characters, in one immediate transaction, so of two claims racing for the
// last slot exactly one is assigned. A Character that already holds a slot is
// answered as it stands, so a retry changes nothing. An unknown Character is
// ErrCharacterNotFound; AssignOpenSlot without an eligible open slot is
// ErrNoCharacterCapacity. AssignFreeReplacement takes expectedHolder, the
// Character the caller previewed on the free slot ("" for an open slot), as a
// precondition: another holder is ErrFreeSlotChanged and nothing changes.
// AssignOpenSlot ignores it. The Primary character never changes.
func (c *Characters) Assign(ctx context.Context, characterID string, choice AssignmentChoice, expectedHolder string, nowMs int64) (AssignmentResult, error) {
	if !choice.Valid() {
		return AssignmentResult{}, fmt.Errorf("journal: unknown assignment choice %q", choice)
	}
	var out AssignmentResult
	err := withImmediateTx(ctx, c.db, func(ctx context.Context, conn *sql.Conn) error {
		character, err := readOwnedCharacter(ctx, conn, c.userID, characterID)
		if err != nil {
			return err
		}
		if character.Access != AccessActive {
			switch choice {
			case AssignOpenSlot:
				err = assignOpenSlot(ctx, conn, c.userID, characterID, nowMs)
			case AssignFreeReplacement:
				out.ReplacedCharacterID, err = replaceOnFreeSlot(ctx, conn, c.userID, characterID, expectedHolder, nowMs)
			}
			if err != nil {
				return err
			}
		}
		out.Character, err = readCharacter(ctx, conn, c.userID, characterID)
		return err
	})
	if err != nil {
		return AssignmentResult{}, err
	}
	return out, nil
}

// Release ends a Character's assignment. Its link, its Portfolio and the
// slot's ended assignment record stay, so the slot remembers its last holder
// and any clock. Detection never restores a released assignment. Releasing a
// Character without one changes nothing.
func (c *Characters) Release(ctx context.Context, characterID string, nowMs int64) (Character, error) {
	var out Character
	err := withImmediateTx(ctx, c.db, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := readOwnedCharacter(ctx, conn, c.userID, characterID); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms = max(?, assigned_at_ms)
			WHERE user_id = ? AND character_id = ? AND ended_at_ms IS NULL`,
			nowMs, string(c.userID), characterID); err != nil {
			return fmt.Errorf("journal: release character: %w", err)
		}
		var err error
		out, err = readCharacter(ctx, conn, c.userID, characterID)
		return err
	})
	if err != nil {
		return Character{}, err
	}
	return out, nil
}

// SetPrimary makes one of this Account's Characters the Primary character.
// Nothing else changes: no assignment, and no view a client has open.
func (c *Characters) SetPrimary(ctx context.Context, characterID string) error {
	return withImmediateTx(ctx, c.db, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := readOwnedCharacter(ctx, conn, c.userID, characterID); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO primary_characters (user_id, character_id) VALUES (?, ?)
			ON CONFLICT (user_id) DO UPDATE SET character_id = excluded.character_id`,
			string(c.userID), characterID); err != nil {
			return fmt.Errorf("journal: set primary character: %w", err)
		}
		return nil
	})
}

// readOwnedCharacter is readCharacter with an unknown Character reported as
// ErrCharacterNotFound.
func readOwnedCharacter(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID string) (Character, error) {
	found, err := queryCharacters(ctx, conn, ` AND c.character_id = ?`, string(userID), characterID)
	if err != nil {
		return Character{}, err
	}
	if len(found) != 1 {
		return Character{}, ErrCharacterNotFound
	}
	return found[0], nil
}

// assignOpenSlot assigns the Character an open slot it may take without a
// reassignment, preferring a purchased slot it held last so it does not
// occupy the free slot another Character could use.
func assignOpenSlot(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID string, nowMs int64) error {
	if _, err := freeSlot(ctx, conn, userID, nowMs); err != nil {
		return err
	}
	var slotID string
	err := conn.QueryRowContext(ctx, `SELECT s.slot_id FROM character_slots s WHERE s.user_id = ?1
		AND NOT EXISTS (SELECT 1 FROM character_assignments a
			WHERE a.user_id = s.user_id AND a.slot_id = s.slot_id AND a.ended_at_ms IS NULL)
		AND (s.kind = 'free' OR coalesce(`+lastSlotHolder+`, ?2) = ?2)
		ORDER BY coalesce(`+lastSlotHolder+` = ?2, 0) DESC, s.kind = 'free' DESC, s.created_at_ms, s.slot_id
		LIMIT 1`, string(userID), characterID).Scan(&slotID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoCharacterCapacity
	}
	if err != nil {
		return fmt.Errorf("journal: find an open character slot: %w", err)
	}
	return insertAssignment(ctx, conn, userID, slotID, characterID, nowMs)
}

// lastSlotHolder is the Character slot s was assigned to most recently, NULL
// for a slot never held.
const lastSlotHolder = `(SELECT a.character_id FROM character_assignments a
	WHERE a.user_id = s.user_id AND a.slot_id = s.slot_id
	ORDER BY a.assigned_at_ms DESC, a.rowid DESC LIMIT 1)`

// replaceOnFreeSlot ends the free slot's current assignment, if another
// Character holds it, and assigns the slot to this Character. It returns the
// Character it replaced, "" when the slot was open. The holder is checked
// against expectedHolder before anything ends, so a preview made stale by
// another tab is ErrFreeSlotChanged rather than a replacement of a Character
// the caller never saw.
func replaceOnFreeSlot(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID, expectedHolder string, nowMs int64) (string, error) {
	slotID, err := freeSlot(ctx, conn, userID, nowMs)
	if err != nil {
		return "", err
	}
	var holder string
	err = conn.QueryRowContext(ctx, `SELECT character_id FROM character_assignments
		WHERE user_id = ? AND slot_id = ? AND ended_at_ms IS NULL`, string(userID), slotID).Scan(&holder)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("journal: read the free slot's holder: %w", err)
	}
	if holder != expectedHolder {
		return "", ErrFreeSlotChanged
	}
	var replaced string
	err = conn.QueryRowContext(ctx, `UPDATE character_assignments SET ended_at_ms = max(?, assigned_at_ms)
		WHERE user_id = ? AND slot_id = ? AND ended_at_ms IS NULL RETURNING character_id`,
		nowMs, string(userID), slotID).Scan(&replaced)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("journal: end the free slot's assignment: %w", err)
	}
	if err := insertAssignment(ctx, conn, userID, slotID, characterID, nowMs); err != nil {
		return "", err
	}
	return replaced, nil
}

// insertAssignment records the Character's new effective assignment to slotID.
func insertAssignment(ctx context.Context, conn *sql.Conn, userID auth.UserID, slotID, characterID string, nowMs int64) error {
	assignmentID, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("journal: assignment id: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO character_assignments
		(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES (?, ?, ?, ?, ?)`,
		assignmentID.String(), string(userID), slotID, characterID, nowMs); err != nil {
		return fmt.Errorf("journal: assign character: %w", err)
	}
	return nil
}
