package e2e

// The Plugin bearer middleware, driven end to end against the
// compiled `flip web` binary over real HTTPS, with no --user -- the ordinary production shape
// (harness.ValidWebEnv). internal/tradelog/web's own httptest suite
// (plugin_bearer_test.go) already pins the middleware's logic in detail:
// scope enforcement, the collapsed 401 for every malformed/unknown/expired/
// revoked outcome, and "no caching" (a mutation between two requests takes
// effect on the second one). What only a compiled-process test can prove is
// that the whole chain works with a REAL bearer credential minted through the
// actual loopback PKCE flow (never hand-seeded) against a process that has
// no server-wide owner to fall back to at all -- so a handler that mistakenly
// reached for one would fail outright rather than quietly serving the wrong
// Account.
//
// Both Accounts hold overlapping item ids and uuids at different prices, the
// same falsifiability discipline cli_web_offers_test.go uses: a query that
// lost its owner predicate would return a plausibly-shaped response carrying
// the other Account's numbers.

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// pluginBearerRequest names one run of the authorize -> approve -> exchange
// chain. Every field but email has a zero value meaning "the ordinary
// shape", so a test spells out only what it is actually varying.
type pluginBearerRequest struct {
	email string
	// password signs the approving Browser in; "" is loginFixturePassword.
	password string
	// scope is the requested scope; "" mints the fixed default (every scope).
	scope string
	// deviceID is the same-Account reauthorization hint; "" links a brand
	// new device instead of reusing an existing installation identity.
	deviceID string
	// deviceName is the untrusted installation label; "" keeps the fixed one.
	deviceName string
}

// pluginBearerAuthorizeQuery is tokenAuthorizeQuery (cli_web_token_test.go)
// parameterized by scope and reauthorization hint, so a test can mint a
// credential deliberately narrower than the fixed default, or one bound to
// an installation identity that already exists.
func pluginBearerAuthorizeQuery(redirectURI string, req pluginBearerRequest) string {
	v, err := url.ParseQuery(tokenAuthorizeQuery(redirectURI))
	if err != nil {
		panic(err)
	}
	if req.scope != "" {
		v.Set("scope", req.scope)
	}
	if req.deviceID != "" {
		v.Set("requested_device_id", req.deviceID)
	}
	if req.deviceName != "" {
		v.Set("device_name", req.deviceName)
	}
	return v.Encode()
}

// issuePluginBearer drives the whole authorize -> approve -> exchange chain
// for email at the shared fixture password, linking a new device, and
// returns a real, usable Plugin access token. scope == "" mints the fixed
// default (every scope).
func issuePluginBearer(t *testing.T, proc *harness.WebProcess, email, scope string) string {
	t.Helper()
	return issuePluginBearerAs(t, proc, pluginBearerRequest{email: email, scope: scope})
}

// issuePluginBearerAs is issuePluginBearer with the whole request spelled
// out, for the lifecycle tests that must re-authorize AFTER changing the
// password, against the Linked device the revocation left standing.
func issuePluginBearerAs(t *testing.T, proc *harness.WebProcess, req pluginBearerRequest) string {
	t.Helper()
	password := req.password
	if password == "" {
		password = loginFixturePassword
	}
	browser := followingWebClient(t)
	resp := e2eLoginClient(t, browser, proc.BaseURL, req.email, password)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	return issuePluginBearerFrom(t, proc, browser, req)
}

// issuePluginBearerFrom runs the authorize -> approve -> exchange chain with
// an already signed-in Browser, so a test that needs several Linked devices
// for one Account spends one login, not one per device (login is limited per
// address).
func issuePluginBearerFrom(t *testing.T, proc *harness.WebProcess, browser *http.Client, req pluginBearerRequest) string {
	t.Helper()
	return connectPluginFrom(t, proc, browser, req).AccessToken
}

// connectPluginFrom is issuePluginBearerFrom returning everything the
// exchange issued, refresh credential included.
func connectPluginFrom(t *testing.T, proc *harness.WebProcess, browser *http.Client, req pluginBearerRequest) tokenSuccessBody {
	t.Helper()
	code, redirectURI := approvePluginFrom(t, proc, browser, req)
	plugin := independentWebClient(t)
	form := tokenForm(code, redirectURI, tokenTestVerifier)
	status, tokenBody, _ := exchangeToken(t, plugin, proc.BaseURL, form)
	if status != http.StatusOK {
		t.Fatalf("token exchange = %d: %s", status, tokenBody)
	}
	var issued tokenSuccessBody
	if err := json.Unmarshal([]byte(tokenBody), &issued); err != nil {
		t.Fatal(err)
	}
	if owner, ok := callerOwners.Load(browser); ok {
		callerOwners.Store(issued.AccessToken, owner)
		callerOwners.Store(issued.RefreshToken, owner)
	}
	return issued
}

