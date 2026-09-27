package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

func TestChangePasswordAtomicallyReplacesCredentialAndRevokesAccess(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "owner@example.com", "Owner", "pending", "admin", 1)
	seedUser(t, j, "u2", "other@example.com", "Other", "active", "user", 1)
	if _, err := j.db.Exec(`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'old', 1)`); err != nil {
		t.Fatalf("seed password: %v", err)
	}
	const (
		nowMs     = int64(2_000)
		farFuture = int64(999_999_999_999)
	)
	caller := seedSession(t, j, "u1", "caller", 1, farFuture)
	other := seedSession(t, j, "u1", "other", 1, farFuture)
	foreign := seedSession(t, j, "u2", "foreign", 1, farFuture)
	action := mustIssue(t, j.AccountActions(), NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1})

	err := j.Accounts().ChangePassword(context.Background(), PasswordChange{
		UserID: "u1", ExpectedHash: "old", NewHash: "new", NowMs: nowMs,
	})
	if err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}
	if got := passwordHash(t, j, "u1"); got != "new" {
		t.Errorf("password hash = %q, want replacement", got)
	}
	for _, tokenHash := range []string{caller, other} {
		if got := sessionRevokedAtMs(t, j, tokenHash); !got.Valid || got.Int64 != nowMs {
			t.Errorf("session %s revoked_at_ms = %v, want %d", tokenHash, got, nowMs)
		}
	}
	if got := sessionRevokedAtMs(t, j, foreign); got.Valid {
		t.Errorf("foreign session revoked_at_ms = %v, want null", got)
	}
	if _, err := j.AccountActions().Redeem(context.Background(), action.Purpose, string(action.Token), nowMs+1, ConsumeOnly{}); !errors.Is(err, ErrInvalidAction) {
		t.Errorf("outstanding action after change = %v, want ErrInvalidAction", err)
	}

	var status, role string
	var verifiedAt sql.NullInt64
	if err := j.db.QueryRow(`SELECT status, role, email_verified_at_ms FROM users WHERE user_id = 'u1'`).Scan(&status, &role, &verifiedAt); err != nil {
		t.Fatalf("read preserved Account fields: %v", err)
	}
	if status != string(auth.StatusPending) || role != string(auth.RoleAdmin) || verifiedAt.Valid {
		t.Errorf("Account fields = status=%q role=%q verified=%v, want pending admin unverified", status, role, verifiedAt)
	}
	var metadata string
	if err := j.db.QueryRow(`SELECT metadata_json FROM security_events WHERE event_type = ?`, string(EventTypeAccountPasswordChanged)).Scan(&metadata); err != nil {
		t.Fatalf("read password-change event: %v", err)
	}
	var event lifecycleMetadata
	if err := json.Unmarshal([]byte(metadata), &event); err != nil {
		t.Fatalf("decode event metadata: %v", err)
	}
	wantFamilies := []CredentialFamily{FamilyBrowserSession, FamilyPluginRefresh, FamilyDeviceAuthorization, FamilyPluginAuthorization}
	if !slices.Equal(event.RevokedFamilies, wantFamilies) {
		t.Errorf("event revoked families = %v, want %v", event.RevokedFamilies, wantFamilies)
	}
}

func TestChangePasswordRejectsAStaleExpectedCredentialWithoutMutation(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u1", "owner@example.com", "Owner", "active", "user", 1)
	if _, err := j.db.Exec(`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('u1', 'current', 1)`); err != nil {
		t.Fatalf("seed password: %v", err)
	}
	const farFuture = int64(999_999_999_999)
	session := seedSession(t, j, "u1", "still-live", 1, farFuture)
	action := mustIssue(t, j.AccountActions(), NewAction{UserID: "u1", Purpose: auth.ActionResetPassword, NowMs: 1})

	err := j.Accounts().ChangePassword(context.Background(), PasswordChange{
		UserID: "u1", ExpectedHash: "old", NewHash: "new", NowMs: 2,
	})
	if !errors.Is(err, ErrPasswordCredentialChanged) {
		t.Fatalf("ChangePassword = %v, want ErrPasswordCredentialChanged", err)
	}
	if got := passwordHash(t, j, "u1"); got != "current" {
		t.Errorf("password hash = %q, want current", got)
	}
	if got := sessionRevokedAtMs(t, j, session); got.Valid {
		t.Errorf("session revoked_at_ms = %v, want null", got)
	}
	if got := countEventsOfType(t, j, string(EventTypeAccountPasswordChanged)); got != 0 {
		t.Errorf("password-change events = %d, want 0", got)
	}
	if _, err := j.AccountActions().Redeem(context.Background(), action.Purpose, string(action.Token), 2, ConsumeOnly{}); err != nil {
		t.Errorf("outstanding action was consumed or revoked: %v", err)
	}
}
