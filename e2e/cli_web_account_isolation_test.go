package e2e

// Issue #194: the cross-cutting proof that two Accounts stay apart and that
// nothing secret reaches the browser, against the compiled `flip web` over
// real HTTPS -- and the producer of
// web/tests/fixtures/isolation-responses.json, which web/tests/isolation.pw.js
// and web/tests/accessibility.pw.js import instead of hand-written literals
// (page_fixtures_test.go). Regenerate the file with
//
//	cd e2e && go test . -run TestWebAccountIsolation -update
//
// Accounts A and B differ in every personal view: profile, Personal
// preferences, Offers and Flips, a Recommendation, a Quote, sessions and a
// Linked device. A third, pending Account records what a pending Browser can
// still read. The browser suite switches between them; this test pins what
// only the server can show (issue #194: "where a check is about real
// cookies, redirects or headers, assert it at the Go e2e level"):
//   - every cookie the server sets is HttpOnly, Secure and SameSite=Lax, so
//     no session or CSRF value is visible to a script;
//   - every personal read is Cache-Control: no-store and names only its own
//     Account; the other Account's Offer, Suggestion, session and device are
//     the same 404 as an id that never existed;
//   - every page shell is the same bytes for A, B and nobody, carries no
//     Account data, and asks for no referrer;
//   - a pending Account is refused every verified read with 403
//     email_verification_required, so a client that fell back to one would be
//     denied (the browser suite proves it never asks);
//   - a logged-out session cookie is dead: replaying it is a 401.
//
// Ids and every time the sessions and devices carry vary between runs, so
// they are recorded as fixed stand-ins (stabilizeAccountBody); FLIP_NOW
// freezes everything else.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	isolationUserA     = "19419419-4194-4194-8194-00000000019a"
	isolationEmailA    = "alpha-194@example.com"
	isolationNameA     = "Alpha Operator"
	isolationDeviceA   = "Alpha RuneLite"
	isolationUserB     = "19419419-4194-4194-8194-00000000019b"
	isolationEmailB    = "bravo-194@example.com"
	isolationNameB     = "Bravo Operator"
	isolationDeviceB   = "Bravo RuneLite"
	isolationUserP     = "19419419-4194-4194-8194-00000000019c"
	isolationEmailP    = "pending-194@example.com"
	isolationNameP     = "Pending Operator"
	isolationBodyA     = `{"active_offers":[],"gold":10000000,"slots":8,"horizon_minutes":240}`
	isolationBodyB     = `{"active_offers":[],"gold":2500000,"slots":3,"horizon_minutes":480}`
	isolationQuoteA    = "active_offers=[]&horizon=240&gold=10000000&slots=8"
	isolationQuoteB    = "active_offers=[]&horizon=480&gold=2500000&slots=3"
	isolationQuoteItem = recEarth
)

// isolationPages are every page shell a signed-in Browser can load.
var isolationPages = []string{"/", "/history", "/settings", "/account", "/account/identity", "/account/profile",
	"/account/password", "/account/email", "/account/sessions", "/account/devices"}

