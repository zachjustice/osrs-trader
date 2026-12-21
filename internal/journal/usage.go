package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// usageSchemaV58 is the Free tier's durable accounting (ADR 0016).
//
//   - usage_windows holds an Account's Usage windows. A window is named by the
//     server time that opened it and lasts exactly access.UsageWindowMs; the
//     trigger refuses any window overlapping another, so an Account has at most
//     one current window however its requests race.
//   - usage_ideas is new-buy advice served to one Character for one item
//     during one window. Polling and repeated Quotes of the item in that window
//     refresh last_served_at_ms on the same row, so they stay one idea.
//   - usage_uses is an idea acted on: its primary key is the idea's, so one
//     idea is at most one use, however many buys, fills, retries or devices
//     report it.
//   - usage_allocated_buys is each counted buy Offer attributed to a use. An
//     Offer is allocated at most once, and the composite keys keep the Offer,
//     the use and its idea on one Character of one Account even against
//     hand-written SQL; the trigger admits only a counted buy of the use's item.
const usageSchemaV58 = `
CREATE TABLE IF NOT EXISTS usage_windows (
    user_id      TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    opened_at_ms INTEGER NOT NULL CHECK (opened_at_ms >= 0),
    ends_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (user_id, opened_at_ms),
    CHECK (ends_at_ms = opened_at_ms + 604800000)
) WITHOUT ROWID;

CREATE TRIGGER IF NOT EXISTS usage_windows_never_overlap
    BEFORE INSERT ON usage_windows
    WHEN EXISTS (SELECT 1 FROM usage_windows w WHERE w.user_id = NEW.user_id
        AND w.opened_at_ms < NEW.ends_at_ms AND NEW.opened_at_ms < w.ends_at_ms)
BEGIN
    SELECT RAISE(ABORT, 'usage windows never overlap');
END;

CREATE TABLE IF NOT EXISTS usage_ideas (
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    window_opened_at_ms INTEGER NOT NULL,
    character_id        TEXT NOT NULL,
    item_id             INTEGER NOT NULL CHECK (item_id > 0),
    first_served_at_ms  INTEGER NOT NULL,
    last_served_at_ms   INTEGER NOT NULL,
    PRIMARY KEY (user_id, window_opened_at_ms, character_id, item_id),
    FOREIGN KEY (user_id, window_opened_at_ms) REFERENCES usage_windows (user_id, opened_at_ms),
    FOREIGN KEY (user_id, character_id) REFERENCES characters (user_id, character_id),
    CHECK (window_opened_at_ms <= first_served_at_ms AND first_served_at_ms <= last_served_at_ms
        AND last_served_at_ms < window_opened_at_ms + 604800000)
) WITHOUT ROWID;

CREATE INDEX IF NOT EXISTS usage_ideas_by_item
    ON usage_ideas (user_id, character_id, item_id, first_served_at_ms);

CREATE TABLE IF NOT EXISTS usage_uses (
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    window_opened_at_ms INTEGER NOT NULL,
    character_id        TEXT NOT NULL,
    item_id             INTEGER NOT NULL,
    recorded_at_ms      INTEGER NOT NULL CHECK (recorded_at_ms >= 0),
    PRIMARY KEY (user_id, window_opened_at_ms, character_id, item_id),
    FOREIGN KEY (user_id, window_opened_at_ms, character_id, item_id)
        REFERENCES usage_ideas (user_id, window_opened_at_ms, character_id, item_id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS usage_allocated_buys (
    user_id             TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    character_id        TEXT NOT NULL,
    offer_uuid          TEXT NOT NULL,
    window_opened_at_ms INTEGER NOT NULL,
    item_id             INTEGER NOT NULL,
    allocated_at_ms     INTEGER NOT NULL CHECK (allocated_at_ms >= 0),
    PRIMARY KEY (user_id, character_id, offer_uuid),
    FOREIGN KEY (user_id, character_id, offer_uuid) REFERENCES ge_offers (user_id, character_id, uuid),
    FOREIGN KEY (user_id, window_opened_at_ms, character_id, item_id)
        REFERENCES usage_uses (user_id, window_opened_at_ms, character_id, item_id)
) WITHOUT ROWID;

CREATE TRIGGER IF NOT EXISTS usage_allocated_buys_counted_buy
    BEFORE INSERT ON usage_allocated_buys
    WHEN NOT EXISTS (SELECT 1 FROM ge_offers o WHERE o.user_id = NEW.user_id
        AND o.character_id = NEW.character_id AND o.uuid = NEW.offer_uuid
        AND o.is_buy = 1 AND o.pairing = 'none' AND o.item_id = NEW.item_id)
BEGIN
    SELECT RAISE(ABORT, 'an allocated buy is a counted buy Offer of its use''s item');
END;
`

