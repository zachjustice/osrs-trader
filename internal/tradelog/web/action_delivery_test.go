package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/mail"
)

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
func failNextSend(t *testing.T, sink *mail.Sink, err error) *[]string {
	t.Helper()
	var links []string
	sink.Err = err
	sink.Observe = func(msg mail.Message) { links = append(links, msg.Link) }
	t.Cleanup(func() { sink.Err, sink.Observe = nil, nil })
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
	for _, h := range []string{"Content-Type", "Cache-Control", "Retry-After", "Set-Cookie"} {
		if existing.Header().Get(h) != unknown.Header().Get(h) {
			t.Errorf("%s differs: existing %q, unknown %q", h, existing.Header().Get(h), unknown.Header().Get(h))
		}
	}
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
			s, sink := registrationServer(t)
			earlier := registerAndToken(t, s, sink, registerNewAddress, "New Person")

			refused := failNextSend(t, sink, tc.err)
			existing := requestVerification(t, s, registerNewAddress)
			unknown := requestVerification(t, s, "verify-nobody@example.com")
			assertSamePublicReply(t, existing, unknown)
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
			s, sink := registrationServer(t)
			earlier := registerAndToken(t, s, sink, registerNewAddress, "New Person")

			refused := failNextSend(t, sink, tc.err)
			existing := register(t, s, registerNewAddress, registerPassword, "New Person")
			fresh := register(t, s, "register-fresh@example.com", registerPassword, "Fresh Person")
			assertSamePublicReply(t, existing, fresh)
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
