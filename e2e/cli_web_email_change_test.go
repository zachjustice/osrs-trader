package e2e

// POST /api/me/email and POST /api/auth/email/change-confirm,
// driven end to end against the compiled `flip web` binary over real HTTPS,
// with a real SMTP capture server (harness/smtp.go) receiving the mail the
// process actually sends.
//
// internal/tradelog/web/email_change_api_test.go already covers the
// handlers' own logic against a hermetic in-process Sink. What only a
// compiled-process test can pin is the rest of the chain: that a real
// deployment's FLIP_MAIL_* configuration reaches a real authenticated TLS
// SMTP conversation, that the link in the delivered message is built from
// the configured origin rather than the host the request arrived on, that a
// pending confirmation survives a process restart, and that the identity
// really moves at the login boundary.

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
)

const (
	emailChangeUserA = "e2000000-0000-4000-8000-0000000075a1"
	emailChangeUserB = "e2000000-0000-4000-8000-0000000075b2"
	emailChangeMailA = "change-a@example.com"
	emailChangeMailB = "change-b@example.com"
	// mailOrigin is deliberately NOT the address the server binds to, so
	// every rendered link proves it came from the configured canonical
	// origin rather than from the request that triggered it.
	mailOrigin = "https://flip.example.com"
)

func seedEmailChangeWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, emailChangeUserA, emailChangeMailA, "active", true)
	seedLoginFixture(t, w, emailChangeUserB, emailChangeMailB, "active", true)
	return w
}

// startWebWithMail starts the compiled server wired to a fresh SMTP
// capture server.
func startWebWithMail(t *testing.T, w *harness.Workdir) (*harness.WebProcess, *harness.MailServer) {
	t.Helper()
	smtp := harness.StartMailServer(t, w.Dir)
	return w.StartWeb(t, smtp.MailEnv(mailOrigin)), smtp
}