// FreeUsage is an Account's Free allowance consumption in its current Usage
// window. WindowEndMs is nil while no window is open: the Account's next
// advice request from a Free tier Character opens one.
type FreeUsage struct {
	Uses        int
	WindowEndMs *int64
}

// AdviceMeter is the Free tier accounting for one advice response. ServedAtMs
// is the server time the advice is served, read under the write lock so no
// evidence committed before it can be attributed to it. Ideas are the items it
// offers as new-buy advice; an item already in an active Offer of the
// request's game read is never one, because neither path offers a buy for it.
type AdviceMeter struct {
	ServedAtMs int64
	Ideas      []int64
}

// AdviceAssignmentState is the assignment a Character is served advice
// under: none, the free slot, or a purchased slot.
type AdviceAssignmentState string

const (
	AdviceInactive AdviceAssignmentState = "inactive"
	AdviceFree     AdviceAssignmentState = "free"
	AdvicePaid     AdviceAssignmentState = "paid"
)

// AdviceAssignment is the Character's current assignment as the Character
// projection reads it: a retired slot, or the free slot of an Account with
// purchased capacity, assigns nothing. ID is "" while inactive.
type AdviceAssignment struct {
	State AdviceAssignmentState
	ID    string
}

// AdviceGate holds the server time, the Character's assignment and, on the
// free slot only, the Account's usage in the current window.
// ServeRecommendation reads it without the write lock before building and
// rechecks it inside the commit transaction. If the assignment changed,
// nothing is written and the request settles with
// ErrAdviceAssignmentChanged; if only usage changed, it retries the build
// outside the lock. The commit's own time is used for metering so earlier
// evidence is not attributed to the response. ServeAdvice reads its gate and
// shapes its response inside one transaction.
type AdviceGate struct {
	ServedAtMs int64
	Assignment AdviceAssignment
	FreeUsage  *FreeUsage
}

// ErrAdviceAssignmentChanged reports a changed or unknown assignment on
// a build or replay. No new advice is saved or metered.
var ErrAdviceAssignmentChanged = errors.New("journal: character assignment changed while advice was served")

// ServeAdvice runs serve inside one immediate transaction: it reads the gate,
// lets serve shape the response from it, and records the new-buy ideas serve
// returns. It returns the Account's usage afterwards, nil for a Character not
// on the free slot, which opens no window and records nothing. serve must not
// write the journal.
func (u *Portfolio) ServeAdvice(ctx context.Context, nowMs func() int64, serve func(AdviceGate) ([]int64, error)) (*FreeUsage, error) {
	var usage *FreeUsage
	err := u.withImmediateTx(ctx, func(ctx context.Context, conn *sql.Conn) error {
		gate, err := readAdviceGate(ctx, conn, u.userID, u.characterID, nowMs())
		if err != nil {
			return err
		}
		ideas, err := serve(gate)
		if err != nil {
			return err
		}
		usage, err = meterFreeAdvice(ctx, conn, u.userID, u.characterID, AdviceMeter{ServedAtMs: gate.ServedAtMs, Ideas: ideas})
		return err
	})
	return usage, err
}

