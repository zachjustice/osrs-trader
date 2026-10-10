package web

// verification_api_test.go covers issue #77's two verification-link routes --
// POST /api/auth/email/verification and POST /api/auth/email/verify -- through
// SecureHandler, against the same hermetic mail.Sink and real limiters
// registration_api_test.go uses.
//
// The interesting assertions are again comparisons rather than expectations
// about a single response: the resend's whole body is an address, so what it
// must not disclose is whether that address is one anybody holds, and in what
// state. A test asserting only "202 with a message" would pass while leaking
// every one of those apart. The redemption's are the same shape turned
// around -- every unusable token compared against every other one -- plus the
// two things that must NOT happen when a good one lands: no message, and no
// change to whatever session the caller already had.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/mail"
)

func verificationBody(email string) []byte {
	b, _ := json.Marshal(requestVerificationRequest{Email: email})
	return b
}

// requestVerification submits one resend from its own client address, so the
// per-address send budget of one call never charges another's.
func requestVerification(t *testing.T, s *Server, email string) *httptest.ResponseRecorder {
	t.Helper()
	return newAuthClient(t, s).postJSONCSRF("/api/auth/email/verification", verificationBody(email))
}

// -- the pending Account ----------------------------------------------------

// TestRequestVerificationResendsToAPendingAccountWithoutChangingIt is the
// route's whole purpose: somebody who lost the registration message asks for
// another, gets a fresh link, and finds their Account exactly as they left
// it.
func TestRequestVerificationResendsToAPendingAccountWithoutChangingIt(t *testing.T) {
	s, sink := registrationServer(t)
	if rr := register(t, s, registerNewAddress, registerPassword, "New Person"); rr.Code != http.StatusAccepted {
		t.Fatalf("seeding a pending Account = %d: %s", rr.Code, rr.Body.String())
	}
	before := readUser(t, s, strings.ToLower(registerNewAddress))
	firstToken := tokenFrom(t, sink.Messages()[0].Link)

	// The submitted spelling differs from the stored one: the resend is
	// matched on the normalized key, and the message must still go to the
	// address on file.
	c := newAuthClient(t, s)
	rr := c.postJSONCSRF("/api/auth/email/verification", verificationBody(strings.ToUpper(registerNewAddress)))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/auth/email/verification = %d, want 202: %s", rr.Code, rr.Body.String())
	}
	if got := decode[messageResponse](t, rr.Body.Bytes()); got.Message != registrationAcceptedMessage {
		t.Errorf("202 message = %q, want the one generic message", got.Message)
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
	}
	// Asking for a link is not signing in.
	if ck, ok := c.sessionCookie(); ok {
		t.Errorf("the resend issued a session cookie: %+v", ck)
	}

	after := readUser(t, s, strings.ToLower(registerNewAddress))
	if after.userID != before.userID || after.email != before.email ||
		after.displayName != before.displayName || after.status != before.status ||
		after.role != before.role || after.passwordHash != before.passwordHash {
		t.Errorf("the resend changed the Account:\nbefore %+v\nafter  %+v", before, after)
	}
	if after.verifiedAtMs != nil {
		t.Error("the resend marked the address verified; only redeeming the action may")
	}
	if after.registeredEvts != 1 {
		t.Errorf("registration events = %d, want the original 1: the resend created nothing", after.registeredEvts)
	}
	if after.resendEvts != 1 {
		t.Errorf("verification-requested events = %d, want 1", after.resendEvts)
	}
	if after.liveActions != 1 {
		t.Errorf("live verify_email actions = %d, want exactly 1 -- older verifications are superseded", after.liveActions)
	}

	msgs := sink.Messages()
	if len(msgs) != 2 {
		t.Fatalf("sent %d messages, want 2", len(msgs))
	}
	if msgs[1].To != registerNewAddress {
		t.Errorf("the resend went to %q, want the address on file %q", msgs[1].To, registerNewAddress)
	}
	if tokenFrom(t, msgs[1].Link) == firstToken {
		t.Error("the resend re-sent the first token, want a freshly issued action")
	}
	const wantPrefix = "https://example.com/verify-email#"
	if !strings.HasPrefix(msgs[1].Link, wantPrefix) {
		t.Errorf("link = %q, want the canonical origin's verify page: %q", msgs[1].Link, wantPrefix)
	}

	// The credential is untouched, proven where a pending Account can prove
	// it: the login boundary.
	assertLogin(t, s, registerNewAddress, registerPassword, http.StatusOK)
}

// -- enumeration safety -----------------------------------------------------

