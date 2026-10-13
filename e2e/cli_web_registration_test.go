package e2e

// Issue #77: POST /api/auth/register, driven end to end against the compiled
// `flip web` binary over real HTTPS, with the real SMTP capture server
// (harness/smtp.go) receiving the mail the process actually sends.
//
// internal/tradelog/web/registration_api_test.go already covers the handler's
// own logic -- which rows it writes, what it discards, how each branch
// answers -- against a hermetic in-process Sink. What only a compiled-process
// test can pin is the rest of the chain: that a real deployment's FLIP_MAIL_*
// configuration reaches a real authenticated TLS SMTP conversation, that the
// verification link is built from the CONFIGURED origin rather than the host
// the request arrived on, that the pending Account and its action survive a
// process restart, that the send budget is enforced by the running server,
// and that a deployment with no transport refuses to register anybody at all.
//
// One constraint shapes how these tests are split: the send budget is three
// per rolling hour per client address, every request here arrives from
// 127.0.0.1, and the limiter lives in the process. So each test gets its own
// `flip web` instance and spends at most three registrations in it.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	registerExistingUser = "e2000000-0000-4000-8000-0000000077a1"
	registerExistingMail = "register-existing@example.com"
	// registerPassword is what these tests submit. It is not
	// loginFixturePassword: a test proving a registration's credential is
	// the one it chose must be able to tell the two apart.
	registerPassword = "registered horse battery staple e2e"
)

// seedRegistrationWorkdir creates a journal holding one active Account, which
// every test here uses as the Account a registration must never disturb.
func seedRegistrationWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, registerExistingUser, registerExistingMail, "active", true)
	return w
}

func registerRequestBody(email, password, displayName string) []byte {
	b, _ := json.Marshal(map[string]string{
		"email": email, "password": password, "display_name": displayName,
	})
	return b
}

// registerAt submits one registration through client and returns the status
// and body.
func registerAt(t *testing.T, client *http.Client, baseURL, email, password, displayName string) (int, string) {
	t.Helper()
	resp := e2ePostJSON(t, client, baseURL, "/api/auth/register",
		registerRequestBody(email, password, displayName))
	return resp.StatusCode, readAndClose(t, resp)
}

// verifyAction is one account_actions row, as the durable journal holds it.
// Supersession is only visible here: no endpoint reads an action back, and
// the server's clock is the harness's frozen FLIP_NOW, so these tests assert
// the RELATIONSHIP between two rows' timestamps rather than comparing either
// against a wall clock.
type verifyAction struct {
	createdAtMs  int64
	expiresAtMs  int64
	consumedAtMs *int64
}

