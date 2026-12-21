package e2e

// A loopback Plugin approval completed from a cold Browser start,
// as the whole chain, against the compiled `flip web` over real HTTPS and the
// suite's real SMTP capture server -- with no browser.
//
// The Plugin opens the operator's browser on GET /api/auth/authorize with
// nobody signed in. That browser registers, receives a real verification
// link, signs in while still pending, verifies, signs in again, previews the
// request, and approves it; the approval's redirect lands on the Plugin's
// own listener bound to 127.0.0.1:0, whose code the Plugin exchanges with its
// S256 verifier and then proves with a bearer GET /api/me. A second request
// in the same journey is denied, so both the success and the error redirect
// are held to the prevalidated loopback URI and their own original state.
//
// The test is also the producer of the authorize page's fixtures
// (page_fixtures_test.go): each JSON response the pages read is captured
// here, live, and compared with web/tests/fixtures/authorize-responses.json,
// the file web/tests/authorize.pw.js imports. Regenerate it with
//
//	cd e2e && go test . -run TestWebAuthorizeColdStart -update
//
// Only the members that are random per run (an Account id, a CSRF token, a
// session-bound review) are replaced by fixed placeholders; everything else
// -- including the expiry, under the harness's frozen clock -- is compared
// exactly. The two decisions' 303s are recorded by their headers, with the
// listener's random port and the authorization code replaced the same way
// (decisionFixture).

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// coldStartFixtures records the responses web/tests/authorize.pw.js imports.
// The Account id is random per run, so it is recorded as a placeholder.
func coldStartFixtures() *pageFixtures {
	return newPageFixtures("authorize-responses.json", map[string]string{
		"user_id":    "fixture-user-id",
		"csrf_token": "fixture-csrf-token",
		"review":     "fixture-review",
	})
}

const (
	coldStartEmail       = "cold-start@example.com"
	coldStartDisplayName = "Cold Start Operator"
	// coldStartDeviceName is the Plugin-supplied, untrusted label. It is
	// markup on purpose: the Playwright suite renders this live value and
	// asserts it stays text.
	coldStartDeviceName   = `<img src=x onerror=alert(1)>`
	coldStartApproveState = "cold-start-approve-3c1f"
	coldStartDenyState    = "cold-start-deny-7a2e"
)

// fixtureLoopback stands in for the Plugin listener's random port in the
// recorded decision redirects; web/tests/authorize.pw.js routes it.
const fixtureLoopback = "http://127.0.0.1:49152/callback"

// recordDecision records a decision's 303 as the page's form post sees it:
// its Location, on fixtureLoopback with any code replaced, and the headers
// that keep the redirect private.
func recordDecision(t *testing.T, live *pageFixtures, name string, resp *http.Response, redirectURI string) {
	t.Helper()
	location := resp.Header.Get("Location")
	query, err := url.ParseQuery(strings.TrimPrefix(location, redirectURI+"?"))
	if err != nil {
		t.Fatal(err)
	}
	if query.Has("code") {
		query.Set("code", "fixture-code")
	}
	live.recordHeaders(t, name, resp.StatusCode, map[string]string{
		"Location":        fixtureLoopback + "?" + query.Encode(),
		"Referrer-Policy": resp.Header.Get("Referrer-Policy"),
		"Cache-Control":   resp.Header.Get("Cache-Control"),
	}, "")
}

// pageFormDecision submits the consent page's approve or deny form exactly as
// the rendered page does: it previews the request as the page loads, then
// posts form-encoded, with the hidden request handle, review and CSRF field,
// from the same origin.
func pageFormDecision(t *testing.T, client *http.Client, baseURL, decision, handle string) *http.Response {
	t.Helper()
	return reviewedFormDecision(t, client, baseURL, decision, handle, reviewAt(t, client, baseURL, handle))
}

// reviewAt is the review a preview of handle by client's current Browser
// session carries.
func reviewAt(t *testing.T, client *http.Client, baseURL, handle string) string {
	t.Helper()
	status, body := previewAt(t, client, baseURL, handle)
	var preview authorizePreviewBody
	if err := json.Unmarshal([]byte(body), &preview); err != nil || status != http.StatusOK || preview.Review == "" {
		t.Fatalf("preview = %d: %s: %v", status, body, err)
	}
	return preview.Review
}

