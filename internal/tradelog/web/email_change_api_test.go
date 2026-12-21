package web

// email_change_api_test.go covers the two endpoints through
// SecureHandler with real cookie-backed sessions and a hermetic mail.Sink:
// POST /api/me/email and POST /api/auth/email/change-confirm.
//
// The Sink is what makes the interesting assertions possible at all --
// which address a message actually went to, what its link was built from,
// and that the advisory to the former address carries no link -- and it is
// also the only way a test can obtain the token, exactly as a person would
// obtain it from their inbox.

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/mail"
)

const (
	emailChangeOwnerID   = auth.UserID("75757575-0000-4757-8757-000000000001")
	emailChangeForeignID = auth.UserID("75757575-0000-4757-8757-000000000002")
	emailChangeOwner     = "change-owner@example.com"
	emailChangeForeign   = "change-foreign@example.com"
	emailChangeTarget    = "change-target@example.com"
)

// emailChangeServer is a secure test server with a hermetic mail boundary:
// the Sink records every message, the LinkBuilder renders against the same
// canonical origin the request fixtures use, and the limiters are real.
func emailChangeServer(t *testing.T) (*Server, *testMailbox) {
	t.Helper()
	s, sink := mailServer(t)
	seedCredential(t, s.journalPath, emailChangeOwnerID, emailChangeOwner, authTestPassword, "active", true)
	seedCredential(t, s.journalPath, emailChangeForeignID, emailChangeForeign, authTestPassword, "active", true)
	return s, sink
}

func emailChangeBody(newEmail, currentPassword string) []byte {
	b, _ := json.Marshal(requestEmailChangeRequest{NewEmail: newEmail, CurrentPassword: currentPassword})
	return b
}

func confirmBody(token string) []byte {
	b, _ := json.Marshal(confirmEmailChangeRequest{Token: token})
	return b
}

// postJSONCSRF performs a CSRF-protected POST with an application/json
// Content-Type, which both routes in this file require explicitly.
func (c *authClient) postJSONCSRF(path string, body []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.do(http.MethodPost, path, body, map[string]string{
		"X-CSRF-Token": c.csrfToken(),
		"Content-Type": "application/json",
	})
}

// tokenFrom extracts the action token from a rendered confirmation link,
// the same way the SPA reads it out of window.location.hash.
func tokenFrom(t *testing.T, link string) string {
	t.Helper()
	_, fragment, ok := strings.Cut(link, "#")
	if !ok || fragment == "" {
		t.Fatalf("link %q carries no token fragment", link)
	}
	return fragment
}

// requestChange performs a successful email-change request and returns the
// token from the message the Sink recorded.
func requestChange(t *testing.T, s *Server, sink *testMailbox, c *authClient, target string) string {
	t.Helper()
	before := len(sink.Messages())
	rr := c.postJSONCSRF("/api/me/email", emailChangeBody(target, authTestPassword))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/me/email = %d, want 202: %s", rr.Code, rr.Body.String())
	}
	msgs := sink.Messages()
	if len(msgs) != before+1 {
		t.Fatalf("sent %d messages, want exactly one more than %d", len(msgs), before)
	}
	return tokenFrom(t, msgs[len(msgs)-1].Link)
}

// -- POST /api/me/email ------------------------------------------------------

// TestEmailChangeRequestSendsOnlyToTheProposedAddressAndChangesNothing is
// the core of the request half: the caller's identity is untouched, and the
// one message that leaves the process goes to the proposed address and
// carries a canonical-origin link with the token in its fragment.
func TestEmailChangeRequestSendsOnlyToTheProposedAddressAndChangesNothing(t *testing.T) {
	s, sink := emailChangeServer(t)
	c := loggedIn(t, s, emailChangeOwner)

	rr := c.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeTarget, authTestPassword))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/me/email = %d, want 202: %s", rr.Code, rr.Body.String())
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
	if msgs[0].To != emailChangeTarget {
		t.Errorf("message went to %q, want the proposed address only", msgs[0].To)
	}
	if msgs[0].Kind != mail.KindChangeEmail {
		t.Errorf("message kind = %q, want %q", msgs[0].Kind, mail.KindChangeEmail)
	}
	const wantPrefix = "https://example.com/change-email/confirm#"
	if !strings.HasPrefix(msgs[0].Link, wantPrefix) {
		t.Errorf("link = %q, want the canonical origin and confirm page: %q", msgs[0].Link, wantPrefix)
	}
	if _, err := auth.ParseActionToken(tokenFrom(t, msgs[0].Link)); err != nil {
		t.Errorf("link fragment is not an action token: %v", err)
	}

	// The current address is still authoritative, in the API and at login.
	me := decode[meResponse](t, c.do(http.MethodGet, "/api/me", nil, nil).Body.Bytes())
	if me.User.Email != emailChangeOwner {
		t.Errorf("GET /api/me email = %q, want the unchanged current address", me.User.Email)
	}
	fresh := newAuthClient(t, s)
	if rr := fresh.postCSRF("/api/auth/login", loginBody(emailChangeOwner, authTestPassword)); rr.Code != http.StatusOK {
		t.Errorf("login with the current address = %d, want 200 before confirmation", rr.Code)
	}
	notYet := newAuthClient(t, s)
	if rr := notYet.postCSRF("/api/auth/login", loginBody(emailChangeTarget, authTestPassword)); rr.Code != http.StatusUnauthorized {
		t.Errorf("login with the unproven address = %d, want 401", rr.Code)
	}
}

