package e2e

// Confirming an additional Character against the compiled `flip web` over
// HTTPS, and the producer of web/tests/fixtures/character-connection-responses.json.
// Regenerate it with
//
//	cd e2e && go test . -run TestWebConfirmsAnAdditionalCharacterOnTheWebsite -update
//
// A Plugin authorized by the real PKCE flow detects a second Character and is
// handed a pending connection; the owner's verified Browser reads and
// confirms it, as Inactive while the free slot is held and as assigned once
// it is open. A revisited confirmation keeps its recorded outcome while its
// Character carries current access. A free replacement naming a holder no longer on the free slot
// links nothing. Another Account, an anonymous caller and the Plugin bearer are
// all refused, and neither the account hash nor a handle reaches a response
// body or the process output.

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func TestWebConfirmsAnAdditionalCharacterOnTheWebsite(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	live := newPageFixtures("character-connection-responses.json", nil)
	token := issuePluginBearer(t, proc, previewMailA, "")

	detect := func(hash, name, membership string) map[string]any {
		t.Helper()
		status, raw := detectAsPlugin(t, proc, token, e2eDetectionBody(hash, name, membership))
		if status != http.StatusOK {
			t.Fatalf("detection = %d: %s", status, raw)
		}
		return decodeContractObject(t, "detection", []byte(raw))
	}
	pending := func(hash, name, membership string) string {
		t.Helper()
		got := detect(hash, name, membership)
		handle, _ := got["connection_handle"].(string)
		path, _ := got["website_path"].(string)
		if got["outcome"] != "confirmation_needed" || handle == "" || path != "/characters/confirm?connection="+url.QueryEscape(handle) {
			t.Fatalf("detection of an unlinked Character = %v, want a pending connection and its confirmation page", got)
		}
		return handle
	}
	main, _ := detect(e2eDetectedHash, "Zezima", "member")["character"].(map[string]any)
	if main == nil {
		t.Fatal("the first detection linked no Character")
	}
	characterIDs := map[string]string{main["character_id"].(string): "character-main"}
	alt := pending("1002", "Alt", "f2p")
	again := pending("1002", "Alt", "f2p")

	login := func(email string) *http.Client {
		t.Helper()
		client := followingWebClient(t)
		resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", email, resp.StatusCode, body)
		}
		return client
	}
	var bodies []string
	send := func(client *http.Client, method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, proc.BaseURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if method == http.MethodPost || method == http.MethodPut || method == http.MethodDelete {
			req.Header.Set("X-CSRF-Token", e2eCSRFToken(t, client, proc.BaseURL))
			req.Header.Set("Referer", proc.BaseURL+"/characters/confirm")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		answer := readAndClose(t, resp)
		bodies = append(bodies, answer)
		return resp.StatusCode, answer
	}
	read := func(client *http.Client, handle string) (int, string) {
		return send(client, http.MethodGet, "/api/character-connections/"+handle, "")
	}
	confirm := func(client *http.Client, handle string) (int, string) {
		return send(client, http.MethodPost, "/api/character-connections/"+handle+"/confirm", "")
	}
	// Link and expiry times differ on every run, and so do Character ids, so
	// the fixture records fixed stand-ins.
	stabilize := func(body string) string {
		for member, value := range map[string]string{"linked_at_ms": "1800000000000",
			"membership_observed_at_ms": "1800000600000", "expires_at_ms": "1800001800000",
			"cooldown_ends_at_ms": "1802592000000", "reassignment_deadline_ms": "1802592000000"} {
			body = regexp.MustCompile(`"`+member+`":\d+`).ReplaceAllString(body, `"`+member+`":`+value)
		}
		for actual, stable := range characterIDs {
			body = strings.ReplaceAll(body, `"`+actual+`"`, `"`+stable+`"`)
		}
		return regexp.MustCompile(`"slot_id":"[0-9a-f-]{36}"`).ReplaceAllString(body, `"slot_id":"free-slot"`)
	}
	record := func(name string, status int, body string, want int, fragments ...string) {
		t.Helper()
		if status != want {
			t.Fatalf("%s = %d: %s", name, status, body)
		}
		for _, fragment := range fragments {
			if !strings.Contains(body, fragment) {
				t.Errorf("%s lacks %s: %s", name, fragment, body)
			}
		}
		live.record(t, name, status, stabilize(body))
	}

	owner := login(previewMailA)
	other := login(previewMailB)
	status, body := read(other, alt)
	record("unavailable", status, body, http.StatusNotFound, `"connection_unavailable"`)
	if status, foreign := confirm(other, alt); status != http.StatusNotFound || foreign != body {
		t.Errorf("another Account confirming = %d %s, want the same refusal %s", status, foreign, body)
	}

	status, body = read(owner, alt)
	record("pending-inactive", status, body, http.StatusOK, `"status":"pending"`, `"display_label":"Alt"`,
		`"membership":"f2p"`, `"outcome":"inactive"`, `"character":null`, `"slots_assigned":1`)
	status, confirmed := confirm(owner, alt)
	altCharacter, _ := decodeContractObject(t, "confirmed Alt", []byte(confirmed))["character"].(map[string]any)
	characterIDs[altCharacter["character_id"].(string)] = "character-alt"
	record("confirmed-inactive", status, confirmed, http.StatusOK, `"status":"confirmed"`, `"outcome":"inactive"`,
		`"access":"no_capacity"`, `"is_primary":false`)
	if status, retry := confirm(owner, alt); status != http.StatusOK || retry != confirmed {
		t.Errorf("a retried confirmation = %d %s, want the original %s", status, retry, confirmed)
	}
	status, body = read(owner, again)
	record("conflict", status, body, http.StatusConflict, `"connection_conflict"`)

	// A free replacement previewed against a holder no longer on the free
	// slot, here Inactive Alt, links nothing.
	charlie := pending("1004", "Charlie", "member")
	status, body = send(owner, http.MethodPost, "/api/character-connections/"+charlie+"/confirm",
		`{"choice":"free_replace","replaces":"`+altCharacter["character_id"].(string)+`"}`)
	record("free-slot-changed", status, body, http.StatusConflict, `"code":"free_slot_changed"`)
	if status, body := read(owner, charlie); status != http.StatusOK || !strings.Contains(body, `"status":"pending"`) {
		t.Errorf("the refused connection = %d %s, want it still pending", status, body)
	}

	// With the free slot released, the next confirmed Character takes it.
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE character_assignments SET ended_at_ms = assigned_at_ms + 1 WHERE character_id = ?`,
		main["character_id"]); err != nil {
		t.Fatal(err)
	}
	db.Close()
	bravo := pending("1003", "", "unknown")
	status, body = read(owner, bravo)
	record("pending-assigned", status, body, http.StatusOK, `"outcome":"assigned"`, `"display_label":"Unnamed character"`)
	status, body = confirm(owner, bravo)
	bravoCharacter, _ := decodeContractObject(t, "confirmed Bravo", []byte(body))["character"].(map[string]any)
	characterIDs[bravoCharacter["character_id"].(string)] = "character-bravo"
	record("confirmed-assigned", status, body, http.StatusOK, `"outcome":"assigned"`, `"access":"active"`, `"slot_kind":"free"`)
	if got := detect("1003", "Bravo", "member"); got["outcome"] != "assigned" {
		t.Errorf("detecting the confirmed Character = %v, want it assigned", got)
	}
	// Seed paid capacity in the disposable journal, then record the actual
	// response the paid preview consumes.
	db = harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms)
		VALUES ('paid-slot', ?, 'purchased', 2)`, previewOwnerA); err != nil {
		t.Fatal(err)
	}
	db.Close()
	altID, _ := altCharacter["character_id"].(string)
	status, body = send(owner, http.MethodPut, "/api/characters/"+altID+"/assignment", `{"choice":"assign"}`)
	if status != http.StatusOK {
		t.Fatalf("initial paid assignment = %d: %s", status, body)
	}
	// A revisited confirmation keeps its recorded outcome and names the
	// Character's access as it stands now.
	status, body = read(owner, alt)
	record("confirmed-inactive-now-active", status, body, http.StatusOK, `"status":"confirmed"`,
		`"outcome":"inactive"`, `"access":"active"`, `"slot_kind":"purchased"`)
	status, body = read(owner, charlie)
	record("pending-paid", status, body, http.StatusOK, `"slot_id":"paid-slot"`, `"last_character_id":"`+altID+`"`)
	status, body = send(owner, http.MethodPost, "/api/character-connections/"+charlie+"/confirm",
		`{"choice":"reassign","slot_id":"paid-slot","replaces":"`+altID+`"}`)
	charlieCharacter, _ := decodeContractObject(t, "confirmed Charlie", []byte(body))["character"].(map[string]any)
	characterIDs[charlieCharacter["character_id"].(string)] = "character-charlie"
	record("confirmed-paid", status, body, http.StatusOK, `"outcome":"assigned"`, `"reassignment_deadline_ms":`)
	// Releasing the free slot leaves Bravo linked but without access. Revisiting
	// the original confirmation must still report its recorded assigned outcome.
	status, body = send(owner, http.MethodDelete, "/api/characters/"+bravoCharacter["character_id"].(string)+"/assignment", "")
	if status != http.StatusOK {
		t.Fatalf("release of Bravo = %d: %s", status, body)
	}
	status, body = read(owner, bravo)
	record("confirmed-assigned-now-inactive", status, body, http.StatusOK, `"status":"confirmed"`,
		`"outcome":"assigned"`, `"state":"inactive"`, `"access":"unassigned"`, `"slot_kind":null`)

	if status, _ := read(independentWebClient(t), alt); status != http.StatusUnauthorized {
		t.Errorf("anonymous read = %d, want 401", status)
	}
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/character-connections/"+alt, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("Plugin bearer read = %d, want 401", resp.StatusCode)
	}
	for _, secret := range []string{e2eDetectedHash, alt, again, bravo} {
		if strings.Contains(strings.Join(bodies, "\n"), secret) || strings.Contains(proc.Output(), secret) {
			t.Errorf("the account hash or a connection handle leaked into a response body or the process output")
		}
	}
	live.require(t)
}