func e2ePostJSON(t *testing.T, client *http.Client, baseURL, path string, body []byte) *http.Response {
	t.Helper()
	token := e2eCSRFToken(t, client, baseURL)
	req, err := http.NewRequest(http.MethodPost, baseURL+path, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	req.Header.Set("Referer", baseURL+"/")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

func emailChangeRequestBody(newEmail, password string) []byte {
	b, _ := json.Marshal(map[string]string{"new_email": newEmail, "current_password": password})
	return b
}

func emailChangeConfirmBody(token string) []byte {
	b, _ := json.Marshal(map[string]string{"token": token})
	return b
}

// tokenFromLink reads the token out of a confirmation link's fragment,
// exactly as the SPA reads window.location.hash.
func tokenFromLink(t *testing.T, link string) string {
	t.Helper()
	_, fragment, ok := strings.Cut(link, "#")
	if !ok || fragment == "" {
		t.Fatalf("link %q carries no token fragment", link)
	}
	return fragment
}

// TestWebEmailChangeProvenByMailMovesTheIdentity is the whole journey:
// request, delivery to the proposed address only, unchanged login before
// confirmation, a process restart, confirmation, the advisory to the former
// address, and the new identity at the login boundary.
func TestWebEmailChangeProvenByMailMovesTheIdentity(t *testing.T) {
	t.Parallel()
	w := seedEmailChangeWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	const target = "change-proposed@example.com"
	clientA := independentWebClient(t)
	if resp := e2eLoginClient(t, clientA, proc.BaseURL, emailChangeMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}

	resp := e2ePostJSON(t, clientA, proc.BaseURL, "/api/me/email",
		emailChangeRequestBody(target, loginFixturePassword))
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/me/email = %d, want 202: %s", resp.StatusCode, body)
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

	// The message the compiled process actually delivered, over
	// authenticated TLS SMTP.
	msgs := smtp.WaitForMessages(1)
	smtp.AssertNoMoreMessages(1)
	confirmation := msgs[0]
	if len(confirmation.To) != 1 || confirmation.To[0] != target {
		t.Fatalf("envelope recipients = %v, want only the proposed address", confirmation.To)
	}
	if confirmation.From != "no-reply@flip.example.com" {
		t.Errorf("envelope sender = %q", confirmation.From)
	}
	if subject := confirmation.Subject(); subject != "Confirm your new email address" {
		t.Errorf("subject = %q", subject)
	}
	links := confirmation.Links()
	if len(links) != 1 {
		t.Fatalf("message carries %d links, want 1: %s", len(links), confirmation.Data)
	}
	if !strings.HasPrefix(links[0], mailOrigin+"/change-email/confirm#") {
		t.Fatalf("link = %q, want the CONFIGURED origin's confirm page, not the request host (%s)",
			links[0], proc.BaseURL)
	}
	token := tokenFromLink(t, links[0])

	// Before confirmation the former address is still the identity.
	beforeNew := independentWebClient(t)
	if resp := e2eLoginClient(t, beforeNew, proc.BaseURL, target, loginFixturePassword); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login with the unproven address = %d, want 401: %s", resp.StatusCode, readAndClose(t, resp))
	}
	beforeOld := independentWebClient(t)
	if resp := e2eLoginClient(t, beforeOld, proc.BaseURL, emailChangeMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Errorf("login with the current address = %d, want 200 before confirmation", resp.StatusCode)
	}

	// Restart: the pending action lives in journal.db, not in the process.
	proc.Stop()
	proc = w.StartWeb(t, smtp.MailEnv(mailOrigin))

	public := independentWebClient(t)
	confirmResp := e2ePostJSON(t, public, proc.BaseURL, "/api/auth/email/change-confirm",
		emailChangeConfirmBody(token))
	confirmBody := readAndClose(t, confirmResp)
	if confirmResp.StatusCode != http.StatusNoContent {
		t.Fatalf("confirmation after a restart = %d, want 204: %s", confirmResp.StatusCode, confirmBody)
	}
	for _, c := range confirmResp.Cookies() {
		if c.Name == "__Host-flip_session" && c.Value != "" && c.MaxAge >= 0 {
			t.Errorf("the confirmation issued a session cookie: %+v", c)
		}
	}

	// The advisory goes to the FORMER address and carries nothing
	// redeemable.
	advisory := smtp.WaitForMessages(2)[1]
	smtp.AssertNoMoreMessages(2)
	if len(advisory.To) != 1 || advisory.To[0] != emailChangeMailA {
		t.Fatalf("advisory recipients = %v, want only the former address", advisory.To)
	}
	if links := advisory.Links(); len(links) != 0 {
		t.Errorf("advisory carries links %v, want none", links)
	}
	if strings.Contains(advisory.Data, token) {
		t.Error("advisory carries the action token")
	}
	if subject := advisory.Subject(); subject != "Your account email address was changed" {
		t.Errorf("advisory subject = %q", subject)
	}

	// The identity moved: same Account, same password, new address.
	afterNew := independentWebClient(t)
	loginResp := e2eLoginClient(t, afterNew, proc.BaseURL, target, loginFixturePassword)
	loginBody := readAndClose(t, loginResp)
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login with the proven address = %d, want 200: %s", loginResp.StatusCode, loginBody)
	}
	_, meRaw := e2eGetJSON(t, afterNew, proc.BaseURL, "/api/me")
	var me struct {
		User map[string]any `json:"user"`
	}
	if err := json.Unmarshal([]byte(meRaw), &me); err != nil {
		t.Fatalf("decode /api/me: %v: %s", err, meRaw)
	}
	if me.User["email"] != target || me.User["user_id"] != emailChangeUserA {
		t.Errorf("identity = %#v, want the same Account at the new address", me.User)
	}
	afterOld := independentWebClient(t)
	if resp := e2eLoginClient(t, afterOld, proc.BaseURL, emailChangeMailA, loginFixturePassword); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login with the former address = %d, want 401", resp.StatusCode)
	}

	// Every session established under the former identity is gone --
	// including the one that requested the change, and across the restart.
	resp, meAfter := e2eGetJSON(t, clientA, proc.BaseURL, "/api/me")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the requester's session = %d after the change, want 401: %s", resp.StatusCode, meAfter)
	}
}

