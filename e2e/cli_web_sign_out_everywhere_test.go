package e2e

// The process tests exercise real HTTPS cookies, Plugin Connect, refresh
// recovery and mailed links so the next-request refusal is proven across the
// public deployment boundary and a process restart.

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	signOutOwnerID   = "e2000000-0000-4000-8000-000000000277"
	signOutOwnerMail = "sign-out-owner@example.com"
	signOutOtherID   = "e2000000-0000-4000-8000-000000000278"
	signOutOtherMail = "sign-out-other@example.com"
	signOutPendingID = "e2000000-0000-4000-8000-000000000279"
	signOutPending   = "sign-out-pending@example.com"
)

// e2eSignOutEverywhere posts the bodiless, CSRF-protected sign-out as the
// Account page does.
func e2eSignOutEverywhere(t *testing.T, client *http.Client, baseURL string, withCSRF bool) *http.Response {
	t.Helper()
	token := e2eCSRFToken(t, client, baseURL)
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/me/sign-out-everywhere", nil)
	if err != nil {
		t.Fatal(err)
	}
	if withCSRF {
		req.Header.Set("X-CSRF-Token", token)
	}
	req.Header.Set("Referer", baseURL+"/account")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /api/me/sign-out-everywhere: %v", err)
	}
	return resp
}

func browserSessionCookie(t *testing.T, client *http.Client, baseURL string) *http.Cookie {
	t.Helper()
	for _, cookie := range client.Jar.Cookies(mustParseURL(t, baseURL)) {
		if cookie.Name == "__Host-flip_session" {
			copied := *cookie
			return &copied
		}
	}
	t.Fatal("no Browser session cookie")
	return nil
}

// meWithCookie presents a captured session cookie from a fresh client.
func meWithCookie(t *testing.T, baseURL string, cookie *http.Cookie) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/api/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(cookie)
	req.Header.Set("Referer", baseURL+"/")
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	readAndClose(t, resp)
	return resp.StatusCode
}

// signOutAccount is every old credential path one Account holds.
type signOutAccount struct {
	email                string
	caller, other        *http.Client
	callerCookie         *http.Cookie
	otherCookie          *http.Cookie
	connected, rotated   tokenSuccessBody
	interruptedRequestID string
	unredeemedCode       string
	unredeemedRedirect   string
}

func newSignOutAccount(t *testing.T, proc *harness.WebProcess, email string) signOutAccount {
	t.Helper()
	a := signOutAccount{email: email,
		caller: signedInBrowser(t, proc, email), other: signedInBrowser(t, proc, email)}
	a.callerCookie = browserSessionCookie(t, a.caller, proc.BaseURL)
	a.otherCookie = browserSessionCookie(t, a.other, proc.BaseURL)
	a.connected = connectPluginFrom(t, proc, a.other, pluginBearerRequest{email: email})
	a.interruptedRequestID = newE2ERefreshRequestID(t)
	a.rotated = mustRefreshWithID(t, proc, a.connected.RefreshToken, a.interruptedRequestID)
	a.unredeemedCode, a.unredeemedRedirect = approvePluginFrom(t, proc, a.other, pluginBearerRequest{email: email})
	return a
}

func (a signOutAccount) assertLive(t *testing.T, proc *harness.WebProcess) {
	t.Helper()
	for name, cookie := range map[string]*http.Cookie{"caller": a.callerCookie, "other": a.otherCookie} {
		if status := meWithCookie(t, proc.BaseURL, cookie); status != http.StatusOK {
			t.Errorf("%s %s Browser session = %d, want 200", a.email, name, status)
		}
	}
	if status, body := meAsPluginE2E(t, proc, a.rotated.AccessToken); status != http.StatusOK {
		t.Errorf("%s Plugin access = %d, want 200: %s", a.email, status, body)
	}
}

func (a signOutAccount) assertEnded(t *testing.T, proc *harness.WebProcess) {
	t.Helper()
	for name, cookie := range map[string]*http.Cookie{"caller": a.callerCookie, "other": a.otherCookie} {
		if status := meWithCookie(t, proc.BaseURL, cookie); status != http.StatusUnauthorized {
			t.Errorf("%s %s Browser session after sign-out = %d, want 401", a.email, name, status)
		}
	}
	for name, access := range map[string]string{"connected": a.connected.AccessToken, "rotated": a.rotated.AccessToken} {
		if status, body := meAsPluginE2E(t, proc, access); status != http.StatusUnauthorized {
			t.Errorf("%s %s Plugin access after sign-out = %d, want 401: %s", a.email, name, status, body)
		}
	}
	status, body := refreshPlugin(t, proc, a.rotated.RefreshToken)
	assertInvalidGrant(t, status, body)
	status, body, _ = refreshWithID(t, proc, a.connected.RefreshToken, a.interruptedRequestID)
	assertInvalidGrant(t, status, body)
	status, body, _ = exchangeToken(t, independentWebClient(t), proc.BaseURL,
		tokenForm(a.unredeemedCode, a.unredeemedRedirect, tokenTestVerifier))
	assertInvalidGrant(t, status, body)
}

