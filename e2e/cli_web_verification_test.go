package e2e

// POST /api/auth/email/verification, the standalone resend, driven
// end to end against the compiled `flip web` binary over real HTTPS with the
// real SMTP capture server.
//
// internal/tradelog/web/verification_api_test.go already covers the handler's
// branches against a hermetic Sink. What only a compiled-process test can pin
// is the rest of the chain: that a real deployment's FLIP_MAIL_* settings
// reach a real authenticated TLS SMTP conversation, that the link is built
// from the CONFIGURED origin rather than the request host, that the pending
// Account and its action survive a process restart so the resend supersedes a
// link issued by an earlier process, and that a deployment with no transport
// refuses the route outright.
//
// The same constraint shapes the split as in cli_web_registration_test.go:
// the send budget is three per rolling hour per client address, every request
// here arrives from 127.0.0.1, and the limiter lives in the process -- so each
// test gets its own `flip web` instance and spends at most three sends in it.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func verificationRequestBody(email string) []byte {
	b, _ := json.Marshal(map[string]string{"email": email})
	return b
}

// requestVerificationAt submits one resend through client and returns the
// status and body.
func requestVerificationAt(t *testing.T, client *http.Client, baseURL, email string) (int, string) {
	t.Helper()
	resp := e2ePostJSON(t, client, baseURL, "/api/auth/email/verification", verificationRequestBody(email))
	return resp.StatusCode, readAndClose(t, resp)
}

