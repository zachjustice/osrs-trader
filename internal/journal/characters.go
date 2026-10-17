package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/zachjustice/osrs-trader/internal/auth"
)

// characterSchema holds an Account's Characters and its Character capacity.
//
//   - characters is one row per Character link. character_id is the opaque,
//     server-generated identity every client uses; account_hash is the
//     external binding to RuneLite's account hash and never leaves this
//     package. The binding is unique within an Account and deliberately not
//     across Accounts (ownership disputes are out of scope), so two Accounts
//     may each link the same game identity. display_name is NULL until a name
//     is observed; observed membership is 'unknown' until the game reports
//     it, and only then carries its observation time.
//   - primary_characters names at most one Primary character per Account.
//   - character_slots is durable capacity. The free slot is created by the
//     first link that needs it and never removed, and the partial unique
//     index allows one per Account. 'purchased' slots exist in the schema
//     only; nothing in this build grants one.
//   - character_assignments keeps current and previous assignments; ended_at_ms
//     closes one. The two partial unique indexes are the capacity invariant:
//     at most one effective assignment per Character and one Character per
//     slot, whatever the transaction ordering.
//
// Every relationship is a composite key carrying user_id at both ends, so even
// hand-written SQL cannot assign one Account's slot to another Account's
// Character.
const characterSchema = `
CREATE TABLE IF NOT EXISTS characters (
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
);

CREATE TABLE IF NOT EXISTS primary_characters (
    user_id      TEXT NOT NULL PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    character_id TEXT NOT NULL,
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
);

CREATE TABLE IF NOT EXISTS character_slots (
    slot_id       TEXT NOT NULL PRIMARY KEY,
    user_id       TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    kind          TEXT NOT NULL CHECK (kind IN ('free', 'purchased')),
    created_at_ms INTEGER NOT NULL CHECK (created_at_ms >= 0),
    UNIQUE (user_id, slot_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS character_slots_one_free
    ON character_slots (user_id) WHERE kind = 'free';

CREATE TABLE IF NOT EXISTS character_assignments (
    assignment_id  TEXT NOT NULL PRIMARY KEY,
    user_id        TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    slot_id        TEXT NOT NULL,
    character_id   TEXT NOT NULL,
    assigned_at_ms INTEGER NOT NULL CHECK (assigned_at_ms >= 0),
    ended_at_ms    INTEGER CHECK (ended_at_ms IS NULL OR ended_at_ms >= assigned_at_ms),
    FOREIGN KEY (user_id, slot_id) REFERENCES character_slots (user_id, slot_id),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS character_assignments_one_per_character
    ON character_assignments (user_id, character_id) WHERE ended_at_ms IS NULL;

CREATE UNIQUE INDEX IF NOT EXISTS character_assignments_one_per_slot
    ON character_assignments (user_id, slot_id) WHERE ended_at_ms IS NULL;
`

// AccountHash is RuneLite's account hash for one ordinary-game identity: the
// external binding of a Character. Its value is unexported and its formatting
// is redacted, so a hash that reaches a log line, an error or a JSON response
// by accident prints nothing usable.
type AccountHash struct {
	value int64
}

// ErrInvalidAccountHash rejects a hash that is not the canonical decimal
// spelling of a Java long, or is RuneLite's unavailable value -1. It never
// carries the presented text.
var ErrInvalidAccountHash = errors.New("journal: account hash must be the canonical decimal spelling of a 64-bit integer other than -1")

// ParseAccountHash accepts exactly the canonical decimal spelling of a signed
// 64-bit integer: no sign other than a leading minus, no leading zeros, no
// "-0", no whitespace. A JavaScript client cannot hold every Java long as a
// number, so the hash travels as this string and only this spelling of each
// value is accepted.
func ParseAccountHash(s string) (AccountHash, error) {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil || strconv.FormatInt(v, 10) != s || v == -1 {
		return AccountHash{}, ErrInvalidAccountHash
	}
	return AccountHash{value: v}, nil
}

