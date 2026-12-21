package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// characterConnectionSchema holds pending Character connections: what a
// detection saw for an identity the Account has not linked, waiting for the
// Account holder to confirm it on the website.
//
//   - handle_digest is the only durable form of the opaque handle the Plugin
//     carries, so a stolen journal cannot replay one.
//   - user_id, account_hash, display_name and membership bind the context to
//     the Account and to what was detected. Confirmation links exactly that
//     identity, whatever the RuneLite window that started it plays later.
//   - The context is not proof of ownership or payment: confirming needs the
//     owning Account's Browser session, and capacity is checked again then.
//   - confirmed_at_ms, character_id and outcome are set together, once, so a
//     retried confirmation answers what the first one did.
const characterConnectionSchema = `
CREATE TABLE IF NOT EXISTS character_connections (
    handle_digest   TEXT NOT NULL PRIMARY KEY,
    user_id         TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    account_hash    INTEGER NOT NULL CHECK (account_hash <> -1),
    display_name    TEXT CHECK (display_name IS NULL OR length(display_name) BETWEEN 1 AND 64),
    membership      TEXT NOT NULL CHECK (membership IN ('member', 'f2p', 'unknown')),
    created_at_ms   INTEGER NOT NULL CHECK (created_at_ms >= 0),
    expires_at_ms   INTEGER NOT NULL CHECK (expires_at_ms > created_at_ms),
    confirmed_at_ms INTEGER CHECK (confirmed_at_ms IS NULL OR confirmed_at_ms >= created_at_ms),
    character_id    TEXT,
    outcome         TEXT CHECK (outcome IN ('assigned', 'inactive')),
    CHECK ((confirmed_at_ms IS NULL) = (character_id IS NULL) AND (confirmed_at_ms IS NULL) = (outcome IS NULL)),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
);

CREATE INDEX IF NOT EXISTS character_connections_by_expiry
    ON character_connections (user_id, expires_at_ms);
`

// characterConnectionTTL is how long a pending connection lasts, the same
// window a pending Plugin authorization request has.
const characterConnectionTTL = pluginRequestTTL

var (
	// ErrCharacterConnectionUnavailable: no live connection of this Account
	// answers the handle. An unknown handle, another Account's and an
	// expired one are deliberately the same error.
	ErrCharacterConnectionUnavailable = errors.New("journal: character connection is unavailable")
	// ErrCharacterConnectionConflict: the connection's identity is already
	// linked to this Account by something other than this connection.
	ErrCharacterConnectionConflict = errors.New("journal: character connection conflicts with a linked character")
)

// ConnectionOutcome is what confirming a connection does with capacity.
type ConnectionOutcome string

const (
	// ConnectionAssigned: the Character is linked and holds a slot.
	ConnectionAssigned ConnectionOutcome = "assigned"
	// ConnectionInactive: the Character is linked and holds no slot.
	ConnectionInactive ConnectionOutcome = "inactive"
)

// CharacterConnection is a pending or confirmed connection as its Account
// sees it. It carries no external binding.
type CharacterConnection struct {
	// DisplayName is the detected name, "" when none was observed.
	DisplayName string
	Membership  CharacterMembership
	ExpiresAtMs int64
	Confirmed   bool
	// Outcome is what confirming now would do while pending, and what the
	// confirmation did once confirmed.
	Outcome ConnectionOutcome
	// Character is the linked Character once confirmed, nil while pending.
	Character *Character
	// FreeSlotHolder is the Character a free replacement would make Inactive:
	// set only while pending, when confirming would leave the Character
	// Inactive and another Character holds the free slot.
	FreeSlotHolder *Character
	// Slots, SlotCapacity and SlotsAssigned are the Account's capacity now,
	// as CharacterList reports it.
	Slots         []CharacterSlot
	SlotCapacity  int
	SlotsAssigned int
}

// Label is the detected name, or NeutralCharacterLabel when none was observed.
func (c CharacterConnection) Label() string {
	if c.DisplayName == "" {
		return NeutralCharacterLabel
	}
	return c.DisplayName
}

// connectionRow is one stored connection.
type connectionRow struct {
	accountHash int64
	displayName sql.NullString
	membership  string
	createdAtMs int64
	expiresAtMs int64
	characterID sql.NullString
	outcome     sql.NullString
}

