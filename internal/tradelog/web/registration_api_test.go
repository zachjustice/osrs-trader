package web

// registration_api_test.go covers issue #77's POST /api/auth/register
// through SecureHandler, with a hermetic mail.Sink standing in for the
// transport and real limiters.
//
// Most assertions here are about what the route does NOT disclose, so they
// are written as comparisons rather than as expectations about one response:
// the interesting property is that a submission naming a free address, an
// address a pending Account holds, and an address an active, deactivated or
// disabled Account holds produce the same status, the same body bytes, and
// the same consumed budget. A test that only checked "202 with a message"
// would pass while leaking all three apart.
//
// The Sink is also the only way a test can obtain the verification token,
// exactly as a person would obtain it from their inbox -- there is no
// endpoint that reads one back.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/mail"
)

const (
	registerNewAddress = "New.Person@Example.com"
	// registerPassword is distinct from authTestPassword so a test can tell
	// a credential this route stored from one seedCredential stored.
	registerPassword = "registered horse battery staple 42"
	// registerOtherPassword is what a second, unauthorized submission for an
	// address somebody already holds sends. It must never become anybody's
	// credential.
	registerOtherPassword = "attacker horse battery staple 42"
)

// registrationServer is a secure test server whose mail boundary is
// hermetic: the Sink records every message, the LinkBuilder renders against
// the same canonical origin authClient's requests carry, and the limiters
// are the real three-per-hour ones.
func registrationServer(t *testing.T) (*Server, *mail.Sink) {
	t.Helper()
	s := secureTestServer(t)
	sink := &mail.Sink{}
	links, err := mail.NewLinkBuilder("https://example.com")
	if err != nil {
		t.Fatalf("NewLinkBuilder: %v", err)
	}
	s.mail = mail.Service{Transport: sink, Links: links, Limits: mail.NewLimiters(bytes.Repeat([]byte{0x77}, 32))}
	return s, sink
}

func registerBody(email, password, displayName string) []byte {
	b, _ := json.Marshal(registerRequest{Email: email, Password: password, DisplayName: displayName})
	return b
}

// assertLogin performs a login from a fresh client and reports the status,
// so a test can prove which password a credential actually is. loggedIn
// cannot: it only ever submits authTestPassword.
func assertLogin(t *testing.T, s *Server, email, password string, want int) {
	t.Helper()
	rr := newAuthClient(t, s).postCSRF("/api/auth/login", loginBody(email, password))
	if rr.Code != want {
		t.Errorf("login %s = %d, want %d: %s", email, rr.Code, want, rr.Body.String())
	}
}

// register submits one registration from its own client address, so the
// per-address send budget of one call never charges another's.
func register(t *testing.T, s *Server, email, password, displayName string) *httptest.ResponseRecorder {
	t.Helper()
	return newAuthClient(t, s).postJSONCSRF("/api/auth/register",
		registerBody(email, password, displayName))
}

// registeredUser is the durable state of one users row, read through a
// test-owned connection: the route returns none of this, and asserting that
// a retry changed nothing means reading all of it.
type registeredUser struct {
	userID         string
	email          string
	emailKey       string
	displayName    string
	status         string
	role           string
	verifiedAtMs   *int64
	passwordHash   string
	liveActions    int
	registeredEvts int
	resendEvts     int
}

