package e2e

// Plugin Log out with a refresh credential (ADR 0012), against the compiled
// `flip web`. A Plugin whose access credential expired, or whose last refresh
// committed without its answer arriving, holds only the refresh credential on
// disk; POST /api/auth/revoke must still end the family for every RuneLite
// process sharing it. The Plugin's own tests drive the shared lock, the logout
// tombstone and the races between processes against a scripted server
// (runelite-plugin SharedLogoutTest, CrossProcessConnectionTest); this pins the
// server contract those rely on.

import (
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// revokePlugin posts one logout as the Plugin does: a cookie-free form with
// the refresh credential and nothing else.
func revokePlugin(t *testing.T, proc *harness.WebProcess, refreshToken string) (int, string) {
	t.Helper()
	form := url.Values{"client_id": {"flip-runelite"}, "token": {refreshToken}}
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("POST /api/auth/revoke: %v", err)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("revoke Cache-Control = %q, want no-store", got)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

func mustRevokePlugin(t *testing.T, proc *harness.WebProcess, refreshToken string) {
	t.Helper()
	if status, body := revokePlugin(t, proc, refreshToken); status != http.StatusOK || body != "" {
		t.Fatalf("revoke = %d %q, want an empty 200", status, body)
	}
}

func TestWebPluginLogsOutSharedConnectionWithoutLiveAccess(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	clock := harness.NewMutableClock(t, w, 0)
	env := map[string]string{"FLIP_NOW": clock.EnvValue()}
	proc := w.StartWeb(t, env)

	// Two processes share one family; another Account has its own.
	first := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	second := mustRefreshPlugin(t, proc, first.RefreshToken)
	other := connectPlugin(t, proc, pluginBearerRequest{email: previewMailB})
	_, me := meAsPluginE2E(t, proc, first.AccessToken)
	device := pluginDeviceIDFromMe(t, me)

	// Every access credential has expired; only the refresh credential is held.
	proc.Stop()
	clock.Set(t, 13*60*60)
	proc = w.StartWeb(t, env)
	if status, _ := meAsPluginE2E(t, proc, second.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("expired access = %d, want 401", status)
	}
	mustRevokePlugin(t, proc, second.RefreshToken)

	status, body := refreshPlugin(t, proc, second.RefreshToken)
	assertInvalidGrant(t, status, body)
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ? AND revoke_reason = 'refresh_logout'`, previewOwnerA); n != 1 {
		t.Errorf("families ended by refresh logout = %d, want 1", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_devices WHERE device_id = ? AND revoked_at_ms IS NULL`, device); n != 1 {
		t.Errorf("Linked device after logout: live = %d, want 1", n)
	}
	// The other Account's family is untouched and keeps refreshing.
	mustRefreshPlugin(t, proc, other.RefreshToken)

	// A restart does not bring the family back, and repeating the logout is
	// answered the same.
	proc.Stop()
	proc = w.StartWeb(t, env)
	status, body = refreshPlugin(t, proc, second.RefreshToken)
	assertInvalidGrant(t, status, body)
	mustRevokePlugin(t, proc, second.RefreshToken)
	mustRevokePlugin(t, proc, strings.Repeat("A", len(second.RefreshToken)))

	// A deliberate later Connect offering the kept device hint starts a new
	// family on the same Linked device.
	again := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA, deviceID: device})
	status, me = meAsPluginE2E(t, proc, again.AccessToken)
	if status != http.StatusOK || pluginDeviceIDFromMe(t, me) != device {
		t.Fatalf("Connect after logout = %d: %s", status, me)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	assertJournalHasNoPlaintext(t, db, first.RefreshToken, second.RefreshToken)
	db.Close()
}

func TestWebPluginLogoutWithTheConsumedPredecessorOfALostRefresh(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	pending := newE2ERefreshRequestID(t)
	// The server commits this rotation; the Plugin never sees the answer and
	// logs out with the credential and pending ID it still has on disk.
	lost := mustRefreshWithID(t, proc, connected.RefreshToken, pending)

	mustRevokePlugin(t, proc, connected.RefreshToken)

	for name, access := range map[string]string{"original": connected.AccessToken, "lost successor": lost.AccessToken} {
		if status, _ := meAsPluginE2E(t, proc, access); status != http.StatusUnauthorized {
			t.Errorf("%s access after logout = %d, want 401", name, status)
		}
	}
	status, body := refreshPlugin(t, proc, lost.RefreshToken)
	assertInvalidGrant(t, status, body)
	status, body, _ = refreshWithID(t, proc, connected.RefreshToken, pending)
	assertInvalidGrant(t, status, body)
}

func TestWebPluginLogoutRacesRefreshAndDeviceRevocation(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	t.Run("refresh", func(t *testing.T) {
		for round := range 3 {
			connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
			var refreshStatus, revokeStatus int
			var refreshBody string
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				refreshStatus, refreshBody, _ = exchangeToken(t, independentWebClient(t), proc.BaseURL,
					refreshTokenForm(connected.RefreshToken, newE2ERefreshRequestID(t)))
			}()
			go func() {
				defer wg.Done()
				<-start
				revokeStatus, _ = revokePlugin(t, proc, connected.RefreshToken)
			}()
			close(start)
			wg.Wait()
			if revokeStatus != http.StatusOK {
				t.Fatalf("revoke = %d", revokeStatus)
			}
			if refreshStatus == http.StatusOK {
				// The refresh committed first: its successor ends with the family.
				issued := strictTokenAnswer(t, refreshBody)
				if status, _ := meAsPluginE2E(t, proc, issued.AccessToken); status != http.StatusUnauthorized {
					t.Fatalf("round %d: a refresh racing logout survived it: %d", round, status)
				}
				status, body := refreshPlugin(t, proc, issued.RefreshToken)
				assertInvalidGrant(t, status, body)
			} else {
				assertInvalidGrant(t, refreshStatus, refreshBody)
			}
			if status, _ := meAsPluginE2E(t, proc, connected.AccessToken); status != http.StatusUnauthorized {
				t.Fatalf("round %d: access after logout = %d", round, status)
			}
		}
	})

	t.Run("device revocation", func(t *testing.T) {
		browser := followingWebClient(t)
		resp := e2eLoginClient(t, browser, proc.BaseURL, previewMailB, loginFixturePassword)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login = %d", resp.StatusCode)
		}
		readAndClose(t, resp)
		connected := connectPluginFrom(t, proc, browser, pluginBearerRequest{email: previewMailB})
		_, me := meAsPluginE2E(t, proc, connected.AccessToken)
		device := pluginDeviceIDFromMe(t, me)
		if resp := e2eDeleteDevice(t, browser, proc.BaseURL, device); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("revoke device = %d: %s", resp.StatusCode, readAndClose(t, resp))
		} else {
			readAndClose(t, resp)
		}
		// The Plugin logs out afterwards: the same answer, and nothing revives.
		mustRevokePlugin(t, proc, connected.RefreshToken)
		status, body := refreshPlugin(t, proc, connected.RefreshToken)
		assertInvalidGrant(t, status, body)
	})
}