func (AccountHash) String() string   { return "[account hash]" }
func (AccountHash) GoString() string { return "[account hash]" }

// MarshalJSON refuses: the hash is never part of a response.
func (AccountHash) MarshalJSON() ([]byte, error) {
	return nil, errors.New("journal: an account hash is never serialized")
}

// CharacterMembership is a Character's last observed OSRS membership.
type CharacterMembership string

const (
	MembershipMember  CharacterMembership = "member"
	MembershipF2P     CharacterMembership = "f2p"
	MembershipUnknown CharacterMembership = "unknown"
)

func (m CharacterMembership) valid() bool {
	return m == MembershipMember || m == MembershipF2P || m == MembershipUnknown
}

// SlotKind names where a Character slot's capacity comes from.
type SlotKind string

const (
	SlotFree      SlotKind = "free"
	SlotPurchased SlotKind = "purchased"
)

// CharacterAccess is whether a linked Character may use the app now.
type CharacterAccess string

const (
	// AccessActive: the Character holds an effective assignment.
	AccessActive CharacterAccess = "active"
	// AccessNoCapacity: inactive, and every slot is assigned to another Character.
	AccessNoCapacity CharacterAccess = "no_capacity"
	// AccessUnassigned: inactive while capacity is free. An assignment that was
	// released stays released until the Account holder chooses otherwise.
	AccessUnassigned CharacterAccess = "unassigned"
)

// MaxCharacterDisplayNameRunes bounds an observed display name. OSRS names
// are far shorter; the bound only keeps a label a label.
const MaxCharacterDisplayNameRunes = 64

// ErrInvalidCharacterDetection rejects a detection whose name, membership or
// time cannot be stored. It never carries the presented values.
var ErrInvalidCharacterDetection = errors.New("journal: invalid character detection")

// CharacterDetection is what the Plugin observed for the logged-in Character.
// DisplayName is "" when no name was observed; Membership is
// MembershipUnknown until the game's membership signal has settled.
type CharacterDetection struct {
	AccountHash AccountHash
	DisplayName string
	Membership  CharacterMembership
	NowMs       int64
}

// NormalizeCharacterDisplayName trims an observed name and reports whether it
// can be stored: at most MaxCharacterDisplayNameRunes runes, valid UTF-8 and
// no control characters. An empty result means no name was observed.
func NormalizeCharacterDisplayName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	if !utf8.ValidString(name) || utf8.RuneCountInString(name) > MaxCharacterDisplayNameRunes {
		return "", false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return name, true
}

// Character is one linked Character as the Account sees it. It carries no
// external binding.
type Character struct {
	CharacterID string
	// DisplayName is "" while no name has been observed.
	DisplayName string
	Primary     bool
	LinkedAtMs  int64
	Membership  CharacterMembership
	// MembershipObservedAtMs is nil while Membership is MembershipUnknown.
	MembershipObservedAtMs *int64
	Access                 CharacterAccess
	// SlotKind is the kind of the slot assigned to the Character, "" when inactive.
	SlotKind SlotKind
	// ReassignmentDeadlineMs is when its slot may next be reassigned, nil while
	// there is no wait. No slot kind carries a wait in this build.
	ReassignmentDeadlineMs *int64
}

// NeutralCharacterLabel stands in for a display name until one is observed.
const NeutralCharacterLabel = "Unnamed character"

// Label is the Character's display name, or NeutralCharacterLabel while none
// has been observed.
func (c Character) Label() string {
	if c.DisplayName == "" {
		return NeutralCharacterLabel
	}
	return c.DisplayName
}

// CharacterList is an Account's Characters with its Character capacity.
// SlotCapacity counts every slot the Account can assign, including the free
// slot before the first link creates it; SlotsAssigned counts those holding a
// Character now.
type CharacterList struct {
	// Characters lists the Primary character first, then by link time.
	Characters    []Character
	SlotCapacity  int
	SlotsAssigned int
}

