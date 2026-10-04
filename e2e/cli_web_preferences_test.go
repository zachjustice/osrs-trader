package e2e

// Issue #139: GET /api/preferences, driven against the compiled `flip web`
// binary over real HTTPS. Two Accounts hold deliberately different records on
// one shared journal.db, so a read that lost its owner predicate, or served
// the deployment template instead of the stored row, returns a plausibly
// shaped body with the wrong numbers in it.

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	prefsUserA      = "f0000000-0000-4000-8000-0000000139a1"
	prefsUserB      = "f0000000-0000-4000-8000-0000000139b2"
	prefsUserP      = "f0000000-0000-4000-8000-0000000139c3"
	prefsEmailA     = "prefs-a@example.com"
	prefsEmailB     = "prefs-b@example.com"
	prefsEmailP     = "prefs-pending@example.com"
	prefsBodyA      = `{"default_horizon_minutes":240,"members":true,"blacklist_ids":[4151,2,13190],"min_profit_per_slot":2147483647,"min_net_margin":0.125,"display":{"theme":"dark","timezone":"America/New_York"},"notifications":{"fills":false,"sound":true},"version":4,"updated_at_ms":1700000000999,"available_horizons":[30,90,240]}`
	prefsBodyB      = `{"default_horizon_minutes":30,"members":false,"blacklist_ids":[],"min_profit_per_slot":0,"min_net_margin":0,"display":{"theme":"light","timezone":"UTC"},"notifications":{"fills":true,"sound":false},"version":1,"updated_at_ms":1700000000001,"available_horizons":[30,90,240]}`
	prefsDefaultMin = 90
)

// seedPreferencesWorkdir writes a configuration with its own tier list, two
// verified Accounts with different records, and one unverified Account.
func seedPreferencesWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := harness.NewWorkdir(t)
	def := prefsDefaultMin
	w.WriteConfig(t, harness.Config{TradeHorizonMinutes: []int{30, 90, 240}, DefaultTradeHorizonMinutes: &def})
	seedLoginFixture(t, w, prefsUserA, prefsEmailA, "active", true)
	seedLoginFixture(t, w, prefsUserB, prefsEmailB, "active", true)
	seedLoginFixture(t, w, prefsUserP, prefsEmailP, "pending", false)
	w.SeedPreferences(t, []harness.Preferences{
		{
			UserID: prefsUserA, Version: 4, DefaultHorizonMinutes: 240, Members: true,
			BlacklistIDsJSON: `[4151,2,13190]`, MinProfitPerSlot: 2147483647, MinNetMargin: 0.125,
			DisplayJSON:       `{"theme":"dark","timezone":"America/New_York"}`,
			NotificationsJSON: `{"fills":false,"sound":true}`, UpdatedAtMs: 1_700_000_000_999,
		},
		{
			UserID: prefsUserB, Version: 1, DefaultHorizonMinutes: 30, Members: false,
			BlacklistIDsJSON: `[]`, MinProfitPerSlot: 0, MinNetMargin: 0,
			DisplayJSON:       `{"theme":"light","timezone":"UTC"}`,
			NotificationsJSON: `{"fills":true,"sound":false}`, UpdatedAtMs: 1_700_000_000_001,
		},
		{
			UserID: prefsUserP, Version: 1, DefaultHorizonMinutes: 30, Members: true,
			BlacklistIDsJSON: `[]`, MinProfitPerSlot: 1, MinNetMargin: 0.5,
			DisplayJSON:       `{"theme":"system","timezone":"UTC"}`,
			NotificationsJSON: `{"fills":true,"sound":false}`, UpdatedAtMs: 1,
		},
	})
	return w
}

