package journal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

// plugin_recovery_test.go covers recovery: a retry of a committed refresh
// with its original request ID recovers the same credential pair inside the
// 24-hour window, and every other retry either revokes the family or is a
// retryable service failure that changes nothing.

func mustRecoveryKey(t *testing.T, version uint32, fill byte) auth.RecoveryKey {
	t.Helper()
	key, err := auth.NewRecoveryKey(version, bytes.Repeat([]byte{fill}, auth.RecoveryKeyBytes))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func refreshWithKeys(j *Journal, keys auth.RecoveryKeys, token auth.PluginRefreshToken, requestID string, nowMs int64) (IssuedPluginSession, error) {
	return j.PluginCredentials().Refresh(context.Background(), RefreshPluginSession{
		RefreshToken: string(token), RequestID: requestID, ClientID: PluginClientID, NowMs: nowMs, Keys: keys,
	})
}

func assertSamePair(t *testing.T, got, want IssuedPluginSession) {
	t.Helper()
	if got.AccessToken != want.AccessToken || got.RefreshToken != want.RefreshToken {
		t.Fatal("recovery returned a different credential pair")
	}
}

func lastRefreshEvent(t *testing.T, j *Journal) string {
	t.Helper()
	var outcome string
	if err := j.db.QueryRow(`SELECT outcome FROM security_events WHERE event_type = ? ORDER BY occurred_at_ms DESC, rowid DESC LIMIT 1`,
		EventTypePluginTokenRefresh).Scan(&outcome); err != nil {
		t.Fatalf("read last refresh event: %v", err)
	}
	return outcome
}

// interruptedRefresh connects alice at 1_000 and commits one rotation at
// rotatedAt whose answer the Plugin "never received".
func interruptedRefresh(t *testing.T, j *Journal, rotatedAt int64) (first IssuedPluginSession, requestID string, lost IssuedPluginSession) {
	t.Helper()
	verifiedPluginAccount(t, j, "alice")
	first = connectedPluginSession(t, j, 1_000)
	requestID = newRequestID(t)
	lost, err := refreshAt(j, first.RefreshToken, requestID, rotatedAt)
	if err != nil {
		t.Fatalf("rotation: %v", err)
	}
	return first, requestID, lost
}

func TestRetryOfACommittedRefreshRecoversTheSamePair(t *testing.T) {
	ctx := context.Background()
	j := newTestJournal(t)
	first, id, lost := interruptedRefresh(t, j, 2_000)
	accessBefore := refreshRows(t, j, `SELECT count(*) FROM plugin_access_tokens`)
	refreshBefore := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens`)
	expiresBefore, _, _ := sessionState(t, j, first.Session.ID)

	// The server restarts in between: a fresh handle on the same file.
	restarted, err := Open(j.JournalPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restarted.Close() })
	at := 2_000 + testHourMs/2
	recovered, err := refreshAt(restarted, first.RefreshToken, id, at)
	if err != nil {
		t.Fatalf("recovery: %v", err)
	}
	assertSamePair(t, recovered, lost)
	if !recovered.Recovered {
		t.Error("recovery was not reported as one")
	}
	if recovered.AccessExpiresAtMs != lost.AccessExpiresAtMs || recovered.Session.ExpiresAtMs != expiresBefore {
		t.Errorf("recovery moved a deadline: access %d -> %d, session %d -> %d",
			lost.AccessExpiresAtMs, recovered.AccessExpiresAtMs, expiresBefore, recovered.Session.ExpiresAtMs)
	}
	if recovered.Session.ID != first.Session.ID || recovered.Session.UserID != "alice" || recovered.Session.DeviceID != first.Session.DeviceID {
		t.Errorf("recovery changed the family: %+v", recovered.Session)
	}
	if got := refreshRows(t, j, `SELECT count(*) FROM plugin_access_tokens`); got != accessBefore {
		t.Errorf("access digests = %d after recovery, want %d: recovery mints nothing", got, accessBefore)
	}
	if got := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens`); got != refreshBefore {
		t.Errorf("refresh digests = %d after recovery, want %d: recovery creates no branch", got, refreshBefore)
	}
	if expires, revoked, _ := sessionState(t, j, first.Session.ID); expires != expiresBefore || revoked.Valid {
		t.Errorf("session after recovery = expires %d revoked %v, want unchanged", expires, revoked)
	}
	if outcome := lastRefreshEvent(t, j); outcome != "recovered" {
		t.Errorf("last refresh event = %q, want recovered", outcome)
	}

	// Recovery repeats until the successor is used, and the successor works.
	again, err := refreshAt(j, first.RefreshToken, id, at+1)
	if err != nil {
		t.Fatalf("second recovery: %v", err)
	}
	assertSamePair(t, again, lost)
	if _, err := j.PluginCredentials().Authenticate(ctx, string(recovered.AccessToken), at+2); err != nil {
		t.Errorf("recovered access credential = %v, want usable", err)
	}
	mustRefresh(t, j, recovered.RefreshToken, at+3)
	assertNoPlaintextInJournal(t, j, string(lost.AccessToken), string(lost.RefreshToken), string(first.RefreshToken), id)
}

