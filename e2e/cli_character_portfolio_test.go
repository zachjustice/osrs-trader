package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// The binary's own --user and --character flags resolve only a linked
// Character, with no placeholder created for an Account that has none.
func TestGradeSelectsZeroOneAndSeveralCharacters(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	db := harness.OpenJournalDB(t, w.JournalPath())
	harness.SeedAccountRow(t, db, harness.DefaultOwnerID)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	args := []string{"grade", "--user", harness.DefaultOwnerID}
	zero := w.RunRaw(t, "", float64(gradeNow), args...)
	if zero.ExitCode == 0 || !strings.Contains(zero.Stderr, "Connect one through RuneLite") {
		t.Fatalf("zero Characters = %+v", zero)
	}
	db = harness.OpenJournalDB(t, w.JournalPath())
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM characters WHERE user_id = ?`, harness.DefaultOwnerID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("zero-Character command created %d Characters", count)
	}
	main := harness.SeedCharacterRows(t, db, harness.DefaultOwnerID)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	one := w.RunRaw(t, "", float64(gradeNow), args...)
	if one.ExitCode != 0 || !strings.Contains(one.Stdout, "No journaled suggestions") {
		t.Fatalf("one Character = %+v", one)
	}
	db = harness.OpenJournalDB(t, w.JournalPath())
	const alt = "11111111-1111-4111-8111-111111111111"
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
		VALUES (?, ?, 2, 'Alt Trader', 'unknown', 2)`, alt, harness.DefaultOwnerID); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	many := w.RunRaw(t, "", float64(gradeNow), args...)
	if many.ExitCode == 0 || !strings.Contains(many.Stderr, main) || !strings.Contains(many.Stderr, "Seeded") ||
		!strings.Contains(many.Stderr, alt) || !strings.Contains(many.Stderr, "Alt Trader") ||
		!strings.Contains(many.Stderr, "--character") {
		t.Fatalf("several Characters = %+v", many)
	}
	for _, id := range []string{main, alt} {
		res := w.RunRaw(t, "", float64(gradeNow), "grade", "--user", harness.DefaultOwnerID, "--character", id)
		if res.ExitCode != 0 || !strings.Contains(res.Stdout, "No journaled suggestions") {
			t.Errorf("selected %s = %+v", id, res)
		}
	}
}

func TestUnscopedPortfolioHTTPRequiresClientUpdate(t *testing.T) {
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")
	var first string
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/offers", ""},
		{http.MethodGet, "/api/flips", ""},
		{http.MethodGet, "/api/last-buy/561", ""},
		{http.MethodPost, "/api/offers", `{"offers":[{"uuid":"private-uuid"}]}`},
		{http.MethodPost, "/api/recommendations", `{"private":"value"}`},
	} {
		status, raw := pluginCall(t, proc.BaseURL, token, tc.method, tc.path, tc.body)
		var answer map[string]any
		if err := json.Unmarshal([]byte(raw), &answer); err != nil {
			t.Fatal(err)
		}
		if status != http.StatusGone || answer["code"] != "client_update_required" ||
			strings.Contains(raw, "private") || len(answer) != 2 {
			t.Errorf("%s %s = %d %s", tc.method, tc.path, status, raw)
		}
		if first == "" {
			first = raw
		} else if raw != first {
			t.Errorf("%s has a different client update answer: %s", tc.path, raw)
		}
	}
}
