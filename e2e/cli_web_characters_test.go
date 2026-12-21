package e2e

// GET /api/characters against the compiled `flip web` over HTTPS, and the
// producer of web/tests/fixtures/characters-responses.json. Regenerate it with
//
//	cd e2e && go test . -run TestWebAccountListsItsCharacters -update
//
// An Account whose Plugin detected its first Character sees it as the active
// Primary character beside a second, inactive Character; another Account
// sees an empty list with its free slot still unused. Neither body carries
// the account hash or the other Account's Characters, and a Plugin bearer
// cannot read the list.

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const e2eAltCharacterID = "5b0f2a64-3c1d-4e7a-9b88-1f2e3d4c5b6a"

func TestWebAccountListsItsCharacters(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	live := newPageFixtures("characters-responses.json", nil)
	// Link and observation times differ on every run, so the fixture records
	// fixed stand-ins.
	stabilize := func(body string) string {
		body = regexp.MustCompile(`"linked_at_ms":\d+`).ReplaceAllString(body, `"linked_at_ms":1800000000000`)
		body = regexp.MustCompile(`"membership_observed_at_ms":\d+`).ReplaceAllString(body, `"membership_observed_at_ms":1800000600000`)
		return regexp.MustCompile(`"slot_id":"[^"]+"`).ReplaceAllString(body, `"slot_id":"free-slot"`)
	}

	token := issuePluginBearer(t, proc, previewMailA, "")
	status, raw := detectAsPlugin(t, proc, token, e2eDetectionBody(e2eDetectedHash, "Zezima", "member"))
	if status != http.StatusOK {
		t.Fatalf("detection = %d: %s", status, raw)
	}
	detected, _ := decodeContractObject(t, "detection", []byte(raw))["character"].(map[string]any)
	main, _ := detected["character_id"].(string)
	linkedAt, _ := detected["linked_at_ms"].(float64)
	if main == "" {
		t.Fatalf("detection = %s, want a Character", raw)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
		VALUES (?, ?, 1002, 'unknown', ?)`, e2eAltCharacterID, previewOwnerA, int64(linkedAt)+1); err != nil {
		t.Fatal(err)
	}
	db.Close()

	get := func(client *http.Client, path string) (int, string) {
		t.Helper()
		resp, err := client.Get(proc.BaseURL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		return resp.StatusCode, readAndClose(t, resp)
	}
	login := func(email string) *http.Client {
		t.Helper()
		client := followingWebClient(t)
		if resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", email, resp.StatusCode, readAndClose(t, resp))
		} else {
			readAndClose(t, resp)
		}
		return client
	}

	owner := login(previewMailA)
	status, body := get(owner, "/api/characters")
	if status != http.StatusOK {
		t.Fatalf("GET /api/characters = %d: %s", status, body)
	}
	listed := strings.NewReplacer(main, "character-main", e2eAltCharacterID, "character-alt").Replace(body)
	live.record(t, "listed", status, stabilize(listed))
	for _, want := range []string{`"character-main"`, `"is_primary":true`, `"access":"active"`, `"slot_kind":"free"`,
		`"display_label":"Unnamed character"`, `"access":"no_capacity"`, `"slot_capacity":1`, `"slots_assigned":1`} {
		if !strings.Contains(listed, want) {
			t.Errorf("listed Characters lack %s: %s", want, listed)
		}
	}

	other := login(previewMailB)
	status, body = get(other, "/api/characters")
	if status != http.StatusOK {
		t.Fatalf("GET /api/characters as the other Account = %d: %s", status, body)
	}
	live.record(t, "empty", status, body)
	if strings.Contains(body, main) || strings.Contains(body, e2eAltCharacterID) {
		t.Errorf("another Account's list carries a foreign Character: %s", body)
	}

	if status, _ := get(independentWebClient(t), "/api/characters"); status != http.StatusUnauthorized {
		t.Errorf("anonymous GET /api/characters = %d, want 401", status)
	}
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/characters", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if readAndClose(t, resp); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("Plugin bearer GET /api/characters = %d, want 401", resp.StatusCode)
	}
	if strings.Contains(body+listed, e2eDetectedHash) || strings.Contains(proc.Output(), e2eDetectedHash) {
		t.Error("the account hash leaked into a response or the process output")
	}
	live.require(t)
}
