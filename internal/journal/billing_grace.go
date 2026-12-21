package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// Renewal grace is owned by the app, not Stripe. billing_accounts holds the
// failed renewal's period and its fixed deadline; grace_expired_at_ms marks
// the fallback to the Free tier. billing_grace_assignments is the paid
// assignments as they stood at that fallback, with each slot's clock, so a
// later payment restores them exactly. A Character the user released during
// the fallback is recognised by its ended free-slot assignment, so the
// snapshot itself never changes after it is taken.
const billingGraceSchema = `
CREATE TABLE billing_grace_assignments (
 user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
 slot_id TEXT NOT NULL,
 character_id TEXT NOT NULL,
 cooldown_ends_at_ms INTEGER,
 PRIMARY KEY (user_id,slot_id),
 UNIQUE (user_id,character_id),
 FOREIGN KEY (user_id,slot_id) REFERENCES character_slots(user_id,slot_id),
 FOREIGN KEY (user_id,character_id) REFERENCES characters(user_id,character_id)
);
`

// An expired grace has fallen back to the Free tier, so it grants no
// capacity, and it keeps the deadline it expired at. Reconciliation writes
// the billing row once from billing.Next, so no write passes through either.
const billingGraceInvariant = `
CREATE TRIGGER billing_accounts_insert_expired_grace
    BEFORE INSERT ON billing_accounts
    WHEN NEW.grace_expired_at_ms IS NOT NULL AND (NEW.capacity > 0 OR NEW.grace_deadline_ms IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'billing_accounts: an expired grace needs capacity 0 and its deadline');
END;
CREATE TRIGGER billing_accounts_update_expired_grace
    BEFORE UPDATE OF capacity, grace_deadline_ms, grace_expired_at_ms ON billing_accounts
    WHEN NEW.grace_expired_at_ms IS NOT NULL AND (NEW.capacity > 0 OR NEW.grace_deadline_ms IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'billing_accounts: an expired grace needs capacity 0 and its deadline');
END;
`

// ErrBillingPaymentOverdue refuses a purchase or capacity change while a
// renewal is unpaid: the remedy is paying it, which restores the plan.
var ErrBillingPaymentOverdue = errors.New("journal: a renewal payment is overdue")

// RenewalGrace is an Account's failed renewal. Paid assignments keep working
// until DeadlineMs. ExpiredAtMs is set once the Account fell back to the Free
// tier; paying the overdue invoice then restores the paid assignments.
type RenewalGrace struct {
	DeadlineMs  int64
	ExpiredAtMs *int64
}

// PaymentStatus is the outcome of the latest non-abandoned purchase or capacity
// increase. A completed event clears an earlier pending or failed notice.
type PaymentStatus string

const (
	PaymentPending PaymentStatus = "pending"
	PaymentFailed  PaymentStatus = "failed"
)

func readPaymentStatus(ctx context.Context, q rowQuerier, userID auth.UserID) (PaymentStatus, error) {
	var status sql.NullString
	err := q.QueryRowContext(ctx, `SELECT status FROM (
		SELECT status,created_at_ms,purchase_id AS event_id FROM billing_purchases WHERE user_id=?1 AND status!='abandoned'
		UNION ALL
		SELECT status,created_at_ms,increase_id AS event_id FROM billing_increases WHERE user_id=?1
	) ORDER BY created_at_ms DESC,event_id DESC LIMIT 1`, string(userID)).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	switch PaymentStatus(status.String) {
	case PaymentPending, PaymentFailed:
		return PaymentStatus(status.String), nil
	case "failed_unsent":
		return PaymentFailed, nil
	}
	return "", nil
}

// RestoredPlan is what the last recovery from an expired grace restored: the
// Characters its purchased slots cover, in slot order.
type RestoredPlan struct {
	AtMs         int64
	CharacterIDs []string
}