// TestEmailChangeRequestUsesTheDeploymentOriginNotTheRequestHost proves the
// rendered link cannot be redirected by request data: a forwarded-host
// header that the canonical-origin guard accepts still produces a link
// built from the configured origin.
func TestEmailChangeRequestUsesTheDeploymentOriginNotTheRequestHost(t *testing.T) {
	s, sink := emailChangeServer(t)
	links, err := mail.NewLinkBuilder("https://mail-origin.example.com")
	if err != nil {
		t.Fatal(err)
	}
	s.mail.Links = links
	c := loggedIn(t, s, emailChangeOwner)

	rr := c.do(http.MethodPost, "/api/me/email", emailChangeBody(emailChangeTarget, authTestPassword), map[string]string{
		"X-CSRF-Token":      c.csrfToken(),
		"Content-Type":      "application/json",
		"X-Forwarded-Host":  "attacker.example.net",
		"X-Forwarded-Proto": "https",
	})
	if rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/me/email = %d, want 202: %s", rr.Code, rr.Body.String())
	}
	msgs := sink.Messages()
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0].Link, "https://mail-origin.example.com/") {
		t.Fatalf("link = %q, want the configured mail origin", msgs)
	}
}

func TestEmailChangeRequestAllowsAPendingAccount(t *testing.T) {
	s, sink := emailChangeServer(t)
	const pendingID = auth.UserID("75757575-0000-4757-8757-000000000003")
	const pendingEmail = "change-pending@example.com"
	seedCredential(t, s.journalPath, pendingID, pendingEmail, authTestPassword, "pending", false)
	c := loggedIn(t, s, pendingEmail)

	rr := c.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeTarget, authTestPassword))
	if rr.Code != http.StatusAccepted {
		t.Fatalf("pending Account POST /api/me/email = %d, want 202: %s", rr.Code, rr.Body.String())
	}
	if len(sink.Messages()) != 1 {
		t.Errorf("sent %d messages, want 1", len(sink.Messages()))
	}
}

func TestEmailChangeRequestRefusesAWrongCurrentPassword(t *testing.T) {
	s, sink := emailChangeServer(t)
	c := loggedIn(t, s, emailChangeOwner)

	rr := c.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeTarget, "not the password"))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("POST /api/me/email with a wrong password = %d, want 401: %s", rr.Code, rr.Body.String())
	}
	if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "invalid_credentials" {
		t.Errorf("code = %q, want invalid_credentials", code)
	}
	if len(sink.Messages()) != 0 {
		t.Errorf("a refused request sent %d messages", len(sink.Messages()))
	}
	if n := countActions(t, s, emailChangeOwnerID); n != 0 {
		t.Errorf("a refused request left %d actions behind", n)
	}
}

