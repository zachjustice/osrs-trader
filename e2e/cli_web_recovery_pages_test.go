package e2e

// The server behavior the public recovery pages rely on --
// /forgot-password, /reset-password, /reactivate and the verification
// resend -- against the compiled `flip web` over real HTTPS with SMTP
// capture, and the producer of web/tests/fixtures/recovery-responses.json,
// which web/tests/recovery.pw.js imports instead of hand-written literals
// (page_fixtures_test.go) -- and resend-responses.json for the verification
// resend. Regenerate the files with
//
//	cd e2e && go test . -run TestWebRecovery -update

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	recoveryVerifiedID    = "19319319-3193-4193-8193-193193193193"
	recoveryVerifiedEmail = "recover@example.com"
	recoveryPendingID     = "19419419-4194-4194-8194-194194194194"
	recoveryPendingEmail  = "recover-pending@example.com"
	recoveryNewPassword   = "  a recovered password with spaces  "
)

func recoveryFixtures(file string) *pageFixtures {
	return newPageFixtures(file, map[string]string{"csrf_token": "fixture-csrf-token"})
}

func requireRecoveryShell(t *testing.T, proc *harness.WebProcess, path string) {
	t.Helper()
	resp := mustGet(t, proc, path)
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `id="root"`) {
		t.Errorf("GET %s = %d, want the app shell: %s", path, resp.StatusCode, body)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("GET %s Referrer-Policy = %q, want no-referrer", path, got)
	}
}

// postRecovery posts a public JSON body and returns status, headers and body.
func postRecovery(t *testing.T, proc *harness.WebProcess, path string, body []byte) (int, http.Header, string) {
	t.Helper()
	resp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, path, body)
	return resp.StatusCode, resp.Header, readAndClose(t, resp)
}

func TestWebRecoveryPagesResetPassword(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, recoveryVerifiedID, recoveryVerifiedEmail, "active", true)
	proc, smtp := startWebWithMail(t, w)
	live := recoveryFixtures("recovery-responses.json")

	for _, path := range []string{"/forgot-password", "/reset-password", "/reactivate"} {
		requireRecoveryShell(t, proc, path)
	}

	csrf := mustGet(t, proc, "/api/auth/csrf")
	live.record(t, "csrf", csrf.StatusCode, readAndClose(t, csrf))

	before := independentWebClient(t)
	if resp := e2eLoginClient(t, before, proc.BaseURL, recoveryVerifiedEmail, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}

	// Known and unknown addresses are answered byte for byte alike.
	status, _, known := postRecovery(t, proc, "/api/auth/password/reset-request", resetRequestBody(recoveryVerifiedEmail))
	if status != http.StatusAccepted {
		t.Fatalf("reset-request (known) = %d: %s", status, known)
	}
	live.record(t, "reset_request", status, known)
	status, _, unknown := postRecovery(t, proc, "/api/auth/password/reset-request", resetRequestBody("nobody-here@example.com"))
	if status != http.StatusAccepted || unknown != known {
		t.Fatalf("reset-request (unknown) = %d %s, want the known address's 202 %s", status, unknown, known)
	}
	status, _, body := postRecovery(t, proc, "/api/auth/password/reset-request", resetRequestBody("not an address"))
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("reset-request (invalid) = %d: %s", status, body)
	}
	live.record(t, "reset_request_invalid", status, body)

	first := tokenFromLink(t, smtp.WaitForMessages(1)[0].Links()[0])
	// A second request supersedes the first link.
	if status, _, body = postRecovery(t, proc, "/api/auth/password/reset-request", resetRequestBody(recoveryVerifiedEmail)); status != http.StatusAccepted {
		t.Fatalf("second reset-request = %d: %s", status, body)
	}
	msgs := smtp.WaitForMessages(2)
	smtp.AssertNoMoreMessages(2)
	token := tokenFromLink(t, msgs[1].Links()[0])
	if !strings.HasPrefix(msgs[1].Links()[0], mailOrigin+"/reset-password#") {
		t.Fatalf("reset link = %q, want the configured origin's /reset-password", msgs[1].Links()[0])
	}

	// Superseded, unknown, expired and (below) used tokens are one answer.
	const password = "a perfectly fine new password"
	status, _, unusable := postRecovery(t, proc, "/api/auth/password/reset", resetBody(first, password))
	if status != http.StatusUnprocessableEntity || !strings.Contains(unusable, `"code":"invalid_action"`) {
		t.Fatalf("superseded token = %d %s, want 422 invalid_action", status, unusable)
	}
	live.record(t, "reset_invalid_action", status, unusable)
	expired := seedResetAction(t, w, recoveryVerifiedID, 0, 0)
	for name, tok := range map[string]string{"expired": expired, "unknown": "not-a-real-token"} {
		if status, _, body = postRecovery(t, proc, "/api/auth/password/reset", resetBody(tok, password)); status != http.StatusUnprocessableEntity || body != unusable {
			t.Errorf("%s token = %d %s, want %s", name, status, body, unusable)
		}
	}

	// A password outside the bounds is refused without spending the token.
	status, _, body = postRecovery(t, proc, "/api/auth/password/reset", resetBody(token, "too short"))
	if status != http.StatusUnprocessableEntity || strings.Contains(body, "invalid_action") {
		t.Fatalf("short password = %d %s, want a 422 field error", status, body)
	}
	live.record(t, "reset_password_short", status, body)

	status, _, body = postRecovery(t, proc, "/api/auth/password/reset", resetBody(token, recoveryNewPassword))
	if status != http.StatusNoContent {
		t.Fatalf("reset = %d: %s", status, body)
	}
	live.record(t, "reset", status, body)
	if status, _, body = postRecovery(t, proc, "/api/auth/password/reset", resetBody(token, recoveryNewPassword)); status != http.StatusUnprocessableEntity || body != unusable {
		t.Errorf("used token = %d %s, want %s", status, body, unusable)
	}

	if resp, err := before.Get(proc.BaseURL + "/api/me"); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("session from before the reset = %d, want 401: %s", resp.StatusCode, body)
	}
	if resp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, recoveryVerifiedEmail, recoveryNewPassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login with the new password = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}

	live.require(t)
}

