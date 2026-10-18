package journal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/billing"
)

// Billing data belongs to the Account. A pending purchase is durable before
// its Checkout Session exists; Stripe creation is retried by its purchase id.
// The partial index prevents a second payable Checkout for the same Account.
const billingSchema = `
CREATE TABLE billing_accounts (
 user_id TEXT PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
 customer_id TEXT UNIQUE,
 subscription_id TEXT UNIQUE,
 subscription_status TEXT,
 interval TEXT CHECK (interval IS NULL OR interval IN ('monthly','annual')),
 capacity INTEGER NOT NULL DEFAULT 0 CHECK (capacity IN (0,1,3,5,7)),
 period_end_ms INTEGER,
 reconciliation_seq INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE billing_purchases (
 purchase_id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
 mutation_key TEXT NOT NULL,
 characters INTEGER NOT NULL CHECK (characters IN (1,3,5,7)),
 interval TEXT NOT NULL CHECK (interval IN ('monthly','annual')),
 target_character_id TEXT,
 session_id TEXT UNIQUE,
 checkout_url TEXT,
 status TEXT NOT NULL CHECK (status IN ('pending','completed','abandoned','failed')),
 created_at_ms INTEGER NOT NULL,
 FOREIGN KEY (user_id,target_character_id) REFERENCES characters(user_id,character_id),
 UNIQUE (user_id,mutation_key)
);
CREATE UNIQUE INDEX billing_one_pending_purchase ON billing_purchases(user_id) WHERE status='pending';
CREATE TABLE billing_events (
 event_id TEXT PRIMARY KEY,
 customer_id TEXT,
 applied_at_ms INTEGER NOT NULL
);
CREATE TABLE billing_contexts (
 handle_digest BLOB PRIMARY KEY,
 characters INTEGER NOT NULL CHECK(characters IN (1,3,5,7)),
 interval TEXT NOT NULL CHECK(interval IN ('monthly','annual')),
 target_character_id TEXT,
 expires_at_ms INTEGER NOT NULL
);
`

var (
	ErrBillingMutationConflict    = errors.New("journal: billing mutation key used with different input")
	ErrBillingPurchasePending     = errors.New("journal: another purchase is pending")
	ErrBillingAlreadyPaid         = errors.New("journal: Account already has a subscription")
	ErrBillingPurchaseUnavailable = errors.New("journal: purchase unavailable")
)

type BillingPurchase struct {
	ID, MutationKey, TargetCharacterID, SessionID, CheckoutURL, Status string
	Characters                                                         int
	Interval                                                           billing.Interval
	CreatedAtMs                                                        int64
}

type BillingAccount struct {
	CustomerID, SubscriptionID, SubscriptionStatus string
	Interval                                       billing.Interval
	Capacity                                       int
	PeriodEndMs                                    int64
	ReconciliationSeq                              int64
	Purchases                                      []BillingPurchase
}

type BillingRepository struct {
	db     *sql.DB
	userID auth.UserID
}

func (u *UserJournal) Billing() *BillingRepository {
	return &BillingRepository{db: u.j.db, userID: u.userID}
}

