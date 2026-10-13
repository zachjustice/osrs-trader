package e2e

// Issue #92: POST /api/auth/token, driven end to end against the compiled
// `flip web` binary over real HTTPS. internal/tradelog/web's own httptest
// suite (token_api_test.go) already pins this handler's grammar, its single
// sanitized invalid_grant outcome, the closed credential shape, one-winner
// concurrency, and failure-injection rollback in detail. What only a
// compiled-process test can prove is the WHOLE loopback PKCE chain as a real
// Plugin performs it:
//
//   - the Plugin's own local listener actually receives the browser's 303, on
//     the ephemeral loopback port it bound, so the redirect is captured rather
//     than read out of a header the test asked for;
//   - the test client validates the `state` it generated against the one that
//     came back, which is the client's own duty in this protocol and only
//     means something when a real redirect carried it;
//   - the exchange is a credential-free, cookie-free, form-encoded POST from a
//     DIFFERENT client than the browser that consented, against the same
//     journal, through the real canonical-origin and forwarded-header guards;
//   - and the exact two-minute code deadline holds across a process restart
//     under a controlled clock.

import (
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// tokenTestVerifier is RFC 7636 Appendix B's published verifier, whose S256
// challenge is authorizeTestChallenge (cli_web_authorize_test.go). Using the
// standard's own vector means the server's PKCE arithmetic is checkable
// against the RFC rather than against this suite's output.
const tokenTestVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"

// tokenTestState is the opaque value the "Plugin" generates per authorization
// and must see echoed back unmodified on its own callback.
const tokenTestState = "e2e-token-state-9f2c"

// loopbackCallback is the Plugin's local listener: a real HTTP server on an
// ephemeral numeric-loopback port, which records the query of the single
// callback request the operator's browser is redirected to.
type loopbackCallback struct {
	// RedirectURI is the exact value to send as redirect_uri and, later, to
	// present at the token endpoint.
	RedirectURI string
	received    chan url.Values
}

func startLoopbackCallback(t *testing.T) *loopbackCallback {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("bind loopback callback listener: %v", err)
	}
	cb := &loopbackCallback{
		RedirectURI: "http://" + listener.Addr().String() + "/callback",
		received:    make(chan url.Values, 8),
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cb.received <- r.URL.Query()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("captured"))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return cb
}

// await returns the next captured callback query, or fails the test.
func (cb *loopbackCallback) await(t *testing.T) url.Values {
	t.Helper()
	select {
	case values := <-cb.received:
		return values
	case <-time.After(10 * time.Second):
		t.Fatal("the loopback callback never received a redirect")
		return nil
	}
}

// tokenAuthorizeQuery is authorizeQuery with this suite's own state and the
// Plugin's actual loopback callback.
func tokenAuthorizeQuery(redirectURI string) string {
	v, err := url.ParseQuery(authorizeQuery(redirectURI))
	if err != nil {
		panic(err)
	}
	v.Set("state", tokenTestState)
	return v.Encode()
}

// followingWebClient is independentWebClient that FOLLOWS redirects, so the
// browser's 303 actually reaches the Plugin's loopback listener the way a
// real operator's browser would.
func followingWebClient(t *testing.T) *http.Client {
	t.Helper()
	client := independentWebClient(t)
	client.CheckRedirect = nil
	return client
}

// pluginAuthorizationCode performs the whole browser half of the flow --
// create the request, sign in, approve -- and returns the code the Plugin's
// own listener received, after validating the echoed state exactly as the
// Plugin must before it will exchange anything.
func pluginAuthorizationCode(t *testing.T, proc *harness.WebProcess, cb *loopbackCallback, email string) string {
	t.Helper()
	status, body := authorizeAt(t, proc.Client, proc.BaseURL, tokenAuthorizeQuery(cb.RedirectURI))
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
	// The client's own obligation: a callback whose state is not the one this
	// client generated is not this client's callback, and its code must never
	// be exchanged.
	if got := values.Get("state"); got != tokenTestState {
		t.Fatalf("callback state = %q, want the exact value this client sent (%q)", got, tokenTestState)
	}
	if len(values) != 2 {
		t.Fatalf("callback query = %v, want exactly code and state", values)
	}
	code := values.Get("code")
	if code == "" {
		t.Fatalf("callback carried no code: %v", values)
	}
	return code
}

