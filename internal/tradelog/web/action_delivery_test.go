package web

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/mail"
)

// Only mailbox inspection waits for deliveries. The HTTP test client
// returns as soon as the handler does.
type testMailbox struct {
	mail.Sink
	queue *mailQueue
}

func (m *testMailbox) Messages() []mail.Message {
	m.queue.workers.Wait()
	return m.Sink.Messages()
}

func mailServer(t *testing.T) (*Server, *testMailbox) {
	t.Helper()
	s := secureTestServer(t)
	sink := &testMailbox{queue: s.mailQueue}
	links, err := mail.NewLinkBuilder("https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	s.mail = mail.Service{Transport: sink, Links: links, Limits: mail.NewLimiters(bytes.Repeat([]byte{0x77}, 32))}
	return s, sink
}

// replacementFailures are the two ways a replacement's delivery can fail,
// with the link that must stay redeemable afterward: the earlier one when
// the relay definitely refused, the replacement when it may have arrived.
var replacementFailures = []struct {
	name            string
	err             error
	replacementLive bool
}{
	{"definite", mail.ErrMailUnavailable, false},
	{"busy", mail.ErrMailBusy, false},
	{"uncertain", mail.ErrMailOutcomeUnknown, true},
}

// failNextSend makes the Sink refuse every send with err while capturing
// the link each refused message carried, as a recipient would hold it if
// the message did arrive after all.
func failNextSend(t *testing.T, sink *testMailbox, err error) *[]string {
	t.Helper()
	var links []string
	sink.Err = err
	sink.Observe = func(msg mail.Message) { links = append(links, msg.Link) }
	t.Cleanup(func() {
		sink.queue.workers.Wait()
		sink.Err, sink.Observe = nil, nil
	})
	return &links
}

// assertSamePublicReply compares everything a submitter can see.
func assertSamePublicReply(t *testing.T, existing, unknown *httptest.ResponseRecorder) {
	t.Helper()
	if existing.Code != http.StatusAccepted || unknown.Code != http.StatusAccepted {
		t.Fatalf("statuses = %d (existing) and %d (unknown), want 202 for both: %s",
			existing.Code, unknown.Code, existing.Body.String())
	}
	if existing.Body.String() != unknown.Body.String() {
		t.Errorf("bodies differ:\nexisting %q\nunknown  %q", existing.Body.String(), unknown.Body.String())
	}
	// Registration sets a fresh random resend cookie on every outcome.
	headers := func(rr *httptest.ResponseRecorder) http.Header {
		h := rr.Result().Header.Clone()
		for i, line := range h["Set-Cookie"] {
			if strings.HasPrefix(line, signupCookiePrefix) {
				_, attrs, _ := strings.Cut(line, ";")
				h["Set-Cookie"][i] = signupCookiePrefix + "=;" + attrs
			}
		}
		return h
	}
	if !reflect.DeepEqual(headers(existing), headers(unknown)) {
		t.Error("delivery changed the response headers")
	}
}

type deliveryFlow struct {
	path string
	kind mail.Kind
	body func(string) []byte
}

var deliveryFlows = []deliveryFlow{
	{"/api/auth/register", mail.KindVerifyEmail, func(to string) []byte { return registerBody(to, registerPassword, "Registrant") }},
	{"/api/auth/email/verification", mail.KindVerifyEmail, verificationBody},
	{"/api/auth/password/reset-request", mail.KindResetPassword, resetRequestBody},
	{"/api/me/email", mail.KindChangeEmail, func(to string) []byte { return emailChangeBody(to, authTestPassword) }},
}

func (f deliveryFlow) prepare(t *testing.T, s *Server) (*authClient, string, string) {
	t.Helper()
	const target = "recipient@example.com"
	switch f.path {
	case "/api/auth/register":
		return newAuthClient(t, s), target, emailChangeOwner
	case "/api/auth/email/verification":
		seedCredential(t, s.journalPath, "pending", target, authTestPassword, "pending", false)
		return loggedIn(t, s, target), target, emailChangeOwner
	case "/api/auth/password/reset-request":
		return newAuthClient(t, s), emailChangeOwner, target
	default:
		return loggedIn(t, s, emailChangeOwner), target, emailChangeForeign
	}
}

func testDelivery(t *testing.T, check func(*testing.T, *Server, *mail.Sink)) {
	t.Helper()
	s, sink := emailChangeServer(t)
	if err := s.OpenJournal(); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		defer s.Close()
		check(t, s, &sink.Sink)
	})
}

