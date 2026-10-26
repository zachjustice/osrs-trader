package journal

// test_accounts.go provisions an operator's Test Accounts for load and QA
// traffic against production. A Test Account is verified and active, has
// users.live_mode = 0, and holds one purchased Character slot with no Stripe
// customer behind it, so its first detected Character gets Paid access
// exactly as a paying person's does. On the free slot the Recommendation
// allowance would soon leave it Sell guidance only, and a load measurement
// would then describe a cheaper server than real use runs.
//
// That capacity needs no reconciliation and never lapses: the billing sweep
// selects only Accounts with a subscription or a pending purchase
// (BillingAccountsDue), and reconcileBilling stops before Stripe for an
// Account with no customer.
//
// Provisioning is the operator's act, not the Account's, so its security
// events carry no actor, like the runbook's operator.* events
// (docs/account-administration.md).

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

const (
	EventTypeTestAccountCreated = "operator.test_account_created"
	EventTypeTestAccountRotated = "operator.test_account_rotated"
)

// testAccountCapacity is one purchased slot: one paid Character, the shape
// each simulated Account in the load profiles has.
const testAccountCapacity = 1

// ErrAddressNotTestAccount refuses an address a live Account holds, pending
// or not. Provisioning replaces a credential, so it must never reach an
// Account a person registered.
var ErrAddressNotTestAccount = errors.New("journal: the address belongs to an Account that is not a test Account")

// ErrTestAccountInactive refuses rotating a test Account the operator
// disabled or deactivated: a fresh password would not make it usable, and
// re-enabling it is a separate decision.
var ErrTestAccountInactive = errors.New("journal: the test Account is not active")

// TestAccount is one provisioned test Account.
type TestAccount struct {
	UserID auth.UserID
	// Created is false when an existing test Account's password was replaced.
	Created bool
}

// ProvisionTestAccount creates write's Account as a test Account, or, when a
// test Account already holds the address, replaces its password and closes
// every credential and action it had, so a leaked earlier password or token
// stops working. write must have come from accounts.ValidatedRegistration's
// Prepare, which hashed the password outside this transaction.
func (a *Accounts) ProvisionTestAccount(ctx context.Context, write accounts.RegistrationWrite) (TestAccount, error) {
	if write.UserID == "" || write.Email.Key == "" || write.Email.Display == "" ||
		write.DisplayName == "" || write.Hash == "" {
		return TestAccount{}, ErrRegistrationIncomplete
	}
	if write.NowMS < 0 {
		return TestAccount{}, ErrActionTimeOutOfRange
	}
	var out TestAccount
	err := withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		var existingID, status string
		var liveMode bool
		err := conn.QueryRowContext(ctx, `SELECT user_id, status, live_mode FROM users WHERE email_key = ?`,
			write.Email.Key).Scan(&existingID, &status, &liveMode)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			out = TestAccount{UserID: write.UserID, Created: true}
			return createTestAccount(ctx, conn, write, a.prefTemplate)
		case err != nil:
			return fmt.Errorf("journal: look up test Account address: %w", err)
		case liveMode:
			return ErrAddressNotTestAccount
		case status != string(auth.StatusActive):
			return ErrTestAccountInactive
		}
		out = TestAccount{UserID: auth.UserID(existingID)}
		return rotateTestAccount(ctx, conn, out.UserID, write.Hash, write.NowMS)
	})
	if err != nil {
		return TestAccount{}, err
	}
	return out, nil
}

func createTestAccount(ctx context.Context, conn *sql.Conn, write accounts.RegistrationWrite, template preferences.Preferences) error {
	if _, err := conn.ExecContext(ctx, `INSERT INTO users
		(user_id, email, email_key, display_name, status, role,
		 email_verified_at_ms, created_at_ms, updated_at_ms, live_mode)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		string(write.UserID), write.Email.Display, write.Email.Key, write.DisplayName,
		string(auth.StatusActive), string(auth.RoleUser), write.NowMS, write.NowMS, write.NowMS,
	); err != nil {
		return fmt.Errorf("journal: create test Account: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO password_credentials
		(user_id, password_hash, changed_at_ms) VALUES (?, ?, ?)`,
		string(write.UserID), string(write.Hash), write.NowMS,
	); err != nil {
		return fmt.Errorf("journal: store test Account credential: %w", err)
	}
	if err := insertPreferences(ctx, conn, write.UserID, template, write.NowMS); err != nil {
		return fmt.Errorf("journal: create test Account preferences: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO billing_accounts (user_id, capacity) VALUES (?, ?)`,
		string(write.UserID), testAccountCapacity); err != nil {
		return fmt.Errorf("journal: grant test Account capacity: %w", err)
	}
	// The slots a confirmed first purchase opens, through the same write.
	if err := syncBillingSlots(ctx, conn, write.UserID, testAccountCapacity, 0, write.NowMS, nil, false, false); err != nil {
		return fmt.Errorf("journal: open test Account slots: %w", err)
	}
	return recordTestAccountEvent(ctx, conn, EventTypeTestAccountCreated, write.UserID, write.NowMS, nil)
}

func rotateTestAccount(ctx context.Context, conn *sql.Conn, userID auth.UserID, hash auth.EncodedHash, nowMs int64) error {
	if _, err := conn.ExecContext(ctx, `INSERT INTO password_credentials (user_id, password_hash, changed_at_ms)
		VALUES (?, ?, ?)
		ON CONFLICT (user_id) DO UPDATE SET password_hash = excluded.password_hash, changed_at_ms = excluded.changed_at_ms`,
		string(userID), string(hash), nowMs); err != nil {
		return fmt.Errorf("journal: replace test Account credential: %w", err)
	}
	revoked, err := revokeAccountAccess(ctx, conn, userID, nowMs)
	if err != nil {
		return err
	}
	return recordTestAccountEvent(ctx, conn, EventTypeTestAccountRotated, userID, nowMs, revoked)
}

// testAccountEventMetadata is the closed allowlist for a provisioning event's
// metadata_json, as lifecycleMetadata is for a self-service change.
type testAccountEventMetadata struct {
	RevokedFamilies []CredentialFamily `json:"revoked_families,omitempty"`
}

func recordTestAccountEvent(ctx context.Context, conn *sql.Conn, eventType string, userID auth.UserID, nowMs int64, revoked []CredentialFamily) error {
	metadata, err := json.Marshal(testAccountEventMetadata{RevokedFamilies: revoked})
	if err != nil {
		return fmt.Errorf("journal: encode test Account event metadata: %w", err)
	}
	eventID, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("journal: generate security event id: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO security_events
		(event_id, occurred_at_ms, actor_user_id, subject_user_id, event_type, outcome, metadata_json)
		VALUES (?, ?, NULL, ?, ?, ?, ?)`,
		eventID.String(), nowMs, string(userID), eventType, OutcomeSuccess, string(metadata),
	); err != nil {
		return fmt.Errorf("journal: record test Account event: %w", err)
	}
	return nil
}