// A definite refusal restores any earlier recovery link after the HTTP reply.
func waitForRefusedMail(t *testing.T, w *harness.Workdir) {
	t.Helper()
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		var refused bool
		if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM account_actions WHERE delivery_state = 'refused')`).Scan(&refused); err != nil {
			t.Fatal(err)
		}
		if refused {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("server did not record the SMTP refusal")
}

// TestWebEmailChangeRevealsNothingAboutAnotherAccountsAddress pins the
// enumeration contract at the process boundary: proposing an address
// somebody else holds answers exactly like proposing a free one, and
// mails nobody.
func TestWebEmailChangeRevealsNothingAboutAnotherAccountsAddress(t *testing.T) {
	t.Parallel()
	w := seedEmailChangeWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	clientA := independentWebClient(t)
	if resp := e2eLoginClient(t, clientA, proc.BaseURL, emailChangeMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d", resp.StatusCode)
	}

	claimed := e2ePostJSON(t, clientA, proc.BaseURL, "/api/me/email",
		emailChangeRequestBody(emailChangeMailB, loginFixturePassword))
	claimedBody := readAndClose(t, claimed)
	if claimed.StatusCode != http.StatusAccepted {
		t.Fatalf("proposing a registered address = %d, want 202: %s", claimed.StatusCode, claimedBody)
	}
	smtp.AssertNoMoreMessages(0)

	free := e2ePostJSON(t, clientA, proc.BaseURL, "/api/me/email",
		emailChangeRequestBody("change-free@example.com", loginFixturePassword))
	freeBody := readAndClose(t, free)
	if free.StatusCode != http.StatusAccepted {
		t.Fatalf("proposing a free address = %d, want 202: %s", free.StatusCode, freeBody)
	}
	if claimedBody != freeBody {
		t.Errorf("responses differ by whether the address is registered:\nclaimed: %s\nfree:    %s", claimedBody, freeBody)
	}
	smtp.WaitForMessages(1)
	smtp.InjectFailure(hermetic.RefuseRecipients)
	refused := e2ePostJSON(t, clientA, proc.BaseURL, "/api/me/email",
		emailChangeRequestBody("change-refused@example.com", loginFixturePassword))
	if body := readAndClose(t, refused); refused.StatusCode != claimed.StatusCode || body != claimedBody {
		t.Fatalf("SMTP refusal exposed address eligibility: %d %s", refused.StatusCode, body)
	}
	waitForRefusedMail(t, w)
	if got := len(smtp.Messages()); got != 1 {
		t.Fatalf("delivered %d confirmations, want only the free address", got)
	}

	// B's Account is untouched by any of it.
	clientB := independentWebClient(t)
	if resp := e2eLoginClient(t, clientB, proc.BaseURL, emailChangeMailB, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Errorf("B's login = %d, want 200", resp.StatusCode)
	}
}

func TestWebEmailChangeRejectsBadRequestsAndTokens(t *testing.T) {
	t.Parallel()
	w := seedEmailChangeWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	clientA := independentWebClient(t)
	if resp := e2eLoginClient(t, clientA, proc.BaseURL, emailChangeMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d", resp.StatusCode)
	}

	wrongPassword := e2ePostJSON(t, clientA, proc.BaseURL, "/api/me/email",
		emailChangeRequestBody("change-free@example.com", "not the password"))
	if body := readAndClose(t, wrongPassword); wrongPassword.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong current password = %d, want 401: %s", wrongPassword.StatusCode, body)
	}

	owner := e2ePostJSON(t, clientA, proc.BaseURL, "/api/me/email?user_id="+emailChangeUserB,
		emailChangeRequestBody("change-free@example.com", loginFixturePassword))
	if body := readAndClose(t, owner); owner.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("an owner selector in the query = %d, want 422: %s", owner.StatusCode, body)
	}

	public := independentWebClient(t)
	garbage := e2ePostJSON(t, public, proc.BaseURL, "/api/auth/email/change-confirm",
		emailChangeConfirmBody("not-a-real-token"))
	garbageBody := readAndClose(t, garbage)
	if garbage.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("a garbage token = %d, want 422: %s", garbage.StatusCode, garbageBody)
	}
	if !contains(garbageBody, `"code":"invalid_action"`) {
		t.Errorf("refusal body does not carry invalid_action: %s", garbageBody)
	}

	// CSRF is required on the public confirmation too.
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/email/change-confirm",
		strings.NewReader(string(emailChangeConfirmBody("not-a-real-token"))))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	noCSRF, err := public.Do(req)
	if err != nil {
		t.Fatalf("POST without CSRF: %v", err)
	}
	if body := readAndClose(t, noCSRF); noCSRF.StatusCode != http.StatusForbidden {
		t.Errorf("a confirmation without a CSRF token = %d, want 403: %s", noCSRF.StatusCode, body)
	}

	smtp.AssertNoMoreMessages(0)
}

// TestWebEmailChangeRaceForOneAddressHasOneWinner is the synchronized
// claim race between two Accounts, at the compiled-process boundary: both
// hold a committed action for the same free address and confirm at the
// same instant.
func TestWebEmailChangeRaceForOneAddressHasOneWinner(t *testing.T) {
	t.Parallel()
	w := seedEmailChangeWorkdir(t)
	proc, smtp := startWebWithMail(t, w)
	const contested = "change-contested@example.com"

	tokens := map[string]string{}
	for user, email := range map[string]string{emailChangeUserA: emailChangeMailA, emailChangeUserB: emailChangeMailB} {
		client := independentWebClient(t)
		if resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d", email, resp.StatusCode)
		}
		resp := e2ePostJSON(t, client, proc.BaseURL, "/api/me/email",
			emailChangeRequestBody(contested, loginFixturePassword))
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusAccepted {
			t.Fatalf("%s request = %d, want 202: %s", email, resp.StatusCode, body)
		}
		msgs := smtp.WaitForMessages(len(tokens) + 1)
		tokens[user] = tokenFromLink(t, msgs[len(msgs)-1].Links()[0])
	}

	type outcome struct {
		user   string
		status int
		body   string
	}
	results := make([]outcome, 0, 2)
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})
	for user, token := range tokens {
		wg.Add(1)
		go func(user, token string) {
			defer wg.Done()
			client := independentWebClient(t)
			// Fetch the CSRF token before the barrier, so the two
			// confirmations really are simultaneous.
			csrf := e2eCSRFToken(t, client, proc.BaseURL)
			req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/email/change-confirm",
				strings.NewReader(string(emailChangeConfirmBody(token))))
			if err != nil {
				t.Errorf("build request: %v", err)
				return
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-CSRF-Token", csrf)
			req.Header.Set("Referer", proc.BaseURL+"/")
			<-start
			resp, err := client.Do(req)
			if err != nil {
				t.Errorf("confirm: %v", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			results = append(results, outcome{user: user, status: resp.StatusCode, body: readAndClose(t, resp)})
		}(user, token)
	}
	close(start)
	wg.Wait()

	var winner, loser outcome
	for _, res := range results {
		switch res.status {
		case http.StatusNoContent:
			winner = res
		case http.StatusUnprocessableEntity:
			loser = res
		default:
			t.Fatalf("unexpected status %d for %s: %s", res.status, res.user, res.body)
		}
	}
	if winner.user == "" || loser.user == "" {
		t.Fatalf("results = %+v, want exactly one 204 and one 422", results)
	}
	if !contains(loser.body, `"code":"invalid_action"`) {
		t.Errorf("the loser's body does not carry the generic invalid_action: %s", loser.body)
	}

	// The winner logs in at the contested address; the loser still logs in
	// at its own, unchanged.
	winnerClient := independentWebClient(t)
	if resp := e2eLoginClient(t, winnerClient, proc.BaseURL, contested, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("the winner's login at the contested address = %d, want 200", resp.StatusCode)
	}
	_, meRaw := e2eGetJSON(t, winnerClient, proc.BaseURL, "/api/me")
	if !contains(meRaw, winner.user) {
		t.Errorf("/api/me = %s, want the winning Account %s", meRaw, winner.user)
	}
	loserEmail := emailChangeMailA
	if loser.user == emailChangeUserB {
		loserEmail = emailChangeMailB
	}
	loserClient := independentWebClient(t)
	if resp := e2eLoginClient(t, loserClient, proc.BaseURL, loserEmail, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Errorf("the loser's login at its former address = %d, want 200", resp.StatusCode)
	}
}

// TestWebEmailChangeIsUnavailableWithoutMailConfiguration pins that a
// missing mail transport gives a uniform 503 at the compiled binary: a
// deployment with no FLIP_MAIL_* settings still starts and serves
// everything else.
func TestWebEmailChangeIsUnavailableWithoutMailConfiguration(t *testing.T) {
	t.Parallel()
	w := seedEmailChangeWorkdir(t)
	proc := w.StartWeb(t, nil)

	if !contains(proc.Stdout(), "Mail delivery is not configured") {
		t.Errorf("stdout does not report the unconfigured transport:\n%s", proc.Stdout())
	}

	client := independentWebClient(t)
	if resp := e2eLoginClient(t, client, proc.BaseURL, emailChangeMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d", resp.StatusCode)
	}
	resp := e2ePostJSON(t, client, proc.BaseURL, "/api/me/email",
		emailChangeRequestBody("change-free@example.com", loginFixturePassword))
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/me/email with no mail configured = %d, want 503: %s", resp.StatusCode, body)
	}
	if !contains(body, `"code":"unavailable"`) {
		t.Errorf("body does not carry the unavailable code: %s", body)
	}
}
