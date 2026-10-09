package e2e

// Local mode is gone (issue #205): `flip web` has one authenticated surface and
// the retired FLIP_WEB_LOCAL_USER_ID is refused (TestWebRefusesTheRemovedLocalUserSetting).
// This file keeps the negative guards: the Plugin-shaped routes and request
// bodies local mode served are not served by the production server.

import (
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

func TestRunCommandRemoved(t *testing.T) {
	w := harness.NewWorkdir(t)
	result := w.RunRaw(t, "", 0, "run", "--live")
	if result.ExitCode == 0 || !strings.Contains(result.Stderr, "unknown command") {
		t.Fatalf("removed run command: exit=%d stderr=%q", result.ExitCode, result.Stderr)
	}
}

// shippedObservationBatch is the removed pre-login Plugin's observation batch
// exactly as its Gson transport serialized it: abbreviated Parents with no
// origin, and null members omitted rather than sent as null.
const shippedObservationBatch = `{"batch_id":"shipped-1","sent_at_ms":5000,` +
	`"offers":[{"uuid":"shipped-offer","item_id":554,"item_name":"Fire rune","is_buy":true,"price":6,"qty_filled":20,"qty_total":100,"slot":1,"state":"BUYING","posted_at_ms":1000,"spent":120}],` +
	`"observations":[{"event_id":"shipped-e0","offer_uuid":"shipped-offer","offer_seq":0,"observed_at_ms":1000,"qty_filled":0,"state":"BUYING","kind":"posted"},` +
	`{"event_id":"shipped-e1","offer_uuid":"shipped-offer","offer_seq":1,"observed_at_ms":2000,"qty_filled":20,"spent":120,"state":"BUYING","kind":"fill_change"}]}`

// TestAuthenticatedServerHasNoLocalPluginRoutes pins that the local-mode
// handlers are gone. A fully verified, signed-in Browser on the production
// HTTPS server gets no recommendations shortlist -- GET /api/recommendations is
// answered exactly as a path that was never registered -- and the quote and
// decisions routes refuse the local-mode requests, rather than serving the
// Plugin-shaped payloads local mode served.
func TestAuthenticatedServerHasNoLocalPluginRoutes(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, ledgerUserA, ledgerEmailA, "active", true)
	proc := w.StartWeb(t, nil)
	if resp := e2eLogin(t, proc, ledgerEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}

	get := func(path string) (int, string) {
		t.Helper()
		resp, err := proc.Client.Get(proc.BaseURL + path)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readAndClose(t, resp)
	}
	unknownStatus, unknownBody := get("/api/never-registered?gold=1000000&horizon=480")
	if unknownStatus != http.StatusUnauthorized {
		t.Fatalf("unregistered path = %d: %s, want 401", unknownStatus, unknownBody)
	}
	status, body := get("/api/recommendations?gold=1000000&horizon=480")
	if status != unknownStatus || body != unknownBody {
		t.Fatalf("GET /api/recommendations = %d: %s, want it answered like an unregistered path (%d: %s)",
			status, body, unknownStatus, unknownBody)
	}

	// The authenticated quote takes gold and slots too (issue #161), so the
	// removed local-mode request is refused as incomplete, never answered with
	// the Plugin-shaped payload.
	status, body = get("/api/quote/561?horizon=480")
	if status != http.StatusUnprocessableEntity || strings.Contains(body, `"item_id"`) {
		t.Fatalf("GET /api/quote = %d: %s, want the local-mode request refused with 422", status, body)
	}

	token := e2eCSRFToken(t, proc.Client, proc.BaseURL)
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/decisions",
		strings.NewReader(`{"run_id":1,"item_id":555,"action":"skip","buy":1,"sell":2,"qty":3,"net_unit":1.5}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	req.Header.Set("Referer", proc.BaseURL+"/")
	resp, err := proc.Client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	// The local-mode body (run_id, no decision_id) is not this route's
	// contract: the authenticated route refuses it before anything is written.
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity || strings.Contains(body, "recorded") {
		t.Fatalf("POST /api/decisions = %d: %s, want the local-mode body refused with 422", resp.StatusCode, body)
	}
}
