package e2e

// POST /api/auth/password/reset-request and POST /api/auth/password/reset,
// driven end to end against the compiled `flip web` binary over real HTTPS,
// with a real SMTP capture server (harness/smtp.go) receiving the mail the
// process actually sends.
//
// internal/tradelog/web/password_reset_api_test.go already covers the
// handlers' own logic against a hermetic in-process Sink. What only a
// compiled-process test can pin is the rest of the chain: that a real
// deployment's FLIP_MAIL_* configuration reaches a real authenticated TLS
// SMTP conversation, that the link in the delivered message is built from
// the configured origin, that a pending reset action lives in journal.db
// across a process restart, that a redeemed token really replaces the
// credential at the login boundary, and the rate limiter's real Retry-After
// behavior.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
)

const (
	resetUserA = "e2000000-0000-4000-8000-0000000078a1"
	resetUserB = "e2000000-0000-4000-8000-0000000078b2"
	resetMailA = "reset-a@example.com"
	resetMailB = "reset-b@example.com"
)

func seedPasswordResetWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, resetUserA, resetMailA, "active", true)
	seedLoginFixture(t, w, resetUserB, resetMailB, "active", true)
	return w
}

func resetRequestBody(email string) []byte {
	b, _ := json.Marshal(map[string]string{"email": email})
	return b
}

func resetBody(token, newPassword string) []byte {
	b, _ := json.Marshal(map[string]string{"token": token, "new_password": newPassword})
	return b
}

// mintActionToken returns a fresh 32-byte random token in the same base64url
// unpadded spelling internal/auth.NewActionToken produces, and the lowercase
// hex SHA-256 digest internal/auth.ActionToken.Hash stores -- both computed
// with the standard library only, since e2e does not depend on this
// repository's internal packages (see cli_web_login_test.go's package doc
// comment). The algorithm itself is documented, public behavior
// (internal/auth/action.go's ActionToken.Hash doc comment), not a secret.
func mintActionToken(t *testing.T) (token, hash string) {
	t.Helper()
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("generate token: %v", err)
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	return token, hex.EncodeToString(sum[:])
}

