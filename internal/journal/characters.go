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
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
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
//     it, and only then carries its observation time. offer_revision moves
//     with every change to the Character's Offers or their Observations,
//     made by any process: the triggers below bump it, so no write path can
//     forget to. A read derived from that history can be reused for as long
//     as the revision stands (Offers.PersonalHistory).
//   - primary_characters names at most one Primary character per Account.
//   - character_slots is durable capacity. The free slot is created by the
//     first link that needs it and never removed, and the partial unique
//     index allows one per Account. Confirmed paid capacity replaces the
//     free slot with 1, 3, 5 or 7 purchased slots. A purchased slot carries
//     its own Reassignment cooldown in cooldown_ends_at_ms, and retired_at_ms
//     takes it out of capacity without deleting it, so its identity, its
//     assignment history and its clock are all still there when it is
//     restored. The free slot never has either.
//     A scheduled reduction may override a running cooldown to place a
//     selected Character. This starts a new clock only when the Account had
//     paid capacity before the boundary and the slot's last holder differs.
//   - character_assignments keeps current and previous assignments; ended_at_ms
//     closes one. The two partial unique indexes are the capacity invariant:
//     at most one effective assignment per Character and one Character per
//     slot, whatever the transaction ordering. A retired slot keeps its ended
//     assignments but refuses an open one (retiredSlotInvariant), and a slot
//     with an open assignment refuses retirement (retiringSlotInvariant), so
//     a write path must end the assignment before it retires the slot.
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
    offer_revision            INTEGER NOT NULL DEFAULT 0 CHECK (offer_revision >= 0),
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
    slot_id             TEXT NOT NULL PRIMARY KEY,
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    kind                TEXT NOT NULL CHECK (kind IN ('free', 'purchased')),
    created_at_ms       INTEGER NOT NULL CHECK (created_at_ms >= 0),
    cooldown_ends_at_ms INTEGER CHECK (cooldown_ends_at_ms IS NULL OR (kind = 'purchased' AND cooldown_ends_at_ms > created_at_ms)),
    retired_at_ms       INTEGER CHECK (retired_at_ms IS NULL OR (kind = 'purchased' AND retired_at_ms >= created_at_ms)),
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

CREATE TRIGGER IF NOT EXISTS ge_offers_insert_revision
    AFTER INSERT ON ge_offers
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = NEW.user_id AND character_id = NEW.character_id;
END;

CREATE TRIGGER IF NOT EXISTS ge_offers_update_revision
    AFTER UPDATE ON ge_offers
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE (user_id = NEW.user_id AND character_id = NEW.character_id)
       OR (user_id = OLD.user_id AND character_id = OLD.character_id);
END;

CREATE TRIGGER IF NOT EXISTS ge_offers_delete_revision
    AFTER DELETE ON ge_offers
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = OLD.user_id AND character_id = OLD.character_id;
END;

CREATE TRIGGER IF NOT EXISTS ge_offer_observations_insert_revision
    AFTER INSERT ON ge_offer_observations
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = NEW.user_id AND character_id = NEW.character_id;
END;

CREATE TRIGGER IF NOT EXISTS ge_offer_observations_delete_revision
    AFTER DELETE ON ge_offer_observations
BEGIN
    UPDATE characters SET offer_revision = offer_revision + 1
    WHERE user_id = OLD.user_id AND character_id = OLD.character_id;
END;
` + retiredSlotInvariant + retiringSlotInvariant

const retiredSlotInvariant = `
CREATE TRIGGER IF NOT EXISTS character_assignments_insert_retired_slot
    BEFORE INSERT ON character_assignments
    WHEN NEW.ended_at_ms IS NULL AND EXISTS (SELECT 1 FROM character_slots
        WHERE user_id = NEW.user_id AND slot_id = NEW.slot_id AND retired_at_ms IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'character_assignments: a retired slot takes no open assignment');
END;

CREATE TRIGGER IF NOT EXISTS character_assignments_update_retired_slot
    BEFORE UPDATE OF slot_id, ended_at_ms ON character_assignments
    WHEN NEW.ended_at_ms IS NULL AND EXISTS (SELECT 1 FROM character_slots
        WHERE user_id = NEW.user_id AND slot_id = NEW.slot_id AND retired_at_ms IS NOT NULL)