// approvePluginFrom is the Browser half of Connect: it returns the code the
// Plugin's loopback listener received, not yet exchanged.
func approvePluginFrom(t *testing.T, proc *harness.WebProcess, browser *http.Client, req pluginBearerRequest) (code, redirectURI string) {
	t.Helper()
	cb := startLoopbackCallback(t)
	status, body := authorizeAt(t, proc.Client, proc.BaseURL, pluginBearerAuthorizeQuery(cb.RedirectURI, req))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	resp := e2ePostJSON(t, browser, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(created.RequestID))
	captured := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK || captured != "captured" {
		t.Fatalf("approval did not land on the loopback listener: %d %q", resp.StatusCode, captured)
	}
	values := cb.await(t)
	code = values.Get("code")
	if code == "" {
		t.Fatalf("callback carried no code: %v", values)
	}
	return code, cb.RedirectURI
}

// pushOfferAsPlugin POSTs a single normalized BUY Parent through a bearer-authenticated,
// cookie-free client -- exactly the RuneLite Plugin's own request shape.
func pushOfferAsPlugin(t *testing.T, proc *harness.WebProcess, token, uuid string) (int, string) {
	t.Helper()
	payload := e2eParentUploadBody(e2eParent(uuid, "BOUGHT", 100))
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+scopedPortfolioPath(t, token, http.MethodPost, "/api/offers"), strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("POST /api/offers: %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

// pushOfferObservationsAsPlugin uploads one normalized parent and its
// append-only observation through the other offers:write route. Its distinct
// parent and event ids make an owner leak visible in the journal below.
func pushOfferObservationsAsPlugin(t *testing.T, proc *harness.WebProcess, token, batchID, offerUUID, eventID string) (int, string) {
	t.Helper()
	payload := map[string]any{
		"batch_id":   batchID,
		"sent_at_ms": int64(1_000_000),
		"offers":     []map[string]any{e2eParent(offerUUID, "BUYING", 0)},
		"observations": []map[string]any{{
			"event_id": eventID, "offer_uuid": offerUUID, "offer_seq": 0, "observed_at_ms": int64(1_000_000),
			"qty_filled": 0, "state": "BUYING", "kind": "posted",
		}},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+scopedPortfolioPath(t, token, http.MethodPost, "/api/offer-observations"), strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("POST /api/offer-observations: %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

// getOffersAsBrowser lists the caller's own ledger through a fresh,
// independently logged-in Browser session -- the same route GET /api/offers
// whose own tests prove it Account-scoped, reused here to prove a Plugin
// push landed in exactly the ledger its bearer named.
func getOffersAsBrowser(t *testing.T, proc *harness.WebProcess, email string) []map[string]any {
	t.Helper()
	client := independentWebClient(t)
	resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	offersResp, err := client.Get(proc.BaseURL + scopedPortfolioPath(t, client, http.MethodGet, "/api/offers"))
	if err != nil {
		t.Fatalf("GET /api/offers: %v", err)
	}
	body := readAndClose(t, offersResp)
	if offersResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/offers = %d: %s", offersResp.StatusCode, body)
	}
	return e2eDecodeOffers(t, body)
}

// TestWebPluginBearerScopesOfferUploadsToTheIssuingAccount is the bearer's
// central route-matrix proof: two Accounts, each with their own genuinely
// minted Plugin bearer credential, push offers through the SAME running
// process -- which has no server-wide owner (ordinary production
// shape) -- and each Account's own ledger holds only its own
// push.
func TestWebPluginBearerScopesOfferUploadsToTheIssuingAccount(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)

	tokenA := issuePluginBearer(t, proc, previewMailA, "")
	tokenB := issuePluginBearer(t, proc, previewMailB, "")

	if status, body := pushOfferAsPlugin(t, proc, tokenA, "alice-offer"); status != http.StatusOK {
		t.Fatalf("A push = %d: %s", status, body)
	}
	if status, body := pushOfferAsPlugin(t, proc, tokenB, "bob-offer"); status != http.StatusOK {
		t.Fatalf("B push = %d: %s", status, body)
	}
	if status, body := pushOfferObservationsAsPlugin(t, proc, tokenA, "alice-observations", "alice-observation-offer", "alice-observation-event"); status != http.StatusOK {
		t.Fatalf("A observation push = %d: %s", status, body)
	}
	if status, body := pushOfferObservationsAsPlugin(t, proc, tokenB, "bob-observations", "bob-observation-offer", "bob-observation-event"); status != http.StatusOK {
		t.Fatalf("B observation push = %d: %s", status, body)
	}

	rowsA := getOffersAsBrowser(t, proc, previewMailA)
	if len(rowsA) != 2 || e2eOfferByUUID(rowsA, "alice-offer") == nil || e2eOfferByUUID(rowsA, "alice-observation-offer") == nil {
		t.Errorf("A's ledger = %+v, want exactly alice-offer and alice-observation-offer", rowsA)
	}
	rowsB := getOffersAsBrowser(t, proc, previewMailB)
	if len(rowsB) != 2 || e2eOfferByUUID(rowsB, "bob-offer") == nil || e2eOfferByUUID(rowsB, "bob-observation-offer") == nil {
		t.Errorf("B's ledger = %+v, want exactly bob-offer and bob-observation-offer", rowsB)
	}

	// The compiled process wrote both endpoint's parent records and immutable
	// observations. Query its resulting journal directly so equal-looking API
	// responses cannot hide a write that used the other Account's repository.
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	defer db.Close()
	for _, tc := range []struct {
		owner, offerUUID, eventID string
	}{
		{previewOwnerA, "alice-observation-offer", "alice-observation-event"},
		{previewOwnerB, "bob-observation-offer", "bob-observation-event"},
	} {
		var parentCount int
		if err := db.QueryRow(`SELECT count(*) FROM ge_offers WHERE uuid = ?`, tc.offerUUID).Scan(&parentCount); err != nil {
			t.Fatalf("count parent offer %s: %v", tc.offerUUID, err)
		}
		if parentCount != 1 {
			t.Fatalf("parent offer %s has %d rows, want exactly one in its owner's journal", tc.offerUUID, parentCount)
		}
		var offerOwner string
		if err := db.QueryRow(`SELECT user_id FROM ge_offers WHERE uuid = ?`, tc.offerUUID).Scan(&offerOwner); err != nil {
			t.Fatalf("read parent offer %s: %v", tc.offerUUID, err)
		}
		if offerOwner != tc.owner {
			t.Errorf("parent offer %s owner = %q, want %q", tc.offerUUID, offerOwner, tc.owner)
		}

		var observationCount int
		if err := db.QueryRow(`SELECT count(*) FROM ge_offer_observations WHERE event_id = ?`, tc.eventID).Scan(&observationCount); err != nil {
			t.Fatalf("count observation %s: %v", tc.eventID, err)
		}
		if observationCount != 1 {
			t.Fatalf("observation %s has %d rows, want exactly one in its owner's journal", tc.eventID, observationCount)
		}
		var observationOwner, observedOfferUUID string
		if err := db.QueryRow(`SELECT user_id, offer_uuid FROM ge_offer_observations WHERE event_id = ?`, tc.eventID).Scan(&observationOwner, &observedOfferUUID); err != nil {
			t.Fatalf("read observation %s: %v", tc.eventID, err)
		}
		if observationOwner != tc.owner || observedOfferUUID != tc.offerUUID {
			t.Errorf("observation %s = owner %q offer %q, want owner %q offer %q", tc.eventID, observationOwner, observedOfferUUID, tc.owner, tc.offerUUID)
		}
	}
}

// TestWebPluginBearerMeReportsTheIssuingAccountAndDevice is the GET /api/me
// half of the route matrix: each bearer answers with ITS OWN Account and
// auth_kind plugin, never the other Account's and never a Browser identity.
func TestWebPluginBearerMeReportsTheIssuingAccountAndDevice(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	tokenA := issuePluginBearer(t, proc, previewMailA, "")
	tokenB := issuePluginBearer(t, proc, previewMailB, "")

	for _, tc := range []struct {
		token, email string
	}{{tokenA, previewMailA}, {tokenB, previewMailB}} {
		req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/me", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tc.token)
		resp, err := independentWebClient(t).Do(req)
		if err != nil {
			t.Fatalf("GET /api/me: %v", err)
		}
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/me = %d: %s", resp.StatusCode, body)
		}
		if !strings.Contains(body, `"auth_kind":"plugin"`) || !strings.Contains(body, tc.email) {
			t.Errorf("me body = %s, want auth_kind plugin and %s", body, tc.email)
		}
		if strings.Contains(body, `"device_id":null`) {
			t.Errorf("me body = %s, want a non-null device_id for a Plugin caller", body)
		}
	}
}

// TestWebPluginBearerRefusesInsufficientScope pins the 403 half of the route
// matrix: a token minted WITHOUT offers:write must not be able to push,
// through the real compiled process rather than an injected Principal.
func TestWebPluginBearerRefusesInsufficientScope(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	// Canonical subset preserving protocol order, deliberately omitting
	// offers:write.
	token := issuePluginBearer(t, proc, previewMailA, "recommendations:read trades:read decisions:write")

	status, body := pushOfferAsPlugin(t, proc, token, "should-not-land")
	if status != http.StatusForbidden {
		t.Fatalf("status = %d, want 403: %s", status, body)
	}
	if !strings.Contains(body, "insufficient_scope") {
		t.Errorf("body = %s, want insufficient_scope", body)
	}
	if rows := getOffersAsBrowser(t, proc, previewMailA); len(rows) != 0 {
		t.Errorf("A's ledger = %+v, want none written for a scope-refused push", rows)
	}
}

// TestWebPluginBearerRevocationDeniesTheVeryNextRequest is the "no caching"
// route-matrix proof: revoking the Plugin session a live, unexpired token
// belongs to must deny the very next request against the real process --
// nothing about eligibility may be cached anywhere between two HTTP calls.
func TestWebPluginBearerRevocationDeniesTheVeryNextRequest(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")

	if status, body := pushOfferAsPlugin(t, proc, token, "before-revoke"); status != http.StatusOK {
		t.Fatalf("push before revocation = %d: %s", status, body)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE plugin_sessions SET revoked_at_ms = 1 WHERE user_id = ?`, previewOwnerA); err != nil {
		t.Fatalf("revoke session: %v", err)
	}

	status, body := pushOfferAsPlugin(t, proc, token, "after-revoke")
	if status != http.StatusUnauthorized {
		t.Fatalf("push after revocation = %d, want 401: %s", status, body)
	}

	rows := getOffersAsBrowser(t, proc, previewMailA)
	if len(rows) != 1 || rows[0]["uuid"] != "before-revoke" {
		t.Errorf("A's ledger = %+v, want exactly the pre-revocation push", rows)
	}
}

// TestWebPluginBearerRefusesMalformedAndMissingCredentials pins that a real
// compiled process answers every unusable bearer the same collapsed 401,
// on the fixed-scope upload route.
func TestWebPluginBearerRefusesMalformedAndMissingCredentials(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)

	for name, authorization := range map[string]string{
		"missing header":            "",
		"wrong scheme":              "Basic dXNlcjpwYXNz",
		"bearer with empty token":   "Bearer ",
		"bearer with short token":   "Bearer short",
		"bearer with unknown token": "Bearer " + strings.Repeat("A", 43),
	} {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, proc.BaseURL+harness.CharacterPath(previewOwnerA, "/offers"), strings.NewReader(`[]`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			resp, err := independentWebClient(t).Do(req)
			if err != nil {
				t.Fatalf("POST /api/offers: %v", err)
			}
			body := readAndClose(t, resp)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("%s: status = %d, want 401: %s", name, resp.StatusCode, body)
			}
		})
	}
}

// TestWebPluginBearerCombinedWithCookieIsAmbiguous pins the credential-
// conflict guard on a Plugin route through the real process: a request
// carrying both a live Browser session cookie and a bearer header is refused
// before either credential is inspected.
func TestWebPluginBearerCombinedWithCookieIsAmbiguous(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")

	client := independentWebClient(t)
	loginResp := e2eLoginClient(t, client, proc.BaseURL, previewMailA, loginFixturePassword)
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", loginResp.StatusCode, readAndClose(t, loginResp))
	}
	readAndClose(t, loginResp)

	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+harness.CharacterPath(previewOwnerA, "/offers"), strings.NewReader(`[]`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /api/offers: %v", err)
	}
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "ambiguous_credentials") {
		t.Errorf("body = %s, want ambiguous_credentials", body)
	}
}
