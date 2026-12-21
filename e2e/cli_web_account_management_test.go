package e2e

// What the Account page's profile, password and email-change
// forms, and the public /change-email/confirm page, rely on -- against the
// compiled `flip web` over real HTTPS with a real SMTP capture server -- and
// the producer of web/tests/fixtures/account-responses.json, which
// web/tests/account.pw.js imports instead of hand-written literals
// (page_fixtures_test.go). Regenerate the file with
//
//	cd e2e && go test . -run TestWebAccountManagement -update
//
// Pinned here:
//   - every page shell is served to the right caller, and /change-email/confirm
//     is public and carries Referrer-Policy: no-referrer;
//   - a display name change answers the committed User, and an invalid one
//     answers a 422 whose detail names the field;
//   - a wrong current password is a 401 invalid_credentials that leaves the
//     session alone, a short new password a 422, and a success a 204 after
//     which the old session is rejected and the new password (spaces kept
//     exactly) signs in;
//   - an email change request is the same generic 202 and leaves the current
//     address in place until the mailed link is confirmed;
//   - a used, an expired and a superseded confirmation token are one
//     indistinguishable 422 invalid_action;
//   - without mail configured the request is a 503 and nothing else.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	accountMgmtUserID      = "19119119-1191-4191-8191-191191191191"
	accountMgmtEmail       = "ledger-191@example.com"
	accountMgmtName        = `Ledger <b onmouseover=alert(1)>Operator</b>`
	accountMgmtOtherID     = "19219219-2192-4192-8192-192192192192"
	accountMgmtOtherEmail  = "second-191@example.com"
	accountMgmtPendingID   = "19319319-3193-4193-8193-193193193193"
	accountMgmtPendingMail = "pending-191@example.com"
	accountMgmtNewEmail    = "renamed-191@example.com"
	accountMgmtOtherNew    = "other-renamed-191@example.com"
	// A password with leading, trailing and doubled spaces: it must be kept
	// exactly as sent.
	accountMgmtNewPassword = "  a spaced  password, kept exactly  "
)