// openPendingConnection records a pending connection for a detected identity
// on the caller's transaction, after discarding this Account's expired ones,
// and returns its handle.
func openPendingConnection(ctx context.Context, conn *sql.Conn, userID auth.UserID, hash AccountHash, name string, membership CharacterMembership, nowMs int64) (auth.ConnectionHandle, error) {
	if _, err := conn.ExecContext(ctx, `DELETE FROM character_connections WHERE user_id = ? AND expires_at_ms <= ?`,
		string(userID), nowMs); err != nil {
		return "", fmt.Errorf("journal: discard expired character connections: %w", err)
	}
	handle, err := auth.NewConnectionHandle()
	if err != nil {
		return "", err
	}
	var displayName any
	if name != "" {
		displayName = name
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO character_connections
		(handle_digest, user_id, account_hash, display_name, membership, created_at_ms, expires_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		handle.Hash(), string(userID), hash.value, displayName, string(membership), nowMs, nowMs+characterConnectionTTL); err != nil {
		return "", fmt.Errorf("journal: open character connection: %w", err)
	}
	return handle, nil
}

// Connection reads this Account's connection named by handle. Reading writes
// nothing: a pending connection reports what confirming it now would do.
func (c *Characters) Connection(ctx context.Context, handle auth.ConnectionHandle, nowMs int64) (CharacterConnection, error) {
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CharacterConnection{}, fmt.Errorf("journal: read character connection: %w", err)
	}
	defer tx.Rollback()
	return readConnection(ctx, tx, c.userID, handle, nowMs)
}

// ConfirmConnection links the identity this Account's connection names and
// applies capacity, in one immediate transaction:
//
//   - with AssignOpenSlot, an open slot the Character may take without a
//     reassignment is assigned to it, or it stays Inactive;
//   - with AssignFreeReplacement, it takes the free slot from the
//     Character holding it, which becomes Inactive;
//   - with AssignReassignment, it takes the named purchased slot,
//     ending any assignment on it and restarting its cooldown, and a slot in
//     cooldown is a *CooldownError with nothing linked;
//
// Either replacement first checks the slot's holder against the choice's
// ExpectedHolder, the holder the caller previewed, and a different one is
// ErrFreeSlotChanged or ErrSlotChanged with nothing linked. Capacity is read
// inside the transaction, so of two confirmations racing for the last slot
// exactly one is assigned. A connection already confirmed answers its
// original outcome and makes no connection-specific change. It still settles
// an expired renewal grace period before that read; settlement can change
// billing, retire purchased slots and assign the Primary character to the free
// slot. A
// connection whose identity is already linked some other way is a conflict,
// and an unknown, foreign or expired one is unavailable. The Primary
// character never changes through connection confirmation itself.
func (c *Characters) ConfirmConnection(ctx context.Context, handle auth.ConnectionHandle, choice CapacityChoice, nowMs int64) (CharacterConnection, error) {
	if !choice.Valid() {
		return CharacterConnection{}, fmt.Errorf("journal: unknown assignment choice %q", choice.Choice)
	}
	var out CharacterConnection
	err := withImmediateTx(ctx, c.db, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := expireGrace(ctx, conn, c.userID, nowMs); err != nil {
			return err
		}
		row, err := loadConnection(ctx, conn, c.userID, handle, nowMs)
		if err != nil {
			return err
		}
		if !row.characterID.Valid {
			if err := confirmConnection(ctx, conn, c.userID, handle, row, choice, nowMs); err != nil {
				return err
			}
		}
		out, err = readConnection(ctx, conn, c.userID, handle, nowMs)
		return err
	})
	if err != nil {
		return CharacterConnection{}, err
	}
	return out, nil
}