func TestWebRecoveryPagesResendVerification(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, recoveryPendingID, recoveryPendingEmail, "pending", false)
	proc, smtp := startWebWithMail(t, w)
	live := recoveryFixtures("resend-responses.json")
	csrf := mustGet(t, proc, "/api/auth/csrf")
	live.record(t, "csrf", csrf.StatusCode, readAndClose(t, csrf))

	browser := independentWebClient(t)
	login := e2eLoginClient(t, browser, proc.BaseURL, recoveryPendingEmail, loginFixturePassword)
	if body := readAndClose(t, login); login.StatusCode != http.StatusOK {
		t.Fatalf("pending sign-in = %d: %s", login.StatusCode, body)
	}
	known := func() (int, http.Header, string) {
		resp := e2ePostJSON(t, browser, proc.BaseURL, "/api/auth/email/verification", resetRequestBody(recoveryPendingEmail))
		return resp.StatusCode, resp.Header, readAndClose(t, resp)
	}
	status, _, pending := known()
	if status != http.StatusAccepted {
		t.Fatalf("resend (pending) = %d: %s", status, pending)
	}
	if status, _, body := postRecovery(t, proc, "/api/auth/email/verification", resetRequestBody("nobody-here@example.com")); status != http.StatusAccepted || body != pending {
		t.Fatalf("resend (unknown) = %d %s, want %s", status, body, pending)
	}
	msgs := smtp.WaitForMessages(1)
	smtp.AssertNoMoreMessages(1)
	if !strings.HasPrefix(msgs[0].Links()[0], mailOrigin+"/verify-email#") {
		t.Fatalf("verification link = %q", msgs[0].Links()[0])
	}
	status, _, body := postRecovery(t, proc, "/api/auth/email/verification", resetRequestBody("not an address"))
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("resend (invalid) = %d: %s", status, body)
	}
	known()
	status, headers, limited := known()
	if status != http.StatusTooManyRequests || headers.Get("Retry-After") == "" {
		t.Fatalf("fourth resend = %d %v %s, want 429 with Retry-After", status, headers, limited)
	}
	// A second browser's signup leaves only the mailbox owner able to say
	// which password to activate. The server sends nothing more this hour,
	// so mark the Account as that signup would.
	func() {
		db := harness.OpenJournalDB(t, w.JournalPath())
		defer db.Close()
		if _, err := db.Exec(`UPDATE users SET activation_needs_password = 1 WHERE user_id = ?`, recoveryPendingID); err != nil {
			t.Fatal(err)
		}
	}()
	newest := smtp.WaitForMessages(2)[1]
	status, _, needsPassword := postRecovery(t, proc, "/api/auth/email/verify", verifyRequestBody(tokenFromLink(t, newest.Links()[0])))
	if status != http.StatusUnprocessableEntity || !strings.Contains(needsPassword, `"code":"password_required"`) {
		t.Fatalf("verify = %d %s, want 422 password_required", status, needsPassword)
	}
	live.record(t, "verify_password_required", status, needsPassword)
	live.record(t, "verification_resend", http.StatusAccepted, pending)
	live.record(t, "verification_resend_invalid", http.StatusUnprocessableEntity, body)
	// Retry-After counts down in real time, so the recorded 429 omits it.
	live.record(t, "verification_resend_limited", http.StatusTooManyRequests, limited)
	live.require(t)
}