// TestRequestVerificationRevealsNothingAboutAnyAddress is the criterion this
// route is widest for. An address nobody holds, a pending Account's address,
// and an active, deactivated or disabled Account's address all answer
// identically, and only the pending one is mailed anything.
func TestRequestVerificationRevealsNothingAboutAnyAddress(t *testing.T) {
	s, sink := registrationServer(t)

	existing := []struct {
		status string
		userID auth.UserID
		email  string
	}{
		{"active", "77000003-0000-4000-8000-000000000001", "verify-active@example.com"},
		{"deactivated", "77000003-0000-4000-8000-000000000002", "verify-deactivated@example.com"},
		{"disabled", "77000003-0000-4000-8000-000000000003", "verify-disabled@example.com"},
	}
	for _, acct := range existing {
		seedCredential(t, s.journalPath, acct.userID, acct.email, authTestPassword, acct.status, true)
	}
	const pendingAddress = "verify-pending@example.com"
	if rr := register(t, s, pendingAddress, registerPassword, "Pending Person"); rr.Code != http.StatusAccepted {
		t.Fatalf("seeding a pending Account = %d: %s", rr.Code, rr.Body.String())
	}
	sentAfterPending := len(sink.Messages())
	usersAfterPending := countUsers(t, s)

	absent := requestVerification(t, s, "verify-nobody@example.com")
	absentBody := absent.Body.String()
	if absent.Code != http.StatusAccepted {
		t.Fatalf("an address nobody holds = %d, want 202: %s", absent.Code, absentBody)
	}

	pending := requestVerification(t, s, pendingAddress)
	if pending.Code != absent.Code || pending.Body.String() != absentBody {
		t.Errorf("a pending Account's address answers %d %s, want the unknown address's %d %s",
			pending.Code, pending.Body.String(), absent.Code, absentBody)
	}
	for _, acct := range existing {
		rr := requestVerification(t, s, acct.email)
		if rr.Code != absent.Code || rr.Body.String() != absentBody {
			t.Errorf("a %s Account's address answers %d %s, want the unknown address's %d %s",
				acct.status, rr.Code, rr.Body.String(), absent.Code, absentBody)
		}
	}

	// Exactly one message left the process: the pending Account's resend.
	msgs := sink.Messages()
	if len(msgs) != sentAfterPending+1 {
		t.Fatalf("sent %d messages, want %d", len(msgs), sentAfterPending+1)
	}
	if msgs[len(msgs)-1].To != pendingAddress {
		t.Errorf("the only message went to %q, want the pending Account", msgs[len(msgs)-1].To)
	}
	// Nothing was created for the address nobody holds.
	if n := countUsers(t, s); n != usersAfterPending {
		t.Errorf("users rows = %d, want the original %d: this route creates no Account", n, usersAfterPending)
	}

	// Each ineligible Account is exactly as it was, with no action minted.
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
}

