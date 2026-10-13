package e2e

// Issue #89: GET /api/auth/authorize, driven end to end against the
// compiled `flip web` binary over real HTTPS. internal/tradelog/web's own
// httptest suite (authorize_api_test.go) already pins the handler's
// validation logic in detail; what only a compiled-process test can prove
// is the rest of the chain -- that a real deployment's canonical-origin and
// forwarded-header guards apply to this route exactly as to every other
// one, that the created request is durable across a process restart, and
// that an anonymous caller and a signed-in Browser caller are treated
// identically because this route never consults a session at all. It is also
// where the endpoint's growth bound is visible as an operator would see it:
// a real client exhausting its per-address budget, and a real journal file
// that does not keep the requests nobody decided.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const authorizeTestChallenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

// authorizeQuery builds a fully valid query string for redirectURI, with
// device/state fixtures unique enough to tell requests apart in the journal.
func authorizeQuery(redirectURI string) string {
	v := url.Values{
		"response_type":         {"code"},
		"client_id":             {"flip-runelite"},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {authorizeTestChallenge},
		"code_challenge_method": {"S256"},
		"state":                 {"e2e-state-value"},
		"device_name":           {"RuneLite e2e"},
	}
	return v.Encode()
}

type authorizeSuccessBody struct {
	RequestID   string `json:"request_id"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
}

func authorizeAt(t *testing.T, client *http.Client, baseURL, query string) (int, string) {
	t.Helper()
	resp, err := client.Get(baseURL + "/api/auth/authorize?" + query)
	if err != nil {
		t.Fatalf("GET /api/auth/authorize: %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

type pendingAuthorizationRow struct {
	ClientID, RedirectURI, State, DeviceName, Status string
	UserID, DeviceID                                 *string
	CreatedAtMs, RequestExpiresAtMs                  int64
}

func readPendingAuthorization(t *testing.T, w *harness.Workdir, requestID string) pendingAuthorizationRow {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var row pendingAuthorizationRow
	err := db.QueryRow(`SELECT client_id, redirect_uri, state, device_name, status,
		user_id, device_id, created_at_ms, request_expires_at_ms
		FROM plugin_authorizations WHERE request_id = ?`, requestID).Scan(
		&row.ClientID, &row.RedirectURI, &row.State, &row.DeviceName, &row.Status,
		&row.UserID, &row.DeviceID, &row.CreatedAtMs, &row.RequestExpiresAtMs)
	if err != nil {
		t.Fatalf("read plugin_authorizations row %s: %v", requestID, err)
	}
	return row
}

func countPluginAuthorizations(t *testing.T, w *harness.Workdir) int {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_authorizations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestWebAuthorizeAcceptsIPv4AndIPv6LoopbackAtDynamicPorts covers the
// acceptance criteria's "IPv4/IPv6 redirects" and "dynamic ports": every
// numeric loopback redirect_uri, whatever ephemeral port the Plugin's local
// listener happened to bind, is accepted and persisted byte for byte as one
// unowned, pending request.
func TestWebAuthorizeAcceptsIPv4AndIPv6LoopbackAtDynamicPorts(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc := w.StartWeb(t, nil)

	for _, redirect := range []string{
		"http://127.0.0.1:1/callback",
		"http://127.0.0.1:49152/callback",
		"http://127.0.0.1:65535/callback",
		"http://[::1]:2/callback",
		"http://[::1]:54321/callback",
	} {
		t.Run(redirect, func(t *testing.T) {
			status, body := authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery(redirect))
			if status != http.StatusOK {
				t.Fatalf("redirect_uri=%s => %d, want 200: %s", redirect, status, body)
			}
			var got authorizeSuccessBody
			if err := json.Unmarshal([]byte(body), &got); err != nil || got.RequestID == "" {
				t.Fatalf("decode 200 body: %v: %s", err, body)
			}
			row := readPendingAuthorization(t, w, got.RequestID)
			if row.RedirectURI != redirect {
				t.Errorf("stored redirect_uri = %q, want %q", row.RedirectURI, redirect)
			}
			if row.Status != "pending" || row.UserID != nil || row.DeviceID != nil {
				t.Errorf("row = %+v, want an unowned pending request", row)
			}
		})
	}
}

// TestWebAuthorizeExpiryIsExactlyThirtyMinutes pins the 30-minute request
// TTL at the compiled server, under the harness's frozen FLIP_NOW=0 clock
// (StartWeb's default, harness/cli.go), so created_at_ms is a known value
// rather than real wall-clock time.
func TestWebAuthorizeExpiryIsExactlyThirtyMinutes(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc := w.StartWeb(t, nil)

	status, body := authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:49152/callback"))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var got authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode 200 body: %v: %s", err, body)
	}
	row := readPendingAuthorization(t, w, got.RequestID)
	if row.CreatedAtMs != 0 {
		t.Errorf("created_at_ms = %d, want 0 under the frozen harness clock", row.CreatedAtMs)
	}
	const thirtyMinutesMs = int64(30 * 60 * 1000)
	if row.RequestExpiresAtMs != thirtyMinutesMs {
		t.Errorf("request_expires_at_ms = %d, want %d", row.RequestExpiresAtMs, thirtyMinutesMs)
	}
	if got.ExpiresAtMs != thirtyMinutesMs {
		t.Errorf("response expires_at_ms = %d, want %d", got.ExpiresAtMs, thirtyMinutesMs)
	}
}

// TestWebAuthorizeRejectsMalformedRequestsAndPersistsNothing samples the
// malformed-request space this route must refuse: a non-loopback redirect
// host, a non-S256 challenge method, and a wrong fixed client id. The full
// combinatorial validation surface is internal/tradelog/web's own unit
// suite; this pins that the compiled process answers the same way and
// writes no row for any of them.
func TestWebAuthorizeRejectsMalformedRequestsAndPersistsNothing(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc := w.StartWeb(t, nil)

	base := url.Values{
		"response_type":         {"code"},
		"client_id":             {"flip-runelite"},
		"redirect_uri":          {"http://127.0.0.1:49152/callback"},
		"code_challenge":        {authorizeTestChallenge},
		"code_challenge_method": {"S256"},
		"state":                 {"e2e-state-value"},
		"device_name":           {"RuneLite e2e"},
	}
	for name, mutate := range map[string]func(url.Values){
		"remote redirect host": func(v url.Values) { v.Set("redirect_uri", "http://93.184.216.34:8080/callback") },
		"wrong callback path":  func(v url.Values) { v.Set("redirect_uri", "http://127.0.0.1:8080/other") },
		"non-S256 method":      func(v url.Values) { v.Set("code_challenge_method", "plain") },
		"wrong client id":      func(v url.Values) { v.Set("client_id", "other-client") },
		"missing state":        func(v url.Values) { v.Del("state") },
	} {
		t.Run(name, func(t *testing.T) {
			v := url.Values{}
			for k, vals := range base {
				v[k] = append([]string(nil), vals...)
			}
			mutate(v)
			status, body := authorizeAt(t, proc.Client, proc.BaseURL, v.Encode())
			if status != http.StatusUnprocessableEntity {
				t.Fatalf("%s => %d, want 422: %s", name, status, body)
			}
			if !contains(body, `"code":"invalid_request"`) {
				t.Errorf("%s body does not carry invalid_request: %s", name, body)
			}
		})
	}
	if n := countPluginAuthorizations(t, w); n != 0 {
		t.Errorf("plugin_authorizations rows = %d, want 0: every case above must be rejected", n)
	}
}

// TestWebAuthorizeIsSubjectToTheSameOriginAndForwardingGuardsAsEveryRoute
// proves the hostile-Host/forwarding-header defense (canonicalOriginMiddleware,
// already pinned generically by TestWebRejectsCanonicalOriginMismatch and
// TestWebHonorsForwardedHeadersOnlyFromATrustedProxy) is not bypassed for
// this new route: a mismatched Host is rejected before validation ever
// looks at the query string, and the reused connection persists nothing.
func TestWebAuthorizeIsSubjectToTheSameOriginAndForwardingGuardsAsEveryRoute(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc := w.StartWeb(t, nil)

	req, err := http.NewRequest(http.MethodGet,
		proc.BaseURL+"/api/auth/authorize?"+authorizeQuery("http://127.0.0.1:49152/callback"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "attacker.example.com"
	resp, err := proc.Client.Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("mismatched Host status = %d, want 400: %s", resp.StatusCode, body)
	}
	if !contains(body, `"code":"origin_mismatch"`) {
		t.Errorf("body does not carry origin_mismatch: %s", body)
	}
	if n := countPluginAuthorizations(t, w); n != 0 {
		t.Errorf("plugin_authorizations rows = %d, want 0: an origin-mismatched request must persist nothing", n)
	}
}

// TestWebAuthorizeBehavesIdenticallyForAnonymousAndSignedInCallers pins the
// acceptance criteria's "anonymous and signed-in entry": this route never
// consults Browser session state, so a caller with no cookie at all and a
// caller with a live, verified session both simply create their own
// unowned pending request, and the signed-in caller's Account is never
// attached to it.
func TestWebAuthorizeBehavesIdenticallyForAnonymousAndSignedInCallers(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	const signedInUser = "42424242-4242-4242-8242-424242424242"
	seedLoginFixture(t, w, signedInUser, "authorize-e2e@example.com", "active", true)
	proc := w.StartWeb(t, nil)

	anonStatus, anonBody := authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:11111/callback"))
	if anonStatus != http.StatusOK {
		t.Fatalf("anonymous entry = %d, want 200: %s", anonStatus, anonBody)
	}

	signedIn := independentWebClient(t)
	if resp := e2eLoginClient(t, signedIn, proc.BaseURL, "authorize-e2e@example.com", loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d, want 200", resp.StatusCode)
	}
	signedInStatus, signedInBody := authorizeAt(t, signedIn, proc.BaseURL, authorizeQuery("http://127.0.0.1:22222/callback"))
	if signedInStatus != http.StatusOK {
		t.Fatalf("signed-in entry = %d, want 200: %s", signedInStatus, signedInBody)
	}

	var anon, signed authorizeSuccessBody
	if err := json.Unmarshal([]byte(anonBody), &anon); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(signedInBody), &signed); err != nil {
		t.Fatal(err)
	}
	if anon.RequestID == signed.RequestID {
		t.Fatal("anonymous and signed-in entries produced the same request_id")
	}
	for _, id := range []string{anon.RequestID, signed.RequestID} {
		row := readPendingAuthorization(t, w, id)
		if row.Status != "pending" || row.UserID != nil {
			t.Errorf("request %s = %+v, want an unowned pending row regardless of the caller's session", id, row)
		}
	}
}

// TestWebAuthorizeRequestsSurviveARestart proves the pending request lives
// in journal.db, not the process: after a restart against the SAME
// journal, the earlier row is still readable and a fresh authorization
// still succeeds.
func TestWebAuthorizeRequestsSurviveARestart(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc := w.StartWeb(t, nil)

	status, body := authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:33333/callback"))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var before authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &before); err != nil {
		t.Fatal(err)
	}

	proc.Stop()
	proc = w.StartWeb(t, nil)

	// The pre-restart row is untouched.
	row := readPendingAuthorization(t, w, before.RequestID)
	if row.Status != "pending" {
		t.Errorf("pre-restart request status = %q after restart, want pending", row.Status)
	}

	status, body = authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:44444/callback"))
	if status != http.StatusOK {
		t.Fatalf("post-restart GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var after authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &after); err != nil {
		t.Fatal(err)
	}
	if after.RequestID == before.RequestID {
		t.Fatal("post-restart request reused the pre-restart request_id")
	}
	if n := countPluginAuthorizations(t, w); n != 2 {
		t.Errorf("plugin_authorizations rows = %d, want 2 (pre- and post-restart)", n)
	}
}

// TestWebAuthorizeRefusesAndPersistsNothingPastItsBudget pins the one thing
// that keeps a credential-free write endpoint from letting an anonymous
// caller choose how large the operator's journal gets. Every request here
// arrives from the same loopback address, which is the key the budget uses,
// so the eleventh is refused and -- the part that matters -- the table stops
// growing at the budget rather than at the number of calls made.
func TestWebAuthorizeRefusesAndPersistsNothingPastItsBudget(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc := w.StartWeb(t, nil)

	// The compiled server's budget is 10 per minute with burst 10
	// (internal/tradelog/web's authorizeStartLimiterConfig). e2e cannot
	// import that constant, so it is spelled here; the unit suite is what
	// pins the two together.
	const burst = 10
	var status int
	var body string
	for i := 0; i < burst+1; i++ {
		status, body = authorizeAt(t, proc.Client, proc.BaseURL,
			authorizeQuery(fmt.Sprintf("http://127.0.0.1:%d/callback", 40000+i)))
		if i < burst && status != http.StatusOK {
			t.Fatalf("request %d = %d, want 200 within the budget: %s", i+1, status, body)
		}
	}
	if status != http.StatusTooManyRequests {
		t.Fatalf("request %d = %d, want 429: %s", burst+1, status, body)
	}
	if !contains(body, `"code":"rate_limited"`) {
		t.Errorf("body does not carry rate_limited: %s", body)
	}
	if n := countPluginAuthorizations(t, w); n != burst {
		t.Errorf("plugin_authorizations rows = %d, want %d: a refused request must persist nothing", n, burst)
	}
}

// TestWebAuthorizeDiscardsExpiredRequestsAcrossARestart is the counterpart to
// TestWebAuthorizeRequestsSurviveARestart: a pending request outlives the
// process, but not its own 30-minute expiry. Restarting under a clock past
// that expiry and asking for one more authorization leaves only the new
// request, so the stored population tracks recent traffic rather than every
// request the deployment has ever served.
func TestWebAuthorizeDiscardsExpiredRequestsAcrossARestart(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc := w.StartWeb(t, nil)

	status, body := authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:33333/callback"))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var expired authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &expired); err != nil {
		t.Fatal(err)
	}
	if row := readPendingAuthorization(t, w, expired.RequestID); row.RequestExpiresAtMs != 30*60*1000 {
		t.Fatalf("request_expires_at_ms = %d, want the 30-minute TTL under FLIP_NOW=0", row.RequestExpiresAtMs)
	}

	// One hour on the frozen clock: well past the request's 30-minute expiry.
	proc.Stop()
	proc = w.StartWeb(t, map[string]string{"FLIP_NOW": "3600"})

	status, body = authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:44444/callback"))
	if status != http.StatusOK {
		t.Fatalf("post-restart GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var fresh authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &fresh); err != nil {
		t.Fatal(err)
	}
	if row := readPendingAuthorization(t, w, fresh.RequestID); row.Status != "pending" {
		t.Errorf("post-restart request status = %q, want pending", row.Status)
	}
	if n := countPluginAuthorizations(t, w); n != 1 {
		t.Errorf("plugin_authorizations rows = %d, want 1: the expired request must be gone, the new one kept", n)
	}
}