// confirmConnection links a pending connection's identity and applies the
// chosen capacity in the same transaction. An explicit slot choice remains
// binding even if another slot opened after the preview.
func confirmConnection(ctx context.Context, conn *sql.Conn, userID auth.UserID, handle auth.ConnectionHandle, row connectionRow, choice CapacityChoice, nowMs int64) error {
	var linked bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM characters WHERE user_id = ? AND account_hash = ?)`,
		string(userID), row.accountHash).Scan(&linked); err != nil {
		return fmt.Errorf("journal: resolve character: %w", err)
	}
	if linked {
		return ErrCharacterConnectionConflict
	}
	characterID, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("journal: character id: %w", err)
	}
	var observedAt any
	if row.membership != string(MembershipUnknown) {
		observedAt = row.createdAtMs
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO characters
		(character_id, user_id, account_hash, display_name, membership, membership_observed_at_ms, linked_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		characterID.String(), string(userID), row.accountHash, row.displayName, row.membership, observedAt, nowMs); err != nil {
		return fmt.Errorf("journal: link character: %w", err)
	}
	if _, err := freeSlot(ctx, conn, userID, nowMs); err != nil {
		return err
	}
	outcome := ConnectionInactive
	switch choice.Choice {
	case AssignOpenSlot:
		var slotID string
		err = conn.QueryRowContext(ctx, `SELECT s.slot_id FROM character_slots s WHERE s.user_id = ?`+eligibleOpenSlot+`
			ORDER BY s.kind = 'free' DESC, s.created_at_ms, s.slot_id LIMIT 1`, string(userID)).Scan(&slotID)
		if err == nil {
			if err := insertAssignment(ctx, conn, userID, slotID, characterID.String(), nowMs); err != nil {
				return err
			}
			outcome = ConnectionAssigned
		} else if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("journal: find an open character slot: %w", err)
		}
	case AssignFreeReplacement:
		if _, err := replaceOnFreeSlot(ctx, conn, userID, characterID.String(), choice.ExpectedHolder, nowMs); err != nil {
			return err
		}
		outcome = ConnectionAssigned
	case AssignReassignment:
		if _, err := reassignSlot(ctx, conn, userID, characterID.String(), choice.SlotID, choice.ExpectedHolder, nowMs); err != nil {
			return err
		}
		outcome = ConnectionAssigned
	}
	if _, err := conn.ExecContext(ctx, `UPDATE character_connections
		SET confirmed_at_ms = ?, character_id = ?, outcome = ?
		WHERE handle_digest = ? AND user_id = ? AND confirmed_at_ms IS NULL`,
		nowMs, characterID.String(), string(outcome), handle.Hash(), string(userID)); err != nil {
		return fmt.Errorf("journal: confirm character connection: %w", err)
	}
	return nil
}

// eligibleOpenSlot narrows character_slots s to the slots a confirmation may
// take: none holds a Character now, and taking it is not a reassignment. A
// purchased slot another Character held before needs that explicit choice,
// so only the free slot or a never-held purchased slot qualifies.
const eligibleOpenSlot = `
	AND s.retired_at_ms IS NULL
	AND (s.kind != 'free' OR coalesce((SELECT capacity FROM billing_accounts WHERE user_id=s.user_id),0)=0)
	AND NOT EXISTS (SELECT 1 FROM character_assignments a
		WHERE a.user_id = s.user_id AND a.slot_id = s.slot_id AND a.ended_at_ms IS NULL)
	AND (s.kind = 'free' OR NOT EXISTS (SELECT 1 FROM character_assignments a
		WHERE a.user_id = s.user_id AND a.slot_id = s.slot_id))`

// loadConnection returns this Account's live connection for handle.
func loadConnection(ctx context.Context, q rowQueryer, userID auth.UserID, handle auth.ConnectionHandle, nowMs int64) (connectionRow, error) {
	var row connectionRow
	err := q.QueryRowContext(ctx, `SELECT account_hash, display_name, membership, created_at_ms, expires_at_ms,
			character_id, outcome
		FROM character_connections WHERE handle_digest = ? AND user_id = ? AND expires_at_ms > ?`,
		handle.Hash(), string(userID), nowMs).Scan(&row.accountHash, &row.displayName, &row.membership,
		&row.createdAtMs, &row.expiresAtMs, &row.characterID, &row.outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return connectionRow{}, ErrCharacterConnectionUnavailable
	}
	if err != nil {
		return connectionRow{}, fmt.Errorf("journal: read character connection: %w", err)
	}
	return row, nil
}

// rowQueryer is what a connection and a transaction share for single rows.
type rowQueryer interface {
	rowQuerier
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// readConnection projects this Account's live connection for handle with the
// Account's capacity. A pending connection whose identity is already linked
// is a conflict: confirming it would not link anything.
func readConnection(ctx context.Context, q rowQueryer, userID auth.UserID, handle auth.ConnectionHandle, nowMs int64) (CharacterConnection, error) {
	row, err := loadConnection(ctx, q, userID, handle, nowMs)
	if err != nil {
		return CharacterConnection{}, err
	}
	state, err := loadSlotState(ctx, q, userID, nowMs)
	if err != nil {
		return CharacterConnection{}, err
	}
	out := CharacterConnection{
		DisplayName:   row.displayName.String,
		Membership:    CharacterMembership(row.membership),
		ExpiresAtMs:   row.expiresAtMs,
		Slots:         state.slots,
		SlotCapacity:  state.capacity(),
		SlotsAssigned: state.assigned(),
	}
	if row.characterID.Valid {
		found, err := queryCharacters(ctx, q, state, ` AND c.character_id = ?`, string(userID), row.characterID.String)
		if err != nil {
			return CharacterConnection{}, err
		}
		if len(found) != 1 {
			return CharacterConnection{}, fmt.Errorf("journal: read connected character: %w", sql.ErrNoRows)
		}
		out.Confirmed = true
		out.Outcome = ConnectionOutcome(row.outcome.String)
		out.Character = &found[0]
		return out, nil
	}
	var linked bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM characters WHERE user_id = ? AND account_hash = ?)`,
		string(userID), row.accountHash).Scan(&linked); err != nil {
		return CharacterConnection{}, fmt.Errorf("journal: resolve character: %w", err)
	}
	if linked {
		return CharacterConnection{}, ErrCharacterConnectionConflict
	}
	if state.openToNewCharacter() {
		out.Outcome = ConnectionAssigned
		return out, nil
	}
	out.Outcome = ConnectionInactive
	for _, slot := range state.slots {
		if slot.Kind != SlotFree || slot.CharacterID == "" {
			continue
		}
		holder, err := queryCharacters(ctx, q, state, ` AND c.character_id = ?`, string(userID), slot.CharacterID)
		if err != nil {
			return CharacterConnection{}, err
		}
		if len(holder) == 1 {
			out.FreeSlotHolder = &holder[0]
		}
	}
	return out, nil
}