// TestRequestVerificationConsumesTheSameBudgetOnEveryBranch closes the
// remaining oracle: if only the branch that mails something spent the send
// budget, the REMAINING budget would say whether a pending Account holds the
// address.
func TestRequestVerificationConsumesTheSameBudgetOnEveryBranch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *Server) string
	}{
		{"an address nobody holds", func(t *testing.T, s *Server) string {
			return "verify-budget-nobody@example.com"
		}},
		{"an active Account's address", func(t *testing.T, s *Server) string {
			const email = "verify-budget-active@example.com"
			seedCredential(t, s.journalPath, "77000004-0000-4000-8000-000000000001", email, authTestPassword, "active", true)
			return email
		}},
		{"a pending Account's address", func(t *testing.T, s *Server) string {
			const email = "verify-budget-pending@example.com"
			seedCredential(t, s.journalPath, "77000004-0000-4000-8000-000000000002", email, authTestPassword, "pending", false)
			return email
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := registrationServer(t)
			email := tc.setup(t, s)
			// One client, so the per-address budget of three is what runs out.
			c := newAuthClient(t, s)
			for attempt := 1; attempt <= 3; attempt++ {
				rr := c.postJSONCSRF("/api/auth/email/verification", verificationBody(email))
				if rr.Code != http.StatusAccepted {
					t.Fatalf("attempt %d = %d, want 202: %s", attempt, rr.Code, rr.Body.String())
				}
			}
			rr := c.postJSONCSRF("/api/auth/email/verification", verificationBody(email))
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

// TestRequestVerificationIsUnavailableWithoutMail pins the same
// mail-configuration precondition registration has: a route whose entire
// effect is a message is refused outright rather than half-performed.
func TestRequestVerificationIsUnavailableWithoutMail(t *testing.T) {
	s := secureTestServer(t) // zero mail.Service: this deployment has no transport
	seedCredential(t, s.journalPath, "77000005-0000-4000-8000-000000000001",
		"verify-nomail@example.com", authTestPassword, "pending", false)

	rr := requestVerification(t, s, "verify-nomail@example.com")
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/auth/email/verification with no mail configured = %d, want 503: %s",
			rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()); got.Code != "unavailable" {
		t.Errorf("503 code = %q, want unavailable", got.Code)
	}
	db := openJournalFile(t, s.journalPath)
	var actions int
	if err := db.QueryRow(`SELECT count(*) FROM account_actions`).Scan(&actions); err != nil {
		t.Fatal(err)
	}
	if actions != 0 {
		t.Errorf("account_actions rows = %d, want 0: nothing is issued that cannot be delivered", actions)
	}
}

// TestRequestVerificationReportsADeliveryFailure is the honest half: once the
// fresh action is committed, a transport that then fails is reported rather
// than hidden behind a 202 promising a message nobody will receive.
func TestRequestVerificationReportsADeliveryFailure(t *testing.T) {
	s, sink := registrationServer(t)
	if rr := register(t, s, registerNewAddress, registerPassword, "New Person"); rr.Code != http.StatusAccepted {
		t.Fatalf("seeding a pending Account = %d: %s", rr.Code, rr.Body.String())
	}
	sink.Err = mail.ErrMailUnavailable

	rr := requestVerification(t, s, registerNewAddress)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("a failed delivery = %d, want 503: %s", rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()); got.Code != "unavailable" {
		t.Errorf("503 code = %q, want unavailable", got.Code)
	}
	stored := readUser(t, s, strings.ToLower(registerNewAddress))
	if stored.liveActions != 1 {
		t.Errorf("live verify_email actions = %d, want 1: the fresh action stays committed", stored.liveActions)
	}
	if len(sink.Messages()) != 1 {
		t.Fatalf("the sink recorded %d messages, want only the registration's", len(sink.Messages()))
	}

	sink.Err = nil
	retry := requestVerification(t, s, registerNewAddress)
	if retry.Code != http.StatusAccepted {
		t.Fatalf("the retry once the transport recovered = %d, want 202: %s", retry.Code, retry.Body.String())
	}
	if msgs := sink.Messages(); len(msgs) != 2 || msgs[1].To != registerNewAddress {
		t.Errorf("messages after the retry = %+v, want a second one to the pending address", msgs)
	}
}

// -- request grammar --------------------------------------------------------

// TestRequestVerificationRefusesEverythingOutsideItsGrammar walks the shared
// request-shape rules. Every case below is refused BEFORE the send budget and
// before any write, which is why one client can run all of them.
func TestRequestVerificationRefusesEverythingOutsideItsGrammar(t *testing.T) {
	s, sink := registrationServer(t)
	if rr := register(t, s, registerNewAddress, registerPassword, "New Person"); rr.Code != http.StatusAccepted {
		t.Fatalf("seeding a pending Account = %d: %s", rr.Code, rr.Body.String())
	}
	before := readUser(t, s, strings.ToLower(registerNewAddress))
	sentBefore := len(sink.Messages())
	c := newAuthClient(t, s)

	valid := verificationBody(registerNewAddress)
	for _, tc := range []struct {
		name string
		path string
		body []byte
		want int
	}{
		{"an owner selector in the query", "/api/auth/email/verification?user_id=" + string(testOwnerID),
			valid, http.StatusUnprocessableEntity},
		{"any query parameter", "/api/auth/email/verification?resend=1", valid, http.StatusUnprocessableEntity},
		{"an unknown member", "/api/auth/email/verification",
			[]byte(`{"email":"a@example.com","user_id":"` + string(testOwnerID) + `"}`),
			http.StatusUnprocessableEntity},
		{"a missing member", "/api/auth/email/verification", []byte(`{}`), http.StatusUnprocessableEntity},
		{"a non-string member", "/api/auth/email/verification",
			[]byte(`{"email":42}`), http.StatusUnprocessableEntity},
		{"a null member", "/api/auth/email/verification",
			[]byte(`{"email":null}`), http.StatusUnprocessableEntity},
		{"a JSON array", "/api/auth/email/verification", []byte(`["a@example.com"]`), http.StatusUnprocessableEntity},
		{"trailing content", "/api/auth/email/verification",
			append(append([]byte{}, valid...), []byte(`{}`)...), http.StatusUnprocessableEntity},
		{"a malformed address", "/api/auth/email/verification",
			verificationBody("not-an-address"), http.StatusUnprocessableEntity},
		{"an oversized body", "/api/auth/email/verification",
			verificationBody(strings.Repeat("x", maxVerificationBodyBytes) + "@example.com"),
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
	noContentType := c.do(http.MethodPost, "/api/auth/email/verification", valid,
		map[string]string{"X-CSRF-Token": c.csrfToken()})
	if noContentType.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a body with no JSON Content-Type = %d, want 415: %s", noContentType.Code, noContentType.Body.String())
	}
	noCSRF := c.do(http.MethodPost, "/api/auth/email/verification", valid,
		map[string]string{"Content-Type": "application/json"})
	if noCSRF.Code != http.StatusForbidden {
		t.Errorf("a resend with no CSRF token = %d, want 403: %s", noCSRF.Code, noCSRF.Body.String())
	}

	if after := readUser(t, s, strings.ToLower(registerNewAddress)); after != before {
		t.Errorf("a refused request wrote something:\nbefore %+v\nafter  %+v", before, after)
	}
	if msgs := sink.Messages(); len(msgs) != sentBefore {
		t.Errorf("refused requests sent %d messages, want the original %d", len(msgs), sentBefore)
	}
}

// -- redemption: POST /api/auth/email/verify --------------------------------
//
// The interesting assertions here are the opposite shape to the resend's.
// This route's body is a token rather than an address, so there is nothing to
// enumerate; what it must not disclose is WHY a token is unusable, and what it
// must not do is sign anybody in. Both are written as comparisons: every
// unusable case against each other, and the caller's session cookie against
// itself.

func verifyBody(token string) []byte {
	b, _ := json.Marshal(verifyEmailRequest{Token: token})
	return b
}

// verifyEmail submits one redemption from its own client address, so the
// per-address redemption budget of one call never charges another's.
func verifyEmail(t *testing.T, s *Server, token string) *httptest.ResponseRecorder {
	t.Helper()
	return newAuthClient(t, s).postJSONCSRF("/api/auth/email/verify", verifyBody(token))
}

// registerAndToken performs one registration and returns the token from the
// message it caused, exactly as a person would read it out of their inbox.
func registerAndToken(t *testing.T, s *Server, sink *mail.Sink, email, displayName string) string {
	t.Helper()
	before := len(sink.Messages())
	if rr := register(t, s, email, registerPassword, displayName); rr.Code != http.StatusAccepted {
		t.Fatalf("seeding a pending Account = %d: %s", rr.Code, rr.Body.String())
	}
	msgs := sink.Messages()
	if len(msgs) != before+1 {
		t.Fatalf("registration sent %d messages, want exactly one more than %d", len(msgs), before)
	}
	return tokenFrom(t, msgs[len(msgs)-1].Link)
}

// verifiedState is the durable half of what a redemption must have done: the
// Account's status and verification time, and whether its action was burned.
type verifiedState struct {
	status       string
	role         string
	email        string
	verifiedAtMs *int64
	liveActions  int
	usedActions  int
	// verifiedEvents is how many account.verified security events the
	// activation appended. A refused redemption must leave it at zero, and a
	// successful one must not have to be taken on trust.
	verifiedEvents int
}

func readVerifiedState(t *testing.T, s *Server, emailKey string) verifiedState {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	var got verifiedState
	var userID string
	if err := db.QueryRow(`SELECT user_id, status, role, email, email_verified_at_ms
		FROM users WHERE email_key = ?`, emailKey).
		Scan(&userID, &got.status, &got.role, &got.email, &got.verifiedAtMs); err != nil {
		t.Fatalf("read Account %q: %v", emailKey, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM account_actions
		WHERE user_id = ? AND consumed_at_ms IS NULL AND expires_at_ms > ?`,
		userID, time.Now().UnixMilli()).Scan(&got.liveActions); err != nil {
		t.Fatalf("count live actions: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM account_actions
		WHERE user_id = ? AND consumed_at_ms IS NOT NULL`, userID).Scan(&got.usedActions); err != nil {
		t.Fatalf("count consumed actions: %v", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM security_events
		WHERE subject_user_id = ? AND event_type = ?`,
		userID, journal.EventTypeAccountVerified).Scan(&got.verifiedEvents); err != nil {
		t.Fatalf("count verification events: %v", err)
	}
	return got
}

// TestVerifyEmailActivatesTheAccountItsLinkWasSentTo is the route's whole
// purpose: the token from the registration message turns the pending Account
// active, records when, burns the link, and signs nobody in.
func TestVerifyEmailActivatesTheAccountItsLinkWasSentTo(t *testing.T) {
	s, sink := registrationServer(t)
	token := registerAndToken(t, s, sink, registerNewAddress, "New Person")
	sentByRegistration := len(sink.Messages())

	c := newAuthClient(t, s)
	before := time.Now().UnixMilli()
	rr := c.postJSONCSRF("/api/auth/email/verify", verifyBody(token))
	after := time.Now().UnixMilli()
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/email/verify = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if got := decode[messageResponse](t, rr.Body.Bytes()); got.Message != verifiedMessage {
		t.Errorf("200 message = %q, want %q", got.Message, verifiedMessage)
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
	}
	// Following a link out of a mailbox is not signing in.
	if ck, ok := c.sessionCookie(); ok {
		t.Errorf("the redemption issued a session cookie: %+v", ck)
	}

	stored := readVerifiedState(t, s, strings.ToLower(registerNewAddress))
	if stored.status != "active" {
		t.Errorf("status = %q, want active", stored.status)
	}
	if stored.verifiedAtMs == nil {
		t.Fatal("email_verified_at_ms is null; the verification time was not recorded")
	}
	if *stored.verifiedAtMs < before || *stored.verifiedAtMs > after {
		t.Errorf("email_verified_at_ms = %d, want the instant of this request (%d..%d)",
			*stored.verifiedAtMs, before, after)
	}
	if stored.usedActions != 1 || stored.liveActions != 0 {
		t.Errorf("actions after verifying = %d consumed / %d live, want 1 / 0",
			stored.usedActions, stored.liveActions)
	}
	// The activation is auditable, like every other lifecycle transition: its
	// success event is written in the same transaction as the status change.
	if stored.verifiedEvents != 1 {
		t.Errorf("wrote %d %s events, want exactly 1",
			stored.verifiedEvents, journal.EventTypeAccountVerified)
	}
	if len(sink.Messages()) != sentByRegistration {
		t.Errorf("the redemption sent %d messages, want the registration's %d: this route mails nothing",
			len(sink.Messages()), sentByRegistration)
	}

	// The Account is now one that can reach a verified route, with the
	// password its registration chose and nothing else changed.
	verified := newAuthClient(t, s)
	if rr := verified.postCSRF("/api/auth/login", loginBody(registerNewAddress, registerPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login after verifying = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	me := verified.do(http.MethodGet, "/api/me", nil, nil)
	if me.Code != http.StatusOK {
		t.Fatalf("GET /api/me = %d: %s", me.Code, me.Body.String())
	}
	if body := me.Body.String(); !strings.Contains(body, `"status":"active"`) ||
		!strings.Contains(body, `"email_verified":true`) {
		t.Errorf("/api/me = %s, want an active, verified Account", body)
	}
	if rr := verified.do(http.MethodGet, "/api/offers", nil, nil); rr.Code != http.StatusOK {
		t.Errorf("a verified route after verifying = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

// TestVerifyEmailLeavesAPendingSessionInPlace is criterion 7: the redemption
// neither creates nor rotates nor revokes a Browser session, and the session
// the Account already had observes the activation on its next request.
func TestVerifyEmailLeavesAPendingSessionInPlace(t *testing.T) {
	s, sink := registrationServer(t)
	token := registerAndToken(t, s, sink, registerNewAddress, "New Person")

	// The person signs in while still pending -- which a pending Account may
	// do -- and is refused the verified-only route.
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody(registerNewAddress, registerPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login while pending = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	sessionBefore, ok := c.sessionCookie()
	if !ok {
		t.Fatal("no session cookie after logging in")
	}
	denied := c.do(http.MethodGet, "/api/offers", nil, nil)
	if denied.Code != http.StatusForbidden ||
		decode[errorBody](t, denied.Body.Bytes()).Code != "email_verification_required" {
		t.Fatalf("a pending session's GET /api/offers = %d %s, want email_verification_required",
			denied.Code, denied.Body.String())
	}
	db := openJournalFile(t, s.journalPath)
	var sessionsBefore int
	if err := db.QueryRow(`SELECT count(*) FROM browser_sessions`).Scan(&sessionsBefore); err != nil {
		t.Fatal(err)
	}

	// Somebody opens the link -- in a different browser, as a mail client's
	// default browser routinely is -- and redeems it.
	if rr := verifyEmail(t, s, token); rr.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/email/verify = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	// The original session was not reissued, not revoked, and is now allowed
	// through the same route that refused it a moment ago.
	sessionAfter, ok := c.sessionCookie()
	if !ok {
		t.Fatal("the redemption cleared the caller's session cookie")
	}
	if sessionAfter.Value != sessionBefore.Value {
		t.Errorf("session cookie rotated: %q -> %q", sessionBefore.Value, sessionAfter.Value)
	}
	var sessionsAfter int
	if err := db.QueryRow(`SELECT count(*) FROM browser_sessions`).Scan(&sessionsAfter); err != nil {
		t.Fatal(err)
	}
	if sessionsAfter != sessionsBefore {
		t.Errorf("browser_sessions rows = %d, want the original %d: verification creates and revokes none",
			sessionsAfter, sessionsBefore)
	}
	if rr := c.do(http.MethodGet, "/api/offers", nil, nil); rr.Code != http.StatusOK {
		t.Errorf("the same session's GET /api/offers after verification = %d, want 200: %s",
			rr.Code, rr.Body.String())
	}
}

// TestVerifyEmailTreatsThePendingAdministratorLikeAnybodyElse is criterion
// 8's redemption half: the administrator `flip accounts bootstrap` created
// proves its address through the same route, with the same token, and gains
// nothing from its role.
func TestVerifyEmailTreatsThePendingAdministratorLikeAnybodyElse(t *testing.T) {
	s, sink := registrationServer(t)
	const adminEmail = "operator@example.com"
	const adminID = auth.UserID("77000006-0000-4000-8000-000000000001")
	seedCredential(t, s.journalPath, adminID, adminEmail, authTestPassword, "pending", false)
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE users SET role = 'admin' WHERE user_id = ?`, string(adminID)); err != nil {
		t.Fatalf("promote the fixture to administrator: %v", err)
	}

	// It gets its link the same way anybody else does: by asking for one.
	if rr := requestVerification(t, s, adminEmail); rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/auth/email/verification = %d, want 202: %s", rr.Code, rr.Body.String())
	}
	msgs := sink.Messages()
	if len(msgs) != 1 || msgs[0].To != adminEmail {
		t.Fatalf("messages = %+v, want one to the administrator", msgs)
	}

	rr := verifyEmail(t, s, tokenFrom(t, msgs[0].Link))
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/email/verify = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	if got := decode[messageResponse](t, rr.Body.Bytes()); got.Message != verifiedMessage {
		t.Errorf("the administrator's 200 message = %q, want the same one everybody gets", got.Message)
	}
	stored := readVerifiedState(t, s, adminEmail)
	if stored.status != "active" || stored.verifiedAtMs == nil {
		t.Errorf("administrator after verifying = %+v, want active and verified", stored)
	}
	if stored.role != "admin" {
		t.Errorf("role = %q, want admin: verifying neither grants nor drops privilege", stored.role)
	}
	if stored.usedActions != 1 || stored.liveActions != 0 {
		t.Errorf("actions = %d consumed / %d live, want 1 / 0: no privileged token behavior",
			stored.usedActions, stored.liveActions)
	}
}

// TestVerifyEmailRefusesEveryUnusableTokenIdentically is criterion 6. Each
// case below is a different reason a token cannot be redeemed, and the route
// must answer all of them with the same bytes -- otherwise the response tells
// a holder of a dead link which kind of dead it is, and by extension what the
// Account behind it is doing.
func TestVerifyEmailRefusesEveryUnusableTokenIdentically(t *testing.T) {
	s, sink := registrationServer(t)

	// A baseline every case is compared against: a token this system never
	// issued, for an Account that does not exist.
	unknown, err := auth.NewActionToken()
	if err != nil {
		t.Fatal(err)
	}
	baseline := verifyEmail(t, s, string(unknown))
	baselineBody := baseline.Body.String()
	if baseline.Code != http.StatusUnprocessableEntity {
		t.Fatalf("an unknown token = %d, want 422: %s", baseline.Code, baselineBody)
	}
	if got := decode[errorBody](t, baseline.Body.Bytes()); got.Code != "invalid_action" {
		t.Errorf("422 code = %q, want invalid_action", got.Code)
	}

	for _, tc := range []struct {
		name string
		// token returns the value to submit, having arranged for it to be
		// unusable for this case's reason.
		token func(t *testing.T) string
	}{
		{"a token that is not even this system's spelling", func(t *testing.T) string {
			return "not-a-token"
		}},
		{"an empty token", func(t *testing.T) string { return "" }},
		{"an expired link", func(t *testing.T) string {
			token := registerAndToken(t, s, sink, "verify-expired@example.com", "Expired")
			db := openJournalFile(t, s.journalPath)
			// Age both timestamps so creation precedes expiry even when
			// registration finishes within the same millisecond it started.
			if _, err := db.Exec(`UPDATE account_actions SET created_at_ms = 1000, expires_at_ms = 2000
				WHERE user_id = (SELECT user_id FROM users WHERE email_key = 'verify-expired@example.com')`); err != nil {
				t.Fatalf("age the action: %v", err)
			}
			return token
		}},
		{"a link superseded by a newer one", func(t *testing.T) string {
			const email = "verify-superseded@example.com"
			token := registerAndToken(t, s, sink, email, "Superseded")
			if rr := requestVerification(t, s, email); rr.Code != http.StatusAccepted {
				t.Fatalf("resend = %d: %s", rr.Code, rr.Body.String())
			}
			return token
		}},
		{"a link already redeemed", func(t *testing.T) string {
			token := registerAndToken(t, s, sink, "verify-consumed@example.com", "Consumed")
			if rr := verifyEmail(t, s, token); rr.Code != http.StatusOK {
				t.Fatalf("the first redemption = %d: %s", rr.Code, rr.Body.String())
			}
			return token
		}},
		{"a token issued for another purpose", func(t *testing.T) string {
			const email = "verify-wrong-purpose@example.com"
			const id = auth.UserID("77000007-0000-4000-8000-000000000001")
			seedCredential(t, s.journalPath, id, email, authTestPassword, "pending", false)
			j, err := s.rawJournal()
			if err != nil {
				t.Fatal(err)
			}
			target, err := auth.NormalizeEmail("verify-wrong-purpose-target@example.com")
			if err != nil {
				t.Fatal(err)
			}
			issued, err := j.AccountActions().Issue(context.Background(), journal.NewAction{
				UserID: id, Purpose: auth.ActionChangeEmail, Target: &target, NowMs: nowMS(),
			})
			if err != nil {
				t.Fatalf("issue a change_email action: %v", err)
			}
			return string(issued.Token)
		}},
		{"a link whose Account is no longer pending", func(t *testing.T) string {
			const email = "verify-deactivated@example.com"
			token := registerAndToken(t, s, sink, email, "Deactivated")
			db := openJournalFile(t, s.journalPath)
			if _, err := db.Exec(`UPDATE users SET status = 'deactivated' WHERE email_key = ?`, email); err != nil {
				t.Fatalf("deactivate the Account: %v", err)
			}
			return token
		}},
		{"a link whose Account has since changed its address", func(t *testing.T) string {
			const email = "verify-moved@example.com"
			token := registerAndToken(t, s, sink, email, "Moved")
			db := openJournalFile(t, s.journalPath)
			if _, err := db.Exec(`UPDATE users SET email = 'verify-elsewhere@example.com',
				email_key = 'verify-elsewhere@example.com' WHERE email_key = ?`, email); err != nil {
				t.Fatalf("move the Account's address: %v", err)
			}
			return token
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := verifyEmail(t, s, tc.token(t))
			if rr.Code != baseline.Code || rr.Body.String() != baselineBody {
				t.Errorf("%s answers %d %s, want the unknown token's %d %s",
					tc.name, rr.Code, rr.Body.String(), baseline.Code, baselineBody)
			}
		})
	}

	// No partial mutation: every Account above is exactly as its case left
	// it, and the two refusals that had a live token to burn still have it.
	for _, want := range []struct {
		emailKey string
		status   string
		verified bool
		live     int
		used     int
		// events is how many account.verified events the Account accumulated:
		// exactly one for the single genuine redemption below, and none for a
		// refusal, whose rollback must take its event with it.
		events int
	}{
		// Aged out and superseded: nothing to consume, nothing consumed.
		{"verify-expired@example.com", "pending", false, 0, 0, 0},
		{"verify-superseded@example.com", "pending", false, 1, 0, 0},
		// Redeemed once, and the replay changed nothing.
		{"verify-consumed@example.com", "active", true, 0, 1, 1},
		// The two changed preconditions: the refusal rolled the consumption
		// back, so each Account still holds a LIVE token it never burned.
		{"verify-deactivated@example.com", "deactivated", false, 1, 0, 0},
		{"verify-elsewhere@example.com", "pending", false, 1, 0, 0},
	} {
		got := readVerifiedState(t, s, want.emailKey)
		if got.status != want.status || (got.verifiedAtMs != nil) != want.verified ||
			got.liveActions != want.live || got.usedActions != want.used ||
			got.verifiedEvents != want.events {
			t.Errorf("%s = %+v, want status %q verified %v, %d live / %d consumed actions, %d events",
				want.emailKey, got, want.status, want.verified, want.live, want.used, want.events)
		}
	}
}

// TestVerifyEmailNeedsNoMailTransport pins the deliberate difference from the
// two routes that send: a link that was delivered while the deployment could
// send must still be redeemable after the transport goes away, because
// redemption sends nothing.
func TestVerifyEmailNeedsNoMailTransport(t *testing.T) {
	s, sink := registrationServer(t)
	token := registerAndToken(t, s, sink, registerNewAddress, "New Person")

	s.mail = mail.Service{} // the transport is gone; the link is still good

	rr := verifyEmail(t, s, token)
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/email/verify with no mail configured = %d, want 200: %s",
			rr.Code, rr.Body.String())
	}
	if stored := readVerifiedState(t, s, strings.ToLower(registerNewAddress)); stored.status != "active" ||
		stored.verifiedAtMs == nil {
		t.Errorf("Account after verifying = %+v, want active and verified", stored)
	}
}

// TestVerifyEmailIsRateLimitedByClientAddress pins the budget this route
// takes -- the shared public action-redemption one, keyed by trusted client
// address -- and, just as importantly, that it is NOT a mail send budget: a
// redemption attempt must not exhaust anybody's ability to ask for a link.
func TestVerifyEmailIsRateLimitedByClientAddress(t *testing.T) {
	s, sink := registrationServer(t)
	unknown, err := auth.NewActionToken()
	if err != nil {
		t.Fatal(err)
	}

	c := newAuthClient(t, s)
	for attempt := 1; attempt <= actionRedeemLimiterConfig.Burst; attempt++ {
		if rr := c.postJSONCSRF("/api/auth/email/verify", verifyBody(string(unknown))); rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d = %d, want 422: %s", attempt, rr.Code, rr.Body.String())
		}
	}
	rr := c.postJSONCSRF("/api/auth/email/verify", verifyBody(string(unknown)))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt %d = %d, want 429: %s", actionRedeemLimiterConfig.Burst+1, rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Error("429 carries no Retry-After")
	}
	if got := decode[errorBody](t, rr.Body.Bytes()); got.Code != "rate_limited" {
		t.Errorf("429 code = %q, want rate_limited", got.Code)
	}

	// The send budget is untouched: the same client can still ask for a link
	// the full three times.
	for attempt := 1; attempt <= 3; attempt++ {
		if rr := c.postJSONCSRF("/api/auth/email/verification",
			verificationBody("verify-budget@example.com")); rr.Code != http.StatusAccepted {
			t.Fatalf("resend %d after the redemption budget ran out = %d, want 202: %s",
				attempt, rr.Code, rr.Body.String())
		}
	}
	if len(sink.Messages()) != 0 {
		t.Errorf("sent %d messages, want 0: nothing holds that address", len(sink.Messages()))
	}
}

