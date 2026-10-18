package e2e

// PUT /api/preferences, driven against the compiled `flip web` binary over
// real HTTPS. It reuses cli_web_preferences_test.go's seeded workdir (two
// verified Accounts, one pending) so a write that lost its owner predicate,
// skipped a gate, or merged instead of replacing shows up as a wrong number
// somewhere.

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// prefsPutBody is a complete nondefault document against the workdir's tiers
// [30, 90, 240], at the version the caller last read.
func prefsPutBody(version string) string {
	return `{"default_horizon_minutes":30,"blacklist_ids":[565,4151],` +
		`"min_profit_per_slot":123456,"min_net_margin":0.0375,` +
		`"display":{"theme":"light","timezone":"Europe/London"},` +
		`"notifications":{"fills":true,"sound":true},"version":` + version + `}`
}

// prefsPutAfter is what prefsPutBody stores, as GET returns it once
// updated_at_ms is replaced by its server-owned value.
const prefsPutAfter = `{"default_horizon_minutes":30,"blacklist_ids":[565,4151],` +
	`"min_profit_per_slot":123456,"min_net_margin":0.0375,` +
	`"display":{"theme":"light","timezone":"Europe/London"},` +
	`"notifications":{"fills":true,"sound":true},"version":%d,"available_horizons":[30,90,240]}`

// putPreferences sends PUT /api/preferences as client with a fresh CSRF token
// unless csrf is "-", in which case it sends none.
func putPreferences(t *testing.T, client *http.Client, baseURL, body, csrf, contentType string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, baseURL+"/api/preferences", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	switch csrf {
	case "-":
	case "":
		req.Header.Set("X-CSRF-Token", e2eCSRFToken(t, client, baseURL))
	default:
		req.Header.Set("X-CSRF-Token", csrf)
	}
	req.Header.Set("Referer", baseURL+"/")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PUT /api/preferences: %v", err)
	}
	return resp, readAndClose(t, resp)
}

// withoutUpdatedAt drops the server-owned timestamp from a response body so it
// can be compared to a fixed document.
func withoutUpdatedAt(t *testing.T, raw string) string {
	t.Helper()
	const key = `"updated_at_ms":`
	i := strings.Index(raw, key)
	if i < 0 {
		t.Fatalf("no updated_at_ms in %s", raw)
	}
	j := i + len(key)
	for j < len(raw) && raw[j] >= '0' && raw[j] <= '9' {
		j++
	}
	return strings.TrimSpace(raw[:i] + strings.TrimPrefix(raw[j:], ","))
}

func TestWebPreferencesPutRoundTripsAcrossSessionsAndARestart(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	a := loggedInClient(t, proc, prefsEmailA)

	resp, raw := putPreferences(t, a, proc.BaseURL, prefsPutBody("4"), "", "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT = %d: %s", resp.StatusCode, raw)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	assertPreferencesJSONTypes(t, raw)
	want := strings.Replace(prefsPutAfter, "%d", "5", 1)
	if got := withoutUpdatedAt(t, raw); got != want {
		t.Errorf("PUT body =\n%s\nwant\n%s", got, want)
	}

	// A second, independent Browser session reads the same record back.
	second := loggedInClient(t, proc, prefsEmailA)
	resp, got := getPreferences(t, second, proc.BaseURL, "", "")
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(got) != strings.TrimSpace(raw) {
		t.Fatalf("second session GET = %d:\n%s\nwant\n%s", resp.StatusCode, got, raw)
	}

	// Account B's record is untouched.
	resp, gotB := getPreferences(t, loggedInClient(t, proc, prefsEmailB), proc.BaseURL, "", "")
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(gotB) != prefsBodyB {
		t.Errorf("Account B after A's PUT = %d:\n%s\nwant\n%s", resp.StatusCode, gotB, prefsBodyB)
	}

	// The record survives a server restart.
	proc.Stop()
	restarted := w.StartWeb(t, nil)
	resp, again := getPreferences(t, loggedInClient(t, restarted, prefsEmailA), restarted.BaseURL, "", "")
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(again) != strings.TrimSpace(raw) {
		t.Fatalf("after restart GET = %d:\n%s\nwant\n%s", resp.StatusCode, again, raw)
	}
}