// verifyActionsFor reads every verify_email action of the Account at email,
// soonest-expiring first, along with that Account's id.
//
// The ordering is by expiry rather than by creation because the harness
// freezes the server's clock (FLIP_NOW), so two actions issued in different
// requests share a created_at_ms. Expiry is what actually distinguishes a
// superseded action -- collapsed to the instant the next one was issued --
// from the live one carrying its full lifetime.
func verifyActionsFor(t *testing.T, w *harness.Workdir, email string) (string, []verifyAction) {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var userID string
	if err := db.QueryRow(`SELECT user_id FROM users WHERE email_key = ?`,
		strings.ToLower(email)).Scan(&userID); err != nil {
		t.Fatalf("read the registered Account %q: %v", email, err)
	}
	rows, err := db.Query(`SELECT created_at_ms, expires_at_ms, consumed_at_ms
		FROM account_actions WHERE user_id = ? AND purpose = 'verify_email'
		ORDER BY expires_at_ms`, userID)
	if err != nil {
		t.Fatalf("read verifications: %v", err)
	}
	defer rows.Close()
	var actions []verifyAction
	for rows.Next() {
		var a verifyAction
		if err := rows.Scan(&a.createdAtMs, &a.expiresAtMs, &a.consumedAtMs); err != nil {
			t.Fatalf("scan verification: %v", err)
		}
		actions = append(actions, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read verifications: %v", err)
	}
	return userID, actions
}

// TestWebRegistrationCreatesAPendingAccountProvenByMail is the whole
// journey a new person takes through the compiled server: register, receive
// a real message at the configured origin, sign in as a pending Account, and
// -- across a process restart -- ask for a fresh link that supersedes the
// first.
func TestWebRegistrationCreatesAPendingAccountProvenByMail(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	// Non-default trading values in every field the template carries, so the
	// preferences read at the end can only match if registration copied them.
	members := false
	minProfit := int64(1234)
	margin := 0.02
	def := 60
	w.WriteConfig(t, harness.Config{
		Members: &members, MinProfitPerSlot: &minProfit, MinNetMargin: &margin,
		TradeHorizonMinutes: []int{30, 60}, DefaultTradeHorizonMinutes: &def,
		BlacklistIDs: []int{4151, 2, 4151},
	})
	proc, smtp := startWebWithMail(t, w)

	const newAddress = "New.Registrant@example.com"
	client := independentWebClient(t)
	status, body := registerAt(t, client, proc.BaseURL, newAddress, registerPassword, "  New Registrant  ")
	if status != http.StatusAccepted {
		t.Fatalf("POST /api/auth/register = %d, want 202: %s", status, body)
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
	verification := msgs[0]
	if len(verification.To) != 1 || verification.To[0] != newAddress {
		t.Fatalf("envelope recipients = %v, want only the registered address", verification.To)
	}
	if verification.From != "no-reply@flip.example.com" {
		t.Errorf("envelope sender = %q", verification.From)
	}
	if subject := verification.Subject(); subject != "Verify your email address" {
		t.Errorf("subject = %q", subject)
	}
	links := verification.Links()
	if len(links) != 1 {
		t.Fatalf("message carries %d links, want 1: %s", len(links), verification.Data)
	}
	if !strings.HasPrefix(links[0], mailOrigin+"/verify-email#") {
		t.Fatalf("link = %q, want the CONFIGURED origin's verify page, not the request host (%s)",
			links[0], proc.BaseURL)
	}
	firstToken := tokenFromLink(t, links[0])

	// Registering did not sign anybody in.
	for _, c := range client.Jar.Cookies(mustParseURL(t, proc.BaseURL)) {
		if c.Name == "__Host-flip_session" && c.Value != "" {
			t.Errorf("registration issued a session cookie: %+v", c)
		}
	}

	// The Account exists, is pending, is unverified, and holds the password
	// the registration chose -- proven at the login boundary, where a pending
	// Account may still sign in.
	signedIn := independentWebClient(t)
	loginResp := e2eLoginClient(t, signedIn, proc.BaseURL, newAddress, registerPassword)
	if loginBody := readAndClose(t, loginResp); loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login as the new Account = %d, want 200: %s", loginResp.StatusCode, loginBody)
	}
	_, meRaw := e2eGetJSON(t, signedIn, proc.BaseURL, "/api/me")
	var me struct {
		User struct {
			Email         string `json:"email"`
			DisplayName   string `json:"display_name"`
			Status        string `json:"status"`
			Role          string `json:"role"`
			EmailVerified bool   `json:"email_verified"`
		} `json:"user"`
	}
	if err := json.Unmarshal([]byte(meRaw), &me); err != nil {
		t.Fatalf("decode /api/me: %v: %s", err, meRaw)
	}
	if me.User.Status != "pending" || me.User.EmailVerified {
		t.Errorf("/api/me = %+v, want a pending, unverified Account", me.User)
	}
	if me.User.Role != "user" {
		t.Errorf("role = %q, want user: registration cannot mint an administrator", me.User.Role)
	}
	if me.User.Email != newAddress || me.User.DisplayName != "New Registrant" {
		t.Errorf("identity = %+v, want the submitted address and its trimmed label", me.User)
	}

	// Restart: the pending Account and its verification live in journal.db,
	// not in the process. A retry after the restart supersedes the first
	// action, which is only observable if that action survived.
	//
	// The configuration changes in every trading value across the restart: the
	// Account keeps the preferences it was registered with, and only the tier
	// list it is served against follows the new configuration.
	members, minProfit, margin, def = true, 999, 0.5, 120
	w.WriteConfig(t, harness.Config{
		Members: &members, MinProfitPerSlot: &minProfit, MinNetMargin: &margin,
		TradeHorizonMinutes: []int{120, 480}, DefaultTradeHorizonMinutes: &def,
	})
	proc.Stop()
	proc = w.StartWeb(t, smtp.MailEnv(mailOrigin))

	retryClient := independentWebClient(t)
	retryStatus, retryBody := registerAt(t, retryClient, proc.BaseURL, newAddress, registerPassword, "New Registrant")
	if retryStatus != http.StatusAccepted {
		t.Fatalf("a retry after the restart = %d, want 202: %s", retryStatus, retryBody)
	}
	second := smtp.WaitForMessages(2)[1]
	smtp.AssertNoMoreMessages(2)
	secondToken := tokenFromLink(t, second.Links()[0])
	if secondToken == firstToken {
		t.Error("the retry re-sent the first token, want a freshly issued action")
	}
	userID, actions := verifyActionsFor(t, w, newAddress)
	if userID == "" {
		t.Fatal("no Account on file after the restart")
	}
	if len(actions) != 2 {
		t.Fatalf("verify_email actions = %d, want 2: the first survived the restart", len(actions))
	}
	superseded, fresh := actions[0], actions[1]
	if superseded.consumedAtMs != nil || fresh.consumedAtMs != nil {
		t.Errorf("an action is consumed before anybody verified: %+v %+v", superseded, fresh)
	}
	// Superseding collapses the older action's expiry to the instant the
	// newer one was issued, so the pre-restart link is already dead by the
	// time the retry's action exists.
	if superseded.expiresAtMs > fresh.createdAtMs {
		t.Errorf("the pre-restart action still expires at %d, after the retry was issued at %d",
			superseded.expiresAtMs, fresh.createdAtMs)
	}
	const dayMs = int64(24 * 60 * 60 * 1000)
	if fresh.expiresAtMs-fresh.createdAtMs != dayMs {
		t.Errorf("the fresh action lives %dms, want the documented %dms",
			fresh.expiresAtMs-fresh.createdAtMs, dayMs)
	}

	// Verify the Account with the fresh link, then read its preferences: the
	// path every real Account takes to a preferences row. They are the
	// values the configuration held at registration, not the restart's.
	if status, body := verifyAt(t, independentWebClient(t), proc.BaseURL, secondToken); status != http.StatusOK {
		t.Fatalf("redeeming the fresh link = %d, want 200: %s", status, body)
	}
	resp, raw := getPreferences(t, signedIn, proc.BaseURL, "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/preferences = %d: %s", resp.StatusCode, raw)
	}
	var prefs struct {
		DefaultHorizonMinutes int             `json:"default_horizon_minutes"`
		Members               bool            `json:"members"`
		BlacklistIDs          []int           `json:"blacklist_ids"`
		MinProfitPerSlot      int64           `json:"min_profit_per_slot"`
		MinNetMargin          float64         `json:"min_net_margin"`
		Display               json.RawMessage `json:"display"`
		Notifications         json.RawMessage `json:"notifications"`
		Version               int             `json:"version"`
		AvailableHorizons     []int           `json:"available_horizons"`
	}
	if err := json.Unmarshal([]byte(raw), &prefs); err != nil {
		t.Fatalf("decode preferences: %v: %s", err, raw)
	}
	if prefs.DefaultHorizonMinutes != 60 || prefs.Members || prefs.MinProfitPerSlot != 1234 ||
		prefs.MinNetMargin != 0.02 || prefs.Version != 1 {
		t.Errorf("preferences = %s, want the registration-time configuration's values at version 1", raw)
	}
	if got := fmt.Sprint(prefs.BlacklistIDs); got != "[4151 2]" {
		t.Errorf("blacklist_ids = %s, want [4151 2]: first occurrences, in order", got)
	}
	if string(prefs.Display) != `{"theme":"system","timezone":"UTC"}` ||
		string(prefs.Notifications) != `{"fills":true,"sound":false}` {
		t.Errorf("display/notifications = %s / %s, want the fixed defaults", prefs.Display, prefs.Notifications)
	}
	if got := fmt.Sprint(prefs.AvailableHorizons); got != "[120 480]" {
		t.Errorf("available_horizons = %s, want the restarted server's tier list [120 480]", got)
	}
}