BEGIN
    SELECT RAISE(ABORT, 'character_assignments: a retired slot takes no open assignment');
END;
`

const retiringSlotInvariant = `
CREATE TRIGGER IF NOT EXISTS character_slots_retire_assigned
    BEFORE UPDATE OF retired_at_ms ON character_slots
    WHEN NEW.retired_at_ms IS NOT NULL AND EXISTS (SELECT 1 FROM character_assignments
        WHERE user_id = NEW.user_id AND slot_id = NEW.slot_id AND ended_at_ms IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'character_slots: a slot with an open assignment cannot retire');
END;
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
	// AccessUnassigned: inactive while a slot it could take now is open. An
	// assignment that was released stays released until the Account holder
	// chooses otherwise.
	AccessUnassigned CharacterAccess = "unassigned"
	// AccessCooldown: inactive, and the only open slots are purchased slots
	// another Character held last whose Reassignment cooldown still runs.
	AccessCooldown CharacterAccess = "cooldown"
)

// ReassignmentCooldownMs is a purchased slot's Reassignment cooldown: a switch
// to a Character other than its last holder starts it, and the slot refuses
// another switch until it ends.
const ReassignmentCooldownMs int64 = 30 * 24 * 60 * 60 * 1000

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
	// AssignmentID is the current assignment record, empty while inactive.
	AssignmentID string
	// ReassignmentDeadlineMs is when a running Reassignment cooldown ends: the
	// held slot's while active, or the earliest slot blocking an inactive
	// Character's switch while its cooldown runs.
	ReassignmentDeadlineMs *int64
	// FreeUsage is the Account's Free allowance while the Character holds the
	// free slot, nil otherwise.
	FreeUsage *FreeUsage
	// RenewalGrace is the Account's failed renewal, nil while none is unpaid.
	RenewalGrace *RenewalGrace
	// Payment is the Account's latest purchase or increase outcome that
	// still needs attention.
	Payment PaymentStatus
	// SlotCapacity is the Account's Character capacity, as CharacterList's.
	SlotCapacity int
}

// CharacterSlot is one Character slot the Account can assign now; a retired
// slot is not listed until it is restored.
type CharacterSlot struct {
	SlotID string
	Kind   SlotKind
	// AssignmentID is the active assignment record, empty for an open slot.
	AssignmentID string
	// CharacterID holds the slot now, "" while it is open.
	CharacterID string
	// HolderLabel is the current holder's display label, "" while open.
	HolderLabel string
	// LastCharacterID is the Character assigned the slot most recently, held
	// now or released, "" for a slot never held. Taking the slot for any other
	// Character is a reassignment.
	LastCharacterID string
	// CooldownEndsAtMs is when the slot's running Reassignment cooldown ends,
	// nil while none runs.
	CooldownEndsAtMs *int64
}

// Reassignable reports whether the slot may switch to characterID at nowMs:
// always for the free slot and for the slot's own last holder, and otherwise
// once no cooldown runs.
func (s CharacterSlot) Reassignable(characterID string, nowMs int64) bool {
	return s.Kind == SlotFree || s.LastCharacterID == "" || s.LastCharacterID == characterID ||
		s.CooldownEndsAtMs == nil || *s.CooldownEndsAtMs <= nowMs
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
// SlotCapacity counts the free slot before payment, or the purchased slots
// that replace it after payment; SlotsAssigned counts those holding a Character.
type CharacterList struct {
	// Characters lists the Primary character first, then by link time.
	Characters []Character
	// Slots lists the free slot first, then purchased slots by creation.
	Slots         []CharacterSlot
	SlotCapacity  int
	SlotsAssigned int
	// FreeUsage is the Account's current Usage window, whichever Character
	// holds the free slot.
	FreeUsage FreeUsage
	// RenewalGrace is the Account's failed renewal, nil while none is unpaid.
	RenewalGrace *RenewalGrace
	// Payment is the Account's latest purchase or increase outcome that
	// still needs attention.
	Payment PaymentStatus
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
	db     *journalDB
	userID auth.UserID
}

// Characters returns the repository for this Account's Characters.
func (u *UserJournal) Characters() *Characters {
	return &Characters{db: u.j.db, userID: u.userID}
}

// List returns every Character of this Account, with its slots, capacity and
// occupancy, from one snapshot. Access and cooldowns are as of nowMs.
func (c *Characters) List(ctx context.Context, nowMs int64) (CharacterList, error) {
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CharacterList{}, fmt.Errorf("journal: list characters: %w", err)
	}
	defer tx.Rollback()
	return listCharacters(ctx, tx, c.userID, nowMs)
}

