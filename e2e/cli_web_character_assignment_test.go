package e2e

// Assignment and Primary changes against the compiled `flip web` over HTTPS,
// and the producer of web/tests/fixtures/character-assignment-responses.json.
// Regenerate it with
//
//	cd e2e && go test . -run TestWebAccountHolderReleasesReplacesAndChoosesThePrimaryCharacter -update
//
// The owner's verified Browser free-replaces the active Character with an
// Inactive one -- refused while it names a holder no longer on the free
// slot -- releases it again, reassigns it, and chooses the Primary character,
// which moves no assignment. A released Character stays released
// when the Plugin detects it again. Another Account's Character answers the
// same 404 as an unknown one, and the Plugin bearer reaches none of it.

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func TestWebAccountHolderReleasesReplacesAndChoosesThePrimaryCharacter(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	live := newPageFixtures("character-assignment-responses.json", nil)
	token := issuePluginBearer(t, proc, previewMailA, "")
	otherToken := issuePluginBearer(t, proc, previewMailB, "")

	detect := func(token, hash, name string) map[string]any {
		t.Helper()
		status, raw := detectAsPlugin(t, proc, token, e2eDetectionBody(hash, name, "member"))
		if status != http.StatusOK {
			t.Fatalf("detection = %d: %s", status, raw)
		}
		return decodeContractObject(t, "detection", []byte(raw))
	}
	idOf := func(got map[string]any) string {
		t.Helper()
		character, _ := got["character"].(map[string]any)
		id, _ := character["character_id"].(string)
		if id == "" {
			t.Fatalf("detection = %v, want a Character", got)
		}
		return id
	}
	main := idOf(detect(token, e2eDetectedHash, "Zezima"))
	foreign := idOf(detect(otherToken, "2001", "Elsewhere"))

	login := func(email string) *http.Client {
		t.Helper()
		client := followingWebClient(t)
		resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", email, resp.StatusCode, body)
		}
		return client
	}
	owner := login(previewMailA)
	send := func(client *http.Client, method, path, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, proc.BaseURL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("X-CSRF-Token", e2eCSRFToken(t, client, proc.BaseURL))
		req.Header.Set("Referer", proc.BaseURL+"/account")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		return resp.StatusCode, readAndClose(t, resp)
	}

	// The second Character is confirmed while the free slot is held.
	handle, _ := detect(token, "1002", "Alt")["connection_handle"].(string)
	if status, body := send(owner, http.MethodPost, "/api/character-connections/"+handle+"/confirm", ""); status != http.StatusOK ||
		!strings.Contains(body, `"outcome":"inactive"`) {
		t.Fatalf("confirming Alt = %d %s", status, body)
	}
	alt := idOf(detect(token, "1002", "Alt"))

	stabilize := func(body string) string {
		body = strings.NewReplacer(main, "character-main", alt, "character-alt").Replace(body)
		for member, value := range map[string]string{"linked_at_ms": "1800000000000", "membership_observed_at_ms": "1800000600000"} {
			body = regexp.MustCompile(`"`+member+`":\d+`).ReplaceAllString(body, `"`+member+`":`+value)
		}
		return body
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
	assignment := func(id string) string { return "/api/characters/" + id + "/assignment" }

	status, body := send(owner, http.MethodPut, assignment(alt), `{"choice":"assign"}`)
	record("no-capacity", status, body, http.StatusConflict, `"code":"no_capacity"`)
	// A preview whose free-slot holder is no longer there replaces nothing.
	status, body = send(owner, http.MethodPut, assignment(alt), `{"choice":"free_replace","replaces":"`+foreign+`"}`)
	record("free-slot-changed", status, body, http.StatusConflict, `"code":"free_slot_changed"`)
	status, body = send(owner, http.MethodPut, assignment(alt), `{"choice":"free_replace","replaces":"`+main+`"}`)
	record("free-replaced", status, body, http.StatusOK, `"access":"active"`, `"slot_kind":"free"`,
		`"replaced_character_id":"`+main+`"`, `"reassignment_deadline_ms":null`)
	status, body = send(owner, http.MethodDelete, assignment(alt), "")
	record("released", status, body, http.StatusOK, `"access":"unassigned"`, `"replaced_character_id":null`)
	if got := detect(token, "1002", "Alt"); got["outcome"] != "inactive" {
		t.Errorf("detecting released Alt = %v, want it linked and Inactive", got)
	}
	if got := detect(token, e2eDetectedHash, "Zezima"); got["outcome"] != "inactive" {
		t.Errorf("detecting replaced Zezima = %v, want detection to restore nothing", got)
	}
	status, body = send(owner, http.MethodPut, assignment(main), `{"choice":"assign"}`)
	record("assigned", status, body, http.StatusOK, `"access":"active"`, `"is_primary":true`, `"replaced_character_id":null`)

	status, body = send(owner, http.MethodPut, "/api/me/primary-character", `{"character_id":"`+alt+`"}`)
	record("primary", status, body, http.StatusOK, `"character_id":"`+alt+`"`)
	status, body = send(owner, http.MethodPut, "/api/me/primary-character", `{"character_id":"`+foreign+`"}`)
	record("not-found", status, body, http.StatusNotFound, `"code":"not_found"`)
	if status, unknown := send(owner, http.MethodPut, assignment(foreign), `{"choice":"free_replace","replaces":"`+main+`"}`); status != http.StatusNotFound || unknown != body {
		t.Errorf("another Account's Character = %d %s, want the same 404 %s", status, unknown, body)
	}

	resp, err := owner.Get(proc.BaseURL + "/api/characters")
	if err != nil {
		t.Fatal(err)
	}
	listed := stabilize(readAndClose(t, resp))
	for _, want := range []string{`"character_id":"character-alt","display_label":"Alt","is_primary":true`,
		`"character_id":"character-main","display_label":"Zezima","is_primary":false`} {
		if !strings.Contains(listed, want) {
			t.Errorf("Characters after the Primary change lack %s: %s", want, listed)
		}
	}
	if strings.Count(listed, `"access":"active"`) != 1 || strings.Count(listed, `"access":"no_capacity"`) != 1 {
		t.Errorf("the Primary change moved an assignment: %s", listed)
	}

	req, err := http.NewRequest(http.MethodDelete, proc.BaseURL+assignment(main), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if resp, err := independentWebClient(t).Do(req); err != nil {
		t.Fatal(err)
	} else if readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("Plugin bearer release = %d, want 401", resp.StatusCode)
	}
	if strings.Contains(proc.Output(), e2eDetectedHash) {
		t.Error("the account hash leaked into the process output")
	}
	live.require(t)
}
