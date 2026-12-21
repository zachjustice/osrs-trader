package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

const (
	signOutOwner   = auth.UserID("27727727-7277-4277-8277-277277277277")
	signOutForeign = auth.UserID("27727727-7277-4277-8277-277277277278")
)

func (c *authClient) signOutEverywhere() *httptest.ResponseRecorder {
	c.t.Helper()
	return c.postCSRF("/api/me/sign-out-everywhere", nil)
}

// replaying presents a captured Browser session cookie from a fresh client,
// the way a copied cookie would arrive after its browser forgot it.
func replaying(t *testing.T, s *Server, cookie *http.Cookie) *authClient {
	t.Helper()
	c := newAuthClient(t, s)
	c.cookies[cookie.Name] = cookie
	return c
}

func mustSessionCookie(t *testing.T, c *authClient) *http.Cookie {
	t.Helper()
	cookie, ok := c.sessionCookie()
	if !ok {
		t.Fatal("client holds no Browser session cookie")
	}
	return cookie
}

// signOutAccess is every credential path one Account holds: two Browser
// sessions, a connected Plugin, an interrupted refresh whose result can be
// recovered, and an approved code the Plugin never redeemed.
type signOutAccess struct {
	caller, other        *authClient
	callerCookie         *http.Cookie
	otherCookie          *http.Cookie
	plugin, rotated      tokenResponse
	interruptedRequestID string
	unredeemedCode       string
	unredeemedRedirect   string
}

func newSignOutAccess(t *testing.T, s *Server, email string) signOutAccess {
	t.Helper()
	a := signOutAccess{caller: loginAs(t, s, email), other: loginAs(t, s, email)}
	a.callerCookie, a.otherCookie = mustSessionCookie(t, a.caller), mustSessionCookie(t, a.other)
	a.plugin = connectedPlugin(t, s, a.other)
	a.interruptedRequestID = newRefreshRequestID(t)
	rr := postToken(t, s, refreshForm(a.plugin.RefreshToken, a.interruptedRequestID).Encode(), nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("refresh = %d: %s", rr.Code, rr.Body.String())
	}
	a.rotated = decode[tokenResponse](t, rr.Body.Bytes())
	a.unredeemedCode, a.unredeemedRedirect = approvedCode(t, s, a.other)
	return a
}

// assertEnded proves next-request refusal on every old path.
func (a signOutAccess) assertEnded(t *testing.T, s *Server) {
	t.Helper()
	for name, cookie := range map[string]*http.Cookie{"caller": a.callerCookie, "other": a.otherCookie} {
		if rr := replaying(t, s, cookie).do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s Browser session after sign-out = %d, want 401", name, rr.Code)
		}
	}
	for name, bearer := range map[string]string{"original": a.plugin.AccessToken, "rotated": a.rotated.AccessToken} {
		if rr := meWithBearer(t, s, bearer); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s Plugin access after sign-out = %d, want 401", name, rr.Code)
		}
	}
	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(a.rotated.RefreshToken, newRefreshRequestID(t)).Encode(), nil))
	assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(a.plugin.RefreshToken, a.interruptedRequestID).Encode(), nil))
	assertOAuthInvalidGrant(t, postToken(t, s, tokenForm(a.unredeemedCode, a.unredeemedRedirect, testTokenVerifier).Encode(), nil))
}

func (a signOutAccess) assertLive(t *testing.T, s *Server) {
	t.Helper()
	for name, cookie := range map[string]*http.Cookie{"caller": a.callerCookie, "other": a.otherCookie} {
		if rr := replaying(t, s, cookie).do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusOK {
			t.Errorf("%s Browser session = %d, want 200", name, rr.Code)
		}
	}
	if rr := meWithBearer(t, s, a.rotated.AccessToken); rr.Code != http.StatusOK {
		t.Errorf("Plugin access = %d, want 200", rr.Code)
	}
}

