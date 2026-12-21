package journal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// authenticatedSession seeds one Linked device and a live Plugin session
// with its access token, so Authenticate is exercised against the same row
// shapes ExchangeCode writes.
func authenticatedSession(t *testing.T, j *Journal, userID auth.UserID, deviceID string) IssuedPluginSession {
	t.Helper()
	seedDevice(t, j, string(userID), deviceID)
	return issuePluginSessionForDevice(t, j, userID, deviceID, 1_200, 50_000)
}

// issuePluginSessionForDevice inserts a Plugin session and its access digest
// for an already-Linked device directly, for tests that need a live session
// (or several per device) without walking the PKCE approval chain -- whose
// device-hint restoration would close any earlier session for that device.
func issuePluginSessionForDevice(t *testing.T, j *Journal, userID auth.UserID, deviceID string, nowMs, expiresAtMs int64) IssuedPluginSession {
	t.Helper()
	access, err := auth.NewPluginAccessToken()
	if err != nil {
		t.Fatalf("NewPluginAccessToken: %v", err)
	}
	session := PluginSession{ID: uuid.NewString(), UserID: userID, DeviceID: deviceID,
		Scope: "offers:write", CreatedAtMs: nowMs, ExpiresAtMs: expiresAtMs}
	if _, err := j.db.Exec(`INSERT INTO plugin_sessions
		(session_id, user_id, device_id, scope, created_at_ms, expires_at_ms) VALUES (?, ?, ?, ?, ?, ?)`,
		session.ID, string(userID), deviceID, session.Scope, nowMs, expiresAtMs); err != nil {
		t.Fatalf("insert plugin session: %v", err)
	}
	if _, err := j.db.Exec(`INSERT INTO plugin_access_tokens
		(token_hash, user_id, session_id, created_at_ms, expires_at_ms) VALUES (?, ?, ?, ?, ?)`,
		string(access.Hash()), string(userID), session.ID, nowMs, expiresAtMs); err != nil {
		t.Fatalf("insert plugin access token: %v", err)
	}
	return IssuedPluginSession{Session: session, AccessToken: access}
}

func markVerifiedActive(t *testing.T, j *Journal, userID auth.UserID) {
	t.Helper()
	if _, err := j.db.Exec(`UPDATE users SET status = 'active', email_verified_at_ms = 1 WHERE user_id = ?`, string(userID)); err != nil {
		t.Fatalf("mark verified active: %v", err)
	}
}

// TestPluginCredentialsAuthenticateResolvesCurrentState pins the bearer
// middleware seam: a presented access token resolves to the Account, Linked
// device, Plugin session and canonical scope, reloaded from CURRENT journal
// state on every call. Nothing about eligibility survives from the moment
// the token was minted.
func TestPluginCredentialsAuthenticateResolvesCurrentState(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	exchanged := authenticatedSession(t, j, "alice", "device-a")

	principal, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 1_300)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if principal.User.UserID != "alice" {
		t.Errorf("UserID = %q, want alice", principal.User.UserID)
	}
	if !principal.User.EmailVerified || principal.User.Status != auth.StatusActive || !principal.User.LiveMode {
		t.Errorf("User = %+v, want verified active live", principal.User)
	}
	if principal.DeviceID != "device-a" {
		t.Errorf("DeviceID = %q, want device-a", principal.DeviceID)
	}
	if principal.SessionID != exchanged.Session.ID {
		t.Errorf("SessionID = %q, want %q", principal.SessionID, exchanged.Session.ID)
	}
	if principal.Scope != "offers:write" {
		t.Errorf("Scope = %q, want offers:write", principal.Scope)
	}
}

func TestPluginCredentialsAuthenticateRefusesMalformedOrUnknownToken(t *testing.T) {
	j := newTestJournal(t)
	for name, token := range map[string]string{
		"empty":               "",
		"too short":           "not-a-real-token",
		"well-formed unknown": strings.Repeat("A", 43),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := j.PluginCredentials().Authenticate(context.Background(), token, 1_000); !errors.Is(err, ErrInvalidPluginAccessToken) {
				t.Fatalf("Authenticate(%q) error = %v, want ErrInvalidPluginAccessToken", token, err)
			}
		})
	}
}

