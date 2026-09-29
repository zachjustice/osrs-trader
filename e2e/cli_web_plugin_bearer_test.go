package e2e

// Issue #93: the Plugin bearer middleware, driven end to end against the
// compiled `flip web` binary over real HTTPS, with no --user and no
// FLIP_WEB_LOCAL_USER_ID set at all -- the ordinary production shape
// (harness.ValidWebEnv). internal/tradelog/web's own httptest suite
// (plugin_bearer_test.go) already pins the middleware's logic in detail:
// scope enforcement, the collapsed 401 for every malformed/unknown/expired/
// revoked outcome, and "no caching" (a mutation between two requests takes
// effect on the second one). What only a compiled-process test can prove is
// that the whole chain works with a REAL bearer credential minted through the
// actual loopback PKCE flow (never hand-seeded) against a process that has
// no configured Config.UserID to fall back to at all -- so a handler that
// mistakenly reached for it would fail outright rather than quietly serving
// the wrong Account.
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

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// pluginBearerAuthorizeQuery is tokenAuthorizeQuery (cli_web_token_test.go)
// parameterized by scope, so a test can mint a credential deliberately
// narrower than the fixed default.
func pluginBearerAuthorizeQuery(redirectURI, scope string) string {
	v, err := url.ParseQuery(tokenAuthorizeQuery(redirectURI))
	if err != nil {
		panic(err)
	}
	if scope != "" {
		v.Set("scope", scope)
	}
	return v.Encode()
}

// issuePluginBearer drives the whole authorize -> approve -> exchange chain
// for email and returns a real, usable Plugin access token. scope == ""
// mints the fixed default (every scope).
func issuePluginBearer(t *testing.T, proc *harness.WebProcess, email, scope string) string {
	t.Helper()
	cb := startLoopbackCallback(t)
	status, body := authorizeAt(t, proc.Client, proc.BaseURL, pluginBearerAuthorizeQuery(cb.RedirectURI, scope))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	browser := followingWebClient(t)
	resp := e2eLoginClient(t, browser, proc.BaseURL, email, loginFixturePassword)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	resp = e2ePostJSON(t, browser, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(created.RequestID))
	captured := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK || captured != "captured" {
		t.Fatalf("approval did not land on the loopback listener: %d %q", resp.StatusCode, captured)
	}
	values := cb.await(t)
	code := values.Get("code")
	if code == "" {
		t.Fatalf("callback carried no code: %v", values)
	}

	plugin := independentWebClient(t)
	status, tokenBody, _ := exchangeToken(t, plugin, proc.BaseURL, tokenForm(code, cb.RedirectURI, tokenTestVerifier))
	if status != http.StatusOK {
		t.Fatalf("token exchange = %d: %s", status, tokenBody)
	}
	var issued tokenSuccessBody
	if err := json.Unmarshal([]byte(tokenBody), &issued); err != nil {
		t.Fatal(err)
	}
	return issued.AccessToken
}

// pushOfferAsPlugin POSTs a single BUY offer through a bearer-authenticated,
// cookie-free client -- exactly the RuneLite Plugin's own request shape.
func pushOfferAsPlugin(t *testing.T, proc *harness.WebProcess, token, uuid string) (int, string) {
	t.Helper()
	payload := `[{"id":561,"name":"Nature rune","offer":{"uuid":"` + uuid + `","b":true,"p":145,"cQIT":100,"tQIT":100,"st":"BOUGHT","t":1000000}}]`
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/offers", strings.NewReader(payload))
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

// getOffersAsBrowser lists the caller's own ledger through a fresh,
// independently logged-in Browser session -- the same route GET /api/offers
// issue #31 already proves is Account-scoped, reused here to prove a Plugin
// push landed in exactly the ledger its bearer named.
func getOffersAsBrowser(t *testing.T, proc *harness.WebProcess, email string) []map[string]any {
	t.Helper()
	client := independentWebClient(t)
	resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	offersResp, err := client.Get(proc.BaseURL + "/api/offers")
	if err != nil {
		t.Fatalf("GET /api/offers: %v", err)
	}
	body := readAndClose(t, offersResp)
	if offersResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/offers = %d: %s", offersResp.StatusCode, body)
	}
	var rows []map[string]any
	if err := json.Unmarshal([]byte(body), &rows); err != nil {
		t.Fatalf("decode offers: %v; body=%s", err, body)
	}
	return rows
}

// TestWebPluginBearerScopesOfferUploadsToTheIssuingAccount is issue #93's
// central route-matrix proof: two Accounts, each with their own genuinely
// minted Plugin bearer credential, push offers through the SAME running
// process -- which has NO configured Config.UserID at all (ordinary
// production shape) -- and each Account's own ledger holds only its own
// push.
func TestWebPluginBearerScopesOfferUploadsToTheIssuingAccount(t *testing.T) {
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	tokenA := issuePluginBearer(t, proc, previewMailA, "")
	tokenB := issuePluginBearer(t, proc, previewMailB, "")

	if status, body := pushOfferAsPlugin(t, proc, tokenA, "alice-offer"); status != http.StatusOK {
		t.Fatalf("A push = %d: %s", status, body)
	}
	if status, body := pushOfferAsPlugin(t, proc, tokenB, "bob-offer"); status != http.StatusOK {
		t.Fatalf("B push = %d: %s", status, body)
	}

	rowsA := getOffersAsBrowser(t, proc, previewMailA)
	if len(rowsA) != 1 || rowsA[0]["uuid"] != "alice-offer" {
		t.Errorf("A's ledger = %+v, want exactly one row uuid=alice-offer", rowsA)
	}
	rowsB := getOffersAsBrowser(t, proc, previewMailB)
	if len(rowsB) != 1 || rowsB[0]["uuid"] != "bob-offer" {
		t.Errorf("B's ledger = %+v, want exactly one row uuid=bob-offer", rowsB)
	}
}

// TestWebPluginBearerMeReportsTheIssuingAccountAndDevice is the GET /api/me
// half of the route matrix: each bearer answers with ITS OWN Account and
// auth_kind plugin, never the other Account's and never a Browser identity.
func TestWebPluginBearerMeReportsTheIssuingAccountAndDevice(t *testing.T) {
	w := seedPreviewWorkdir(t)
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
	w := seedPreviewWorkdir(t)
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
	w := seedPreviewWorkdir(t)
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
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	for name, authorization := range map[string]string{
		"missing header":            "",
		"wrong scheme":              "Basic dXNlcjpwYXNz",
		"bearer with empty token":   "Bearer ",
		"bearer with short token":   "Bearer short",
		"bearer with unknown token": "Bearer " + strings.Repeat("A", 43),
	} {
		t.Run(name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/offers", strings.NewReader(`[]`))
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
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")

	client := independentWebClient(t)
	loginResp := e2eLoginClient(t, client, proc.BaseURL, previewMailA, loginFixturePassword)
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", loginResp.StatusCode, readAndClose(t, loginResp))
	}
	readAndClose(t, loginResp)

	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/offers", strings.NewReader(`[]`))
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