// getPreferences reads GET /api/preferences as client and returns the
// response (body already read) and its raw body.
func getPreferences(t *testing.T, client *http.Client, baseURL, query string, body string) (*http.Response, string) {
	t.Helper()
	var req *http.Request
	var err error
	if body != "" {
		req, err = http.NewRequest(http.MethodGet, baseURL+"/api/preferences"+query, strings.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	} else {
		req, err = http.NewRequest(http.MethodGet, baseURL+"/api/preferences"+query, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/preferences%s: %v", query, err)
	}
	return resp, readAndClose(t, resp)
}

func loggedInClient(t *testing.T, proc *harness.WebProcess, email string) *http.Client {
	t.Helper()
	client := independentWebClient(t)
	if resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s = %d: %s", email, resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	return client
}

// assertPreferencesJSONTypes checks every member of a decoded body has the
// JSON type the contract names, independent of its value.
func assertPreferencesJSONTypes(t *testing.T, raw string) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode preferences: %v: %s", err, raw)
	}
	wantKeys := []string{"available_horizons", "blacklist_ids", "default_horizon_minutes", "display",
		"members", "min_net_margin", "min_profit_per_slot", "notifications", "updated_at_ms", "version"}
	if keys := e2eSortedKeys(got); strings.Join(keys, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("keys = %v, want exactly %v", keys, wantKeys)
	}
	for _, k := range []string{"default_horizon_minutes", "min_profit_per_slot", "min_net_margin", "version", "updated_at_ms"} {
		if _, ok := got[k].(float64); !ok {
			t.Errorf("%s = %#v, want a JSON number", k, got[k])
		}
	}
	if _, ok := got["members"].(bool); !ok {
		t.Errorf("members = %#v, want a JSON Boolean", got["members"])
	}
	for _, k := range []string{"blacklist_ids", "available_horizons"} {
		arr, ok := got[k].([]any)
		if !ok {
			t.Errorf("%s = %#v, want a JSON array (never null)", k, got[k])
			continue
		}
		for _, v := range arr {
			if _, ok := v.(float64); !ok {
				t.Errorf("%s entry %#v, want a JSON number", k, v)
			}
		}
	}
	display, ok := got["display"].(map[string]any)
	if !ok || strings.Join(e2eSortedKeys(display), ",") != "theme,timezone" {
		t.Errorf("display = %#v, want exactly {theme, timezone}", got["display"])
	} else {
		for _, k := range []string{"theme", "timezone"} {
			if _, ok := display[k].(string); !ok {
				t.Errorf("display.%s = %#v, want a JSON string", k, display[k])
			}
		}
	}
	notifications, ok := got["notifications"].(map[string]any)
	if !ok || strings.Join(e2eSortedKeys(notifications), ",") != "fills,sound" {
		t.Errorf("notifications = %#v, want exactly {fills, sound}", got["notifications"])
	} else {
		for _, k := range []string{"fills", "sound"} {
			if _, ok := notifications[k].(bool); !ok {
				t.Errorf("notifications.%s = %#v, want a JSON Boolean", k, notifications[k])
			}
		}
	}
}

func TestWebPreferencesServesOnlyTheCallersCompleteRecord(t *testing.T) {
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)

	for _, tc := range []struct{ email, want string }{
		{prefsEmailA, prefsBodyA},
		{prefsEmailB, prefsBodyB},
	} {
		client := loggedInClient(t, proc, tc.email)
		resp, raw := getPreferences(t, client, proc.BaseURL, "", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s GET = %d: %s", tc.email, resp.StatusCode, raw)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s Cache-Control = %q, want no-store", tc.email, got)
		}
		if got := strings.TrimSpace(raw); got != tc.want {
			t.Errorf("%s body =\n%s\nwant\n%s", tc.email, got, tc.want)
		}
		assertPreferencesJSONTypes(t, raw)
	}
}

func TestWebPreferencesRejectsCallersAndInputItDoesNotServe(t *testing.T) {
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	verified := loggedInClient(t, proc, prefsEmailA)

	for _, tc := range []struct {
		name   string
		client *http.Client
		query  string
		body   string
		status int
	}{
		{"anonymous", independentWebClient(t), "", "", http.StatusUnauthorized},
		{"unverified", loggedInClient(t, proc, prefsEmailP), "", "", http.StatusForbidden},
		{"owner in the query", verified, "?user_id=" + prefsUserB, "", http.StatusUnprocessableEntity},
		{"any query", verified, "?x=1", "", http.StatusUnprocessableEntity},
		{"a body", verified, "", `{"user_id":"` + prefsUserB + `"}`, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, raw := getPreferences(t, tc.client, proc.BaseURL, tc.query, tc.body)
			if resp.StatusCode != tc.status {
				t.Fatalf("GET = %d, want %d: %s", resp.StatusCode, tc.status, raw)
			}
			if got := resp.Header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
			if strings.Contains(raw, "min_profit_per_slot") || strings.Contains(raw, "America/New_York") {
				t.Errorf("a rejected request carried a preference record: %s", raw)
			}
		})
	}
}

func TestWebPreferencesSurviveARestart(t *testing.T) {
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	if resp, raw := getPreferences(t, loggedInClient(t, proc, prefsEmailA), proc.BaseURL, "", ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET = %d: %s", resp.StatusCode, raw)
	}
	proc.Stop()

	restarted := w.StartWeb(t, nil)
	resp, raw := getPreferences(t, loggedInClient(t, restarted, prefsEmailA), restarted.BaseURL, "", "")
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(raw) != prefsBodyA {
		t.Fatalf("after restart GET = %d:\n%s\nwant\n%s", resp.StatusCode, raw, prefsBodyA)
	}
}

