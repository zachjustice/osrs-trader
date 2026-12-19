package web

// password_reset_api_test.go covers the two endpoints through SecureHandler
// with a hermetic mail.Sink: POST /api/auth/password/reset-request and POST
// /api/auth/password/reset. It follows the same shape email_change_api_test.go
// uses for the request/confirm pair, since both features compose the same
// journal.AccountActions machinery.

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/mail"
)

const (
	resetOwnerID = auth.UserID("78787878-0000-4787-8787-000000000001")
	resetOwner   = "reset-owner@example.com"
)

// passwordResetServer is a secure test server with a hermetic mail
// boundary, mirroring emailChangeServer.
func passwordResetServer(t *testing.T) (*Server, *mail.Sink) {
	t.Helper()
	s := secureTestServer(t)
	sink := &mail.Sink{}
	links, err := mail.NewLinkBuilder("https://example.com")
	if err != nil {
		t.Fatalf("NewLinkBuilder: %v", err)
	}
	s.mail = mail.Service{Transport: sink, Links: links, Limits: mail.NewLimiters(bytes.Repeat([]byte{0x44}, 32))}
	seedCredential(t, s.journalPath, resetOwnerID, resetOwner, authTestPassword, "active", true)
	return s, sink
}

func resetRequestBody(email string) []byte {
	b, _ := json.Marshal(requestPasswordResetRequest{Email: email})
	return b
}

func resetBody(token, newPassword string) []byte {
	b, _ := json.Marshal(resetPasswordRequest{Token: token, NewPassword: newPassword})
	return b
}

func (c *authClient) postResetCSRF(path string, body []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.do(http.MethodPost, path, body, map[string]string{
		"X-CSRF-Token": c.csrfToken(),
		"Content-Type": "application/json",
	})
}

// requestReset performs a successful reset request and returns the token
// from the message the Sink recorded.
func requestReset(t *testing.T, sink *mail.Sink, c *authClient, email string) string {
	t.Helper()
	before := len(sink.Messages())
	rr := c.postResetCSRF("/api/auth/password/reset-request", resetRequestBody(email))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/auth/password/reset-request = %d, want 202: %s", rr.Code, rr.Body.String())
	}
	msgs := sink.Messages()
	if len(msgs) != before+1 {
		t.Fatalf("sent %d messages, want exactly one more than %d", len(msgs), before)
	}
	return tokenFrom(t, msgs[len(msgs)-1].Link)
}

func accountStatus(t *testing.T, s *Server, userID auth.UserID) string {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	var status string
	if err := db.QueryRow(`SELECT status FROM users WHERE user_id = ?`, string(userID)).Scan(&status); err != nil {
		t.Fatalf("read status for %s: %v", userID, err)
	}
	return status
}

// -- POST /api/auth/password/reset-request -----------------------------------

func TestPasswordResetRequestSendsALinkAndChangesNothing(t *testing.T) {
	s, sink := passwordResetServer(t)
	public := newAuthClient(t, s)

	rr := public.postResetCSRF("/api/auth/password/reset-request", resetRequestBody(resetOwner))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/auth/password/reset-request = %d, want 202: %s", rr.Code, rr.Body.String())
	}
	if got := decode[messageResponse](t, rr.Body.Bytes()); got.Message == "" {
		t.Error("202 body carries no message")
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
	}

	msgs := sink.Messages()
	if len(msgs) != 1 {
		t.Fatalf("sent %d messages, want exactly 1", len(msgs))
	}
	if msgs[0].To != resetOwner {
		t.Errorf("message went to %q, want the Account's address", msgs[0].To)
	}
	if msgs[0].Kind != mail.KindResetPassword {
		t.Errorf("message kind = %q, want %q", msgs[0].Kind, mail.KindResetPassword)
	}
	const wantPrefix = "https://example.com/reset-password#"
	if !strings.HasPrefix(msgs[0].Link, wantPrefix) {
		t.Errorf("link = %q, want the canonical origin and reset page: %q", msgs[0].Link, wantPrefix)
	}
	if _, err := auth.ParseActionToken(tokenFrom(t, msgs[0].Link)); err != nil {
		t.Errorf("link fragment is not an action token: %v", err)
	}

	// The password is untouched: the old one still logs in.
	fresh := newAuthClient(t, s)
	if rr := fresh.postCSRF("/api/auth/login", loginBody(resetOwner, authTestPassword)); rr.Code != http.StatusOK {
		t.Errorf("login with the unchanged password = %d, want 200", rr.Code)
	}
}