// TestEmailChangeRequestIsIndistinguishableForAClaimedAddress is the
// enumeration-safety criterion: a stranger's address, the caller's own
// current address, and a free one all answer identically -- and the two
// claimed cases send nothing at all.
func TestEmailChangeRequestIsIndistinguishableForAClaimedAddress(t *testing.T) {
	s, sink := emailChangeServer(t)

	free := loggedIn(t, s, emailChangeOwner)
	freeRR := free.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeTarget, authTestPassword))
	sentForFree := len(sink.Messages())

	stranger := loggedIn(t, s, emailChangeOwner)
	strangerRR := stranger.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeForeign, authTestPassword))

	own := loggedIn(t, s, emailChangeOwner)
	ownRR := own.postJSONCSRF("/api/me/email", emailChangeBody(strings.ToUpper(emailChangeOwner), authTestPassword))

	for name, rr := range map[string]*httptest.ResponseRecorder{
		"free": freeRR, "already registered to a stranger": strangerRR, "the caller's own current address": ownRR,
	} {
		if rr.Code != http.StatusAccepted {
			t.Fatalf("%s: status = %d, want 202: %s", name, rr.Code, rr.Body.String())
		}
	}
	if freeRR.Body.String() != strangerRR.Body.String() || freeRR.Body.String() != ownRR.Body.String() {
		t.Errorf("response bodies differ by whether the address is registered:\nfree: %s\nstranger: %s\nown: %s",
			freeRR.Body.String(), strangerRR.Body.String(), ownRR.Body.String())
	}
	if sentForFree != 1 {
		t.Fatalf("the free address sent %d messages, want 1", sentForFree)
	}
	if got := len(sink.Messages()); got != 1 {
		t.Errorf("sent %d messages in total, want 1: a claimed address must never be mailed", got)
	}
}

// TestASecondRequestSupersedesTheFirstWhetherOrNotItsTargetIsClaimed closes
// the oracle that survives the identical 202: the outstanding action.
//
// A caller who already holds a live link can propose a second address and
// then re-test that link. If only a FREE second address had superseded it,
// the link's own survival would report whether the second address is
// registered -- the fact the generic response exists to withhold. So both
// answers end the earlier action, and this proves the two are
// indistinguishable by the one observable the caller controls.
func TestASecondRequestSupersedesTheFirstWhetherOrNotItsTargetIsClaimed(t *testing.T) {
	for _, tc := range []struct {
		name         string
		secondTarget string
	}{
		{"free second target", "second-target@example.com"},
		{"claimed second target", emailChangeForeign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, sink := emailChangeServer(t)
			c := loggedIn(t, s, emailChangeOwner)
			first := requestChange(t, s, sink, c, emailChangeTarget)

			second := loggedIn(t, s, emailChangeOwner)
			if rr := second.postJSONCSRF("/api/me/email", emailChangeBody(tc.secondTarget, authTestPassword)); rr.Code != http.StatusAccepted {
				t.Fatalf("second request = %d, want 202: %s", rr.Code, rr.Body.String())
			}

			public := newAuthClient(t, s)
			stale := public.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(first))
			if stale.Code != http.StatusUnprocessableEntity {
				t.Fatalf("the superseded token = %d, want 422: %s", stale.Code, stale.Body.String())
			}
			if code := decode[errorBody](t, stale.Body.Bytes()).Code; code != "invalid_action" {
				t.Errorf("code = %q, want invalid_action", code)
			}
			if email := accountEmail(t, s, emailChangeOwnerID); email != emailChangeOwner {
				t.Errorf("email = %q, want the unchanged original: a superseded token moved the identity", email)
			}
		})
	}
}

// TestANewerRequestSupersedesTheOlderRegardlessOfTarget pins that a resend
// supersedes older unconsumed tokens of the same purpose, even across
// DIFFERENT targets: a mistyped address named once must not stay
// confirmable.
func TestANewerRequestSupersedesTheOlderRegardlessOfTarget(t *testing.T) {
	s, sink := emailChangeServer(t)
	c := loggedIn(t, s, emailChangeOwner)

	mistyped := requestChange(t, s, sink, c, "typo-target@example.com")
	corrected := requestChange(t, s, sink, c, emailChangeTarget)

	public := newAuthClient(t, s)
	stale := public.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(mistyped))
	if stale.Code != http.StatusUnprocessableEntity {
		t.Fatalf("the superseded token = %d, want 422: %s", stale.Code, stale.Body.String())
	}
	if code := decode[errorBody](t, stale.Body.Bytes()).Code; code != "invalid_action" {
		t.Errorf("code = %q, want invalid_action", code)
	}
	if rr := public.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(corrected)); rr.Code != http.StatusNoContent {
		t.Fatalf("the corrected token = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if email := accountEmail(t, s, emailChangeOwnerID); email != emailChangeTarget {
		t.Errorf("email = %q, want the corrected address", email)
	}
}

