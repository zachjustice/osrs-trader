package e2e

// Recovery of an interrupted refresh (ADR 0012), driven against
// the compiled `flip web` binary. The test client plays a Plugin whose
// refresh committed on the server but whose answer was lost (the response
// never arrived, or RuneLite crashed before saving it): it kept the old
// refresh credential and the pending refresh_request_id, and retries with
// exactly those. internal/journal pins the transaction and its fault
// injection; this file proves the journey across server restarts under a
// controlled clock, the recovery key file a deployment manages, and the
// access-less answer once the recovered access credential has expired.

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// refreshWithID posts one refresh under requestID, as a Plugin resuming a
// saved pending operation does.
func refreshWithID(t *testing.T, proc *harness.WebProcess, refreshToken, requestID string) (int, string, http.Header) {
	t.Helper()
	status, body, header := exchangeToken(t, independentWebClient(t), proc.BaseURL, refreshTokenForm(refreshToken, requestID))
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("refresh Cache-Control = %q, want no-store", got)
	}
	return status, body, header
}

func mustRefreshWithID(t *testing.T, proc *harness.WebProcess, refreshToken, requestID string) tokenSuccessBody {
	t.Helper()
	status, body, _ := refreshWithID(t, proc, refreshToken, requestID)
	if status != http.StatusOK {
		t.Fatalf("refresh = %d: %s", status, body)
	}
	return strictTokenAnswer(t, body)
}

// strictTokenAnswer parses a token success body the way the Plugin does:
// token_type, scope and refresh_token always, and access_token and
// expires_in either both present (expires_in at least 1) or both absent.
func strictTokenAnswer(t *testing.T, body string) tokenSuccessBody {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &members); err != nil {
		t.Fatalf("token answer is not a JSON object: %s", body)
	}
	allowed := map[string]bool{"access_token": true, "token_type": true, "expires_in": true, "scope": true, "refresh_token": true}
	for name := range members {
		if !allowed[name] {
			t.Fatalf("token answer has unexpected member %q: %s", name, body)
		}
	}
	var answer tokenSuccessBody
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatal(err)
	}
	_, hasAccess := members["access_token"]
	_, hasExpiry := members["expires_in"]
	if answer.TokenType != "Bearer" || answer.Scope == "" || answer.RefreshToken == "" ||
		hasAccess != hasExpiry || (hasAccess && (answer.AccessToken == "" || answer.ExpiresIn < 1)) {
		t.Fatalf("token answer is not a usable shape: %s", body)
	}
	return answer
}

// TestWebPluginRecoversALostRefreshAcrossServerRestarts is the end-to-end
// demonstration: the response to a committed refresh is lost, both the
// server and the Plugin restart, and the retry with the saved request ID
// recovers the same successor without the Browser -- inside the access
// lifetime with the same access credential, after it without one, and never
// once the 24-hour window has ended.
func TestWebPluginRecoversALostRefreshAcrossServerRestarts(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	clock := harness.NewMutableClock(t, w, 0)
	env := map[string]string{"FLIP_NOW": clock.EnvValue()}
	proc := w.StartWeb(t, env)

	connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	_, me := meAsPluginE2E(t, proc, connected.AccessToken)
	device := pluginDeviceIDFromMe(t, me)
	pending := newE2ERefreshRequestID(t)
	// The server commits this rotation; the Plugin never sees the answer.
	lost := mustRefreshWithID(t, proc, connected.RefreshToken, pending)
	accessRows := journalCount(t, w, `SELECT count(*) FROM plugin_access_tokens`)
	refreshRows := journalCount(t, w, `SELECT count(*) FROM plugin_refresh_tokens`)

	proc.Stop()
	clock.Set(t, 30*60)
	proc = w.StartWeb(t, env)
	recovered := mustRefreshWithID(t, proc, connected.RefreshToken, pending)
	if recovered.AccessToken != lost.AccessToken || recovered.RefreshToken != lost.RefreshToken || recovered.Scope != lost.Scope {
		t.Fatal("the retry after a server restart did not recover the same pair")
	}
	if recovered.ExpiresIn != 30*60 {
		t.Errorf("recovered expires_in = %d, want the remaining 30 minutes: recovery never extends access", recovered.ExpiresIn)
	}
	status, me := meAsPluginE2E(t, proc, recovered.AccessToken)
	if status != http.StatusOK || pluginDeviceIDFromMe(t, me) != device {
		t.Fatalf("GET /api/me with the recovered credential = %d: %s", status, me)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_access_tokens`); n != accessRows {
		t.Errorf("access digests = %d after recovery, want %d: recovery mints nothing", n, accessRows)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_refresh_tokens`); n != refreshRows {
		t.Errorf("refresh digests = %d after recovery, want %d: recovery creates no branch", n, refreshRows)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM security_events WHERE event_type = 'plugin.token_refresh' AND outcome = 'recovered'`); n != 1 {
		t.Errorf("recovery events = %d, want 1", n)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	assertJournalHasNoPlaintext(t, db, lost.AccessToken, lost.RefreshToken, connected.RefreshToken, pending)
	db.Close()

	// Past the one-hour access lifetime the answer carries the refresh
	// credential alone; the Plugin rotates it again before /api/me.
	proc.Stop()
	clock.Set(t, 2*60*60)
	proc = w.StartWeb(t, env)
	status, body, _ := refreshWithID(t, proc, connected.RefreshToken, pending)
	if status != http.StatusOK {
		t.Fatalf("retry after access expiry = %d: %s", status, body)
	}
	accessLess := strictTokenAnswer(t, body)
	if accessLess.AccessToken != "" || strings.Contains(body, "expires_in") || accessLess.RefreshToken != lost.RefreshToken {
		t.Fatalf("retry after access expiry = %s, want the same refresh credential and no access credential", body)
	}
	if status, _ := meAsPluginE2E(t, proc, lost.AccessToken); status != http.StatusUnauthorized {
		t.Errorf("the expired recovered access credential authenticates: %d", status)
	}
	next := mustRefreshPlugin(t, proc, accessLess.RefreshToken)
	if status, me := meAsPluginE2E(t, proc, next.AccessToken); status != http.StatusOK || pluginDeviceIDFromMe(t, me) != device {
		t.Fatalf("GET /api/me after rotating the recovered credential = %d: %s", status, me)
	}

	// Once the successor is used, the old operation can never be recovered:
	// replaying it now revokes the family.
	status, body, _ = refreshWithID(t, proc, connected.RefreshToken, pending)
	assertInvalidGrant(t, status, body)
	if status, _ := meAsPluginE2E(t, proc, next.AccessToken); status != http.StatusUnauthorized {
		t.Errorf("access after a stale retry = %d, want 401", status)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE revoke_reason = 'refresh_stale_recovery'`); n != 1 {
		t.Errorf("stale-recovery revocations = %d, want 1", n)
	}
}