// TestPasswordResetRequestIsIndistinguishableAcrossAccountStates pins the
// enumeration-safety criterion: an absent address, and every Account status,
// answer byte-identically, and only a pending or active Account is ever
// mailed.
func TestPasswordResetRequestIsIndistinguishableAcrossAccountStates(t *testing.T) {
	s, sink := passwordResetServer(t)

	type fixture struct {
		email        string
		status       string
		wantMessages int
	}
	fixtures := []fixture{
		{email: "reset-absent@example.com", status: "", wantMessages: 0},
		{email: "reset-pending@example.com", status: "pending", wantMessages: 1},
		{email: "reset-active@example.com", status: "active", wantMessages: 1},
		{email: "reset-deactivated@example.com", status: "deactivated", wantMessages: 0},
		{email: "reset-disabled@example.com", status: "disabled", wantMessages: 0},
	}
	// Deterministic, distinct owners for every non-absent fixture.
	ids := map[string]auth.UserID{
		"reset-pending@example.com":     auth.UserID("78787878-0000-4787-8787-000000000002"),
		"reset-active@example.com":      auth.UserID("78787878-0000-4787-8787-000000000003"),
		"reset-deactivated@example.com": auth.UserID("78787878-0000-4787-8787-000000000004"),
		"reset-disabled@example.com":    auth.UserID("78787878-0000-4787-8787-000000000005"),
	}
	for email, id := range ids {
		var f fixture
		for _, cand := range fixtures {
			if cand.email == email {
				f = cand
			}
		}
		seedCredential(t, s.journalPath, id, email, authTestPassword, f.status, f.status != "pending")
	}

	var bodies []string
	totalMessages := 0
	for _, f := range fixtures {
		t.Run(f.status+"/"+f.email, func(t *testing.T) {
			before := len(sink.Messages())
			public := newAuthClient(t, s)
			rr := public.postResetCSRF("/api/auth/password/reset-request", resetRequestBody(f.email))
			if rr.Code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202: %s", rr.Code, rr.Body.String())
			}
			bodies = append(bodies, rr.Body.String())
			got := len(sink.Messages()) - before
			if got != f.wantMessages {
				t.Errorf("sent %d messages for %s (%s), want %d", got, f.email, f.status, f.wantMessages)
			}
			totalMessages += got
		})
	}
	for _, body := range bodies {
		if body != bodies[0] {
			t.Errorf("responses differ by Account existence/status:\n%q\n%q", bodies[0], body)
		}
	}
	if totalMessages != 2 {
		t.Errorf("sent %d messages in total, want 2 (pending and active only)", totalMessages)
	}
}

// TestPasswordResetRequestSupersedesTheOlderAction proves resending kills
// the earlier link, exactly as the email-change request does.
func TestPasswordResetRequestSupersedesTheOlderAction(t *testing.T) {
	s, sink := passwordResetServer(t)
	public := newAuthClient(t, s)
	first := requestReset(t, sink, public, resetOwner)

	public2 := newAuthClient(t, s)
	second := requestReset(t, sink, public2, resetOwner)

	stale := newAuthClient(t, s)
	rr := stale.postResetCSRF("/api/auth/password/reset", resetBody(first, "brand new password long"))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("the superseded token = %d, want 422: %s", rr.Code, rr.Body.String())
	}
	if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "invalid_action" {
		t.Errorf("code = %q, want invalid_action", code)
	}

	fresh := newAuthClient(t, s)
	if rr := fresh.postResetCSRF("/api/auth/password/reset", resetBody(second, "brand new password long")); rr.Code != http.StatusNoContent {
		t.Fatalf("the current token = %d, want 204: %s", rr.Code, rr.Body.String())
	}
}