func TestRecoveryAfterTheAccessCredentialExpiredAdvertisesNoAccess(t *testing.T) {
	j := newTestJournal(t)
	first, id, lost := interruptedRefresh(t, j, 2_000)

	// One second before expiry the remaining whole second is still advertised.
	nearly, err := refreshAt(j, first.RefreshToken, id, lost.AccessExpiresAtMs-1_000)
	if err != nil || nearly.AccessToken != lost.AccessToken {
		t.Fatalf("recovery one second before access expiry = %v, want the access credential", err)
	}
	for _, at := range []int64{lost.AccessExpiresAtMs - 999, lost.AccessExpiresAtMs, 2_000 + 20*testHourMs} {
		recovered, err := refreshAt(j, first.RefreshToken, id, at)
		if err != nil {
			t.Fatalf("recovery at %d: %v", at, err)
		}
		if recovered.AccessToken != "" || recovered.AccessExpiresAtMs != 0 {
			t.Fatalf("recovery at %d advertised an access credential with under a second left", at)
		}
		if recovered.RefreshToken != lost.RefreshToken || !recovered.Recovered {
			t.Fatalf("recovery at %d did not return the same successor", at)
		}
	}
	// The Plugin persists the successor and rotates again for new access.
	next := mustRefresh(t, j, lost.RefreshToken, 2_000+21*testHourMs)
	if next.AccessToken == "" || next.AccessToken == lost.AccessToken {
		t.Fatal("rotation after an access-less recovery returned no fresh access credential")
	}
}

func TestRecoveryEndsAtTheWindowEvenBeforeCleanup(t *testing.T) {
	for name, cleaned := range map[string]bool{"row still stored": false, "row already cleaned up": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			j := newTestJournal(t)
			first, id, lost := interruptedRefresh(t, j, 2_000)
			if _, err := refreshAt(j, first.RefreshToken, id, 2_000+pluginRefreshRecoveryTTL-1); err != nil {
				t.Fatalf("recovery one millisecond inside the window: %v", err)
			}
			if cleaned {
				if _, err := j.db.Exec(`DELETE FROM plugin_refresh_recoveries`); err != nil {
					t.Fatal(err)
				}
			} else if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_recoveries`); n != 1 {
				t.Fatalf("recovery rows = %d, want the expired row still stored", n)
			}
			at := 2_000 + pluginRefreshRecoveryTTL
			if _, err := refreshAt(j, first.RefreshToken, id, at); !errors.Is(err, ErrInvalidPluginRefresh) {
				t.Fatalf("recovery at the window = %v, want ErrInvalidPluginRefresh", err)
			}
			_, revoked, reason := sessionState(t, j, first.Session.ID)
			if !revoked.Valid || reason.String != RevokeReasonRefreshStaleRecovery {
				t.Fatalf("family after a stale retry = %v/%v, want revoked for %s", revoked, reason, RevokeReasonRefreshStaleRecovery)
			}
			if _, err := j.PluginCredentials().Authenticate(ctx, string(lost.AccessToken), at+1); !errors.Is(err, ErrInvalidPluginAccessToken) {
				t.Errorf("successor access after a stale retry = %v, want refused", err)
			}
			if _, err := refreshAt(j, lost.RefreshToken, newRequestID(t), at+1); !errors.Is(err, ErrInvalidPluginRefresh) {
				t.Errorf("successor refresh after a stale retry = %v, want refused", err)
			}
		})
	}
}

func TestRecoveryAfterTheSuccessorWasUsedRevokesTheFamily(t *testing.T) {
	j := newTestJournal(t)
	first, id, lost := interruptedRefresh(t, j, 2_000)
	third := mustRefresh(t, j, lost.RefreshToken, 3_000)
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_recoveries WHERE successor_hash = ?`, string(lost.RefreshToken.Hash())); n != 0 {
		t.Errorf("recovery rows for a consumed successor = %d, want removed with the consumption", n)
	}
	if _, err := refreshAt(j, first.RefreshToken, id, 3_001); !errors.Is(err, ErrInvalidPluginRefresh) {
		t.Fatalf("recovery after successor use = %v, want ErrInvalidPluginRefresh", err)
	}
	if _, revoked, reason := sessionState(t, j, first.Session.ID); !revoked.Valid || reason.String != RevokeReasonRefreshStaleRecovery {
		t.Fatalf("family = %v/%v, want revoked for %s", revoked, reason, RevokeReasonRefreshStaleRecovery)
	}
	if _, err := refreshAt(j, third.RefreshToken, newRequestID(t), 3_002); !errors.Is(err, ErrInvalidPluginRefresh) {
		t.Fatal("the newest successor survived a stale retry")
	}
	if outcome := lastRefreshEvent(t, j); outcome != "stale_recovery_revoked" {
		t.Errorf("last refresh event = %q, want stale_recovery_revoked", outcome)
	}
}

