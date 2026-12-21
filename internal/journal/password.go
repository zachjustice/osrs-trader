package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// PasswordReset pairs a committed reset action with its delivery address.
type PasswordReset struct {
	Action  IssuedAction
	Address string
}

// RequestPasswordReset resolves the normalized key under the same write
// lock that supersedes earlier links. An email change either commits first
// (this request can no longer affect that Account) or retires this action.
// An absent or ineligible address returns no delivery and writes nothing.
func (a *Accounts) RequestPasswordReset(ctx context.Context, emailKey string, nowMs int64) (*PasswordReset, error) {
	var reset *PasswordReset
	err := withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		var owner auth.UserID
		var address string
		var status auth.Status
		err := conn.QueryRowContext(ctx, `SELECT user_id, email, status FROM users WHERE email_key = ?`, emailKey).
			Scan(&owner, &address, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("journal: look up reset address: %w", err)
		}
		email, err := auth.NormalizeEmail(address)
		if err != nil || email.Key != emailKey || !liveAccountStatus(status) {
			return nil
		}
		issued, err := mintAction(NewAction{UserID: owner, Purpose: auth.ActionResetPassword, NowMs: nowMs})
		if err != nil {
			return err
		}
		if err := writeIssuedAction(ctx, conn, issued); err != nil {
			return err
		}
		reset = &PasswordReset{Action: issued, Address: email.Display}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return reset, nil
}

// ErrPasswordCredentialChanged means the credential the caller proved before
// hashing its replacement is no longer the Account's current credential. The
// Browser handler deliberately turns this into the same safe failure as an
// incorrect current password: it must not reveal a concurrent lifecycle
// change or leave any of its partial effects behind.
var ErrPasswordCredentialChanged = errors.New("journal: password credential changed")

// PasswordChange is the already-proven, already-hashed input to
// Accounts.ChangePassword. Password bytes and Argon2id work stay outside this
// package's SQLite transaction; ExpectedHash makes the later write conditional
// on exactly the credential that was proven.
type PasswordChange struct {
	UserID       auth.UserID
	ExpectedHash auth.EncodedHash
	NewHash      auth.EncodedHash
	NowMs        int64
}

// ChangePassword atomically replaces one live Account's password credential,
// revokes every credential family and outstanding Account action, and records
// the allowlisted lifecycle event. It never exposes a transaction to its
// caller: this repository owns every statement against its identity and
// credential tables, and the revocation helpers run on the same connection.
func (a *Accounts) ChangePassword(ctx context.Context, change PasswordChange) error {
	if change.UserID == "" || change.ExpectedHash == "" || change.NewHash == "" || change.NowMs < 0 {
		return ErrPasswordCredentialChanged
	}
	return withImmediateTx(ctx, a.db, func(ctx context.Context, conn *sql.Conn) error {
		if err := requireLiveAccount(ctx, conn, change.UserID); err != nil {
			return err
		}
		result, err := conn.ExecContext(ctx, `UPDATE password_credentials
			SET password_hash = ?, changed_at_ms = ?
			WHERE user_id = ? AND password_hash = ?`,
			string(change.NewHash), change.NowMs, string(change.UserID), string(change.ExpectedHash))
		if err != nil {
			return fmt.Errorf("journal: replace password credential: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("journal: inspect password credential replacement: %w", err)
		}
		if changed != 1 {
			return ErrPasswordCredentialChanged
		}
		revoked, err := revokeAccountAccess(ctx, conn, change.UserID, change.NowMs)
		if err != nil {
			return err
		}
		return recordLifecycleEvent(ctx, conn, EventTypeAccountPasswordChanged, change.UserID, change.NowMs, revoked)
	})
}