func TestWebPreferencesPutStaleVersionIs409AndRepeatingTheCurrentOneCountsAgain(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	a := loggedInClient(t, proc, prefsEmailA)

	if resp, raw := putPreferences(t, a, proc.BaseURL, prefsPutBody("4"), "", "application/json"); resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT = %d: %s", resp.StatusCode, raw)
	}
	_, before := getPreferences(t, a, proc.BaseURL, "", "")

	resp, raw := putPreferences(t, a, proc.BaseURL, prefsPutBody("4"), "", "application/json")
	if resp.StatusCode != http.StatusConflict || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("stale PUT = %d (Cache-Control %q), want a no-store 409: %s", resp.StatusCode, resp.Header.Get("Cache-Control"), raw)
	}
	if _, after := getPreferences(t, a, proc.BaseURL, "", ""); after != before {
		t.Errorf("a 409 changed the record:\n%s\nvs\n%s", before, after)
	}

	// The identical body at the current version succeeds and counts again.
	resp, raw = putPreferences(t, a, proc.BaseURL, prefsPutBody("5"), "", "application/json")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"version":6`) {
		t.Fatalf("identical PUT at the current version = %d: %s, want 200 and version 6", resp.StatusCode, raw)
	}
}

func TestWebPreferencesPutRefusesEveryCallerThatMayNotWrite(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	a := loggedInClient(t, proc, prefsEmailA)
	pluginToken := issuePluginBearer(t, proc, prefsEmailA, "") // every fixed scope

	plugin := func() (int, string) {
		req, err := http.NewRequest(http.MethodPut, proc.BaseURL+"/api/preferences", strings.NewReader(prefsPutBody("4")))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+pluginToken)
		resp, err := independentWebClient(t).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readAndClose(t, resp)
	}

	attacker := independentWebClient(t)
	for _, tc := range []struct {
		name   string
		status int
		do     func() (int, string)
	}{
		{"missing csrf", http.StatusForbidden, func() (int, string) {
			r, b := putPreferences(t, a, proc.BaseURL, prefsPutBody("4"), "-", "application/json")
			return r.StatusCode, b
		}},
		{"invalid csrf", http.StatusForbidden, func() (int, string) {
			r, b := putPreferences(t, a, proc.BaseURL, prefsPutBody("4"), "not-a-token", "application/json")
			return r.StatusCode, b
		}},
		{"csrf from another jar", http.StatusForbidden, func() (int, string) {
			r, b := putPreferences(t, a, proc.BaseURL, prefsPutBody("4"), e2eCSRFToken(t, attacker, proc.BaseURL), "application/json")
			return r.StatusCode, b
		}},
		{"anonymous", http.StatusUnauthorized, func() (int, string) {
			r, b := putPreferences(t, independentWebClient(t), proc.BaseURL, prefsPutBody("4"), "", "application/json")
			return r.StatusCode, b
		}},
		{"unverified", http.StatusForbidden, func() (int, string) {
			r, b := putPreferences(t, loggedInClient(t, proc, prefsEmailP), proc.BaseURL, prefsPutBody("1"), "", "application/json")
			return r.StatusCode, b
		}},
		{"plugin with every scope", http.StatusUnauthorized, plugin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, raw := tc.do()
			if status != tc.status && !(tc.name == "plugin with every scope" && status == http.StatusForbidden) {
				t.Fatalf("PUT = %d, want %d: %s", status, tc.status, raw)
			}
		})
	}

	// None of them changed anything: A, B and the pending Account are intact.
	for _, tc := range []struct{ email, want string }{{prefsEmailA, prefsBodyA}, {prefsEmailB, prefsBodyB}} {
		if _, got := getPreferences(t, loggedInClient(t, proc, tc.email), proc.BaseURL, "", ""); strings.TrimSpace(got) != tc.want {
			t.Errorf("%s changed by a refused PUT:\n%s\nwant\n%s", tc.email, got, tc.want)
		}
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var version, updated int64
	if err := db.QueryRow(`SELECT version, updated_at_ms FROM user_preferences WHERE user_id = ?`, prefsUserP).Scan(&version, &updated); err != nil || version != 1 || updated != 1 {
		t.Errorf("pending Account row = v%d at %d (%v), want its untouched v1 at 1", version, updated, err)
	}
}

// TestWebPreferencesPutValidationLeavesTheRecordUntouched sends a spread of
// bad bodies through the real server; the full table is in
// internal/tradelog/web's httptest suite.
func TestWebPreferencesPutValidationLeavesTheRecordUntouched(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	a := loggedInClient(t, proc, prefsEmailA)
	_, before := getPreferences(t, a, proc.BaseURL, "", "")

	valid := prefsPutBody("4")
	for _, tc := range []struct{ name, body, contentType string }{
		{"unconfigured horizon", strings.Replace(valid, `"default_horizon_minutes":30`, `"default_horizon_minutes":45`, 1), "application/json"},
		{"string profit", strings.Replace(valid, `"min_profit_per_slot":123456`, `"min_profit_per_slot":"123456"`, 1), "application/json"},
		{"fractional profit", strings.Replace(valid, `"min_profit_per_slot":123456`, `"min_profit_per_slot":1.5`, 1), "application/json"},
		{"overflowing profit", strings.Replace(valid, `"min_profit_per_slot":123456`, `"min_profit_per_slot":2147483648`, 1), "application/json"},
		{"margin out of range", strings.Replace(valid, `"min_net_margin":0.0375`, `"min_net_margin":1.5`, 1), "application/json"},
		{"duplicate blacklist", strings.Replace(valid, `[565,4151]`, `[565,565]`, 1), "application/json"},
		{"unknown zone", strings.Replace(valid, `Europe/London`, `Mars/Olympus`, 1), "application/json"},
		{"unknown nested field", strings.Replace(valid, `"sound":true}`, `"sound":true,"x":1}`, 1), "application/json"},
		{"missing nested field", strings.Replace(valid, `"fills":true,`, ``, 1), "application/json"},
		{"missing field", strings.Replace(valid, `"blacklist_ids":[565,4151],`, ``, 1), "application/json"},
		{"membership is not writable", strings.TrimSuffix(valid, "}") + `,"members":true}`, "application/json"},
		{"non-Boolean notification", strings.Replace(valid, `"fills":true`, `"fills":"yes"`, 1), "application/json"},
		{"trailing JSON", valid + `{}`, "application/json"},
		{"wrong content type", valid, "text/plain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, raw := putPreferences(t, a, proc.BaseURL, tc.body, "", tc.contentType)
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("PUT = %d, want 422: %s", resp.StatusCode, raw)
			}
			if resp.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
			}
		})
	}
	if resp, after := getPreferences(t, a, proc.BaseURL, "", ""); resp.StatusCode != http.StatusOK || after != before {
		t.Errorf("a rejected PUT changed the record:\n%s\nvs\n%s", before, after)
	}
}

func TestWebPreferencesPutReachesNoMarketDataOrRecommendation(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	wiki := harness.NewFakeWiki(t, "testdata/wiki")
	proc := w.StartWeb(t, map[string]string{"FLIP_API_BASE": wiki.BaseURL()})
	a := loggedInClient(t, proc, prefsEmailA)
	// The scheduler's own first tick fetches; wait for it to publish before
	// counting, so only the PUT is measured.
	waitForSnapshot(t, a, proc.BaseURL, `{"active_offers":[],"gold":0,"slots":0}`)
	before := wiki.Requests()
	recsBefore, _ := countRecommendationRows(t, w)

	if resp, raw := putPreferences(t, a, proc.BaseURL, prefsPutBody("4"), "", "application/json"); resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT = %d: %s", resp.StatusCode, raw)
	}
	if got := wiki.Requests(); got != before {
		t.Errorf("market API requests = %d after the PUT, want %d", got, before)
	}
	if recs, _ := countRecommendationRows(t, w); recs != recsBefore {
		t.Errorf("recommendations = %d after the PUT, want %d", recs, recsBefore)
	}
}

func TestWebPreferencesPutIsLimitedPerAccountAcrossSessions(t *testing.T) {
	t.Parallel()
	w := seedPreferencesWorkdir(t)
	proc := w.StartWeb(t, nil)
	sessions := []*http.Client{
		loggedInClient(t, proc, prefsEmailA),
		loggedInClient(t, proc, prefsEmailA),
		loggedInClient(t, proc, prefsEmailA),
	}

	// 30 writes spread across three Browser sessions spend one budget.
	version := 4
	for i := 0; i < 30; i++ {
		resp, raw := putPreferences(t, sessions[i%len(sessions)], proc.BaseURL, prefsPutBody(strconv.Itoa(version)), "", "application/json")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("write %d = %d: %s", i+1, resp.StatusCode, raw)
		}
		version++
	}

	// A fresh session does not add budget.
	fresh := loggedInClient(t, proc, prefsEmailA)
	resp, raw := putPreferences(t, fresh, proc.BaseURL, prefsPutBody(strconv.Itoa(version)), "", "application/json")
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("31st write = %d, want 429: %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("Retry-After") == "" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("429 headers Retry-After=%q Cache-Control=%q, want Retry-After and no-store",
			resp.Header.Get("Retry-After"), resp.Header.Get("Cache-Control"))
	}
	if !strings.Contains(raw, `"code":"rate_limited"`) {
		t.Errorf("429 body = %s, want the rate_limited error envelope", raw)
	}
	_, got := getPreferences(t, fresh, proc.BaseURL, "", "")
	if !strings.Contains(got, fmt.Sprintf(`"version":%d,`, version)) {
		t.Errorf("version advanced past the limit: %s, want %d", got, version)
	}

	// Account B has its own budget.
	resp, raw = putPreferences(t, loggedInClient(t, proc, prefsEmailB), proc.BaseURL, prefsPutBody("1"), "", "application/json")
	if resp.StatusCode != http.StatusOK {
		t.Errorf("Account B PUT while A is limited = %d, want 200: %s", resp.StatusCode, raw)
	}
}
