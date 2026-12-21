package e2e

// `flip journal export-research` against the compiled binary: a journal with
// three Accounts, one then erased with `flip accounts delete`, exports the
// other two under fresh pseudonymous ids with a manifest beside the file,
// leaves the journal byte-for-byte unchanged, and `flip grade` runs on the
// export with a pseudonymous --user.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	researchUserB   = "7e5ea4c0-0000-4000-8000-00000000000b"
	researchErased  = "7e5ea4c0-0000-4000-8000-00000000000e"
	researchEmailB  = "research-sentinel-b@example.com"
	researchErasedE = "research-sentinel-erased@example.com"
)

var researchLine = regexp.MustCompile(`^research export (\S+): schema version (\d+), (\d+) Account\(s\); manifest (\S+)\n$`)

type researchManifest struct {
	ExportedAtMs  int64            `json:"exported_at_ms"`
	SchemaVersion int              `json:"schema_version"`
	RowCounts     map[string]int64 `json:"row_counts"`
	Accounts      []string         `json:"accounts"`
	DatabaseSHA   string           `json:"database_sha256"`
}

func TestJournalExportResearch(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})

	// The default owner grades two Suggestions and Account B one; the erased
	// Account has a Recommendation of its own.
	runTS := gradeNow - 41*3600
	w.SeedMarket(t, genGradeRows(999, runTS, runTS+40*3600, 95, 115, 0))
	w.SeedMarket(t, genGradeRows(998, runTS, runTS+40*3600, 1000, 1000, 0))
	db := harness.OpenJournalDB(t, w.JournalPath())
	for _, id := range []string{researchUserB, researchErased} {
		harness.SeedAccountRow(t, db, id)
		harness.SeedCharacterRows(t, db, id)
	}
	for _, stmt := range []string{
		`UPDATE users SET email = 'research-sentinel-owner@example.com', email_key = 'research-sentinel-owner@example.com', display_name = 'Sentinel Owner Name' WHERE user_id = '` + harness.DefaultOwnerID + `'`,
		`UPDATE users SET email = '` + researchEmailB + `', email_key = '` + researchEmailB + `', display_name = 'Sentinel B Name' WHERE user_id = '` + researchUserB + `'`,
		`UPDATE users SET email = '` + researchErasedE + `', email_key = '` + researchErasedE + `' WHERE user_id = '` + researchErased + `'`,
		`UPDATE characters SET display_name = 'Zezima Sentinel ' || substr(user_id, -1), account_hash = 918273645500 + rowid`,
		`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms) VALUES ('` + researchUserB + `', 'argon2-sentinel-hash', 1)`,
		`INSERT INTO billing_accounts (user_id, customer_id, subscription_id) VALUES ('` + researchUserB + `', 'cus_sentinel', 'sub_sentinel')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	db.Close()
	sw := 36.0
	w.SeedRecommendations(t, []harness.Recommendation{
		{RecommendationID: 1, CreatedAtMs: runTS * 1000, GitSHA: "abc", Semantics: 6,
			ConfigJSON: map[string]any{"horizon_hours": 4, "user_agent": "flip research-sentinel-agent"}},
		{Owner: researchUserB, RecommendationID: 2, CreatedAtMs: runTS * 1000, GitSHA: "abc", Semantics: 6,
			ConfigJSON: map[string]any{"horizon_hours": 4}},
		{Owner: researchErased, RecommendationID: 3, CreatedAtMs: runTS * 1000, GitSHA: "abc", Semantics: 6,
			ConfigJSON: map[string]any{"horizon_hours": 4}},
	})
	sug := func(owner string, rec int64, item int) harness.Suggestion {
		return harness.Suggestion{Owner: owner, RecommendationID: rec, ItemID: item, Name: "Item " + strconv.Itoa(item),
			BuyPrice: 100, SellPrice: 110, Qty: 10, NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9, Q: 0.1,
			HorizonHours: 4, SellWindowHours: &sw}
	}
	w.SeedSuggestions(t, []harness.Suggestion{
		sug("", 1, 999), sug("", 1, 998), sug(researchUserB, 2, 999), sug(researchErased, 3, 999),
	})

	ledger := filepath.Join(t.TempDir(), "deletion-ledger.json")
	if got := w.RunRaw(t, "", 0, "accounts", "deletion-ledger", "init", "--ledger", ledger); got.ExitCode != 0 {
		t.Fatalf("init ledger: %s%s", got.Stdout, got.Stderr)
	}
	if got := w.RunRaw(t, "", float64(gradeNow), "accounts", "delete", "--user", researchErased, "--confirm", researchErased, "--ledger", ledger); got.ExitCode != 0 {
		t.Fatalf("delete: exit=%d %s%s", got.ExitCode, got.Stdout, got.Stderr)
	}

	source, err := os.ReadFile(w.JournalPath())
	if err != nil {
		t.Fatal(err)
	}
	sourceDigest := sha256.Sum256(source)
	sourceVersion := func() int {
		db := harness.OpenJournalDBAsIs(t, w.JournalPath())
		defer db.Close()
		return userVersion(t, db)
	}()

	outDir := t.TempDir()
	export := func(name string) (string, researchManifest) {
		t.Helper()
		out := filepath.Join(outDir, name)
		res := w.RunRaw(t, "", float64(gradeNow), "journal", "export-research", "--out", out)
		m := researchLine.FindStringSubmatch(res.Stdout)
		if res.ExitCode != 0 || m == nil {
			t.Fatalf("export-research: exit=%d stdout=%q stderr=%s", res.ExitCode, res.Stdout, res.Stderr)
		}
		if m[1] != out || m[2] != strconv.Itoa(sourceVersion) || m[3] != "2" || m[4] != out+".manifest.json" {
			t.Fatalf("export-research reported %q", res.Stdout)
		}
		raw, err := os.ReadFile(m[4])
		if err != nil {
			t.Fatal(err)
		}
		var manifest researchManifest
		if err := json.Unmarshal(raw, &manifest); err != nil {
			t.Fatalf("manifest: %v\n%s", err, raw)
		}
		return out, manifest
	}
	first, manifest := export("research.db")

	if manifest.ExportedAtMs != gradeNow*1000 || manifest.SchemaVersion != sourceVersion || len(manifest.Accounts) != 2 {
		t.Fatalf("manifest = %+v", manifest)
	}
	if manifest.RowCounts["users"] != 2 || manifest.RowCounts["recommendations"] != 2 || manifest.RowCounts["suggestions"] != 3 {
		t.Errorf("manifest row counts = %v", manifest.RowCounts)
	}
	for _, id := range manifest.Accounts {
		if id == harness.DefaultOwnerID || id == researchUserB || id == researchErased {
			t.Errorf("manifest lists production id %s", id)
		}
	}

	after, err := os.ReadFile(w.JournalPath())
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(after) != sourceDigest {
		t.Error("export-research changed the journal")
	}

	raw, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(raw); manifest.DatabaseSHA != hex.EncodeToString(sum[:]) {
		t.Errorf("manifest database_sha256 = %q, want the export's digest", manifest.DatabaseSHA)
	}
	for _, needle := range []string{
		harness.DefaultOwnerID, researchUserB, researchErased,
		harness.CharacterOf(harness.DefaultOwnerID), harness.CharacterOf(researchUserB),
		"research-sentinel", "Sentinel", "argon2-sentinel-hash", "cus_sentinel", "sub_sentinel", "91827364550",
	} {
		if bytes.Contains(raw, []byte(needle)) {
			t.Errorf("export contains %q", needle)
		}
	}

	// Each pseudonymous Account grades on the export as its original did.
	w.WriteConfig(t, harness.Config{JournalPath: &first})
	var graded []int
	for _, id := range manifest.Accounts {
		res := w.MustRun(t, "", float64(gradeNow), "grade", "--json", "--user", id)
		var out gradeJSONOut
		if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
			t.Fatalf("grade --user %s: %v\n%s", id, err, res.Stdout)
		}
		graded = append(graded, len(out.Rows))
	}
	slices.Sort(graded)
	if !slices.Equal(graded, []int{1, 2}) {
		t.Errorf("graded rows per pseudonymous Account = %v, want [1 2]", graded)
	}
	if res := w.Run(t, "", float64(gradeNow), "grade", "--user", researchUserB); res.ExitCode == 0 {
		t.Error("the export still answers to a production Account id")
	}

	_, again := export("research-again.db")
	for _, id := range again.Accounts {
		if slices.Contains(manifest.Accounts, id) {
			t.Errorf("two exports share Account id %s", id)
		}
	}

	if res := w.RunRaw(t, "", float64(gradeNow), "journal", "export-research", "--out", first); res.ExitCode == 0 {
		t.Error("export-research overwrote an existing export")
	}
	if res := w.RunRaw(t, "", float64(gradeNow), "journal", "export-research"); res.ExitCode == 0 || !bytes.Contains([]byte(res.Stderr), []byte("--out is required")) {
		t.Errorf("export-research without --out: exit=%d stderr=%s", res.ExitCode, res.Stderr)
	}
}
