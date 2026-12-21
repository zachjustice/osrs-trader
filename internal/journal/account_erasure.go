package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// Account erasure is an operator maintenance operation, run while flip web
// and every other journal writer are stopped. It is not reachable over HTTP,
// so it names its Account explicitly instead of taking it from a Principal.
//
// One transaction erases the Account and everything it owns. Rows are
// deleted explicitly, children before parents, rather than left to
// ON DELETE CASCADE: several Portfolio relationships are composite foreign
// keys without a cascade, and an explicit order makes the transaction refuse
// (and roll back) instead of silently relying on cascade order. The
// Cancellation obligation is written first, from the billing rows that are
// about to go, so no commit can lose the only record of a chargeable
// Subscription. Security events stay as anonymous history: their references
// to the Account are nulled and their metadata, which may hold session,
// device or request identifiers, is emptied.
//
// Erasure is idempotent. An absent Account is a success with nothing to do,
// which is what makes a retried or interrupted run, and reapplying the
// deletion ledger to a restored copy, safe.

// ErrLastActiveAdministrator refuses to erase the only active administrator,
// which would leave the deployment with nobody able to administer it.
var ErrLastActiveAdministrator = errors.New("journal: refusing to erase the last active administrator")

// erasedTables are every table holding rows an Account owns, in the order
// erasure deletes them: each table before any table it references. The
// billing tables are absent because retainBillingCancellation removes them.
var erasedTables = []string{
	"usage_allocated_buys",
	"usage_uses",
	"usage_ideas",
	"usage_windows",
	"decisions",
	"suggestions",
	"recommendations",
	"flip_overrides",
	"notified_fills",
	"ge_offer_observations",
	"ge_offers",
	"character_connections",
	"character_assignments",
	"primary_characters",
	"character_slots",
	"characters",
	"plugin_refresh_recoveries",
	"plugin_refresh_tokens",
	"plugin_access_tokens",
	"plugin_sessions",
	"plugin_authorizations",
	"plugin_devices",
	"browser_sessions",
	"account_actions",
	"password_credentials",
}

// AccountDeletionPreview is what an operator reads before confirming a
// deletion: enough to recognise the Account and notice a wrong selection.
type AccountDeletionPreview struct {
	User       User
	Characters []string
	Counts     map[string]int
	// Billing is the live Stripe association, if the Account has one. Paid
	// access it describes ends at erasure with no refund or proration.
	Billing *DeletionBillingSummary
	// LastActiveAdministrator means erasure will be refused.
	LastActiveAdministrator bool
}

// DeletionBillingSummary is the part of billing_accounts an operator needs
// to explain the loss of remaining Paid access.
type DeletionBillingSummary struct {
	HasSubscription    bool
	SubscriptionStatus string
	Capacity           int
	PeriodEndMs        int64
}

// previewCounts are the owned row counts a preview shows, keyed by the
// table they are read from.
var previewCounts = []string{
	"ge_offers", "ge_offer_observations", "recommendations", "decisions",
	"plugin_devices", "browser_sessions", "plugin_sessions", "account_actions",
}

// AccountDeletionPreview reads, and never writes, what erasing userID would
// remove. It returns nil for an Account that does not exist.
func (j *Journal) AccountDeletionPreview(ctx context.Context, userID auth.UserID) (*AccountDeletionPreview, error) {
	u, err := j.Accounts().LookupUser(userID)
	if err != nil || u == nil {
		return nil, err
	}
	p := &AccountDeletionPreview{User: *u, Counts: map[string]int{}}
	rows, err := j.db.QueryContext(ctx, `SELECT coalesce(display_name, character_id) FROM characters WHERE user_id=? ORDER BY linked_at_ms, character_id`, string(userID))
	if err != nil {
		return nil, fmt.Errorf("journal: deletion preview characters: %w", err)
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		p.Characters = append(p.Characters, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, table := range previewCounts {
		var n int
		if err := j.db.QueryRowContext(ctx, `SELECT count(*) FROM `+table+` WHERE user_id=?`, string(userID)).Scan(&n); err != nil {
			return nil, fmt.Errorf("journal: deletion preview %s: %w", table, err)
		}
		p.Counts[table] = n
	}
	var b DeletionBillingSummary
	var subscription, status sql.NullString
	var periodEnd sql.NullInt64
	err = j.db.QueryRowContext(ctx, `SELECT subscription_id,subscription_status,capacity,period_end_ms FROM billing_accounts WHERE user_id=?`, string(userID)).
		Scan(&subscription, &status, &b.Capacity, &periodEnd)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, fmt.Errorf("journal: deletion preview billing: %w", err)
	default:
		b.HasSubscription, b.SubscriptionStatus, b.PeriodEndMs = subscription.Valid, status.String, periodEnd.Int64
		p.Billing = &b
	}
	conn, err := j.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if p.LastActiveAdministrator, err = lastActiveAdministrator(ctx, conn, userID); err != nil {
		return nil, err
	}
	return p, nil
}

// AccountErasure is what one erasure did.
type AccountErasure struct {
	// Erased is false when the Account was already absent.
	Erased bool
	// BillingRetained means a Cancellation obligation now stands for the
	// Account's Stripe Customer and must be attempted after the commit.
	BillingRetained bool
}

// EraseAccount erases userID and everything it owns in one transaction.
func (j *Journal) EraseAccount(ctx context.Context, userID auth.UserID, nowMs int64) (AccountErasure, error) {
	var out AccountErasure
	err := withImmediateTx(ctx, j.db, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		out, err = eraseAccount(ctx, conn, userID, nowMs, true)
		return err
	})
	if err != nil {
		return AccountErasure{}, err
	}
	return out, nil
}