func testDeliveryFlows(t *testing.T, check func(*testing.T, *Server, *mail.Sink, deliveryFlow)) {
	t.Helper()
	for _, f := range deliveryFlows {
		t.Run(f.path, func(t *testing.T) {
			testDelivery(t, func(t *testing.T, s *Server, sink *mail.Sink) {
				check(t, s, sink, f)
			})
		})
	}
}

func TestActionResponseCompletesWhileDeliveryIsBlocked(t *testing.T) {
	testDeliveryFlows(t, func(t *testing.T, s *Server, sink *mail.Sink, f deliveryFlow) {
		client, to, ineligible := f.prepare(t, s)
		control := client.postJSONCSRF(f.path, f.body(ineligible))
		synctest.Wait()
		if len(sink.Messages()) != 0 {
			t.Fatal("ineligible address received mail")
		}
		release := make(chan struct{})
		started := false
		sink.Observe = func(mail.Message) {
			started = true
			<-release
		}
		var reply *httptest.ResponseRecorder
		go func() { reply = client.postJSONCSRF(f.path, f.body(to)) }()
		synctest.Wait()
		completed := started && reply != nil
		close(release)
		synctest.Wait()
		if !completed {
			t.Fatal("expected a response with delivery still blocked")
		}
		assertSamePublicReply(t, control, reply)
		msgs := sink.Messages()
		if len(msgs) != 1 || msgs[0].Kind != f.kind || msgs[0].To != to {
			t.Fatal("missing or misdirected delivery")
		}
	})
}

func TestConfirmationCompletesWhileTheAdvisoryIsBlocked(t *testing.T) {
	testDelivery(t, func(t *testing.T, s *Server, sink *mail.Sink) {
		c := loggedIn(t, s, emailChangeOwner)
		rr := c.postJSONCSRF("/api/me/email", emailChangeBody(emailChangeTarget, authTestPassword))
		synctest.Wait()
		if rr.Code != http.StatusAccepted || len(sink.Messages()) != 1 {
			t.Fatal("missing confirmation")
		}
		proof := confirmBody(tokenFrom(t, sink.Messages()[0].Link))
		release := make(chan struct{})
		started := false
		sink.Observe = func(mail.Message) {
			started = true
			<-release
		}
		var reply *httptest.ResponseRecorder
		go func() { reply = c.postJSONCSRF("/api/auth/email/change-confirm", proof) }()
		synctest.Wait()
		completed := started && reply != nil && reply.Code == http.StatusNoContent
		close(release)
		synctest.Wait()
		if !completed {
			t.Fatal("confirmation waited for its advisory")
		}
		if msgs := sink.Messages(); len(msgs) != 2 || msgs[1].Kind != mail.KindEmailChanged || msgs[1].Link != "" || msgs[1].To != emailChangeOwner {
			t.Fatal("missing token-free advisory to the former address")
		}
	})
}

// Occupy the worker with a different Account. A second delivery will
// wait for release and a third must be refused without reaching SMTP.
func blockMail(t *testing.T, s *Server, sink *mail.Sink) func() {
	t.Helper()
	release := make(chan struct{})
	started := false
	sink.Observe = func(msg mail.Message) {
		if msg.To == emailChangeForeign {
			started = true
			<-release
		}
	}
	rr := newAuthClient(t, s).postJSONCSRF("/api/auth/password/reset-request", resetRequestBody(emailChangeForeign))
	synctest.Wait()
	if rr.Code != http.StatusAccepted || !started {
		close(release)
		t.Fatal("control delivery did not start")
	}
	return sync.OnceFunc(func() { close(release); synctest.Wait() })
}