func TestRecoveryNeverRevivesAnEndedOrIneligibleFamily(t *testing.T) {
	for name, change := range map[string]string{
		"logged out":       `UPDATE plugin_sessions SET revoked_at_ms = 2500`,
		"revoked device":   `UPDATE plugin_devices SET revoked_at_ms = 2500 WHERE user_id = 'alice'`,
		"disabled account": `UPDATE users SET status = 'disabled' WHERE user_id = 'alice'`,
		"pending account":  `UPDATE users SET status = 'pending', email_verified_at_ms = NULL WHERE user_id = 'alice'`,
		"idle deadline":    `UPDATE plugin_sessions SET expires_at_ms = 2500`,
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			first, id, _ := interruptedRefresh(t, j, 2_000)
			_, revokedBefore, reasonBefore := sessionState(t, j, first.Session.ID)
			if _, err := j.db.Exec(change); err != nil {
				t.Fatal(err)
			}
			_, revokedMid, reasonMid := sessionState(t, j, first.Session.ID)
			got, err := refreshAt(j, first.RefreshToken, id, 3_000)
			if !errors.Is(err, ErrInvalidPluginRefresh) || got.AccessToken != "" || got.RefreshToken != "" {
				t.Fatalf("recovery = %v, want ErrInvalidPluginRefresh and nothing returned", err)
			}
			expires, revoked, reason := sessionState(t, j, first.Session.ID)
			if revokedMid.Valid && (revoked != revokedMid || reason != reasonMid) {
				t.Errorf("recovery rewrote an ended family's revocation: %v/%v -> %v/%v", revokedMid, reasonMid, revoked, reason)
			}
			if !revokedMid.Valid && revoked.Valid {
				t.Errorf("recovery revoked an ineligible family that may become eligible again (before %v/%v)", revokedBefore, reasonBefore)
			}
			if name == "idle deadline" && expires != 2_500 {
				t.Errorf("recovery moved the idle deadline to %d", expires)
			}
		})
	}
}