func (b *BillingRepository) StartPurchase(ctx context.Context, key string, plan billing.Plan, target string, nowMs int64) (BillingPurchase, error) {
	var p BillingPurchase
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		if err := conn.QueryRowContext(ctx, `SELECT purchase_id,mutation_key,characters,interval,coalesce(target_character_id,''),coalesce(session_id,''),coalesce(checkout_url,''),status,created_at_ms FROM billing_purchases WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&p.ID, &p.MutationKey, &p.Characters, &p.Interval, &p.TargetCharacterID, &p.SessionID, &p.CheckoutURL, &p.Status, &p.CreatedAtMs); err == nil {
			if p.Characters != plan.Characters || p.Interval != plan.Interval || p.TargetCharacterID != target {
				return ErrBillingMutationConflict
			}
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var exists int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM billing_purchases WHERE user_id=? AND status='pending'`, b.userID).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return ErrBillingPurchasePending
		}
		var capacity int
		if err := conn.QueryRowContext(ctx, `SELECT coalesce((SELECT capacity FROM billing_accounts WHERE user_id=?),0)`, b.userID).Scan(&capacity); err != nil {
			return err
		}
		if capacity > 0 {
			return ErrBillingAlreadyPaid
		}
		if target != "" {
			var owns int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM characters WHERE user_id=? AND character_id=?`, b.userID, target).Scan(&owns); err != nil {
				return err
			}
			if owns == 0 {
				return ErrCharacterNotFound
			}
		}
		id, err := uuid.NewRandom()
		if err != nil {
			return err
		}
		p = BillingPurchase{ID: id.String(), MutationKey: key, Characters: plan.Characters, Interval: plan.Interval, TargetCharacterID: target, Status: "pending", CreatedAtMs: nowMs}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_purchases(purchase_id,user_id,mutation_key,characters,interval,target_character_id,status,created_at_ms) VALUES(?,?,?,?,?,?,?,?)`, p.ID, b.userID, key, p.Characters, p.Interval, nullable(target), p.Status, nowMs)
		if err != nil {
			return fmt.Errorf("journal: start billing purchase: %w", err)
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_accounts(user_id) VALUES(?) ON CONFLICT(user_id) DO NOTHING`, b.userID)
		return err
	})
	return p, err
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (b *BillingRepository) SetCustomer(ctx context.Context, customerID string) error {
	return withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET customer_id=? WHERE user_id=? AND (customer_id IS NULL OR customer_id=?)`, customerID, b.userID, customerID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrBillingMutationConflict
		}
		return nil
	})
}

func (b *BillingRepository) SetCheckout(ctx context.Context, purchaseID, sessionID, url string) error {
	return withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `UPDATE billing_purchases SET session_id=?,checkout_url=? WHERE user_id=? AND purchase_id=? AND status='pending' AND (session_id IS NULL OR session_id=?)`, sessionID, url, b.userID, purchaseID, sessionID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrBillingPurchaseUnavailable
		}
		return nil
	})
}