// reviewedFormDecision posts the consent page's form with a given review.
func reviewedFormDecision(t *testing.T, client *http.Client, baseURL, decision, handle, review string) *http.Response {
	t.Helper()
	return reviewedFormDecisionFrom(t, client, baseURL, decision, handle, review, baseURL+"/authorize?request_id="+url.QueryEscape(handle))
}

func reviewedFormDecisionFrom(t *testing.T, client *http.Client, baseURL, decision, handle, review, referer string) *http.Response {
	t.Helper()
	form := url.Values{
		"request_id":         {handle},
		"review":             {review},
		"gorilla.csrf.Token": {e2eCSRFToken(t, client, baseURL)},
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/auth/authorize/"+decision, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", referer)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /api/auth/authorize/%s: %v", decision, err)
	}
	return resp
}

// browserGet is a top-level navigation: it asks for HTML, as a browser does.
func browserGet(t *testing.T, client *http.Client, target string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return resp, readAndClose(t, resp)
}

// requireLoopbackRedirect holds a decision's 303 to the prevalidated loopback
// URI exactly, with exactly want as its query.
func requireLoopbackRedirect(t *testing.T, what string, resp *http.Response, redirectURI string, want url.Values) string {
	t.Helper()
	location := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("%s = %d, Location %q, want 303", what, resp.StatusCode, location)
	}
	base, query, ok := strings.Cut(location, "?")
	if !ok || base != redirectURI {
		t.Fatalf("%s Location = %q, want the exact registered redirect %q plus a query", what, location, redirectURI)
	}
	got, err := url.ParseQuery(query)
	if err != nil {
		t.Fatalf("%s Location query %q: %v", what, query, err)
	}
	if want.Get("code") == "*" {
		if got.Get("code") == "" {
			t.Fatalf("%s Location = %q, want a code", what, location)
		}
		want = url.Values{"code": got["code"], "state": want["state"]}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s Location query = %v, want exactly %v", what, got, want)
	}
	return location
}

// deliver follows a decision's redirect the way the operator's browser does:
// a plain GET of the Location, which reaches the Plugin's listener.
func deliver(t *testing.T, location string) {
	t.Helper()
	resp, err := http.Get(location)
	if err != nil {
		t.Fatalf("deliver the redirect to the loopback listener: %v", err)
	}
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK || body != "captured" {
		t.Fatalf("loopback listener answered %d %q", resp.StatusCode, body)
	}
}

