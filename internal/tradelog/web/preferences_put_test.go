package web

// preferences_put_test.go covers issue #140's PUT /api/preferences through
// SecureHandler with real cookie-backed sessions: the caller and CSRF gates,
// the strict-body validation table, the version check, and Account isolation.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/ratelimit"
)

const prefsSeedDisplay = `{"theme":"dark","timezone":"Europe/London"}`

// putPrefsBody renders a complete, valid body at version, with each key in
// override replacing that member's JSON text and a nil entry omitting it.
func putPrefsBody(version int, override map[string]*string) string {
	members := []struct{ key, val string }{
		{"default_horizon_minutes", "120"},
		{"blacklist_ids", "[4151,2]"},
		{"min_profit_per_slot", "50000"},
		{"min_net_margin", "0.02"},
		{"display", `{"theme":"light","timezone":"America/New_York"}`},
		{"notifications", `{"fills":false,"sound":true}`},
		{"version", fmt.Sprint(version)},
	}
	var parts []string
	for _, m := range members {
		val := m.val
		if o, ok := override[m.key]; ok {
			if o == nil {
				continue
			}
			val = *o
		}
		parts = append(parts, fmt.Sprintf("%q:%s", m.key, val))
	}
	// A key the grammar does not know is appended as an extra member.
	for _, key := range []string{"updated_at_ms", "available_horizons"} {
		if o := override[key]; o != nil {
			parts = append(parts, fmt.Sprintf("%q:%s", key, *o))
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func str(s string) *string { return &s }

// putPrefs sends a PUT with a fresh CSRF token and a JSON content type.
func putPrefs(c *authClient, path, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.do(http.MethodPut, path, []byte(body), map[string]string{
		"X-CSRF-Token": c.csrfToken(), "Content-Type": "application/json",
	})
}

func getPrefs(t *testing.T, c *authClient) map[string]any {
	t.Helper()
	rr := c.do(http.MethodGet, "/api/preferences", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET = %d: %s", rr.Code, rr.Body.String())
	}
	var m map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func twoPrefsAccounts(t *testing.T) (*Server, *authClient, *authClient) {
	t.Helper()
	s, _ := preferencesServer(t)
	seedCredential(t, s.journalPath, prefsOwnerA, "prefs-a@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, prefsOwnerB, "prefs-b@example.com", authTestPassword, "active", true)
	seedPreferences(t, s.journalPath, prefsOwnerA, 111, `[7]`, prefsSeedDisplay)
	seedPreferences(t, s.journalPath, prefsOwnerB, 222, `[]`, `{"theme":"light","timezone":"UTC"}`)
	return s, loginAs(t, s, "prefs-a@example.com"), loginAs(t, s, "prefs-b@example.com")
}

func TestPutPreferencesReplacesTheWholeRecordAndBumpsTheVersion(t *testing.T) {
	_, a, _ := twoPrefsAccounts(t)
	rr := putPrefs(a, "/api/preferences", putPrefsBody(3, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	got := getPrefs(t, a)
	updated := int64(got["updated_at_ms"].(float64))
	if got["version"] != float64(4) || updated == 1700000000123 {
		t.Errorf("version/updated_at_ms = %v/%v, want 4 and a fresh server time", got["version"], got["updated_at_ms"])
	}
	want := `{"default_horizon_minutes":120,"blacklist_ids":[4151,2],` +
		`"min_profit_per_slot":50000,"min_net_margin":0.02,` +
		`"display":{"theme":"light","timezone":"America/New_York"},` +
		`"notifications":{"fills":false,"sound":true},` +
		`"version":4,"updated_at_ms":%v,"available_horizons":[15,60,120]}`
	want = fmt.Sprintf(want, updated)
	if body := strings.TrimSpace(rr.Body.String()); body != want {
		t.Errorf("PUT body =\n%s\nwant\n%s", body, want)
	}

	// An identical body at the now-current version succeeds and counts again.
	if rr := putPrefs(a, "/api/preferences", putPrefsBody(4, nil)); rr.Code != http.StatusOK {
		t.Fatalf("identical PUT = %d: %s", rr.Code, rr.Body.String())
	}
	if v := getPrefs(t, a)["version"]; v != float64(5) {
		t.Errorf("version after an identical PUT = %v, want 5", v)
	}
}

func TestMembershipIsNotAWritablePersonalPreference(t *testing.T) {
	_, a, _ := twoPrefsAccounts(t)
	body := strings.TrimSuffix(putPrefsBody(3, nil), "}") + `,"members":true}`
	if rr := putPrefs(a, "/api/preferences", body); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("PUT members = %d: %s", rr.Code, rr.Body.String())
	}
	if _, found := getPrefs(t, a)["members"]; found {
		t.Fatal("GET preferences still exposes Account membership")
	}
}

func TestPutPreferencesStaleVersionIs409AndChangesNothing(t *testing.T) {
	_, a, _ := twoPrefsAccounts(t)
	before := getPrefs(t, a)
	for _, v := range []int{2, 4, 1000} {
		rr := putPrefs(a, "/api/preferences", putPrefsBody(v, nil))
		if rr.Code != http.StatusConflict || rr.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("version %d PUT = %d (Cache-Control %q), want a no-store 409", v, rr.Code, rr.Header().Get("Cache-Control"))
		}
		if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "conflict" {
			t.Errorf("code = %q, want conflict", got)
		}
	}
	if after := getPrefs(t, a); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("record changed by a stale PUT:\nbefore %v\nafter  %v", before, after)
	}
}

func TestPutPreferencesAccountAIsIsolatedFromAccountB(t *testing.T) {
	_, a, b := twoPrefsAccounts(t)
	beforeB := getPrefs(t, b)
	if rr := putPrefs(a, "/api/preferences", putPrefsBody(3, nil)); rr.Code != http.StatusOK {
		t.Fatalf("A PUT = %d: %s", rr.Code, rr.Body.String())
	}
	if afterB := getPrefs(t, b); fmt.Sprint(afterB) != fmt.Sprint(beforeB) {
		t.Errorf("B's record changed by A's PUT:\nbefore %v\nafter  %v", beforeB, afterB)
	}
	// A body naming an owner is an unknown field, never an owner selector.
	body := strings.TrimSuffix(putPrefsBody(4, nil), "}") + fmt.Sprintf(`,"user_id":%q}`, prefsOwnerB)
	if rr := putPrefs(a, "/api/preferences", body); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("PUT naming an owner = %d, want 422", rr.Code)
	}
}

func TestPutPreferencesRejectsCallersWithoutChangingAnything(t *testing.T) {
	s, a, _ := twoPrefsAccounts(t)
	pendingID := auth.UserID("c3c3c3c3-c3c3-4c3c-8c3c-c3c3c3c3c3c3")
	seedCredential(t, s.journalPath, pendingID, "prefs-pending@example.com", authTestPassword, "pending", false)
	seedPreferences(t, s.journalPath, pendingID, 1, `[]`, `{"theme":"system","timezone":"UTC"}`)
	before := getPrefs(t, a)
	body := []byte(putPrefsBody(3, nil))
	json := map[string]string{"Content-Type": "application/json"}

	withToken := func(c *authClient) map[string]string {
		return map[string]string{"Content-Type": "application/json", "X-CSRF-Token": c.csrfToken()}
	}
	pluginToken := issuePluginBearer(t, s, a, "")

	for _, tc := range []struct {
		name   string
		status int
		do     func() *httptest.ResponseRecorder
	}{
		{"no csrf", http.StatusForbidden, func() *httptest.ResponseRecorder { return a.do(http.MethodPut, "/api/preferences", body, json) }},
		{"wrong csrf", http.StatusForbidden, func() *httptest.ResponseRecorder {
			return a.do(http.MethodPut, "/api/preferences", body, map[string]string{"Content-Type": "application/json", "X-CSRF-Token": "nope"})
		}},
		{"anonymous", http.StatusUnauthorized, func() *httptest.ResponseRecorder {
			c := newAuthClient(t, s)
			return c.do(http.MethodPut, "/api/preferences", body, withToken(c))
		}},
		{"unverified", http.StatusForbidden, func() *httptest.ResponseRecorder {
			c := loginAs(t, s, "prefs-pending@example.com")
			return c.do(http.MethodPut, "/api/preferences", body, withToken(c))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := tc.do()
			if rr.Code != tc.status {
				t.Fatalf("PUT = %d, want %d: %s", rr.Code, tc.status, rr.Body.String())
			}
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
			}
		})
	}
	t.Run("plugin with every scope", func(t *testing.T) {
		rr := httptest.NewRecorder()
		req := pluginRequest(http.MethodPut, "/api/preferences", body, pluginToken)
		req.Header.Set("Content-Type", "application/json")
		s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized && rr.Code != http.StatusForbidden {
			t.Fatalf("Plugin PUT = %d, want a 401/403 denial: %s", rr.Code, rr.Body.String())
		}
	})
	if after := getPrefs(t, a); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("record changed by a rejected PUT:\nbefore %v\nafter  %v", before, after)
	}
	var n int
	if err := openJournalFile(t, s.journalPath).QueryRow(`SELECT version FROM user_preferences WHERE user_id = ?`, string(pendingID)).Scan(&n); err != nil || n != 3 {
		t.Errorf("pending Account version = %d, %v; want its untouched 3", n, err)
	}
}

func TestPutPreferencesValidationTable(t *testing.T) {
	thousandAndOne := make([]string, 1001)
	thousand := make([]string, 1000)
	for i := range thousandAndOne {
		thousandAndOne[i] = fmt.Sprint(i + 1)
		if i < 1000 {
			thousand[i] = fmt.Sprint(i + 1)
		}
	}
	list := func(xs []string) *string { return str("[" + strings.Join(xs, ",") + "]") }
	o := func(k, v string) map[string]*string { return map[string]*string{k: str(v)} }
	omit := func(k string) map[string]*string { return map[string]*string{k: nil} }

	ok := []struct {
		name string
		over map[string]*string
	}{
		{"configured horizon 15", o("default_horizon_minutes", "15")},
		{"configured horizon 60", o("default_horizon_minutes", "60")},
		{"empty blacklist", o("blacklist_ids", "[]")},
		{"1000 ids", map[string]*string{"blacklist_ids": list(thousand)}},
		{"large item id", o("blacklist_ids", "[9223372036854775807]")},
		{"profit 0", o("min_profit_per_slot", "0")},
		{"profit max", o("min_profit_per_slot", "2147483647")},
		{"margin 0", o("min_net_margin", "0")},
		{"margin 1", o("min_net_margin", "1")},
		{"theme system", o("display", `{"theme":"system","timezone":"UTC"}`)},
		{"theme light", o("display", `{"theme":"light","timezone":"UTC"}`)},
		{"theme dark", o("display", `{"theme":"dark","timezone":"UTC"}`)},
		{"zone UTC", o("display", `{"theme":"dark","timezone":"UTC"}`)},
		{"named zone", o("display", `{"theme":"dark","timezone":"Asia/Tokyo"}`)},
	}
	bad := []struct {
		name string
		over map[string]*string
	}{
		{"unconfigured horizon", o("default_horizon_minutes", "45")},
		{"zero horizon", o("default_horizon_minutes", "0")},
		{"fractional horizon", o("default_horizon_minutes", "60.0")},
		{"string horizon", o("default_horizon_minutes", `"60"`)},
		{"null horizon", o("default_horizon_minutes", "null")},
		{"overflowing horizon", o("default_horizon_minutes", "99999999999999999999")},
		{"negative id", o("blacklist_ids", "[-1]")},
		{"zero id", o("blacklist_ids", "[0]")},
		{"duplicate ids", o("blacklist_ids", "[5,6,5]")},
		{"1001 ids", map[string]*string{"blacklist_ids": list(thousandAndOne)}},
		{"fractional id", o("blacklist_ids", "[1.5]")},
		{"string id", o("blacklist_ids", `["1"]`)},
		{"overflowing id", o("blacklist_ids", "[9223372036854775808]")},
		{"null blacklist", o("blacklist_ids", "null")},
		{"object blacklist", o("blacklist_ids", "{}")},
		{"profit negative", o("min_profit_per_slot", "-1")},
		{"profit over max", o("min_profit_per_slot", "2147483648")},
		{"profit overflowing", o("min_profit_per_slot", "9223372036854775808")},
		{"profit fractional", o("min_profit_per_slot", "1.5")},
		{"profit exponent", o("min_profit_per_slot", "1e3")},
		{"profit string", o("min_profit_per_slot", `"100"`)},
		{"margin negative", o("min_net_margin", "-0.01")},
		{"margin over one", o("min_net_margin", "1.01")},
		{"margin string", o("min_net_margin", `"0.5"`)},
		{"margin null", o("min_net_margin", "null")},
		{"margin overflowing", o("min_net_margin", "1e999")},
		{"unknown theme", o("display", `{"theme":"solarized","timezone":"UTC"}`)},
		{"empty zone", o("display", `{"theme":"dark","timezone":""}`)},
		{"unknown zone", o("display", `{"theme":"dark","timezone":"Mars/Olympus"}`)},
		{"Local zone", o("display", `{"theme":"dark","timezone":"Local"}`)},
		{"numeric theme", o("display", `{"theme":1,"timezone":"UTC"}`)},
		{"display missing timezone", o("display", `{"theme":"dark"}`)},
		{"display missing theme", o("display", `{"timezone":"UTC"}`)},
		{"display unknown field", o("display", `{"theme":"dark","timezone":"UTC","extra":1}`)},
		{"display duplicate field", o("display", `{"theme":"dark","theme":"light","timezone":"UTC"}`)},
		{"display null", o("display", "null")},
		{"display not an object", o("display", `"dark"`)},
		{"notifications missing sound", o("notifications", `{"fills":true}`)},
		{"notifications missing fills", o("notifications", `{"sound":true}`)},
		{"notifications unknown field", o("notifications", `{"fills":true,"sound":true,"extra":true}`)},
		{"notifications string bool", o("notifications", `{"fills":"true","sound":true}`)},
		{"notifications number bool", o("notifications", `{"fills":1,"sound":false}`)},
		{"notifications null bool", o("notifications", `{"fills":null,"sound":false}`)},
		{"notifications null", o("notifications", "null")},
		{"omitted horizon", omit("default_horizon_minutes")},
		{"omitted blacklist", omit("blacklist_ids")},
		{"omitted profit", omit("min_profit_per_slot")},
		{"omitted margin", omit("min_net_margin")},
		{"omitted display", omit("display")},
		{"omitted notifications", omit("notifications")},
		{"omitted version", omit("version")},
		{"string version", o("version", `"3"`)},
		{"fractional version", o("version", "3.5")},
		{"zero version", o("version", "0")},
		{"negative version", o("version", "-3")},
		{"overflowing version", o("version", "99999999999999999999")},
		{"unknown top-level field", o("updated_at_ms", "1")},
		{"available_horizons is read-only", o("available_horizons", "[15]")},
	}

	s, a, _ := twoPrefsAccounts(t)
	version := 3
	for _, tc := range ok {
		t.Run("ok/"+tc.name, func(t *testing.T) {
			rr := putPrefs(a, "/api/preferences", putPrefsBody(version, tc.over))
			if rr.Code != http.StatusOK {
				t.Fatalf("PUT = %d: %s", rr.Code, rr.Body.String())
			}
			version++
		})
	}
	// Reset to a known record, then prove every rejection leaves it alone.
	if rr := putPrefs(a, "/api/preferences", putPrefsBody(version, nil)); rr.Code != http.StatusOK {
		t.Fatalf("reset PUT = %d: %s", rr.Code, rr.Body.String())
	}
	version++
	before := getPrefs(t, a)
	for _, tc := range bad {
		t.Run("422/"+tc.name, func(t *testing.T) {
			// The table sends more writes than one budget admits.
			s.limits.prefsWrite = ratelimit.NewRegistry(preferencesWriteLimiterConfig)
			rr := putPrefs(a, "/api/preferences", putPrefsBody(version, tc.over))
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("PUT = %d, want 422: %s", rr.Code, rr.Body.String())
			}
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
			}
			if after := getPrefs(t, a); fmt.Sprint(after) != fmt.Sprint(before) {
				t.Errorf("record changed by a rejected PUT:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

func TestPutPreferencesRejectsMalformedEnvelopes(t *testing.T) {
	_, a, _ := twoPrefsAccounts(t)
	before := getPrefs(t, a)
	valid := putPrefsBody(3, nil)
	csrfHeaders := func(ct string) map[string]string {
		h := map[string]string{"X-CSRF-Token": a.csrfToken()}
		if ct != "" {
			h["Content-Type"] = ct
		}
		return h
	}
	for _, tc := range []struct {
		name, path, body, contentType string
		status                        int
	}{
		{"trailing JSON", "/api/preferences", valid + `{}`, "application/json", 422},
		{"trailing garbage", "/api/preferences", valid + ` x`, "application/json", 422},
		{"duplicate member", "/api/preferences", strings.Replace(valid, `"version":3`, `"version":3,"version":3`, 1), "application/json", 422},
		{"array body", "/api/preferences", `[]`, "application/json", 422},
		{"null body", "/api/preferences", `null`, "application/json", 422},
		{"empty body", "/api/preferences", ``, "application/json", 422},
		{"truncated body", "/api/preferences", valid[:len(valid)-3], "application/json", 422},
		{"no content type", "/api/preferences", valid, "", 422},
		{"form content type", "/api/preferences", valid, "application/x-www-form-urlencoded", 422},
		{"text content type", "/api/preferences", valid, "text/plain", 422},
		{"query string", "/api/preferences?user_id=" + string(prefsOwnerB), valid, "application/json", 422},
		{"oversized body", "/api/preferences", `{"blacklist_ids":[` + strings.Repeat("1,", 200000) + `1]}`, "application/json", 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := a.do(http.MethodPut, tc.path, []byte(tc.body), csrfHeaders(tc.contentType))
			if rr.Code != tc.status {
				t.Fatalf("PUT = %d, want %d: %s", rr.Code, tc.status, rr.Body.String())
			}
			if rr.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
			}
		})
	}
	if after := getPrefs(t, a); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("record changed by a rejected PUT:\nbefore %v\nafter  %v", before, after)
	}
}

func TestPutPreferencesAcceptsContentTypeParameters(t *testing.T) {
	_, a, _ := twoPrefsAccounts(t)
	rr := a.do(http.MethodPut, "/api/preferences", []byte(putPrefsBody(3, nil)),
		map[string]string{"X-CSRF-Token": a.csrfToken(), "Content-Type": "application/json; charset=utf-8"})
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT = %d: %s", rr.Code, rr.Body.String())
	}
}

func TestPutPreferencesOverBudgetIs429AndNeverReachesTheRepository(t *testing.T) {
	_, a, b := twoPrefsAccounts(t)
	// A second Browser session of Account A shares A's one budget.
	a2 := loginAs(t, a.s, "prefs-a@example.com")
	version := 3
	for i := 0; i < preferencesWriteLimiterConfig.Burst; i++ {
		c := a
		if i%2 == 1 {
			c = a2
		}
		if rr := putPrefs(c, "/api/preferences", putPrefsBody(version, nil)); rr.Code != http.StatusOK {
			t.Fatalf("write %d = %d: %s", i+1, rr.Code, rr.Body.String())
		}
		version++
	}
	for _, c := range []*authClient{a, a2} {
		rr := putPrefs(c, "/api/preferences", putPrefsBody(version, nil))
		if rr.Code != http.StatusTooManyRequests {
			t.Fatalf("over-budget PUT = %d, want 429: %s", rr.Code, rr.Body.String())
		}
		if rr.Header().Get("Retry-After") == "" || rr.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("headers = %v, want Retry-After and no-store", rr.Header())
		}
		if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "rate_limited" {
			t.Errorf("code = %q, want rate_limited", got)
		}
	}
	if v := getPrefs(t, a)["version"]; v != float64(version) {
		t.Errorf("version = %v, want %d (a 429 must not write)", v, version)
	}
	// Account B has its own budget, and reads are never charged.
	if rr := putPrefs(b, "/api/preferences", putPrefsBody(3, nil)); rr.Code != http.StatusOK {
		t.Errorf("Account B PUT = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

func TestPreferencesWriteBudgetRefillsAndForgetsIdleAccounts(t *testing.T) {
	s, _, _ := twoPrefsAccounts(t)
	now := time.Unix(1_700_000_000, 0)
	take := func(user string, at time.Time) bool {
		return s.takePreferencesWriteBudget(httptest.NewRecorder(), auth.UserID(user), at)
	}
	for i := 0; i < preferencesWriteLimiterConfig.Burst; i++ {
		if !take("u1", now) {
			t.Fatalf("write %d refused within the burst", i+1)
		}
	}
	if take("u1", now) {
		t.Fatal("write past the burst admitted")
	}
	if !take("u2", now) {
		t.Fatal("another Account refused by u1's spent budget")
	}
	if take("u1", now.Add(time.Second)) {
		t.Fatal("budget refilled after 1s; 30/min refills one token per 2s")
	}
	if !take("u1", now.Add(2*time.Second)) {
		t.Fatal("budget did not refill one token after 2s")
	}
	if got := s.limits.prefsWrite.Len(); got != 2 {
		t.Fatalf("entries = %d, want 2", got)
	}
	// Past the idle TTL, a different key's Take evicts both inactive entries.
	take("u3", now.Add(preferencesWriteLimiterConfig.IdleTTL+time.Minute))
	if got := s.limits.prefsWrite.Len(); got != 1 {
		t.Errorf("entries after idle expiry = %d, want 1", got)
	}
}