// TestWebPluginRecoveryEndsAfterTwentyFourHours pins the window at its
// boundary across a restart: one second before, the same pair; at 24 hours,
// invalid_grant and a revoked family, though the ordinary 30-day idle window
// is far from over.
func TestWebPluginRecoveryEndsAfterTwentyFourHours(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	clock := harness.NewMutableClock(t, w, 0)
	env := map[string]string{"FLIP_NOW": clock.EnvValue()}
	proc := w.StartWeb(t, env)
	connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	pending := newE2ERefreshRequestID(t)
	lost := mustRefreshWithID(t, proc, connected.RefreshToken, pending)

	proc.Stop()
	clock.Set(t, refreshTestDaySeconds-1)
	proc = w.StartWeb(t, env)
	if got := mustRefreshWithID(t, proc, connected.RefreshToken, pending); got.RefreshToken != lost.RefreshToken || got.AccessToken != "" {
		t.Fatal("recovery one second before the window ended did not return the same successor alone")
	}
	clock.Set(t, refreshTestDaySeconds)
	status, body, _ := refreshWithID(t, proc, connected.RefreshToken, pending)
	assertInvalidGrant(t, status, body)
	status, body = refreshPlugin(t, proc, lost.RefreshToken)
	assertInvalidGrant(t, status, body)
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE revoke_reason = 'refresh_stale_recovery'`); n != 1 {
		t.Errorf("stale-recovery revocations = %d, want 1", n)
	}
	// A new Connect is what the Plugin's Reconnect does next.
	reconnected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	if status, _ := meAsPluginE2E(t, proc, reconnected.AccessToken); status != http.StatusOK {
		t.Fatalf("GET /api/me after Reconnect = %d", status)
	}
}

// TestWebPluginRecoveryKeyLifecycle drives the deployment's key file under a
// running server: an unavailable key is a retryable 503 that changes
// nothing, a rotated file keeps opening retained versions while sealing
// with the newest, and removing a version too early is again a 503.
func TestWebPluginRecoveryKeyLifecycle(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	keyFile := filepath.Join(w.Dir, "recovery.keys")
	connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	pending := newE2ERefreshRequestID(t)
	lost := mustRefreshWithID(t, proc, connected.RefreshToken, pending)

	assertUnavailable := func(t *testing.T, refreshToken, requestID string) {
		t.Helper()
		status, body, header := refreshWithID(t, proc, refreshToken, requestID)
		var refused oauthErrorResponse
		if err := json.Unmarshal([]byte(body), &refused); err != nil || status != http.StatusServiceUnavailable ||
			refused.Error != "temporarily_unavailable" || header.Get("Retry-After") == "" {
			t.Fatalf("refresh without its key = %d %s (Retry-After %q), want a retryable 503", status, body, header.Get("Retry-After"))
		}
	}

	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	assertUnavailable(t, connected.RefreshToken, pending)
	assertUnavailable(t, lost.RefreshToken, newE2ERefreshRequestID(t))
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE revoked_at_ms IS NOT NULL`); n != 0 {
		t.Fatalf("an unavailable key revoked %d families", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_refresh_tokens WHERE token_hash IS NOT NULL AND consumed_at_ms IS NULL`); n != 1 {
		t.Fatalf("live refresh credentials = %d after refused rotations, want the one successor", n)
	}

	// Rotation: version 2 seals, version 1 is retained for the window.
	harness.WriteRecoveryKeyFile(t, w.Dir, harness.RecoveryKeyLine(1, 0x33)+harness.RecoveryKeyLine(2, 0x77))
	if got := mustRefreshWithID(t, proc, connected.RefreshToken, pending); got.RefreshToken != lost.RefreshToken || got.AccessToken != lost.AccessToken {
		t.Fatal("recovery under a rotated key file did not return the same pair")
	}
	pending2 := newE2ERefreshRequestID(t)
	second := mustRefreshWithID(t, proc, lost.RefreshToken, pending2)
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_refresh_recoveries WHERE key_version = 2`); n != 1 {
		t.Errorf("results sealed with version 2 = %d, want the new rotation's", n)
	}

	// The same version holding another key is a deployment fault, not
	// tampering: 503, and recovery resumes once the right key is back.
	harness.WriteRecoveryKeyFile(t, w.Dir, harness.RecoveryKeyLine(2, 0x78))
	assertUnavailable(t, lost.RefreshToken, pending2)
	harness.WriteRecoveryKeyFile(t, w.Dir, harness.RecoveryKeyLine(2, 0x77))
	if got := mustRefreshWithID(t, proc, lost.RefreshToken, pending2); got.RefreshToken != second.RefreshToken {
		t.Fatal("recovery after restoring the key did not return the same successor")
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE revoked_at_ms IS NOT NULL`); n != 0 {
		t.Errorf("key faults revoked %d families", n)
	}
}

// TestWebPluginRecoveryRefusesTamperingAndRacesToOneResult covers a
// tampered stored result, concurrent retries of one operation, and a
// mismatched request ID within seconds of the rotation.
func TestWebPluginRecoveryRefusesTamperingAndRacesToOneResult(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	t.Run("tampered result", func(t *testing.T) {
		connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
		pending := newE2ERefreshRequestID(t)
		lost := mustRefreshWithID(t, proc, connected.RefreshToken, pending)
		db := harness.OpenJournalDB(t, w.JournalPath())
		if _, err := db.Exec(`UPDATE plugin_refresh_recoveries SET ciphertext = zeroblob(length(ciphertext)) WHERE user_id = ?`, previewOwnerA); err != nil {
			t.Fatal(err)
		}
		db.Close()
		status, body, _ := refreshWithID(t, proc, connected.RefreshToken, pending)
		assertInvalidGrant(t, status, body)
		if status, _ := meAsPluginE2E(t, proc, lost.AccessToken); status != http.StatusUnauthorized {
			t.Errorf("access after a tampered recovery = %d, want 401", status)
		}
		if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ? AND revoke_reason = 'refresh_recovery_invalid'`, previewOwnerA); n != 1 {
			t.Errorf("tamper revocations = %d, want 1", n)
		}
	})

	t.Run("concurrent retries of one operation", func(t *testing.T) {
		connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailB})
		pending := newE2ERefreshRequestID(t)
		const racers = 4
		bodies := make(chan string, racers)
		start := make(chan struct{})
		client := independentWebClient(t)
		var wg sync.WaitGroup
		for i := 0; i < racers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/token",
					strings.NewReader(refreshTokenForm(connected.RefreshToken, pending).Encode()))
				if err != nil {
					bodies <- err.Error()
					return
				}
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				resp, err := client.Do(req)
				if err != nil {
					bodies <- err.Error()
					return
				}
				defer resp.Body.Close()
				raw, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != http.StatusOK {
					bodies <- "status " + resp.Status + ": " + string(raw)
					return
				}
				bodies <- string(raw)
			}()
		}
		close(start)
		wg.Wait()
		close(bodies)
		var first tokenSuccessBody
		for body := range bodies {
			got := strictTokenAnswer(t, body)
			if first.RefreshToken == "" {
				first = got
			} else if got.RefreshToken != first.RefreshToken || got.AccessToken != first.AccessToken {
				t.Fatal("concurrent retries of one operation returned different pairs")
			}
		}
		if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ? AND revoked_at_ms IS NOT NULL`, previewOwnerB); n != 0 {
			t.Fatalf("concurrent retries of one operation revoked %d families", n)
		}

		// Another request ID within seconds is reuse, whatever the timing.
		status, body := refreshPlugin(t, proc, connected.RefreshToken)
		assertInvalidGrant(t, status, body)
		if status, _ := meAsPluginE2E(t, proc, first.AccessToken); status != http.StatusUnauthorized {
			t.Errorf("access after a mismatched retry = %d, want 401", status)
		}
		status, body, _ = refreshWithID(t, proc, connected.RefreshToken, pending)
		assertInvalidGrant(t, status, body)
	})
}