func TestRecoveryWithAnUnavailableKeyIsARetryableFailure(t *testing.T) {
	t.Run("recovery", func(t *testing.T) {
		j := newTestJournal(t)
		first, id, lost := interruptedRefresh(t, j, 2_000)
		for name, keys := range map[string]auth.RecoveryKeys{
			"no keyring":              nil,
			"version removed":         auth.StaticRecoveryKeys{mustRecoveryKey(t, 2, 0x52)},
			"version holds a new key": auth.StaticRecoveryKeys{mustRecoveryKey(t, 1, 0x99)},
		} {
			got, err := refreshWithKeys(j, keys, first.RefreshToken, id, 3_000)
			if !errors.Is(err, ErrPluginRefreshUnavailable) || errors.Is(err, ErrInvalidPluginRefresh) || got.RefreshToken != "" {
				t.Fatalf("%s: recovery = %v, want ErrPluginRefreshUnavailable", name, err)
			}
			if _, revoked, _ := sessionState(t, j, first.Session.ID); revoked.Valid {
				t.Fatalf("%s: an unavailable key revoked the family", name)
			}
		}
		// Once the key is back, the same successor is recovered.
		recovered, err := refreshAt(j, first.RefreshToken, id, 3_001)
		if err != nil {
			t.Fatal(err)
		}
		assertSamePair(t, recovered, lost)
	})
	t.Run("rotation", func(t *testing.T) {
		j := newTestJournal(t)
		verifiedPluginAccount(t, j, "alice")
		first := connectedPluginSession(t, j, 1_000)
		if _, err := refreshWithKeys(j, auth.StaticRecoveryKeys{}, first.RefreshToken, newRequestID(t), 2_000); !errors.Is(err, ErrPluginRefreshUnavailable) {
			t.Fatalf("rotation without a sealing key = %v, want ErrPluginRefreshUnavailable", err)
		}
		if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE consumed_at_ms IS NOT NULL`); n != 0 {
			t.Fatal("a rotation that could not seal its recovery consumed the credential")
		}
		mustRefresh(t, j, first.RefreshToken, 2_001)
	})
	t.Run("rotated keys still open retained versions", func(t *testing.T) {
		j := newTestJournal(t)
		first, id, lost := interruptedRefresh(t, j, 2_000)
		rotated := auth.StaticRecoveryKeys{testRecoveryKeys[0], mustRecoveryKey(t, 2, 0x52)}
		recovered, err := refreshWithKeys(j, rotated, first.RefreshToken, id, 3_000)
		if err != nil {
			t.Fatalf("recovery after rotation: %v", err)
		}
		assertSamePair(t, recovered, lost)
		next, err := refreshWithKeys(j, rotated, lost.RefreshToken, newRequestID(t), 3_001)
		if err != nil {
			t.Fatal(err)
		}
		var version int
		if err := j.db.QueryRow(`SELECT key_version FROM plugin_refresh_recoveries WHERE successor_hash = ?`,
			string(next.RefreshToken.Hash())).Scan(&version); err != nil || version != 2 {
			t.Fatalf("new result sealed with version %d (%v), want the newest, 2", version, err)
		}
	})
}

func TestTamperedRecoveryResultRevokesTheFamily(t *testing.T) {
	for name, tamper := range map[string]string{
		"zeroed":    `UPDATE plugin_refresh_recoveries SET ciphertext = zeroblob(length(ciphertext))`,
		"truncated": `UPDATE plugin_refresh_recoveries SET ciphertext = substr(ciphertext, 1, length(ciphertext) - 1)`,
		"extended":  `UPDATE plugin_refresh_recoveries SET ciphertext = ciphertext || x'00'`,
	} {
		t.Run(name, func(t *testing.T) {
			j := newTestJournal(t)
			first, id, lost := interruptedRefresh(t, j, 2_000)
			if _, err := j.db.Exec(tamper); err != nil {
				t.Fatal(err)
			}
			if _, err := refreshAt(j, first.RefreshToken, id, 3_000); !errors.Is(err, ErrInvalidPluginRefresh) {
				t.Fatalf("recovery of a tampered result = %v, want ErrInvalidPluginRefresh", err)
			}
			if _, revoked, reason := sessionState(t, j, first.Session.ID); !revoked.Valid || reason.String != RevokeReasonRefreshRecoveryInvalid {
				t.Fatalf("family = %v/%v, want revoked for %s", revoked, reason, RevokeReasonRefreshRecoveryInvalid)
			}
			if outcome := lastRefreshEvent(t, j); outcome != "recovery_invalid_revoked" {
				t.Errorf("last refresh event = %q, want recovery_invalid_revoked", outcome)
			}
			if _, err := refreshAt(j, lost.RefreshToken, newRequestID(t), 3_001); !errors.Is(err, ErrInvalidPluginRefresh) {
				t.Fatal("successor survived a tampered recovery")
			}
		})
	}
}

func TestRecoveryCleanupIsBoundedAndNeverRemovesAUsableResult(t *testing.T) {
	j := newTestJournal(t)
	first, id, lost := interruptedRefresh(t, j, 2_000)
	// Plant more expired results than one cleanup pass removes.
	planted := pluginRecoveryCleanupBatch + 5
	for i := 0; i < planted; i++ {
		consumed, successor := fmt.Sprintf("planted-c-%d", i), fmt.Sprintf("planted-s-%d", i)
		if _, err := j.db.Exec(`INSERT INTO plugin_refresh_tokens (token_hash, user_id, session_id, created_at_ms, consumed_at_ms, consumed_request_hash)
			VALUES (?, 'alice', ?, 1500, 1500, 'q'), (?, 'alice', ?, 1500, 1500, 'q')`, consumed, first.Session.ID, successor, first.Session.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := j.db.Exec(`INSERT INTO plugin_refresh_recoveries
			(consumed_hash, user_id, session_id, successor_hash, access_expires_at_ms, created_at_ms, expires_at_ms, key_version, key_check, ciphertext)
			SELECT ?, user_id, session_id, ?, access_expires_at_ms, 1500, 1501, key_version, key_check, ciphertext
			FROM plugin_refresh_recoveries WHERE consumed_hash = ?`, consumed, successor, string(first.RefreshToken.Hash())); err != nil {
			t.Fatal(err)
		}
	}
	recovered, err := refreshAt(j, first.RefreshToken, id, 2_600)
	if err != nil {
		t.Fatalf("recovery during cleanup: %v", err)
	}
	assertSamePair(t, recovered, lost)
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_recoveries WHERE consumed_hash LIKE 'planted-%'`); n != planted-pluginRecoveryCleanupBatch {
		t.Errorf("planted expired results after one pass = %d, want %d left", n, planted-pluginRecoveryCleanupBatch)
	}
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE token_hash LIKE 'planted-%'`); n != 2*planted {
		t.Error("cleanup removed consumed refresh digests")
	}
	if _, err := refreshAt(j, first.RefreshToken, id, 2_700); err != nil {
		t.Fatalf("a usable result was cleaned up: %v", err)
	}
}

func TestConsumedDigestsOutliveTheirRecoveryResults(t *testing.T) {
	j := newTestJournal(t)
	first, _, lost := interruptedRefresh(t, j, 2_000)
	third := mustRefresh(t, j, lost.RefreshToken, 3_000)
	late := 2_000 + pluginRefreshRecoveryTTL + testHourMs
	mustRefresh(t, j, third.RefreshToken, late)
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_recoveries WHERE session_id = ? AND expires_at_ms <= ?`, first.Session.ID, late); n != 0 {
		t.Errorf("expired or superseded results = %d, want removed", n)
	}
	if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE session_id = ? AND consumed_at_ms IS NOT NULL`, first.Session.ID); n != 3 {
		t.Fatalf("consumed digests = %d, want all 3 kept for the family's lifetime", n)
	}
	if _, err := refreshAt(j, first.RefreshToken, newRequestID(t), late+1); !errors.Is(err, ErrInvalidPluginRefresh) {
		t.Fatal("reuse past the recovery window was not refused")
	}
	if _, revoked, reason := sessionState(t, j, first.Session.ID); !revoked.Valid || reason.String != RevokeReasonRefreshReuse {
		t.Fatalf("family after reuse past the window = %v/%v, want refresh_reuse", revoked, reason)
	}
}

func TestRecoveryWriteFailuresRollBack(t *testing.T) {
	for _, stage := range []string{"refresh_recovery", "refresh_recovered", "refresh_stale"} {
		t.Run(stage, func(t *testing.T) {
			j := newTestJournal(t)
			verifiedPluginAccount(t, j, "alice")
			first := connectedPluginSession(t, j, 1_000)
			id := newRequestID(t)
			var lost IssuedPluginSession
			at := int64(2_000)
			if stage != "refresh_recovery" {
				var err error
				if lost, err = refreshAt(j, first.RefreshToken, id, 2_000); err != nil {
					t.Fatal(err)
				}
				at = 3_000
				if stage == "refresh_stale" {
					at = 2_000 + pluginRefreshRecoveryTTL
				}
			}
			failure := errors.New("injected recovery failure")
			previous := pluginCredentialWriteHook
			pluginCredentialWriteHook = func(s string) error {
				if s == stage {
					return failure
				}
				return nil
			}
			got, err := refreshAt(j, first.RefreshToken, id, at)
			pluginCredentialWriteHook = previous
			if !errors.Is(err, failure) || got.AccessToken != "" || got.RefreshToken != "" {
				t.Fatalf("Refresh = %v, want the injected failure and no credential", err)
			}
			if _, revoked, _ := sessionState(t, j, first.Session.ID); revoked.Valid {
				t.Fatal("a rolled-back refresh left the family revoked")
			}
			switch stage {
			case "refresh_recovery":
				if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_tokens WHERE consumed_at_ms IS NOT NULL`); n != 0 {
					t.Fatal("a rotation whose recovery result failed to save stayed consumed")
				}
				if n := refreshRows(t, j, `SELECT count(*) FROM plugin_refresh_recoveries`); n != 0 {
					t.Fatal("a rolled-back rotation left a recovery result")
				}
				// The retry with the same ID is now an ordinary first rotation.
				if _, err := refreshAt(j, first.RefreshToken, id, 2_001); err != nil {
					t.Fatalf("retry after rollback: %v", err)
				}
			case "refresh_recovered":
				recovered, err := refreshAt(j, first.RefreshToken, id, at+1)
				if err != nil {
					t.Fatal(err)
				}
				assertSamePair(t, recovered, lost)
			case "refresh_stale":
				if _, err := refreshAt(j, first.RefreshToken, id, at+1); !errors.Is(err, ErrInvalidPluginRefresh) {
					t.Fatal(err)
				}
				if _, revoked, _ := sessionState(t, j, first.Session.ID); !revoked.Valid {
					t.Fatal("the stale retry after a rolled-back one did not revoke")
				}
			}
		})
	}
}