// TestWebVerificationResendSupersedesAcrossARestart is the journey somebody
// takes when the registration message never arrived: register, restart the
// deployment, ask again, and receive a fresh link that kills the first.
//
// "Kills" is observed at the redemption endpoint, not merely inferred from
// the superseded action's row: the pre-restart token is
// submitted to POST /api/auth/email/verify and refused, and only the newest
// link activates the Account.
func TestWebVerificationResendSupersedesAcrossARestart(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	const newAddress = "Resend.Registrant@example.com"
	client := independentWebClient(t)
	if status, body := registerAt(t, client, proc.BaseURL, newAddress, registerPassword, "Resend Registrant"); status != http.StatusAccepted {
		t.Fatalf("POST /api/auth/register = %d, want 202: %s", status, body)
	}
	firstToken := tokenFromLink(t, smtp.WaitForMessages(1)[0].Links()[0])

	// The pending Account and its action live in journal.db, not in the
	// process: supersession across the restart is only observable if the
	// first action survived it.
	proc.Stop()
	proc = w.StartWeb(t, smtp.MailEnv(mailOrigin))

	// The original signup browser asks, in the address's stored
	// spelling re-cased: the resend is matched on the normalized key.
	resendClient := client
	status, body := requestVerificationAt(t, resendClient, proc.BaseURL, strings.ToUpper(newAddress))
	if status != http.StatusAccepted {
		t.Fatalf("POST /api/auth/email/verification = %d, want 202: %s", status, body)
	}
	var accepted struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &accepted); err != nil || accepted.Message == "" {
		t.Fatalf("202 body is not a Message: %s", body)
	}
	// Asking for a link is not signing in.
	for _, c := range resendClient.Jar.Cookies(mustParseURL(t, proc.BaseURL)) {
		if c.Name == "__Host-flip_session" && c.Value != "" {
			t.Errorf("the resend issued a session cookie: %+v", c)
		}
	}

	second := smtp.WaitForMessages(2)[1]
	smtp.AssertNoMoreMessages(2)
	if len(second.To) != 1 || second.To[0] != newAddress {
		t.Fatalf("envelope recipients = %v, want only the address on file %q", second.To, newAddress)
	}
	links := second.Links()
	if len(links) != 1 {
		t.Fatalf("message carries %d links, want 1: %s", len(links), second.Data)
	}
	if !strings.HasPrefix(links[0], mailOrigin+"/verify-email#") {
		t.Fatalf("link = %q, want the CONFIGURED origin's verify page, not the request host (%s)",
			links[0], proc.BaseURL)
	}
	freshToken := tokenFromLink(t, links[0])
	if freshToken == firstToken {
		t.Error("the resend re-sent the registration's token, want a freshly issued action")
	}

	_, actions := verifyActionsFor(t, w, newAddress)
	if len(actions) != 2 {
		t.Fatalf("verify_email actions = %d, want 2: the pre-restart action survived", len(actions))
	}
	superseded, fresh := actions[0], actions[1]
	if superseded.consumedAtMs != nil || fresh.consumedAtMs != nil {
		t.Errorf("an action is consumed before anybody verified: %+v %+v", superseded, fresh)
	}
	if !superseded.superseded || fresh.superseded {
		t.Errorf("supersession = %v (pre-restart) and %v (resend), want only the pre-restart action superseded",
			superseded.superseded, fresh.superseded)
	}
	const dayMs = int64(24 * 60 * 60 * 1000)
	if fresh.expiresAtMs-fresh.createdAtMs != dayMs {
		t.Errorf("the fresh action lives %dms, want the documented %dms",
			fresh.expiresAtMs-fresh.createdAtMs, dayMs)
	}

	// The Account itself is untouched: still pending, still holding the
	// password its registration chose.
	signedIn := independentWebClient(t)
	loginResp := e2eLoginClient(t, signedIn, proc.BaseURL, newAddress, registerPassword)
	if loginBody := readAndClose(t, loginResp); loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login after the resend = %d, want 200: %s", loginResp.StatusCode, loginBody)
	}
	_, meRaw := e2eGetJSON(t, signedIn, proc.BaseURL, "/api/me")
	if !contains(meRaw, `"status":"pending"`) || !contains(meRaw, `"email_verified":false`) {
		t.Errorf("/api/me = %s, want a still-pending, still-unverified Account", meRaw)
	}

	// The pre-restart link is dead at the endpoint that would consume it, and
	// says no more about WHY than any other unusable token does.
	deadLink := independentWebClient(t)
	deadStatus, deadBody := verifyAt(t, deadLink, proc.BaseURL, firstToken)
	if deadStatus != http.StatusUnprocessableEntity || !contains(deadBody, `"code":"invalid_action"`) {
		t.Errorf("redeeming the superseded link = %d %s, want 422 invalid_action", deadStatus, deadBody)
	}

	// That refusal burned nothing: both actions are still unconsumed, and the
	// Account is still pending.
	_, afterRefusal := verifyActionsFor(t, w, newAddress)
	if len(afterRefusal) != 2 {
		t.Fatalf("verify_email actions after the refusal = %d, want 2", len(afterRefusal))
	}
	for i, action := range afterRefusal {
		if action.consumedAtMs != nil {
			t.Errorf("action %d was consumed by a refused redemption: %+v", i, action)
		}
	}

	// Only the newest link works, and it activates the Account the resend
	// named.
	liveStatus, liveBody := verifyAt(t, independentWebClient(t), proc.BaseURL, freshToken)
	if liveStatus != http.StatusOK {
		t.Fatalf("redeeming the resent link = %d, want 200: %s", liveStatus, liveBody)
	}
	if resp, body := e2eGetJSON(t, signedIn, proc.BaseURL, "/api/me"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("pending session survived activation = %d: %s", resp.StatusCode, body)
	}
	loginResp = e2eLoginClient(t, signedIn, proc.BaseURL, newAddress, registerPassword)
	if body := readAndClose(t, loginResp); loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login after verification = %d: %s", loginResp.StatusCode, body)
	}
	_, verifiedRaw := e2eGetJSON(t, signedIn, proc.BaseURL, "/api/me")
	if !contains(verifiedRaw, `"status":"active"`) || !contains(verifiedRaw, `"email_verified":true`) {
		t.Errorf("/api/me = %s, want an active, verified Account", verifiedRaw)
	}

	// None of the redemptions -- refused or accepted -- sent anything.
	smtp.AssertNoMoreMessages(2)
}

