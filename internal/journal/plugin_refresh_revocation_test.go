package journal

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// otherRefreshFamily gives userID a second live family on its own Linked
// device, with a refresh credential, without walking the approval chain.
func otherRefreshFamily(t *testing.T, j *Journal, userID auth.UserID, deviceID string) IssuedPluginSession {
	t.Helper()
	seedDevice(t, j, string(userID), deviceID)
	issued := issuePluginSessionForDevice(t, j, userID, deviceID, 1_200, 30*testDayMs)
	refresh, err := auth.NewPluginRefreshToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.db.Exec(`INSERT INTO plugin_refresh_tokens
		(token_hash, user_id, session_id, created_at_ms) VALUES (?, ?, ?, ?)`,
		string(refresh.Hash()), string(userID), issued.Session.ID, 1_200); err != nil {
		t.Fatal(err)
	}
	issued.RefreshToken = refresh
	return issued
}

func revokeByRefresh(j *Journal, token auth.PluginRefreshToken, nowMs int64) error {
	return j.PluginCredentials().RevokeByRefresh(context.Background(), RevokePluginRefreshFamily{
		RefreshToken: string(token), ClientID: PluginClientID, NowMs: nowMs})
}

func assertFamilyEnded(t *testing.T, j *Journal, issued ...IssuedPluginSession) {
	t.Helper()
	for _, s := range issued {
		if s.AccessToken != "" {
			if _, err := j.PluginCredentials().Authenticate(context.Background(), string(s.AccessToken), 5_000); !errors.Is(err, ErrInvalidPluginAccessToken) {
				t.Errorf("access credential after family revocation = %v, want refused", err)
			}
		}
		if s.RefreshToken != "" {
			if _, err := refreshAt(j, s.RefreshToken, newRequestID(t), 5_000); !errors.Is(err, ErrInvalidPluginRefresh) {
				t.Errorf("refresh after family revocation = %v, want refused", err)
			}
		}
	}
}

func TestRevokeByRefreshEndsTheCurrentFamilyWithoutAccess(t *testing.T) {
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	first := connectedPluginSession(t, j, 1_000)
	second := mustRefresh(t, j, first.RefreshToken, 2_000)

	if err := revokeByRefresh(j, second.RefreshToken, 3_000); err != nil {
		t.Fatalf("RevokeByRefresh: %v", err)
	}
	_, revokedAt, reason := sessionState(t, j, first.Session.ID)
	if !revokedAt.Valid || revokedAt.Int64 != 3_000 || reason.String != RevokeReasonRefreshLogout {
		t.Fatalf("family = revoked %v reason %v, want revoked at 3000 for %s", revokedAt, reason, RevokeReasonRefreshLogout)
	}
	// Every access credential the family issued, the earlier one included.
	assertFamilyEnded(t, j, first, second)
	if n := countEventsOfType(t, j, EventTypePluginSessionRevoked); n != 1 {
		t.Errorf("revocation events = %d, want 1", n)
	}
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_recoveries WHERE session_id = ?`, first.Session.ID); n != 0 {
		t.Errorf("recovery results of the ended family = %d, want none", n)
	}
	// The Linked device stays: the next Connect may offer it again.
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_devices WHERE device_id = ? AND revoked_at_ms IS NULL`, first.Session.DeviceID); n != 1 {
		t.Errorf("Linked device revoked by logout")
	}
	assertNoPlaintextInJournal(t, j, string(first.RefreshToken), string(second.RefreshToken))
}

func TestRevokeByRefreshAcceptsAConsumedPredecessorOfAnInterruptedRefresh(t *testing.T) {
	j := newTestJournal(t)
	// The Plugin never received `lost`: it holds only the consumed credential.
	first, requestID, lost := interruptedRefresh(t, j, 2_000)

	if err := revokeByRefresh(j, first.RefreshToken, 3_000); err != nil {
		t.Fatalf("RevokeByRefresh: %v", err)
	}
	if _, revokedAt, _ := sessionState(t, j, first.Session.ID); !revokedAt.Valid {
		t.Fatal("a recognized predecessor did not revoke its family")
	}
	assertFamilyEnded(t, j, first, lost)
	// The interrupted operation cannot be recovered after logout.
	if _, err := refreshAt(j, first.RefreshToken, requestID, 3_001); !errors.Is(err, ErrInvalidPluginRefresh) {
		t.Errorf("recovery after logout = %v, want refused", err)
	}
}