func TestEmailChangeRequestRejectsMalformedInput(t *testing.T) {
	for name, tc := range map[string]struct {
		path       string
		body       []byte
		wantStatus int
	}{
		"invalid address": {"/api/me/email", emailChangeBody("not-an-address", authTestPassword), http.StatusUnprocessableEntity},
		"empty address":   {"/api/me/email", emailChangeBody("", authTestPassword), http.StatusUnprocessableEntity},
		"no password":     {"/api/me/email", emailChangeBody(emailChangeTarget, ""), http.StatusUnprocessableEntity},
		"owner smuggled in the body": {"/api/me/email",
			[]byte(`{"new_email":"x@example.com","current_password":"p","user_id":"` + string(emailChangeForeignID) + `"}`),
			http.StatusUnprocessableEntity},
		"owner smuggled in the query": {"/api/me/email?user_id=" + string(emailChangeForeignID),
			emailChangeBody(emailChangeTarget, authTestPassword), http.StatusUnprocessableEntity},
		"not JSON":       {"/api/me/email", []byte("new_email=x@example.com"), http.StatusUnprocessableEntity},
		"two objects":    {"/api/me/email", append(emailChangeBody(emailChangeTarget, authTestPassword), []byte(`{}`)...), http.StatusUnprocessableEntity},
		"oversized body": {"/api/me/email", emailChangeBody(strings.Repeat("a", maxEmailChangeBodyBytes)+"@example.com", authTestPassword), http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			s, sink := emailChangeServer(t)
			c := loggedIn(t, s, emailChangeOwner)
			rr := c.postJSONCSRF(tc.path, tc.body)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			if len(sink.Messages()) != 0 {
				t.Errorf("a rejected request sent %d messages", len(sink.Messages()))
			}
		})
	}
}

func TestEmailChangeRequestRequiresCSRFAuthenticationAndJSON(t *testing.T) {
	s, sink := emailChangeServer(t)

	authenticated := loggedIn(t, s, emailChangeOwner)
	noCSRF := authenticated.do(http.MethodPost, "/api/me/email",
		emailChangeBody(emailChangeTarget, authTestPassword), map[string]string{"Content-Type": "application/json"})
	if noCSRF.Code == http.StatusAccepted {
		t.Errorf("a request without a CSRF token was accepted: %s", noCSRF.Body.String())
	}

	wrongType := authenticated.do(http.MethodPost, "/api/me/email",
		emailChangeBody(emailChangeTarget, authTestPassword), map[string]string{
			"X-CSRF-Token": authenticated.csrfToken(), "Content-Type": "text/plain",
		})
	if wrongType.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a non-JSON Content-Type = %d, want 415: %s", wrongType.Code, wrongType.Body.String())
	}

	anonymous := newAuthClient(t, s)
	unauth := anonymous.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeTarget, authTestPassword))
	if unauth.Code != http.StatusUnauthorized {
		t.Errorf("an unauthenticated request = %d, want 401: %s", unauth.Code, unauth.Body.String())
	}
	if len(sink.Messages()) != 0 {
		t.Errorf("a rejected request sent %d messages", len(sink.Messages()))
	}
}

// TestEmailChangeRequestIsUnavailableWithoutAConfiguredTransport pins the
// uniform 503 for a missing transport, and that the refusal comes BEFORE
// anything is written: no action is left behind for a link that could
// never be delivered.
func TestEmailChangeRequestIsUnavailableWithoutAConfiguredTransport(t *testing.T) {
	s, _ := emailChangeServer(t)
	s.mail = mail.Service{}
	c := loggedIn(t, s, emailChangeOwner)

	rr := c.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeTarget, authTestPassword))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", rr.Code, rr.Body.String())
	}
	if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "unavailable" {
		t.Errorf("code = %q, want unavailable", code)
	}
	if n := countActions(t, s, emailChangeOwnerID); n != 0 {
		t.Errorf("an unavailable deployment left %d actions behind", n)
	}
}