func TestSignOutEverywhereEndsEveryCredentialPathOnTheNextRequest(t *testing.T) {
	s := secureTestServer(t)
	seedCredential(t, s.journalPath, signOutOwner, "sign-out-owner@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, signOutForeign, "sign-out-foreign@example.com", authTestPassword, "active", true)
	owner := newSignOutAccess(t, s, "sign-out-owner@example.com")
	foreign := newSignOutAccess(t, s, "sign-out-foreign@example.com")

	rr := owner.caller.signOutEverywhere()
	if rr.Code != http.StatusNoContent {
		t.Fatalf("sign out everywhere = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if rr.Body.Len() != 0 {
		t.Errorf("204 carried a body: %q", rr.Body.String())
	}
	if _, ok := owner.caller.sessionCookie(); ok {
		t.Error("the response did not expire this browser's session cookie")
	}
	owner.assertEnded(t, s)

	// The other Account keeps every path, refresh included.
	foreign.assertLive(t, s)
	if rr := postToken(t, s, refreshForm(foreign.rotated.RefreshToken, newRefreshRequestID(t)).Encode(), nil); rr.Code != http.StatusOK {
		t.Errorf("another Account's refresh = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	// Linked devices stay, the connected one and the one whose code was
	// never redeemed, so a later Connect can name the installation.
	fresh := loginAs(t, s, "sign-out-owner@example.com")
	devices := decode[devicesResponse](t, fresh.do(http.MethodGet, "/api/devices", nil, nil).Body.Bytes())
	if len(devices.Devices) != 2 {
		t.Errorf("devices after sign-out = %+v, want both Linked devices kept", devices.Devices)
	}
	for _, device := range devices.Devices {
		if device.RevokedAtMs != nil {
			t.Errorf("device %s revoked by sign-out", device.ID)
		}
	}
	if rr := meWithBearer(t, s, connectedPlugin(t, s, fresh).AccessToken); rr.Code != http.StatusOK {
		t.Errorf("a new Connect after sign-out = %d, want 200", rr.Code)
	}
}

func TestSignOutEverywhereServesAPendingAccount(t *testing.T) {
	s := secureTestServer(t)
	seedCredential(t, s.journalPath, signOutOwner, "sign-out-pending@example.com", authTestPassword, "pending", false)
	caller := loginAs(t, s, "sign-out-pending@example.com")
	other := loginAs(t, s, "sign-out-pending@example.com")
	otherCookie := mustSessionCookie(t, other)

	if rr := caller.signOutEverywhere(); rr.Code != http.StatusNoContent {
		t.Fatalf("pending sign out everywhere = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if rr := replaying(t, s, otherCookie).do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("pending Account's other session = %d, want 401", rr.Code)
	}
}

// TestSignOutEverywhereNamesNoAccount: the Account is the caller's Browser
// session; no request field selects one, CSRF is required, and a refused
// request revokes nothing.
func TestSignOutEverywhereNamesNoAccount(t *testing.T) {
	s := secureTestServer(t)
	seedCredential(t, s.journalPath, signOutOwner, "sign-out-owner@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, signOutForeign, "sign-out-foreign@example.com", authTestPassword, "active", true)
	owner := newSignOutAccess(t, s, "sign-out-owner@example.com")
	foreign := newSignOutAccess(t, s, "sign-out-foreign@example.com")

	for _, tc := range []struct {
		name    string
		path    string
		body    []byte
		headers map[string]string
		want    int
	}{
		{"no CSRF token", "/api/me/sign-out-everywhere", nil, nil, http.StatusForbidden},
		{"query owner selector", "/api/me/sign-out-everywhere?user_id=" + string(signOutForeign), nil, nil, http.StatusUnprocessableEntity},
		{"body owner selector", "/api/me/sign-out-everywhere", []byte(`{"user_id":"` + string(signOutForeign) + `"}`),
			map[string]string{"Content-Type": "application/json"}, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := map[string]string{}
			for k, v := range tc.headers {
				headers[k] = v
			}
			if tc.want != http.StatusForbidden {
				headers["X-CSRF-Token"] = foreign.caller.csrfToken()
			}
			rr := foreign.caller.do(http.MethodPost, tc.path, tc.body, headers)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
			owner.assertLive(t, s)
			foreign.assertLive(t, s)
		})
	}

	anonymous := newAuthClient(t, s)
	if rr := anonymous.signOutEverywhere(); rr.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous sign out everywhere = %d, want 401", rr.Code)
	}
	owner.assertLive(t, s)
}

// TestSignOutEverywhereFailureRevokesNothingAndCanBeRetried: a write that
// fails after every family has been revoked inside the transaction leaves
// every path working, says the caller is still signed in, and a retry then
// succeeds.
func TestSignOutEverywhereFailureRevokesNothingAndCanBeRetried(t *testing.T) {
	s := secureTestServer(t)
	seedCredential(t, s.journalPath, signOutOwner, "sign-out-owner@example.com", authTestPassword, "active", true)
	owner := newSignOutAccess(t, s, "sign-out-owner@example.com")
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`CREATE TRIGGER fail_sign_out BEFORE INSERT ON security_events
		WHEN NEW.event_type = 'account.signed_out_everywhere'
		BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}

	rr := owner.caller.signOutEverywhere()
	if rr.Code != http.StatusInternalServerError {
		t.Fatalf("failed sign out everywhere = %d, want 500: %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "injected") {
		t.Error("the failure echoed a storage error")
	}
	if _, ok := owner.caller.sessionCookie(); !ok {
		t.Error("a failed sign-out expired this browser's session cookie")
	}
	owner.assertLive(t, s)
	if rr := postToken(t, s, refreshForm(owner.plugin.RefreshToken, owner.interruptedRequestID).Encode(), nil); rr.Code != http.StatusOK {
		t.Errorf("interrupted-refresh recovery after a failed sign-out = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	if _, err := db.Exec(`DROP TRIGGER fail_sign_out`); err != nil {
		t.Fatal(err)
	}
	if rr := owner.caller.signOutEverywhere(); rr.Code != http.StatusNoContent {
		t.Fatalf("retried sign out everywhere = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	owner.assertEnded(t, s)
}

// TestSignOutEverywhereRacesIssuance sends the sign-out alongside a refresh,
// a code exchange and an approval from the signing-out browser. Whatever
// order they commit in, nothing they returned works afterwards.
func TestSignOutEverywhereRacesIssuance(t *testing.T) {
	for round := 0; round < 5; round++ {
		s := secureTestServer(t)
		seedCredential(t, s.journalPath, signOutOwner, "sign-out-owner@example.com", authTestPassword, "active", true)
		owner := newSignOutAccess(t, s, "sign-out-owner@example.com")
		pending := previewCreateAuthorization(t, s, "RuneLite desktop", "")
		signOutToken, approveToken := owner.caller.csrfToken(), owner.caller.csrfToken()
		signingOut, approving := owner.caller.clone(), owner.caller.clone()

		start := make(chan struct{})
		var wg sync.WaitGroup
		var signOut, refresh, exchange, approve *httptest.ResponseRecorder
		wg.Add(4)
		go func() {
			defer wg.Done()
			<-start
			signOut = signingOut.do(http.MethodPost, "/api/me/sign-out-everywhere", nil,
				map[string]string{"X-CSRF-Token": signOutToken})
		}()
		go func() {
			defer wg.Done()
			<-start
			refresh = postToken(t, s, refreshForm(owner.rotated.RefreshToken, newRefreshRequestID(t)).Encode(), nil)
		}()
		go func() {
			defer wg.Done()
			<-start
			exchange = postToken(t, s, tokenForm(owner.unredeemedCode, owner.unredeemedRedirect, testTokenVerifier).Encode(), nil)
		}()
		go func() {
			defer wg.Done()
			<-start
			approve = approving.do(http.MethodPost, "/api/auth/authorize/approve",
				[]byte(`{"request_id":"`+pending.RequestID+`"}`),
				map[string]string{"X-CSRF-Token": approveToken, "Content-Type": "application/json"})
		}()
		close(start)
		wg.Wait()

		if signOut.Code != http.StatusNoContent {
			t.Fatalf("round %d: sign out everywhere = %d: %s", round, signOut.Code, signOut.Body.String())
		}
		for name, rr := range map[string]*httptest.ResponseRecorder{"refresh": refresh, "exchange": exchange} {
			if rr.Code == http.StatusOK {
				issued := decode[tokenResponse](t, rr.Body.Bytes())
				if me := meWithBearer(t, s, issued.AccessToken); me.Code != http.StatusUnauthorized {
					t.Fatalf("round %d: %s access issued around the sign-out = %d, want 401", round, name, me.Code)
				}
				assertOAuthInvalidGrant(t, postToken(t, s, refreshForm(issued.RefreshToken, newRefreshRequestID(t)).Encode(), nil))
			} else {
				assertOAuthInvalidGrant(t, rr)
			}
		}
		switch approve.Code {
		case http.StatusSeeOther:
			location := approve.Header().Get("Location")
			code := location[strings.Index(location, "code=")+len("code="):]
			code = code[:strings.IndexByte(code+"&", '&')]
			redirect := location[:strings.IndexByte(location, '?')]
			assertOAuthInvalidGrant(t, postToken(t, s, tokenForm(code, redirect, testTokenVerifier).Encode(), nil))
		case http.StatusUnauthorized:
		default:
			t.Fatalf("round %d: approval = %d: %s", round, approve.Code, approve.Body.String())
		}
		owner.assertEnded(t, s)
	}
}

// clone copies c's cookies into an independent client, so concurrent
// requests do not share one cookie map.
func (c *authClient) clone() *authClient {
	copied := newAuthClient(c.t, c.s)
	for name, cookie := range c.cookies {
		copied.cookies[name] = cookie
	}
	return copied
}
