package journal

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// authenticatedSession seeds a verified, active Account with one Linked
// device and exchanges an approved device grant for a real Plugin session
// and access token -- the same credential-issuing path
// TestPluginCredentialExchangeRotationAndReplayRevocation uses -- so
// Authenticate is exercised against a session this package's own writers
// produced, not a hand-rolled row shape.
func authenticatedSession(t *testing.T, j *Journal, userID auth.UserID, deviceID string) IssuedPluginSession {
	t.Helper()
	seedDevice(t, j, string(userID), deviceID)
	issued := issueApprovedGrant(t, j, userID, deviceID, 1_000, 2_000)
	exchanged, err := j.PluginCredentials().exchangeDeviceGrant(context.Background(), legacyExchangeGrant{
		PresentedDeviceCode: string(issued.DeviceCode),
		NowMs:               1_200,
		SessionExpiresAtMs:  100_000,
		RefreshExpiresAtMs:  90_000,
		AccessExpiresAtMs:   50_000,
	})
	if err != nil {
		t.Fatalf("exchangeDeviceGrant: %v", err)
	}
	return exchanged
}

func markVerifiedActive(t *testing.T, j *Journal, userID auth.UserID) {
	t.Helper()
	if _, err := j.db.Exec(`UPDATE users SET status = 'active', email_verified_at_ms = 1 WHERE user_id = ?`, string(userID)); err != nil {
		t.Fatalf("mark verified active: %v", err)
	}
}

// TestPluginCredentialsAuthenticateResolvesCurrentState pins issue #93's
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
	if !principal.User.EmailVerified || principal.User.Status != auth.StatusActive {
		t.Errorf("User = %+v, want verified active", principal.User)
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

// TestPluginCredentialsAuthenticateReloadsCurrentAccountState is the "no
// caching" half of issue #93's acceptance criteria: an Account that becomes
// ineligible AFTER a token was minted must lose access on the very next
// request, without the session or token themselves changing at all.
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
	newTestAccount(t, j, "alice") // active status, but never marked email-verified
	exchanged := authenticatedSession(t, j, "alice", "device-a")

	if _, err := j.PluginCredentials().Authenticate(context.Background(), string(exchanged.AccessToken), 1_300); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Fatalf("Authenticate for unverified account error = %v, want ErrInvalidPluginAccessToken", err)
	}
}
