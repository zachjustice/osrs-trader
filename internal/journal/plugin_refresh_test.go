package journal

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

const (
	testHourMs = int64(60 * 60 * 1000)
	testDayMs  = 24 * testHourMs
)

// connectedPluginSession runs the real Approve and ExchangeCode path for
// "alice" at nowMs and returns what the Plugin receives.
func connectedPluginSession(t *testing.T, j *Journal, nowMs int64) IssuedPluginSession {
	t.Helper()
	request := testPluginRequestAt(t, j, nil, nowMs)
	approved := approvePluginRequest(t, j, request, nowMs)
	issued, err := j.PluginCredentials().ExchangeCode(context.Background(), redeemPluginRequest(approved, nowMs))
	if err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}
	return issued
}

// A new Plugin opts into short access on Connect. An installed memory-only
// client keeps its original access lifetime, including after a refresh.
func TestPluginClientCapabilityKeepsAccessLifetimeAcrossRotation(t *testing.T) {
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	for _, tc := range []struct {
		clientID string
		hours    int64
	}{
		{PluginClientID, 12},
		{PluginPersistentClientID, 1},
	} {
		t.Run(tc.clientID, func(t *testing.T) {
			request, err := j.PluginAuthorizations().Create(context.Background(), NewPluginAuthorization{
				ClientID: tc.clientID, RedirectURI: "http://127.0.0.1:49152/callback",
				CodeChallenge: testChallenge(), Scope: PluginDefaultScope,
				State:      "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_",
				DeviceName: tc.clientID, NowMs: 1_000,
			})
			if err != nil {
				t.Fatal(err)
			}
			approved := approvePluginRequest(t, j, request, 1_000)
			redeem := redeemPluginRequest(approved, 1_000)
			redeem.ClientID = tc.clientID
			issued, err := j.PluginCredentials().ExchangeCode(context.Background(), redeem)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := issued.AccessExpiresAtMs, int64(1_000)+tc.hours*testHourMs; got != want {
				t.Errorf("initial access expiry = %d, want %d", got, want)
			}
			// The upgraded Plugin can renew a connection created by an older
			// build without shortening the older family's lifetime.
			rotated, err := j.PluginCredentials().Refresh(context.Background(), RefreshPluginSession{
				RefreshToken: string(issued.RefreshToken), RequestID: newRequestID(t),
				ClientID: PluginPersistentClientID, NowMs: 2_000, Keys: testRecoveryKeys,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := rotated.AccessExpiresAtMs, int64(2_000)+tc.hours*testHourMs; got != want {
				t.Errorf("rotated access expiry = %d, want %d", got, want)
			}
		})
	}
}

func newRequestID(t *testing.T) string {
	t.Helper()
	raw := make([]byte, auth.RefreshRequestIDBytes)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// testRecoveryKeys is the deployment keyring every test refresh seals with.
var testRecoveryKeys = func() auth.StaticRecoveryKeys {
	key, err := auth.NewRecoveryKey(1, bytes.Repeat([]byte{0x51}, auth.RecoveryKeyBytes))
	if err != nil {
		panic(err)
	}
	return auth.StaticRecoveryKeys{key}
}()

func refreshAt(j *Journal, token auth.PluginRefreshToken, requestID string, nowMs int64) (IssuedPluginSession, error) {
	return refreshWithKeys(j, testRecoveryKeys, token, requestID, nowMs)
}

func mustRefresh(t *testing.T, j *Journal, token auth.PluginRefreshToken, nowMs int64) IssuedPluginSession {
	t.Helper()
	issued, err := refreshAt(j, token, newRequestID(t), nowMs)
	if err != nil {
		t.Fatalf("Refresh at %d: %v", nowMs, err)
	}
	return issued
}

func refreshRows(t *testing.T, j *Journal, query string, args ...any) int {
	t.Helper()
	var n int
	if err := j.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func sessionState(t *testing.T, j *Journal, sessionID string) (expiresAtMs int64, revokedAtMs sql.NullInt64, reason sql.NullString) {
	t.Helper()
	if err := j.db.QueryRow(`SELECT expires_at_ms, revoked_at_ms, revoke_reason FROM plugin_sessions WHERE session_id = ?`,
		sessionID).Scan(&expiresAtMs, &revokedAtMs, &reason); err != nil {
		t.Fatalf("read plugin session: %v", err)
	}
	return expiresAtMs, revokedAtMs, reason
}

func TestExchangeIssuesARefreshCredentialInsideTheSession(t *testing.T) {
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	issued := connectedPluginSession(t, j, 1_000)

	if issued.RefreshToken == "" || string(issued.RefreshToken) == string(issued.AccessToken) {
		t.Fatal("exchange returned no refresh credential distinct from the access credential")
	}
	if got, want := issued.Session.ExpiresAtMs, 1_000+30*testDayMs; got != want {
		t.Errorf("session idle deadline = %d, want 30 days after approval (%d)", got, want)
	}
	// The access lifetime is unchanged by this ticket: 12 hours.
	if got, want := issued.AccessExpiresAtMs, 1_000+12*testHourMs; got != want {
		t.Errorf("access expiry = %d, want 12 hours (%d)", got, want)
	}
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE token_hash = ? AND session_id = ? AND consumed_at_ms IS NULL`,
		string(issued.RefreshToken.Hash()), issued.Session.ID); n != 1 {
		t.Errorf("live refresh digests = %d, want 1", n)
	}
	assertNoPlaintextInJournal(t, j, string(issued.RefreshToken), string(issued.AccessToken))
}

func TestRefreshRotatesWithinTheSameFamily(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	first := connectedPluginSession(t, j, 1_000)
	capacityBefore, err := countSessionCapacity(ctx, j.db, "alice", 2_000)
	if err != nil {
		t.Fatal(err)
	}

	now := 1_000 + 5*testDayMs
	second := mustRefresh(t, j, first.RefreshToken, now)
	if second.Session.ID != first.Session.ID || second.Session.UserID != "alice" ||
		second.Session.DeviceID != first.Session.DeviceID || second.Session.Scope != first.Session.Scope {
		t.Fatalf("refresh changed the family: %+v -> %+v", first.Session, second.Session)
	}
	if second.RefreshToken == first.RefreshToken || second.AccessToken == first.AccessToken {
		t.Fatal("refresh returned a credential it had already issued")
	}
	if got, want := second.Session.ExpiresAtMs, now+30*testDayMs; got != want {
		t.Errorf("idle deadline = %d, want now + 30 days (%d)", got, want)
	}
	if got, want := second.AccessExpiresAtMs, now+12*testHourMs; got != want {
		t.Errorf("access expiry = %d, want now + 12 hours (%d)", got, want)
	}
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_sessions`); n != 1 {
		t.Errorf("plugin_sessions = %d after refresh, want the one family", n)
	}
	capacityAfter, err := countSessionCapacity(ctx, j.db, "alice", now)
	if err != nil {
		t.Fatal(err)
	}
	if capacityAfter != capacityBefore {
		t.Errorf("session slots = %d after refresh, want %d: a refresh must not take a slot", capacityAfter, capacityBefore)
	}
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE session_id = ? AND consumed_at_ms IS NULL`, first.Session.ID); n != 1 {
		t.Errorf("live refresh digests = %d, want exactly the successor", n)
	}
	// The earlier access credential stays usable until its own expiry.
	if _, err := j.PluginCredentials().Authenticate(ctx, string(first.AccessToken), first.AccessExpiresAtMs-1); err != nil {
		t.Errorf("earlier access credential before its expiry = %v, want usable", err)
	}
	if _, err := j.PluginCredentials().Authenticate(ctx, string(first.AccessToken), first.AccessExpiresAtMs); !errors.Is(err, ErrInvalidPluginAccessToken) {
		t.Errorf("earlier access credential at its expiry = %v, want refused", err)
	}
	principal, err := j.PluginCredentials().Authenticate(ctx, string(second.AccessToken), now+1)
	if err != nil || principal.SessionID != first.Session.ID || principal.User.UserID != "alice" {
		t.Fatalf("refreshed access credential = %+v, %v", principal, err)
	}
	if got := countEventsOfType(t, j, EventTypePluginTokenRefresh); got != 1 {
		t.Errorf("refresh events = %d, want 1", got)
	}
	assertNoPlaintextInJournal(t, j, string(first.RefreshToken), string(second.RefreshToken), string(second.AccessToken))
}

func TestRefreshReuseWithAnotherRequestRevokesTheFamily(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	first := connectedPluginSession(t, j, 1_000)
	second := mustRefresh(t, j, first.RefreshToken, 2_000)

	// Within the same second: no time-based allowance for another request.
	if _, err := refreshAt(j, first.RefreshToken, newRequestID(t), 2_001); !errors.Is(err, ErrInvalidPluginRefresh) {
		t.Fatalf("reuse = %v, want ErrInvalidPluginRefresh", err)
	}
	_, revokedAt, reason := sessionState(t, j, first.Session.ID)
	if !revokedAt.Valid || revokedAt.Int64 != 2_001 || reason.String != RevokeReasonRefreshReuse {
		t.Fatalf("session after reuse = revoked %v reason %v, want revoked at 2001 for refresh_reuse", revokedAt, reason)
	}
	for name, token := range map[string]auth.PluginAccessToken{"first": first.AccessToken, "second": second.AccessToken} {
		if _, err := j.PluginCredentials().Authenticate(ctx, string(token), 2_002); !errors.Is(err, ErrInvalidPluginAccessToken) {
			t.Errorf("%s access credential after reuse = %v, want refused", name, err)
		}
	}
	if _, err := refreshAt(j, second.RefreshToken, newRequestID(t), 2_003); !errors.Is(err, ErrInvalidPluginRefresh) {
		t.Errorf("successor after reuse = %v, want refused", err)
	}
	var outcome string
	if err := j.db.QueryRow(`SELECT outcome FROM security_events WHERE event_type = ? ORDER BY occurred_at_ms DESC LIMIT 1`,
		EventTypePluginTokenRefresh).Scan(&outcome); err != nil || outcome != "reuse_revoked" {
		t.Errorf("last refresh event = %q, %v, want reuse_revoked", outcome, err)
	}
}

func TestRefreshRefusesMalformedAndUnknownCredentialsWithoutWriting(t *testing.T) {
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	issued := connectedPluginSession(t, j, 1_000)
	unknown, err := auth.NewPluginRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	valid := newRequestID(t)
	for name, req := range map[string]RefreshPluginSession{
		"unknown credential":   {RefreshToken: string(unknown), RequestID: valid, ClientID: PluginClientID, NowMs: 2_000},
		"malformed credential": {RefreshToken: "short", RequestID: valid, ClientID: PluginClientID, NowMs: 2_000},
		"access credential":    {RefreshToken: string(issued.AccessToken), RequestID: valid, ClientID: PluginClientID, NowMs: 2_000},
		"malformed request id": {RefreshToken: string(issued.RefreshToken), RequestID: "short", ClientID: PluginClientID, NowMs: 2_000},
		"other client":         {RefreshToken: string(issued.RefreshToken), RequestID: valid, ClientID: "other", NowMs: 2_000},
		"negative time":        {RefreshToken: string(issued.RefreshToken), RequestID: valid, ClientID: PluginClientID, NowMs: -1},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := j.PluginCredentials().Refresh(context.Background(), req); !errors.Is(err, ErrInvalidPluginRefresh) {
				t.Fatalf("Refresh = %v, want ErrInvalidPluginRefresh", err)
			}
		})
	}
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE consumed_at_ms IS NOT NULL`); n != 0 {
		t.Errorf("consumed digests = %d after refusals, want 0", n)
	}
	if _, revokedAt, _ := sessionState(t, j, issued.Session.ID); revokedAt.Valid {
		t.Error("an unknown or malformed credential revoked a family")
	}
	mustRefresh(t, j, issued.RefreshToken, 2_000)
}

func TestRefreshHonorsTheIdleAndAbsoluteDeadlines(t *testing.T) {
	t.Run("idle deadline is exclusive", func(t *testing.T) {
		j := newTestJournal(t)
		verifiedPluginAccount(t, j, "alice")
		issued := connectedPluginSession(t, j, 1_000)
		if _, err := refreshAt(j, issued.RefreshToken, newRequestID(t), issued.Session.ExpiresAtMs); !errors.Is(err, ErrInvalidPluginRefresh) {
			t.Fatalf("refresh at the idle deadline = %v, want refused", err)
		}
		mustRefresh(t, j, issued.RefreshToken, issued.Session.ExpiresAtMs-1)
	})

	t.Run("absolute limit caps the idle deadline and access", func(t *testing.T) {
		ctx := context.Background()
		j := newTestJournal(t)
		verifiedPluginAccount(t, j, "alice")
		created := int64(1_000)
		current := connectedPluginSession(t, j, created)
		// Rotate every 29 days: each rotation moves the idle deadline until
		// the 90-day cap takes over.
		for _, day := range []int64{29, 58, 87} {
			current = mustRefresh(t, j, current.RefreshToken, created+day*testDayMs)
		}
		limit := created + 90*testDayMs
		if current.Session.ExpiresAtMs != limit {
			t.Fatalf("idle deadline at day 87 = %d, want the 90-day limit %d", current.Session.ExpiresAtMs, limit)
		}
		near := limit - testHourMs
		current = mustRefresh(t, j, current.RefreshToken, near)
		if current.AccessExpiresAtMs != limit || current.Session.ExpiresAtMs != limit {
			t.Fatalf("access/session expiry an hour before the limit = %d/%d, want both capped at %d",
				current.AccessExpiresAtMs, current.Session.ExpiresAtMs, limit)
		}
		if _, err := j.PluginCredentials().Authenticate(ctx, string(current.AccessToken), limit); !errors.Is(err, ErrInvalidPluginAccessToken) {
			t.Errorf("access at the absolute limit = %v, want refused", err)
		}
		if _, err := refreshAt(j, current.RefreshToken, newRequestID(t), limit); !errors.Is(err, ErrInvalidPluginRefresh) {
			t.Errorf("refresh at the absolute limit = %v, want refused", err)
		}
	})
}

func TestRefreshRechecksCurrentAccountDeviceAndSession(t *testing.T) {
	for name, change := range map[string]string{
		"disabled account":   `UPDATE users SET status = 'disabled' WHERE user_id = 'alice'`,
		"unverified account": `UPDATE users SET email_verified_at_ms = NULL WHERE user_id = 'alice'`,
		"revoked device":     `UPDATE plugin_devices SET revoked_at_ms = 1500 WHERE user_id = 'alice'`,
		"revoked session":    `UPDATE plugin_sessions SET revoked_at_ms = 1500`,
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			verifiedPluginAccount(t, j, "alice")
			issued := connectedPluginSession(t, j, 1_000)
			if _, err := j.db.Exec(change); err != nil {
				t.Fatal(err)
			}
			if _, err := refreshAt(j, issued.RefreshToken, newRequestID(t), 2_000); !errors.Is(err, ErrInvalidPluginRefresh) {
				t.Fatalf("Refresh = %v, want ErrInvalidPluginRefresh", err)
			}
			if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE consumed_at_ms IS NOT NULL`); n != 0 {
				t.Errorf("an ineligible refresh consumed its credential")
			}
			if n := refreshRows(t, j, `SELECT count(*) FROM plugin_access_tokens`); n != 1 {
				t.Errorf("access digests = %d, want only the original", n)
			}
		})
	}
}

func TestLogoutAndDeviceRevocationEndTheRefreshFamily(t *testing.T) {
	ctx := context.Background()
	t.Run("logout", func(t *testing.T) {
		j := newTestJournal(t)
		verifiedPluginAccount(t, j, "alice")
		issued := connectedPluginSession(t, j, 1_000)
		if err := j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "alice", SessionID: issued.Session.ID, NowMs: 1_500}); err != nil {
			t.Fatal(err)
		}
		if _, err := refreshAt(j, issued.RefreshToken, newRequestID(t), 2_000); !errors.Is(err, ErrInvalidPluginRefresh) {
			t.Fatalf("refresh after logout = %v", err)
		}
	})
	t.Run("device revocation", func(t *testing.T) {
		j := newTestJournal(t)
		u := newTestAccount(t, j, "alice")
		markVerifiedActive(t, j, "alice")
		issued := connectedPluginSession(t, j, 1_000)
		if err := u.PluginDevices().Revoke(ctx, issued.Session.DeviceID, 1_500); err != nil {
			t.Fatal(err)
		}
		if _, err := refreshAt(j, issued.RefreshToken, newRequestID(t), 2_000); !errors.Is(err, ErrInvalidPluginRefresh) {
			t.Fatalf("refresh after device revocation = %v", err)
		}
	})
}

func TestConcurrentRefreshesLeaveAtMostOneSuccessor(t *testing.T) {
	ctx := context.Background()
	const racers = 8
	run := func(t *testing.T, sameID bool) (wins int, j *Journal, issued IssuedPluginSession) {
		j = newTestJournal(t)
		verifiedPluginAccount(t, j, "alice")
		issued = connectedPluginSession(t, j, 1_000)
		shared := newRequestID(t)
		start := make(chan struct{})
		results := make(chan error, racers)
		var wg sync.WaitGroup
		for i := 0; i < racers; i++ {
			other, err := Open(j.JournalPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { other.Close() })
			id := shared
			if !sameID {
				id = newRequestID(t)
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := other.PluginCredentials().Refresh(ctx, RefreshPluginSession{
					RefreshToken: string(issued.RefreshToken), RequestID: id, ClientID: PluginClientID, NowMs: 2_000, Keys: testRecoveryKeys})
				results <- err
			}()
		}
		close(start)
		wg.Wait()
		close(results)
		for err := range results {
			switch {
			case err == nil:
				wins++
			case !errors.Is(err, ErrInvalidPluginRefresh):
				t.Fatalf("racer error = %v", err)
			}
		}
		return wins, j, issued
	}

	t.Run("different request ids", func(t *testing.T) {
		wins, j, issued := run(t, false)
		if wins != 1 {
			t.Fatalf("successful rotations = %d, want exactly 1", wins)
		}
		if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE consumed_at_ms IS NULL`); n > 1 {
			t.Fatalf("live successors = %d", n)
		}
		// Every loser presented the consumed credential with another ID.
		if _, revokedAt, reason := sessionState(t, j, issued.Session.ID); !revokedAt.Valid || reason.String != RevokeReasonRefreshReuse {
			t.Fatalf("family after racing reuse = %v/%v, want revoked for refresh_reuse", revokedAt, reason)
		}
	})
	t.Run("same request id", func(t *testing.T) {
		// One racer rotates; every other one recovers its result.
		wins, j, issued := run(t, true)
		if wins != racers {
			t.Fatalf("successful answers = %d, want all %d: one rotation and its recoveries", wins, racers)
		}
		if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE consumed_at_ms IS NULL`); n != 1 {
			t.Fatalf("live successors = %d, want 1", n)
		}
		if _, revokedAt, _ := sessionState(t, j, issued.Session.ID); revokedAt.Valid {
			t.Fatal("racing repeats of one request revoked the family")
		}
		if n := refreshRows(t, j, `SELECT count(*) FROM plugin_access_tokens`); n != 2 {
			t.Fatalf("access digests = %d, want the original and one", n)
		}
	})
}

func TestConcurrentRefreshAndRevocationCannotUndoTheRevocation(t *testing.T) {
	ctx := context.Background()
	for round := 0; round < 10; round++ {
		j := newTestJournal(t)
		verifiedPluginAccount(t, j, "alice")
		issued := connectedPluginSession(t, j, 1_000)
		other, err := Open(j.JournalPath)
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var refreshed IssuedPluginSession
		var refreshErr, revokeErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			refreshed, refreshErr = other.PluginCredentials().Refresh(ctx, RefreshPluginSession{
				RefreshToken: string(issued.RefreshToken), RequestID: newRequestID(t), ClientID: PluginClientID, NowMs: 2_000, Keys: testRecoveryKeys})
		}()
		go func() {
			defer wg.Done()
			<-start
			revokeErr = j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "alice", SessionID: issued.Session.ID, NowMs: 2_000})
		}()
		close(start)
		wg.Wait()
		other.Close()
		if revokeErr != nil {
			t.Fatalf("Revoke: %v", revokeErr)
		}
		if refreshErr != nil && !errors.Is(refreshErr, ErrInvalidPluginRefresh) {
			t.Fatalf("Refresh: %v", refreshErr)
		}
		for _, token := range []auth.PluginAccessToken{issued.AccessToken, refreshed.AccessToken} {
			if token == "" {
				continue
			}
			if _, err := j.PluginCredentials().Authenticate(ctx, string(token), 2_001); !errors.Is(err, ErrInvalidPluginAccessToken) {
				t.Fatalf("round %d: access credential survived a concurrent revocation: %v", round, err)
			}
		}
		if refreshed.RefreshToken != "" {
			if _, err := refreshAt(j, refreshed.RefreshToken, newRequestID(t), 2_002); !errors.Is(err, ErrInvalidPluginRefresh) {
				t.Fatalf("round %d: successor survived a concurrent revocation: %v", round, err)
			}
		}
	}
}

func TestRefreshWriteFailuresRollBackBeforeSecretsAreReturned(t *testing.T) {
	for _, stage := range []string{"refresh_cleanup", "refresh_consume", "refresh_session", "refresh_access", "refresh_successor", "refresh_recovery", "refresh_event", "refresh_reuse"} {
		t.Run(stage, func(t *testing.T) {
			j := newTestJournal(t)
			verifiedPluginAccount(t, j, "alice")
			issued := connectedPluginSession(t, j, 1_000)
			presented := issued.RefreshToken
			if stage == "refresh_reuse" {
				mustRefresh(t, j, issued.RefreshToken, 1_500)
			}
			failure := errors.New("injected refresh failure")
			previous := pluginCredentialWriteHook
			pluginCredentialWriteHook = func(at string) error {
				if at == stage {
					return failure
				}
				return nil
			}
			got, err := refreshAt(j, presented, newRequestID(t), 2_000)
			pluginCredentialWriteHook = previous
			if !errors.Is(err, failure) || got.RefreshToken != "" || got.AccessToken != "" {
				t.Fatalf("Refresh = %+v, %v; want the injected failure and no credential", got.Session, err)
			}
			if _, revokedAt, _ := sessionState(t, j, issued.Session.ID); revokedAt.Valid {
				t.Fatal("a rolled-back refresh left the family revoked")
			}
			if stage != "refresh_reuse" {
				if n := refreshRows(t, j, `SELECT count(*) FROM plugin_access_tokens`); n != 1 {
					t.Errorf("access digests = %d after rollback, want 1", n)
				}
				mustRefresh(t, j, presented, 2_001)
			}
		})
	}
}

// assertNoPlaintextInJournal sweeps every column of every table for each
// secret.
func assertNoPlaintextInJournal(t *testing.T, j *Journal, secrets ...string) {
	t.Helper()
	tables, err := j.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	tables.Close()
	for _, table := range names {
		columns, err := j.db.Query(`SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		var cols []string
		for columns.Next() {
			var col string
			if err := columns.Scan(&col); err != nil {
				t.Fatal(err)
			}
			cols = append(cols, col)
		}
		columns.Close()
		for _, col := range cols {
			rows, err := j.db.Query(`SELECT quote("` + col + `") FROM "` + table + `"`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var stored sql.NullString
				if err := rows.Scan(&stored); err != nil {
					t.Fatal(err)
				}
				for _, secret := range secrets {
					if secret != "" && len(stored.String) >= len(secret) && containsString(stored.String, secret) {
						t.Errorf("plaintext credential found in %s.%s", table, col)
					}
				}
			}
			rows.Close()
		}
	}
}

func containsString(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