// tokenForm is the exact form body the Plugin submits.
func tokenForm(code, redirectURI, verifier string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {"flip-runelite"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
}

// exchangeToken posts form to the token endpoint through client -- by default
// a client with no cookie jar at all, because the Plugin has none.
func exchangeToken(t *testing.T, client *http.Client, baseURL string, form url.Values) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/auth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /api/auth/token: %v", err)
	}
	header := resp.Header.Clone()
	return resp.StatusCode, readAndClose(t, resp), header
}

type tokenSuccessBody struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
	RefreshToken string `json:"refresh_token"`
}

type oauthErrorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// TestWebPluginTokenExchangeCompletesTheLoopbackPKCEFlow is the happy path
// end to end, plus everything that must be true of the credential it returns.
func TestWebPluginTokenExchangeCompletesTheLoopbackPKCEFlow(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	cb := startLoopbackCallback(t)
	code := pluginAuthorizationCode(t, proc, cb, previewMailA)

	plugin := independentWebClient(t)
	status, body, header := exchangeToken(t, plugin, proc.BaseURL, tokenForm(code, cb.RedirectURI, tokenTestVerifier))
	if status != http.StatusOK {
		t.Fatalf("exchange = %d: %s", status, body)
	}
	var issued tokenSuccessBody
	if err := json.Unmarshal([]byte(body), &issued); err != nil {
		t.Fatal(err)
	}
	if issued.AccessToken == "" || issued.AccessToken == code {
		t.Errorf("access_token = %q, want a fresh credential distinct from the code", issued.AccessToken)
	}
	if issued.TokenType != "Bearer" || issued.ExpiresIn != 3600 {
		t.Errorf("token_type/expires_in = %q/%d, want Bearer/3600", issued.TokenType, issued.ExpiresIn)
	}
	if issued.Scope != "recommendations:read trades:read offers:write decisions:write" {
		t.Errorf("scope = %q, want the granted scope", issued.Scope)
	}
	if issued.RefreshToken == "" || issued.RefreshToken == issued.AccessToken || issued.RefreshToken == code {
		t.Errorf("refresh_token = %q, want a fresh credential distinct from the code and access token", issued.RefreshToken)
	}
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := header.Values("Set-Cookie"); len(got) != 0 {
		t.Errorf("the credential response set cookies: %v", got)
	}
	for _, forbidden := range []string{"user_id", "device_id", "session_id", "request_id", previewOwnerA, code} {
		if strings.Contains(body, forbidden) {
			t.Errorf("credential response carries %q: %s", forbidden, body)
		}
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	for table, want := range map[string]int{"plugin_sessions": 1, "plugin_access_tokens": 1, "plugin_refresh_tokens": 1} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Errorf("%s rows = %d (want %d), %v", table, n, want, err)
		}
	}
	var owner, deviceID, scope string
	var createdAtMs, expiresAtMs int64
	if err := db.QueryRow(`SELECT user_id, device_id, scope, created_at_ms, expires_at_ms FROM plugin_sessions`).Scan(
		&owner, &deviceID, &scope, &createdAtMs, &expiresAtMs); err != nil {
		t.Fatal(err)
	}
	// The session is the refresh family: its idle deadline is 30 days out,
	// while the access credential lasts one hour.
	if owner != previewOwnerA || deviceID == "" || expiresAtMs-createdAtMs != 30*24*60*60*1000 {
		t.Errorf("session = owner %q device %q lifetime %dms, want the approving Account and 30 days",
			owner, deviceID, expiresAtMs-createdAtMs)
	}
	var accessLifetimeMs int64
	if err := db.QueryRow(`SELECT expires_at_ms - created_at_ms FROM plugin_access_tokens`).Scan(&accessLifetimeMs); err != nil ||
		accessLifetimeMs != 60*60*1000 {
		t.Errorf("access lifetime = %dms, %v; want one hour", accessLifetimeMs, err)
	}

	// The audit event: its own type, a coarse outcome, and allowlisted
	// identifiers only.
	var eventType, outcome, metadata string
	if err := db.QueryRow(`SELECT event_type, outcome, metadata_json FROM security_events
		WHERE event_type = 'plugin.token_exchange'`).Scan(&eventType, &outcome, &metadata); err != nil {
		t.Fatalf("read exchange event: %v", err)
	}
	if outcome != "issued" || !strings.Contains(metadata, deviceID) {
		t.Errorf("exchange event = outcome %q metadata %q", outcome, metadata)
	}
	for _, secret := range []string{code, issued.AccessToken, issued.RefreshToken, tokenTestVerifier, tokenTestState, cb.RedirectURI, "RuneLite e2e"} {
		if strings.Contains(metadata, secret) {
			t.Errorf("audit metadata carries %q", secret)
		}
	}

	// Only digests reach disk: neither the code nor the access token appears
	// anywhere in the journal as plaintext.
	assertJournalHasNoPlaintext(t, db, code, issued.AccessToken, issued.RefreshToken, tokenTestVerifier)

	// Replay: the same code, verifier and redirect a second time.
	status, body, _ = exchangeToken(t, plugin, proc.BaseURL, tokenForm(code, cb.RedirectURI, tokenTestVerifier))
	assertInvalidGrant(t, status, body)
	var sessions int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&sessions); err != nil || sessions != 1 {
		t.Errorf("plugin_sessions after replay = %d, %v, want the single original family", sessions, err)
	}

	// Issue #93: the issued credential now authenticates GET /api/me as the
	// approving Account's own Plugin identity -- never a Browser session, and
	// never any OTHER Account's data.
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+issued.AccessToken)
	resp, err := plugin.Do(req)
	if err != nil {
		t.Fatalf("GET /api/me: %v", err)
	}
	meBody := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/me with the issued Plugin bearer = %d, want 200: %s", resp.StatusCode, meBody)
	}
	if !strings.Contains(meBody, `"auth_kind":"plugin"`) || !strings.Contains(meBody, previewMailA) || !strings.Contains(meBody, deviceID) {
		t.Errorf("me body = %s, want auth_kind plugin, the approving Account (%s), and device_id %s", meBody, previewMailA, deviceID)
	}
	if strings.Contains(meBody, issued.AccessToken) {
		t.Errorf("GET /api/me echoed the bearer credential itself: %s", meBody)
	}

	// A cookie-authenticated, Browser-only route (GET /api/sessions) refuses
	// the identical bearer: it is a Plugin identity, never a substitute
	// Browser session.
	sessionsReq, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/sessions", nil)
	if err != nil {
		t.Fatal(err)
	}
	sessionsReq.Header.Set("Authorization", "Bearer "+issued.AccessToken)
	sessionsResp, err := plugin.Do(sessionsReq)
	if err != nil {
		t.Fatalf("GET /api/sessions: %v", err)
	}
	sessionsBody := readAndClose(t, sessionsResp)
	if sessionsResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/sessions with a Plugin bearer = %d, want 401: %s", sessionsResp.StatusCode, sessionsBody)
	}
}