func TestActionDeliveryRechecksEligibilityBeforeSending(t *testing.T) {
	for _, state := range []string{"revoked", "disabled", "expired", "superseded", "mailbox changed"} {
		t.Run(state, func(t *testing.T) {
			testDeliveryFlows(t, func(t *testing.T, s *Server, sink *mail.Sink, f deliveryFlow) {
				client, to, _ := f.prepare(t, s)
				release := blockMail(t, s, sink)
				defer release()
				if rr := client.postJSONCSRF(f.path, f.body(to)); rr.Code != http.StatusAccepted {
					t.Fatalf("queued response = %d", rr.Code)
				}
				owner := to
				if f.kind == mail.KindChangeEmail {
					owner = emailChangeOwner
				}
				j := openJournal(t, s.journalPath)
				cred, err := j.Accounts().LookupCredentialByEmail(owner)
				if err != nil || cred == nil {
					t.Fatalf("missing owner: %v", err)
				}
				switch state {
				case "revoked":
					err = j.AccountActions().RevokeAll(t.Context(), cred.User.UserID, nowMS())
				case "disabled":
					_, err = openJournalFile(t, s.journalPath).Exec(`UPDATE users SET status = 'disabled' WHERE user_id = ?`, cred.User.UserID)
				case "expired":
					t.Setenv("FLIP_NOW", fmt.Sprint(nowMS()/1000+86_401))
				case "superseded":
					replacement := journal.NewAction{UserID: cred.User.UserID, Purpose: auth.ActionPurpose(f.kind), NowMs: nowMS()}
					if replacement.Purpose.RequiresTarget() {
						target, err := auth.NormalizeEmail(to)
						if err != nil {
							t.Fatal(err)
						}
						replacement.Target = &target
					}
					_, err = j.AccountActions().Issue(t.Context(), replacement)
				case "mailbox changed":
					if f.kind == mail.KindChangeEmail {
						seedCredential(t, s.journalPath, "now-claimed", to, authTestPassword, "active", true)
					} else {
						// Isolate the address check from ordinary email-change revocation.
						_, err = openJournalFile(t, s.journalPath).Exec(`UPDATE users SET email = 'new@example.com', email_key = 'new@example.com' WHERE user_id = ?`, cred.User.UserID)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				release()
				if sent := sink.Messages(); len(sent) != 1 || sent[0].To != emailChangeForeign {
					t.Fatal("a stale action reached the transport")
				}
			})
		})
	}
}

type cancellationTransport struct {
	started chan mail.Message
	bounded bool
}

func (tr *cancellationTransport) Send(ctx context.Context, msg mail.Message) error {
	_, tr.bounded = ctx.Deadline()
	tr.started <- msg
	<-ctx.Done()
	return fmt.Errorf("private SMTP diagnostic: %s %s", msg.To, msg.Link)
}

func TestShutdownCancelsActiveMailAndWithdrawsQueuedLinks(t *testing.T) {
	s, sink := emailChangeServer(t)
	previous := requestReset(t, sink, newAuthClient(t, s), emailChangeOwner)
	var logs bytes.Buffer
	s.logger = log.New(&logs, "", 0)
	tr := &cancellationTransport{started: make(chan mail.Message, 2)}
	s.mail.Transport = tr
	request := func(to string) {
		t.Helper()
		rr := newAuthClient(t, s).postJSONCSRF("/api/auth/password/reset-request", resetRequestBody(to))
		if rr.Code != http.StatusAccepted {
			t.Fatalf("reset request = %d", rr.Code)
		}
	}
	request(emailChangeForeign)
	inFlight := <-tr.started
	request(emailChangeOwner)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !tr.bounded {
		t.Error("delivery had no lifetime bound")
	}
	if len(tr.started) != 0 {
		t.Error("queued mail reached SMTP during shutdown")
	}
	token := tokenFrom(t, inFlight.Link)
	for _, private := range []string{token, emailChangeOwner, emailChangeForeign, "private SMTP diagnostic"} {
		if strings.Contains(logs.String(), private) {
			t.Fatal("private transport information reached a log")
		}
	}
	// The canceled send could have succeeded. The queued replacement
	// never left the process and must restore its delivered predecessor.
	j := openJournal(t, s.journalPath)
	for _, live := range []string{token, previous} {
		if _, err := j.AccountActions().Redeem(t.Context(), auth.ActionResetPassword, live, nowMS(), journal.ConsumeOnly{}); err != nil {
			t.Errorf("expected usable reset after shutdown: %v", err)
		}
	}
}

func TestSaturatedMailKeepsThePublicReplyAndChargesTheBudget(t *testing.T) {
	testDeliveryFlows(t, func(t *testing.T, s *Server, sink *mail.Sink, f deliveryFlow) {
		client, to, _ := f.prepare(t, s)
		post := func() *httptest.ResponseRecorder { return client.postJSONCSRF(f.path, f.body(to)) }
		accepted := post()
		synctest.Wait()
		msgs := sink.Messages()
		if len(msgs) != 1 {
			t.Fatalf("delivered %d initial messages", len(msgs))
		}
		earlier := tokenFrom(t, msgs[0].Link)
		seedCredential(t, s.journalPath, resetOwnerID, resetOwner, authTestPassword, "active", true)
		release := blockMail(t, s, sink)
		defer release()
		filler := newAuthClient(t, s).postJSONCSRF("/api/auth/password/reset-request", resetRequestBody(resetOwner))
		if filler.Code != http.StatusAccepted {
			t.Fatal("could not fill the waiting slot")
		}
		for range 2 {
			assertSamePublicReply(t, accepted, post())
		}
		if limited := post(); limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" {
			t.Fatalf("fourth request = %d, want 429 with Retry-After", limited.Code)
		}
		release()
		if sent := sink.Messages(); len(sent) != 3 || sent[1].To != emailChangeForeign || sent[2].To != resetOwner {
			t.Fatal("saturated request reached SMTP or displaced waiting mail")
		}
		switch f.kind {
		case mail.KindChangeEmail:
			// Even a mistyped address may have reached someone else's inbox.
			if rr := client.postJSONCSRF("/api/auth/email/change-confirm", confirmBody(earlier)); rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("earlier proposed address is still valid: %d", rr.Code)
			}
		case mail.KindResetPassword:
			if rr := client.postJSONCSRF("/api/auth/password/reset", resetBody(earlier, registerPassword)); rr.Code != http.StatusNoContent {
				t.Fatalf("earlier reset failed: %d", rr.Code)
			}
		case mail.KindVerifyEmail:
			if rr := verifyEmail(t, s, earlier); rr.Code != http.StatusOK {
				t.Fatalf("earlier verification failed: %d", rr.Code)
			}
		}
	})
}