func TestRevokeByRefreshIsUniformAndCannotReachAnotherFamily(t *testing.T) {
	j := newTestJournal(t)
	verifiedPluginAccount(t, j, "alice")
	verifiedPluginAccount(t, j, "bob")
	mine := connectedPluginSession(t, j, 1_000)
	sibling := otherRefreshFamily(t, j, "alice", "device-sibling")
	foreign := otherRefreshFamily(t, j, "bob", "device-bob")
	unknown, err := auth.NewPluginRefreshToken()
	if err != nil {
		t.Fatal(err)
	}

	for name, req := range map[string]RevokePluginRefreshFamily{
		"unknown credential":   {RefreshToken: string(unknown), ClientID: PluginClientID, NowMs: 2_000},
		"malformed credential": {RefreshToken: "not-a-credential", ClientID: PluginClientID, NowMs: 2_000},
		"empty credential":     {RefreshToken: "", ClientID: PluginClientID, NowMs: 2_000},
		"access credential":    {RefreshToken: string(mine.AccessToken), ClientID: PluginClientID, NowMs: 2_000},
		"another client":       {RefreshToken: string(mine.RefreshToken), ClientID: "someone-else", NowMs: 2_000},
	} {
		if err := j.PluginCredentials().RevokeByRefresh(context.Background(), req); err != nil {
			t.Errorf("%s = %v, want the same nil as a revocation", name, err)
		}
	}
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_sessions WHERE revoked_at_ms IS NOT NULL`); n != 0 {
		t.Fatalf("revoked families = %d after unrecognized credentials, want none", n)
	}

	if err := revokeByRefresh(j, mine.RefreshToken, 2_000); err != nil {
		t.Fatal(err)
	}
	for name, other := range map[string]IssuedPluginSession{"sibling": sibling, "foreign": foreign} {
		if _, err := j.PluginCredentials().Authenticate(context.Background(), string(other.AccessToken), 2_001); err != nil {
			t.Errorf("%s family's access after revoking another = %v, want usable", name, err)
		}
		if _, revokedAt, _ := sessionState(t, j, other.Session.ID); revokedAt.Valid {
			t.Errorf("%s family revoked by another family's credential", name)
		}
	}

	// Repeating the logout is answered the same and records nothing more.
	if err := revokeByRefresh(j, mine.RefreshToken, 2_500); err != nil {
		t.Fatal(err)
	}
	if _, revokedAt, _ := sessionState(t, j, mine.Session.ID); revokedAt.Int64 != 2_000 {
		t.Errorf("repeat moved the revocation time to %d", revokedAt.Int64)
	}
	if n := countEventsOfType(t, j, EventTypePluginSessionRevoked); n != 1 {
		t.Errorf("revocation events = %d, want 1", n)
	}
}

func TestRevokeByRefreshEndsFamiliesThatCanNoLongerRefresh(t *testing.T) {
	// An expired session, a revoked device and an inactive Account all refuse
	// refresh; logout still revokes the family rather than reveal which applies.
	ctx := context.Background()
	j := newTestJournal(t)
	u := newTestAccount(t, j, "alice")
	markVerifiedActive(t, j, "alice")
	issued := connectedPluginSession(t, j, 1_000)
	if err := u.PluginDevices().Revoke(ctx, issued.Session.DeviceID, 1_500); err != nil {
		t.Fatal(err)
	}
	if err := revokeByRefresh(j, issued.RefreshToken, 2_000); err != nil {
		t.Fatalf("RevokeByRefresh of a revoked device's family = %v, want nil", err)
	}
	if err := revokeByRefresh(j, issued.RefreshToken, issued.Session.ExpiresAtMs+1); err != nil {
		t.Fatalf("RevokeByRefresh after expiry = %v, want nil", err)
	}
}

func TestConcurrentRefreshAndRefreshLogoutNeverLeaveALiveFamily(t *testing.T) {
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
			// The logout holds the same credential the refresh may consume.
			revokeErr = revokeByRefresh(j, issued.RefreshToken, 2_000)
		}()
		close(start)
		wg.Wait()
		other.Close()
		if revokeErr != nil {
			t.Fatalf("RevokeByRefresh: %v", revokeErr)
		}
		if refreshErr != nil && !errors.Is(refreshErr, ErrInvalidPluginRefresh) {
			t.Fatalf("Refresh: %v", refreshErr)
		}
		if _, revokedAt, _ := sessionState(t, j, issued.Session.ID); !revokedAt.Valid {
			t.Fatalf("round %d: family survived a logout racing its refresh", round)
		}
		assertFamilyEnded(t, j, issued, refreshed)
	}
}

func TestRevokeByRefreshWriteFailuresRollBack(t *testing.T) {
	failure := errors.New("injected write failure")
	previous := pluginCredentialWriteHook
	t.Cleanup(func() { pluginCredentialWriteHook = previous })
	for _, stage := range []string{"session", "refresh_logout_recoveries"} {
		t.Run(stage, func(t *testing.T) {
			j := newTestJournal(t)
			verifiedPluginAccount(t, j, "alice")
			issued := connectedPluginSession(t, j, 1_000)
			pluginCredentialWriteHook = func(s string) error {
				if s == stage {
					return failure
				}
				return nil
			}
			err := revokeByRefresh(j, issued.RefreshToken, 2_000)
			pluginCredentialWriteHook = previous
			if !errors.Is(err, failure) {
				t.Fatalf("RevokeByRefresh = %v, want the injected failure", err)
			}
			if _, revokedAt, _ := sessionState(t, j, issued.Session.ID); revokedAt.Valid {
				t.Fatal("a failed logout committed its revocation")
			}
			if n := countEventsOfType(t, j, EventTypePluginSessionRevoked); n != 0 {
				t.Errorf("failed logout left %d events", n)
			}
		})
	}
}
