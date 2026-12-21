package e2e

// The refresh_token grant of POST /api/auth/token (ADR 0012),
// driven against the compiled `flip web` binary over real HTTPS. The test
// client plays the RuneLite Plugin after Connect: it keeps only the refresh
// credential across a shutdown (the access credential lives in memory), and
// on the next start it refreshes silently, binds through GET /api/me, and
// makes an authorized personal request without any Browser interaction.
//
// internal/journal pins the rotation transaction and internal/tradelog/web
// the grant's grammar. What only a compiled process can prove is the whole
// journey across process restarts and a controlled clock: the exact idle and
// absolute deadlines, reuse detection, isolation between Accounts, slot
// counts, and races between refresh and revocation over real connections.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	refreshTestDaySeconds = 24 * 60 * 60
	refreshTestIdleDays   = 30
	refreshTestCapDays    = 90
)

func newE2ERefreshRequestID(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func refreshTokenForm(refreshToken, requestID string) url.Values {
	return url.Values{
		"grant_type":         {"refresh_token"},
		"client_id":          {"flip-runelite"},
		"refresh_token":      {refreshToken},
		"refresh_request_id": {requestID},
	}
}

// refreshPlugin posts one refresh as the Plugin does: a cookie-free form with
// a fresh request ID.
func refreshPlugin(t *testing.T, proc *harness.WebProcess, refreshToken string) (int, string) {
	t.Helper()
	status, body, header := exchangeToken(t, independentWebClient(t), proc.BaseURL,
		refreshTokenForm(refreshToken, newE2ERefreshRequestID(t)))
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("refresh Cache-Control = %q, want no-store", got)
	}
	return status, body
}

func mustRefreshPlugin(t *testing.T, proc *harness.WebProcess, refreshToken string) tokenSuccessBody {
	t.Helper()
	status, body := refreshPlugin(t, proc, refreshToken)
	if status != http.StatusOK {
		t.Fatalf("refresh = %d: %s", status, body)
	}
	var issued tokenSuccessBody
	if err := json.Unmarshal([]byte(body), &issued); err != nil {
		t.Fatal(err)
	}
	if issued.AccessToken == "" || issued.RefreshToken == "" || issued.RefreshToken == refreshToken {
		t.Fatalf("refresh returned %s, want a new access and refresh credential", body)
	}
	if owner, ok := callerOwners.Load(refreshToken); ok {
		callerOwners.Store(issued.AccessToken, owner)
		callerOwners.Store(issued.RefreshToken, owner)
	}
	return issued
}

// connectPlugin signs a Browser in as email and runs Connect.
func connectPlugin(t *testing.T, proc *harness.WebProcess, req pluginBearerRequest) tokenSuccessBody {
	t.Helper()
	browser := followingWebClient(t)
	resp := e2eLoginClient(t, browser, proc.BaseURL, req.email, loginFixturePassword)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	return connectPluginFrom(t, proc, browser, req)
}