// TestVerifyEmailRefusesEverythingOutsideItsGrammar walks the shared
// request-shape rules, and proves that none of them redeems anything.
func TestVerifyEmailRefusesEverythingOutsideItsGrammar(t *testing.T) {
	s, sink := registrationServer(t)
	token := registerAndToken(t, s, sink, registerNewAddress, "New Person")
	before := readVerifiedState(t, s, strings.ToLower(registerNewAddress))

	valid := verifyBody(token)
	for _, tc := range []struct {
		name string
		path string
		body []byte
		want int
	}{
		{"an owner selector in the query", "/api/auth/email/verify?user_id=" + string(testOwnerID),
			valid, http.StatusUnprocessableEntity},
		{"any query parameter", "/api/auth/email/verify?token=" + token, nil, http.StatusUnprocessableEntity},
		{"an unknown member", "/api/auth/email/verify",
			[]byte(`{"token":"` + token + `","user_id":"` + string(testOwnerID) + `"}`),
			http.StatusUnprocessableEntity},
		{"a missing member", "/api/auth/email/verify", []byte(`{}`), http.StatusUnprocessableEntity},
		{"a non-string member", "/api/auth/email/verify", []byte(`{"token":42}`), http.StatusUnprocessableEntity},
		{"a null member", "/api/auth/email/verify", []byte(`{"token":null}`), http.StatusUnprocessableEntity},
		{"a JSON array", "/api/auth/email/verify", []byte(`["` + token + `"]`), http.StatusUnprocessableEntity},
		{"trailing content", "/api/auth/email/verify",
			append(append([]byte{}, valid...), []byte(`{}`)...), http.StatusUnprocessableEntity},
		{"an oversized body", "/api/auth/email/verify",
			verifyBody(strings.Repeat("x", maxVerificationBodyBytes)), http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A fresh client per case: the redemption budget is keyed by
			// client address, and this table is longer than its burst.
			rr := newAuthClient(t, s).postJSONCSRF(tc.path, tc.body)
			if rr.Code != tc.want {
				t.Fatalf("POST %s = %d, want %d: %s", tc.path, rr.Code, tc.want, rr.Body.String())
			}
			if got := decode[errorBody](t, rr.Body.Bytes()); got.Detail == "" || got.Code == "" {
				t.Errorf("refusal body = %+v, want the shared {detail, code}", got)
			}
		})
	}

	// Content-Type and CSRF are checked without a token at all.
	c := newAuthClient(t, s)
	noContentType := c.do(http.MethodPost, "/api/auth/email/verify", valid,
		map[string]string{"X-CSRF-Token": c.csrfToken()})
	if noContentType.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a body with no JSON Content-Type = %d, want 415: %s", noContentType.Code, noContentType.Body.String())
	}
	noCSRF := c.do(http.MethodPost, "/api/auth/email/verify", valid,
		map[string]string{"Content-Type": "application/json"})
	if noCSRF.Code != http.StatusForbidden {
		t.Errorf("a redemption with no CSRF token = %d, want 403: %s", noCSRF.Code, noCSRF.Body.String())
	}

	if after := readVerifiedState(t, s, strings.ToLower(registerNewAddress)); after != before {
		t.Errorf("a refused request redeemed something:\nbefore %+v\nafter  %+v", before, after)
	}
	// And the link it kept refusing is still good.
	if rr := verifyEmail(t, s, token); rr.Code != http.StatusOK {
		t.Errorf("the token after every refusal = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}