// TestWebVerificationRevealsNothingAboutAnyAddress pins the enumeration
// contract at the process boundary, together with the request-grammar
// refusals: none of those consumes the send budget, so they fit in the same
// instance.
func TestWebVerificationRevealsNothingAboutAnyAddress(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	client := independentWebClient(t)
	absentStatus, absentBody := requestVerificationAt(t, client, proc.BaseURL, "verify-nobody@example.com")
	if absentStatus != http.StatusAccepted {
		t.Fatalf("an address nobody holds = %d, want 202: %s", absentStatus, absentBody)
	}
	activeStatus, activeBody := requestVerificationAt(t, client, proc.BaseURL, registerExistingMail)
	if activeStatus != absentStatus || activeBody != absentBody {
		t.Errorf("an active Account's address answers %d %s, want the unknown address's %d %s",
			activeStatus, activeBody, absentStatus, absentBody)
	}

	// Neither was mailed anything, and no Account was created for the
	// address nobody holds.
	smtp.AssertNoMoreMessages(0)
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var users, actions int
	if err := db.QueryRow(`SELECT count(*) FROM users`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if users != 1 {
		t.Errorf("users rows = %d, want only the seeded Account: this route creates nothing", users)
	}
	if err := db.QueryRow(`SELECT count(*) FROM account_actions`).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if actions != 0 {
		t.Errorf("account_actions rows = %d, want 0: nothing was issued for either address", actions)
	}

	// The existing Account still signs in, unchanged.
	existing := independentWebClient(t)
	if resp := e2eLoginClient(t, existing, proc.BaseURL, registerExistingMail, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Errorf("the existing Account's login = %d, want 200", resp.StatusCode)
	}

	// Refusals, none of which may spend budget or write anything.
	for _, tc := range []struct {
		name string
		path string
		body []byte
		want int
	}{
		{"an owner selector in the query", "/api/auth/email/verification?user_id=" + registerExistingUser,
			verificationRequestBody("verify-query@example.com"), http.StatusUnprocessableEntity},
		{"an unknown member", "/api/auth/email/verification",
			[]byte(`{"email":"verify-unknown@example.com","user_id":"` + registerExistingUser + `"}`),
			http.StatusUnprocessableEntity},
		{"a malformed address", "/api/auth/email/verification",
			verificationRequestBody("not-an-address"), http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := e2ePostJSON(t, client, proc.BaseURL, tc.path, tc.body)
			if body := readAndClose(t, resp); resp.StatusCode != tc.want {
				t.Errorf("POST %s = %d, want %d: %s", tc.path, resp.StatusCode, tc.want, body)
			}
		})
	}

	// CSRF is required, like every other public mutation.
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/email/verification",
		strings.NewReader(string(verificationRequestBody("verify-nocsrf@example.com"))))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	noCSRF, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST without CSRF: %v", err)
	}
	if body := readAndClose(t, noCSRF); noCSRF.StatusCode != http.StatusForbidden {
		t.Errorf("a resend without a CSRF token = %d, want 403: %s", noCSRF.StatusCode, body)
	}
	smtp.AssertNoMoreMessages(0)
}

// TestWebVerificationIsUnavailableWithoutMailConfiguration pins the same
// precondition registration has, at the compiled binary: the deployment still
// starts and serves everything else, and nothing is issued that could never
// be delivered.
func TestWebVerificationIsUnavailableWithoutMailConfiguration(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	proc := w.StartWeb(t, nil)

	client := independentWebClient(t)
	status, body := requestVerificationAt(t, client, proc.BaseURL, registerExistingMail)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/auth/email/verification with no mail configured = %d, want 503: %s", status, body)
	}
	if !contains(body, `"code":"unavailable"`) {
		t.Errorf("body does not carry the unavailable code: %s", body)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var actions int
	if err := db.QueryRow(`SELECT count(*) FROM account_actions`).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if actions != 0 {
		t.Errorf("account_actions rows = %d, want 0", actions)
	}
}

// -- redemption: POST /api/auth/email/verify --------------------------------

func verifyRequestBody(token string) []byte {
	b, _ := json.Marshal(map[string]string{"token": token})
	return b
}

// verifyAt redeems one token through client and returns the status and body.
func verifyAt(t *testing.T, client *http.Client, baseURL, token string) (int, string) {
	t.Helper()
	resp := e2ePostJSON(t, client, baseURL, "/api/auth/email/verify", verifyRequestBody(token))
	return resp.StatusCode, readAndClose(t, resp)
}