func TestPasswordResetFollowsTheConfirmedAddress(t *testing.T) {
	s, sink := passwordResetServer(t)
	old := requestReset(t, sink, newAuthClient(t, s), resetOwner)
	const address = "New.Mailbox@Example.com"
	change := requestChange(t, s, sink, loggedIn(t, s, resetOwner), address)
	if rr := newAuthClient(t, s).postJSONCSRF("/api/auth/email/change-confirm", confirmBody(change)); rr.Code != http.StatusNoContent {
		t.Fatalf("confirm email change = %d: %s", rr.Code, rr.Body.String())
	}

	const password = "the new mailbox owner set this"
	redeem := func(token string) int {
		t.Helper()
		return newAuthClient(t, s).postResetCSRF("/api/auth/password/reset", resetBody(token, password)).Code
	}
	if code := redeem(old); code != http.StatusUnprocessableEntity {
		t.Fatalf("former mailbox link = %d, want 422 before requesting any replacement", code)
	}

	before := len(sink.Messages())
	request := func(email string) *httptest.ResponseRecorder {
		t.Helper()
		return newAuthClient(t, s).postResetCSRF("/api/auth/password/reset-request", resetRequestBody(email))
	}
	current := request("  new.mailbox@example.COM  ")
	former := request(resetOwner)
	assertSamePublicReply(t, current, former)
	msgs := sink.Messages()[before:]
	if len(msgs) != 1 || msgs[0].Kind != mail.KindResetPassword || msgs[0].To != address {
		t.Fatal("expected exactly one reset to the stored spelling of the current address")
	}
	link := tokenFrom(t, msgs[0].Link)
	if code := redeem(link); code != http.StatusNoContent {
		t.Fatalf("current link = %d, want 204", code)
	}
	if code := redeem(link); code != http.StatusUnprocessableEntity {
		t.Fatalf("replayed link = %d, want 422", code)
	}
	if rr := newAuthClient(t, s).postCSRF("/api/auth/login", loginBody(address, password)); rr.Code != http.StatusOK {
		t.Fatalf("current mailbox login = %d, want 200", rr.Code)
	}
}

func TestPasswordResetRequestIsUnavailableWithoutAConfiguredTransport(t *testing.T) {
	s, _ := passwordResetServer(t)
	s.mail = mail.Service{}
	public := newAuthClient(t, s)

	rr := public.postResetCSRF("/api/auth/password/reset-request", resetRequestBody(resetOwner))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", rr.Code, rr.Body.String())
	}
	if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "unavailable" {
		t.Errorf("code = %q, want unavailable", code)
	}
	if n := countActions(t, s, resetOwnerID); n != 0 {
		t.Errorf("an unavailable deployment left %d actions behind", n)
	}
}

func TestPasswordResetRequestRejectsMalformedInput(t *testing.T) {
	s, _ := passwordResetServer(t)
	for name, tc := range map[string]struct {
		path       string
		body       []byte
		wantStatus int
	}{
		"invalid address": {"/api/auth/password/reset-request", resetRequestBody("not-an-address"), http.StatusUnprocessableEntity},
		"empty address":   {"/api/auth/password/reset-request", resetRequestBody(""), http.StatusUnprocessableEntity},
		"owner smuggled in the body": {"/api/auth/password/reset-request",
			[]byte(`{"email":"x@example.com","user_id":"` + string(resetOwnerID) + `"}`),
			http.StatusUnprocessableEntity},
		"owner smuggled in the query": {"/api/auth/password/reset-request?user_id=" + string(resetOwnerID),
			resetRequestBody(resetOwner), http.StatusUnprocessableEntity},
		"not JSON":       {"/api/auth/password/reset-request", []byte("email=x@example.com"), http.StatusUnprocessableEntity},
		"two objects":    {"/api/auth/password/reset-request", append(resetRequestBody(resetOwner), []byte(`{}`)...), http.StatusUnprocessableEntity},
		"oversized body": {"/api/auth/password/reset-request", resetRequestBody(strings.Repeat("a", maxPasswordResetRequestBodyBytes) + "@example.com"), http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			c := newAuthClient(t, s)
			rr := c.postResetCSRF(tc.path, tc.body)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
		})
	}
}