func TestConcurrentRecoveriesAndRevocationNeverResurrectTheFamily(t *testing.T) {
	ctx := context.Background()
	for round := 0; round < 10; round++ {
		j := newTestJournal(t)
		first, id, _ := interruptedRefresh(t, j, 2_000)
		other, err := Open(j.JournalPath)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		var recovered IssuedPluginSession
		var recoverErr, revokeErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			recovered, recoverErr = refreshAt(other, first.RefreshToken, id, 3_000)
		}()
		go func() {
			defer wg.Done()
			<-start
			revokeErr = j.PluginCredentials().Revoke(ctx, RevokePluginSession{UserID: "alice", SessionID: first.Session.ID, NowMs: 3_000})
		}()
		close(start)
		wg.Wait()
		other.Close()
		if revokeErr != nil || (recoverErr != nil && !errors.Is(recoverErr, ErrInvalidPluginRefresh)) {
			t.Fatalf("round %d: revoke %v, recover %v", round, revokeErr, recoverErr)
		}
		if recovered.AccessToken != "" {
			if _, err := j.PluginCredentials().Authenticate(ctx, string(recovered.AccessToken), 3_001); !errors.Is(err, ErrInvalidPluginAccessToken) {
				t.Fatalf("round %d: a recovered credential outlived the revocation", round)
			}
		}
		if _, err := refreshAt(j, first.RefreshToken, id, 3_002); !errors.Is(err, ErrInvalidPluginRefresh) {
			t.Fatalf("round %d: recovery after revocation = %v", round, err)
		}
	}
}