// A pending sign-in may belong to a different person than the mailbox.
// Repeat registration in the mailbox owner's browser, restart the process
// and prove only the password chosen from the mailbox grants access.
func TestWebVerifyGivesOnlyTheMailboxOwnerAccess(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	const newAddress = "Verify.Registrant@example.com"
	pending := independentWebClient(t)
	if status, body := registerAt(t, pending, proc.BaseURL, newAddress, registerPassword, "Verify Registrant"); status != http.StatusAccepted {
		t.Fatalf("POST /api/auth/register = %d, want 202: %s", status, body)
	}
	smtp.WaitForMessages(1)
	opener := independentWebClient(t)
	const repeated = "password submitted on registration retry"
	if status, body := registerAt(t, opener, proc.BaseURL, strings.ToUpper(newAddress), repeated, "Mailbox Owner"); status != http.StatusAccepted {
		t.Fatalf("repeated registration = %d: %s", status, body)
	}
	links := smtp.WaitForMessages(2)[1].Links()
	if len(links) != 1 || !strings.HasPrefix(links[0], mailOrigin+"/verify-email#") {
		t.Fatalf("verification link = %v, want one at the configured origin's verify page", links)
	}
	// The token is in the FRAGMENT, which is where the SPA reads it from and
	// what keeps it out of the request line of any GET.
	token := tokenFromLink(t, links[0])

	login := func(browser *http.Client, password string, want int) {
		t.Helper()
		resp := e2eLoginClient(t, browser, proc.BaseURL, newAddress, password)
		if body := readAndClose(t, resp); resp.StatusCode != want {
			t.Fatalf("login = %d, want %d: %s", resp.StatusCode, want, body)
		}
	}
	login(opener, repeated, http.StatusUnauthorized)
	login(pending, registerPassword, http.StatusOK)
	if resp, body := e2eGetJSON(t, pending, proc.BaseURL, "/api/offers"); resp.StatusCode != http.StatusForbidden ||
		!contains(body, `"code":"email_verification_required"`) {
		t.Fatalf("a pending session's GET /api/offers = %d %s, want email_verification_required",
			resp.StatusCode, body)
	}

	reset := e2ePostJSON(t, pending, proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(newAddress))
	if body := readAndClose(t, reset); reset.StatusCode != http.StatusAccepted {
		t.Fatalf("requesting a pending reset = %d: %s", reset.StatusCode, body)
	}
	resetToken := tokenFromLink(t, smtp.WaitForMessages(3)[2].Links()[0])

	proc.Stop()
	proc = w.StartWeb(t, smtp.MailEnv(mailOrigin))
	if resp, body := e2eGetJSON(t, pending, proc.BaseURL, "/api/me"); resp.StatusCode != http.StatusOK || !contains(body, `"status":"pending"`) {
		t.Fatalf("original session after restart = %d: %s", resp.StatusCode, body)
	}

	status, body := verifyAt(t, opener, proc.BaseURL, token)
	if status != http.StatusUnprocessableEntity || !contains(body, `"code":"password_required"`) {
		t.Fatalf("verifying competing signups = %d %s, want 422 password_required", status, body)
	}
	const chosen = "password chosen from the mailbox"
	verify := e2ePostJSON(t, opener, proc.BaseURL, "/api/auth/email/verify", resetBody(token, chosen))
	if body = readAndClose(t, verify); verify.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/auth/email/verify = %d, want 200: %s", verify.StatusCode, body)
	}
	var verified struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &verified); err != nil || verified.Message == "" {
		t.Fatalf("200 body is not a Message: %s", body)
	}
	// Verifying is not signing in.
	for _, c := range opener.Jar.Cookies(mustParseURL(t, proc.BaseURL)) {
		if c.Name == "__Host-flip_session" && c.Value != "" {
			t.Errorf("the redemption issued a session cookie: %+v", c)
		}
	}
	// And it sends nothing.
	smtp.AssertNoMoreMessages(3)

	// The durable record: active, verification time stamped, link burned.
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var status2, role string
	var verifiedAtMs *int64
	if err := db.QueryRow(`SELECT status, role, email_verified_at_ms FROM users WHERE email_key = ?`,
		strings.ToLower(newAddress)).Scan(&status2, &role, &verifiedAtMs); err != nil {
		t.Fatalf("read the verified Account: %v", err)
	}
	if status2 != "active" || verifiedAtMs == nil || role != "user" {
		t.Errorf("Account = status %q role %q verified_at %v, want an active, verified user", status2, role, verifiedAtMs)
	}
	_, actions := verifyActionsFor(t, w, newAddress)
	if len(actions) != 2 || actions[0].consumedAtMs != nil || actions[1].consumedAtMs == nil {
		t.Errorf("verify_email actions = %+v, want only the latest link consumed", actions)
	}

	for _, browser := range []*http.Client{pending, opener} {
		if resp, body := e2eGetJSON(t, browser, proc.BaseURL, "/api/me"); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("before fresh sign-in = %d, want 401: %s", resp.StatusCode, body)
		}
	}
	for path, payload := range map[string][]byte{
		"/api/auth/email/verify":   verifyRequestBody(token),
		"/api/auth/password/reset": resetBody(resetToken, registerPassword),
	} {
		resp := e2ePostJSON(t, pending, proc.BaseURL, path, payload)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity || !contains(body, `"code":"invalid_action"`) {
			t.Errorf("%s with an earlier link = %d %s, want 422 invalid_action", path, resp.StatusCode, body)
		}
	}
	login(pending, registerPassword, http.StatusUnauthorized)
	login(opener, repeated, http.StatusUnauthorized)
	login(opener, chosen, http.StatusOK)
	if resp, body := e2eGetJSON(t, opener, proc.BaseURL, "/api/offers"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /api/offers before connecting a Character = %d, want 404: %s", resp.StatusCode, body)
	}
	_, meRaw := e2eGetJSON(t, opener, proc.BaseURL, "/api/me")
	if !contains(meRaw, `"status":"active"`) || !contains(meRaw, `"email_verified":true`) {
		t.Errorf("/api/me = %s, want an active, verified Account", meRaw)
	}
}

