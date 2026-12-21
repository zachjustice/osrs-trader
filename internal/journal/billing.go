package journal

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/billing"
)

const legacyBillingContextDigest = "legacy"

const billingContextExpiryIndex = `CREATE INDEX billing_contexts_expiry ON billing_contexts(expires_at_ms);`

// Billing data belongs to the Account. A pending purchase and its fixed
// Checkout parameters are durable before Stripe creation is attempted.
// The partial indexes prevent a second pending purchase or increase;
// reserveBillingMutation keeps the two from coexisting.
const billingSchema = `
CREATE TABLE billing_accounts (
 user_id TEXT PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
 customer_id TEXT UNIQUE,
 subscription_id TEXT UNIQUE,
 subscription_status TEXT,
 interval TEXT CHECK (interval IS NULL OR interval IN ('monthly','annual')),
 capacity INTEGER NOT NULL DEFAULT 0 CHECK (capacity IN (0,1,3,5,7)),
 period_end_ms INTEGER,
 reconciliation_seq INTEGER NOT NULL DEFAULT 0,
 stripe_period_end_ms INTEGER NOT NULL DEFAULT 0,
 stripe_invoice_created INTEGER NOT NULL DEFAULT 0,
 stripe_invoice_id TEXT NOT NULL DEFAULT '',
 stripe_stage INTEGER NOT NULL DEFAULT 0,
 future_revision INTEGER NOT NULL DEFAULT 0,
 grace_period_end_ms INTEGER,
 grace_deadline_ms INTEGER,
 grace_expired_at_ms INTEGER,
 restored_at_ms INTEGER,
 restored_character_ids TEXT NOT NULL DEFAULT '[]'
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
 checkout_origin TEXT NOT NULL DEFAULT '',
 checkout_expires_at_ms INTEGER NOT NULL DEFAULT 0,
 target_superseded INTEGER NOT NULL DEFAULT 0,
 context_digest TEXT NOT NULL DEFAULT '',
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
` + billingContextExpiryIndex + `
CREATE TABLE billing_increases (
 increase_id TEXT PRIMARY KEY,
 user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
 mutation_key TEXT NOT NULL,
 characters INTEGER NOT NULL CHECK(characters IN (3,5,7)),
 target_character_id TEXT,
 subscription_id TEXT NOT NULL,
 invoice_id TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL CHECK(status IN ('pending','completed','failed','failed_unsent')),
 created_at_ms INTEGER NOT NULL,
 proration_date INTEGER NOT NULL DEFAULT 0,
 target_state TEXT NOT NULL DEFAULT 'open' CHECK (target_state IN ('open','assigned','superseded','retired')),
 FOREIGN KEY (user_id,target_character_id) REFERENCES characters(user_id,character_id),
 UNIQUE(user_id,mutation_key)
);
CREATE UNIQUE INDEX billing_one_pending_increase ON billing_increases(user_id) WHERE status='pending';
CREATE TABLE billing_futures (user_id TEXT PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE, subscription_id TEXT NOT NULL, quantity INTEGER NOT NULL CHECK(quantity BETWEEN 1 AND 4), interval TEXT NOT NULL CHECK(interval IN ('monthly','annual')), renew INTEGER NOT NULL CHECK(renew IN (0,1)), effective_at_ms INTEGER NOT NULL, kept_character_ids TEXT NOT NULL DEFAULT '[]', reduction INTEGER NOT NULL DEFAULT 0 CHECK(reduction IN (0,1)));
CREATE TABLE billing_reduction_mutations (user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE, mutation_key TEXT NOT NULL, revision INTEGER NOT NULL, quantity INTEGER NOT NULL, kept_character_ids TEXT NOT NULL, result_revision INTEGER NOT NULL, result_json TEXT NOT NULL DEFAULT '', PRIMARY KEY(user_id,mutation_key));
CREATE TABLE billing_future_mutations (user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE, mutation_key TEXT NOT NULL, revision INTEGER NOT NULL, renew INTEGER NOT NULL CHECK(renew IN (0,1)), result_revision INTEGER NOT NULL, PRIMARY KEY(user_id,mutation_key));
CREATE TABLE billing_interval_mutations (user_id TEXT NOT NULL REFERENCES users(user_id) ON DELETE CASCADE, mutation_key TEXT NOT NULL, revision INTEGER NOT NULL, interval TEXT NOT NULL CHECK(interval IN ('monthly','annual')), result_revision INTEGER NOT NULL, PRIMARY KEY(user_id,mutation_key));
` + billingGraceSchema + billingGraceInvariant + billingCancellationSchema

var (
	ErrBillingMutationConflict    = errors.New("journal: billing mutation key used with different input")
	ErrBillingPurchasePending     = errors.New("journal: another billing mutation is pending")
	ErrBillingAlreadyPaid         = errors.New("journal: Account already has a subscription")
	ErrBillingPurchaseUnavailable = errors.New("journal: purchase unavailable")
	ErrBillingTargetAssigned      = errors.New("journal: increase target already assigned")
	ErrBillingProrationDate       = errors.New("journal: increase quote has expired or has no proration date")
)

