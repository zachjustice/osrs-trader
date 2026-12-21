package journal

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func TestPluginCredentialsRevokeOneSession(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	newTestAccount(t, j, "bob")
	seedDevice(t, j, "alice", "device-a")
	exchanged := issuePluginSessionForDevice(t, j, "alice", "device-a", 300, 1_000)
	if err := j.PluginCredentials().Revoke(ctx, RevokePluginSession{
		UserID: "alice", SessionID: exchanged.Session.ID, NowMs: 400,
	}); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	var revokedAt int64
	var reason sql.NullString
	if err := j.db.QueryRow(`SELECT revoked_at_ms, revoke_reason FROM plugin_sessions WHERE session_id = ?`, exchanged.Session.ID).Scan(&revokedAt, &reason); err != nil {
		t.Fatalf("read revoked session: %v", err)
	}
	if revokedAt != 400 || reason.Valid {
		t.Errorf("session revocation = (%d, %v), want (400, NULL)", revokedAt, reason)
	}
	if err := j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "bob", SessionID: exchanged.Session.ID, NowMs: 500}); !errors.Is(err, ErrNoSuchPluginSession) {
		t.Fatalf("foreign Revoke error = %v, want ErrNoSuchPluginSession", err)
	}
	if err := j.db.QueryRow(`SELECT revoked_at_ms, revoke_reason FROM plugin_sessions WHERE session_id = ?`, exchanged.Session.ID).Scan(&revokedAt, &reason); err != nil {
		t.Fatalf("read session after foreign revoke: %v", err)
	}
	if revokedAt != 400 || reason.Valid {
		t.Errorf("foreign revoke changed session to (%d, %v), want (400, NULL)", revokedAt, reason)
	}
}

// TestEveryRevokingTransitionEndsALivePluginSession is the positive
// proof: every revoking transition revocation_test.go's shared
// revokingTransitions table names closes an ALREADY-ESTABLISHED Plugin
// session, not only a still-pending PKCE code.
// It runs against the real, default credentialFamilyRevokers registry --
// nothing substituted -- so a regression that dropped pluginSessionFamily
// from the registry, or broke its SQL, would fail here even though every
// other family-focused test still passed.
func TestEveryRevokingTransitionEndsALivePluginSession(t *testing.T) {
	ctx := context.Background()

	for _, tc := range revokingTransitions() {
		t.Run(tc.name, func(t *testing.T) {
			const revokedAtMs = int64(5_000)
			j := newRevocableTestJournal(t)
			if _, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = 1 WHERE user_id = 'alice'`); err != nil {
				t.Fatalf("verify email: %v", err)
			}

			exchanged := issuePluginSessionForDevice(t, j, "alice", "device-a", 1_500, 800_000)
			if _, err := j.PluginCredentials().Authenticate(ctx, string(exchanged.AccessToken), 2_000); err != nil {
				t.Fatalf("Authenticate before %s = %v, want success", tc.name, err)
			}

			tc.revoke(t, j, revokedAtMs)

			if _, err := j.PluginCredentials().Authenticate(ctx, string(exchanged.AccessToken), revokedAtMs+1); !errors.Is(err, ErrInvalidPluginAccessToken) {
				t.Fatalf("Authenticate after %s = %v, want ErrInvalidPluginAccessToken", tc.name, err)
			}
			var sessionRevokedAtMs sql.NullInt64
			if err := j.db.QueryRow(`SELECT revoked_at_ms FROM plugin_sessions WHERE session_id = ?`, exchanged.Session.ID).Scan(&sessionRevokedAtMs); err != nil {
				t.Fatalf("read plugin session: %v", err)
			}
			if !sessionRevokedAtMs.Valid || sessionRevokedAtMs.Int64 != revokedAtMs {
				t.Errorf("plugin session revoked_at_ms after %s = %v, want %d", tc.name, sessionRevokedAtMs, revokedAtMs)
			}
		})
	}
}

// TestAForcedPluginRevokerFailureRollsBackTheWholeChange is the real-SQL
// counterpart to revocation_test.go's TestAFailingRevokerRollsBackTheWholeCredentialChange,
// which only ever substitutes a fake in that slot. Here pluginSessionFamily
// itself is the one that fails -- a trigger makes its UPDATE against
// plugin_sessions abort -- so the whole credential change, including the
// browser session family that already ran earlier in the SAME registry
// pass, must roll back too. Nothing may distinguish "the Plugin family
// failed" from any other family's failure at the transaction boundary.
func TestAForcedPluginRevokerFailureRollsBackTheWholeChange(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	seedDevice(t, j, "alice", "device-a")
	if _, err := j.db.Exec(
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('alice', 'old', 1)`,
	); err != nil {
		t.Fatalf("seed password credential: %v", err)
	}
	if _, err := j.db.Exec(`UPDATE users SET email_verified_at_ms = 1 WHERE user_id = 'alice'`); err != nil {
		t.Fatalf("verify email: %v", err)
	}
	const farFuture = int64(999_999_999_999)
	browserSession := seedSession(t, j, "alice", "alice-browser", 1_000, farFuture)

	exchanged := issuePluginSessionForDevice(t, j, "alice", "device-a", 1_500, 800_000)

	if _, err := j.db.Exec(`CREATE TRIGGER fail_plugin_session_revoke BEFORE UPDATE OF revoked_at_ms ON plugin_sessions
		BEGIN SELECT RAISE(ABORT, 'injected plugin revoker failure'); END`); err != nil {
		t.Fatalf("install failure trigger: %v", err)
	}

	actions := j.AccountActions()
	reset := mustIssue(t, actions, NewAction{UserID: "alice", Purpose: auth.ActionResetPassword, NowMs: 1_000})
	if _, err := actions.Redeem(ctx, auth.ActionResetPassword, string(reset.Token), 2_000,
		RevokingEveryCredential{
			Mutation: ReplacePasswordHash{Hash: "new"},
			Event:    EventTypeAccountPasswordReset,
		}); err == nil {
		t.Fatal("Redeem with an injected Plugin revoker failure succeeded")
	}

	if got := passwordHash(t, j, "alice"); got != "old" {
		t.Errorf("password hash = %q, want unchanged: a failed Plugin revocation committed the credential change", got)
	}
	if revokedAtMs := sessionRevokedAtMs(t, j, browserSession); revokedAtMs.Valid {
		t.Errorf("browser session revoked_at_ms = %v, want null: an earlier family's revocation survived the Plugin family's failure", revokedAtMs)
	}
	if _, err := j.PluginCredentials().Authenticate(ctx, string(exchanged.AccessToken), 2_100); err != nil {
		t.Fatalf("Authenticate after the rolled-back reset = %v, want success: the Plugin session must still be live", err)
	}
	if got := countEventsOfType(t, j, string(EventTypeAccountPasswordReset)); got != 0 {
		t.Errorf("%d lifecycle events survived a failed Plugin revocation, want 0", got)
	}
}
