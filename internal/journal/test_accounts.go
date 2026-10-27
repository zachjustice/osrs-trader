package journal

// test_accounts.go provisions an operator's Test Accounts for load and QA
// traffic against production. A Test Account is verified and active, has
// users.live_mode = 0, and holds one granted Character slot (ADR 0020) with no
// Stripe customer behind it, so its first detected Character gets Paid access
// exactly as a paying person's does. On the free slot the Recommendation
// allowance would soon leave it Sell guidance only, and a load measurement
// would then describe a cheaper server than real use runs.
//
// live_mode, not the address, identifies a Test Account. A fixed address
// could be held by anyone's pending sign-up and block every run; a random one
// cannot be predicted, and selecting by live_mode keeps provisioning away from
// every Account a person registered.
//
// One transaction rotates every active Test Account and creates the
// shortfall. Committing Account by Account would leave the earlier ones, after
// a later failure, signed out everywhere and holding passwords nobody printed.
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
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/accounts"
	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

const (
	EventTypeTestAccountCreated = "operator.test_account_created"
	EventTypeTestAccountRotated = "operator.test_account_rotated"
)

// testAccountCapacity is one granted slot: one paid Character, the shape
// each simulated Account in the load profiles has.
const testAccountCapacity = 1

// testAccountAddressDraws bounds the redraws after an address collision. At
// 30 random bits even one collision is unlikely, so running out means the
// source is broken, not unlucky.
const testAccountAddressDraws = 8

// ErrTestAccountsChanged refuses a batch handed fewer password hashes than
// there are active Test Accounts. Only a concurrent provisioning run can add
// Test Accounts between the caller's count and the transaction.
var ErrTestAccountsChanged = errors.New("journal: the active Test Accounts changed since they were counted")

// drawTestAccountSuffix is a variable so a test can force a collision.
var drawTestAccountSuffix = func() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("journal: draw a Test Account address: %w", err)
	}
	return strings.ToLower(base32.StdEncoding.EncodeToString(b)[:6]), nil
}

// TestAccount is one provisioned Test Account.
type TestAccount struct {
	UserID auth.UserID
	Email  string
	// Created is false when an existing Test Account's password was replaced.
	Created bool
}

// ActiveTestAccounts counts the Test Accounts ProvisionTestAccounts would
// rotate, so the caller knows how many passwords to hash.
func (a *Accounts) ActiveTestAccounts(ctx context.Context) (int, error) {
	var n int
	if err := a.db.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE live_mode = 0 AND status = ?`,
		string(auth.StatusActive)).Scan(&n); err != nil {
		return 0, fmt.Errorf("journal: count Test Accounts: %w", err)
	}
	return n, nil
}

// ProvisionTestAccounts gives every active Test Account a new password and
// closes every credential and action it had, so a leaked earlier password or
// token stops working, then creates Test Accounts until count are active. A
// disabled or deactivated Test Account is left alone and not counted: a fresh
// password would not make it usable, and re-enabling it is a separate
// decision. Everything commits together or nothing does.
//
// hashes[i] becomes the password of the i-th Account returned, oldest first,
// the order a later batch returns them in. The caller hashes outside the
// transaction so Argon2id never holds the write lock, and needs
// max(count, ActiveTestAccounts) hashes; any beyond that go unused.
func (a *Accounts) ProvisionTestAccounts(ctx context.Context, count int, hashes []auth.EncodedHash, nowMs int64) ([]TestAccount, error) {
	if nowMs < 0 {
		return nil, ErrActionTimeOutOfRange
	}
	var out []TestAccount
	err := withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		active, err := activeTestAccounts(ctx, conn)
		if err != nil {
			return err
		}
		need := max(count, len(active))
		if need > len(hashes) {
			return ErrTestAccountsChanged
		}
		for i, account := range active {
			if hashes[i] == "" {
				return ErrRegistrationIncomplete
			}
			if err := rotateTestAccount(ctx, conn, account.UserID, hashes[i], nowMs); err != nil {
				return err
			}
			out = append(out, account)
		}
		ids := make([]auth.UserID, need-len(active))
		for i := range ids {
			if ids[i], err = auth.NewUserID(); err != nil {
				return err
			}
		}
		// Every new Account shares created_at_ms, so user_id orders them on
		// the next run; sorted now, they keep their places.
		slices.Sort(ids)
		for i, id := range ids {
			hash := hashes[len(active)+i]
			if hash == "" {
				return ErrRegistrationIncomplete
			}
			email, err := drawTestAccountAddress(ctx, conn)
			if err != nil {
				return err
			}
			write := accounts.RegistrationWrite{UserID: id, Email: email, DisplayName: "Test Account", Hash: hash, NowMS: nowMs}
			if err := createTestAccount(ctx, conn, write, a.prefTemplate); err != nil {
				return err
			}
			out = append(out, TestAccount{UserID: id, Email: email.Display, Created: true})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// activeTestAccounts lists the Test Accounts a batch rotates, oldest first.
func activeTestAccounts(ctx context.Context, conn *sql.Conn) ([]TestAccount, error) {
	rows, err := conn.QueryContext(ctx, `SELECT user_id, email FROM users
		WHERE live_mode = 0 AND status = ? ORDER BY created_at_ms, user_id`, string(auth.StatusActive))
	if err != nil {
		return nil, fmt.Errorf("journal: list Test Accounts: %w", err)
	}
	defer rows.Close()
	var out []TestAccount
	for rows.Next() {
		var id, email string
		if err := rows.Scan(&id, &email); err != nil {
			return nil, fmt.Errorf("journal: read Test Account: %w", err)
		}
		out = append(out, TestAccount{UserID: auth.UserID(id), Email: email})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("journal: list Test Accounts: %w", err)
	}
	return out, nil
}

// drawTestAccountAddress draws flip-test-<suffix>@example.com until no
// Account holds it, a pending sign-up included. example.com is reserved, so a
// password reset sent to one reaches nobody.
func drawTestAccountAddress(ctx context.Context, conn *sql.Conn) (auth.NormalizedEmail, error) {
	for range testAccountAddressDraws {
		suffix, err := drawTestAccountSuffix()
		if err != nil {
			return auth.NormalizedEmail{}, err
		}
		email, err := auth.NormalizeEmail("flip-test-" + suffix + "@example.com")
		if err != nil {
			return auth.NormalizedEmail{}, err
		}
		var held bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE email_key = ?)`,
			email.Key).Scan(&held); err != nil {
			return auth.NormalizedEmail{}, fmt.Errorf("journal: look up a Test Account address: %w", err)
		}
		if !held {
			return email, nil
		}
	}
	return auth.NormalizedEmail{}, fmt.Errorf("journal: %d drawn Test Account addresses were all taken", testAccountAddressDraws)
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