type BillingPurchase struct {
	ID, MutationKey, TargetCharacterID, SessionID, CheckoutURL, Status string
	Characters                                                         int
	Interval                                                           billing.Interval
	CreatedAtMs                                                        int64
	CheckoutOrigin, ContextDigest                                      string
	CheckoutExpiresAtMs                                                int64
	TargetSuperseded                                                   bool
}

func (p BillingPurchase) LegacyContext() bool { return p.ContextDigest == legacyBillingContextDigest }

type BillingAccount struct {
	CustomerID, SubscriptionID, SubscriptionStatus string
	Interval                                       billing.Interval
	Capacity                                       int
	PeriodEndMs                                    int64
	ReconciliationSeq                              int64
	Purchases                                      []BillingPurchase
}

type BillingRepository struct {
	db     *journalDB
	userID auth.UserID
}

func (u *UserJournal) Billing() *BillingRepository {
	return &BillingRepository{db: u.j.db, userID: u.userID}
}

func (b *BillingRepository) StartPurchase(ctx context.Context, key string, plan billing.Plan, target, origin string, nowMs int64, contextHandle ...string) (BillingPurchase, error) {
	digest := ""
	if len(contextHandle) != 0 && contextHandle[0] != "" {
		sum := sha256.Sum256([]byte(contextHandle[0]))
		digest = hex.EncodeToString(sum[:])
	}
	var p BillingPurchase
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var superseded int
		if err := conn.QueryRowContext(ctx, `SELECT purchase_id,mutation_key,characters,interval,coalesce(target_character_id,''),coalesce(session_id,''),coalesce(checkout_url,''),status,created_at_ms,checkout_origin,checkout_expires_at_ms,target_superseded,context_digest FROM billing_purchases WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&p.ID, &p.MutationKey, &p.Characters, &p.Interval, &p.TargetCharacterID, &p.SessionID, &p.CheckoutURL, &p.Status, &p.CreatedAtMs, &p.CheckoutOrigin, &p.CheckoutExpiresAtMs, &superseded, &p.ContextDigest); err == nil {
			p.TargetSuperseded = superseded != 0
			if p.Characters != plan.Characters || p.Interval != plan.Interval || p.TargetCharacterID != target {
				return ErrBillingMutationConflict
			}
			if p.LegacyContext() && digest != "" {
				var matches bool
				if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM billing_contexts WHERE handle_digest=? AND characters=? AND interval=? AND coalesce(target_character_id,'')=? AND expires_at_ms>?)`, digestBytes(contextHandle[0]), p.Characters, p.Interval, p.TargetCharacterID, nowMs).Scan(&matches); err != nil {
					return err
				}
				if !matches {
					return ErrBillingMutationConflict
				}
				if _, err := conn.ExecContext(ctx, `UPDATE billing_purchases SET context_digest=? WHERE purchase_id=?`, digest, p.ID); err != nil {
					return err
				}
				p.ContextDigest = digest
			} else if !p.LegacyContext() && p.ContextDigest != digest {
				return ErrBillingMutationConflict
			}
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var active bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE user_id=? AND status='active')`, b.userID).Scan(&active); err != nil {
			return err
		}
		if !active {
			return ErrBillingPurchaseUnavailable
		}
		var capacity int
		var overdue bool
		if err := conn.QueryRowContext(ctx, `SELECT coalesce((SELECT capacity FROM billing_accounts WHERE user_id=?1),0),EXISTS(SELECT 1 FROM billing_accounts WHERE user_id=?1 AND grace_deadline_ms IS NOT NULL)`, b.userID).Scan(&capacity, &overdue); err != nil {
			return err
		}
		// After grace expires the Subscription still exists; a second one
		// would bill twice, and paying the overdue invoice restores the plan.
		if overdue {
			return ErrBillingPaymentOverdue
		}
		if err := reserveBillingMutation(ctx, conn, b.userID); err != nil {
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
		p = BillingPurchase{ID: id.String(), MutationKey: key, Characters: plan.Characters, Interval: plan.Interval, TargetCharacterID: target, Status: "pending", CreatedAtMs: nowMs, CheckoutOrigin: origin, ContextDigest: digest, CheckoutExpiresAtMs: nowMs + 40*60*1000}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_purchases(purchase_id,user_id,mutation_key,characters,interval,target_character_id,status,created_at_ms,checkout_origin,checkout_expires_at_ms,context_digest) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, p.ID, b.userID, key, p.Characters, p.Interval, nullable(target), p.Status, nowMs, origin, p.CheckoutExpiresAtMs, digest)
		if err != nil {
			return fmt.Errorf("journal: start billing purchase: %w", err)
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_accounts(user_id) VALUES(?) ON CONFLICT(user_id) DO NOTHING`, b.userID)
		return err
	})
	return p, err
}