func readRenewalGrace(ctx context.Context, q rowQuerier, userID auth.UserID) (*RenewalGrace, error) {
	var deadline, expired sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT grace_deadline_ms,grace_expired_at_ms FROM billing_accounts WHERE user_id=?`, string(userID)).Scan(&deadline, &expired)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !deadline.Valid {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	grace := &RenewalGrace{DeadlineMs: deadline.Int64}
	if expired.Valid {
		grace.ExpiredAtMs = &expired.Int64
	}
	return grace, nil
}

// Restored is the plan the last recovery restored, nil when none did since
// the period last renewed normally.
func (b *BillingRepository) Restored(ctx context.Context) (*RestoredPlan, error) {
	return b.restored(ctx, b.db)
}

func (b *BillingRepository) restored(ctx context.Context, q rowQuerier) (*RestoredPlan, error) {
	var at sql.NullInt64
	var ids string
	err := q.QueryRowContext(ctx, `SELECT restored_at_ms,restored_character_ids FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&at, &ids)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !at.Valid {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plan := &RestoredPlan{AtMs: at.Int64}
	return plan, json.Unmarshal([]byte(ids), &plan.CharacterIDs)
}

// graceDue reports whether an Account's unpaid renewal has passed its grace
// deadline and still holds paid capacity.
const graceDue = `SELECT EXISTS(SELECT 1 FROM billing_accounts WHERE user_id=?1 AND grace_deadline_ms<=?2 AND grace_expired_at_ms IS NULL AND capacity>0)`

// ExpireGrace falls back to the Free tier once the grace deadline has
// passed. It needs no Stripe read, so the deadline takes effect while Stripe
// is still retrying and with no webhook or client connected. It reports
// whether this call expired the grace.
func (b *BillingRepository) ExpireGrace(ctx context.Context, nowMs int64) (bool, error) {
	var due bool
	if err := b.db.QueryRowContext(ctx, graceDue, b.userID, nowMs).Scan(&due); err != nil || !due {
		return false, err
	}
	expired := false
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		expired, err = expireGrace(ctx, conn, b.userID, nowMs)
		return err
	})
	return expired, err
}

// expireGrace falls back to the Free tier on the caller's transaction once
// the deadline has passed. The row is written once, after the slots.
func expireGrace(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) (bool, error) {
	var due bool
	if err := conn.QueryRowContext(ctx, graceDue, userID, nowMs).Scan(&due); err != nil || !due {
		return false, err
	}
	if err := fallBackWithSnapshot(ctx, conn, userID, nowMs); err != nil {
		return false, err
	}
	_, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET capacity=0,grace_expired_at_ms=?,future_revision=future_revision+1 WHERE user_id=?`, nowMs, userID)
	return err == nil, err
}

// fallBackWithSnapshot snapshots the paid assignments with their slots'
// clocks, then retires the purchased slots and gives the free slot to the
// Primary character. It leaves the billing row to its caller.
func fallBackWithSnapshot(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `DELETE FROM billing_grace_assignments WHERE user_id=?`, userID); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO billing_grace_assignments(user_id,slot_id,character_id,cooldown_ends_at_ms)
		SELECT a.user_id,a.slot_id,a.character_id,s.cooldown_ends_at_ms FROM character_assignments a
		JOIN character_slots s ON s.user_id=a.user_id AND s.slot_id=a.slot_id
		WHERE a.user_id=? AND a.ended_at_ms IS NULL AND s.kind='purchased' AND s.retired_at_ms IS NULL`, userID); err != nil {
		return err
	}
	return fallBackToPrimary(ctx, conn, userID, nowMs)
}

// restoreSource is a recovery from an expired grace: when the Account fell
// back, and, once restored, the Characters its purchased slots cover.
type restoreSource struct {
	expiredAtMs int64
	covered     []string
}

type graceAssignment struct {
	slotID, characterID string
	cooldown            sql.NullInt64
}

