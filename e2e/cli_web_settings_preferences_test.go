package e2e

// Issue #190: the server behavior the Personal preferences page at /settings
// relies on, against the compiled `flip web` over real HTTPS -- and the
// producer of web/tests/fixtures/preferences-responses.json, which
// web/tests/settings.pw.js imports instead of hand-written literals
// (page_fixtures_test.go). Regenerate the file with
//
//	cd e2e && go test . -run TestWebSettingsPreferences -update
//
// What the page needs from the server, pinned here:
//   - GET /api/preferences returns every editable field, the version, the
//     advertised tiers and the notifications the page sends back unchanged;
//   - a complete PUT at the loaded version is answered with the stored
//     document at version+1 -- the page adopts it as the new truth;
//   - two Browser sessions that loaded the same version: once one saves, the
//     other's save at that version is a 409 that changes nothing, a fresh GET
//     shows the first session's values, and resubmitting against the new
//     version succeeds;
//   - an invalid timezone is the server's own 422, changing nothing;
//   - a second Account's preferences carry its own theme and timezone, which
//     the page must never show for the first;
//   - no save runs a Recommendation.
//
// The Accounts carry fixed ids and FLIP_NOW freezes every time, so only the
// CSRF token varies between runs. The market API is gated shut, so no market
// fetch can complete either.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	settingsUser       = "19019019-0190-4190-8190-000000000190"
	settingsEmail      = "settings@example.com"
	settingsOtherUser  = "19019019-0190-4190-8190-0000000001a0"
	settingsOtherEmail = "settings-other@example.com"
)

// settingsSaved is what the first session saves over the seeded version 3.
const settingsSaved = `{"default_horizon_minutes":480,"members":false,"blacklist_ids":[4151,561],` +
	`"min_profit_per_slot":25000,"min_net_margin":0.05,` +
	`"display":{"theme":"dark","timezone":"America/New_York"},` +
	`"notifications":{"fills":true,"sound":false},"version":3}`

// settingsStale is the second session's attempt, also based on version 3.
const settingsStale = `{"default_horizon_minutes":240,"members":true,"blacklist_ids":[4151,2],` +
	`"min_profit_per_slot":1500,"min_net_margin":0.02,` +
	`"display":{"theme":"light","timezone":"Europe/London"},` +
	`"notifications":{"fills":true,"sound":false},"version":%s}`