// MeterAdvice records one advice response's ideas for this Character in one
// immediate transaction and returns the Account's usage afterwards. A
// Character not on the free slot is not metered: it opens no window, records
// nothing and gets nil.
func (u *Portfolio) MeterAdvice(ctx context.Context, m AdviceMeter) (*FreeUsage, error) {
	return u.ServeAdvice(ctx, func() int64 { return m.ServedAtMs }, func(AdviceGate) ([]int64, error) { return m.Ideas, nil })
}

func readAdviceGate(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID string, nowMs int64) (AdviceGate, error) {
	assignment, err := readAdviceAssignment(ctx, conn, userID, characterID, nowMs)
	gate := AdviceGate{ServedAtMs: nowMs, Assignment: assignment}
	if err != nil || assignment.State != AdviceFree {
		return gate, err
	}
	usage, err := readFreeUsage(ctx, conn, userID, nowMs)
	gate.FreeUsage = &usage
	return gate, err
}

// Once a renewal grace expires, its paid assignments cannot serve advice
// even if the fall back has not yet been materialized. The web refusal
// settles grace through its next Character access read.
func readAdviceAssignment(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID string, nowMs int64) (AdviceAssignment, error) {
	var id, kind string
	err := conn.QueryRowContext(ctx, `SELECT a.assignment_id, s.kind FROM character_assignments a
		JOIN character_slots s ON s.user_id = a.user_id AND s.slot_id = a.slot_id
		WHERE a.user_id = ?1 AND a.character_id = ?3 AND a.ended_at_ms IS NULL AND s.retired_at_ms IS NULL
		AND NOT (`+graceDue+`)
		AND (s.kind != 'free' OR coalesce((SELECT capacity FROM billing_accounts WHERE user_id = ?1), 0) = 0)`,
		string(userID), nowMs, characterID).Scan(&id, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return AdviceAssignment{State: AdviceInactive}, nil
	}
	if err != nil {
		return AdviceAssignment{}, fmt.Errorf("journal: read assignment: %w", err)
	}
	switch SlotKind(kind) {
	case SlotFree:
		return AdviceAssignment{State: AdviceFree, ID: id}, nil
	case SlotPurchased:
		return AdviceAssignment{State: AdvicePaid, ID: id}, nil
	}
	return AdviceAssignment{}, fmt.Errorf("journal: assignment %s on a %q slot", id, kind)
}

// meterFreeAdvice opens the Account's window when none is current and records
// m's ideas in it, inside the caller's immediate transaction. A request never
// moves an open window's end.
func meterFreeAdvice(ctx context.Context, conn *sql.Conn, userID auth.UserID, characterID string, m AdviceMeter) (*FreeUsage, error) {
	assignment, err := readAdviceAssignment(ctx, conn, userID, characterID, m.ServedAtMs)
	if err != nil || assignment.State != AdviceFree {
		return nil, err
	}
	opened, found, err := currentWindow(ctx, conn, userID, m.ServedAtMs)
	if err != nil {
		return nil, err
	}
	if !found {
		opened = m.ServedAtMs
		if _, err := conn.ExecContext(ctx, `INSERT INTO usage_windows (user_id, opened_at_ms, ends_at_ms) VALUES (?, ?, ?)`,
			string(userID), opened, opened+access.UsageWindowMs); err != nil {
			return nil, fmt.Errorf("journal: open usage window: %w", err)
		}
	}
	// A request that took the lock with an earlier clock reading than the one
	// that opened the window is served in it, never before it.
	served := max(m.ServedAtMs, opened)
	for _, item := range m.Ideas {
		if _, err := conn.ExecContext(ctx, `INSERT INTO usage_ideas
			(user_id, window_opened_at_ms, character_id, item_id, first_served_at_ms, last_served_at_ms)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (user_id, window_opened_at_ms, character_id, item_id)
			DO UPDATE SET last_served_at_ms = max(last_served_at_ms, excluded.last_served_at_ms)`,
			string(userID), opened, characterID, item, served, served); err != nil {
			return nil, fmt.Errorf("journal: record idea item_id=%d: %w", item, err)
		}
	}
	usage, err := readFreeUsage(ctx, conn, userID, served)
	if err != nil {
		return nil, err
	}
	return &usage, nil
}