func TestPasswordResetRequestKeepsAUsableLinkWhenDeliveryFails(t *testing.T) {
	for _, tc := range replacementFailures {
		t.Run(tc.name, func(t *testing.T) {
			s, sink := passwordResetServer(t)
			earlier := requestReset(t, sink, newAuthClient(t, s), resetOwner)

			refused := failNextSend(t, sink, tc.err)
			existing := newAuthClient(t, s).postResetCSRF("/api/auth/password/reset-request", resetRequestBody(resetOwner))
			unknown := newAuthClient(t, s).postResetCSRF("/api/auth/password/reset-request", resetRequestBody("reset-nobody@example.com"))
			assertSamePublicReply(t, existing, unknown)
			s.mailQueue.workers.Wait()
			if len(*refused) != 1 {
				t.Fatalf("attempted %d sends, want 1 for the existing address only", len(*refused))
			}
			replacement := tokenFrom(t, (*refused)[0])

			live, dead := earlier, replacement
			if tc.replacementLive {
				live, dead = replacement, earlier
			}
			redeem := func(token string) int {
				return newAuthClient(t, s).postResetCSRF("/api/auth/password/reset", resetBody(token, "brand new password long")).Code
			}
			if got := redeem(dead); got != http.StatusUnprocessableEntity {
				t.Errorf("the unusable link = %d, want 422", got)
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

func TestRequestVerificationKeepsAUsableLinkWhenDeliveryFails(t *testing.T) {
	for _, tc := range replacementFailures {
		t.Run(tc.name, func(t *testing.T) {
			s, sink := mailServer(t)
			earlier := registerAndToken(t, s, sink, registerNewAddress, "New Person")

			refused := failNextSend(t, sink, tc.err)
			browser := newAuthClient(t, s)
			if rr := browser.postCSRF("/api/auth/login", loginBody(registerNewAddress, registerPassword)); rr.Code != http.StatusOK {
				t.Fatal("pending login failed")
			}
			existing := browser.postJSONCSRF("/api/auth/email/verification", verificationBody(registerNewAddress))
			unknown := requestVerification(t, s, "verify-nobody@example.com")
			assertSamePublicReply(t, existing, unknown)
			s.mailQueue.workers.Wait()
			if len(*refused) != 1 {
				t.Fatalf("attempted %d sends, want 1 for the existing address only", len(*refused))
			}
			replacement := tokenFrom(t, (*refused)[0])

			live, dead := earlier, replacement
			if tc.replacementLive {
				live, dead = replacement, earlier
			}
			if got := verifyEmail(t, s, dead).Code; got != http.StatusUnprocessableEntity {
				t.Errorf("the unusable link = %d, want 422", got)
			}
			if got := verifyEmail(t, s, live).Code; got != http.StatusOK {
				t.Fatalf("the usable link = %d, want 200", got)
			}
			if got := verifyEmail(t, s, live).Code; got != http.StatusUnprocessableEntity {
				t.Errorf("the usable link a second time = %d, want 422", got)
			}
		})
	}
}

// TestRegisterRetryKeepsAUsableLinkWhenDeliveryFails covers registration's
// own resend: registering a pending Account's address again is the same
// replacement, and a fresh address must answer it identically.
func TestRegisterRetryKeepsAUsableLinkWhenDeliveryFails(t *testing.T) {
	for _, tc := range replacementFailures {
		t.Run(tc.name, func(t *testing.T) {
			s, sink := mailServer(t)
			browser := newAuthClient(t, s)
			signup := registerBody(registerNewAddress, registerPassword, "New Person")
			browser.postJSONCSRF("/api/auth/register", signup)
			earlier := tokenFrom(t, sink.Messages()[0].Link)

			refused := failNextSend(t, sink, tc.err)
			existing := browser.postJSONCSRF("/api/auth/register", signup)
			fresh := register(t, s, "register-fresh@example.com", registerPassword, "Fresh Person")
			assertSamePublicReply(t, existing, fresh)
			s.mailQueue.workers.Wait()
			if len(*refused) != 2 {
				t.Fatalf("attempted %d sends, want 2", len(*refused))
			}
			replacement := tokenFrom(t, (*refused)[0])

			live, dead := earlier, replacement
			if tc.replacementLive {
				live, dead = replacement, earlier
			}
			if got := verifyEmail(t, s, dead).Code; got != http.StatusUnprocessableEntity {
				t.Errorf("the unusable link = %d, want 422", got)
			}
			if got := verifyEmail(t, s, live).Code; got != http.StatusOK {
				t.Fatalf("the usable link = %d, want 200", got)
			}
			if got := verifyEmail(t, s, live).Code; got != http.StatusUnprocessableEntity {
				t.Errorf("the usable link a second time = %d, want 422", got)
			}
		})
	}
}

func TestSignupBrowserCanResendAfterRegistrationDeliveryFails(t *testing.T) {
	s, sink := mailServer(t)
	browser := newAuthClient(t, s)
	refused := failNextSend(t, sink, mail.ErrMailUnavailable)
	rr := browser.postJSONCSRF("/api/auth/register", registerBody(registerNewAddress, registerPassword, "Signup"))
	s.mailQueue.workers.Wait()
	if rr.Code != http.StatusAccepted || len(*refused) != 1 {
		t.Fatal("expected a failed signup delivery")
	}
	sink.Err, sink.Observe = nil, nil
	rr = browser.postJSONCSRF("/api/auth/register", registerBody("another@example.com", registerPassword, "Another"))
	if rr.Code != http.StatusAccepted || len(sink.Messages()) != 1 {
		t.Fatal("expected a second signup in the same browser")
	}
	rr = browser.postJSONCSRF("/api/auth/email/verification", verificationBody(registerNewAddress))
	delivered := sink.Messages()
	if rr.Code != http.StatusAccepted || len(delivered) != 2 || delivered[1].To != registerNewAddress {
		t.Fatal("signup browser could not replace the undelivered link")
	}
	if got := verifyEmail(t, s, tokenFrom(t, delivered[1].Link)); got.Code != http.StatusOK {
		t.Fatalf("verify replacement = %d", got.Code)
	}
}

func TestConcurrentFirstSignupsRetainBothResends(t *testing.T) {
	s, sink := mailServer(t)
	browser := newAuthClient(t, s)
	addresses := []string{registerNewAddress, "another@example.com"}
	// Both tabs submit before either receives a signup cookie. Apply the
	// responses to the shared jar in a deterministic order.
	for _, address := range addresses {
		tab := newAuthClient(t, s)
		rr := tab.postJSONCSRF("/api/auth/register", registerBody(address, registerPassword, "Signup"))
		if rr.Code != http.StatusAccepted {
			t.Fatalf("register = %d", rr.Code)
		}
		for _, cookie := range rr.Result().Cookies() {
			browser.cookies[cookie.Name] = cookie
		}
	}
	for _, address := range addresses {
		before := len(sink.Messages())
		rr := browser.postJSONCSRF("/api/auth/email/verification", verificationBody(address))
		delivered := sink.Messages()
		if rr.Code != http.StatusAccepted || len(delivered) != before+1 || delivered[before].To != address {
			t.Errorf("missing resend for %s, status %d", address, rr.Code)
		}
	}
}