func TestEmailChangeAfterLogoutCannotProbeTargetsOrCancelANewerProposal(t *testing.T) {
	stale := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		s, sink := emailChangeServer(t)
		old := loggedIn(t, s, emailChangeOwner)
		req := httptest.NewRequest(http.MethodPost, "https://example.com/api/me/email",
			bytes.NewReader(emailChangeBody(target, authTestPassword)))
		req.AddCookie(mustSessionCookie(t, old))
		req.Header.Set("Content-Type", "application/json")
		var newer string
		rr := httptest.NewRecorder()
		s.sessionLoadMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal, err := s.authenticateBrowser(r.Context())
			if err != nil || principal == nil {
				t.Fatalf("authentication: %v", err)
			}
			// Another tab logs out and signs in again after policy admission.
			if got := old.postCSRF("/api/auth/logout", nil).Code; got != http.StatusNoContent {
				t.Fatalf("logout = %d", got)
			}
			newer = requestChange(t, s, sink, loggedIn(t, s, emailChangeOwner), emailChangeTarget)
			s.handleRequestEmailChange(w, r.WithContext(withPrincipal(r.Context(), principal)))
		})).ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("stale proposal for %s = %d, want 401", target, rr.Code)
		}
		assertSessionCookieExpired(t, rr)
		if len(sink.Messages()) != 1 {
			t.Error("revoked session triggered a delivery")
		}
		if got := newAuthClient(t, s).postJSONCSRF("/api/auth/email/change-confirm", confirmBody(newer)).Code; got != http.StatusNoContent {
			t.Errorf("newer proposal invalidated by stale request: %d", got)
		}
		return rr
	}
	free, claimed := stale("free@example.com"), stale(emailChangeForeign)
	if free.Code != claimed.Code || free.Body.String() != claimed.Body.String() ||
		!reflect.DeepEqual(free.Result().Header, claimed.Result().Header) {
		t.Error("stale request disclosed whether the proposed address was taken")
	}
}

func TestEmailChangeNeverRestoresAnEarlierProposal(t *testing.T) {
	for _, tc := range replacementFailures {
		t.Run(tc.name, func(t *testing.T) {
			s, sink := emailChangeServer(t)
			c := loggedIn(t, s, emailChangeOwner)
			control := c.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeForeign, authTestPassword))
			earlier := requestChange(t, s, sink, c, "typo@example.com")
			refused := failNextSend(t, sink, tc.err)
			rr := c.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeTarget, authTestPassword))
			assertSamePublicReply(t, control, rr)
			s.mailQueue.workers.Wait()
			if len(*refused) != 1 {
				t.Fatal("missing attempted delivery")
			}
			if got := c.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(earlier)); got.Code != http.StatusUnprocessableEntity {
				t.Fatalf("earlier proposal = %d, want 422", got.Code)
			}
			want := http.StatusUnprocessableEntity
			if tc.replacementLive {
				want = http.StatusNoContent
			}
			if got := c.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(tokenFrom(t, (*refused)[0]))); got.Code != want {
				t.Fatalf("replacement proposal = %d, want %d", got.Code, want)
			}
		})
	}
}

// TestEmailChangeRequestSendsOnlyAfterTheActionCommits uses the Sink's
// Observe hook to inspect the database at the exact instant Send is
// called: the action must already be durable, or a delivered link could
// outlive a rolled-back transaction.
func TestEmailChangeRequestSendsOnlyAfterTheActionCommits(t *testing.T) {
	s, sink := emailChangeServer(t)
	var committed int
	sink.Observe = func(mail.Message) { committed = countActions(t, s, emailChangeOwnerID) }
	c := loggedIn(t, s, emailChangeOwner)

	if rr := c.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeTarget, authTestPassword)); rr.Code != http.StatusAccepted {
		t.Fatalf("POST /api/me/email = %d, want 202: %s", rr.Code, rr.Body.String())
	}
	s.mailQueue.workers.Wait()
	if committed != 1 {
		t.Errorf("%d committed actions at the moment of Send, want 1", committed)
	}
}

// -- POST /api/auth/email/change-confirm -------------------------------------