func readUser(t *testing.T, s *Server, emailKey string) registeredUser {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	var got registeredUser
	err := db.QueryRow(`SELECT u.user_id, u.email, u.email_key, u.display_name, u.status, u.role,
		u.email_verified_at_ms, c.password_hash
		FROM users u JOIN password_credentials c ON c.user_id = u.user_id
		WHERE u.email_key = ?`, emailKey).
		Scan(&got.userID, &got.email, &got.emailKey, &got.displayName, &got.status, &got.role,
			&got.verifiedAtMs, &got.passwordHash)
	if err != nil {
		t.Fatalf("read registered Account %q: %v", emailKey, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM account_actions
		WHERE user_id = ? AND purpose = 'verify_email' AND consumed_at_ms IS NULL AND expires_at_ms > ?`,
		got.userID, time.Now().UnixMilli()).Scan(&got.liveActions); err != nil {
		t.Fatalf("count live verifications: %v", err)
	}
	for _, c := range []struct {
		eventType string
		into      *int
	}{
		{"account.registered", &got.registeredEvts},
		{"account.verification_requested", &got.resendEvts},
	} {
		if err := db.QueryRow(`SELECT count(*) FROM security_events
			WHERE subject_user_id = ? AND event_type = ?`, got.userID, c.eventType).Scan(c.into); err != nil {
			t.Fatalf("count %s events: %v", c.eventType, err)
		}
	}
	return got
}

// countUsers is how a test proves a refused registration wrote nothing: the
// server's own Account is the only row a fresh fixture has.
func countUsers(t *testing.T, s *Server) int {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatalf("count users: %v", err)
	}
	return n
}

// -- the created Account ----------------------------------------------------

// TestRegisterCreatesAPendingAccountAndMailsItAVerification is the whole
// happy path: what is written, what is mailed, and -- just as much a part of
// the contract -- what is not.
func TestRegisterCreatesAPendingAccountAndMailsItAVerification(t *testing.T) {
	s, sink := registrationServer(t)
	c := newAuthClient(t, s)

	rr := c.postJSONCSRF("/api/auth/register", registerBody(registerNewAddress, registerPassword, "  New Person  "))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/auth/register = %d, want 202: %s", rr.Code, rr.Body.String())
	}
	if got := decode[messageResponse](t, rr.Body.Bytes()); got.Message != registrationAcceptedMessage {
		t.Errorf("202 message = %q, want the one generic message", got.Message)
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
	}
	// Registering is not signing in.
	if ck, ok := c.sessionCookie(); ok {
		t.Errorf("registration issued a session cookie: %+v", ck)
	}

	stored := readUser(t, s, strings.ToLower(registerNewAddress))
	if stored.status != string(auth.StatusPending) {
		t.Errorf("status = %q, want pending", stored.status)
	}
	if stored.role != string(auth.RoleUser) {
		t.Errorf("role = %q, want user -- this route cannot mint an administrator", stored.role)
	}
	if stored.verifiedAtMs != nil {
		t.Errorf("email_verified_at_ms = %v, want NULL: registering proves nothing about the address", *stored.verifiedAtMs)
	}
	if stored.email != registerNewAddress {
		t.Errorf("email = %q, want the submitted display form %q", stored.email, registerNewAddress)
	}
	if stored.emailKey != strings.ToLower(registerNewAddress) {
		t.Errorf("email_key = %q, want the lowercased lookup key", stored.emailKey)
	}
	if stored.displayName != "New Person" {
		t.Errorf("display_name = %q, want the trimmed label", stored.displayName)
	}
	if stored.liveActions != 1 {
		t.Errorf("live verify_email actions = %d, want exactly 1", stored.liveActions)
	}
	if stored.registeredEvts != 1 || stored.resendEvts != 0 {
		t.Errorf("events = %d registered / %d resend, want 1 / 0", stored.registeredEvts, stored.resendEvts)
	}

	msgs := sink.Messages()
	if len(msgs) != 1 {
		t.Fatalf("sent %d messages, want exactly 1", len(msgs))
	}
	if msgs[0].To != registerNewAddress {
		t.Errorf("message went to %q, want the registered address", msgs[0].To)
	}
	if msgs[0].Kind != mail.KindVerifyEmail {
		t.Errorf("message kind = %q, want %q", msgs[0].Kind, mail.KindVerifyEmail)
	}
	const wantPrefix = "https://example.com/verify-email#"
	if !strings.HasPrefix(msgs[0].Link, wantPrefix) {
		t.Errorf("link = %q, want the canonical origin's verify page: %q", msgs[0].Link, wantPrefix)
	}
	if _, err := auth.ParseActionToken(tokenFrom(t, msgs[0].Link)); err != nil {
		t.Errorf("link fragment is not an action token: %v", err)
	}

	// The credential really is the submitted one: a pending Account may sign
	// in (it simply cannot reach a verified route), so login is what proves
	// the password was stored byte for byte rather than merely accepted.
	assertLogin(t, s, registerNewAddress, registerPassword, http.StatusOK)
}

// TestRegisterMatchesTheAddressCaseInsensitively pins that the identity a
// registration claims is the normalized key, not the spelling: a second
// submission differing only in case is a retry for the same Account, not a
// second Account.
func TestRegisterMatchesTheAddressCaseInsensitively(t *testing.T) {
	s, sink := registrationServer(t)

	if rr := register(t, s, "Case.Person@Example.com", registerPassword, "First"); rr.Code != http.StatusAccepted {
		t.Fatalf("first registration = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := register(t, s, "CASE.PERSON@EXAMPLE.COM", registerOtherPassword, "Second"); rr.Code != http.StatusAccepted {
		t.Fatalf("re-cased registration = %d: %s", rr.Code, rr.Body.String())
	}
	if n := countUsers(t, s); n != 2 {
		t.Errorf("users rows = %d, want 2 (the server's own Account plus one registration)", n)
	}
	stored := readUser(t, s, "case.person@example.com")
	if stored.email != "Case.Person@Example.com" || stored.displayName != "First" {
		t.Errorf("re-casing rewrote the Account: email %q, display_name %q", stored.email, stored.displayName)
	}
	// Both messages went to the stored display form, never the re-cased one
	// the second request echoed.
	for i, msg := range sink.Messages() {
		if msg.To != "Case.Person@Example.com" {
			t.Errorf("message %d went to %q, want the address on file", i, msg.To)
		}
	}
}

// -- retries for a pending Account ------------------------------------------

// TestRegisterRetryResendsForAPendingAccountWithoutChangingIt is the
// "lost the first message" path, and the one that must not become a way to
// take over a pending Account: the retry sends a different password and a
// different label, and neither lands.
func TestRegisterRetryResendsForAPendingAccountWithoutChangingIt(t *testing.T) {
	s, sink := registrationServer(t)

	if rr := register(t, s, registerNewAddress, registerPassword, "New Person"); rr.Code != http.StatusAccepted {
		t.Fatalf("first registration = %d: %s", rr.Code, rr.Body.String())
	}
	before := readUser(t, s, strings.ToLower(registerNewAddress))
	firstToken := tokenFrom(t, sink.Messages()[0].Link)

	retry := register(t, s, registerNewAddress, registerOtherPassword, "Somebody Else")
	if retry.Code != http.StatusAccepted {
		t.Fatalf("retry = %d, want 202: %s", retry.Code, retry.Body.String())
	}

	after := readUser(t, s, strings.ToLower(registerNewAddress))
	if after.userID != before.userID || after.email != before.email ||
		after.displayName != before.displayName || after.status != before.status ||
		after.role != before.role || after.passwordHash != before.passwordHash {
		t.Errorf("the retry changed the Account:\nbefore %+v\nafter  %+v", before, after)
	}
	if after.registeredEvts != 1 {
		t.Errorf("registration events = %d, want the original 1: the retry created nothing", after.registeredEvts)
	}
	if after.resendEvts != 1 {
		t.Errorf("verification-requested events = %d, want 1", after.resendEvts)
	}

	// A fresh action, and only one live: the first link is superseded.
	msgs := sink.Messages()
	if len(msgs) != 2 {
		t.Fatalf("sent %d messages, want 2", len(msgs))
	}
	secondToken := tokenFrom(t, msgs[1].Link)
	if secondToken == firstToken {
		t.Error("the retry re-sent the same token, want a freshly issued action")
	}
	if after.liveActions != 1 {
		t.Errorf("live verify_email actions = %d, want exactly 1 -- older verifications are superseded", after.liveActions)
	}

	// The credential is still the one the FIRST submission chose.
	assertLogin(t, s, registerNewAddress, registerPassword, http.StatusOK)
	assertLogin(t, s, registerNewAddress, registerOtherPassword, http.StatusUnauthorized)
}

// -- enumeration safety -----------------------------------------------------

// TestRegisterRevealsNothingAboutAnyExistingAccount is the criterion the
// widest part of this ticket exists for. A free address, a pending Account's
// address, and an active, deactivated or disabled Account's address all
// answer identically -- same status, same bytes -- and the three Accounts
// that were not pending are untouched.
func TestRegisterRevealsNothingAboutAnyExistingAccount(t *testing.T) {
	s, sink := registrationServer(t)

	existing := []struct {
		status string
		userID auth.UserID
		email  string
	}{
		{"active", "77000001-0000-4000-8000-000000000001", "register-active@example.com"},
		{"deactivated", "77000001-0000-4000-8000-000000000002", "register-deactivated@example.com"},
		{"disabled", "77000001-0000-4000-8000-000000000003", "register-disabled@example.com"},
	}
	for _, acct := range existing {
		seedCredential(t, s.journalPath, acct.userID, acct.email, authTestPassword, acct.status, true)
	}
	// A pending Account, created the way this route creates one.
	const pendingAddress = "register-pending@example.com"
	if rr := register(t, s, pendingAddress, registerPassword, "Pending Person"); rr.Code != http.StatusAccepted {
		t.Fatalf("seeding a pending Account = %d: %s", rr.Code, rr.Body.String())
	}
	sentAfterPending := len(sink.Messages())
	usersAfterPending := countUsers(t, s)

	free := register(t, s, "register-free@example.com", registerPassword, "Free Person")
	freeBody := free.Body.String()
	if free.Code != http.StatusAccepted {
		t.Fatalf("a free address = %d, want 202: %s", free.Code, freeBody)
	}

	pending := register(t, s, pendingAddress, registerOtherPassword, "Retry")
	if pending.Code != free.Code || pending.Body.String() != freeBody {
		t.Errorf("a pending Account's address answers %d %s, want the free address's %d %s",
			pending.Code, pending.Body.String(), free.Code, freeBody)
	}

	for _, acct := range existing {
		rr := register(t, s, acct.email, registerOtherPassword, "Takeover")
		if rr.Code != free.Code || rr.Body.String() != freeBody {
			t.Errorf("a %s Account's address answers %d %s, want the free address's %d %s",
				acct.status, rr.Code, rr.Body.String(), free.Code, freeBody)
		}
	}

	// Two messages left the process: the free registration's and the pending
	// retry's. None of the three ineligible Accounts was mailed anything.
	msgs := sink.Messages()
	if len(msgs) != sentAfterPending+2 {
		t.Fatalf("sent %d messages, want %d", len(msgs), sentAfterPending+2)
	}
	for _, msg := range msgs[sentAfterPending:] {
		for _, acct := range existing {
			if msg.To == acct.email {
				t.Errorf("a %s Account was mailed a verification it never asked for", acct.status)
			}
		}
	}
	// One new row: the free registration. Nothing was created for the others.
	if n := countUsers(t, s); n != usersAfterPending+1 {
		t.Errorf("users rows = %d, want %d", n, usersAfterPending+1)
	}

	// Each ineligible Account is exactly as it was, and its credential is
	// still its own.
	db := openJournalFile(t, s.journalPath)
	for _, acct := range existing {
		var status, role, displayName, email string
		var actions int
		if err := db.QueryRow(`SELECT status, role, display_name, email FROM users WHERE user_id = ?`,
			string(acct.userID)).Scan(&status, &role, &displayName, &email); err != nil {
			t.Fatalf("read %s Account: %v", acct.status, err)
		}
		if status != acct.status || role != "user" || displayName != "Fixture" || email != acct.email {
			t.Errorf("%s Account changed: status %q role %q display_name %q email %q",
				acct.status, status, role, displayName, email)
		}
		if err := db.QueryRow(`SELECT count(*) FROM account_actions WHERE user_id = ?`,
			string(acct.userID)).Scan(&actions); err != nil {
			t.Fatalf("count %s Account actions: %v", acct.status, err)
		}
		if actions != 0 {
			t.Errorf("%s Account has %d actions, want 0: nothing was issued for it", acct.status, actions)
		}
	}
	// The active one still signs in with its own password, and never with
	// the one the registration attempt submitted.
	assertLogin(t, s, existing[0].email, authTestPassword, http.StatusOK)
	assertLogin(t, s, existing[0].email, registerOtherPassword, http.StatusUnauthorized)
}

// TestRegisterConsumesTheSameBudgetOnEveryBranch closes the remaining
// oracle: if only the branch that actually mails something spent the send
// budget, the REMAINING budget would say whether an address is registered.
func TestRegisterConsumesTheSameBudgetOnEveryBranch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *Server) string
	}{
		{"free address", func(t *testing.T, s *Server) string { return "register-budget-free@example.com" }},
		{"active Account's address", func(t *testing.T, s *Server) string {
			const email = "register-budget-active@example.com"
			seedCredential(t, s.journalPath, "77000002-0000-4000-8000-000000000001", email, authTestPassword, "active", true)
			return email
		}},
		{"invalid-but-unroutable address", func(t *testing.T, s *Server) string {
			return "register-budget-nobody@example.com"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := registrationServer(t)
			email := tc.setup(t, s)
			// One client, so the per-address budget of three is what runs out.
			c := newAuthClient(t, s)
			for attempt := 1; attempt <= 3; attempt++ {
				rr := c.postJSONCSRF("/api/auth/register", registerBody(email, registerPassword, "Budget"))
				if rr.Code != http.StatusAccepted {
					t.Fatalf("attempt %d = %d, want 202: %s", attempt, rr.Code, rr.Body.String())
				}
			}
			rr := c.postJSONCSRF("/api/auth/register", registerBody(email, registerPassword, "Budget"))
			if rr.Code != http.StatusTooManyRequests {
				t.Fatalf("the fourth attempt within the hour = %d, want 429: %s", rr.Code, rr.Body.String())
			}
			if rr.Header().Get("Retry-After") == "" {
				t.Error("429 carries no Retry-After")
			}
			if got := decode[errorBody](t, rr.Body.Bytes()); got.Code != "rate_limited" {
				t.Errorf("429 code = %q, want rate_limited", got.Code)
			}
		})
	}
}

// -- unavailability ---------------------------------------------------------

// TestRegisterIsUnavailableWithoutMailAndCreatesNothing pins the criterion
// that registration must not leave behind an Account nobody can verify.
func TestRegisterIsUnavailableWithoutMailAndCreatesNothing(t *testing.T) {
	s := secureTestServer(t) // zero mail.Service: this deployment has no transport
	before := countUsers(t, s)

	rr := register(t, s, registerNewAddress, registerPassword, "New Person")
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/auth/register with no mail configured = %d, want 503: %s", rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()); got.Code != "unavailable" {
		t.Errorf("503 code = %q, want unavailable", got.Code)
	}
	if n := countUsers(t, s); n != before {
		t.Errorf("users rows = %d, want the original %d: no Account may outlive an undeliverable verification", n, before)
	}
}

// TestRegisterReportsADeliveryFailureAndTheAccountRecoversByRetrying is the
// honest half of the same rule: once the Account is committed, a transport
// that then fails is reported rather than hidden behind a 202 promising a
// message nobody will receive -- and a retry is how the person recovers.
func TestRegisterReportsADeliveryFailureAndTheAccountRecoversByRetrying(t *testing.T) {
	s, sink := registrationServer(t)
	sink.Err = mail.ErrMailUnavailable

	rr := register(t, s, registerNewAddress, registerPassword, "New Person")
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("a failed delivery = %d, want 503: %s", rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()); got.Code != "unavailable" {
		t.Errorf("503 code = %q, want unavailable", got.Code)
	}
	// The Account and its action stay committed: the action authorizes
	// nothing until somebody presents a token nobody has.
	committed := readUser(t, s, strings.ToLower(registerNewAddress))
	if committed.status != string(auth.StatusPending) || committed.liveActions != 1 {
		t.Errorf("after a failed delivery: status %q, %d live actions; want pending with 1",
			committed.status, committed.liveActions)
	}
	if len(sink.Messages()) != 0 {
		t.Fatal("the sink recorded a message it reported as failed")
	}

	sink.Err = nil
	retry := register(t, s, registerNewAddress, registerPassword, "New Person")
	if retry.Code != http.StatusAccepted {
		t.Fatalf("the retry once the transport recovered = %d, want 202: %s", retry.Code, retry.Body.String())
	}
	if msgs := sink.Messages(); len(msgs) != 1 || msgs[0].To != registerNewAddress {
		t.Errorf("messages after the retry = %+v, want one to the registered address", msgs)
	}
}

// -- request grammar --------------------------------------------------------

// TestRegisterRefusesEverythingOutsideItsGrammar walks the shared
// request-shape rules for this route. Every case below is refused BEFORE the
// send budget and before any write, which is why one client can run all of
// them: a refusal that consumed budget would be its own denial of service.
func TestRegisterRefusesEverythingOutsideItsGrammar(t *testing.T) {
	s, sink := registrationServer(t)
	before := countUsers(t, s)
	c := newAuthClient(t, s)

	valid := registerBody(registerNewAddress, registerPassword, "New Person")
	for _, tc := range []struct {
		name string
		path string
		body []byte
		want int
	}{
		{"an owner selector in the query", "/api/auth/register?user_id=" + string(testOwnerID), valid, http.StatusUnprocessableEntity},
		{"any query parameter", "/api/auth/register?role=admin", valid, http.StatusUnprocessableEntity},
		{"an unknown member", "/api/auth/register",
			[]byte(`{"email":"a@example.com","password":"` + registerPassword + `","display_name":"A","role":"admin"}`),
			http.StatusUnprocessableEntity},
		{"a repeated member", "/api/auth/register",
			[]byte(`{"email":"a@example.com","email":"b@example.com","password":"` + registerPassword + `","display_name":"A"}`),
			http.StatusUnprocessableEntity},
		{"a missing member", "/api/auth/register",
			[]byte(`{"email":"a@example.com","password":"` + registerPassword + `"}`),
			http.StatusUnprocessableEntity},
		{"a non-string member", "/api/auth/register",
			[]byte(`{"email":"a@example.com","password":` + registerPassword + `,"display_name":"A"}`),
			http.StatusUnprocessableEntity},
		{"a null member", "/api/auth/register",
			[]byte(`{"email":"a@example.com","password":null,"display_name":"A"}`),
			http.StatusUnprocessableEntity},
		{"a JSON array", "/api/auth/register", []byte(`["a@example.com"]`), http.StatusUnprocessableEntity},
		{"trailing content", "/api/auth/register", append(append([]byte{}, valid...), []byte(`{}`)...), http.StatusUnprocessableEntity},
		{"an unpaired surrogate escape in the password", "/api/auth/register",
			[]byte(`{"email":"a@example.com","password":"\ud800xxxxxxxxxxxxxxxx","display_name":"A"}`),
			http.StatusUnprocessableEntity},
		{"a malformed address", "/api/auth/register",
			registerBody("not-an-address", registerPassword, "New Person"), http.StatusUnprocessableEntity},
		{"a short password", "/api/auth/register",
			registerBody("a@example.com", "short", "New Person"), http.StatusUnprocessableEntity},
		{"an empty display name", "/api/auth/register",
			registerBody("a@example.com", registerPassword, "   "), http.StatusUnprocessableEntity},
		{"a control character in the display name", "/api/auth/register",
			registerBody("a@example.com", registerPassword, "New\nPerson"), http.StatusUnprocessableEntity},
		{"an oversized body", "/api/auth/register",
			registerBody("a@example.com", registerPassword, strings.Repeat("x", maxRegisterBodyBytes)),
			http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := c.postJSONCSRF(tc.path, tc.body)
			if rr.Code != tc.want {
				t.Fatalf("POST %s = %d, want %d: %s", tc.path, rr.Code, tc.want, rr.Body.String())
			}
			if got := decode[errorBody](t, rr.Body.Bytes()); got.Detail == "" || got.Code == "" {
				t.Errorf("refusal body = %+v, want the shared {detail, code}", got)
			}
		})
	}

	// Content-Type and CSRF are checked without a token at all.
	noContentType := c.do(http.MethodPost, "/api/auth/register", valid,
		map[string]string{"X-CSRF-Token": c.csrfToken()})
	if noContentType.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a body with no JSON Content-Type = %d, want 415: %s", noContentType.Code, noContentType.Body.String())
	}
	noCSRF := c.do(http.MethodPost, "/api/auth/register", valid,
		map[string]string{"Content-Type": "application/json"})
	if noCSRF.Code != http.StatusForbidden {
		t.Errorf("a registration with no CSRF token = %d, want 403: %s", noCSRF.Code, noCSRF.Body.String())
	}

	if n := countUsers(t, s); n != before {
		t.Errorf("users rows = %d, want the original %d: no refused request may write", n, before)
	}
	if msgs := sink.Messages(); len(msgs) != 0 {
		t.Errorf("refused requests sent %d messages, want 0", len(msgs))
	}
}
