package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// ErrNoCharacterCapacity: no slot the Character may take without a
// reassignment is open.
var ErrNoCharacterCapacity = errors.New("journal: no open character slot")

// ErrFreeSlotChanged: a free replacement's previewed holder no longer holds
// the free slot, so committing would make a Character Inactive that the
// caller never showed.
var ErrFreeSlotChanged = errors.New("journal: the free slot's holder changed")

// ErrSlotChanged: a reassignment's previewed holder no longer holds the named
// slot, so committing would end an assignment the caller never showed.
var ErrSlotChanged = errors.New("journal: the character slot's holder changed")

// ErrSlotUnavailable: a reassignment names no purchased slot this Account can
// assign now. An unknown slot, another Account's, the free slot and a retired
// one are deliberately the same error.
var ErrSlotUnavailable = errors.New("journal: no such purchased character slot")

// CooldownError refuses switching a purchased slot to another Character
// while its Reassignment cooldown runs. Nothing changed.
type CooldownError struct {
	// DeadlineMs is when the cooldown ends and the slot may switch again.
	DeadlineMs int64
}

func (e *CooldownError) Error() string {
	return fmt.Sprintf("journal: the character slot's reassignment cooldown runs until %d", e.DeadlineMs)
}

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
	// AssignReassignment takes one named purchased slot, ending whichever
	// other Character holds it. Taking it from a last holder other than this
	// Character switches it: refused while its cooldown runs, and otherwise
	// the switch restarts the cooldown.
	AssignReassignment AssignmentChoice = "reassign"
)

// CapacityChoice is one explicit capacity choice with what the caller
// previewed for it.
type CapacityChoice struct {
	Choice AssignmentChoice
	// SlotID names the slot a reassignment takes, and is "" for any other
	// choice.
	SlotID string
	// ExpectedHolder is the Character the caller previewed holding the slot
	// a free replacement or a reassignment takes, "" for an open slot. It is a
	// precondition, never a target; AssignOpenSlot ignores it.
	ExpectedHolder string
}

// Valid reports whether the choice is one the repository applies.
func (c CapacityChoice) Valid() bool {
	switch c.Choice {
	case AssignOpenSlot, AssignFreeReplacement:
		return c.SlotID == ""
	case AssignReassignment:
		return c.SlotID != ""
	}
	return false
}

// AssignmentResult is a Character after an assignment change.
type AssignmentResult struct {
	Character Character
	// ReplacedCharacterID is the Character a free replacement or a
	// reassignment made Inactive, "" when nothing was replaced.
	ReplacedCharacterID string
}

// Assign applies an explicit capacity choice to one of this Account's
// Characters, in one immediate transaction, so of two claims racing for the
// last slot exactly one is assigned. A Character that already holds a slot is
// answered as it stands, so a retry changes nothing. An unknown Character is
// ErrCharacterNotFound; AssignOpenSlot without an eligible open slot is
// ErrNoCharacterCapacity. AssignFreeReplacement and AssignReassignment check
// the slot's holder against the choice's ExpectedHolder first: another holder
// is ErrFreeSlotChanged or ErrSlotChanged and nothing changes. A reassignment
// of a slot in cooldown is a *CooldownError. The Primary character never
// changes.
func (c *Characters) Assign(ctx context.Context, characterID string, choice CapacityChoice, nowMs int64) (AssignmentResult, error) {
	if !choice.Valid() {
		return AssignmentResult{}, fmt.Errorf("journal: unknown assignment choice %q", choice.Choice)
	}
	var out AssignmentResult
	err := withImmediateTx(ctx, c.db, func(ctx context.Context, conn *sql.Conn) error {
		character, err := readOwnedCharacter(ctx, conn, c.userID, characterID, nowMs)
		if err != nil {
			return err
		}
		if character.Access != AccessActive {
			switch choice.Choice {
			case AssignOpenSlot:
				err = assignOpenSlot(ctx, conn, c.userID, characterID, nowMs)
			case AssignFreeReplacement:
				out.ReplacedCharacterID, err = replaceOnFreeSlot(ctx, conn, c.userID, characterID, choice.ExpectedHolder, nowMs)
			case AssignReassignment:
				out.ReplacedCharacterID, err = reassignSlot(ctx, conn, c.userID, characterID, choice.SlotID, choice.ExpectedHolder, nowMs)
			}
			if err != nil {
				return err
			}
		}
		out.Character, err = readCharacter(ctx, conn, c.userID, characterID, nowMs)
		return err
	})
	if err != nil {
		return AssignmentResult{}, err
	}
	return out, nil
}