// TestWebRegistrationRevealsNothingAboutAnExistingAccount pins the
// enumeration contract at the process boundary, and the request-grammar
// refusals alongside it: none of those consumes the send budget, so they fit
// in the same instance.
func TestWebRegistrationRevealsNothingAboutAnExistingAccount(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	client := independentWebClient(t)
	freeStatus, freeBody := registerAt(t, client, proc.BaseURL,
		"register-free@example.com", registerPassword, "Free Person")
	if freeStatus != http.StatusAccepted {
		t.Fatalf("a free address = %d, want 202: %s", freeStatus, freeBody)
	}
	claimedStatus, claimedBody := registerAt(t, client, proc.BaseURL,
		registerExistingMail, registerPassword, "Takeover")
	if claimedStatus != freeStatus || claimedBody != freeBody {
		t.Errorf("an active Account's address answers %d %s, want the free address's %d %s",
			claimedStatus, claimedBody, freeStatus, freeBody)
	}

	// Only the free registration was mailed anything.
	msgs := smtp.WaitForMessages(1)
	smtp.AssertNoMoreMessages(1)
	if msgs[0].To[0] == registerExistingMail {
		t.Error("the existing Account was mailed a verification it never asked for")
	}

	// The existing Account is untouched: same password, same identity.
	existing := independentWebClient(t)
	if resp := e2eLoginClient(t, existing, proc.BaseURL, registerExistingMail, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Errorf("the existing Account's login = %d, want 200", resp.StatusCode)
	}
	takeover := independentWebClient(t)
	if resp := e2eLoginClient(t, takeover, proc.BaseURL, registerExistingMail, registerPassword); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("login with the registration attempt's password = %d, want 401", resp.StatusCode)
	}
	_, meRaw := e2eGetJSON(t, existing, proc.BaseURL, "/api/me")
	if !contains(meRaw, registerExistingUser) || !contains(meRaw, `"status":"active"`) {
		t.Errorf("/api/me = %s, want the same active Account", meRaw)
	}

	// Refusals, none of which may spend budget or write anything.
	for _, tc := range []struct {
		name string
		path string
		body []byte
		want int
	}{
		{"an owner selector in the query", "/api/auth/register?user_id=" + registerExistingUser,
			registerRequestBody("register-query@example.com", registerPassword, "Query"), http.StatusUnprocessableEntity},
		{"an unknown member", "/api/auth/register",
			[]byte(`{"email":"register-unknown@example.com","password":"` + registerPassword + `","display_name":"A","role":"admin"}`),
			http.StatusUnprocessableEntity},
		{"a short password", "/api/auth/register",
			registerRequestBody("register-short@example.com", "short", "Short"), http.StatusUnprocessableEntity},
		{"a malformed address", "/api/auth/register",
			registerRequestBody("not-an-address", registerPassword, "Malformed"), http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := e2ePostJSON(t, client, proc.BaseURL, tc.path, tc.body)
			if body := readAndClose(t, resp); resp.StatusCode != tc.want {
				t.Errorf("POST %s = %d, want %d: %s", tc.path, resp.StatusCode, tc.want, body)
			}
		})
	}

	// CSRF is required, like every other public mutation.
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/register",
		strings.NewReader(string(registerRequestBody("register-nocsrf@example.com", registerPassword, "No CSRF"))))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	noCSRF, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST without CSRF: %v", err)
	}
	if body := readAndClose(t, noCSRF); noCSRF.StatusCode != http.StatusForbidden {
		t.Errorf("a registration without a CSRF token = %d, want 403: %s", noCSRF.StatusCode, body)
	}

	smtp.AssertNoMoreMessages(1)
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var users int
	if err := db.QueryRow(`SELECT count(*) FROM users`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if users != 2 {
		t.Errorf("users rows = %d, want 2 (the seeded Account plus the one accepted registration)", users)
	}
}