func eraseAccount(ctx context.Context, conn *sql.Conn, userID auth.UserID, nowMs int64, guardLastAdmin bool) (AccountErasure, error) {
	if userID == "" {
		return AccountErasure{}, ErrNoOwner
	}
	var exists int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE user_id=?`, string(userID)).Scan(&exists); err != nil {
		return AccountErasure{}, fmt.Errorf("journal: erase lookup: %w", err)
	}
	if exists == 0 {
		return AccountErasure{}, nil
	}
	if guardLastAdmin {
		if last, err := lastActiveAdministrator(ctx, conn, userID); err != nil {
			return AccountErasure{}, err
		} else if last {
			return AccountErasure{}, ErrLastActiveAdministrator
		}
	}
	before, err := foreignKeyViolations(ctx, conn)
	if err != nil {
		return AccountErasure{}, err
	}
	var customers int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM billing_accounts WHERE user_id=? AND customer_id IS NOT NULL`, string(userID)).Scan(&customers); err != nil {
		return AccountErasure{}, fmt.Errorf("journal: erase billing lookup: %w", err)
	}
	if err := retainBillingCancellation(ctx, conn, userID, nowMs); err != nil {
		return AccountErasure{}, fmt.Errorf("journal: erase billing: %w", err)
	}
	// A signed-out Checkout context names a Character, not an Account.
	if _, err := conn.ExecContext(ctx, `DELETE FROM billing_contexts WHERE target_character_id IN (SELECT character_id FROM characters WHERE user_id=?)`, string(userID)); err != nil {
		return AccountErasure{}, fmt.Errorf("journal: erase billing contexts: %w", err)
	}
	for _, table := range erasedTables {
		if _, err := conn.ExecContext(ctx, `DELETE FROM `+table+` WHERE user_id=?`, string(userID)); err != nil {
			return AccountErasure{}, fmt.Errorf("journal: erase %s: %w", table, err)
		}
	}
	if _, err := conn.ExecContext(ctx, `UPDATE security_events
		SET actor_user_id = CASE WHEN actor_user_id=?1 THEN NULL ELSE actor_user_id END,
		    subject_user_id = CASE WHEN subject_user_id=?1 THEN NULL ELSE subject_user_id END,
		    request_id = NULL, metadata_json = '{}'
		WHERE actor_user_id=?1 OR subject_user_id=?1`, string(userID)); err != nil {
		return AccountErasure{}, fmt.Errorf("journal: anonymize security events: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `UPDATE bootstrap_state SET initial_owner_id=NULL WHERE initial_owner_id=?`, string(userID)); err != nil {
		return AccountErasure{}, fmt.Errorf("journal: erase bootstrap owner: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `DELETE FROM users WHERE user_id=?`, string(userID)); err != nil {
		return AccountErasure{}, fmt.Errorf("journal: erase account: %w", err)
	}
	after, err := foreignKeyViolations(ctx, conn)
	if err != nil {
		return AccountErasure{}, err
	}
	for key, n := range after {
		if n > before[key] {
			return AccountErasure{}, fmt.Errorf("journal: erasure would orphan %s rows; nothing was erased", key)
		}
	}
	return AccountErasure{Erased: true, BillingRetained: customers > 0}, nil
}

// lastActiveAdministrator reports whether userID is an active administrator
// and no other active administrator exists.
func lastActiveAdministrator(ctx context.Context, conn *sql.Conn, userID auth.UserID) (bool, error) {
	var self, admins int
	err := conn.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM users WHERE user_id=? AND role='admin' AND status='active'),
		(SELECT count(*) FROM users WHERE role='admin' AND status='active')`, string(userID)).Scan(&self, &admins)
	if err != nil {
		return false, fmt.Errorf("journal: count administrators: %w", err)
	}
	return self == 1 && admins <= 1, nil
}

// RestoreCleanup is what reapplying the deletion ledger did to a restored
// copy.
type RestoreCleanup struct {
	Erased, AlreadyAbsent, BillingRetained int
	// Accounts is how many remaining Accounts had every credential ended.
	Accounts int
	// Recoverable counts verified identities eligible for a fresh reset.
	Recoverable int
	// Retired is what was still live after the erasures and is now ended.
	Retired RestoredCredentials
}

// RestoredCredentials counts live credentials in a restored copy, one field
// per kind the restore must end: together they are the whole credential
// revocation registry, plus the single-use and ownerless credentials beside
// it.
type RestoredCredentials struct {
	BrowserSessions int
	// PluginSessions end their access tokens and refresh credential family
	// with them.
	PluginSessions    int
	RefreshRecoveries int
	// PluginAuthorizationCodes are approved but unredeemed.
	PluginAuthorizationCodes int
	// PluginRequests are undecided and belong to nobody yet.
	PluginRequests int
	AccountActions int
}

// Total is every live credential counted.
func (c RestoredCredentials) Total() int {
	return c.BrowserSessions + c.PluginSessions + c.RefreshRecoveries + c.PluginAuthorizationCodes + c.PluginRequests + c.AccountActions
}

func liveRestoredCredentials(ctx context.Context, conn *sql.Conn, nowMs int64) (RestoredCredentials, error) {
	var c RestoredCredentials
	if err := conn.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM browser_sessions WHERE revoked_at_ms IS NULL),
		(SELECT count(*) FROM plugin_sessions WHERE revoked_at_ms IS NULL),
		(SELECT count(*) FROM plugin_refresh_recoveries),
		(SELECT count(*) FROM plugin_authorizations WHERE status='approved'),
		(SELECT count(*) FROM plugin_authorizations WHERE status='pending'),
		(SELECT count(*) FROM account_actions WHERE consumed_at_ms IS NULL AND superseded_by_action_id IS NULL AND expires_at_ms > ?)`, nowMs).
		Scan(&c.BrowserSessions, &c.PluginSessions, &c.RefreshRecoveries, &c.PluginAuthorizationCodes, &c.PluginRequests, &c.AccountActions); err != nil {
		return RestoredCredentials{}, fmt.Errorf("journal: count restored credentials: %w", err)
	}
	return c, nil
}