func TestPasswordResetRequestRequiresCSRFAndJSON(t *testing.T) {
	s, sink := passwordResetServer(t)
	public := newAuthClient(t, s)

	noCSRF := public.do(http.MethodPost, "/api/auth/password/reset-request", resetRequestBody(resetOwner),
		map[string]string{"Content-Type": "application/json"})
	if noCSRF.Code != http.StatusForbidden {
		t.Errorf("a request without a CSRF token = %d, want 403: %s", noCSRF.Code, noCSRF.Body.String())
	}
	wrongType := public.do(http.MethodPost, "/api/auth/password/reset-request", resetRequestBody(resetOwner),
		map[string]string{"X-CSRF-Token": public.csrfToken(), "Content-Type": "text/plain"})
	if wrongType.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a non-JSON Content-Type = %d, want 415", wrongType.Code)
	}
	if len(sink.Messages()) != 0 {
		t.Errorf("a rejected request sent %d messages", len(sink.Messages()))
	}
}

// -- POST /api/auth/password/reset --------------------------------------------

// TestPasswordResetReplacesTheCredentialAndClosesEverySession is the whole
// point of the second endpoint: the new password works, the old one does
// not, every session is dead, no session is created by redemption itself,
// and the success security event is recorded.
func TestPasswordResetReplacesTheCredentialAndClosesEverySession(t *testing.T) {
	s, sink := passwordResetServer(t)
	requester := loggedIn(t, s, resetOwner)
	other := loggedIn(t, s, resetOwner) // a second signed-in browser
	token := requestReset(t, sink, newAuthClient(t, s), resetOwner)

	const newPassword = "brand new password is long enough"
	public := newAuthClient(t, s)
	rr := public.postResetCSRF("/api/auth/password/reset", resetBody(token, newPassword))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("reset = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if body := strings.TrimSpace(rr.Body.String()); body != "" {
		t.Errorf("204 carried a body: %s", body)
	}
	if _, ok := public.sessionCookie(); ok {
		t.Error("the redemption created a Browser session")
	}

	for name, c := range map[string]*authClient{"requester": requester, "second browser": other} {
		if me := c.do(http.MethodGet, "/api/me", nil, nil); me.Code != http.StatusUnauthorized {
			t.Errorf("%s GET /api/me = %d after the reset, want 401", name, me.Code)
		}
	}

	oldLogin := newAuthClient(t, s)
	if rr := oldLogin.postCSRF("/api/auth/login", loginBody(resetOwner, authTestPassword)); rr.Code != http.StatusUnauthorized {
		t.Errorf("old password login = %d, want 401: %s", rr.Code, rr.Body.String())
	}
	newLogin := newAuthClient(t, s)
	if rr := newLogin.postCSRF("/api/auth/login", loginBody(resetOwner, newPassword)); rr.Code != http.StatusOK {
		t.Errorf("new password login = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	db := openJournalFile(t, s.journalPath)
	var events int
	if err := db.QueryRow(`SELECT count(*) FROM security_events WHERE event_type = 'account.password_reset' AND subject_user_id = ?`, string(resetOwnerID)).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Errorf("wrote %d account.password_reset events, want 1", events)
	}
}

// TestPasswordResetExpiresAPresentedSessionCookie covers the browser that
// followed the link while still signed in: its cookie names a session the
// reset just revoked, so the response must clear it.
func TestPasswordResetExpiresAPresentedSessionCookie(t *testing.T) {
	s, sink := passwordResetServer(t)
	c := loggedIn(t, s, resetOwner)
	token := requestReset(t, sink, newAuthClient(t, s), resetOwner)

	rr := c.postResetCSRF("/api/auth/password/reset", resetBody(token, "brand new password is long enough"))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("reset = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	var expired bool
	for _, ck := range rr.Result().Cookies() {
		if ck.Name == browserSessionCookieName && (ck.MaxAge < 0 || ck.Value == "") {
			expired = true
		}
	}
	if !expired {
		t.Errorf("the response did not expire the presented session cookie: %v", rr.Result().Cookies())
	}
}

// TestPasswordResetEnforcesNewPasswordBoundariesBeforeHashing pins both the
// 15-128 Unicode character bound and byte preservation, using the same
// table shape TestChangePasswordEnforcesNewPasswordBoundariesAndPreservesUnicodeBytes
// does for the authenticated route.
func TestPasswordResetEnforcesNewPasswordBoundariesBeforeHashing(t *testing.T) {
	for _, tc := range []struct {
		name       string
		password   string
		wantStatus int
		wantDetail string
	}{
		{"fourteen characters", strings.Repeat("a", 14), http.StatusUnprocessableEntity, "at least 15 Unicode characters"},
		{"fifteen characters", strings.Repeat("a", 15), http.StatusNoContent, ""},
		{"one hundred twenty-nine characters", strings.Repeat("a", 129), http.StatusUnprocessableEntity, "at most 128 Unicode characters"},
		{"spaces and unicode preserved", "  fifteen chars 😀  ", http.StatusNoContent, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, sink := passwordResetServer(t)
			id := auth.UserID("78787878-0000-4787-8787-0000000000f1")
			const email = "reset-boundary@example.com"
			seedCredential(t, s.journalPath, id, email, authTestPassword, "active", true)
			token := requestReset(t, sink, newAuthClient(t, s), email)

			public := newAuthClient(t, s)
			rr := public.postResetCSRF("/api/auth/password/reset", resetBody(token, tc.password))
			if rr.Code != tc.wantStatus {
				t.Fatalf("reset = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if tc.wantDetail != "" {
				body := decode[errorBody](t, rr.Body.Bytes())
				if !strings.Contains(body.Detail, tc.wantDetail) {
					t.Errorf("detail = %q, want it to contain %q", body.Detail, tc.wantDetail)
				}
			}
			if tc.wantStatus == http.StatusNoContent {
				fresh := newAuthClient(t, s)
				if lr := fresh.postCSRF("/api/auth/login", loginBody(email, tc.password)); lr.Code != http.StatusOK {
					t.Fatalf("replacement password login = %d: %s", lr.Code, lr.Body.String())
				}
			}
		})
	}
}

// TestPasswordResetRechecksAccountEligibilityAtRedemption pins that a reset
// checks the current Account status again at redemption: a token issued
// while active must not restore an Account that became deactivated or
// disabled in the meantime, and a pending Account's status must not move
// just because it redeemed a reset.
func TestPasswordResetRechecksAccountEligibilityAtRedemption(t *testing.T) {
	for _, tc := range []struct {
		name          string
		seedStatus    string
		laterStatus   string
		wantStatus    int
		wantFinalStat string
	}{
		{"deactivated after issuing", "active", "deactivated", http.StatusUnprocessableEntity, "deactivated"},
		{"disabled after issuing", "active", "disabled", http.StatusUnprocessableEntity, "disabled"},
		{"pending stays pending", "pending", "", http.StatusNoContent, "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, sink := passwordResetServer(t)
			id := auth.UserID("78787878-0000-4787-8787-0000000000f2")
			email := "reset-eligibility-" + strings.ReplaceAll(tc.name, " ", "-") + "@example.com"
			seedCredential(t, s.journalPath, id, email, authTestPassword, tc.seedStatus, tc.seedStatus != "pending")
			token := requestReset(t, sink, newAuthClient(t, s), email)

			db := openJournalFile(t, s.journalPath)
			var hashBefore string
			if err := db.QueryRow(`SELECT password_hash FROM password_credentials WHERE user_id = ?`, string(id)).Scan(&hashBefore); err != nil {
				t.Fatal(err)
			}
			if tc.laterStatus != "" {
				if _, err := db.Exec(`UPDATE users SET status = ? WHERE user_id = ?`, tc.laterStatus, string(id)); err != nil {
					t.Fatal(err)
				}
			}

			public := newAuthClient(t, s)
			rr := public.postResetCSRF("/api/auth/password/reset", resetBody(token, "brand new password is long enough"))
			if rr.Code != tc.wantStatus {
				t.Fatalf("reset = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if got := accountStatus(t, s, id); got != tc.wantFinalStat {
				t.Errorf("status after redemption = %q, want %q: redemption must not restore or otherwise change Account status", got, tc.wantFinalStat)
			}
			var hashAfter string
			if err := db.QueryRow(`SELECT password_hash FROM password_credentials WHERE user_id = ?`, string(id)).Scan(&hashAfter); err != nil {
				t.Fatal(err)
			}
			if tc.wantStatus == http.StatusUnprocessableEntity && hashAfter != hashBefore {
				t.Error("a refused, ineligible redemption still replaced the stored password hash")
			}
			if tc.wantStatus == http.StatusNoContent && hashAfter == hashBefore {
				t.Error("a successful redemption left the stored password hash unchanged")
			}
		})
	}
}

// TestPasswordResetTreatsEveryUnusableTokenAlike walks the ways redemption
// fails and pins that the responses are byte-identical.
func TestPasswordResetTreatsEveryUnusableTokenAlike(t *testing.T) {
	s, sink := passwordResetServer(t)
	live := requestReset(t, sink, newAuthClient(t, s), resetOwner)

	foreignID := auth.UserID("78787878-0000-4787-8787-000000000009")
	const foreignEmail = "reset-foreign@example.com"
	seedCredential(t, s.journalPath, foreignID, foreignEmail, authTestPassword, "active", true)
	consumed := requestReset(t, sink, newAuthClient(t, s), foreignEmail)
	setupRR := newAuthClient(t, s).postResetCSRF("/api/auth/password/reset", resetBody(consumed, "brand new password is long enough"))
	if setupRR.Code != http.StatusNoContent {
		t.Fatalf("setup redemption = %d, want 204: %s", setupRR.Code, setupRR.Body.String())
	}

	unknown, err := auth.NewActionToken()
	if err != nil {
		t.Fatal(err)
	}
	wrongPurpose := issueDirect(t, s, resetOwnerID, auth.ActionChangeEmail, &auth.NormalizedEmail{Display: "wrong-purpose@example.com", Key: "wrong-purpose@example.com"})

	// Same length as a real token (43 chars) but with a character outside
	// auth.ParseActionToken's base64url alphabet, so it exercises the
	// alphabet check rather than the length check "malformed" below
	// already covers -- both are the cheap pre-check this handler now runs
	// before Argon2id, and the response must still be the same 422
	// invalid_action.
	invalidChar := string(unknown)[:len(unknown)-1] + "!"

	var bodies []string
	for name, token := range map[string]string{
		"malformed":        "not-a-token",
		"empty":            "",
		"unknown":          string(unknown),
		"already used":     consumed,
		"wrong purpose":    wrongPurpose,
		"live but padded":  live + "A",
		"invalid alphabet": invalidChar,
	} {
		t.Run(name, func(t *testing.T) {
			client := newAuthClient(t, s)
			rr := client.postResetCSRF("/api/auth/password/reset", resetBody(token, "brand new password is long enough"))
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422: %s", rr.Code, rr.Body.String())
			}
			if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "invalid_action" {
				t.Errorf("code = %q, want invalid_action", code)
			}
			bodies = append(bodies, rr.Body.String())
		})
	}
	for _, body := range bodies {
		if body != bodies[0] {
			t.Errorf("refusal bodies differ:\n%q\n%q", bodies[0], body)
		}
	}

	// None of those consumed the live token.
	if rr := newAuthClient(t, s).postResetCSRF("/api/auth/password/reset", resetBody(live, "brand new password is long enough")); rr.Code != http.StatusNoContent {
		t.Fatalf("the still-live token = %d, want 204: %s", rr.Code, rr.Body.String())
	}
}

func TestPasswordResetRejectsMalformedRequests(t *testing.T) {
	for name, tc := range map[string]struct {
		path       string
		body       []byte
		wantStatus int
	}{
		"query parameters":       {"/api/auth/password/reset?user_id=x", resetBody("t", "brand new password is long enough"), http.StatusUnprocessableEntity},
		"unknown field":          {"/api/auth/password/reset", []byte(`{"token":"t","new_password":"brand new password is long enough","user_id":"x"}`), http.StatusUnprocessableEntity},
		"duplicate token":        {"/api/auth/password/reset", []byte(`{"token":"a","token":"b","new_password":"brand new password is long enough"}`), http.StatusUnprocessableEntity},
		"duplicate new_password": {"/api/auth/password/reset", []byte(`{"token":"a","new_password":"wrong password enough here","new_password":"brand new password is long enough"}`), http.StatusUnprocessableEntity},
		"not JSON":               {"/api/auth/password/reset", []byte("token=t"), http.StatusUnprocessableEntity},
		"trailing object": {"/api/auth/password/reset",
			append(resetBody("t", "brand new password is long enough"), []byte(`{}`)...), http.StatusUnprocessableEntity},
		"malformed utf8": {"/api/auth/password/reset", []byte("{\"token\":\"t\",\"new_password\":\"bad\xffpassword is long enough\"}"), http.StatusUnprocessableEntity},
		"oversized body": {"/api/auth/password/reset",
			resetBody("t", strings.Repeat("a", maxPasswordResetBodyBytes)), http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := passwordResetServer(t)
			c := newAuthClient(t, s)
			rr := c.postResetCSRF(tc.path, tc.body)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
		})
	}
}