// TestWebVerifyRefusesEveryUnusableTokenIdentically pins the generic refusal
// and the request grammar at the process boundary. None of these sends mail,
// so they share one instance -- but they do share the redemption budget, so
// the table is kept inside its burst.
func TestWebVerifyRefusesEveryUnusableTokenIdentically(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	// A pending Account holding a live link, so a refusal can be shown not to
	// have burned it.
	const newAddress = "verify-refusals@example.com"
	client := independentWebClient(t)
	if status, body := registerAt(t, client, proc.BaseURL, newAddress, registerPassword, "Refusals"); status != http.StatusAccepted {
		t.Fatalf("POST /api/auth/register = %d, want 202: %s", status, body)
	}
	token := tokenFromLink(t, smtp.WaitForMessages(1)[0].Links()[0])

	unknownStatus, unknownBody := verifyAt(t, client, proc.BaseURL, strings.Repeat("A", len(token)))
	if unknownStatus != http.StatusUnprocessableEntity || !contains(unknownBody, `"code":"invalid_action"`) {
		t.Fatalf("an unknown token = %d, want 422 invalid_action: %s", unknownStatus, unknownBody)
	}
	for _, tc := range []struct {
		name  string
		token string
	}{
		{"a token that is not even this system's spelling", "not-a-token"},
		{"an empty token", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := verifyAt(t, client, proc.BaseURL, tc.token)
			if status != unknownStatus || body != unknownBody {
				t.Errorf("%s answers %d %s, want the unknown token's %d %s",
					tc.name, status, body, unknownStatus, unknownBody)
			}
		})
	}

	for _, tc := range []struct {
		name string
		path string
		body []byte
		want int
	}{
		{"an owner selector in the query", "/api/auth/email/verify?user_id=" + registerExistingUser,
			verifyRequestBody(token), http.StatusUnprocessableEntity},
		{"the token as a query parameter", "/api/auth/email/verify?token=" + token,
			nil, http.StatusUnprocessableEntity},
		{"an unknown member", "/api/auth/email/verify",
			[]byte(`{"token":"` + token + `","user_id":"` + registerExistingUser + `"}`),
			http.StatusUnprocessableEntity},
		{"a short password", "/api/auth/email/verify",
			resetBody(token, "too short"),
			http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := e2ePostJSON(t, client, proc.BaseURL, tc.path, tc.body)
			if body := readAndClose(t, resp); resp.StatusCode != tc.want {
				t.Errorf("POST %s = %d, want %d: %s", tc.path, resp.StatusCode, tc.want, body)
			}
		})
	}

	// CSRF is required, like every other public mutation.
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/email/verify",
		strings.NewReader(string(verifyRequestBody(token))))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	noCSRF, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST without CSRF: %v", err)
	}
	if body := readAndClose(t, noCSRF); noCSRF.StatusCode != http.StatusForbidden {
		t.Errorf("a redemption without a CSRF token = %d, want 403: %s", noCSRF.StatusCode, body)
	}

	// Nothing above redeemed anything: the Account is still pending and its
	// link still works.
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var status string
	if err := db.QueryRow(`SELECT status FROM users WHERE email_key = ?`, newAddress).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "pending" {
		t.Errorf("status = %q, want pending: a refused request must redeem nothing", status)
	}
	if got, body := verifyAt(t, client, proc.BaseURL, token); got != http.StatusOK {
		t.Errorf("the token after every refusal = %d, want 200: %s", got, body)
	}
	smtp.AssertNoMoreMessages(1)
}

// TestWebVerifyIsRateLimited pins the public redemption budget at the running
// server, where the limiter registry actually lives -- and shows it is not a
// mail send budget, since no message was ever involved.
func TestWebVerifyIsRateLimited(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	client := independentWebClient(t)
	const burst = 10
	unusable := strings.Repeat("A", 43)
	for i := 1; i <= burst; i++ {
		if status, body := verifyAt(t, client, proc.BaseURL, unusable); status != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d = %d, want 422: %s", i, status, body)
		}
	}
	status, body := verifyAt(t, client, proc.BaseURL, unusable)
	if status != http.StatusTooManyRequests {
		t.Fatalf("attempt %d = %d, want 429: %s", burst+1, status, body)
	}
	if !contains(body, `"code":"rate_limited"`) {
		t.Errorf("429 body does not carry rate_limited: %s", body)
	}
	smtp.AssertNoMoreMessages(0)
}
