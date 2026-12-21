package e2e

// Character detection through a Plugin authorized by the real loopback PKCE
// flow, against the compiled `flip web` over HTTPS: the first Character links
// automatically, a relogin resumes it, a rename keeps it, a different later
// Character needs confirmation, and each live answer has exactly the shape
// the Plugin's DTO reads (runelite-plugin/src/test/resources/contract). The
// account hash never appears in a response or in the process's output.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const e2eDetectedHash = "7364519283746501928"

func detectAsPlugin(t *testing.T, proc *harness.WebProcess, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/character-detections", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("POST /api/character-detections: %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

func e2eDetectionBody(hash, name, membership string) string {
	nameJSON := "null"
	if name != "" {
		nameJSON = fmt.Sprintf("%q", name)
	}
	return fmt.Sprintf(`{"account_hash":%q,"profile_type":"standard","display_name":%s,"membership":%q}`, hash, nameJSON, membership)
}

func TestWebPluginDetectsTheFirstCharacterAndAsksToConfirmTheNext(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")

	responseFixtures := []map[string]any{
		decodeContractObject(t, "character-detection-response.json", pluginContractBody(t, "character-detection-response.json")),
		decodeContractObject(t, "character-detection-response-inactive.json", pluginContractBody(t, "character-detection-response-inactive.json")),
		decodeContractObject(t, "character-detection-response-cooldown.json", pluginContractBody(t, "character-detection-response-cooldown.json")),
		decodeContractObject(t, "character-detection-response-confirmation.json", pluginContractBody(t, "character-detection-response-confirmation.json")),
	}
	var characterFixtures []map[string]any
	for _, f := range responseFixtures {
		if c, ok := f["character"].(map[string]any); ok {
			characterFixtures = append(characterFixtures, c)
		}
	}
	var bodies []string
	detect := func(what, body string) map[string]any {
		t.Helper()
		status, raw := detectAsPlugin(t, proc, token, body)
		bodies = append(bodies, raw)
		if status != http.StatusOK {
			t.Fatalf("%s = %d: %s", what, status, raw)
		}
		live := decodeContractObject(t, what, []byte(raw))
		requireShapeOfFixtures(t, what, live, responseFixtures...)
		if c, ok := live["character"].(map[string]any); ok {
			requireShapeOfFixtures(t, what+" character", c, characterFixtures...)
		}
		return live
	}

	// The Plugin's own fixture request is the first login.
	first := detect("first detection", string(pluginContractBody(t, "character-detection-request.json")))
	character, _ := first["character"].(map[string]any)
	if first["outcome"] != "assigned" || character == nil || character["is_primary"] != true ||
		character["access"] != "active" || character["slot_kind"] != "free" || character["display_label"] != "Zezima" {
		t.Fatalf("first detection = %v, want the linked, Primary, assigned Character", first)
	}
	id := character["character_id"]

	relogin := detect("relogin", e2eDetectionBody(e2eDetectedHash, "Zezima", "member"))
	renamed := detect("rename", e2eDetectionBody(e2eDetectedHash, "Zezima Two", "f2p"))
	for what, live := range map[string]map[string]any{"relogin": relogin, "rename": renamed} {
		c, _ := live["character"].(map[string]any)
		if live["outcome"] != "assigned" || c == nil || c["character_id"] != id {
			t.Errorf("%s = %v, want the same assigned Character %v", what, live, id)
		}
	}
	if c, _ := renamed["character"].(map[string]any); c != nil && (c["display_label"] != "Zezima Two" || c["membership"] != "f2p") {
		t.Errorf("rename = %v, want the new label and membership", c)
	}

	alt := detect("a different Character", e2eDetectionBody("1002", "Alt", "f2p"))
	if alt["outcome"] != "confirmation_needed" || alt["character"] != nil || alt["website_path"] == nil {
		t.Errorf("a different Character = %v, want confirmation_needed with a website action", alt)
	}

	// A released assignment leaves the Character linked but inactive, and
	// detecting it does not restore the assignment.
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE character_assignments SET ended_at_ms = assigned_at_ms + 1 WHERE character_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for range 2 {
		inactive := detect("an inactive Character", e2eDetectionBody(e2eDetectedHash, "", "unknown"))
		if c, _ := inactive["character"].(map[string]any); inactive["outcome"] != "inactive" || c == nil ||
			c["character_id"] != id || c["access"] != "unassigned" || inactive["website_path"] == nil {
			t.Errorf("a released Character = %v, want it inactive and unassigned with a website action", inactive)
		}
	}

	// Another Account binds the same game identity to a Character of its own.
	other := issuePluginBearer(t, proc, previewMailB, "trades:read")
	status, raw := detectAsPlugin(t, proc, other, e2eDetectionBody(e2eDetectedHash, "Zezima", "member"))
	bodies = append(bodies, raw)
	otherLive := decodeContractObject(t, "other Account", []byte(raw))
	if c, _ := otherLive["character"].(map[string]any); status != http.StatusOK || otherLive["outcome"] != "assigned" || c == nil || c["character_id"] == id {
		t.Errorf("another Account's first detection = %d %s, want its own assigned Character", status, raw)
	}

	for _, refused := range []struct{ body, code string }{
		{`{"account_hash":"-1","profile_type":"standard","display_name":null,"membership":"member"}`, "invalid_account_hash"},
		{`{"account_hash":"0` + e2eDetectedHash + `","profile_type":"standard","display_name":null,"membership":"member"}`, "invalid_account_hash"},
		{`{"account_hash":"` + e2eDetectedHash + `","profile_type":"deadman","display_name":null,"membership":"member"}`, "unsupported_profile_type"},
	} {
		status, raw := detectAsPlugin(t, proc, token, refused.body)
		bodies = append(bodies, raw)
		if status != http.StatusUnprocessableEntity || !strings.Contains(raw, `"`+refused.code+`"`) {
			t.Errorf("%s = %d %s, want 422 %s", refused.body, status, raw, refused.code)
		}
	}

	for _, body := range bodies {
		if strings.Contains(body, e2eDetectedHash) {
			t.Errorf("a response carries the account hash: %s", body)
		}
	}
	if strings.Contains(proc.Output(), e2eDetectedHash) {
		t.Errorf("the process output carries the account hash:\n%s", proc.Output())
	}
}