// TestWebPreferencesReadReachesNoMarketDataOrRecommendation points the server
// at a counting fake market API and waits for the scheduler's own first tick
// to finish (proved by one answered Recommendation), then proves a read
// neither needs nor touches market data: it succeeds, the market API sees no
// further request, the market cache is not rewritten, and no Recommendation
// is recorded.
func TestWebPreferencesReadReachesNoMarketDataOrRecommendation(t *testing.T) {
	w := seedPreferencesWorkdir(t)
	wiki := harness.NewFakeWiki(t, "testdata/wiki")
	proc := w.StartWeb(t, map[string]string{"FLIP_API_BASE": wiki.BaseURL()})
	client := loggedInClient(t, proc, prefsEmailA)
	waitForSnapshot(t, client, proc.BaseURL, `{"gold":0,"slots":0}`)
	before := wiki.Requests()
	marketBefore, err := os.Stat(w.DBPath())
	if err != nil {
		t.Fatalf("stat market.db after the first tick: %v", err)
	}
	recsBefore, _ := countRecommendationRows(t, w)

	for i := 0; i < 3; i++ {
		if resp, raw := getPreferences(t, client, proc.BaseURL, "", ""); resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %d = %d: %s", i, resp.StatusCode, raw)
		}
	}

	if got := wiki.Requests(); got != before {
		t.Errorf("market API requests = %d after the reads, want %d", got, before)
	}
	if marketAfter, err := os.Stat(w.DBPath()); err != nil || !marketAfter.ModTime().Equal(marketBefore.ModTime()) ||
		marketAfter.Size() != marketBefore.Size() {
		t.Errorf("market.db changed during preferences reads (stat err %v)", err)
	}
	if recs, _ := countRecommendationRows(t, w); recs != recsBefore {
		t.Errorf("recommendations = %d after the reads, want %d", recs, recsBefore)
	}
}

// TestWebPreferencesBootstrapCopiesTheOperatorTemplate creates the
// administrator through the real `flip accounts bootstrap` under one
// configuration, then changes that configuration before the server starts:
// the Account keeps the values it was created with, and only
// available_horizons follows the server's current tier list.
func TestWebPreferencesBootstrapCopiesTheOperatorTemplate(t *testing.T) {
	w := harness.NewWorkdir(t)
	members := false
	minProfit := int64(1234)
	margin := 0.02
	def := 60
	w.WriteConfig(t, harness.Config{
		Members: &members, MinProfitPerSlot: &minProfit, MinNetMargin: &margin,
		TradeHorizonMinutes: []int{30, 60}, DefaultTradeHorizonMinutes: &def,
		BlacklistIDs: []int{4151, 2, 4151},
	})
	res := w.RunStdin(t, []byte(loginFixturePassword), "", bootstrapNow,
		"accounts", "bootstrap", "--email", "admin-prefs@example.com", "--display-name", "Admin", "--password-stdin")
	if res.ExitCode != 0 {
		t.Fatalf("bootstrap exit %d\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	out := parseBootstrapOutput(t, res)
	// Bootstrap creates a pending administrator; verify it so a Browser can
	// read, exactly as completing email verification would.
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE users SET email_verified_at_ms = 1, status = 'active' WHERE user_id = ?`, out.UserID); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// A later template: a different configuration in every trading value.
	members, minProfit, margin, def = true, 999, 0.5, 120
	w.WriteConfig(t, harness.Config{
		Members: &members, MinProfitPerSlot: &minProfit, MinNetMargin: &margin,
		TradeHorizonMinutes: []int{120, 480}, DefaultTradeHorizonMinutes: &def,
	})

	proc := w.StartWeb(t, nil)
	resp, raw := getPreferences(t, loggedInClient(t, proc, "admin-prefs@example.com"), proc.BaseURL, "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET = %d: %s", resp.StatusCode, raw)
	}
	want := `{"default_horizon_minutes":60,"members":false,"blacklist_ids":[4151,2],"min_profit_per_slot":1234,"min_net_margin":0.02,"display":{"theme":"system","timezone":"UTC"},"notifications":{"fills":true,"sound":false},"version":1,"updated_at_ms":1787273002000,"available_horizons":[120,480]}`
	if got := strings.TrimSpace(raw); got != want {
		t.Errorf("body =\n%s\nwant\n%s", got, want)
	}
}

// TestWebRefusesAConfigurationThatCannotSeedPreferences: a template no
// preferences row could hold fails closed before a port is bound.
func TestWebRefusesAConfigurationThatCannotSeedPreferences(t *testing.T) {
	w := harness.NewWorkdir(t)
	margin := 1.5
	w.WriteConfig(t, harness.Config{MinNetMargin: &margin})
	res := assertWebFailsClosed(t, w, selfContainedValidWebEnv(t, w.Dir))
	if !strings.Contains(res.Stderr, "min_net_margin") {
		t.Errorf("stderr = %q, want the offending key named", res.Stderr)
	}
}