func TestWebAuthorizeColdStartCompletesTheLoopbackApproval(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc, smtp := startWebWithMail(t, w)
	cb := startLoopbackCallback(t)
	live := coldStartFixtures()

	// Everything the browser is sent to, and every page it loads, before the
	// decision: none of it may carry the OAuth request or the Account.
	var exposed []string
	browser := independentWebClient(t)
	visit := func(path string, wantStatus int) *http.Response {
		t.Helper()
		resp, body := browserGet(t, browser, proc.BaseURL+path)
		if resp.StatusCode != wantStatus {
			t.Fatalf("GET %s = %d, want %d: %s", path, resp.StatusCode, wantStatus, body)
		}
		if wantStatus == http.StatusOK && !strings.Contains(body, `id="root"`) {
			t.Fatalf("GET %s is not a page shell: %s", path, body)
		}
		exposed = append(exposed, resp.Header.Get("Location"), body)
		return resp
	}

	// -- cold GET /api/auth/authorize, from a browser with nobody signed in ----
	authorize := func(state string) (query, handle string) {
		v, err := url.ParseQuery(authorizeQuery(cb.RedirectURI))
		if err != nil {
			t.Fatal(err)
		}
		v.Set("state", state)
		v.Set("device_name", coldStartDeviceName)
		query = v.Encode()
		resp := visit("/api/auth/authorize?"+query, http.StatusSeeOther)
		page, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || page.Path != "/authorize" || len(page.Query()) != 1 || page.Query().Get("request_id") == "" {
			t.Fatalf("browser entry Location = %q, want /authorize with only the opaque handle", resp.Header.Get("Location"))
		}
		return query, page.Query().Get("request_id")
	}
	approveQuery, handle := authorize(coldStartApproveState)
	page := "/authorize?request_id=" + url.QueryEscape(handle)

	resp := visit(page, http.StatusSeeOther)
	loginPage := resp.Header.Get("Location")
	if loginPage != "/login?return_to="+url.QueryEscape(page) {
		t.Fatalf("cold consent page Location = %q, want sign-in returning to %q", loginPage, page)
	}
	visit(loginPage, http.StatusOK)

	// -- register, from the sign-in page's link ----------------------------
	visit("/register?request_id="+url.QueryEscape(handle), http.StatusOK)
	csrfResp, err := browser.Get(proc.BaseURL + "/api/auth/csrf")
	if err != nil {
		t.Fatal(err)
	}
	live.record(t, "csrf", csrfResp.StatusCode, readAndClose(t, csrfResp))
	status, body := registerAt(t, browser, proc.BaseURL, coldStartEmail, registerPassword, coldStartDisplayName)
	if status != http.StatusAccepted {
		t.Fatalf("register = %d: %s", status, body)
	}
	live.record(t, "register", status, body)

	// -- signed in but pending: the consent page asks for verification ------
	resp = e2eLoginClient(t, browser, proc.BaseURL, coldStartEmail, registerPassword)
	body = readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pending login = %d: %s", resp.StatusCode, body)
	}
	live.record(t, "login_pending", resp.StatusCode, body)
	visit(page, http.StatusOK)
	status, body = previewAt(t, browser, proc.BaseURL, handle)
	if status != http.StatusForbidden || !strings.Contains(body, `"email_verification_required"`) {
		t.Fatalf("pending preview = %d: %s, want 403 email_verification_required", status, body)
	}
	live.record(t, "preview_pending", status, body)
	meResp, err := browser.Get(proc.BaseURL + "/api/me")
	if err != nil {
		t.Fatal(err)
	}
	body = readAndClose(t, meResp)
	var me struct {
		User struct {
			UserID string `json:"user_id"`
			Status string `json:"status"`
		} `json:"user"`
	}
	if err := json.Unmarshal([]byte(body), &me); err != nil || meResp.StatusCode != http.StatusOK || me.User.UserID == "" || me.User.Status != "pending" {
		t.Fatalf("pending GET /api/me = %d: %s", meResp.StatusCode, body)
	}
	live.record(t, "me_pending", meResp.StatusCode, body)
	accountID := me.User.UserID

	// -- verify through the real mailed link -------------------------------
	msgs := smtp.WaitForMessages(1)
	if len(msgs[0].Links()) != 1 {
		t.Fatalf("verification mail links = %v, want one", msgs[0].Links())
	}
	link := msgs[0].Links()[0]
	exposed = append(exposed, link)
	if !strings.HasPrefix(link, mailOrigin+"/verify-email#") {
		t.Fatalf("verification link = %q, want the configured origin's /verify-email page", link)
	}
	visit("/verify-email", http.StatusOK)
	status, body = verifyAt(t, browser, proc.BaseURL, tokenFromLink(t, link))
	if status != http.StatusOK {
		t.Fatalf("verify = %d: %s", status, body)
	}
	live.record(t, "verify", status, body)

	// -- sign in again and review the request ------------------------------
	visit(loginPage, http.StatusOK)
	resp = e2eLoginClient(t, browser, proc.BaseURL, coldStartEmail, verifiedPassword)
	body = readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, body)
	}
	live.record(t, "login", resp.StatusCode, body)
	meResp, err = browser.Get(proc.BaseURL + "/api/me")
	if err != nil {
		t.Fatal(err)
	}
	body = readAndClose(t, meResp)
	if meResp.StatusCode != http.StatusOK || !strings.Contains(body, `"email_verified":true`) {
		t.Fatalf("verified GET /api/me = %d: %s", meResp.StatusCode, body)
	}
	live.record(t, "me", meResp.StatusCode, body)
	visit(page, http.StatusOK)
	status, body = previewAt(t, browser, proc.BaseURL, handle)
	if status != http.StatusOK {
		t.Fatalf("preview = %d: %s", status, body)
	}
	live.record(t, "preview", status, body)
	var preview authorizePreviewBody
	if err := json.Unmarshal([]byte(body), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Account.Email != coldStartEmail || preview.DeviceName != coldStartDeviceName || preview.DeviceHint != "none" {
		t.Fatalf("preview = %s, want the new Account, the untrusted label as sent, and no device hint", body)
	}
	status, body = previewAt(t, browser, proc.BaseURL, "unknown-request-handle")
	if status != http.StatusNotFound {
		t.Fatalf("unknown preview = %d: %s, want 404", status, body)
	}
	live.record(t, "preview_unavailable", status, body)
	if row := readPendingAuthorization(t, w, handle); row.Status != "pending" || row.UserID != nil {
		t.Fatalf("after preview the request is %+v, want it still pending and unowned", row)
	}

	// The negative invariants, now that the whole pre-decision browser path
	// is known: no return_to, Location, page shell or mailed link carries the
	// verifier, challenge, state, redirect, Plugin label, raw request or
	// Account id.
	for _, secret := range []string{
		tokenTestVerifier, authorizeTestChallenge, coldStartApproveState,
		cb.RedirectURI, url.QueryEscape(cb.RedirectURI), coldStartDeviceName, url.QueryEscape(coldStartDeviceName),
		approveQuery, accountID, "code_challenge", "redirect_uri",
	} {
		for _, seen := range exposed {
			if strings.Contains(seen, secret) {
				t.Errorf("browser-visible value %q carries %q", seen, secret)
			}
		}
	}

	// -- approve: the 303 goes to the exact loopback URI with the original state
	resp = pageFormDecision(t, browser, proc.BaseURL, "approve", handle)
	readAndClose(t, resp)
	location := requireLoopbackRedirect(t, "approval", resp, cb.RedirectURI,
		url.Values{"code": {"*"}, "state": {coldStartApproveState}})
	recordDecision(t, live, "approve", resp, cb.RedirectURI)
	deliver(t, location)
	captured := cb.await(t)
	if captured.Get("state") != coldStartApproveState {
		t.Fatalf("callback state = %q, want %q", captured.Get("state"), coldStartApproveState)
	}
	code := captured.Get("code")
	for _, seen := range exposed {
		if strings.Contains(seen, code) {
			t.Errorf("browser-visible value %q carries the authorization code", seen)
		}
	}

	// -- exchange with the S256 verifier, from the Plugin, with no cookie ----
	plugin := independentWebClient(t)
	plugin.Jar = nil
	status, body, _ = exchangeToken(t, plugin, proc.BaseURL, tokenForm(code, cb.RedirectURI, tokenTestVerifier))
	if status != http.StatusOK {
		t.Fatalf("exchange = %d: %s", status, body)
	}
	var issued tokenSuccessBody
	if err := json.Unmarshal([]byte(body), &issued); err != nil || issued.AccessToken == "" {
		t.Fatalf("exchange body = %s: %v", body, err)
	}

	// -- the credential is a usable Plugin session of the new Account -------
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+issued.AccessToken)
	resp, err = plugin.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body = readAndClose(t, resp)
	var pluginMe struct {
		User struct {
			UserID string `json:"user_id"`
			Email  string `json:"email"`
		} `json:"user"`
		AuthKind string  `json:"auth_kind"`
		DeviceID *string `json:"device_id"`
	}
	if err := json.Unmarshal([]byte(body), &pluginMe); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("bearer GET /api/me = %d: %s", resp.StatusCode, body)
	}
	if pluginMe.AuthKind != "plugin" || pluginMe.User.UserID != accountID || pluginMe.User.Email != coldStartEmail || pluginMe.DeviceID == nil {
		t.Fatalf("bearer GET /api/me = %s, want the newly registered Account's Plugin identity", body)
	}

	// -- deny a second request: the error redirect keeps the same guarantees -
	_, denyHandle := authorize(coldStartDenyState)
	resp = pageFormDecision(t, browser, proc.BaseURL, "deny", denyHandle)
	readAndClose(t, resp)
	location = requireLoopbackRedirect(t, "denial", resp, cb.RedirectURI,
		url.Values{"error": {"access_denied"}, "state": {coldStartDenyState}})
	recordDecision(t, live, "deny", resp, cb.RedirectURI)
	deliver(t, location)
	if denied := cb.await(t); denied.Get("state") != coldStartDenyState || denied.Get("error") != "access_denied" {
		t.Fatalf("denial callback = %v", denied)
	}

	live.require(t)
}
