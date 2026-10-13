package e2e

// Issue #74: PUT /api/me/profile driven end to end against the compiled
// `flip web` binary over real HTTPS. internal/tradelog/web/profile_api_test.go
// already covers the handler's own logic against the raw, policy-free
// Handler(); what only a compiled-process test can pin is the real JSON
// encoder's exact wire shape, real CSRF/session plumbing, persistence
// across a process restart, and that neither a live second session nor a
// live Account action is disturbed by the update.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	profileUserA  = "e2000000-0000-4000-8000-0000000000a1"
	profileUserB  = "e2000000-0000-4000-8000-0000000000b2"
	profileEmailA = "profile-a@example.com"
	profileEmailB = "profile-b@example.com"
)

// wantUserKeys is api.md's User type, exactly. A new field, a dropped
// field, or a renamed one all fail the exact-shape assertions below.
var wantUserKeys = []string{"display_name", "email", "email_verified", "role", "status", "user_id"}

func seedProfileWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, profileUserA, profileEmailA, "active", true)
	seedLoginFixture(t, w, profileUserB, profileEmailB, "active", true)
	return w
}

func profileUpdateBody(displayName string) []byte {
	b, _ := json.Marshal(map[string]string{"display_name": displayName})
	return b
}

func e2eDecodeUser(t *testing.T, raw string) map[string]any {
	t.Helper()
	var body struct {
		User map[string]any `json:"user"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode profile response: %v: %s", err, raw)
	}
	return body.User
}

// TestWebProfileUpdateBoundariesShapeAndIsolation covers the read/write
// core: boundary and invalid display_name values, the exact response wire
// shape, and that one Account's update never reaches the other's row.
func TestWebProfileUpdateBoundariesShapeAndIsolation(t *testing.T) {
	t.Parallel()
	w := seedProfileWorkdir(t)
	proc := w.StartWeb(t, nil)

	clientA, clientB := independentWebClient(t), independentWebClient(t)
	for _, fixture := range []struct {
		client *http.Client
		email  string
	}{{clientA, profileEmailA}, {clientB, profileEmailB}} {
		resp := e2eLoginClient(t, fixture.client, proc.BaseURL, fixture.email, loginFixturePassword)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", fixture.email, resp.StatusCode, body)
		}
	}

	for _, tc := range []struct {
		name        string
		displayName string
		wantStatus  int
	}{
		{"one char accepted", "a", http.StatusOK},
		{"eighty chars accepted", strings.Repeat("a", 80), http.StatusOK},
		{"eighty-one chars rejected", strings.Repeat("a", 81), http.StatusUnprocessableEntity},
		{"empty rejected", "", http.StatusUnprocessableEntity},
		{"whitespace only rejected", "   ", http.StatusUnprocessableEntity},
		{"control character rejected", "bad\x00name", http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := e2ePutJSON(t, clientA, proc.BaseURL, "/api/me/profile", profileUpdateBody(tc.displayName))
			body := readAndClose(t, resp)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", resp.StatusCode, tc.wantStatus, body)
			}
		})
	}

	// Exact response shape, at the real JSON encoder.
	resp := e2ePutJSON(t, clientA, proc.BaseURL, "/api/me/profile", profileUpdateBody("Account A"))
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/me/profile = %d, want 200: %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
	}
	user := e2eDecodeUser(t, body)
	if keys := e2eSortedKeys(user); strings.Join(keys, ",") != strings.Join(wantUserKeys, ",") {
		t.Fatalf("user keys = %v, want exactly %v", keys, wantUserKeys)
	}
	if user["display_name"] != "Account A" || user["email"] != profileEmailA ||
		user["status"] != "active" || user["email_verified"] != true || user["role"] != "user" {
		t.Fatalf("user = %#v, unexpected values after update", user)
	}

	// A's update never reaches B's row.
	_, meRaw := e2eGetJSON(t, clientB, proc.BaseURL, "/api/me")
	var meBody struct {
		User map[string]any `json:"user"`
	}
	if err := json.Unmarshal([]byte(meRaw), &meBody); err != nil {
		t.Fatalf("decode B's /api/me: %v: %s", err, meRaw)
	}
	if meBody.User["display_name"] == "Account A" {
		t.Fatalf("B's display name changed to A's update: %#v", meBody.User)
	}
}

// TestWebProfileUpdateAllowsDuplicateNamesAcrossAccounts pins issue #74's
// "remain non-unique presentation labels rather than identifiers": two
// distinct Accounts choosing the identical display name is not an error.
func TestWebProfileUpdateAllowsDuplicateNamesAcrossAccounts(t *testing.T) {
	t.Parallel()
	w := seedProfileWorkdir(t)
	proc := w.StartWeb(t, nil)

	clientA, clientB := independentWebClient(t), independentWebClient(t)
	for _, fixture := range []struct {
		client *http.Client
		email  string
	}{{clientA, profileEmailA}, {clientB, profileEmailB}} {
		resp := e2eLoginClient(t, fixture.client, proc.BaseURL, fixture.email, loginFixturePassword)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", fixture.email, resp.StatusCode, body)
		}
	}

	for _, client := range []*http.Client{clientA, clientB} {
		resp := e2ePutJSON(t, client, proc.BaseURL, "/api/me/profile", profileUpdateBody("Shared Name"))
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("update to shared name = %d, want 200 (not unique): %s", resp.StatusCode, body)
		}
	}

	for _, client := range []*http.Client{clientA, clientB} {
		_, raw := e2eGetJSON(t, client, proc.BaseURL, "/api/me")
		user := e2eDecodeUser(t, raw)
		if user["display_name"] != "Shared Name" {
			t.Errorf("display_name = %#v, want %q", user["display_name"], "Shared Name")
		}
	}
}

// TestWebProfileUpdateCSRF mirrors cli_web_offers_test.go's override CSRF
// probes: no token, a token minted in an independent cookie jar, and a
// hostile Origin, all refused even against an authenticated, otherwise
// valid request.
func TestWebProfileUpdateCSRF(t *testing.T) {
	t.Parallel()
	w := seedProfileWorkdir(t)
	proc := w.StartWeb(t, nil)

	clientA := independentWebClient(t)
	if resp := e2eLoginClient(t, clientA, proc.BaseURL, profileEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login A = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}

	noToken, err := http.NewRequest(http.MethodPut, proc.BaseURL+"/api/me/profile",
		strings.NewReader(string(profileUpdateBody("No CSRF"))))
	if err != nil {
		t.Fatal(err)
	}
	noToken.Header.Set("Content-Type", "application/json")
	noTokenResp, err := clientA.Do(noToken)
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, noTokenResp); noTokenResp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT without a CSRF token = %d, want 403: %s", noTokenResp.StatusCode, body)
	}

	attacker := independentWebClient(t)
	stolen := e2eCSRFToken(t, attacker, proc.BaseURL)
	crossJar, err := http.NewRequest(http.MethodPut, proc.BaseURL+"/api/me/profile",
		strings.NewReader(string(profileUpdateBody("Cross Jar"))))
	if err != nil {
		t.Fatal(err)
	}
	crossJar.Header.Set("Content-Type", "application/json")
	crossJar.Header.Set("X-CSRF-Token", stolen)
	crossJar.Header.Set("Referer", proc.BaseURL+"/")
	crossResp, err := clientA.Do(crossJar)
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, crossResp); crossResp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT with a token from an independent CSRF cookie jar = %d, want 403: %s", crossResp.StatusCode, body)
	}

	hostile, err := http.NewRequest(http.MethodPut, proc.BaseURL+"/api/me/profile",
		strings.NewReader(string(profileUpdateBody("Hostile Origin"))))
	if err != nil {
		t.Fatal(err)
	}
	hostile.Header.Set("Content-Type", "application/json")
	hostile.Header.Set("X-CSRF-Token", e2eCSRFToken(t, clientA, proc.BaseURL))
	hostile.Header.Set("Origin", "https://attacker.example.net")
	hostileResp, err := clientA.Do(hostile)
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, hostileResp); hostileResp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT from a hostile origin = %d, want 403: %s", hostileResp.StatusCode, body)
	}

	// None of the three refusals changed A's stored name.
	_, raw := e2eGetJSON(t, clientA, proc.BaseURL, "/api/me")
	user := e2eDecodeUser(t, raw)
	if user["display_name"] == "No CSRF" || user["display_name"] == "Cross Jar" || user["display_name"] == "Hostile Origin" {
		t.Errorf("a refused CSRF probe changed the stored display name: %#v", user["display_name"])
	}
}

// TestWebProfileUpdatePersistsAcrossRestart proves the change is durably
// committed, not just echoed by the process that handled it.
func TestWebProfileUpdatePersistsAcrossRestart(t *testing.T) {
	t.Parallel()
	w := seedProfileWorkdir(t)
	proc := w.StartWeb(t, nil)

	clientA := independentWebClient(t)
	if resp := e2eLoginClient(t, clientA, proc.BaseURL, profileEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login A = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	if resp := e2ePutJSON(t, clientA, proc.BaseURL, "/api/me/profile", profileUpdateBody("Durable Name")); resp.StatusCode != http.StatusOK {
		t.Fatalf("update = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}

	proc.Stop()
	proc2 := w.StartWeb(t, nil)
	restarted := independentWebClient(t)
	if resp := e2eLoginClient(t, restarted, proc2.BaseURL, profileEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login after restart = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	_, raw := e2eGetJSON(t, restarted, proc2.BaseURL, "/api/me")
	user := e2eDecodeUser(t, raw)
	if user["display_name"] != "Durable Name" {
		t.Errorf("display_name after restart = %#v, want the persisted %q", user["display_name"], "Durable Name")
	}
}

// TestWebProfileUpdateDoesNotRevokeSessionsOrActions is the absence-of-
// side-effects half of issue #74's acceptance criteria: a profile change
// must not end any OTHER live Browser session for the same Account, and
// must not touch an outstanding Account action (a pending email
// verification or password reset link) either. Both are proven at the
// process boundary -- a second live session's own request, and the
// account_actions row read directly from journal.db -- because neither is
// observable from a single httptest.ResponseRecorder call the way the unit
// suite's session-only check is.
func TestWebProfileUpdateDoesNotRevokeSessionsOrActions(t *testing.T) {
	t.Parallel()
	w := seedProfileWorkdir(t)
	w.SeedAccountActions(t, []harness.AccountAction{{
		ActionID:    "profile-outstanding-action",
		Owner:       profileUserA,
		Purpose:     "reset_password",
		CreatedAtMs: 1_700_000_000_000,
		ExpiresAtMs: 1_800_000_000_000,
	}})
	proc := w.StartWeb(t, nil)

	first, second := independentWebClient(t), independentWebClient(t)
	for _, client := range []*http.Client{first, second} {
		resp := e2eLoginClient(t, client, proc.BaseURL, profileEmailA, loginFixturePassword)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login = %d: %s", resp.StatusCode, body)
		}
	}

	if resp := e2ePutJSON(t, first, proc.BaseURL, "/api/me/profile", profileUpdateBody("Renamed")); resp.StatusCode != http.StatusOK {
		t.Fatalf("first client update = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}

	// The OTHER session is still live and sees the update, not a 401.
	secondResp, secondBody := e2eGetJSON(t, second, proc.BaseURL, "/api/me")
	if secondResp.StatusCode != http.StatusOK {
		t.Fatalf("second client GET /api/me after first's profile update = %d, want 200 (no revocation): %s",
			secondResp.StatusCode, secondBody)
	}
	if user := e2eDecodeUser(t, secondBody); user["display_name"] != "Renamed" {
		t.Errorf("second client sees stale display name %#v", user["display_name"])
	}

	// The outstanding action is untouched: still exactly one row, still
	// unconsumed.
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM account_actions WHERE action_id = ?`,
		"profile-outstanding-action").Scan(&count); err != nil {
		t.Fatalf("count account_actions: %v", err)
	}
	if count != 1 {
		t.Errorf("account_actions rows for the seeded action = %d, want 1 (a profile update must not touch it)", count)
	}
	var consumedAtMs *int64
	if err := db.QueryRow(`SELECT consumed_at_ms FROM account_actions WHERE action_id = ?`,
		"profile-outstanding-action").Scan(&consumedAtMs); err != nil {
		t.Fatalf("read consumed_at_ms: %v", err)
	}
	if consumedAtMs != nil {
		t.Errorf("consumed_at_ms = %v, want NULL (a profile update must not consume outstanding actions)", *consumedAtMs)
	}
}