// Release ends a Character's assignment. Its link, its Portfolio and the
// slot's ended assignment record stay, so the slot remembers its last holder
// and its cooldown: reconnecting the same Character later leaves the deadline
// where it is. Detection never restores a released assignment. Releasing a
// Character without one changes nothing.
func (c *Characters) Release(ctx context.Context, characterID string, nowMs int64) (Character, error) {
	var out Character
	err := withImmediateTx(ctx, c.db, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := readOwnedCharacter(ctx, conn, c.userID, characterID, nowMs); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms = max(?, assigned_at_ms)
			WHERE user_id = ? AND character_id = ? AND ended_at_ms IS NULL`,
			nowMs, string(c.userID), characterID); err != nil {
			return fmt.Errorf("journal: release character: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE billing_purchases SET target_superseded=1
			WHERE user_id=? AND target_character_id=? AND status='pending'`, c.userID, characterID); err != nil {
			return fmt.Errorf("journal: supersede pending purchase target: %w", err)
		}
		// A paid increase whose target still waits for its Subscription's
		// capacity is released too: the release is the later explicit choice.
		if _, err := conn.ExecContext(ctx, `UPDATE billing_increases SET target_state='superseded' WHERE user_id=? AND target_character_id=? AND status IN ('pending','completed') AND target_state='open'`, c.userID, characterID); err != nil {
			return err
		}
		var err error
		out, err = readCharacter(ctx, conn, c.userID, characterID, nowMs)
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
		var owned bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM characters WHERE user_id = ? AND character_id = ?)`,
			string(c.userID), characterID).Scan(&owned); err != nil {
			return fmt.Errorf("journal: resolve character: %w", err)
		}
		if !owned {
			return ErrCharacterNotFound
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
func readOwnedCharacter(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID string, nowMs int64) (Character, error) {
	found, err := findCharacter(ctx, conn, userID, characterID, nowMs)
	if err != nil {
		return Character{}, err
	}
	if found == nil {
		return Character{}, ErrCharacterNotFound
	}
	return *found, nil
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
		AND s.retired_at_ms IS NULL
		AND (s.kind != 'free' OR coalesce((SELECT capacity FROM billing_accounts WHERE user_id=?1),0)=0)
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
	var billed int
	if err := conn.QueryRowContext(ctx, `SELECT coalesce((SELECT capacity FROM billing_accounts WHERE user_id=?),0)`, userID).Scan(&billed); err != nil {
		return "", err
	}
	if billed > 0 {
		return "", ErrNoCharacterCapacity
	}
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

// reassignSlot assigns the Character the named purchased slot, ending the
// assignment of any other Character on it, and returns the Character it
// replaced, "" when the slot was open. The holder is checked against
// expectedHolder before anything ends. Taking the slot from a last holder
// other than this Character is a switch: refused with a *CooldownError while
// the slot's cooldown runs, and otherwise it restarts that cooldown. Taking a
// never-held slot, or reconnecting its last holder, leaves the clock alone.
func reassignSlot(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID, slotID, expectedHolder string, nowMs int64) (string, error) {
	var cooldown sql.NullInt64
	var holder, last sql.NullString
	err := conn.QueryRowContext(ctx, `SELECT s.cooldown_ends_at_ms,
			(SELECT a.character_id FROM character_assignments a
				WHERE a.user_id = s.user_id AND a.slot_id = s.slot_id AND a.ended_at_ms IS NULL),
			`+lastSlotHolder+`
		FROM character_slots s
		WHERE s.user_id = ? AND s.slot_id = ? AND s.kind = 'purchased' AND s.retired_at_ms IS NULL`,
		string(userID), slotID).Scan(&cooldown, &holder, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrSlotUnavailable
	}
	if err != nil {
		return "", fmt.Errorf("journal: read the character slot: %w", err)
	}
	if holder.String != expectedHolder {
		return "", ErrSlotChanged
	}
	switching := last.Valid && last.String != characterID
	if switching && cooldown.Valid && cooldown.Int64 > nowMs {
		return "", &CooldownError{DeadlineMs: cooldown.Int64}
	}
	if holder.Valid {
		if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms = max(?, assigned_at_ms)
			WHERE user_id = ? AND slot_id = ? AND ended_at_ms IS NULL`, nowMs, string(userID), slotID); err != nil {
			return "", fmt.Errorf("journal: end the character slot's assignment: %w", err)
		}
	}
	if err := insertAssignment(ctx, conn, userID, slotID, characterID, nowMs); err != nil {
		return "", err
	}
	if switching {
		if _, err := conn.ExecContext(ctx, `UPDATE character_slots SET cooldown_ends_at_ms = ?
			WHERE user_id = ? AND slot_id = ?`, nowMs+ReassignmentCooldownMs, string(userID), slotID); err != nil {
			return "", fmt.Errorf("journal: start the reassignment cooldown: %w", err)
		}
	}
	return holder.String, nil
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