// TestConfirmationMovesTheIdentityAndClosesEverySession is the whole point
// of the second endpoint: the proven address becomes authoritative, the old
// one stops working, the password is untouched, every existing session is
// dead, the presented cookie is expired, and no session is created.
func TestConfirmationMovesTheIdentityAndClosesEverySession(t *testing.T) {
	s, sink := emailChangeServer(t)
	requester := loggedIn(t, s, emailChangeOwner)
	other := loggedIn(t, s, emailChangeOwner) // a second signed-in browser
	token := requestChange(t, s, sink, requester, emailChangeTarget)

	public := newAuthClient(t, s)
	rr := public.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(token))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("confirmation = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if body := strings.TrimSpace(rr.Body.String()); body != "" {
		t.Errorf("204 carried a body: %s", body)
	}
	if _, ok := public.sessionCookie(); ok {
		t.Error("the confirmation created a Browser session")
	}

	// Both of the Account's sessions are gone, on the next request.
	for name, c := range map[string]*authClient{"requester": requester, "second browser": other} {
		if me := c.do(http.MethodGet, "/api/me", nil, nil); me.Code != http.StatusUnauthorized {
			t.Errorf("%s GET /api/me = %d after the change, want 401", name, me.Code)
		}
	}

	// The new address logs in with the SAME password; the old one does not.
	withNew := newAuthClient(t, s)
	if rr := withNew.postCSRF("/api/auth/login", loginBody(emailChangeTarget, authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login with the proven address = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	me := decode[meResponse](t, withNew.do(http.MethodGet, "/api/me", nil, nil).Body.Bytes())
	if me.User.Email != emailChangeTarget || me.User.UserID != string(emailChangeOwnerID) {
		t.Errorf("identity after the change = %+v, want the same Account at the new address", me.User)
	}
	withOld := newAuthClient(t, s)
	if rr := withOld.postCSRF("/api/auth/login", loginBody(emailChangeOwner, authTestPassword)); rr.Code != http.StatusUnauthorized {
		t.Errorf("login with the former address = %d, want 401", rr.Code)
	}
}

// TestConfirmationExpiresAPresentedSessionCookie covers the browser that
// followed the link while still signed in: its cookie names a session the
// change just revoked, so the response must clear it rather than leave a
// token that authenticates nothing.
func TestConfirmationExpiresAPresentedSessionCookie(t *testing.T) {
	s, sink := emailChangeServer(t)
	c := loggedIn(t, s, emailChangeOwner)
	token := requestChange(t, s, sink, c, emailChangeTarget)

	rr := c.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(token))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("confirmation = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	assertSessionCookieExpired(t, rr)
}

func assertSessionCookieExpired(t *testing.T, rr *httptest.ResponseRecorder) {
	t.Helper()
	for _, ck := range rr.Result().Cookies() {
		if ck.Name == browserSessionCookieName && ck.MaxAge < 0 && ck.Value == "" {
			return
		}
	}
	t.Error("response did not expire the Browser session cookie")
}

// TestConfirmationNotifiesTheFormerAddressWithoutALink pins the advisory:
// it goes to the address the change replaced, never to the new one, and
// carries nothing redeemable.
func TestConfirmationNotifiesTheFormerAddressWithoutALink(t *testing.T) {
	s, sink := emailChangeServer(t)
	c := loggedIn(t, s, emailChangeOwner)
	token := requestChange(t, s, sink, c, emailChangeTarget)

	public := newAuthClient(t, s)
	if rr := public.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(token)); rr.Code != http.StatusNoContent {
		t.Fatalf("confirmation = %d, want 204: %s", rr.Code, rr.Body.String())
	}

	msgs := sink.Messages()
	if len(msgs) != 2 {
		t.Fatalf("sent %d messages, want 2 (the confirmation link and the advisory)", len(msgs))
	}
	advisory := msgs[1]
	if advisory.To != emailChangeOwner {
		t.Errorf("advisory went to %q, want the former address", advisory.To)
	}
	if advisory.Kind != mail.KindEmailChanged {
		t.Errorf("advisory kind = %q, want %q", advisory.Kind, mail.KindEmailChanged)
	}
	if advisory.Link != "" {
		t.Errorf("advisory carries a link: %q", advisory.Link)
	}
}

// TestAFailedAdvisoryCannotRollBackTheIdentityChange is the ordering
// contract: the change is already durable when the advisory is attempted,
// so a transport failure is reported operationally and nothing else.
func TestAFailedAdvisoryCannotRollBackTheIdentityChange(t *testing.T) {
	s, sink := emailChangeServer(t)
	c := loggedIn(t, s, emailChangeOwner)
	token := requestChange(t, s, sink, c, emailChangeTarget)
	sink.Err = mail.ErrMailUnavailable

	public := newAuthClient(t, s)
	rr := public.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(token))
	if rr.Code != http.StatusNoContent {
		t.Fatalf("confirmation with a failing advisory = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if email := accountEmail(t, s, emailChangeOwnerID); email != emailChangeTarget {
		t.Errorf("email = %q, want the change to have survived the advisory failure", email)
	}
}