// listCharacters is List on the caller's snapshot.
func listCharacters(ctx context.Context, q rowQuerier, userID auth.UserID, nowMs int64) (CharacterList, error) {
	state, err := loadSlotState(ctx, q, userID, nowMs)
	if err != nil {
		return CharacterList{}, err
	}
	characters, err := queryCharacters(ctx, q, state, ` ORDER BY 6 DESC, c.linked_at_ms, c.character_id`, string(userID))
	if err != nil {
		return CharacterList{}, err
	}
	return CharacterList{Characters: characters, Slots: state.slots, SlotCapacity: state.capacity(),
		SlotsAssigned: state.assigned(), FreeUsage: state.usage, RenewalGrace: state.grace, Payment: state.payment}, nil
}

// Find returns one of this Account's Characters as List would show it at
// nowMs, nil when the Account has none with that id. A renewal grace whose
// deadline has passed is settled first, as ExpireGrace would, so access
// never reflects a paid assignment the Account has lost. Unlike List, it
// reads no other Character.
func (c *Characters) Find(ctx context.Context, characterID string, nowMs int64) (*Character, error) {
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("journal: find character: %w", err)
	}
	defer tx.Rollback()
	var due bool
	if err := tx.QueryRowContext(ctx, graceDue, string(c.userID), nowMs).Scan(&due); err != nil {
		return nil, fmt.Errorf("journal: find character: %w", err)
	}
	if !due {
		return findCharacter(ctx, tx, c.userID, characterID, nowMs)
	}
	if err := tx.Rollback(); err != nil {
		return nil, fmt.Errorf("journal: find character: %w", err)
	}
	var found *Character
	err = withImmediateTx(ctx, c.db, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := expireGrace(ctx, conn, c.userID, nowMs); err != nil {
			return fmt.Errorf("journal: expire renewal grace: %w", err)
		}
		found, err = findCharacter(ctx, conn, c.userID, characterID, nowMs)
		return err
	})
	return found, err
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
		character, err := readCharacter(ctx, conn, c.userID, characterID, d.NowMs)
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
	var paidSlot string
	err = conn.QueryRowContext(ctx, `SELECT slot_id FROM character_slots WHERE user_id=? AND kind='purchased' AND retired_at_ms IS NULL AND coalesce((SELECT capacity FROM billing_accounts WHERE user_id=?),0)>0 ORDER BY created_at_ms,slot_id LIMIT 1`, userID, userID).Scan(&paidSlot)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if paidSlot != "" {
		slotID = paidSlot
	}
	if err := insertAssignment(ctx, conn, userID, slotID, characterID.String(), nowMs); err != nil {
		return "", err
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
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// slotState is an Account's assignable slots at one moment: every slot except
// retired ones, and whether the free slot exists yet. A free slot not created
// yet counts as open capacity.
type slotState struct {
	slots        []CharacterSlot
	freeExists   bool
	paidCapacity bool
	nowMs        int64
	usage        FreeUsage
	grace        *RenewalGrace
	payment      PaymentStatus
}

// loadSlotState reads the Account's assignable slots with their holders and
// running cooldowns as of nowMs.
func loadSlotState(ctx context.Context, q rowQuerier, userID auth.UserID, nowMs int64) (slotState, error) {
	out := slotState{nowMs: nowMs}
	var billedCapacity int
	if err := q.QueryRowContext(ctx, `SELECT coalesce((SELECT capacity FROM billing_accounts WHERE user_id = ?), 0)`, string(userID)).Scan(&billedCapacity); err != nil {
		return slotState{}, fmt.Errorf("journal: read billed capacity: %w", err)
	}
	out.paidCapacity = billedCapacity > 0
	rows, err := q.QueryContext(ctx, `SELECT s.slot_id, s.kind,
			(SELECT a.assignment_id FROM character_assignments a
				WHERE a.user_id = s.user_id AND a.slot_id = s.slot_id AND a.ended_at_ms IS NULL),
			(SELECT a.character_id FROM character_assignments a
				WHERE a.user_id = s.user_id AND a.slot_id = s.slot_id AND a.ended_at_ms IS NULL),
			(SELECT coalesce(c.display_name, ?3) FROM character_assignments a
				JOIN characters c ON c.user_id = a.user_id AND c.character_id = a.character_id
				WHERE a.user_id = s.user_id AND a.slot_id = s.slot_id AND a.ended_at_ms IS NULL),
			`+lastSlotHolder+`,
			CASE WHEN s.cooldown_ends_at_ms > ?2 THEN s.cooldown_ends_at_ms END
		FROM character_slots s WHERE s.user_id = ?1 AND s.retired_at_ms IS NULL
		AND (s.kind != 'free' OR coalesce((SELECT capacity FROM billing_accounts WHERE user_id = ?1), 0) = 0)
		ORDER BY s.kind = 'free' DESC, s.created_at_ms, s.slot_id`, string(userID), nowMs, NeutralCharacterLabel)
	if err != nil {
		return slotState{}, fmt.Errorf("journal: read character slots: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var slot CharacterSlot
		var kind string
		var assignmentID, holder, holderLabel, last sql.NullString
		var cooldown sql.NullInt64
		if err := rows.Scan(&slot.SlotID, &kind, &assignmentID, &holder, &holderLabel, &last, &cooldown); err != nil {
			return slotState{}, fmt.Errorf("journal: read character slots: %w", err)
		}
		slot.Kind = SlotKind(kind)
		slot.AssignmentID = assignmentID.String
		slot.CharacterID, slot.LastCharacterID = holder.String, last.String
		slot.HolderLabel = holderLabel.String
		if cooldown.Valid {
			slot.CooldownEndsAtMs = &cooldown.Int64
		}
		out.freeExists = out.freeExists || slot.Kind == SlotFree
		out.slots = append(out.slots, slot)
	}
	if err := rows.Err(); err != nil {
		return slotState{}, fmt.Errorf("journal: read character slots: %w", err)
	}
	if out.usage, err = readFreeUsage(ctx, q, userID, nowMs); err != nil {
		return slotState{}, err
	}
	if out.grace, err = readRenewalGrace(ctx, q, userID); err != nil {
		return slotState{}, fmt.Errorf("journal: read renewal grace: %w", err)
	}
	if out.payment, err = readPaymentStatus(ctx, q, userID); err != nil {
		return slotState{}, fmt.Errorf("journal: read payment status: %w", err)
	}
	return out, nil
}

// capacity counts every slot the Account can assign, the free slot included
// before it is created.
func (c slotState) capacity() int {
	if c.freeExists || c.paidCapacity {
		return len(c.slots)
	}
	return len(c.slots) + 1
}

func (c slotState) assigned() int {
	n := 0
	for _, s := range c.slots {
		if s.CharacterID != "" {
			n++
		}
	}
	return n
}

// openToNewCharacter reports whether a Character never assigned before could
// take a slot now without a reassignment: the free slot, created or not, or
// a purchased slot no Character has held.
func (c slotState) openToNewCharacter() bool {
	if !c.freeExists && !c.paidCapacity {
		return true
	}
	for _, s := range c.slots {
		if s.CharacterID == "" && (s.Kind == SlotFree || s.LastCharacterID == "") {
			return true
		}
	}
	return false
}

// heldBy is the slot characterID holds, if any.
func (c slotState) heldBy(characterID string) (CharacterSlot, bool) {
	for _, s := range c.slots {
		if s.CharacterID == characterID {
			return s, true
		}
	}
	return CharacterSlot{}, false
}

// access is a Character's access and reassignment deadline. An inactive
// Character is Unassigned while it could take some open slot now, in
// Cooldown while every open slot waits on a cooldown, and NoCapacity while
// no slot is open. Occupied slots can still carry a blocking deadline.
func (c slotState) access(characterID string) (CharacterAccess, *int64) {
	if slot, ok := c.heldBy(characterID); ok {
		return AccessActive, slot.CooldownEndsAtMs
	}
	if !c.freeExists && !c.paidCapacity {
		return AccessUnassigned, nil
	}
	var earliestBlocking *int64
	openBlocked := false
	for _, s := range c.slots {
		if s.CharacterID != "" {
			if s.Kind == SlotPurchased && !s.Reassignable(characterID, c.nowMs) &&
				(earliestBlocking == nil || *s.CooldownEndsAtMs < *earliestBlocking) {
				earliestBlocking = s.CooldownEndsAtMs
			}
			continue
		}
		if s.Reassignable(characterID, c.nowMs) {
			return AccessUnassigned, nil
		}
		openBlocked = true
		if earliestBlocking == nil || *s.CooldownEndsAtMs < *earliestBlocking {
			earliestBlocking = s.CooldownEndsAtMs
		}
	}
	if openBlocked {
		return AccessCooldown, earliestBlocking
	}
	return AccessNoCapacity, earliestBlocking
}

// characterColumns projects Characters with their Primary flag.
const characterColumns = `SELECT c.character_id, c.display_name, c.membership, c.membership_observed_at_ms,
		c.linked_at_ms,
		EXISTS (SELECT 1 FROM primary_characters p WHERE p.user_id = c.user_id AND p.character_id = c.character_id)
	FROM characters c WHERE c.user_id = ?`

// queryCharacters runs characterColumns with extra conditions and order, and
// gives each Character its access in state, the same Account's slots.
func queryCharacters(ctx context.Context, q rowQuerier, state slotState, suffix string, args ...any) ([]Character, error) {
	rows, err := q.QueryContext(ctx, characterColumns+suffix, args...)
	if err != nil {
		return nil, fmt.Errorf("journal: read characters: %w", err)
	}
	defer rows.Close()
	var out []Character
	for rows.Next() {
		var ch Character
		var name sql.NullString
		var observedAt sql.NullInt64
		var membership string
		if err := rows.Scan(&ch.CharacterID, &name, &membership, &observedAt, &ch.LinkedAtMs, &ch.Primary); err != nil {
			return nil, fmt.Errorf("journal: read characters: %w", err)
		}
		ch.DisplayName = name.String
		ch.Membership = CharacterMembership(membership)
		if observedAt.Valid {
			ch.MembershipObservedAtMs = &observedAt.Int64
		}
		ch.Access, ch.ReassignmentDeadlineMs = state.access(ch.CharacterID)
		ch.RenewalGrace, ch.Payment, ch.SlotCapacity = state.grace, state.payment, state.capacity()
		if slot, ok := state.heldBy(ch.CharacterID); ok {
			ch.SlotKind = slot.Kind
			ch.AssignmentID = slot.AssignmentID
			if slot.Kind == SlotFree {
				usage := state.usage
				ch.FreeUsage = &usage
			}
		}
		out = append(out, ch)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal: read characters: %w", err)
	}
	return out, nil
}

// readCharacter projects one Character with its Primary flag and its access
// as of nowMs. A Character without an assignment is AccessNoCapacity when
// every slot the Account has, counting a free slot not created yet as open,
// is assigned to another Character.
func readCharacter(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID string, nowMs int64) (Character, error) {
	found, err := findCharacter(ctx, conn, userID, characterID, nowMs)
	if err != nil {
		return Character{}, err
	}
	if found == nil {
		return Character{}, fmt.Errorf("journal: read character: %w", sql.ErrNoRows)
	}
	return *found, nil
}

// findCharacter is one of the Account's Characters as of nowMs, nil when it
// has none with that id.
func findCharacter(ctx context.Context, q rowQuerier, userID auth.UserID, characterID string, nowMs int64) (*Character, error) {
	state, err := loadSlotState(ctx, q, userID, nowMs)
	if err != nil {
		return nil, err
	}
	found, err := queryCharacters(ctx, q, state, ` AND c.character_id = ?`, string(userID), characterID)
	if err != nil || len(found) != 1 {
		return nil, err
	}
	return &found[0], nil
}