// TestWebPluginTokenExchangeRejectsWrongVerifierRedirectAndCookies walks the
// refusals that must not consume the code: each one is answered, and the same
// code then exchanges successfully.
func TestWebPluginTokenExchangeRejectsWrongVerifierRedirectAndCookies(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	cb := startLoopbackCallback(t)
	code := pluginAuthorizationCode(t, proc, cb, previewMailA)
	plugin := independentWebClient(t)

	t.Run("wrong verifier", func(t *testing.T) {
		status, body, _ := exchangeToken(t, plugin, proc.BaseURL,
			tokenForm(code, cb.RedirectURI, strings.Repeat("z", len(tokenTestVerifier))))
		assertInvalidGrant(t, status, body)
	})
	t.Run("redirect mismatch", func(t *testing.T) {
		// A different loopback port is the realistic mismatch: the dynamic-port
		// allowance applies when the authorization request is ACCEPTED, never
		// here, where the port is part of the code's binding.
		other := startLoopbackCallback(t)
		status, body, _ := exchangeToken(t, plugin, proc.BaseURL, tokenForm(code, other.RedirectURI, tokenTestVerifier))
		assertInvalidGrant(t, status, body)
	})
	t.Run("browser cookie", func(t *testing.T) {
		// A client that HAS a session: the exchange must refuse it outright
		// rather than quietly ignoring the cookie and using the code anyway.
		browser := independentWebClient(t)
		resp := e2eLoginClient(t, browser, proc.BaseURL, previewMailA, loginFixturePassword)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
		}
		readAndClose(t, resp)
		status, body, _ := exchangeToken(t, browser, proc.BaseURL, tokenForm(code, cb.RedirectURI, tokenTestVerifier))
		if status != http.StatusBadRequest {
			t.Fatalf("cookie-bearing exchange = %d: %s", status, body)
		}
		var got oauthErrorResponse
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if got.Error != "invalid_request" {
			t.Errorf("error = %q, want invalid_request", got.Error)
		}
	})

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var sessions int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("plugin_sessions after refusals = %d, %v, want none", sessions, err)
	}
	status, body, _ := exchangeToken(t, plugin, proc.BaseURL, tokenForm(code, cb.RedirectURI, tokenTestVerifier))
	if status != http.StatusOK {
		t.Fatalf("correct exchange after every refusal = %d, want the code untouched: %s", status, body)
	}
}

