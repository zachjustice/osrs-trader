package e2e

// The Plugin sends its ledger traffic under the Character its
// detection resolved, against the compiled `flip web` over HTTPS. A Plugin
// detects its first Character, uploads an Offer and its Observation under
// it and reads its slots, last buy price and Flips there; every answer names
// that Character, which is what the Plugin holds each response to. Another
// Account's Plugin reaching the same Character path is the 404 an unknown
// Character gets.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func pluginCall(t *testing.T, baseURL, token, method, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, baseURL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

func TestWebPluginLedgerGoesUnderItsDetectedCharacter(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")
	other := issuePluginBearer(t, proc, previewMailB, "")

	status, raw := detectAsPlugin(t, proc, token, e2eDetectionBody(e2eDetectedHash, "Zezima", "member"))
	var detection struct {
		Outcome   string `json:"outcome"`
		Character *struct {
			CharacterID string `json:"character_id"`
		} `json:"character"`
	}
	if err := json.Unmarshal([]byte(raw), &detection); status != http.StatusOK || err != nil ||
		detection.Outcome != "assigned" || detection.Character == nil {
		t.Fatalf("first detection = %d: %s (%v)", status, raw, err)
	}
	character := detection.Character.CharacterID
	scope := "/api/characters/" + character

	parent := e2eParent("scoped-1", "BUYING", 0, map[string]any{"posted_at_ms": 100, "slot": 1})
	steps := []struct {
		what, method, suffix, body string
	}{
		{"offer upload", http.MethodPost, "/offers", e2eParentUploadBody(parent)},
		{"observation batch", http.MethodPost, "/offer-observations", e2eObservationBatch("scoped-batch",
			[]map[string]any{parent}, e2eObservation("scoped-ev-1", "scoped-1", 0, 100, 0, "BUYING", "posted"))},
		{"slots", http.MethodGet, "/slots", ""},
		{"last buy price", http.MethodGet, "/last-buy/561", ""},
		{"flips", http.MethodGet, "/flips", ""},
	}
	answers := map[string]map[string]any{}
	for _, step := range steps {
		status, raw := pluginCall(t, proc.BaseURL, token, step.method, scope+step.suffix, step.body)
		if status != http.StatusOK {
			t.Fatalf("%s %s = %d: %s", step.method, scope+step.suffix, status, raw)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatalf("%s: %v: %s", step.what, err, raw)
		}
		if body["character_id"] != character {
			t.Errorf("%s character_id = %v, want the requested %s", step.what, body["character_id"], character)
		}
		answers[step.what] = body
	}
	if acked, _ := answers["observation batch"]["acknowledged_event_ids"].([]any); len(acked) != 1 || acked[0] != "scoped-ev-1" {
		t.Errorf("observation acknowledgement = %v, want scoped-ev-1", answers["observation batch"])
	}
	slots, _ := answers["slots"]["slots"].([]any)
	if len(slots) != 8 {
		t.Fatalf("slots = %v, want eight", answers["slots"])
	}
	occupants, _ := slots[1].(map[string]any)["offers"].([]any)
	if len(occupants) != 1 || occupants[0].(map[string]any)["uuid"] != "scoped-1" {
		t.Errorf("slot 1 = %v, want the Offer uploaded under this Character", slots[1])
	}

	for _, step := range steps {
		status, raw := pluginCall(t, proc.BaseURL, other, step.method, scope+step.suffix, step.body)
		if status != http.StatusNotFound || strings.Contains(raw, "scoped-1") {
			t.Errorf("another Account's %s under this Character = %d: %s, want 404", step.what, status, raw)
		}
		if step.suffix == "/flips" {
			missing, body := pluginCall(t, proc.BaseURL, other, step.method,
				"/api/characters/5adb2f9a-02d6-4e2a-bc45-23e5f018c535/flips", "")
			if missing != status || body != raw {
				t.Errorf("unknown Character = %d %q, foreign Character = %d %q", missing, body, status, raw)
			}
		}
	}
}
