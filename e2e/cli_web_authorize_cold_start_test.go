package e2e

// Issue #98: a loopback Plugin approval completed from a cold Browser start,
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
// The test is also the producer of the page suite's fixtures. Playwright
// (web/tests/authorize.pw.js) covers rendering and navigation with every
// /api/** route mocked, and a mock written by hand keeps answering an old
// shape after the server has moved on. So each JSON response the pages read
// is captured here, live, and compared with web/tests/fixtures/
// authorize-responses.json, the file the Playwright suite imports: a server
// change fails here, loudly, instead of passing in a mocked browser. After a
// deliberate change, regenerate the file from the server itself:
//
//	cd e2e && go test . -run TestWebAuthorizeColdStart -update
//
// Only the members that are random per run (an Account id, a CSRF token)
// are replaced by fixed placeholders; everything else -- including the
// expiry, under the harness's frozen clock -- is compared exactly.

import (
	"bytes"
	"encoding/json"
	"flag"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

var updateWebFixtures = flag.Bool("update", false, "rewrite web/tests/fixtures from the live responses")

// authorizePageFixtures is the file web/tests/authorize.pw.js imports.
const authorizePageFixtures = "../web/tests/fixtures/authorize-responses.json"

// fixtureVolatile names the members whose values differ on every run, and
// the fixed value each is recorded as.
var fixtureVolatile = map[string]string{
	"user_id":    "fixture-user-id",
	"csrf_token": "fixture-csrf-token",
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

// pageResponse is one recorded response: what a page's fetch sees.
type pageResponse struct {
	Status int `json:"status"`
	Body   any `json:"body"`
}

// pageResponses records the JSON responses the pages read, by name.
type pageResponses map[string]pageResponse

func (p pageResponses) record(t *testing.T, name string, status int, body string) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		t.Fatalf("%s: response is not JSON: %v: %s", name, err, body)
	}
	p[name] = pageResponse{Status: status, Body: normalizeFixture(decoded)}
}

func normalizeFixture(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for member, value := range x {
			if placeholder, ok := fixtureVolatile[member]; ok && value != nil {
				x[member] = placeholder
				continue
			}
			x[member] = normalizeFixture(value)
		}
	case []any:
		for i := range x {
			x[i] = normalizeFixture(x[i])
		}
	}
	return v
}

func encodeFixtures(t *testing.T, p pageResponses) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(p); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// requirePageFixtures is the contract assertion between the layers: the live
// responses equal the checked-in fixtures exactly, name for name, or -- under
// -update -- become them.
func requirePageFixtures(t *testing.T, live pageResponses) {
	t.Helper()
	if *updateWebFixtures {
		if err := os.WriteFile(authorizePageFixtures, encodeFixtures(t, live), 0o644); err != nil {
			t.Fatalf("write %s: %v", authorizePageFixtures, err)
		}
		return
	}
	raw, err := os.ReadFile(authorizePageFixtures)
	if err != nil {
		t.Fatalf("read %s: %v (regenerate it with -update)", authorizePageFixtures, err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var checked pageResponses
	if err := dec.Decode(&checked); err != nil {
		t.Fatalf("decode %s: %v", authorizePageFixtures, err)
	}
	for name := range checked {
		if _, ok := live[name]; !ok {
			t.Errorf("fixture %q was not produced by the live journey", name)
		}
	}
	for name, response := range live {
		want, ok := checked[name]
		if !ok {
			t.Errorf("live response %q has no checked-in fixture", name)
			continue
		}
		if !reflect.DeepEqual(response, want) {
			got, _ := json.Marshal(response)
			exp, _ := json.Marshal(want)
			t.Errorf("%s: the server's response no longer matches the page fixture\n live:    %s\n fixture: %s\n"+
				"The Playwright suite mocks this response from the fixture; change both deliberately with -update.",
				name, got, exp)
		}
	}
}

// pageFormDecision submits the consent page's approve or deny form exactly as
// the rendered page does: form-encoded, with the hidden request handle and
// CSRF field, from the same origin.
func pageFormDecision(t *testing.T, client *http.Client, baseURL, decision, handle string) *http.Response {
	t.Helper()
	form := url.Values{
		"request_id":         {handle},
		"gorilla.csrf.Token": {e2eCSRFToken(t, client, baseURL)},
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/auth/authorize/"+decision, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", baseURL+"/authorize?request_id="+url.QueryEscape(handle))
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
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc, smtp := startWebWithMail(t, w)
	cb := startLoopbackCallback(t)
	live := pageResponses{}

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
	resp = e2ePostJSON(t, browser, proc.BaseURL, "/api/auth/email/verify",
		func() []byte { b, _ := json.Marshal(map[string]string{"token": tokenFromLink(t, link)}); return b }())
	body = readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("verify = %d: %s", resp.StatusCode, body)
	}
	live.record(t, "verify", resp.StatusCode, body)

	// -- sign in again and review the request ------------------------------
	visit(loginPage, http.StatusOK)
	resp = e2eLoginClient(t, browser, proc.BaseURL, coldStartEmail, registerPassword)
	body = readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, body)
	}
	live.record(t, "login", resp.StatusCode, body)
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
	deliver(t, location)
	if denied := cb.await(t); denied.Get("state") != coldStartDenyState || denied.Get("error") != "access_denied" {
		t.Fatalf("denial callback = %v", denied)
	}

	requirePageFixtures(t, live)
}