// ErrRestoreCleanupIncomplete means the verification after cleanup found a
// live credential or a ledger Account still present; nothing was committed.
var ErrRestoreCleanupIncomplete = errors.New("journal: restore cleanup left live credentials or erased Accounts; nothing was committed")

// ReapplyDeletions erases receipt Accounts and retires all restored access
// in one transaction. Only an independently established current journal
// may authorize a new reset. An empty path leaves every Account closed.
// discoveredCustomers contains Stripe Customers found for receipt Accounts,
// including Customers created after the backup. Their obligations must be
// committed with the erasure so replay cannot discard a chargeable Customer.
func (j *Journal) ReapplyDeletions(ctx context.Context, deleted []auth.UserID, discoveredCustomers map[auth.UserID]string, currentPath string, nowMs int64) (RestoreCleanup, error) {
	current, err := readRecoveryIdentities(ctx, j.JournalPath, currentPath)
	if err != nil {
		return RestoreCleanup{}, err
	}
	var out RestoreCleanup
	err = withImmediateTx(ctx, j.db, func(ctx context.Context, conn *sql.Conn) error {
		out = RestoreCleanup{}
		var err error
		for _, id := range deleted {
			erased, err := eraseAccount(ctx, conn, id, nowMs, false)
			if err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
			if erased.Erased {
				out.Erased++
			} else {
				out.AlreadyAbsent++
			}
			if erased.BillingRetained {
				out.BillingRetained++
			}
			if customerID := discoveredCustomers[id]; customerID != "" {
				// A Checkout created after the backup may still complete. The
				// app grants its Checkouts at most 40 minutes from creation.
				keepUntil := nowMs + 40*60*1000
				if _, err := conn.ExecContext(ctx, `INSERT INTO billing_cancellations(customer_id,subscription_id,retained_at_ms,keep_until_ms,next_attempt_at_ms) VALUES(?,NULL,?,?,?) ON CONFLICT(customer_id) DO UPDATE SET keep_until_ms=max(keep_until_ms,excluded.keep_until_ms),next_attempt_at_ms=min(next_attempt_at_ms,excluded.next_attempt_at_ms)`, customerID, nowMs, keepUntil, nowMs); err != nil {
					return fmt.Errorf("journal: retain restored Stripe Customer %s: %w", customerID, err)
				}
			}
		}
		if out.Retired, err = liveRestoredCredentials(ctx, conn, nowMs); err != nil {
			return err
		}
		remaining, err := allUserIDs(ctx, conn)
		if err != nil {
			return err
		}
		for _, id := range remaining {
			if _, err := revokeAccountAccess(ctx, conn, id, nowMs); err != nil {
				return err
			}
		}
		// Neither the password nor the recovery mailbox in a snapshot is
		// evidence of current access. Keep self-deactivation irreversible.
		if _, err := conn.ExecContext(ctx, `DELETE FROM password_credentials WHERE user_id IN (SELECT user_id FROM users)`); err != nil {
			return fmt.Errorf("journal: remove restored passwords: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `UPDATE users SET
			status=CASE WHEN status='deactivated' THEN status ELSE 'disabled' END,
			email_verified_at_ms=NULL`); err != nil {
			return fmt.Errorf("journal: close restored Accounts: %w", err)
		}
		out.Accounts = len(remaining)
		// Signed-out Browser sessions and undecided Plugin requests belong to
		// nobody yet, but were issued by the restored deployment too.
		if _, err := conn.ExecContext(ctx, `UPDATE browser_sessions SET revoked_at_ms=? WHERE revoked_at_ms IS NULL`, nowMs); err != nil {
			return fmt.Errorf("journal: revoke restored browser sessions: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `DELETE FROM plugin_authorizations WHERE status='pending'`); err != nil {
			return fmt.Errorf("journal: discard restored plugin requests: %w", err)
		}
		if err := verifyRestoreCleanup(ctx, conn, deleted, nowMs); err != nil {
			return err
		}
		for _, id := range remaining {
			if identity, ok := current[id]; ok {
				allowed, err := identity.allowReset(ctx, conn, id)
				if err != nil {
					return err
				}
				if allowed {
					out.Recoverable++
				}
			}
		}
		return nil
	})
	if err != nil {
		return RestoreCleanup{}, err
	}
	return out, nil
}

func verifyRestoreCleanup(ctx context.Context, conn *sql.Conn, deleted []auth.UserID, nowMs int64) error {
	live, err := liveRestoredCredentials(ctx, conn, nowMs)
	if err != nil {
		return err
	}
	if live.Total() != 0 {
		return ErrRestoreCleanupIncomplete
	}
	var unsafe bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM users u LEFT JOIN password_credentials p ON u.user_id=p.user_id
		WHERE p.user_id IS NOT NULL OR u.status NOT IN ('disabled','deactivated') OR u.email_verified_at_ms IS NOT NULL
	)`).Scan(&unsafe); err != nil {
		return fmt.Errorf("journal: verify restored Accounts: %w", err)
	}
	if unsafe {
		return ErrRestoreCleanupIncomplete
	}
	for _, id := range deleted {
		var n int
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE user_id=?`, string(id)).Scan(&n); err != nil {
			return fmt.Errorf("journal: verify restore cleanup: %w", err)
		}
		if n != 0 {
			return ErrRestoreCleanupIncomplete
		}
	}
	return nil
}

func allUserIDs(ctx context.Context, conn *sql.Conn) ([]auth.UserID, error) {
	rows, err := conn.QueryContext(ctx, `SELECT user_id FROM users ORDER BY user_id`)
	if err != nil {
		return nil, fmt.Errorf("journal: list accounts: %w", err)
	}
	defer rows.Close()
	var ids []auth.UserID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, auth.UserID(id))
	}
	return ids, rows.Err()
}

// BillingCancellationsPending counts every unsettled Cancellation obligation
// a deleted Account left. Obligations name no Account, so this is how an
// operator learns that billing work remains after a deletion.
func (j *Journal) BillingCancellationsPending(ctx context.Context) (int, error) {
	var n int
	err := j.db.QueryRowContext(ctx, `SELECT count(*) FROM billing_cancellations`).Scan(&n)
	return n, err
}

// CheckRestoredCopy is the last gate before a restored copy may be promoted:
// a full integrity_check, no foreign key violation and this binary's schema
// version. It also checkpoints the WAL into the database file, so the file
// alone is the whole copy once the journal is closed.
func (j *Journal) CheckRestoredCopy(ctx context.Context) error {
	var check string
	if err := j.db.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&check); err != nil {
		return fmt.Errorf("journal: integrity check: %w", err)
	}
	if check != "ok" {
		return errors.New("journal: integrity check failed")
	}
	var violations int
	if err := j.db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil {
		return fmt.Errorf("journal: foreign key check: %w", err)
	}
	if violations != 0 {
		return fmt.Errorf("journal: foreign key check found %d violation(s)", violations)
	}
	var version int
	if err := j.db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("journal: read schema version: %w", err)
	}
	if version != SchemaVersion {
		return fmt.Errorf("journal: schema version is %d, want %d", version, SchemaVersion)
	}
	var busy, logFrames, checkpointed int
	if err := j.db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("journal: checkpoint: %w", err)
	}
	if busy != 0 {
		return errors.New("journal: checkpoint was blocked by another connection")
	}
	return nil
}