func TestWebSignOutEverywhereEndsEveryOldCredentialPath(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, signOutOwnerID, signOutOwnerMail, "active", true)
	seedLoginFixture(t, w, signOutOtherID, signOutOtherMail, "active", true)
	proc, smtp := startWebWithMail(t, w)

	owner := newSignOutAccount(t, proc, signOutOwnerMail)
	other := newSignOutAccount(t, proc, signOutOtherMail)

	// Mailed links that could restore access: a password reset, and an email
	// change to an address someone else may control.
	resp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(signOutOwnerMail))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("reset request = %d: %s", resp.StatusCode, body)
	}
	resp = e2ePostJSON(t, owner.caller, proc.BaseURL, "/api/me/email", emailChangeRequestBody("sign-out-next@example.com", loginFixturePassword))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("email change request = %d: %s", resp.StatusCode, body)
	}
	messages := smtp.WaitForMessages(2)
	resetToken := tokenFromLink(t, messages[0].Links()[0])
	changeToken := tokenFromLink(t, messages[1].Links()[0])

	resp = e2eSignOutEverywhere(t, owner.caller, proc.BaseURL, false)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("sign-out without CSRF = %d, want 403: %s", resp.StatusCode, body)
	}
	owner.assertLive(t, proc)

	resp = e2eSignOutEverywhere(t, owner.caller, proc.BaseURL, true)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("sign-out = %d, want 204: %s", resp.StatusCode, body)
	}
	var expired bool
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "__Host-flip_session" && (cookie.MaxAge < 0 || cookie.Expires.Before(time.Now())) {
			expired = true
		}
	}
	if !expired {
		t.Errorf("sign-out did not expire this browser's cookie: %v", resp.Header["Set-Cookie"])
	}

	owner.assertEnded(t, proc)
	resp = e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset", resetBody(resetToken, "a replacement after sign-out"))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("reset link after sign-out = %d, want 422: %s", resp.StatusCode, body)
	}
	resp = e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/email/change-confirm", emailChangeConfirmBody(changeToken))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("email change link after sign-out = %d, want 422: %s", resp.StatusCode, body)
	}

	other.assertLive(t, proc)
	if status, body := refreshPlugin(t, proc, other.rotated.RefreshToken); status != http.StatusOK {
		t.Errorf("another Account's refresh = %d, want 200: %s", status, body)
	}

	proc.Stop()
	proc = w.StartWeb(t, smtp.MailEnv(mailOrigin))
	owner.assertEnded(t, proc)

	// Linked devices and the audit trail survive; signing in again works.
	fresh := signedInBrowser(t, proc, signOutOwnerMail)
	status, devices := e2eListDevices(t, fresh, proc.BaseURL)
	if status != http.StatusOK || len(devices.Devices) != 2 {
		t.Fatalf("devices after sign-out = %d %+v, want both Linked devices", status, devices.Devices)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM security_events WHERE event_type = 'account.signed_out_everywhere' AND subject_user_id = ?`, signOutOwnerID); n != 1 {
		t.Errorf("sign-out audit events = %d, want 1", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ?`, signOutOwnerID); n != 1 {
		t.Errorf("Plugin session rows = %d, want the tombstoned one kept", n)
	}
}

func TestWebSignOutEverywhereServesAPendingAccount(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, signOutPendingID, signOutPending, "pending", false)
	proc := w.StartWeb(t, nil)
	caller := signedInBrowser(t, proc, signOutPending)
	otherCookie := browserSessionCookie(t, signedInBrowser(t, proc, signOutPending), proc.BaseURL)

	resp := e2eSignOutEverywhere(t, caller, proc.BaseURL, true)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("pending sign-out = %d, want 204: %s", resp.StatusCode, body)
	}
	if status := meWithCookie(t, proc.BaseURL, otherCookie); status != http.StatusUnauthorized {
		t.Errorf("pending Account's other session = %d, want 401", status)
	}
}