func TestWebSettingsPreferencesServeWhatThePageReliesOn(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	def := 240
	w.WriteConfig(t, harness.Config{TradeHorizonMinutes: []int{240, 480}, DefaultTradeHorizonMinutes: &def})
	seedLoginFixture(t, w, settingsUser, settingsEmail, "active", true)
	seedLoginFixture(t, w, settingsOtherUser, settingsOtherEmail, "active", true)
	w.SeedPreferences(t, []harness.Preferences{
		{
			UserID: settingsUser, Version: 3, DefaultHorizonMinutes: 240, Members: true,
			BlacklistIDsJSON: `[4151]`, MinProfitPerSlot: 1000, MinNetMargin: 0.01,
			DisplayJSON:       `{"theme":"system","timezone":"UTC"}`,
			NotificationsJSON: `{"fills":true,"sound":false}`, UpdatedAtMs: 1_700_000_000_000,
		},
		{
			UserID: settingsOtherUser, Version: 7, DefaultHorizonMinutes: 480, Members: false,
			BlacklistIDsJSON: `[]`, DisplayJSON: `{"theme":"light","timezone":"Asia/Tokyo"}`,
			NotificationsJSON: `{"fills":false,"sound":true}`, UpdatedAtMs: 1_700_000_100_000,
		},
	})
	shut := make(chan struct{})
	t.Cleanup(func() { close(shut) })
	proc := startRecommendationsWeb(t, w, gatedWiki(t, harness.NewFakeWiki(t, "testdata/wiki"), shut).URL)
	live := newPageFixtures("preferences-responses.json", map[string]string{"csrf_token": "fixture-csrf-token"})

	first := loggedInClient(t, proc, settingsEmail)
	second := loggedInClient(t, proc, settingsEmail)
	resp, raw := e2eGetJSON(t, first, proc.BaseURL, "/api/me")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"user_id":"`+settingsUser+`"`) {
		t.Fatalf("GET /api/me = %d %s", resp.StatusCode, raw)
	}
	live.record(t, "me", resp.StatusCode, raw)
	resp, raw = e2eGetJSON(t, first, proc.BaseURL, "/api/auth/csrf")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/auth/csrf = %d %s", resp.StatusCode, raw)
	}
	live.record(t, "csrf", resp.StatusCode, raw)
	for _, path := range []string{"/settings", "/settings?from=workspace"} {
		req, err := http.NewRequest(http.MethodGet, proc.BaseURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/html")
		resp, err := first.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(body, `id="root"`) {
			t.Fatalf("verified navigate %s = %d, want the app shell: %s", path, resp.StatusCode, body)
		}
	}

	// -- load: both sessions read the same version ---------------------------
	const loaded = `"version":3`
	resp, raw = e2eGetJSON(t, first, proc.BaseURL, "/api/preferences")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, loaded) || !strings.Contains(raw, `"available_horizons":[240,480]`) ||
		!strings.Contains(raw, `"blacklist_ids":[4151]`) || !strings.Contains(raw, `"notifications":{"fills":true,"sound":false}`) {
		t.Fatalf("GET /api/preferences = %d %s, want version 3 of [240,480]", resp.StatusCode, raw)
	}
	live.record(t, "preferences", resp.StatusCode, raw)
	if resp, again := e2eGetJSON(t, second, proc.BaseURL, "/api/preferences"); resp.StatusCode != http.StatusOK || again != raw {
		t.Fatalf("second session GET = %d %s, want the same document as the first", resp.StatusCode, again)
	}

	// -- 422: the server's own validation changes nothing --------------------
	invalid := strings.Replace(settingsSaved, `"America/New_York"`, `"Mars/Olympus"`, 1)
	resp, raw = putPreferences(t, first, proc.BaseURL, invalid, "", "application/json")
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(raw, "timezone") {
		t.Fatalf("invalid timezone PUT = %d %s, want a 422 naming the timezone", resp.StatusCode, raw)
	}
	live.record(t, "preferences_invalid", resp.StatusCode, raw)

	// -- save: the response is the stored document at version 4 -------------
	resp, raw = putPreferences(t, first, proc.BaseURL, settingsSaved, "", "application/json")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"version":4`) ||
		!strings.Contains(raw, `"display":{"theme":"dark","timezone":"America/New_York"}`) ||
		!strings.Contains(raw, `"blacklist_ids":[4151,561]`) {
		t.Fatalf("PUT = %d %s, want the saved document at version 4", resp.StatusCode, raw)
	}
	saved := raw
	live.record(t, "preferences_saved", resp.StatusCode, raw)

	// -- conflict: the other session's save at version 3 is refused ----------
	resp, raw = putPreferences(t, second, proc.BaseURL, strings.Replace(settingsStale, "%s", "3", 1), "", "application/json")
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale PUT = %d %s, want 409", resp.StatusCode, raw)
	}
	live.record(t, "preferences_conflict", resp.StatusCode, raw)
	resp, raw = e2eGetJSON(t, second, proc.BaseURL, "/api/preferences")
	if resp.StatusCode != http.StatusOK || raw != saved {
		t.Fatalf("GET after the 409 = %d %s, want exactly the first session's saved document %s", resp.StatusCode, raw, saved)
	}
	live.record(t, "preferences_current", resp.StatusCode, raw)

	// -- resubmit: the reviewed attempt against the new version --------------
	resp, raw = putPreferences(t, second, proc.BaseURL, strings.Replace(settingsStale, "%s", "4", 1), "", "application/json")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"version":5`) ||
		!strings.Contains(raw, `"display":{"theme":"light","timezone":"Europe/London"}`) {
		t.Fatalf("resubmitted PUT = %d %s, want the attempt saved at version 5", resp.StatusCode, raw)
	}
	live.record(t, "preferences_resaved", resp.StatusCode, raw)

	// -- another Account in the same browser has its own display -------------
	other := loggedInClient(t, proc, settingsOtherEmail)
	resp, raw = e2eGetJSON(t, other, proc.BaseURL, "/api/me")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"user_id":"`+settingsOtherUser+`"`) {
		t.Fatalf("other GET /api/me = %d %s", resp.StatusCode, raw)
	}
	live.record(t, "me_other", resp.StatusCode, raw)
	resp, raw = e2eGetJSON(t, other, proc.BaseURL, "/api/preferences")
	if resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"display":{"theme":"light","timezone":"Asia/Tokyo"}`) {
		t.Fatalf("other GET /api/preferences = %d %s", resp.StatusCode, raw)
	}
	live.record(t, "preferences_other", resp.StatusCode, raw)

	// Saving preferences never ran a Recommendation.
	if recs, suggestions := countRecommendationRows(t, w); recs != 0 || suggestions != 0 {
		t.Errorf("preferences saves wrote %d Recommendations and %d Suggestions", recs, suggestions)
	}

	live.require(t)
}