// PurchaseByMutationKey returns an Account-scoped saved purchase without creating one.
func (b *BillingRepository) PurchaseByMutationKey(ctx context.Context, key string) (BillingPurchase, error) {
	var p BillingPurchase
	var superseded int
	err := b.db.QueryRowContext(ctx, `SELECT purchase_id,mutation_key,characters,interval,coalesce(target_character_id,''),coalesce(session_id,''),coalesce(checkout_url,''),status,created_at_ms,checkout_origin,checkout_expires_at_ms,target_superseded,context_digest FROM billing_purchases WHERE user_id=? AND mutation_key=?`, b.userID, key).Scan(&p.ID, &p.MutationKey, &p.Characters, &p.Interval, &p.TargetCharacterID, &p.SessionID, &p.CheckoutURL, &p.Status, &p.CreatedAtMs, &p.CheckoutOrigin, &p.CheckoutExpiresAtMs, &superseded, &p.ContextDigest)
	p.TargetSuperseded = superseded != 0
	return p, err
}

func digestBytes(handle string) []byte {
	sum := sha256.Sum256([]byte(handle))
	return sum[:]
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (b *BillingRepository) SetCustomer(ctx context.Context, customerID string) error {
	return withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		res, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET customer_id=? WHERE user_id=? AND (customer_id IS NULL OR customer_id=?) AND EXISTS(SELECT 1 FROM users WHERE user_id=? AND status='active')`, customerID, b.userID, customerID, b.userID)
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
		res, err := conn.ExecContext(ctx, `UPDATE billing_purchases SET session_id=?,checkout_url=? WHERE user_id=? AND purchase_id=? AND status='pending' AND (session_id IS NULL OR session_id=?) AND EXISTS(SELECT 1 FROM users WHERE user_id=? AND status='active')`, sessionID, url, b.userID, purchaseID, sessionID, b.userID)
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

func (b *BillingRepository) AbandonExpiredUnstartedPurchase(ctx context.Context, purchaseID string, nowMs int64) error {
	_, err := b.db.ExecContext(ctx, `UPDATE billing_purchases SET status='abandoned' WHERE user_id=? AND purchase_id=? AND status='pending' AND session_id IS NULL AND checkout_expires_at_ms<=?`, b.userID, purchaseID, nowMs)
	return err
}

func (b *BillingRepository) Snapshot(ctx context.Context) (BillingAccount, error) {
	return b.snapshot(ctx, b.db)
}

func (b *BillingRepository) snapshot(ctx context.Context, q rowQuerier) (BillingAccount, error) {
	var a BillingAccount
	err := q.QueryRowContext(ctx, `SELECT coalesce(customer_id,''),coalesce(subscription_id,''),coalesce(subscription_status,''),coalesce(interval,''),capacity,coalesce(period_end_ms,0),reconciliation_seq FROM billing_accounts WHERE user_id=?`, b.userID).Scan(&a.CustomerID, &a.SubscriptionID, &a.SubscriptionStatus, &a.Interval, &a.Capacity, &a.PeriodEndMs, &a.ReconciliationSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	rows, err := q.QueryContext(ctx, `SELECT purchase_id,mutation_key,characters,interval,coalesce(target_character_id,''),coalesce(session_id,''),coalesce(checkout_url,''),status,created_at_ms,checkout_origin,checkout_expires_at_ms,target_superseded FROM billing_purchases WHERE user_id=? ORDER BY created_at_ms,purchase_id`, b.userID)
	if err != nil {
		return a, err
	}
	defer rows.Close()
	for rows.Next() {
		var p BillingPurchase
		var superseded int
		if err := rows.Scan(&p.ID, &p.MutationKey, &p.Characters, &p.Interval, &p.TargetCharacterID, &p.SessionID, &p.CheckoutURL, &p.Status, &p.CreatedAtMs, &p.CheckoutOrigin, &p.CheckoutExpiresAtMs, &superseded); err != nil {
			return a, err
		}
		p.TargetSuperseded = superseded != 0
		a.Purchases = append(a.Purchases, p)
	}
	return a, rows.Err()
}

// ReconciliationTicket identifies the Customer for an external Stripe read.
type ReconciliationTicket struct {
	Seq        int64
	CustomerID string
	SessionIDs []string
}

func (b *BillingRepository) BeginReconciliation(ctx context.Context) (ReconciliationTicket, error) {
	var t ReconciliationTicket
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var status string
		if err := conn.QueryRowContext(ctx, `SELECT coalesce(a.customer_id,''),a.reconciliation_seq,u.status FROM billing_accounts a JOIN users u ON u.user_id=a.user_id WHERE a.user_id=?`, b.userID).Scan(&t.CustomerID, &t.Seq, &status); errors.Is(err, sql.ErrNoRows) {
			return ErrBillingPurchaseUnavailable
		} else if err != nil {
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
// assignment/capacity effects together. Stripe's invoice and period marker
// prevents an older snapshot returned later from reversing the mirror.
// billing.Next decides every billing column; the row is written once, after
// the slots, so it never holds a half-applied grace.
func (b *BillingRepository) ApplyReconciliation(ctx context.Context, t ReconciliationTicket, d billing.Decision, eventID string, nowMs int64) (bool, error) {
	applied := false
	err := withImmediateTx(ctx, b.db, func(ctx context.Context, conn *sql.Conn) error {
		var prior billing.Prior
		var status, customerID, restoredIDs string
		var currentSeq int64
		var sub, subStatus, interval sql.NullString
		var end, gracePeriodEnd, graceDeadline, graceExpired, restoredAt sql.NullInt64
		p := &prior.Account
		if err := conn.QueryRowContext(ctx, `SELECT a.customer_id,u.status,a.reconciliation_seq,a.subscription_id,a.subscription_status,a.interval,a.capacity,a.period_end_ms,
			a.stripe_period_end_ms,a.stripe_invoice_created,a.stripe_invoice_id,a.stripe_stage,a.future_revision,
			a.grace_period_end_ms,a.grace_deadline_ms,a.grace_expired_at_ms,a.restored_at_ms,a.restored_character_ids
			FROM billing_accounts a JOIN users u ON u.user_id=a.user_id WHERE a.user_id=?`, b.userID).Scan(&customerID, &status, &currentSeq, &sub, &subStatus, &interval, &p.Capacity, &end,
			&p.Marker.PeriodEndMs, &p.Marker.InvoiceCreatedUnix, &p.Marker.InvoiceID, &p.Marker.Stage, &p.FutureRevision,
			&gracePeriodEnd, &graceDeadline, &graceExpired, &restoredAt, &restoredIDs); errors.Is(err, sql.ErrNoRows) {
			// Deletion removed the billing association after this ticket began.
			return nil
		} else if err != nil {
			return err
		}
		p.SubscriptionID, p.SubscriptionStatus, p.Interval, p.PeriodEndMs = sub.String, subStatus.String, billing.Interval(interval.String), end.Int64
		p.GracePeriodEndMs, p.GraceDeadlineMs, p.GraceExpiredAtMs, p.RestoredAtMs = gracePeriodEnd.Int64, graceDeadline.Int64, graceExpired.Int64, restoredAt.Int64
		newInvoiceAtSameSecond := false
		if d.Current != nil && d.Marker.InvoiceID != p.Marker.InvoiceID && d.Marker.InvoiceCreatedUnix >= p.Marker.InvoiceCreatedUnix {
			var matches int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM billing_increases WHERE user_id=? AND status='pending' AND subscription_id=? AND invoice_id=? AND invoice_id!=''`, b.userID, d.Current.SubscriptionID, d.Marker.InvoiceID).Scan(&matches); err != nil {
				return err
			}
			newInvoiceAtSameSecond = matches != 0
		}
		if customerID != t.CustomerID || status != "active" || currentSeq != t.Seq || (d.Marker.Compare(p.Marker) < 0 && !newInvoiceAtSameSecond) {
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
		var inc billing.Increase
		err := conn.QueryRowContext(ctx, `SELECT subscription_id,invoice_id,characters FROM billing_increases WHERE user_id=? AND status='pending'`, b.userID).Scan(&inc.SubscriptionID, &inc.InvoiceID, &inc.Characters)
		if err == nil {
			prior.PendingIncrease = &inc
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		next := billing.Next(prior, d, nowMs)
		a := next.Account
		if next.Fallback {
			if err := fallBackWithSnapshot(ctx, conn, b.userID, nowMs); err != nil {
				return err
			}
		}
		var kept []string
		var future billing.Future
		var renew, reduction int
		var keptJSON string
		futureErr := conn.QueryRowContext(ctx, `SELECT subscription_id,renew,interval,quantity,effective_at_ms,kept_character_ids,reduction FROM billing_futures WHERE user_id=?`, b.userID).Scan(&future.SubscriptionID, &renew, &future.Interval, &future.Quantity, &future.EffectiveAtMs, &keptJSON, &reduction)
		if futureErr != nil && !errors.Is(futureErr, sql.ErrNoRows) {
			return futureErr
		}
		future.Renew = renew != 0
		future.Reduction = reduction != 0
		settlement := billing.SettleFuture(future, *p, next, d, nowMs)
		applySelection := (settlement == billing.FutureApplied || settlement == billing.FutureSelectionApplied) && future.Reduction
		if applySelection {
			if err := json.Unmarshal([]byte(keptJSON), &kept); err != nil {
				return err
			}
		}
		for sessionID, outcome := range d.Outcomes {
			if _, err := conn.ExecContext(ctx, `UPDATE billing_purchases SET status=? WHERE user_id=? AND session_id=? AND status='pending'`, outcome, b.userID, sessionID); err != nil {
				return err
			}
		}
		for invoiceID, invoiceStatus := range d.Invoices {
			switch invoiceStatus {
			case "paid":
				if d.Current != nil {
					if _, err := conn.ExecContext(ctx, `UPDATE billing_increases SET status='completed' WHERE user_id=? AND subscription_id=? AND status='pending' AND invoice_id=? AND characters=?`, b.userID, d.Current.SubscriptionID, invoiceID, billing.CapacityForQuantity(d.Current.Quantity)); err != nil {
						return err
					}
				}
			case "void", "uncollectible":
				if _, err := conn.ExecContext(ctx, `UPDATE billing_increases SET status='failed' WHERE user_id=? AND status='pending' AND invoice_id=?`, b.userID, invoiceID); err != nil {
					return err
				}
			}
		}
		// If the process crashed after Stripe applied and paid the increase,
		// its invoice may never have reached the journal. Stripe's paid current
		// quantity is enough to finish that intent and grant its capacity.
		if d.Paid && d.Current != nil {
			if _, err := conn.ExecContext(ctx, `UPDATE billing_increases SET status='completed' WHERE user_id=? AND subscription_id=? AND status='pending' AND invoice_id='' AND characters=?`, b.userID, d.Current.SubscriptionID, billing.CapacityForQuantity(d.Current.Quantity)); err != nil {
				return err
			}
		}
		// A retired Subscription cannot apply an invoiced pending update.
		// Without an invoice, replay waits for a direct Subscription read
		// before marking the increase failed_unsent.
		if inc := prior.PendingIncrease; inc != nil && inc.InvoiceID != "" && slices.Contains(d.Ended, inc.SubscriptionID) {
			if _, err := conn.ExecContext(ctx, `UPDATE billing_increases SET status='failed' WHERE user_id=? AND subscription_id=? AND status='pending'`, b.userID, inc.SubscriptionID); err != nil {
				return err
			}
		}
		if d.Current != nil && !d.Current.PendingUpdate {
			if _, err := conn.ExecContext(ctx, `UPDATE billing_increases SET status='failed' WHERE user_id=? AND subscription_id=? AND status='pending' AND invoice_id!='' AND characters!=?`, b.userID, d.Current.SubscriptionID, billing.CapacityForQuantity(d.Current.Quantity)); err != nil {
				return err
			}
		}
		restore := next.Grace == billing.GraceRestore
		var restoredFrom *restoreSource
		if restore {
			restoredFrom = &restoreSource{expiredAtMs: p.GraceExpiredAtMs}
			if next.Fallback {
				restoredFrom.expiredAtMs = nowMs
			}
		}
		if err := retireIncreaseTargets(ctx, conn, b.userID, a.SubscriptionID); err != nil {
			return err
		}
		if err := syncBillingSlots(ctx, conn, b.userID, a.SubscriptionID, a.Capacity, next.HeldCapacity, nowMs, kept, applySelection, restoredFrom); err != nil {
			return err
		}
		switch {
		case restore:
			if restoredFrom.covered, err = coveredPurchasedCharacters(ctx, conn, b.userID); err != nil {
				return err
			}
			encoded, _ := json.Marshal(restoredFrom.covered)
			restoredIDs = string(encoded)
		case a.RestoredAtMs == 0:
			restoredIDs = "[]"
		}
		if next.Grace == billing.GraceRestore || next.Grace == billing.GraceClear {
			if _, err := conn.ExecContext(ctx, `DELETE FROM billing_grace_assignments WHERE user_id=?`, b.userID); err != nil {
				return err
			}
		}
		switch settlement {
		case billing.FutureApplied, billing.FutureCleared:
			if _, err := conn.ExecContext(ctx, `DELETE FROM billing_futures WHERE user_id=?`, b.userID); err != nil {
				return err
			}
		case billing.FutureRescheduled, billing.FutureSelectionApplied:
			if _, err := conn.ExecContext(ctx, `UPDATE billing_futures SET effective_at_ms=? WHERE user_id=?`, a.PeriodEndMs, b.userID); err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx, `UPDATE billing_accounts SET subscription_id=?,subscription_status=?,interval=?,capacity=?,period_end_ms=?,
			stripe_period_end_ms=?,stripe_invoice_created=?,stripe_invoice_id=?,stripe_stage=?,future_revision=?,
			grace_period_end_ms=?,grace_deadline_ms=?,grace_expired_at_ms=?,restored_at_ms=?,restored_character_ids=? WHERE user_id=?`,
			nullable(a.SubscriptionID), nullable(a.SubscriptionStatus), nullable(string(a.Interval)), a.Capacity, nullableMs(a.PeriodEndMs),
			a.Marker.PeriodEndMs, a.Marker.InvoiceCreatedUnix, a.Marker.InvoiceID, a.Marker.Stage, a.FutureRevision,
			nullableMs(a.GracePeriodEndMs), nullableMs(a.GraceDeadlineMs), nullableMs(a.GraceExpiredAtMs), nullableMs(a.RestoredAtMs), restoredIDs, b.userID); err != nil {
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

// nullableMs stores billing.Account's zero time as NULL.
func nullableMs(ms int64) any {
	if ms == 0 {
		return nil
	}
	return ms
}

// syncBillingSlots brings slots and assignments to capacity. A non-nil
// restore is a recovery from an expired renewal grace: the snapshot's slots
// are reactivated first and its assignments put back instead of treating the
// payment as a new purchase.
func syncBillingSlots(ctx context.Context, conn *sql.Conn, userID auth.UserID, subscriptionID string, capacity, priorCapacity int, nowMs int64, kept []string, applyFuture bool, restore *restoreSource) error {
	// Move the existing free holder before opening paid capacity. The move is
	// an initial assignment, so insertAssignment does not start a cooldown.
	if capacity > 0 {
		var freeHolder string
		err := conn.QueryRowContext(ctx, `SELECT a.character_id FROM character_assignments a JOIN character_slots s ON s.slot_id=a.slot_id AND s.user_id=a.user_id WHERE a.user_id=? AND s.kind='free' AND a.ended_at_ms IS NULL`, userID).Scan(&freeHolder)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var snapshot []graceAssignment
		if restore != nil {
			if snapshot, err = readGraceAssignments(ctx, conn, userID); err != nil {
				return err
			}
		}
		if freeHolder != "" && priorCapacity == 0 {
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
		if !applyFuture {
			activeSlots, retiredSlots := make([]string, 0, len(slots)), make([]string, 0, len(slots))
			for _, id := range slots {
				var retired sql.NullInt64
				if err := conn.QueryRowContext(ctx, `SELECT retired_at_ms FROM character_slots WHERE user_id=? AND slot_id=?`, userID, id).Scan(&retired); err != nil {
					return err
				}
				if retired.Valid {
					retiredSlots = append(retiredSlots, id)
				} else {
					activeSlots = append(activeSlots, id)
				}
			}
			slots = append(activeSlots, retiredSlots...)
			if restore != nil {
				inSnapshot := make(map[string]bool, len(snapshot))
				for _, g := range snapshot {
					inSnapshot[g.slotID] = true
				}
				first := make([]string, 0, len(slots))
				var rest []string
				for _, id := range slots {
					if inSnapshot[id] {
						first = append(first, id)
					} else {
						rest = append(rest, id)
					}
				}
				slots = append(first, rest...)
			}
		}
		if applyFuture {
			keep := make(map[string]bool, len(kept))
			for _, id := range kept {
				keep[id] = true
			}
			type vacantSlot struct {
				id, last string
				lastAt   int64
			}
			var selected, other []string
			var vacant []vacantSlot
			reserved := make(map[string]bool, len(kept))
			for _, id := range slots {
				var holder string
				err := conn.QueryRowContext(ctx, `SELECT character_id FROM character_assignments WHERE user_id=? AND slot_id=? AND ended_at_ms IS NULL`, userID, id).Scan(&holder)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if holder != "" && keep[holder] {
					selected = append(selected, id)
					reserved[holder] = true
				} else if holder == "" {
					var last string
					var lastAt int64
					lastErr := conn.QueryRowContext(ctx, `SELECT character_id,assigned_at_ms FROM character_assignments WHERE user_id=? AND slot_id=? ORDER BY assigned_at_ms DESC,assignment_id DESC LIMIT 1`, userID, id).Scan(&last, &lastAt)
					if lastErr != nil && !errors.Is(lastErr, sql.ErrNoRows) {
						return lastErr
					}
					vacant = append(vacant, vacantSlot{id, last, lastAt})
				} else {
					if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms=? WHERE user_id=? AND slot_id=? AND ended_at_ms IS NULL`, nowMs, userID, id); err != nil {
						return err
					}
					other = append(other, id)
				}
			}
			preferred := make(map[string]vacantSlot, len(kept))
			for _, slot := range vacant {
				prior, hasPrior := preferred[slot.last]
				if keep[slot.last] && !reserved[slot.last] && (!hasPrior || slot.lastAt > prior.lastAt) {
					preferred[slot.last] = slot
				}
			}
			var open []string
			for _, slot := range vacant {
				if preferred[slot.last].id == slot.id {
					selected = append(selected, slot.id)
				} else {
					open = append(open, slot.id)
				}
			}
			slots = append(append(selected, open...), other...)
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
			if i >= capacity {
				if _, err := conn.ExecContext(ctx, `UPDATE character_assignments SET ended_at_ms=? WHERE user_id=? AND slot_id=? AND ended_at_ms IS NULL`, nowMs, userID, id); err != nil {
					return err
				}
				if _, err := conn.ExecContext(ctx, `UPDATE character_slots SET retired_at_ms=coalesce(retired_at_ms,?) WHERE user_id=? AND slot_id=?`, nowMs, userID, id); err != nil {
					return err
				}
			} else {
				if _, err := conn.ExecContext(ctx, `UPDATE character_slots SET retired_at_ms=NULL WHERE user_id=? AND slot_id=?`, userID, id); err != nil {
					return err
				}
			}
		}
		if applyFuture {
			for _, characterID := range kept {
				var active int
				if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments WHERE user_id=? AND character_id=? AND ended_at_ms IS NULL`, userID, characterID).Scan(&active); err != nil {
					return err
				}
				if active != 0 {
					continue
				}
				var slot string
				err := conn.QueryRowContext(ctx, `SELECT s.slot_id FROM character_slots s WHERE s.user_id=? AND s.kind='purchased' AND s.retired_at_ms IS NULL AND NOT EXISTS(SELECT 1 FROM character_assignments a WHERE a.user_id=s.user_id AND a.slot_id=s.slot_id AND a.ended_at_ms IS NULL) ORDER BY EXISTS(SELECT 1 FROM character_assignments a WHERE a.user_id=s.user_id AND a.slot_id=s.slot_id AND a.character_id=?) DESC,s.created_at_ms,s.slot_id LIMIT 1`, userID, characterID).Scan(&slot)
				if err != nil {
					return err
				}
				// A scheduled selection must take effect even when this slot's
				// previous clock is running. Only an already-paid Account starts a
				// new clock when the selected Character switches its last holder.
				var last string
				lastErr := conn.QueryRowContext(ctx, `SELECT character_id FROM character_assignments WHERE user_id=? AND slot_id=? ORDER BY assigned_at_ms DESC,assignment_id DESC LIMIT 1`, userID, slot).Scan(&last)
				if lastErr != nil && !errors.Is(lastErr, sql.ErrNoRows) {
					return lastErr
				}
				if err := insertAssignment(ctx, conn, userID, slot, characterID, nowMs); err != nil {
					return err
				}
				if priorCapacity > 0 && last != "" && last != characterID {
					if _, err := conn.ExecContext(ctx, `UPDATE character_slots SET cooldown_ends_at_ms=? WHERE user_id=? AND slot_id=?`, nowMs+ReassignmentCooldownMs, userID, slot); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if restore != nil {
			if err := restoreGraceAssignments(ctx, conn, userID, snapshot, freeHolder, restore, nowMs); err != nil {
				return err
			}
			return assignIncreaseTarget(ctx, conn, userID, subscriptionID, nowMs)
		}
		// A requested target is assigned only if no later explicit change to it
		// occurred since the purchase was started.
		if priorCapacity > 0 {
			return assignIncreaseTarget(ctx, conn, userID, subscriptionID, nowMs)
		}
		var target string
		var started int64
		var superseded int
		err = conn.QueryRowContext(ctx, `SELECT coalesce(target_character_id,''),created_at_ms,target_superseded FROM billing_purchases WHERE user_id=? AND status='completed' ORDER BY created_at_ms DESC LIMIT 1`, userID).Scan(&target, &started, &superseded)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if superseded != 0 {
			target = ""
		}
		if target != "" && target != freeHolder && superseded == 0 {
			var changed int
			if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments WHERE user_id=? AND character_id=? AND (assigned_at_ms>=? OR ended_at_ms>=?)`, userID, target, started, started).Scan(&changed); err != nil {
				return err
			}
			if changed != 0 {
				target = ""
			}
		}
		if target != "" {
			if err := insertAssignment(ctx, conn, userID, slots[0], target, nowMs); err != nil {
				return err
			}
		}
		if freeHolder != "" && freeHolder != target {
			if target == "" {
				if err := insertAssignment(ctx, conn, userID, slots[0], freeHolder, nowMs); err != nil {
					return err
				}
			} else if capacity > 1 {
				if err := insertAssignment(ctx, conn, userID, slots[1], freeHolder, nowMs); err != nil {
					return err
				}
			}
		}
		return nil
	}
	// Ending a Subscription falls back to the Primary character on the free
	// slot, while retired paid slots preserve their assignment history. An
	// Account that was already on the Free tier keeps its free slot as the
	// user left it.
	if priorCapacity == 0 {
		return nil
	}
	return fallBackToPrimary(ctx, conn, userID, nowMs)
}

// assignIncreaseTarget gives a paid increase its target once the
// Subscription that paid for it holds the capacity. Every target leaves the
// open state exactly once: assigned, superseded by an explicit change to its
// Character, or retired with its Subscription (retireIncreaseTargets).
func assignIncreaseTarget(ctx context.Context, conn *sql.Conn, userID auth.UserID, subscriptionID string, nowMs int64) error {
	var id, target string
	var started int64
	err := conn.QueryRowContext(ctx, `SELECT increase_id,target_character_id,created_at_ms FROM billing_increases WHERE user_id=? AND subscription_id=? AND status='completed' AND target_character_id IS NOT NULL AND target_state='open' ORDER BY created_at_ms DESC,increase_id DESC LIMIT 1`, userID, subscriptionID).Scan(&id, &target, &started)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	disposition := IncreaseTargetSuperseded
	var changed int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM character_assignments WHERE user_id=? AND character_id=? AND (ended_at_ms IS NULL OR assigned_at_ms>=? OR ended_at_ms>=?)`, userID, target, started, started).Scan(&changed); err != nil {
		return err
	}
	if changed == 0 {
		var slot string
		err = conn.QueryRowContext(ctx, `SELECT s.slot_id FROM character_slots s WHERE s.user_id=? AND s.kind='purchased' AND s.retired_at_ms IS NULL AND NOT EXISTS(SELECT 1 FROM character_assignments a WHERE a.user_id=s.user_id AND a.slot_id=s.slot_id AND a.ended_at_ms IS NULL) AND (coalesce(`+lastSlotHolder+`,?)=? OR coalesce(s.cooldown_ends_at_ms,0)<=?) ORDER BY coalesce(`+lastSlotHolder+`=?,0) DESC,s.created_at_ms,s.slot_id LIMIT 1`, userID, target, target, nowMs, target).Scan(&slot)
		if err == nil {
			if _, err := reassignSlot(ctx, conn, userID, target, slot, "", nowMs); err != nil {
				return err
			}
			disposition = IncreaseTargetAssigned
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	_, err = conn.ExecContext(ctx, `UPDATE billing_increases SET target_state=? WHERE user_id=? AND increase_id=?`, disposition, userID, id)
	return err
}

// retireIncreaseTargets closes the open targets of every Subscription but the
// Account's current one. Stripe never restores an ended Subscription, so its
// targets could otherwise only be consumed by capacity they did not pay for.
func retireIncreaseTargets(ctx context.Context, conn *sql.Conn, userID auth.UserID, subscriptionID string) error {
	_, err := conn.ExecContext(ctx, `UPDATE billing_increases SET target_state='retired' WHERE user_id=? AND subscription_id!=? AND status='completed' AND target_state='open'`, userID, subscriptionID)
	return err
}

// BillingAccountsDue is the scheduler's only unscoped billing read. It
// returns Account ids, then the caller opens an Account-scoped repository.
// A pending increase keeps its Account due after the Subscription ends, so the
// replay can settle it.
func (j *Journal) BillingAccountsDue(ctx context.Context) ([]auth.UserID, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT a.user_id FROM billing_accounts a JOIN users u ON u.user_id=a.user_id WHERE u.status='active' AND (a.subscription_id IS NOT NULL OR EXISTS(SELECT 1 FROM billing_purchases p WHERE p.user_id=a.user_id AND p.status='pending') OR EXISTS(SELECT 1 FROM billing_increases i WHERE i.user_id=a.user_id AND i.status='pending'))`)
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

const (
	maxBillingContexts         = 10_000
	billingContextCleanupBatch = 64
	billingContextLifetimeMs   = 30 * 60 * 1000
)

// BillingContextLimit reports when the next stored choice will make room.
type BillingContextLimit struct {
	RetryAfter time.Duration
}

func (*BillingContextLimit) Error() string { return "journal: billing context limit reached" }

// CreateBillingContext stores a visitor's choice under an opaque handle.
// It cannot select an Account; checkout resolves any target inside the
// authenticated Account before making a purchase intent.
func (j *Journal) CreateBillingContext(ctx context.Context, choice BillingContext, nowMs int64) (string, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	handle := id.String()
	digest := sha256.Sum256([]byte(handle))
	var full *BillingContextLimit
	err = withImmediateTx(ctx, j.db, func(ctx context.Context, conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, `DELETE FROM billing_contexts WHERE rowid IN (
			SELECT rowid FROM billing_contexts WHERE expires_at_ms <= ?
			ORDER BY expires_at_ms LIMIT ?)`, nowMs, billingContextCleanupBatch); err != nil {
			return err
		}
		// The 10,000th latest expiry determines when an oversized journal
		// can admit another choice. The index bounds this scan at the cap.
		var expiry int64
		err := conn.QueryRowContext(ctx, `SELECT expires_at_ms FROM billing_contexts
			ORDER BY expires_at_ms DESC LIMIT 1 OFFSET ?`, maxBillingContexts-1).Scan(&expiry)
		if err == nil {
			// Commit cleanup even when the batch did not free enough space.
			full = &BillingContextLimit{RetryAfter: max(time.Second, time.Duration(expiry-nowMs)*time.Millisecond)}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO billing_contexts
			(handle_digest,characters,interval,target_character_id,expires_at_ms) VALUES(?,?,?,?,?)`,
			digest[:], choice.Plan.Characters, choice.Plan.Interval, nullable(choice.TargetCharacterID), nowMs+billingContextLifetimeMs)
		return err
	})
	if err != nil {
		return "", err
	}
	if full != nil {
		return "", full
	}
	return handle, nil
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
