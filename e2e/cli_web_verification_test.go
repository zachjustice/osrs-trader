package e2e

// Issue #77: POST /api/auth/email/verification, the standalone resend, driven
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

	"github.com/zachjustice/osrs-trader/e2e/harness"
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
func TestWebVerificationResendSupersedesAcrossARestart(t *testing.T) {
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

	// A DIFFERENT, unauthenticated client asks, in the address's stored
	// spelling re-cased: the resend is matched on the normalized key.
	resendClient := independentWebClient(t)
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
	if subject := second.Subject(); subject != "Verify your email address" {
		t.Errorf("subject = %q", subject)
	}
	links := second.Links()
	if len(links) != 1 {
		t.Fatalf("message carries %d links, want 1: %s", len(links), second.Data)
	}
	if !strings.HasPrefix(links[0], mailOrigin+"/verify-email#") {
		t.Fatalf("link = %q, want the CONFIGURED origin's verify page, not the request host (%s)",
			links[0], proc.BaseURL)
	}
	if tokenFromLink(t, links[0]) == firstToken {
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
	if superseded.expiresAtMs > fresh.createdAtMs {
		t.Errorf("the pre-restart action still expires at %d, after the resend was issued at %d",
			superseded.expiresAtMs, fresh.createdAtMs)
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
}

// TestWebVerificationRevealsNothingAboutAnyAddress pins the enumeration
// contract at the process boundary, together with the request-grammar
// refusals: none of those consumes the send budget, so they fit in the same
// instance.
func TestWebVerificationRevealsNothingAboutAnyAddress(t *testing.T) {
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