// TestWebRegistrationIsRateLimited pins the three-per-rolling-hour send
// budget at the running server, where the limiter registry actually lives.
func TestWebRegistrationIsRateLimited(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	proc, smtp := startWebWithMail(t, w)

	client := independentWebClient(t)
	for i := 1; i <= 3; i++ {
		email := "register-burst-" + string(rune('a'+i-1)) + "@example.com"
		if status, body := registerAt(t, client, proc.BaseURL, email, registerPassword, "Burst"); status != http.StatusAccepted {
			t.Fatalf("registration %d = %d, want 202: %s", i, status, body)
		}
	}
	smtp.WaitForMessages(3)

	status, body := registerAt(t, client, proc.BaseURL, "register-burst-d@example.com", registerPassword, "Burst")
	if status != http.StatusTooManyRequests {
		t.Fatalf("the fourth registration within the hour = %d, want 429: %s", status, body)
	}
	if !contains(body, `"code":"rate_limited"`) {
		t.Errorf("429 body does not carry rate_limited: %s", body)
	}
	smtp.AssertNoMoreMessages(3)
}

// TestWebRegistrationIsUnavailableWithoutMailConfiguration pins api.md's
// "SMTP configuration is mandatory for registration to become available" at
// the compiled binary: the deployment still starts and serves everything
// else, and no Account is left behind that could never be verified.
func TestWebRegistrationIsUnavailableWithoutMailConfiguration(t *testing.T) {
	t.Parallel()
	w := seedRegistrationWorkdir(t)
	proc := w.StartWeb(t, nil)

	client := independentWebClient(t)
	status, body := registerAt(t, client, proc.BaseURL,
		"register-nomail@example.com", registerPassword, "No Mail")
	if status != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/auth/register with no mail configured = %d, want 503: %s", status, body)
	}
	if !contains(body, `"code":"unavailable"`) {
		t.Errorf("body does not carry the unavailable code: %s", body)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var users int
	if err := db.QueryRow(`SELECT count(*) FROM users`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if users != 1 {
		t.Errorf("users rows = %d, want only the seeded Account: an unverifiable Account must not be created", users)
	}
}