// TestConfirmationTreatsEveryUnusableTokenAlike walks the ways a
// confirmation fails and pins that the responses are byte-identical.
func TestConfirmationTreatsEveryUnusableTokenAlike(t *testing.T) {
	s, sink := emailChangeServer(t)
	c := loggedIn(t, s, emailChangeOwner)
	live := requestChange(t, s, sink, c, emailChangeTarget)

	consumed := requestChangeForForeign(t, s, sink)
	public := newAuthClient(t, s)
	if rr := public.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(consumed)); rr.Code != http.StatusNoContent {
		t.Fatalf("setup confirmation = %d, want 204: %s", rr.Code, rr.Body.String())
	}

	unknown, err := auth.NewActionToken()
	if err != nil {
		t.Fatal(err)
	}
	wrongPurpose := issueDirect(t, s, emailChangeOwnerID, auth.ActionResetPassword, nil)

	var bodies []string
	for name, token := range map[string]string{
		"malformed":       "not-a-token",
		"empty":           "",
		"unknown":         string(unknown),
		"already used":    consumed,
		"wrong purpose":   wrongPurpose,
		"live but padded": live + "A",
	} {
		t.Run(name, func(t *testing.T) {
			client := newAuthClient(t, s)
			rr := client.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(token))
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

	// None of those consumed the live token, and the owner's identity is
	// untouched by any of them.
	if email := accountEmail(t, s, emailChangeOwnerID); email != emailChangeOwner {
		t.Errorf("email = %q, want the untouched current address", email)
	}
	if rr := newAuthClient(t, s).postJSONCSRF("/api/auth/email/change-confirm", confirmBody(live)); rr.Code != http.StatusNoContent {
		t.Fatalf("the still-live token = %d, want 204: %s", rr.Code, rr.Body.String())
	}
}

func TestConfirmationRejectsMalformedRequests(t *testing.T) {
	for name, tc := range map[string]struct {
		path       string
		body       []byte
		headers    map[string]string
		wantStatus int
	}{
		"query parameters": {"/api/auth/email/change-confirm?user_id=x", confirmBody("t"), nil, http.StatusUnprocessableEntity},
		"unknown field":    {"/api/auth/email/change-confirm", []byte(`{"token":"t","user_id":"x"}`), nil, http.StatusUnprocessableEntity},
		"not JSON":         {"/api/auth/email/change-confirm", []byte("token=t"), nil, http.StatusUnprocessableEntity},
		"oversized body": {"/api/auth/email/change-confirm",
			confirmBody(strings.Repeat("a", maxEmailChangeBodyBytes)), nil, http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := emailChangeServer(t)
			c := newAuthClient(t, s)
			rr := c.postJSONCSRF(tc.path, tc.body)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
		})
	}
}

func TestConfirmationRequiresCSRFAndJSON(t *testing.T) {
	s, sink := emailChangeServer(t)
	c := loggedIn(t, s, emailChangeOwner)
	token := requestChange(t, s, sink, c, emailChangeTarget)

	public := newAuthClient(t, s)
	noCSRF := public.do(http.MethodPost, "/api/auth/email/change-confirm", confirmBody(token),
		map[string]string{"Content-Type": "application/json"})
	if noCSRF.Code == http.StatusNoContent {
		t.Errorf("a confirmation without a CSRF token was accepted")
	}
	wrongType := public.do(http.MethodPost, "/api/auth/email/change-confirm", confirmBody(token),
		map[string]string{"X-CSRF-Token": public.csrfToken(), "Content-Type": "text/plain"})
	if wrongType.Code != http.StatusUnsupportedMediaType {
		t.Errorf("a non-JSON Content-Type = %d, want 415", wrongType.Code)
	}
	if email := accountEmail(t, s, emailChangeOwnerID); email != emailChangeOwner {
		t.Errorf("email = %q, want unchanged by the rejected confirmations", email)
	}
}