// seedResetAction inserts one account_actions row directly, bypassing the
// HTTP request endpoint, so a test can pin an EXACT expiry boundary the
// wall-clock-driven request endpoint cannot reliably produce.
func seedResetAction(t *testing.T, w *harness.Workdir, userID string, createdAtMs, expiresAtMs int64) string {
	t.Helper()
	token, hash := mintActionToken(t)
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO account_actions
		(action_id, user_id, token_hash, purpose, target_email, target_email_key, created_at_ms, expires_at_ms, consumed_at_ms)
		VALUES (lower(hex(randomblob(16))), ?, ?, 'reset_password', NULL, NULL, ?, ?, NULL)`,
		userID, hash, createdAtMs, expiresAtMs); err != nil {
		t.Fatalf("seed reset action: %v", err)
	}
	return token
}

// TestWebPasswordResetProvenByMailReplacesTheCredential is the whole
// journey: request, delivery to the Account's own address, the old password
// still works before redemption, a process restart, redemption, no
// automatic login, and the new password at the login boundary.
func TestWebPasswordResetProvenByMailReplacesTheCredential(t *testing.T) {
	t.Parallel()
	w := seedPasswordResetWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	caller := independentWebClient(t)
	if resp := e2eLoginClient(t, caller, proc.BaseURL, resetMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	other := independentWebClient(t)
	if resp := e2eLoginClient(t, other, proc.BaseURL, resetMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("second browser login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}

	public := independentWebClient(t)
	resp := e2ePostJSON(t, public, proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(resetMailA))
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/auth/password/reset-request = %d, want 202: %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
	}
	var accepted struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(body), &accepted); err != nil || accepted.Message == "" {
		t.Fatalf("202 body is not a Message: %s", body)
	}

	msgs := smtp.WaitForMessages(1)
	smtp.AssertNoMoreMessages(1)
	msg := msgs[0]
	if len(msg.To) != 1 || msg.To[0] != resetMailA {
		t.Fatalf("envelope recipients = %v, want only the Account's own address", msg.To)
	}
	if subject := msg.Subject(); subject != "Reset your password" {
		t.Errorf("subject = %q", subject)
	}
	links := msg.Links()
	if len(links) != 1 {
		t.Fatalf("message carries %d links, want 1: %s", len(links), msg.Data)
	}
	if !strings.HasPrefix(links[0], mailOrigin+"/reset-password#") {
		t.Fatalf("link = %q, want the CONFIGURED origin's reset page, not the request host (%s)", links[0], proc.BaseURL)
	}
	token := tokenFromLink(t, links[0])

	// Before redemption the old password is still the credential, at both
	// login and the caller's own live session.
	stillOld := independentWebClient(t)
	if resp := e2eLoginClient(t, stillOld, proc.BaseURL, resetMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Errorf("login with the unreset password = %d, want 200 before redemption", resp.StatusCode)
	} else {
		readAndClose(t, resp)
	}
	if resp, err := caller.Get(proc.BaseURL + "/api/me"); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
		t.Errorf("caller session before redemption = %d, want 200: %s", resp.StatusCode, body)
	}

	// Restart: the pending action lives in journal.db, not in the process.
	proc.Stop()
	proc = w.StartWeb(t, smtp.MailEnv(mailOrigin))

	const replacement = "  a replacement password with spaces 😀  "
	redeemClient := independentWebClient(t)
	redeemResp := e2ePostJSON(t, redeemClient, proc.BaseURL, "/api/auth/password/reset", resetBody(token, replacement))
	redeemBody := readAndClose(t, redeemResp)
	if redeemResp.StatusCode != http.StatusNoContent {
		t.Fatalf("reset after a restart = %d, want 204: %s", redeemResp.StatusCode, redeemBody)
	}
	for _, c := range redeemResp.Cookies() {
		if c.Name == "__Host-flip_session" && c.Value != "" && c.MaxAge >= 0 {
			t.Errorf("the redemption issued a session cookie: %+v", c)
		}
	}
	// The client that redeemed the token is not signed in: redeeming a
	// reset link is not a login.
	if resp, err := redeemClient.Get(proc.BaseURL + "/api/me"); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the redeeming client's /api/me = %d, want 401 (no automatic login): %s", resp.StatusCode, body)
	}

	// Every session under the old credential is gone immediately, and the
	// old password is refused.
	for name, client := range map[string]*http.Client{"caller": caller, "second browser": other} {
		if resp, err := client.Get(proc.BaseURL + "/api/me"); err != nil {
			t.Fatal(err)
		} else if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s session after the reset = %d, want 401: %s", name, resp.StatusCode, body)
		}
	}
	if resp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, resetMailA, loginFixturePassword); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("old password login = %d, want 401: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}

	// The new password logs in, explicitly, to the same Account.
	afterResp := e2eLoginClient(t, independentWebClient(t), proc.BaseURL, resetMailA, replacement)
	afterBody := readAndClose(t, afterResp)
	if afterResp.StatusCode != http.StatusOK {
		t.Fatalf("replacement password login = %d, want 200: %s", afterResp.StatusCode, afterBody)
	}
}

// TestWebPasswordResetKeepsAUsableLinkWhenDeliveryFails drives the real
// SMTP transport into both failure outcomes. A relay that refuses the
// recipient definitely did not take the replacement, so the link already in
// the inbox must still work; a relay that hangs up after receiving the whole
// message may have delivered it, so the replacement is the live link. Either
// way the eligible address answers exactly as an absent one does. Three send
// requests stay inside the per-client-address budget.
func TestWebPasswordResetKeepsAUsableLinkWhenDeliveryFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		failure         hermetic.Failure
		replacementLive bool
	}{
		{"definite", hermetic.RefuseRecipients, false},
		{"uncertain", hermetic.DropAfterData, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := seedPasswordResetWorkdir(t)
			proc, smtp := startWebWithMail(t, w)

			first := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(resetMailA))
			if body := readAndClose(t, first); first.StatusCode != http.StatusAccepted {
				t.Fatalf("first request = %d, want 202: %s", first.StatusCode, body)
			}
			earlier := tokenFromLink(t, smtp.WaitForMessages(1)[0].Links()[0])

			smtp.InjectFailure(tc.failure)
			eligible := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(resetMailA))
			eligibleBody := readAndClose(t, eligible)
			absent := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody("reset-absent@example.com"))
			absentBody := readAndClose(t, absent)
			if eligible.StatusCode != http.StatusAccepted || absent.StatusCode != http.StatusAccepted {
				t.Fatalf("statuses = %d (eligible) and %d (absent), want 202 for both: %s",
					eligible.StatusCode, absent.StatusCode, eligibleBody)
			}
			if eligibleBody != absentBody {
				t.Errorf("responses differ:\neligible %s\nabsent   %s", eligibleBody, absentBody)
			}
			for _, h := range []string{"Content-Type", "Cache-Control"} {
				if eligible.Header.Get(h) != absent.Header.Get(h) {
					t.Errorf("%s differs: %q and %q", h, eligible.Header.Get(h), absent.Header.Get(h))
				}
			}
			live, dead := earlier, ""
			if tc.replacementLive {
				msgs := smtp.WaitForMessages(2)
				live, dead = tokenFromLink(t, msgs[1].Links()[0]), earlier
			} else {
				waitForRefusedMail(t, w)
				if got := len(smtp.Messages()); got != 1 {
					t.Fatalf("delivered %d reset messages, want only the earlier one", got)
				}
			}
			redeem := func(token string) int {
				resp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset", resetBody(token, "a replacement password long enough"))
				readAndClose(t, resp)
				return resp.StatusCode
			}
			if dead != "" {
				if got := redeem(dead); got != http.StatusUnprocessableEntity {
					t.Errorf("the superseded link = %d, want 422", got)
				}
			}
			if got := redeem(live); got != http.StatusNoContent {
				t.Fatalf("the usable link = %d, want 204", got)
			}
			if got := redeem(live); got != http.StatusUnprocessableEntity {
				t.Errorf("the usable link a second time = %d, want 422", got)
			}
		})
	}
}

// TestWebPasswordResetRevealsNothingAboutAccountExistenceOrStatus pins the
// enumeration contract at the process boundary: an absent address and every
// Account status answer identically, and only a pending/active Account is
// ever mailed.
// Every Account status is already proven byte-identical, in one process,
// against internal/tradelog/web's own hermetic mail Sink
// (TestPasswordResetRequestIsIndistinguishableAcrossAccountStates), including
// "deactivated". This test instead pins the same contract at the compiled-
// process boundary, and stays to exactly three send attempts from the one
// test client address -- eligible, absent, disabled -- to stay inside the
// three-per-rolling-hour client-address budget
// TestWebPasswordResetRequestIsRateLimitedByClientAddress pins separately;
// a fourth request here would be refused with 429 rather than prove anything
// about enumeration safety.
func TestWebPasswordResetRevealsNothingAboutAccountExistenceOrStatus(t *testing.T) {
	t.Parallel()
	w := seedPasswordResetWorkdir(t)
	w.SeedUsers(t, []harness.User{
		{UserID: "e2000000-0000-4000-8000-0000000078d4", Email: "reset-disabled@example.com", DisplayName: "Fixture", Status: "disabled", Role: "user", CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000},
	})
	proc, smtp := startWebWithMail(t, w)

	eligible := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(resetMailA))
	eligibleBody := readAndClose(t, eligible)
	if eligible.StatusCode != http.StatusAccepted {
		t.Fatalf("eligible request = %d, want 202: %s", eligible.StatusCode, eligibleBody)
	}
	smtp.WaitForMessages(1)

	for _, email := range []string{"reset-absent@example.com", "reset-disabled@example.com"} {
		resp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(email))
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s request = %d, want 202: %s", email, resp.StatusCode, body)
		}
		if body != eligibleBody {
			t.Errorf("%s response differs from the eligible Account's:\n%s\n%s", email, body, eligibleBody)
		}
	}
	smtp.AssertNoMoreMessages(1)
}

// TestWebPasswordResetExactExpiryBoundary pins the strict-greater-than
// expiry comparison journal.AccountActions.Redeem uses: an action whose
// expiry is exactly the redemption instant (or earlier) is refused, and one
// that expires a moment later succeeds.
//
// w.StartWeb runs the compiled server with FLIP_NOW unset by StartWeb's
// caller, which Workdir.Env pins to 0 (harness/cli.go) -- `flip web`'s
// clock.Now seam, same as every other compiled-process test -- so "the
// redemption instant" here is Unix millisecond 0, not a real wall-clock
// value; created_at_ms must be 0 too, since the schema forbids a negative
// one.
func TestWebPasswordResetExactExpiryBoundary(t *testing.T) {
	t.Parallel()
	w := seedPasswordResetWorkdir(t)
	proc := w.StartWeb(t, nil)

	expired := seedResetAction(t, w, resetUserA, 0, 0) // expires_at_ms == now: refused
	resp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset",
		resetBody(expired, "brand new password is long enough"))
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("an expired action = %d, want 422: %s", resp.StatusCode, body)
	}
	if !contains(body, `"code":"invalid_action"`) {
		t.Errorf("refusal body does not carry invalid_action: %s", body)
	}

	// An action whose expiry is a millisecond after the redemption instant
	// still redeems.
	live := seedResetAction(t, w, resetUserB, 0, 1)
	liveResp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset",
		resetBody(live, "another brand new password long"))
	if body := readAndClose(t, liveResp); liveResp.StatusCode != http.StatusNoContent {
		t.Fatalf("a live action = %d, want 204: %s", liveResp.StatusCode, body)
	}
}

// TestWebPasswordResetRejectsBadRequestsAndTokens pins the shared refusal
// contract: an owner selector in the query, a garbage token, and a missing
// CSRF token on the public redemption route.
func TestWebPasswordResetRejectsBadRequestsAndTokens(t *testing.T) {
	t.Parallel()
	w := seedPasswordResetWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	owner := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request?user_id="+resetUserA,
		resetRequestBody(resetMailA))
	if body := readAndClose(t, owner); owner.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("an owner selector in the query = %d, want 422: %s", owner.StatusCode, body)
	}

	public := independentWebClient(t)
	garbage := e2ePostJSON(t, public, proc.BaseURL, "/api/auth/password/reset",
		resetBody("not-a-real-token", "brand new password is long enough"))
	garbageBody := readAndClose(t, garbage)
	if garbage.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("a garbage token = %d, want 422: %s", garbage.StatusCode, garbageBody)
	}
	if !contains(garbageBody, `"code":"invalid_action"`) {
		t.Errorf("refusal body does not carry invalid_action: %s", garbageBody)
	}

	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/password/reset",
		strings.NewReader(string(resetBody("not-a-real-token", "brand new password is long enough"))))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	noCSRF, err := public.Do(req)
	if err != nil {
		t.Fatalf("POST without CSRF: %v", err)
	}
	if body := readAndClose(t, noCSRF); noCSRF.StatusCode != http.StatusForbidden {
		t.Errorf("a redemption without a CSRF token = %d, want 403: %s", noCSRF.StatusCode, body)
	}

	smtp.AssertNoMoreMessages(0)
}

// TestWebPasswordResetRequestIsRateLimitedByClientAddress drives four rapid
// reset requests through the real process boundary and expects the fourth
// to be refused with 429 and Retry-After: the mail send budget
// (internal/mail's Limiters, three per rolling hour) is what this pins,
// consumed identically whether or not the named address exists.
func TestWebPasswordResetRequestIsRateLimitedByClientAddress(t *testing.T) {
	t.Parallel()
	w := seedPasswordResetWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	var last *http.Response
	for i := range 4 {
		if last != nil {
			last.Body.Close()
			smtp.WaitForMessages(i)
		}
		last = e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request",
			resetRequestBody(resetMailA))
	}
	body := readAndClose(t, last)
	if last.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("4th rapid request = %d, want 429: %s", last.StatusCode, body)
	}
	if last.Header.Get("Retry-After") == "" {
		t.Error("429 response missing Retry-After")
	}
	smtp.AssertNoMoreMessages(3)
}

// e2ePostJSONFrom is e2ePostJSON with a claimed client address: the same
// CSRF-carrying JSON POST, plus the X-Forwarded-For a trusted proxy would
// have added. It is only meaningful against a deployment whose
// FLIP_WEB_TRUSTED_PROXIES names the loopback peer these tests connect from
// -- an untrusted peer's forwarding header is ignored outright
// (internal/tradelog/web/security.go's resolveClientAddr).
func e2ePostJSONFrom(t *testing.T, client *http.Client, baseURL, path string, body []byte, forwardedFor string) *http.Response {
	t.Helper()
	token := e2eCSRFToken(t, client, baseURL)
	req, err := http.NewRequest(http.MethodPost, baseURL+path, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	req.Header.Set("Referer", baseURL+"/")
	req.Header.Set("X-Forwarded-For", forwardedFor)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s from %s: %v", path, forwardedFor, err)
	}
	return resp
}

// TestWebPasswordResetRequestIsRateLimitedByEmailAcrossClientAddresses is the
// mirror image of the test above, and the only e2e coverage of the SECOND of
// internal/mail's two independent three-per-rolling-hour send gates
// (internal/mail/limits.go: AllowSend takes ByAddr, then ByEmail, so a client
// whose address gate still admits can only be refused by the email gate).
//
// TestWebPasswordResetRequestIsRateLimitedByClientAddress and
// TestWebRegistrationIsRateLimited both fire from ONE client address, so the
// address gate is what refuses them -- four different email addresses in
// registration's case. This test inverts that: one email address, four
// distinct client addresses, each arriving through a trusted proxy hop, so
// every request keys its own ByAddr bucket with a full burst and only the
// shared email budget can run out. internal/mail/limits_test.go's
// TestLimitersGateIndependentlyByAddressAndEmail remains the unit proof that
// the two registries are independent; this pins that the deployment really
// keys one of them by the forwarded client address rather than the peer.
//
// Assert only on the burst: the handlers take the send budget with the real
// time.Now(), not the FLIP_NOW seam harness.Workdir.Env pins, so nothing here
// may depend on the rolling window refilling.
func TestWebPasswordResetRequestIsRateLimitedByEmailAcrossClientAddresses(t *testing.T) {
	t.Parallel()
	w := seedPasswordResetWorkdir(t)
	smtp := harness.StartMailServer(t, w.Dir)
	// The mail environment startWebWithMail would supply, plus the trusted
	// proxy that makes X-Forwarded-For authoritative. FLIP_WEB_ORIGIN stays at
	// the harness default: with no X-Forwarded-Host or -Proto, resolveOrigin
	// falls back to the request's own Host and TLS state, so the canonical
	// origin still matches and CSRF needs no special handling.
	env := smtp.MailEnv(mailOrigin)
	env["FLIP_WEB_TRUSTED_PROXIES"] = "127.0.0.1/32"
	proc := w.StartWeb(t, env)

	const claimant = "203.0.113."
	for i := 1; i <= 3; i++ {
		resp := e2ePostJSONFrom(t, independentWebClient(t), proc.BaseURL,
			"/api/auth/password/reset-request", resetRequestBody(resetMailA), claimant+strconv.Itoa(i))
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("request %d from %s%d = %d, want 202: %s", i, claimant, i, resp.StatusCode, body)
		}
		smtp.WaitForMessages(i)
	}

	// A fourth client address, never seen before, asking for the same
	// address: its own budget is untouched, the email's is spent.
	fourth := independentWebClient(t)
	refused := e2ePostJSONFrom(t, fourth, proc.BaseURL,
		"/api/auth/password/reset-request", resetRequestBody(resetMailA), claimant+"4")
	refusedBody := readAndClose(t, refused)
	if refused.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("a fresh client address asking for an exhausted address = %d, want 429: %s",
			refused.StatusCode, refusedBody)
	}
	if !contains(refusedBody, `"code":"rate_limited"`) {
		t.Errorf("429 body does not carry rate_limited: %s", refusedBody)
	}
	if refused.Header.Get("Retry-After") == "" {
		t.Error("429 response missing Retry-After")
	}
	smtp.AssertNoMoreMessages(3)

	// The control that makes the refusal above attributable: the SAME client
	// address that was just refused still has budget, so what ran out was the
	// email's. resetMailB is a second real Account, so this one does send.
	control := e2ePostJSONFrom(t, fourth, proc.BaseURL,
		"/api/auth/password/reset-request", resetRequestBody(resetMailB), claimant+"4")
	if body := readAndClose(t, control); control.StatusCode != http.StatusAccepted {
		t.Fatalf("the same client address naming a different Account = %d, want 202: %s",
			control.StatusCode, body)
	}
	smtp.WaitForMessages(4)
	smtp.AssertNoMoreMessages(4)
}

// TestWebPasswordResetRequestRecoversFromAMailFailure pins that a
// deployment with no FLIP_MAIL_* configuration answers a uniform 503
// without leaving an action behind, and that the SAME request succeeds
// once mail delivery becomes available -- "recoverable" in the sense that
// nothing about the refused attempt is durable.
func TestWebPasswordResetRequestRecoversFromAMailFailure(t *testing.T) {
	t.Parallel()
	w := seedPasswordResetWorkdir(t)
	proc := w.StartWeb(t, nil)

	resp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(resetMailA))
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("request with no mail configured = %d, want 503: %s", resp.StatusCode, body)
	}
	if !contains(body, `"code":"unavailable"`) {
		t.Errorf("body does not carry the unavailable code: %s", body)
	}

	proc.Stop()
	smtp := harness.StartMailServer(t, w.Dir)
	proc = w.StartWeb(t, smtp.MailEnv(mailOrigin))

	retry := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(resetMailA))
	retryBody := readAndClose(t, retry)
	if retry.StatusCode != http.StatusAccepted {
		t.Fatalf("retry with mail configured = %d, want 202: %s", retry.StatusCode, retryBody)
	}
	smtp.WaitForMessages(1)
}