func TestWebAccountManagement(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.SeedUsers(t, []harness.User{
		{UserID: accountMgmtUserID, Email: accountMgmtEmail, DisplayName: accountMgmtName, Status: "active", Role: "user", CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000},
		{UserID: accountMgmtOtherID, Email: accountMgmtOtherEmail, DisplayName: "Second", Status: "active", Role: "user", CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000},
		{UserID: accountMgmtPendingID, Email: accountMgmtPendingMail, DisplayName: "Pending", Status: "pending", Role: "user", CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000},
	})
	for _, id := range []string{accountMgmtUserID, accountMgmtOtherID, accountMgmtPendingID} {
		w.SeedPasswordCredential(t, id, loginFixtureHash, 1_700_000_000_000)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms = 1700000000000 WHERE user_id IN (?, ?)`, accountMgmtUserID, accountMgmtOtherID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	// The server's clock starts at the real time, so session cookies and
	// expiries line up with the client's; the test then moves it to expire a
	// link.
	now := float64(time.Now().Unix())
	clock := harness.NewMutableClock(t, w, now)
	smtp := harness.StartMailServer(t, w.Dir)
	withClock := func(env map[string]string) map[string]string {
		if env == nil {
			env = map[string]string{}
		}
		env["FLIP_NOW"] = clock.EnvValue()
		return env
	}
	proc := w.StartWeb(t, withClock(smtp.MailEnv(mailOrigin)))
	live := newPageFixtures("account-responses.json", map[string]string{"csrf_token": "fixture-csrf-token"})

	const html = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	const data = "application/json"
	call := func(client *http.Client, method, path string, body any) (int, http.Header, string) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		csrf := ""
		if method != http.MethodGet {
			csrf = e2eCSRFToken(t, client, proc.BaseURL)
		}
		return sessionShellRequest(t, client, method, proc.BaseURL+path, data, csrf, raw)
	}
	// step makes one request and records its response under name.
	step := func(name string, client *http.Client, method, path string, body any, wantStatus int, wantCode string) string {
		t.Helper()
		status, _, got := call(client, method, path, body)
		if status != wantStatus || (wantCode != "" && !strings.Contains(got, `"code":"`+wantCode+`"`)) {
			t.Fatalf("%s: %s %s = %d %s, want %d %s", name, method, path, status, got, wantStatus, wantCode)
		}
		if name != "" {
			live.record(t, name, status, got)
		}
		return got
	}
	login := func(client *http.Client, email, password string) {
		t.Helper()
		resp := e2eLoginClient(t, client, proc.BaseURL, email, password)
		if got := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", email, resp.StatusCode, got)
		}
	}
	requireMe := func(client *http.Client, wantStatus int, want string) {
		t.Helper()
		status, _, got := call(client, http.MethodGet, "/api/me", nil)
		if status != wantStatus || !strings.Contains(got, want) {
			t.Fatalf("GET /api/me = %d %s, want %d containing %s", status, got, wantStatus, want)
		}
	}
	page := func(client *http.Client, path string) (int, http.Header, string) {
		t.Helper()
		return sessionShellRequest(t, client, http.MethodGet, proc.BaseURL+path, html, "", nil)
	}
	mails := 0
	nextMail := func() harness.MailMessage {
		t.Helper()
		mails++
		msgs := smtp.WaitForMessages(mails)
		smtp.AssertNoMoreMessages(mails)
		return msgs[mails-1]
	}
	confirmationToken := func(m harness.MailMessage, to string) string {
		t.Helper()
		links := m.Links()
		if len(m.To) != 1 || m.To[0] != to || len(links) != 1 || !strings.HasPrefix(links[0], mailOrigin+"/change-email/confirm#") {
			t.Fatalf("confirmation mail to %v with links %v, want one /change-email/confirm link to %s", m.To, links, to)
		}
		return tokenFromLink(t, links[0])
	}

	// -- page shells ---------------------------------------------------------
	browser := independentWebClient(t)
	status, header, body := page(browser, "/change-email/confirm")
	if status != http.StatusOK || !strings.Contains(body, `id="root"`) {
		t.Fatalf("anonymous /change-email/confirm = %d %s, want the app shell", status, body)
	}
	if got := header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("/change-email/confirm Referrer-Policy = %q, want no-referrer", got)
	}
	for _, path := range []string{"/account/identity", "/account/profile", "/account/password", "/account/email"} {
		if status, header, _ = page(browser, path); status != http.StatusSeeOther || header.Get("Location") != "/login?return_to="+strings.ReplaceAll(path, "/", "%2F") {
			t.Errorf("anonymous %s = %d Location %q, want a safe redirect to sign-in", path, status, header.Get("Location"))
		}
	}
	if status, _, _ = page(browser, "/change-email/other"); status != http.StatusNotFound {
		t.Errorf("unknown /change-email path = %d, want the shell as a 404", status)
	}
	pendingClient := independentWebClient(t)
	login(pendingClient, accountMgmtPendingMail, loginFixturePassword)
	step("me_pending", pendingClient, http.MethodGet, "/api/me", nil, http.StatusOK, "")
	for _, path := range []string{"/account", "/account/identity", "/account/profile", "/account/password", "/account/email"} {
		if status, _, body = page(pendingClient, path); status != http.StatusOK || !strings.Contains(body, `id="root"`) {
			t.Errorf("pending %s = %d, want the shell", path, status)
		}
	}

	// -- display name --------------------------------------------------------
	login(browser, accountMgmtEmail, loginFixturePassword)
	step("csrf", browser, http.MethodGet, "/api/auth/csrf", nil, http.StatusOK, "")
	step("me", browser, http.MethodGet, "/api/me", nil, http.StatusOK, "")
	for _, path := range []string{"/account", "/account/identity", "/account/profile", "/account/password", "/account/email"} {
		if status, _, _ = page(browser, path); status != http.StatusOK {
			t.Errorf("verified %s = %d, want 200", path, status)
		}
	}
	step("profile_invalid_empty", browser, http.MethodPut, "/api/me/profile", map[string]string{"display_name": "   "}, http.StatusUnprocessableEntity, "")
	step("profile_invalid_long", browser, http.MethodPut, "/api/me/profile", map[string]string{"display_name": strings.Repeat("n", 81)}, http.StatusUnprocessableEntity, "")
	step("profile_updated", browser, http.MethodPut, "/api/me/profile", map[string]string{"display_name": `Renamed <i>Operator</i>`}, http.StatusOK, "")
	requireMe(browser, http.StatusOK, `"display_name":"Renamed \u003ci\u003eOperator\u003c/i\u003e"`) // markup stays text on the wire

	// -- email change: the request, the mail, and the unchanged identity -----
	step("email_wrong_password", browser, http.MethodPost, "/api/me/email", map[string]string{"new_email": accountMgmtNewEmail, "current_password": "not the password at all"}, http.StatusUnauthorized, "invalid_credentials")
	step("email_invalid_address", browser, http.MethodPost, "/api/me/email", map[string]string{"new_email": "not an address", "current_password": loginFixturePassword}, http.StatusUnprocessableEntity, "")
	step("email_missing_password", browser, http.MethodPost, "/api/me/email", map[string]string{"new_email": accountMgmtNewEmail, "current_password": ""}, http.StatusUnprocessableEntity, "")
	requireMe(browser, http.StatusOK, `"user_id":"`+accountMgmtUserID+`"`) // a wrong password does not end the session
	smtp.AssertNoMoreMessages(0)
	requestChange := func(name string, client *http.Client, to, password string) string {
		t.Helper()
		step(name, client, http.MethodPost, "/api/me/email", map[string]string{"new_email": to, "current_password": password}, http.StatusAccepted, "")
		return confirmationToken(nextMail(), to)
	}
	superseded := requestChange("email_requested", browser, accountMgmtNewEmail, loginFixturePassword)
	current := requestChange("", browser, accountMgmtNewEmail, loginFixturePassword)
	requireMe(browser, http.StatusOK, `"email":"`+accountMgmtEmail+`"`) // still the authoritative address

	public := independentWebClient(t)
	confirm := func(token string) (int, string) {
		t.Helper()
		status, _, got := call(public, http.MethodPost, "/api/auth/email/change-confirm", map[string]string{"token": token})
		return status, got
	}
	invalid := map[string]string{}
	requireInvalid := func(kind, token string) {
		t.Helper()
		status, got := confirm(token)
		if status != http.StatusUnprocessableEntity || !strings.Contains(got, `"code":"invalid_action"`) {
			t.Fatalf("%s confirmation token = %d %s, want 422 invalid_action", kind, status, got)
		}
		invalid[kind] = got
	}
	requireInvalid("superseded", superseded)
	requireInvalid("unknown", "not-a-token-this-server-ever-issued")

	status, got := confirm(current)
	if status != http.StatusNoContent || got != "" {
		t.Fatalf("confirmation = %d %q, want an empty 204", status, got)
	}
	live.record(t, "email_change_confirmed", status, got)
	if advisory := nextMail(); len(advisory.To) != 1 || advisory.To[0] != accountMgmtEmail || len(advisory.Links()) != 0 {
		t.Fatalf("advisory to %v with links %v, want one linkless message to the former address", advisory.To, advisory.Links())
	}
	requireInvalid("used", current)
	requireMe(browser, http.StatusUnauthorized, `"code":"authentication_required"`) // every old session is gone
	login(browser, accountMgmtNewEmail, loginFixturePassword)
	requireMe(browser, http.StatusOK, `"email":"`+accountMgmtNewEmail+`"`)

	// -- password -------------------------------------------------------------
	step("password_wrong_current", browser, http.MethodPut, "/api/me/password", map[string]string{"current_password": "not the password at all", "new_password": accountMgmtNewPassword}, http.StatusUnauthorized, "invalid_credentials")
	requireMe(browser, http.StatusOK, `"user_id":"`+accountMgmtUserID+`"`) // the session survives a wrong password
	step("password_too_short", browser, http.MethodPut, "/api/me/password", map[string]string{"current_password": loginFixturePassword, "new_password": "too short"}, http.StatusUnprocessableEntity, "")
	status, _, got = call(browser, http.MethodPut, "/api/me/password", map[string]string{"current_password": loginFixturePassword, "new_password": accountMgmtNewPassword})
	if status != http.StatusNoContent || got != "" {
		t.Fatalf("password change = %d %q, want an empty 204", status, got)
	}
	live.record(t, "password_changed", status, got)
	step("me_revoked", browser, http.MethodGet, "/api/me", nil, http.StatusUnauthorized, "authentication_required") // the old session is rejected
	if resp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, accountMgmtNewEmail, loginFixturePassword); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login with the replaced password = %d, want 401", resp.StatusCode)
	}
	login(browser, accountMgmtNewEmail, accountMgmtNewPassword) // spaces kept exactly

	// -- an expired confirmation token ----------------------------------------
	expired := requestChange("", browser, accountMgmtOtherNew, accountMgmtNewPassword)
	clock.Set(t, now+31*60) // the link lives 30 minutes
	requireInvalid("expired", expired)
	// Used, expired, superseded and unknown are one answer.
	for kind, got := range invalid {
		if got != invalid["used"] {
			t.Errorf("%s token answered %s, want exactly the used token's answer %s", kind, got, invalid["used"])
		}
	}
	live.record(t, "email_change_invalid_action", http.StatusUnprocessableEntity, invalid["used"])

	// -- no mail configured: the request is refused, nothing is sent ----------
	proc.Stop()
	proc = w.StartWeb(t, withClock(nil))
	noMail := independentWebClient(t)
	login(noMail, accountMgmtOtherEmail, loginFixturePassword)
	step("email_unavailable", noMail, http.MethodPost, "/api/me/email", map[string]string{"new_email": "unsent-191@example.com", "current_password": loginFixturePassword}, http.StatusServiceUnavailable, "unavailable")
	smtp.AssertNoMoreMessages(mails)

	live.require(t)
}