// TestTwoAccountsConfirmingOneAddressProduceExactlyOneWinner is the
// synchronized claim race at the HTTP boundary: both Accounts hold a
// committed action for the same free address and confirm at the same
// instant. One wins; the loser keeps its former address, its password, and
// its sessions, and is refused with the same generic invalid_action any
// stale link gets.
func TestTwoAccountsConfirmingOneAddressProduceExactlyOneWinner(t *testing.T) {
	s, sink := emailChangeServer(t)
	const contested = "contested@example.com"

	ownerClient := loggedIn(t, s, emailChangeOwner)
	ownerToken := requestChange(t, s, sink, ownerClient, contested)
	foreignClient := loggedIn(t, s, emailChangeForeign)
	foreignToken := requestChange(t, s, sink, foreignClient, contested)

	type outcome struct {
		who    auth.UserID
		status int
		body   string
	}
	results := make([]outcome, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, tc := range []struct {
		who   auth.UserID
		token string
	}{{emailChangeOwnerID, ownerToken}, {emailChangeForeignID, foreignToken}} {
		wg.Add(1)
		go func(i int, who auth.UserID, token string) {
			defer wg.Done()
			client := newAuthClient(t, s)
			csrf := client.csrfToken()
			<-start
			rr := client.do(http.MethodPost, "/api/auth/email/change-confirm", confirmBody(token),
				map[string]string{"X-CSRF-Token": csrf, "Content-Type": "application/json"})
			results[i] = outcome{who: who, status: rr.Code, body: rr.Body.String()}
		}(i, tc.who, tc.token)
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
			t.Fatalf("unexpected status %d for %s: %s", res.status, res.who, res.body)
		}
	}
	if winner.who == "" || loser.who == "" {
		t.Fatalf("results = %+v, want exactly one 204 and one 422", results)
	}
	if !strings.Contains(loser.body, `"code":"invalid_action"`) {
		t.Errorf("loser body = %s, want the generic invalid_action", loser.body)
	}
	if email := accountEmail(t, s, winner.who); email != contested {
		t.Errorf("winner %s email = %q, want the contested address", winner.who, email)
	}
	loserEmail := emailChangeOwner
	if loser.who == emailChangeForeignID {
		loserEmail = emailChangeForeign
	}
	if email := accountEmail(t, s, loser.who); email != loserEmail {
		t.Errorf("loser %s email = %q, want its former address %q", loser.who, email, loserEmail)
	}
	// The loser can still sign in exactly as before -- its credential and
	// sessions were never touched.
	relogin := newAuthClient(t, s)
	if rr := relogin.postCSRF("/api/auth/login", loginBody(loserEmail, authTestPassword)); rr.Code != http.StatusOK {
		t.Errorf("the loser's login = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

// TestEmailChangeLogsCarryNoSecretOrAddress is the "no secret or
// raw email enters logs" criterion, checked against everything this
// server logged across a complete successful flow plus a failing advisory.
func TestEmailChangeLogsCarryNoSecretOrAddress(t *testing.T) {
	s, sink := emailChangeServer(t)
	var logs bytes.Buffer
	s.logger = log.New(&logs, "", 0)

	c := loggedIn(t, s, emailChangeOwner)
	token := requestChange(t, s, sink, c, emailChangeTarget)
	sink.Err = mail.ErrMailUnavailable
	public := newAuthClient(t, s)
	if rr := public.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(token)); rr.Code != http.StatusNoContent {
		t.Fatalf("confirmation = %d, want 204: %s", rr.Code, rr.Body.String())
	}

	s.mailQueue.workers.Wait()
	for _, secret := range []string{token, authTestPassword, emailChangeOwner, emailChangeTarget} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("logs leak %q:\n%s", secret, logs.String())
		}
	}
}

// -- fixtures ----------------------------------------------------------------

// requestChangeForForeign gives a test a second, independently confirmable
// token belonging to the OTHER Account.
func requestChangeForForeign(t *testing.T, s *Server, sink *testMailbox) string {
	t.Helper()
	c := loggedIn(t, s, emailChangeForeign)
	return requestChange(t, s, sink, c, "foreign-target@example.com")
}

// issueDirect mints an action through the journal repository, for the cases
// no HTTP route can produce (a verify_email token, whose feature has not
// landed) and for wrong-purpose fixtures other tests build directly rather
// than through a second feature's request endpoint.
func issueDirect(t *testing.T, s *Server, userID auth.UserID, purpose auth.ActionPurpose, target *auth.NormalizedEmail) string {
	t.Helper()
	j, err := journal.Open(s.journalPath)
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	defer j.Close()
	issued, err := j.AccountActions().Issue(context.Background(), journal.NewAction{
		UserID: userID, Purpose: purpose, Target: target, NowMs: nowMS(),
	})
	if err != nil {
		t.Fatalf("issue %s action: %v", purpose, err)
	}
	return string(issued.Token)
}

func accountEmail(t *testing.T, s *Server, userID auth.UserID) string {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	var email string
	if err := db.QueryRow(`SELECT email FROM users WHERE user_id = ?`, string(userID)).Scan(&email); err != nil {
		t.Fatalf("read email for %s: %v", userID, err)
	}
	return email
}

// countActions counts one Account's live (unconsumed, unexpired) actions,
// for the tests that assert a refused request left nothing behind.
func countActions(t *testing.T, s *Server, userID auth.UserID) int {
	t.Helper()
	db := openJournalFile(t, s.journalPath)
	var count int
	if err := db.QueryRow(
		`SELECT count(*) FROM account_actions WHERE user_id = ? AND consumed_at_ms IS NULL AND superseded_by_action_id IS NULL AND expires_at_ms > ?`,
		string(userID), nowMS(),
	).Scan(&count); err != nil {
		t.Fatalf("count actions for %s: %v", userID, err)
	}
	return count
}