func TestPasswordResetRequiresCSRFAndJSON(t *testing.T) {
	s, sink := passwordResetServer(t)
	token := requestReset(t, sink, newAuthClient(t, s), resetOwner)

	public := newAuthClient(t, s)
	noCSRF := public.do(http.MethodPost, "/api/auth/password/reset", resetBody(token, "brand new password is long enough"),
		map[string]string{"Content-Type": "application/json"})
	if noCSRF.Code != http.StatusForbidden {
		t.Errorf("a reset without a CSRF token = %d, want 403: %s", noCSRF.Code, noCSRF.Body.String())
	}
	wrongType := public.do(http.MethodPost, "/api/auth/password/reset", resetBody(token, "brand new password is long enough"),
		map[string]string{"X-CSRF-Token": public.csrfToken(), "Content-Type": "text/plain"})
	if wrongType.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a non-JSON Content-Type = %d, want 415", wrongType.Code)
	}

	fresh := newAuthClient(t, s)
	if rr := fresh.postCSRF("/api/auth/login", loginBody(resetOwner, authTestPassword)); rr.Code != http.StatusOK {
		t.Errorf("original password login after rejected resets = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

// TestTwoAccountsRedeemingTheirOwnResetsAreIndependent is a smoke test that
// redeeming one Account's reset never touches another's, mirroring the
// email-change race test's spirit without needing simultaneity: two
// Accounts cannot contest the SAME reset action the way they can contest a
// free email address.
func TestTwoAccountsRedeemingTheirOwnResetsAreIndependent(t *testing.T) {
	s, sink := passwordResetServer(t)
	otherID := auth.UserID("78787878-0000-4787-8787-00000000000a")
	const otherEmail = "reset-other@example.com"
	seedCredential(t, s.journalPath, otherID, otherEmail, authTestPassword, "active", true)

	tokenOwner := requestReset(t, sink, newAuthClient(t, s), resetOwner)
	tokenOther := requestReset(t, sink, newAuthClient(t, s), otherEmail)

	if rr := newAuthClient(t, s).postResetCSRF("/api/auth/password/reset", resetBody(tokenOwner, "brand new password is long enough")); rr.Code != http.StatusNoContent {
		t.Fatalf("owner reset = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	// The other Account's token is unaffected by the owner's redemption.
	if rr := newAuthClient(t, s).postResetCSRF("/api/auth/password/reset", resetBody(tokenOther, "another new password long enough")); rr.Code != http.StatusNoContent {
		t.Fatalf("other reset = %d, want 204: %s", rr.Code, rr.Body.String())
	}
}

func TestPasswordResetLogsCarryNoSecretOrAddress(t *testing.T) {
	s, sink := passwordResetServer(t)
	var logs bytes.Buffer
	s.logger = log.New(&logs, "", 0)

	token := requestReset(t, sink, newAuthClient(t, s), resetOwner)
	const newPassword = "brand new password is long enough"
	public := newAuthClient(t, s)
	if rr := public.postResetCSRF("/api/auth/password/reset", resetBody(token, newPassword)); rr.Code != http.StatusNoContent {
		t.Fatalf("reset = %d, want 204: %s", rr.Code, rr.Body.String())
	}

	for _, secret := range []string{token, newPassword, authTestPassword, resetOwner} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs leak %q:\n%s", secret, logs.String())
		}
	}
}