func TestWebAccountIsolation(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	def := 240
	w.WriteConfig(t, harness.Config{TradeHorizonMinutes: []int{240, 480}, DefaultTradeHorizonMinutes: &def})
	for _, account := range []struct{ id, email, name, status string }{
		{isolationUserA, isolationEmailA, isolationNameA, "active"},
		{isolationUserB, isolationEmailB, isolationNameB, "active"},
		{isolationUserP, isolationEmailP, isolationNameP, "pending"},
	} {
		w.SeedUsers(t, []harness.User{{UserID: account.id, Email: account.email, DisplayName: account.name,
			Status: account.status, Role: "user", CreatedAtMs: 1_700_000_000_000, UpdatedAtMs: 1_700_000_000_000}})
		w.SeedPasswordCredential(t, account.id, loginFixtureHash, 1_700_000_000_000)
		w.SeedCharacter(t, account.id)
	}
	w.SeedPreferences(t, []harness.Preferences{
		{UserID: isolationUserA, Version: 3, DefaultHorizonMinutes: 240, Members: true, BlacklistIDsJSON: `[4151]`,
			MinProfitPerSlot: 1000, MinNetMargin: 0.01, DisplayJSON: `{"theme":"dark","timezone":"UTC"}`,
			NotificationsJSON: `{"fills":true,"sound":false}`, UpdatedAtMs: 1_700_000_000_000},
		{UserID: isolationUserB, Version: 7, DefaultHorizonMinutes: 480, Members: false, BlacklistIDsJSON: `[561]`,
			MinProfitPerSlot: 25000, MinNetMargin: 0.05, DisplayJSON: `{"theme":"light","timezone":"Asia/Tokyo"}`,
			NotificationsJSON: `{"fills":false,"sound":true}`, UpdatedAtMs: 1_700_000_000_000},
		{UserID: isolationUserP, Version: 1, DefaultHorizonMinutes: 240, Members: true, BlacklistIDsJSON: `[]`,
			DisplayJSON: `{"theme":"system","timezone":"UTC"}`, NotificationsJSON: `{"fills":true,"sound":false}`,
			UpdatedAtMs: 1_700_000_000_000},
	})
	// Each Account flipped one item of its own, both since departed their
	// Slot, so each has a Flip, a cashflow day and a Top Earner nobody else
	// has.
	day := recScoreMs - 5*60*60*1000
	offer := func(owner, uuid string, item int, name string, buy bool, price, qty int64) harness.GEOffer {
		state := "SOLD"
		if buy {
			state = "BOUGHT"
		}
		return harness.GEOffer{Owner: owner, UUID: uuid, ItemID: item, ItemName: name, IsBuy: buy, Price: price,
			QtyFilled: qty, QtyTotal: qty, State: state, Slot: intPtr(0), PostedAtMs: &day, CompletedAtMs: &day, ImportedAtMs: day}
	}
	w.SeedOffers(t, []harness.GEOffer{
		offer(isolationUserA, "alpha-water-buy", recWater, "Water rune", true, 4, 1_000),
		offer(isolationUserA, "alpha-water-sell", recWater, "Water rune", false, 6, 1_000),
		offer(isolationUserB, "bravo-blood-buy", 565, "Blood rune", true, 300, 20),
		offer(isolationUserB, "bravo-blood-sell", 565, "Blood rune", false, 340, 20),
	})
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms = 1700000000000 WHERE user_id IN (?, ?)`, isolationUserA, isolationUserB); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE ge_offers SET departed = 1`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	smtp := harness.StartMailServer(t, w.Dir)
	env := smtp.MailEnv(mailOrigin)
	env["FLIP_API_BASE"] = harness.NewFakeWiki(t, "testdata/wiki").BaseURL()
	env["FLIP_NOW"] = strconv.FormatFloat(marketFixtureNow, 'f', -1, 64)
	proc := w.StartWeb(t, env)
	live := newPageFixtures("isolation-responses.json", map[string]string{"csrf_token": "fixture-csrf-token"})

	const data = "application/json"
	const html = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	ids := map[string]string{}
	// call sends one request as client, with a fresh CSRF token for a
	// mutation, and checks every personal answer is never stored.
	call := func(client *http.Client, method, path string, body any) (int, string) {
		t.Helper()
		for _, prefix := range []string{"/api/offers", "/api/flips", "/api/timeseries", "/api/top-items", "/api/overrides/", "/api/quote/"} {
			if strings.HasPrefix(path, prefix) {
				path = ownCharacterPath(t, client, strings.TrimPrefix(path, "/api"))
				break
			}
		}
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		csrf := ""
		if method != http.MethodGet {
			csrf = e2eCSRFToken(t, client, proc.BaseURL)
		}
		status, header, got := sessionShellRequest(t, client, method, proc.BaseURL+path, data, csrf, raw)
		if header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s %s Cache-Control = %q, want no-store", method, path, header.Get("Cache-Control"))
		}
		return status, got
	}
	step := func(name string, client *http.Client, method, path string, body any, want int) string {
		t.Helper()
		status, got := call(client, method, path, body)
		if status != want {
			t.Fatalf("%s: %s %s = %d %s, want %d", name, method, path, status, got, want)
		}
		if name != "" {
			recorded := got
			if strings.HasPrefix(name, "sessions") || strings.HasPrefix(name, "devices") {
				recorded = stabilizeAccountBody(t, got, ids)
			}
			live.record(t, name, status, recorded)
		}
		return got
	}
	// login signs client in as email, records the answer, and checks every
	// cookie the server set on the way is out of a script's reach.
	login := func(name string, client *http.Client, email string) {
		t.Helper()
		token := e2eCSRFToken(t, client, proc.BaseURL)
		raw, _ := json.Marshal(map[string]string{"email": email, "password": loginFixturePassword})
		req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/login", strings.NewReader(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", data)
		req.Header.Set("X-CSRF-Token", token)
		req.Header.Set("Referer", proc.BaseURL+"/login")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		noteLoginOwner(client, resp)
		got := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d %s", email, resp.StatusCode, got)
		}
		requireScriptInvisibleCookies(t, "POST /api/auth/login", resp)
		live.record(t, name, resp.StatusCode, got)
	}

	// -- cookies: none of them can be read by a script ---------------------
	resp, err := independentWebClient(t).Get(proc.BaseURL + "/api/auth/csrf")
	if err != nil {
		t.Fatal(err)
	}
	live.record(t, "csrf", resp.StatusCode, readAndClose(t, resp))
	requireScriptInvisibleCookies(t, "GET /api/auth/csrf", resp)

	alpha, bravo, pending := followingWebClient(t), followingWebClient(t), independentWebClient(t)
	login("login_a", alpha, isolationEmailA)
	login("login_b", bravo, isolationEmailB)
	login("login_pending", pending, isolationEmailP)

	// -- each Account's Linked device and Plugin session --------------------
	issuePluginBearerFrom(t, proc, alpha, pluginBearerRequest{email: isolationEmailA, deviceName: isolationDeviceA})
	issuePluginBearerFrom(t, proc, bravo, pluginBearerRequest{email: isolationEmailB, deviceName: isolationDeviceB})
	for _, account := range []struct {
		client *http.Client
		prefix string
	}{{alpha, "a"}, {bravo, "b"}} {
		_, listed, _ := e2eListSessions(t, account.client, proc.BaseURL)
		for _, s := range listed.Sessions {
			if s.Kind == "plugin" {
				ids[s.ID] = "session-" + account.prefix + "-plugin"
				ids[*s.DeviceID] = "device-" + account.prefix
			} else if s.Current {
				ids[s.ID] = "session-" + account.prefix + "-browser"
			}
		}
	}
	if len(ids) != 6 {
		t.Fatalf("stand-ins = %v, want a Browser session, a Plugin session and a device per Account", ids)
	}
	_, listed, _ := e2eListSessions(t, pending, proc.BaseURL)
	for _, s := range listed.Sessions {
		ids[s.ID] = "session-pending-browser"
	}

	// -- every personal view, per Account ----------------------------------
	reads := map[string]string{
		"me": "/api/me", "preferences": "/api/preferences", "offers": "/api/offers", "flips": "/api/flips",
		"timeseries": "/api/timeseries?tz=America/New_York", "top_items": "/api/top-items", "sessions": "/api/sessions", "devices": "/api/devices",
	}
	own := map[string]map[string]string{}
	for _, account := range []struct {
		client *http.Client
		suffix string
	}{{alpha, "_a"}, {bravo, "_b"}} {
		own[account.suffix] = map[string]string{}
		for name, path := range reads {
			own[account.suffix][name] = step(name+account.suffix, account.client, http.MethodGet, path, nil, http.StatusOK)
		}
	}

	// The first run waits for the scheduler's first Snapshot; a 503 saves
	// nothing, so A's run is still the first Recommendation.
	var status int
	var raw string
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if status, raw = postRecommendations(t, alpha, proc.BaseURL, isolationBodyA); status != http.StatusServiceUnavailable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no Market Snapshot was published: %s", raw)
		}
	}
	runA := decodeRecommendation(t, status, raw)
	live.record(t, "recommendation_a", status, raw)
	status, rawB := postRecommendations(t, bravo, proc.BaseURL, isolationBodyB)
	runB := decodeRecommendation(t, status, rawB)
	live.record(t, "recommendation_b", status, rawB)
	if runA.UserID != isolationUserA || runB.UserID != isolationUserB || len(runA.Items) == 0 || len(runB.Items) == 0 {
		t.Fatalf("runs = %s / %s, want a nonempty run owned by each Account", raw, rawB)
	}
	own["_a"]["recommendation"], own["_b"]["recommendation"] = raw, rawB
	for _, q := range []struct {
		client        *http.Client
		name, query   string
		accountSuffix string
	}{{alpha, "quote_a", isolationQuoteA, "_a"}, {bravo, "quote_b", isolationQuoteB, "_b"}} {
		status, body, _ := getQuoteAs(t, q.client, proc.BaseURL, isolationQuoteItem, q.query)
		if status != http.StatusOK {
			t.Fatalf("%s = %d %s", q.name, status, body)
		}
		live.record(t, q.name, status, body)
		own[q.accountSuffix]["quote"] = body
	}

	// Each Account's answers name it and never the other.
	marks := map[string][]string{
		"_a": {isolationUserA, isolationEmailA, isolationNameA, isolationDeviceA, "alpha-water", "Water rune"},
		"_b": {isolationUserB, isolationEmailB, isolationNameB, isolationDeviceB, "bravo-blood", "Blood rune"},
	}
	for suffix, other := range map[string]string{"_a": "_b", "_b": "_a"} {
		for name, body := range own[suffix] {
			for _, mark := range marks[other] {
				if name == "recommendation" || name == "quote" {
					// Market Suggestions may name any item; only the
					// Account's own identifiers must stay out.
					if mark == "Water rune" || mark == "Blood rune" {
						continue
					}
				}
				if strings.Contains(body, mark) {
					t.Errorf("%s%s carries the other Account's %q: %s", name, suffix, mark, body)
				}
			}
		}
	}

	// -- the other Account's things are the same 404 as nothing -------------
	foreign := func(client *http.Client, method, path string, body any) {
		t.Helper()
		status, got := call(client, method, path, body)
		if status != http.StatusNotFound {
			t.Errorf("%s %s across Accounts = %d %s, want 404", method, path, status, got)
		}
	}
	realID := func(stand string) string {
		for real, s := range ids {
			if s == stand {
				return real
			}
		}
		t.Fatalf("no id for %s", stand)
		return ""
	}
	foreign(bravo, http.MethodPut, "/api/overrides/alpha-water-sell", map[string]any{"override": "not_flip"})
	foreign(bravo, http.MethodDelete, "/api/sessions/"+realID("session-a-plugin"), nil)
	foreign(bravo, http.MethodDelete, "/api/sessions/"+realID("session-a-browser"), nil)
	foreign(bravo, http.MethodDelete, "/api/devices/"+realID("device-a"), nil)
	foreign(alpha, http.MethodDelete, "/api/devices/"+realID("device-b"), nil)
	decision := decisionPayload("isolation-foreign", runA.RecommendationID, runA.Items[0], "accept")
	if status, body, _ := (recommendationsCall{client: bravo, baseURL: proc.BaseURL, path: ownCharacterPath(t, bravo, "/decisions"), body: decision}).send(t); status != http.StatusNotFound {
		t.Errorf("B deciding A's Suggestion = %d %s, want 404", status, body)
	}
	status, body := call(alpha, http.MethodGet, "/api/offers", nil)
	if status != http.StatusOK || body != own["_a"]["offers"] {
		t.Errorf("A's Offers after B's attempts = %d %s, want them unchanged", status, body)
	}

	// -- page shells: the same data-free bytes for everyone -----------------
	anonymous := independentWebClient(t)
	_, _, shell := sessionShellRequest(t, anonymous, http.MethodGet, proc.BaseURL+"/login", html, "", nil)
	// The policy precedes every subresource the shell loads, so not even the
	// first script, stylesheet or icon request carries a referrer.
	policy := strings.Index(shell, `<meta name="referrer" content="no-referrer"`)
	if policy < 0 {
		t.Errorf("the page shell does not ask for no referrer: %s", shell)
	}
	for _, tag := range []string{"<script", "<link"} {
		if at := strings.Index(shell, tag); at >= 0 && at < policy {
			t.Errorf("the page shell loads %s before its referrer policy: %s", tag, shell)
		}
	}
	for _, path := range isolationPages {
		for _, who := range []struct {
			name   string
			client *http.Client
		}{{"A", alpha}, {"B", bravo}} {
			status, _, got := sessionShellRequest(t, who.client, http.MethodGet, proc.BaseURL+path, html, "", nil)
			if status != http.StatusOK || got != shell {
				t.Errorf("%s's shell for %s = %d, want the same bytes as the anonymous sign-in shell", who.name, path, status)
			}
		}
	}
	for _, mark := range append(append([]string{}, marks["_a"]...), marks["_b"]...) {
		if strings.Contains(shell, mark) {
			t.Errorf("the page shell carries %q", mark)
		}
	}

	// -- a pending Account: what it reads, and every verified read refused ---
	step("me_pending", pending, http.MethodGet, "/api/me", nil, http.StatusOK)
	step("sessions_pending", pending, http.MethodGet, "/api/sessions", nil, http.StatusOK)
	step("devices_pending", pending, http.MethodGet, "/api/devices", nil, http.StatusOK)
	for _, path := range []string{"/api/preferences", "/api/offers", "/api/flips", "/api/timeseries", "/api/top-items",
		fmt.Sprintf("/api/quote/%d?%s", isolationQuoteItem, isolationQuoteA), "/api/auth/authorize/preview?request_id=x"} {
		status, got := call(pending, http.MethodGet, path, nil)
		if status != http.StatusForbidden || !strings.Contains(got, `"code":"email_verification_required"`) {
			t.Errorf("pending GET %s = %d %s, want 403 email_verification_required", path, status, got)
		}
		if path == "/api/preferences" {
			live.record(t, "denied_pending", status, got)
		}
	}
	if status, got := postRecommendations(t, pending, proc.BaseURL, isolationBodyA); status != http.StatusForbidden {
		t.Errorf("pending POST /api/recommendations = %d %s, want 403", status, got)
	}
	step("profile_pending", pending, http.MethodPut, "/api/me/profile", map[string]string{"display_name": "Pending Renamed"}, http.StatusOK)
	step("resend_pending", anonymous, http.MethodPost, "/api/auth/email/verification", map[string]string{"email": isolationEmailP}, http.StatusAccepted)
	step("email_pending", pending, http.MethodPost, "/api/me/email",
		map[string]string{"new_email": "pending-194-new@example.com", "current_password": loginFixturePassword}, http.StatusAccepted)
	smtp.WaitForMessages(2)
	step("password_pending", pending, http.MethodPut, "/api/me/password",
		map[string]string{"current_password": loginFixturePassword, "new_password": "a different long password 194"}, http.StatusNoContent)
	step("", pending, http.MethodGet, "/api/me", nil, http.StatusUnauthorized)

	// -- logout ends the session for good -----------------------------------
	session := ""
	for _, c := range alpha.Jar.Cookies(mustParseURL(t, proc.BaseURL)) {
		if c.Name == "__Host-flip_session" {
			session = c.Value
		}
	}
	if session == "" {
		t.Fatal("A has no session cookie")
	}
	step("logout", alpha, http.MethodPost, "/api/auth/logout", nil, http.StatusNoContent)
	replay := independentWebClient(t)
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "__Host-flip_session", Value: session})
	resp, err = replay.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a logged-out session cookie = %d %s, want 401", resp.StatusCode, got)
	} else {
		live.record(t, "me_anonymous", resp.StatusCode, got)
	}
	live.require(t)
}

// requireScriptInvisibleCookies fails for any cookie resp sets that a page
// script could read or that could leave HTTPS or the site.
func requireScriptInvisibleCookies(t *testing.T, what string, resp *http.Response) {
	t.Helper()
	for _, c := range resp.Cookies() {
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || !strings.HasPrefix(c.Name, "__Host-") {
			t.Errorf("%s sets cookie %s HttpOnly=%v Secure=%v SameSite=%v, want an HttpOnly, Secure, Lax __Host- cookie",
				what, c.Name, c.HttpOnly, c.Secure, c.SameSite)
		}
	}
}