// TestWebPluginTokenMiddlewareDenialsUseOAuthErrors proves the compiled HTTPS
// server preserves the token endpoint's OAuth wire contract even when its
// outer middleware rejects the request before handleTokenExchange runs.
// The Basic and Bearer cases additionally pin RFC 6749 §5.2's matching
// challenge at the process boundary.
func TestWebPluginTokenMiddlewareDenialsUseOAuthErrors(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	for _, tc := range []struct {
		name          string
		mutate        func(*http.Request)
		wantStatus    int
		wantError     string
		wantChallenge string
	}{
		{
			name: "cookie and authorization header conflict",
			mutate: func(req *http.Request) {
				req.Header.Set("Cookie", "__Host-flip_session=browser-session")
				req.Header.Set("Authorization", "Bearer plugin-credential")
			},
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid_request",
		},
		{
			name: "canonical origin mismatch",
			mutate: func(req *http.Request) {
				req.Host = "attacker.example.com"
			},
			wantStatus: http.StatusBadRequest,
			wantError:  "invalid_request",
		},
		{
			name: "bearer client authentication",
			mutate: func(req *http.Request) {
				req.Header.Set("Authorization", "Bearer plugin-credential")
			},
			wantStatus:    http.StatusUnauthorized,
			wantError:     "invalid_client",
			wantChallenge: "Bearer",
		},
		{
			name: "basic client authentication",
			mutate: func(req *http.Request) {
				req.Header.Set("Authorization", "Basic ZmxpcC1ydW5lbGl0ZTpzZWNyZXQ=")
			},
			wantStatus:    http.StatusUnauthorized,
			wantError:     "invalid_client",
			wantChallenge: `Basic realm="flip"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/token", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			tc.mutate(req)
			resp, err := independentWebClient(t).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			header, body := resp.Header.Clone(), readAndClose(t, resp)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", resp.StatusCode, tc.wantStatus, body)
			}
			var got oauthErrorResponse
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			if got.Error != tc.wantError {
				t.Errorf("OAuth error = %q, want %q: %s", got.Error, tc.wantError, body)
			}
			if got := header.Get("WWW-Authenticate"); got != tc.wantChallenge {
				t.Errorf("WWW-Authenticate = %q, want %q", got, tc.wantChallenge)
			}
			if got := header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if got := header.Get("Pragma"); got != "no-cache" {
				t.Errorf("Pragma = %q, want no-cache", got)
			}
		})
	}
}

// TestWebPluginTokenExchangeHonorsTheExactCodeDeadlineAcrossARestart pins the
// two-minute code lifetime at its exact boundary, against a server process
// restarted under a controlled clock: a code whose deadline equals now is
// refused, and one a single millisecond later still exchanges.
func TestWebPluginTokenExchangeHonorsTheExactCodeDeadlineAcrossARestart(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	// The harness's default clock is frozen at FLIP_NOW=0, so both codes are
	// approved with code_expires_at_ms = 120000 (the fixed two minutes).
	proc := w.StartWeb(t, nil)
	atDeadline := startLoopbackCallback(t)
	justBefore := startLoopbackCallback(t)
	expiredCode := pluginAuthorizationCode(t, proc, atDeadline, previewMailA)
	liveCode := pluginAuthorizationCode(t, proc, justBefore, previewMailB)

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var deadline int64
	if err := db.QueryRow(`SELECT DISTINCT code_expires_at_ms FROM plugin_authorizations WHERE status = 'approved'`).Scan(&deadline); err != nil {
		t.Fatalf("read the shared code deadline: %v", err)
	}
	if deadline != 120_000 {
		t.Fatalf("code deadline = %d, want the fixed two minutes from a frozen zero clock", deadline)
	}
	if _, err := db.Exec(`UPDATE plugin_authorizations SET code_expires_at_ms = ?
		WHERE status = 'approved' AND redirect_uri = ?`, deadline+1, justBefore.RedirectURI); err != nil {
		t.Fatal(err)
	}

	proc.Stop()
	// Exactly at the first code's deadline: code_expires_at_ms > now is false
	// for it and true, by one millisecond, for the other.
	proc = w.StartWeb(t, map[string]string{"FLIP_NOW": "120"})
	plugin := independentWebClient(t)

	status, body, _ := exchangeToken(t, plugin, proc.BaseURL, tokenForm(expiredCode, atDeadline.RedirectURI, tokenTestVerifier))
	assertInvalidGrant(t, status, body)
	status, body, _ = exchangeToken(t, plugin, proc.BaseURL, tokenForm(liveCode, justBefore.RedirectURI, tokenTestVerifier))
	if status != http.StatusOK {
		t.Fatalf("exchange one millisecond before the deadline = %d, want 200: %s", status, body)
	}
	var sessions int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("plugin_sessions = %d, %v, want only the live code's family", sessions, err)
	}
	var owner string
	if err := db.QueryRow(`SELECT user_id FROM plugin_sessions`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != previewOwnerB {
		t.Errorf("session owner = %q, want the Account that approved the live code", owner)
	}
}

func assertInvalidGrant(t *testing.T, status int, body string) {
	t.Helper()
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", status, body)
	}
	var got oauthErrorResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode OAuth error %q: %v", body, err)
	}
	if got.Error != "invalid_grant" {
		t.Errorf("error = %q, want invalid_grant", got.Error)
	}
	if got.ErrorDescription != "The authorization grant is invalid, expired, or already used." {
		t.Errorf("error_description = %q, want the one sanitized sentence every grant failure shares", got.ErrorDescription)
	}
}

// assertJournalHasNoPlaintext sweeps every column of every table for each
// secret, the process-level form of internal/journal's own
// TestPKCEJournalContainsOnlyCredentialDigests: an authorization code, an
// access token, and a PKCE verifier must exist on disk only as a digest, or
// not at all. quote() renders every storage class -- including a BLOB such as
// a session's serialized data -- as inspectable text.
func assertJournalHasNoPlaintext(t *testing.T, db *sql.DB, secrets ...string) {
	t.Helper()
	// A sweep that inspected nothing would pass for the wrong reason, so the
	// scan counts what it actually read and fails if it read nothing.
	scanned := 0
	for _, table := range journalTableNames(t, db) {
		for _, column := range journalColumnNames(t, db, table) {
			scanned++
			values, err := db.Query(`SELECT quote("` + column + `") FROM "` + table + `"`)
			if err != nil {
				t.Fatalf("scan %s.%s: %v", table, column, err)
			}
			for values.Next() {
				var stored sql.NullString
				if err := values.Scan(&stored); err != nil {
					t.Fatal(err)
				}
				for _, secret := range secrets {
					if secret != "" && strings.Contains(stored.String, secret) {
						t.Errorf("plaintext credential found in %s.%s", table, column)
					}
				}
			}
			if err := values.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if scanned == 0 {
		t.Fatal("the plaintext sweep inspected no columns at all")
	}
}

func journalTableNames(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return scanStrings(t, db, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
}

func journalColumnNames(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	return scanStrings(t, db, `SELECT name FROM pragma_table_info(?)`, table)
}

func scanStrings(t *testing.T, db *sql.DB, query string, args ...any) []string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		out = append(out, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