// currentWindow is the opening time of the Account's window that has not
// ended by nowMs. Windows never overlap, so there is at most one.
func currentWindow(ctx context.Context, q rowQuerier, userID auth.UserID, nowMs int64) (int64, bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT opened_at_ms FROM usage_windows
		WHERE user_id = ? AND ends_at_ms > ?`, string(userID), nowMs)
	if err != nil {
		return 0, false, fmt.Errorf("journal: read usage window: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return 0, false, rows.Err()
	}
	var opened int64
	if err := rows.Scan(&opened); err != nil {
		return 0, false, fmt.Errorf("journal: read usage window: %w", err)
	}
	return opened, true, rows.Err()
}

// readFreeUsage counts the uses charged to the Account's current window,
// whichever of its Characters made them.
func readFreeUsage(ctx context.Context, q rowQuerier, userID auth.UserID, nowMs int64) (FreeUsage, error) {
	opened, found, err := currentWindow(ctx, q, userID, nowMs)
	if err != nil || !found {
		return FreeUsage{}, err
	}
	rows, err := q.QueryContext(ctx, `SELECT count(*) FROM usage_uses WHERE user_id = ? AND window_opened_at_ms = ?`,
		string(userID), opened)
	if err != nil {
		return FreeUsage{}, fmt.Errorf("journal: count uses: %w", err)
	}
	defer rows.Close()
	usage := FreeUsage{WindowEndMs: new(int64)}
	*usage.WindowEndMs = opened + access.UsageWindowMs
	if rows.Next() {
		if err := rows.Scan(&usage.Uses); err != nil {
			return FreeUsage{}, fmt.Errorf("journal: count uses: %w", err)
		}
	}
	return usage, rows.Err()
}

const buyAttributionMs = 24 * 60 * 60 * 1000

// allocateEstablishedBuys attributes each Offer this transaction first
// received to the latest idea served to its Character for its item no later
// than that receipt and at most 24 hours earlier, recording the use
// and allocating the Offer. Attribution happens only at first receipt, so
// fills, repeats, retries, late Decisions and other devices never revisit it,
// and an Offer the server held before the idea was served can never follow
// it. A paired or ambiguous duplicate is not a counted buy and allocates
// nothing; the use counts against the idea's own window even after it ended.
func (s *Offers) allocateEstablishedBuys(ctx context.Context, conn *sql.Conn, established []string, nowMs int64) error {
	for _, uuid := range established {
		var itemID int64
		var isBuy int
		var pairing string
		if err := conn.QueryRowContext(ctx, `SELECT item_id, is_buy, pairing FROM ge_offers
			WHERE user_id = ? AND character_id = ? AND uuid = ?`, s.owner, s.character, uuid,
		).Scan(&itemID, &isBuy, &pairing); err != nil {
			return fmt.Errorf("offers: read established offer uuid=%s: %w", uuid, err)
		}
		if isBuy != 1 || pairing != PairingNone {
			continue
		}
		var window int64
		err := conn.QueryRowContext(ctx, `SELECT window_opened_at_ms FROM usage_ideas
			WHERE user_id = ?1 AND character_id = ?2 AND item_id = ?3
			  AND first_served_at_ms <= ?4 AND last_served_at_ms >= ?4 - ?5
			ORDER BY first_served_at_ms DESC LIMIT 1`,
			s.owner, s.character, itemID, nowMs, buyAttributionMs).Scan(&window)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("offers: attribute buy uuid=%s: %w", uuid, err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO usage_uses
			(user_id, window_opened_at_ms, character_id, item_id, recorded_at_ms) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT DO NOTHING`, s.owner, window, s.character, itemID, nowMs); err != nil {
			return fmt.Errorf("offers: record use uuid=%s: %w", uuid, err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO usage_allocated_buys
			(user_id, character_id, offer_uuid, window_opened_at_ms, item_id, allocated_at_ms) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT DO NOTHING`, s.owner, s.character, uuid, window, itemID, nowMs); err != nil {
			return fmt.Errorf("offers: allocate buy uuid=%s: %w", uuid, err)
		}
		if err := reachObservationStage(ctx, "allocation"); err != nil {
			return err
		}
	}
	return nil
}

// LiveOffer is one active Offer of a client's complete game read.
type LiveOffer struct {
	Slot   int64
	ItemID int64
	IsBuy  bool
}

// AllocatedHolding is what free sell guidance covers for one item: Units are
// allocated units that FIFO matching has not sold and no active sell Offer of
// the live read will sell, and ActiveBuys counts allocated buy Offers that
// read still shows active.
type AllocatedHolding struct {
	ItemID     int64
	ItemName   string
	Units      int64
	ActiveBuys int
}

// AllocatedHoldings is this Character's allocated Holdings needing action,
// by item. Sales consume the oldest units first, whichever window they fall
// in, so guidance for an allocated buy ends exactly as its units are sold. An
// active sell Offer's unsold remainder is consumed the same way; one the
// journal has not yet seen covers every unit of its item, so the live read
// never receives a second instruction for units already offered.
func (s *Offers) AllocatedHoldings(live []LiveOffer) (map[int64]AllocatedHolding, error) {
	allocated, err := s.allocatedOffers()
	if err != nil || len(allocated) == 0 {
		return map[int64]AllocatedHolding{}, err
	}
	lots, offers, err := s.heldLots()
	if err != nil {
		return nil, err
	}
	pending := map[int64]int64{}
	activeBuys := map[string]bool{}
	for _, l := range live {
		o, found := liveOfferOf(offers, l)
		switch {
		case l.IsBuy:
			if found && allocated[o.UUID] {
				activeBuys[o.UUID] = true
			}
		case found:
			pending[l.ItemID] = min(MaxSafeInteger, pending[l.ItemID]+max(0, o.QtyTotal-o.QtyFilled))
		default:
			pending[l.ItemID] = MaxSafeInteger
		}
	}
	out := map[int64]AllocatedHolding{}
	add := func(uuid string, units int64, active int) {
		o := offers[uuid]
		h := out[o.ItemID]
		h.ItemID, h.ItemName = o.ItemID, o.ItemName
		h.Units = min(MaxSafeInteger, h.Units+units)
		h.ActiveBuys += active
		out[o.ItemID] = h
	}
	for item, queue := range lots {
		for _, l := range consumeLots(queue, pending[item]) {
			if allocated[l.uuid] {
				add(l.uuid, l.qty, 0)
			}
		}
	}
	for uuid := range activeBuys {
		add(uuid, 0, 1)
	}
	return out, nil
}

// liveOfferOf is the open, present counted Offer the live read's Offer is.
func liveOfferOf(offers map[string]Offer, l LiveOffer) (Offer, bool) {
	var match Offer
	found := false
	for _, o := range offers {
		if o.Slot == nil || *o.Slot != l.Slot || o.ItemID != l.ItemID || o.IsBuy != l.IsBuy || o.Departed || !IsOpenOfferState(o.State) {
			continue
		}
		if !found || o.ImportedAtMs > match.ImportedAtMs {
			match, found = o, true
		}
	}
	return match, found
}

func (s *Offers) allocatedOffers() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT offer_uuid FROM usage_allocated_buys WHERE user_id = ? AND character_id = ?`,
		s.owner, s.character)
	if err != nil {
		return nil, fmt.Errorf("offers: allocated buys: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var uuid string
		if err := rows.Scan(&uuid); err != nil {
			return nil, fmt.Errorf("offers: allocated buys: %w", err)
		}
		out[uuid] = true
	}
	return out, rows.Err()
}