// DetectionOutcome is what a detection did for the Account.
type DetectionOutcome int

const (
	// DetectionAssigned: the Character is linked and holds an assignment.
	DetectionAssigned DetectionOutcome = iota + 1
	// DetectionInactive: the Character is linked and holds no assignment.
	DetectionInactive
	// DetectionConfirmationNeeded: the identity is not linked and the Account
	// already has Characters; nothing is linked or assigned, and a pending
	// connection opens for the website to confirm.
	DetectionConfirmationNeeded
)

// CharacterDetectionResult is Detect's answer. Character is nil exactly when
// the outcome is DetectionConfirmationNeeded, and ConnectionHandle is set
// exactly then: it names the pending connection the website confirms. Linked
// reports that this call created the link (the Account's first automatic
// connection).
type CharacterDetectionResult struct {
	Outcome          DetectionOutcome
	Character        *Character
	Linked           bool
	ConnectionHandle auth.ConnectionHandle
}

// Characters is the Account repository's Character list and capacity.
type Characters struct {
	db     *sql.DB
	userID auth.UserID
}

// Characters returns the repository for this Account's Characters.
func (u *UserJournal) Characters() *Characters {
	return &Characters{db: u.j.db, userID: u.userID}
}

// HasAssignment reports whether this Account's Character currently holds a
// slot. Advice routes read it on every request rather than caching it, so a
// lost assignment applies to the next request.
func (c *Characters) HasAssignment(ctx context.Context, characterID string) (bool, error) {
	var assigned bool
	err := c.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM character_assignments
		WHERE user_id = ? AND character_id = ? AND ended_at_ms IS NULL)`,
		string(c.userID), characterID).Scan(&assigned)
	if err != nil {
		return false, fmt.Errorf("journal: check character assignment: %w", err)
	}
	return assigned, nil
}

// List returns every Character of this Account, with its slot capacity and
// occupancy, from one snapshot.
func (c *Characters) List(ctx context.Context) (CharacterList, error) {
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CharacterList{}, fmt.Errorf("journal: list characters: %w", err)
	}
	defer tx.Rollback()
	characters, err := queryCharacters(ctx, tx,
		` ORDER BY 6 DESC, c.linked_at_ms, c.character_id`, string(c.userID))
	if err != nil {
		return CharacterList{}, err
	}
	list := CharacterList{Characters: characters}
	if err := tx.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM character_slots WHERE user_id = ?1)
				+ NOT EXISTS (SELECT 1 FROM character_slots WHERE user_id = ?1 AND kind = 'free'),
			(SELECT count(*) FROM character_assignments WHERE user_id = ?1 AND ended_at_ms IS NULL)`,
		string(c.userID)).Scan(&list.SlotCapacity, &list.SlotsAssigned); err != nil {
		return CharacterList{}, fmt.Errorf("journal: count character slots: %w", err)
	}
	return list, nil
}