func pluginGet(t *testing.T, proc *harness.WebProcess, token, path string) (int, string) {
	t.Helper()
	path = scopedPortfolioPath(t, token, http.MethodGet, path)
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("GET %s (bearer): %v", path, err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

func journalCount(t *testing.T, w *harness.Workdir, query string, args ...any) int {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// TestWebPluginReconnectsSilentlyAfterARestart is the end-to-end demonstration:
// Connect, shut down, restart after the access credential expired, refresh
// without the Browser, bind through /api/me, and read personal data.
func TestWebPluginReconnectsSilentlyAfterARestart(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	clock := harness.NewMutableClock(t, w, 0)
	env := map[string]string{"FLIP_NOW": clock.EnvValue()}
	proc := w.StartWeb(t, env)

	connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	status, me := meAsPluginE2E(t, proc, connected.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("GET /api/me after Connect = %d: %s", status, me)
	}
	verifiedDevice := pluginDeviceIDFromMe(t, me)
	// What the Plugin keeps on disk: the refresh credential and the verified
	// Linked device. The access credential dies with the process.
	saved := connected.RefreshToken

	proc.Stop()
	clock.Set(t, 2*60*60) // past the one-hour access lifetime
	proc = w.StartWeb(t, env)

	if status, _ := meAsPluginE2E(t, proc, connected.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("the expired access credential still authenticates: %d", status)
	}
	refreshed := mustRefreshPlugin(t, proc, saved)
	if refreshed.TokenType != "Bearer" || refreshed.ExpiresIn != 60*60 || refreshed.Scope != connected.Scope {
		t.Errorf("refresh = %+v, want Bearer, one hour and the Connect scope", refreshed)
	}
	status, me = meAsPluginE2E(t, proc, refreshed.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("GET /api/me after silent refresh = %d: %s", status, me)
	}
	if got := pluginDeviceIDFromMe(t, me); got != verifiedDevice {
		t.Fatalf("refreshed identity names device %s, want the verified %s", got, verifiedDevice)
	}
	if !strings.Contains(me, previewMailA) {
		t.Errorf("refreshed identity is not the connecting Account: %s", me)
	}
	if status, body := pluginGet(t, proc, refreshed.AccessToken, "/api/flips"); status != http.StatusOK {
		t.Fatalf("personal GET /api/flips after silent refresh = %d: %s", status, body)
	}

	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions`); n != 1 {
		t.Errorf("plugin_sessions = %d, want the one Connect family", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM security_events WHERE event_type = 'plugin.token_refresh' AND outcome = 'rotated'`); n != 1 {
		t.Errorf("rotation events = %d, want 1", n)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	assertJournalHasNoPlaintext(t, db, saved, refreshed.RefreshToken, refreshed.AccessToken)
	db.Close()

	// Isolation: another Account's Plugin refreshes into its own identity, and
	// reuse of the first Account's consumed credential ends only that family.
	other := connectPlugin(t, proc, pluginBearerRequest{email: previewMailB})
	otherRefreshed := mustRefreshPlugin(t, proc, other.RefreshToken)
	if status, body := meAsPluginE2E(t, proc, otherRefreshed.AccessToken); status != http.StatusOK || !strings.Contains(body, previewMailB) {
		t.Fatalf("other Account after refresh = %d: %s", status, body)
	}
	status, body := refreshPlugin(t, proc, saved)
	assertInvalidGrant(t, status, body)
	if status, _ := meAsPluginE2E(t, proc, refreshed.AccessToken); status != http.StatusUnauthorized {
		t.Errorf("first Account's access after reuse = %d, want 401", status)
	}
	if status, _ := meAsPluginE2E(t, proc, otherRefreshed.AccessToken); status != http.StatusOK {
		t.Errorf("other Account's access after the first Account's reuse = %d, want 200", status)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ? AND revoke_reason = 'refresh_reuse'`, previewOwnerA); n != 1 {
		t.Errorf("first Account's reuse-revoked families = %d, want 1", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ? AND revoked_at_ms IS NOT NULL`, previewOwnerB); n != 0 {
		t.Errorf("other Account has %d revoked families, want 0", n)
	}
}

// TestWebPluginRefreshHonorsTheIdleAndAbsoluteDeadlines pins both deadlines at
// their exact boundaries under a controlled clock.
func TestWebPluginRefreshHonorsTheIdleAndAbsoluteDeadlines(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	clock := harness.NewMutableClock(t, w, 0)
	env := map[string]string{"FLIP_NOW": clock.EnvValue()}
	proc := w.StartWeb(t, env)

	idle := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	clock.Set(t, 1)
	capped := connectPlugin(t, proc, pluginBearerRequest{email: previewMailB})

	// Exactly 30 days after the first Connect: its idle deadline has passed
	// (deadlines are exclusive), while the second, one second younger, still
	// refreshes.
	proc.Stop()
	clock.Set(t, refreshTestIdleDays*refreshTestDaySeconds)
	proc = w.StartWeb(t, env)
	status, body := refreshPlugin(t, proc, idle.RefreshToken)
	assertInvalidGrant(t, status, body)
	current := mustRefreshPlugin(t, proc, capped.RefreshToken)

	// Each rotation moves the idle deadline 30 days, up to 90 days after
	// Connect: refreshing every 29 days reaches the cap.
	for _, day := range []float64{59, 88} {
		clock.Set(t, day*refreshTestDaySeconds)
		current = mustRefreshPlugin(t, proc, current.RefreshToken)
	}
	limit := float64(refreshTestCapDays*refreshTestDaySeconds + 1)
	clock.Set(t, limit-3600)
	current = mustRefreshPlugin(t, proc, current.RefreshToken)
	if current.ExpiresIn != 3600 {
		t.Errorf("expires_in an hour before the 90-day limit = %d, want 3600: access may not outlive the session", current.ExpiresIn)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	var sessionExpiresAtMs int64
	if err := db.QueryRow(`SELECT expires_at_ms FROM plugin_sessions WHERE user_id = ?`, previewOwnerB).Scan(&sessionExpiresAtMs); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if sessionExpiresAtMs != int64(limit)*1000 {
		t.Errorf("session expiry = %d, want the 90-day limit %d", sessionExpiresAtMs, int64(limit)*1000)
	}

	proc.Stop()
	clock.Set(t, limit)
	proc = w.StartWeb(t, env)
	if status, _ := meAsPluginE2E(t, proc, current.AccessToken); status != http.StatusUnauthorized {
		t.Errorf("access at the 90-day limit = %d, want 401", status)
	}
	status, body = refreshPlugin(t, proc, current.RefreshToken)
	assertInvalidGrant(t, status, body)
}

// TestWebPluginRefreshKeepsScopeAndSlots proves a refresh cannot select or
// widen scope and never takes another session slot.
func TestWebPluginRefreshKeepsScopeAndSlots(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	narrow := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA, scope: "trades:read"})

	form := refreshTokenForm(narrow.RefreshToken, newE2ERefreshRequestID(t))
	form.Set("scope", "recommendations:read trades:read offers:write decisions:write")
	status, body, _ := exchangeToken(t, independentWebClient(t), proc.BaseURL, form)
	var refused oauthErrorResponse
	if err := json.Unmarshal([]byte(body), &refused); err != nil || status != http.StatusBadRequest || refused.Error != "invalid_request" {
		t.Fatalf("refresh selecting scope = %d %s, want 400 invalid_request", status, body)
	}

	current := narrow
	for i := 0; i < 3; i++ {
		current = mustRefreshPlugin(t, proc, current.RefreshToken)
		if current.Scope != "trades:read" {
			t.Fatalf("refresh %d scope = %q, want the connected trades:read", i, current.Scope)
		}
	}
	if status, body := pushOfferAsPlugin(t, proc, current.AccessToken, "1b4d0a7e-7a40-4c55-9f1d-2d3e4f5a6b7c"); status != http.StatusForbidden {
		t.Errorf("offers:write with a refreshed trades:read credential = %d, want 403: %s", status, body)
	}
	if status, body := pluginGet(t, proc, current.AccessToken, "/api/flips"); status != http.StatusOK {
		t.Errorf("trades:read with the refreshed credential = %d: %s", status, body)
	}

	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ?`, previewOwnerA); n != 1 {
		t.Errorf("plugin_sessions = %d after three refreshes, want 1", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_refresh_tokens WHERE consumed_at_ms IS NULL`); n != 1 {
		t.Errorf("live refresh credentials = %d, want 1", n)
	}
	// The website's session list shows the one Plugin entry.
	browser := independentWebClient(t)
	if resp := e2eLoginClient(t, browser, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d", resp.StatusCode)
	} else {
		readAndClose(t, resp)
	}
	resp, err := browser.Get(proc.BaseURL + "/api/sessions")
	if err != nil {
		t.Fatal(err)
	}
	listed := readAndClose(t, resp)
	if got := strings.Count(listed, `"kind":"plugin"`); got != 1 {
		t.Errorf("GET /api/sessions lists %d Plugin sessions, want 1: %s", got, listed)
	}
}

// TestWebPluginRefreshRacesAndRevocation covers concurrent refreshes of one
// credential and refreshes after logout and device revocation.
func TestWebPluginRefreshRacesAndRevocation(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)

	t.Run("concurrent refreshes", func(t *testing.T) {
		connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
		const racers = 4
		type outcome struct {
			status int
			body   string
		}
		results := make(chan outcome, racers)
		start := make(chan struct{})
		client := independentWebClient(t)
		var wg sync.WaitGroup
		for i := 0; i < racers; i++ {
			form := refreshTokenForm(connected.RefreshToken, newE2ERefreshRequestID(t))
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/token", strings.NewReader(form.Encode()))
				if err != nil {
					results <- outcome{status: -1, body: err.Error()}
					return
				}
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				resp, err := client.Do(req)
				if err != nil {
					results <- outcome{status: -1, body: err.Error()}
					return
				}
				defer resp.Body.Close()
				raw, _ := io.ReadAll(resp.Body)
				results <- outcome{resp.StatusCode, string(raw)}
			}()
		}
		close(start)
		wg.Wait()
		close(results)
		var winners []tokenSuccessBody
		for r := range results {
			switch r.status {
			case http.StatusOK:
				var issued tokenSuccessBody
				if err := json.Unmarshal([]byte(r.body), &issued); err != nil {
					t.Fatal(err)
				}
				winners = append(winners, issued)
			case http.StatusBadRequest:
				assertInvalidGrant(t, r.status, r.body)
			default:
				t.Fatalf("racer = %d: %s", r.status, r.body)
			}
		}
		if len(winners) != 1 {
			t.Fatalf("successful refreshes = %d, want exactly 1", len(winners))
		}
		// Every loser presented the consumed credential under another request
		// ID, so the family is revoked and no successor survives.
		if status, _ := meAsPluginE2E(t, proc, winners[0].AccessToken); status != http.StatusUnauthorized {
			t.Errorf("winner's access after racing reuse = %d, want 401", status)
		}
		status, body := refreshPlugin(t, proc, winners[0].RefreshToken)
		assertInvalidGrant(t, status, body)
		if n := journalCount(t, w, `SELECT count(*) FROM plugin_refresh_tokens WHERE consumed_at_ms IS NULL`); n > 1 {
			t.Errorf("live refresh credentials = %d, want at most 1", n)
		}
	})

	t.Run("logout", func(t *testing.T) {
		connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailB})
		if status, body := pluginLogout(t, proc, connected.AccessToken); status != http.StatusNoContent {
			t.Fatalf("logout = %d: %s", status, body)
		}
		status, body := refreshPlugin(t, proc, connected.RefreshToken)
		assertInvalidGrant(t, status, body)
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
		status, body := refreshPlugin(t, proc, connected.RefreshToken)
		assertInvalidGrant(t, status, body)
	})
}
