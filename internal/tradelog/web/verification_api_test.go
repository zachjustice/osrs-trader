package web

// verification_api_test.go covers issue #77's POST /api/auth/email/verification
// through SecureHandler, against the same hermetic mail.Sink and real
// limiters registration_api_test.go uses.
//
// The interesting assertions are again comparisons rather than expectations
// about a single response: this route's whole body is an address, so what it
// must not disclose is whether that address is one anybody holds, and in what
// state. A test asserting only "202 with a message" would pass while leaking
// every one of those apart.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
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