func readGraceAssignments(ctx context.Context, conn *sql.Conn, userID auth.UserID) ([]graceAssignment, error) {
	rows, err := conn.QueryContext(ctx, `SELECT g.slot_id,g.character_id,g.cooldown_ends_at_ms FROM billing_grace_assignments g
		JOIN character_slots s ON s.user_id=g.user_id AND s.slot_id=g.slot_id
		WHERE g.user_id=? ORDER BY s.created_at_ms,s.slot_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []graceAssignment
	for rows.Next() {
		var g graceAssignment
		if err := rows.Scan(&g.slotID, &g.characterID, &g.cooldown); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// restoreGraceAssignments puts the snapshot back once its slots are active
// again. Each snapshot slot gets its clock back. A snapshot Character returns
// to its slot unless the user released it from the free slot during the
// fallback; the Character holding the free slot at payment returns to its
// own slot, or, when it was a free replacement, takes an open purchased slot
// as an initial placement that leaves every clock alone.
func restoreGraceAssignments(ctx context.Context, conn *sql.Conn, userID auth.UserID, snapshot []graceAssignment, freeHolder string, restore *restoreSource, nowMs int64) error {
	released := map[string]bool{}
	rows, err := conn.QueryContext(ctx, `SELECT DISTINCT a.character_id FROM character_assignments a
		JOIN character_slots s ON s.user_id=a.user_id AND s.slot_id=a.slot_id
		WHERE a.user_id=? AND s.kind='free' AND a.assigned_at_ms>=? AND a.ended_at_ms IS NOT NULL`, userID, restore.expiredAtMs)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		released[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	restored := map[string]bool{}
	for _, g := range snapshot {
		if _, err := conn.ExecContext(ctx, `UPDATE character_slots SET cooldown_ends_at_ms=? WHERE user_id=? AND slot_id=?`, g.cooldown, userID, g.slotID); err != nil {
			return err
		}
		if g.characterID != freeHolder && released[g.characterID] {
			continue
		}
		var open bool
		if err := conn.QueryRowContext(ctx, `SELECT s.retired_at_ms IS NULL
			AND NOT EXISTS(SELECT 1 FROM character_assignments a WHERE a.user_id=s.user_id AND a.slot_id=s.slot_id AND a.ended_at_ms IS NULL)
			AND NOT EXISTS(SELECT 1 FROM character_assignments a WHERE a.user_id=s.user_id AND a.character_id=? AND a.ended_at_ms IS NULL)
			FROM character_slots s WHERE s.user_id=? AND s.slot_id=?`, g.characterID, userID, g.slotID).Scan(&open); err != nil {
			return err
		}
		if !open {
			continue
		}
		if err := insertAssignment(ctx, conn, userID, g.slotID, g.characterID, nowMs); err != nil {
			return err
		}
		restored[g.characterID] = true
	}
	if freeHolder != "" && !restored[freeHolder] {
		var slot string
		err := conn.QueryRowContext(ctx, `SELECT s.slot_id FROM character_slots s WHERE s.user_id=?1 AND s.kind='purchased' AND s.retired_at_ms IS NULL
			AND NOT EXISTS(SELECT 1 FROM character_assignments a WHERE a.user_id=s.user_id AND a.slot_id=s.slot_id AND a.ended_at_ms IS NULL)
			ORDER BY coalesce(`+lastSlotHolder+`=?2,0) DESC,`+lastSlotHolder+` IS NULL DESC,s.created_at_ms,s.slot_id LIMIT 1`, userID, freeHolder).Scan(&slot)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if slot != "" {
			if err := insertAssignment(ctx, conn, userID, slot, freeHolder, nowMs); err != nil {
				return err
			}
		}
	}
	return nil
}

// coveredPurchasedCharacters reads the assignments left after all restoration
// and scheduled selection have finished.
func coveredPurchasedCharacters(ctx context.Context, conn *sql.Conn, userID auth.UserID) ([]string, error) {
	covered := []string{}
	rows, err := conn.QueryContext(ctx, `SELECT a.character_id FROM character_assignments a
		JOIN character_slots s ON s.user_id=a.user_id AND s.slot_id=a.slot_id
		WHERE a.user_id=? AND a.ended_at_ms IS NULL AND s.kind='purchased' AND s.retired_at_ms IS NULL ORDER BY s.created_at_ms,s.slot_id`, userID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		covered = append(covered, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return covered, nil
}

// fallBackToPrimary ends every paid assignment, retires the purchased slots
// with their clocks and gives an open free slot to the Primary character.
// Other Characters stay linked and inactive.
func fallBackToPrimary(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms=? WHERE user_id=? AND ended_at_ms IS NULL AND slot_id IN (SELECT slot_id FROM character_slots WHERE user_id=? AND kind='purchased')`, nowMs, userID, userID); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `UPDATE character_slots SET retired_at_ms=? WHERE user_id=? AND kind='purchased' AND retired_at_ms IS NULL`, nowMs, userID); err != nil {
		return err
	}
	var primary string
	if err := conn.QueryRowContext(ctx, `SELECT character_id FROM primary_characters WHERE user_id=?`, userID).Scan(&primary); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	free, err := freeSlot(ctx, conn, userID, nowMs)
	if err != nil {
		return err
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments WHERE user_id=? AND (slot_id=? OR character_id=?) AND ended_at_ms IS NULL`, userID, free, primary).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return insertAssignment(ctx, conn, userID, free, primary, nowMs)
	}
	return nil
}