// TestPluginCredentialsAuthenticateRefusesMalformedReloadedScope ensures a
// session change after token issuance cannot turn a scope-membership check
// into an authorization bypass. Authenticate validates the CURRENT stored
// scope before it returns a Principal to the bearer middleware.
func TestPluginCredentialsAuthenticateRefusesMalformedReloadedScope(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	exchanged := authenticatedSession(t, j, "alice", "device-a")

	if _, err := j.db.Exec(`UPDATE plugin_sessions SET scope = 'offers:write bogus' WHERE session_id = ?`, exchanged.Session.ID); err != nil {
		t.Fatalf("corrupt plugin session scope: %v", err)
	}
	if _, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 1_300); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Fatalf("Authenticate with malformed reloaded scope error = %v, want ErrInvalidPluginAccessToken", err)
	}
}

func TestPluginCredentialsAuthenticateRefusesExpiredAccessToken(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	exchanged := authenticatedSession(t, j, "alice", "device-a")

	// AccessExpiresAtMs was 50_000; a request timestamp past it must refuse,
	// even though the session itself is still well within its 100_000 lifetime.
	if _, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 50_001); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Fatalf("Authenticate after access expiry error = %v, want ErrInvalidPluginAccessToken", err)
	}
}

func TestPluginCredentialsAuthenticateRefusesExpiredSession(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	exchanged := authenticatedSession(t, j, "alice", "device-a")

	if _, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 100_001); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Fatalf("Authenticate after session expiry error = %v, want ErrInvalidPluginAccessToken", err)
	}
}

func TestPluginCredentialsAuthenticateRefusesRevokedSession(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	exchanged := authenticatedSession(t, j, "alice", "device-a")

	if err := j.PluginCredentials().Revoke(context.Background(), RevokePluginSession{
		UserID: "alice", SessionID: exchanged.Session.ID, NowMs: 1_250,
	}); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 1_300); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Fatalf("Authenticate after session revocation error = %v, want ErrInvalidPluginAccessToken", err)
	}
}

func TestPluginCredentialsAuthenticateRefusesRevokedDevice(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	exchanged := authenticatedSession(t, j, "alice", "device-a")

	if _, err := j.db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 1 WHERE user_id = 'alice' AND device_id = 'device-a'`); err != nil {
		t.Fatalf("revoke device: %v", err)
	}
	if _, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 1_300); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Fatalf("Authenticate with revoked device error = %v, want ErrInvalidPluginAccessToken", err)
	}
}

// TestPluginCredentialsAuthenticateReloadsCurrentAccountState pins that
// nothing is cached: an Account that becomes ineligible AFTER a token was
// minted must lose access on the very next request, without the session or
// token themselves changing at all.
func TestPluginCredentialsAuthenticateReloadsCurrentAccountState(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	exchanged := authenticatedSession(t, j, "alice", "device-a")

	if _, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 1_300); err != nil {
		t.Fatalf("Authenticate before disable: %v", err)
	}

	if _, err := j.db.Exec(`UPDATE users SET status = 'disabled' WHERE user_id = 'alice'`); err != nil {
		t.Fatalf("disable account: %v", err)
	}
	if _, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 1_301); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Fatalf("Authenticate after disable error = %v, want ErrInvalidPluginAccessToken", err)
	}
}

func TestPluginCredentialsAuthenticateRefusesPendingUnverifiedAccount(t *testing.T) {
	j := newTestJournal(t)
	newTestAccount(t, j, "alice")
	exchanged := authenticatedSession(t, j, "alice", "device-a")
	if _, err := j.db.Exec(`UPDATE users SET status = 'pending', email_verified_at_ms = NULL WHERE user_id = 'alice'`); err != nil {
		t.Fatal(err)
	}

	if _, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 1_300); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Fatalf("Authenticate for unverified account error = %v, want ErrInvalidPluginAccessToken", err)
	}
}
