package e2e

// The server behavior the /account/sessions and /account/devices
// pages rely on, against the compiled `flip web` over real HTTPS -- and the
// producer of web/tests/fixtures/account-sessions-responses.json, which
// web/tests/sessions.pw.js imports instead of hand-written literals
// (page_fixtures_test.go). Regenerate the file with
//
//	cd e2e && go test . -run TestWebAccountSessions -update
//
// Pinned here: one Account's session list shows two Browser sessions (one
// current) and a Plugin session labelled with its Linked device's untrusted
// name; revoking another session leaves the rest; a repeated revocation is a
// non-disclosing 404; revoking the Linked device ends its Plugin session but
// keeps the device listed as revoked, and revoking it again is the same 404;
// revoking the current Browser session ends it; signing out everywhere
// answers a failed write and then success. No body carries a token, digest
// or family internal.
//
// Session and device ids and every timestamp differ on each run, so they are
// recorded as fixed stand-ins (stabilizeAccountBody).

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const accountSessionsDeviceName = `Laptop <img src=x onerror=alert(1)>`

// stabilizeAccountBody replaces each real id in body with its stand-in and
// each *_ms member with a value fixed by its position in the response (lists
// are ordered by stand-in id), so the recorded fixture is the same on every
// run.
func stabilizeAccountBody(t *testing.T, body string, ids map[string]string) string {
	t.Helper()
	if strings.TrimSpace(body) == "" {
		return body
	}
	for real, stand := range ids {
		body = strings.ReplaceAll(body, real, stand)
	}
	var decoded any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("response is not JSON: %v: %s", err, body)
	}
	const base, hour, day = int64(1_800_000_000_000), int64(3_600_000), int64(86_400_000)
	offsets := map[string]int64{"created_at_ms": 0, "last_seen_at_ms": 10 * 60_000, "revoked_at_ms": 20 * 60_000, "expires_at_ms": 30 * day}
	var walk func(v any, index int64)
	walk = func(v any, index int64) {
		switch x := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for key := range x {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if offset, ok := offsets[key]; ok && x[key] != nil {
					x[key] = base + index*hour + offset
					continue
				}
				walk(x[key], index)
			}
		case []any:
			// Equal creation times can order sessions either way from run to
			// run, so the fixture fixes the order by stand-in id.
			sort.SliceStable(x, func(i, k int) bool {
				a, _ := x[i].(map[string]any)["id"].(string)
				b, _ := x[k].(map[string]any)["id"].(string)
				return a < b
			})
			for i := range x {
				walk(x[i], int64(len(x)-i))
			}
		}
	}
	walk(decoded, 1)
	out, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestWebAccountSessionsAndDevicesPages(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	live := newPageFixtures("account-sessions-responses.json", nil)

	current := followingWebClient(t)
	if resp := e2eLoginClient(t, current, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	token := issuePluginBearerFrom(t, proc, current, pluginBearerRequest{email: previewMailA, deviceName: accountSessionsDeviceName})
	other := independentWebClient(t)
	if resp := e2eLoginClient(t, other, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("second login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}

	currentID := e2eCurrentSessionID(t, current, proc.BaseURL)
	ids := map[string]string{
		currentID: "session-browser-current",
		e2eCurrentSessionID(t, other, proc.BaseURL): "session-browser-other",
	}
	_, listed, _ := e2eListSessions(t, current, proc.BaseURL)
	var pluginSession, deviceID string
	for _, s := range listed.Sessions {
		if s.Kind == "plugin" {
			pluginSession, deviceID = s.ID, *s.DeviceID
		}
	}
	if pluginSession == "" {
		t.Fatalf("sessions = %+v, want a Plugin session", listed.Sessions)
	}
	ids[pluginSession] = "session-plugin"
	ids[deviceID] = "device-laptop"

	get := func(name, path string) string {
		t.Helper()
		resp, err := current.Get(proc.BaseURL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, resp.StatusCode, body)
		}
		live.record(t, name, resp.StatusCode, stabilizeAccountBody(t, body, ids))
		return body
	}
	revoke := func(name string, do func() *http.Response, want int) {
		t.Helper()
		resp := do()
		body := readAndClose(t, resp)
		if resp.StatusCode != want {
			t.Fatalf("%s = %d, want %d: %s", name, resp.StatusCode, want, body)
		}
		live.record(t, name, resp.StatusCode, stabilizeAccountBody(t, body, ids))
	}
	deleteSession := func(client *http.Client, id string) func() *http.Response {
		return func() *http.Response { return e2eDeleteSession(t, client, proc.BaseURL, id) }
	}
	deleteDevice := func(id string) func() *http.Response {
		return func() *http.Response { return e2eDeleteDevice(t, current, proc.BaseURL, id) }
	}

	sessionsBody := get("sessions", "/api/sessions")
	get("devices", "/api/devices")
	for _, secret := range []string{token, "token", "digest", "hash", "family"} {
		if strings.Contains(strings.ToLower(sessionsBody), secret) {
			t.Errorf("GET /api/sessions carries %q: %s", secret, sessionsBody)
		}
	}

	// Another Browser session: revoked once, then gone.
	otherID := e2eCurrentSessionID(t, other, proc.BaseURL)
	revoke("session_revoked", deleteSession(current, otherID), http.StatusNoContent)
	revoke("session_gone", deleteSession(current, otherID), http.StatusNotFound)
	get("sessions_after_session_revoke", "/api/sessions")

	// The Linked device: its Plugin session ends, the device stays listed.
	revoke("device_revoked", deleteDevice(deviceID), http.StatusNoContent)
	revoke("device_gone", deleteDevice(deviceID), http.StatusNotFound)
	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("bearer after device revoke = %d: %s", status, body)
	}
	get("sessions_after_device_revoke", "/api/sessions")
	get("devices_after_device_revoke", "/api/devices")

	// The current Browser session ends itself.
	revoke("current_session_revoked", deleteSession(current, currentID), http.StatusNoContent)
	if resp, err := current.Get(proc.BaseURL + "/api/me"); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/me after revoking the current session = %v, %v, want 401", resp, err)
	}

	// Signing out everywhere: a failed write the page must report as
	// changing nothing, then the success that ends this browser too.
	signingOut := independentWebClient(t)
	if resp := e2eLoginClient(t, signingOut, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("third login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_sign_out BEFORE INSERT ON security_events
		WHEN NEW.event_type = 'account.signed_out_everywhere'
		BEGIN SELECT RAISE(FAIL, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	signOut := func() *http.Response { return e2eSignOutEverywhere(t, signingOut, proc.BaseURL, true) }
	revoke("sign_out_everywhere_failed", signOut, http.StatusInternalServerError)
	if _, err := db.Exec(`DROP TRIGGER fail_sign_out`); err != nil {
		t.Fatal(err)
	}
	revoke("signed_out_everywhere", signOut, http.StatusNoContent)
	live.require(t)
}