// Detect resolves a detected identity within this Account, in one immediate
// transaction:
//
//   - a linked identity refreshes its observed name and membership (a missing
//     name and an unknown membership change nothing) and reports its access;
//     no assignment changes, so a released assignment stays released;
//   - an unlinked identity on an Account with no Characters is linked, made
//     the Primary character and assigned the Account's free slot together;
//   - an unlinked identity on an Account that already has Characters links
//     nothing and needs confirmation: it opens a pending connection bound to
//     the Account and to what was detected, for the website to confirm.
//
// IMMEDIATE serializes two first detections, so exactly one links and the
// other finds a Character already there; a retry for the same identity finds
// its own.
func (c *Characters) Detect(ctx context.Context, d CharacterDetection) (CharacterDetectionResult, error) {
	name, ok := NormalizeCharacterDisplayName(d.DisplayName)
	if !ok || !d.Membership.valid() || d.NowMs < 0 {
		return CharacterDetectionResult{}, ErrInvalidCharacterDetection
	}
	var result CharacterDetectionResult
	err := withImmediateTx(ctx, c.db, func(ctx context.Context, conn *sql.Conn) error {
		var characterID string
		err := conn.QueryRowContext(ctx, `SELECT character_id FROM characters
			WHERE user_id = ? AND account_hash = ?`, string(c.userID), d.AccountHash.value).Scan(&characterID)
		switch {
		case err == nil:
			if err := refreshObservation(ctx, conn, c.userID, characterID, name, d.Membership, d.NowMs); err != nil {
				return err
			}
		case errors.Is(err, sql.ErrNoRows):
			var linked int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM characters WHERE user_id = ?`,
				string(c.userID)).Scan(&linked); err != nil {
				return fmt.Errorf("journal: count characters: %w", err)
			}
			if linked > 0 {
				handle, err := openPendingConnection(ctx, conn, c.userID, d.AccountHash, name, d.Membership, d.NowMs)
				if err != nil {
					return err
				}
				result = CharacterDetectionResult{Outcome: DetectionConfirmationNeeded, ConnectionHandle: handle}
				return nil
			}
			characterID, err = linkFirstCharacter(ctx, conn, c.userID, d.AccountHash, name, d.Membership, d.NowMs)
			if err != nil {
				return err
			}
			result.Linked = true
		default:
			return fmt.Errorf("journal: resolve character: %w", err)
		}
		character, err := readCharacter(ctx, conn, c.userID, characterID)
		if err != nil {
			return err
		}
		result.Character = &character
		result.Outcome = DetectionInactive
		if character.Access == AccessActive {
			result.Outcome = DetectionAssigned
		}
		return nil
	})
	if err != nil {
		return CharacterDetectionResult{}, err
	}
	return result, nil
}

// refreshObservation applies what a detection observed to a linked Character.
// Only an observed name and a settled membership overwrite stored values.
func refreshObservation(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID, name string, membership CharacterMembership, nowMs int64) error {
	if name != "" {
		if _, err := conn.ExecContext(ctx, `UPDATE characters SET display_name = ?
			WHERE user_id = ? AND character_id = ?`, name, string(userID), characterID); err != nil {
			return fmt.Errorf("journal: refresh character name: %w", err)
		}
	}
	if membership != MembershipUnknown {
		if _, err := conn.ExecContext(ctx, `UPDATE characters SET membership = ?, membership_observed_at_ms = ?
			WHERE user_id = ? AND character_id = ?`, string(membership), nowMs, string(userID), characterID); err != nil {
			return fmt.Errorf("journal: refresh character membership: %w", err)
		}
	}
	return nil
}

// linkFirstCharacter creates the Account's first Character link, makes it the
// Primary character and assigns it the free slot, on the caller's transaction.
func linkFirstCharacter(ctx context.Context, conn *sql.Conn, userID auth.UserID, hash AccountHash, name string, membership CharacterMembership, nowMs int64) (string, error) {
	characterID, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("journal: character id: %w", err)
	}
	var displayName, observedAt any
	if name != "" {
		displayName = name
	}
	if membership != MembershipUnknown {
		observedAt = nowMs
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO characters
		(character_id, user_id, account_hash, display_name, membership, membership_observed_at_ms, linked_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		characterID.String(), string(userID), hash.value, displayName, string(membership), observedAt, nowMs); err != nil {
		return "", fmt.Errorf("journal: link character: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO primary_characters (user_id, character_id) VALUES (?, ?)`,
		string(userID), characterID.String()); err != nil {
		return "", fmt.Errorf("journal: set primary character: %w", err)
	}
	slotID, err := freeSlot(ctx, conn, userID, nowMs)
	if err != nil {
		return "", err
	}
	assignmentID, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("journal: assignment id: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO character_assignments
		(assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES (?, ?, ?, ?, ?)`,
		assignmentID.String(), string(userID), slotID, characterID.String(), nowMs); err != nil {
		return "", fmt.Errorf("journal: assign character: %w", err)
	}
	return characterID.String(), nil
}

// freeSlot returns the Account's free slot, creating it the first time it is
// needed.
func freeSlot(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) (string, error) {
	slotID, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("journal: slot id: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms)
		VALUES (?, ?, 'free', ?) ON CONFLICT (user_id) WHERE kind = 'free' DO NOTHING`,
		slotID.String(), string(userID), nowMs); err != nil {
		return "", fmt.Errorf("journal: create free character slot: %w", err)
	}
	var id string
	if err := conn.QueryRowContext(ctx, `SELECT slot_id FROM character_slots WHERE user_id = ? AND kind = 'free'`,
		string(userID)).Scan(&id); err != nil {
		return "", fmt.Errorf("journal: read free character slot: %w", err)
	}
	return id, nil
}

// rowQuerier is what a connection, a transaction and the pool share.
type rowQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// characterColumns projects Characters with their Primary flag, assigned slot
// kind and whether the Account has capacity no Character holds. A free slot
// not created yet counts as open capacity.
const characterColumns = `SELECT c.character_id, c.display_name, c.membership, c.membership_observed_at_ms,
		c.linked_at_ms,
		EXISTS (SELECT 1 FROM primary_characters p WHERE p.user_id = c.user_id AND p.character_id = c.character_id),
		(SELECT s.kind FROM character_assignments a
			JOIN character_slots s ON s.user_id = a.user_id AND s.slot_id = a.slot_id
			WHERE a.user_id = c.user_id AND a.character_id = c.character_id AND a.ended_at_ms IS NULL),
		NOT EXISTS (SELECT 1 FROM character_slots s WHERE s.user_id = c.user_id AND s.kind = 'free')
			OR EXISTS (SELECT 1 FROM character_slots s WHERE s.user_id = c.user_id
				AND NOT EXISTS (SELECT 1 FROM character_assignments a
					WHERE a.user_id = s.user_id AND a.slot_id = s.slot_id AND a.ended_at_ms IS NULL))
	FROM characters c WHERE c.user_id = ?`

// queryCharacters runs characterColumns with extra conditions and order.
func queryCharacters(ctx context.Context, q rowQuerier, suffix string, args ...any) ([]Character, error) {
	rows, err := q.QueryContext(ctx, characterColumns+suffix, args...)
	if err != nil {
		return nil, fmt.Errorf("journal: read characters: %w", err)
	}
	defer rows.Close()
	var out []Character
	for rows.Next() {
		var ch Character
		var name, slotKind sql.NullString
		var observedAt sql.NullInt64
		var membership string
		var primary, openCapacity bool
		if err := rows.Scan(&ch.CharacterID, &name, &membership, &observedAt, &ch.LinkedAtMs,
			&primary, &slotKind, &openCapacity); err != nil {
			return nil, fmt.Errorf("journal: read characters: %w", err)
		}
		ch.DisplayName = name.String
		ch.Membership = CharacterMembership(membership)
		if observedAt.Valid {
			ch.MembershipObservedAtMs = &observedAt.Int64
		}
		ch.Primary = primary
		switch {
		case slotKind.Valid:
			ch.Access = AccessActive
			ch.SlotKind = SlotKind(slotKind.String)
		case openCapacity:
			ch.Access = AccessUnassigned
		default:
			ch.Access = AccessNoCapacity
		}
		out = append(out, ch)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal: read characters: %w", err)
	}
	return out, nil
}

// readCharacter projects one Character with its Primary flag and access. A
// Character without an assignment is AccessNoCapacity when every slot the
// Account has, counting a free slot not created yet as open, is assigned to
// another Character.
func readCharacter(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID string) (Character, error) {
	found, err := queryCharacters(ctx, conn, ` AND c.character_id = ?`, string(userID), characterID)
	if err != nil {
		return Character{}, err
	}
	if len(found) != 1 {
		return Character{}, fmt.Errorf("journal: read character: %w", sql.ErrNoRows)
	}
	return found[0], nil
}