func (b *BillingRepository) Snapshot(ctx context.Context) (BillingAccount, error) {
	var a BillingAccount
	err := b.db.QueryRowContext(ctx, `SELECT coalesce(customer_id,''),coalesce(subscription_id,''),coalesce(subscription_status,''),coalesce(interval,''),capacity,coalesce(period_end_ms,0),reconciliation_seq FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&a.CustomerID, &a.SubscriptionID, &a.SubscriptionStatus, &a.Interval, &a.Capacity, &a.PeriodEndMs, &a.ReconciliationSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	rows, err := b.db.QueryContext(ctx, `SELECT purchase_id,mutation_key,characters,interval,coalesce(target_character_id,''),coalesce(session_id,''),coalesce(checkout_url,''),status,created_at_ms FROM billing_purchases WHERE user_id=? ORDER BY created_at_ms,purchase_id`, b.userID)
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var p BillingPurchase
		if err := rows.Scan(&p.ID, &p.MutationKey, &p.Characters, &p.Interval, &p.TargetCharacterID, &p.SessionID, &p.CheckoutURL, &p.Status, &p.CreatedAtMs); err != nil {
			return a, err
		}
		a.Purchases = append(a.Purchases, p)
	}
	return a, rows.Err()
}

// ReconciliationTicket reserves the latest observation number before an
// external Stripe read. An older read can no longer overwrite a newer one.
type ReconciliationTicket struct {
	Seq        int64
	CustomerID string
	SessionIDs []string
}

func (b *BillingRepository) BeginReconciliation(ctx context.Context) (ReconciliationTicket, error) {
	var t ReconciliationTicket
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var status string
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(a.customer_id,''),a.reconciliation_seq,u.status FROM billing_accounts a JOIN users u ON u.user_id=a.user_id WHERE a.user_id=?`, b.userID).Scan(&t.CustomerID, &t.Seq, &status); err != nil {
			return err
		}
		if status != "active" || t.CustomerID == "" {
			return ErrBillingPurchaseUnavailable
		}
		t.Seq++
		if _, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET reconciliation_seq=? WHERE user_id=?`, t.Seq, b.userID); err != nil {
			return err
		}
		rows, err := conn.QueryContext(ctx, `SELECT session_id FROM billing_purchases WHERE user_id=? AND status='pending' AND session_id IS NOT NULL`, b.userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			t.SessionIDs = append(t.SessionIDs, id)
		}
		return rows.Err()
	})
	return t, err
}

// ApplyReconciliation commits the observation, purchase outcomes, and all
// assignment/capacity effects together. A newer reserved read wins.
func (b *BillingRepository) ApplyReconciliation(ctx context.Context, t ReconciliationTicket, d billing.Decision, eventID string, nowMs int64) (bool, error) {
	applied := false
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var seq int64
		var status string
		if err := conn.QueryRowContext(ctx, `SELECT a.reconciliation_seq,u.status FROM billing_accounts a JOIN users u ON u.user_id=a.user_id WHERE a.user_id=?`, b.userID).Scan(&seq, &status); err != nil {
			return err
		}
		if seq != t.Seq || status != "active" {
			return nil
		}
		if eventID != "" {
			var n int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM billing_events WHERE event_id=?`, eventID).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				return nil
			}
		}
		var subID, subStatus, interval any
		var end any
		if d.Current != nil {
			subID, subStatus, interval = d.Current.SubscriptionID, d.Current.Status, string(d.Current.Interval)
			end = d.Current.CurrentPeriodEndMs
		}
		if _, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET subscription_id=?,subscription_status=?,interval=?,capacity=?,period_end_ms=? WHERE user_id=?`, subID, subStatus, interval, d.Capacity, end, b.userID); err != nil {
			return err
		}
		for sessionID, outcome := range d.Outcomes {
			if _, err := conn.ExecContext(ctx, `UPDATE billing_purchases SET status=? WHERE user_id=? AND session_id=? AND status='pending'`, outcome, b.userID, sessionID); err != nil {
				return err
			}
		}
		if err := syncBillingSlots(ctx, conn, b.userID, d.Capacity, nowMs); err != nil {
			return err
		}
		if eventID != "" {
			if _, err := conn.ExecContext(ctx, `INSERT INTO billing_events(event_id,customer_id,applied_at_ms) VALUES(?,?,?)`, eventID, t.CustomerID, nowMs); err != nil {
				return err
			}
		}
		applied = true
		return nil
	})
	return applied, err
}

func syncBillingSlots(ctx context.Context, conn *sql.Conn, userID auth.UserID, capacity int, nowMs int64) error {
	// Move the existing free holder before opening paid capacity. The move is
	// an initial assignment, so insertAssignment does not start a cooldown.
	if capacity > 0 {
		var freeHolder string
		err := conn.QueryRowContext(ctx, `SELECT a.character_id FROM character_assignments a JOIN character_slots s ON s.slot_id=a.slot_id AND s.user_id=a.user_id WHERE a.user_id=? AND s.kind='free' AND a.ended_at_ms IS NULL`, userID).Scan(&freeHolder)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if freeHolder != "" {
			if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms=? WHERE user_id=? AND character_id=? AND ended_at_ms IS NULL`, nowMs, userID, freeHolder); err != nil {
				return err
			}
		}
		rows, err := conn.QueryContext(ctx, `SELECT slot_id FROM character_slots WHERE user_id=? AND kind='purchased' ORDER BY created_at_ms,slot_id`, userID)
		if err != nil {
			return err
		}
		var slots []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			slots = append(slots, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for len(slots) < capacity {
			id, err := uuid.NewRandom()
			if err != nil {
				return err
			}
			if _, err := conn.ExecContext(ctx, `INSERT INTO character_slots(slot_id,user_id,kind,created_at_ms) VALUES(?,?,'purchased',?)`, id.String(), userID, nowMs); err != nil {
				return err
			}
			slots = append(slots, id.String())
		}
		for i, id := range slots {
			var retired any
			if i >= capacity {
				retired = nowMs
			}
			if _, err := conn.ExecContext(ctx, `UPDATE character_slots SET retired_at_ms=? WHERE user_id=? AND slot_id=?`, retired, userID, id); err != nil {
				return err
			}
			if retired != nil {
				if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms=? WHERE user_id=? AND slot_id=? AND ended_at_ms IS NULL`, nowMs, userID, id); err != nil {
					return err
				}
			}
		}
		if freeHolder != "" {
			if err := insertAssignment(ctx, conn, userID, slots[0], freeHolder, nowMs); err != nil {
				return err
			}
		}
		// A requested target is assigned only if no later explicit change to it
		// occurred since the purchase was started.
		var target string
		var started int64
		err = conn.QueryRowContext(ctx, `SELECT coalesce(target_character_id,''),created_at_ms FROM billing_purchases WHERE user_id=? AND status='completed' ORDER BY created_at_ms DESC LIMIT 1`, userID).Scan(&target, &started)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if target != "" && target != freeHolder {
			var changed int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments WHERE user_id=? AND character_id=? AND (assigned_at_ms>=? OR ended_at_ms>=?)`, userID, target, started, started).Scan(&changed); err != nil {
				return err
			}
			if changed == 0 {
				for _, id := range slots[:capacity] {
					var occupied int
					if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments WHERE user_id=? AND slot_id=? AND ended_at_ms IS NULL`, userID, id).Scan(&occupied); err != nil {
						return err
					}
					if occupied == 0 {
						return insertAssignment(ctx, conn, userID, id, target, nowMs)
					}
				}
			}
		}
		return nil
	}
	// Ending a Subscription falls back to the Primary character on the free
	// slot, while retired paid slots preserve their assignment history.
	if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms=? WHERE user_id=? AND ended_at_ms IS NULL AND slot_id IN (SELECT slot_id FROM character_slots WHERE user_id=? AND kind='purchased')`, nowMs, userID, userID); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `UPDATE character_slots SET retired_at_ms=? WHERE user_id=? AND kind='purchased' AND retired_at_ms IS NULL`, nowMs, userID); err != nil {
		return err
	}
	var primary, free string
	if err := conn.QueryRowContext(ctx, `SELECT character_id FROM primary_characters WHERE user_id=?`, userID).Scan(&primary); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	if err := conn.QueryRowContext(ctx, `SELECT slot_id FROM character_slots WHERE user_id=? AND kind='free'`, userID).Scan(&free); err != nil {
		return err
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments WHERE user_id=? AND slot_id=? AND ended_at_ms IS NULL`, userID, free).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return insertAssignment(ctx, conn, userID, free, primary, nowMs)
	}
	return nil
}

// BillingAccountsDue is the scheduler's only unscoped billing read. It
// returns Account ids, then the caller opens an Account-scoped repository.
func (j *Journal) BillingAccountsDue(ctx context.Context) ([]auth.UserID, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT a.user_id FROM billing_accounts a JOIN users u ON u.user_id=a.user_id WHERE u.status='active' AND a.customer_id IS NOT NULL AND (a.subscription_id IS NOT NULL OR EXISTS(SELECT 1 FROM billing_purchases p WHERE p.user_id=a.user_id AND p.status='pending'))`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []auth.UserID
	for rows.Next() {
		var id auth.UserID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (j *Journal) BillingAccountForCustomer(ctx context.Context, customerID string) (auth.UserID, error) {
	var id auth.UserID
	err := j.db.QueryRowContext(ctx, `SELECT user_id FROM billing_accounts WHERE customer_id=?`, customerID).Scan(&id)
	return id, err
}

type BillingContext struct {
	Plan              billing.Plan
	TargetCharacterID string
}

// CreateBillingContext stores a visitor's choice under an opaque handle.
// It cannot select an Account; checkout resolves any target inside the
// authenticated Account before making a purchase intent.
func (j *Journal) CreateBillingContext(ctx context.Context, choice BillingContext, expiresAtMs int64) (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	handle := id.String()
	digest := sha256.Sum256([]byte(handle))
	_, err = j.db.ExecContext(ctx, `INSERT INTO billing_contexts(handle_digest,characters,interval,target_character_id,expires_at_ms) VALUES(?,?,?,?,?)`, digest[:], choice.Plan.Characters, choice.Plan.Interval, nullable(choice.TargetCharacterID), expiresAtMs)
	return handle, err
}

func (j *Journal) ReadBillingContext(ctx context.Context, handle string, nowMs int64) (BillingContext, error) {
	var choice BillingContext
	if _, err := uuid.Parse(handle); err != nil {
		return choice, ErrBillingPurchaseUnavailable
	}
	digest := sha256.Sum256([]byte(handle))
	err := j.db.QueryRowContext(ctx, `SELECT characters,interval,coalesce(target_character_id,'') FROM billing_contexts WHERE handle_digest=? AND expires_at_ms>?`, digest[:], nowMs).Scan(&choice.Plan.Characters, &choice.Plan.Interval, &choice.TargetCharacterID)
	if errors.Is(err, sql.ErrNoRows) {
		return choice, ErrBillingPurchaseUnavailable
	}
	return choice, err
}