func TestRecoveryRowCannotMixTwoSessionsOfOneAccount(t *testing.T) {
	j := newTestJournal(t)
	first, _, lost := interruptedRefresh(t, j, 2_000)
	other := connectedPluginSession(t, j, 3_000)
	otherLost := mustRefresh(t, j, other.RefreshToken, 4_000)
	if other.Session.ID == first.Session.ID {
		t.Fatal("expected a second session")
	}
	a, b := first.Session.ID, other.Session.ID
	consumedA, successorA := string(first.RefreshToken.Hash()), string(lost.RefreshToken.Hash())
	consumedB, successorB := string(other.RefreshToken.Hash()), string(otherLost.RefreshToken.Hash())
	reset := func(t *testing.T) {
		t.Helper()
		if _, err := j.db.Exec(`DELETE FROM plugin_refresh_recoveries`); err != nil {
			t.Fatal(err)
		}
	}

	for name, row := range map[string][3]string{
		"a successor of another session":           {a, consumedA, successorB},
		"a consumed credential of another session": {a, consumedB, successorA},
		"both credentials of another session":      {a, consumedB, successorB},
	} {
		t.Run(name, func(t *testing.T) {
			reset(t)
			if _, err := j.db.Exec(`INSERT INTO plugin_refresh_recoveries
				(consumed_hash, user_id, session_id, successor_hash, access_expires_at_ms, created_at_ms, expires_at_ms, key_version, key_check, ciphertext)
				VALUES (?, 'alice', ?, ?, 9999, 2000, 9999, 1, 'check', x'00')`, row[1], row[0], row[2]); err == nil {
				t.Fatal("journal stored a recovery row that names another session's credential")
			}
		})
	}

	reset(t)
	if _, err := j.db.Exec(`INSERT INTO plugin_refresh_recoveries
		(consumed_hash, user_id, session_id, successor_hash, access_expires_at_ms, created_at_ms, expires_at_ms, key_version, key_check, ciphertext)
		VALUES (?, 'alice', ?, ?, 9999, 2000, 9999, 1, 'check', x'00')`, consumedA, a, successorA); err != nil {
		t.Fatalf("same-session recovery row: %v", err)
	}
	if _, err := j.db.Exec(`UPDATE plugin_refresh_recoveries SET session_id = ? WHERE consumed_hash = ?`, b, consumedA); err == nil {
		t.Fatal("journal moved a recovery row to another session of the Account")
	}
}