// TestWebSignOutEverywhereFailureChangesNothingAndCanBeRetried injects a
// failure at the transaction's last write, after every family was revoked
// inside it.
func TestWebSignOutEverywhereFailureChangesNothingAndCanBeRetried(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, signOutOwnerID, signOutOwnerMail, "active", true)
	proc := w.StartWeb(t, nil)
	owner := newSignOutAccount(t, proc, signOutOwnerMail)

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_sign_out BEFORE INSERT ON security_events
		WHEN NEW.event_type = 'account.signed_out_everywhere'
		BEGIN SELECT RAISE(FAIL, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	resp := e2eSignOutEverywhere(t, owner.caller, proc.BaseURL, true)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("failed sign-out = %d, want 500: %s", resp.StatusCode, body)
	}
	owner.assertLive(t, proc)
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_authorizations WHERE user_id = ? AND status = 'approved'`, signOutOwnerID); n != 1 {
		t.Errorf("approved codes after a failed sign-out = %d, want 1", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_refresh_recoveries WHERE user_id = ?`, signOutOwnerID); n != 1 {
		t.Errorf("recoverable refresh results after a failed sign-out = %d, want 1", n)
	}

	if _, err := db.Exec(`DROP TRIGGER fail_sign_out`); err != nil {
		t.Fatal(err)
	}
	resp = e2eSignOutEverywhere(t, owner.caller, proc.BaseURL, true)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("retried sign-out = %d, want 204: %s", resp.StatusCode, body)
	}
	owner.assertEnded(t, proc)
}

// TestWebSignOutEverywhereRacesIssuance sends a refresh and a code exchange
// over their own connections at the same moment as the sign-out. Whichever
// commits first, nothing they returned survives it.
func TestWebSignOutEverywhereRacesIssuance(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, signOutOwnerID, signOutOwnerMail, "active", true)
	var proc *harness.WebProcess

	for round := 0; round < 3; round++ {
		// A fresh process per round resets the in-memory login limits.
		if proc != nil {
			proc.Stop()
		}
		proc = w.StartWeb(t, nil)
		owner := newSignOutAccount(t, proc, signOutOwnerMail)
		token := e2eCSRFToken(t, owner.caller, proc.BaseURL)
		type outcome struct {
			status int
			body   string
		}
		post := func(client *http.Client, path, contentType, body string, headers map[string]string) outcome {
			req, err := http.NewRequest(http.MethodPost, proc.BaseURL+path, strings.NewReader(body))
			if err != nil {
				return outcome{-1, err.Error()}
			}
			if contentType != "" {
				req.Header.Set("Content-Type", contentType)
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			resp, err := client.Do(req)
			if err != nil {
				return outcome{-1, err.Error()}
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			return outcome{resp.StatusCode, string(raw)}
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var signOut, refresh, exchange outcome
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			signOut = post(owner.caller, "/api/me/sign-out-everywhere", "", "",
				map[string]string{"X-CSRF-Token": token, "Referer": proc.BaseURL + "/account"})
		}()
		go func() {
			defer wg.Done()
			<-start
			refresh = post(independentWebClient(t), "/api/auth/token", "application/x-www-form-urlencoded",
				refreshTokenForm(owner.rotated.RefreshToken, newE2ERefreshRequestID(t)).Encode(), nil)
		}()
		go func() {
			defer wg.Done()
			<-start
			exchange = post(independentWebClient(t), "/api/auth/token", "application/x-www-form-urlencoded",
				tokenForm(owner.unredeemedCode, owner.unredeemedRedirect, tokenTestVerifier).Encode(), nil)
		}()
		close(start)
		wg.Wait()

		if signOut.status != http.StatusNoContent {
			t.Fatalf("round %d: sign-out = %d: %s", round, signOut.status, signOut.body)
		}
		for name, got := range map[string]outcome{"refresh": refresh, "exchange": exchange} {
			if got.status != http.StatusOK {
				assertInvalidGrant(t, got.status, got.body)
				continue
			}
			var issued tokenSuccessBody
			if err := json.Unmarshal([]byte(got.body), &issued); err != nil {
				t.Fatal(err)
			}
			if status, _ := meAsPluginE2E(t, proc, issued.AccessToken); status != http.StatusUnauthorized {
				t.Fatalf("round %d: %s access issued around the sign-out = %d, want 401", round, name, status)
			}
			status, body := refreshPlugin(t, proc, issued.RefreshToken)
			assertInvalidGrant(t, status, body)
		}
		owner.assertEnded(t, proc)
		if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ? AND revoked_at_ms IS NULL`, signOutOwnerID); n != 0 {
			t.Fatalf("round %d: live Plugin sessions = %d, want 0", round, n)
		}
	}
}
