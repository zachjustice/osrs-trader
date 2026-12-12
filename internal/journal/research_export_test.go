package journal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/config"
)

// Distinctive source Account ids: every identifying value populatedAccount
// writes embeds its Account id, so finding neither id in the export's bytes
// covers emails, display names, Character names, credentials, tokens and
// billing ids together.
const (
	researchAlpha = "researchsourcealpha"
	researchBravo = "researchsourcebravo"
)

// researchFixture is a journal holding two fully populated Accounts, closed
// so the export reads it the way it reads a live journal.
func researchFixture(t *testing.T) string {
	t.Helper()
	j := newTestJournal(t)
	for _, id := range []string{researchAlpha, researchBravo} {
		populatedAccount(t, j, id)
		if _, err := j.db.Exec(`INSERT INTO recommendations(user_id,character_id,created_at_ms,source,git_sha,semantics,config_json,request_key,request_hash,response_json)
			VALUES(?1,?1||'-main',40,'recommendation','sha',1,
			json_object('horizon_hours',4,'user_agent','flip contact '||?1,'journal_path','/home/'||?1||'/journal.db','personal_context',json_object('membership','member')),
			'key-'||?1,'hash-req-'||?1,json_object('user_id',?1))`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := j.db.Exec(`INSERT INTO ge_offer_observations(user_id,character_id,event_id,offer_uuid,offer_seq,observed_at_ms,qty_filled,state,kind,unresolved_reason,submitted_parent,received_at_ms)
			VALUES(?1,?1||'-main','event-2','offer',1,22,10,'BOUGHT','snapshot','identity_mismatch',json_object('note',?1),23)`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := j.db.Exec(`UPDATE decisions SET decision_id='decision-'||?1 WHERE user_id=?1`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := j.db.Exec(`UPDATE ge_offers SET item_name='Free text '||?1 WHERE user_id=?1`, id); err != nil {
			t.Fatal(err)
		}
	}
	// Bravo's second Offer pairs with its first, so the export must keep a
	// reference within ge_offers.
	if _, err := j.db.Exec(`INSERT INTO ge_offers(user_id,character_id,uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at_ms,pairing,duplicate_of)
		VALUES(?1,?1||'-main','offer-dup',560,'Death rune',1,100,10,10,'BOUGHT',21,'paired','offer')`, researchBravo); err != nil {
		t.Fatal(err)
	}
	path := j.JournalPath
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func exportFixture(t *testing.T, source string) (string, ResearchManifest) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "research.db")
	m, err := ExportResearch(context.Background(), source, out, 1_800_000_000_000)
	if err != nil {
		t.Fatalf("ExportResearch: %v", err)
	}
	return out, m
}

func openExport(t *testing.T, path string) *Journal {
	t.Helper()
	j, err := OpenExistingReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	return j
}

// tradingCounts are an Account's row counts in each exported table.
func tradingCounts(t *testing.T, j *Journal, userID string) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, table := range researchTables {
		out[table.name] = countWhere(t, j, `SELECT count(*) FROM `+table.name+` WHERE user_id=?`, userID)
	}
	return out
}

func TestResearchExportKeepsEveryAccountsTradingRowsUnderNewIDs(t *testing.T) {
	source := researchFixture(t)
	out, m := exportFixture(t, source)

	if m.SchemaVersion != SchemaVersion || m.ExportedAtMs != 1_800_000_000_000 || len(m.Accounts) != 2 {
		t.Fatalf("manifest = %+v", m)
	}
	src := openExport(t, source)
	exp := openExport(t, out)
	var wantCounts []map[string]int
	for _, id := range []string{researchAlpha, researchBravo} {
		wantCounts = append(wantCounts, tradingCounts(t, src, id))
	}
	var gotCounts []map[string]int
	for _, id := range m.Accounts {
		if _, err := auth.ParseUserID(id); err != nil {
			t.Errorf("pseudonym %q is not an Account id: %v", id, err)
		}
		gotCounts = append(gotCounts, tradingCounts(t, exp, id))
	}
	// Pseudonyms are random, so match the Accounts by their row counts.
	key := func(c map[string]int) string { b, _ := json.Marshal(c); return string(b) }
	want := []string{key(wantCounts[0]), key(wantCounts[1])}
	got := []string{key(gotCounts[0]), key(gotCounts[1])}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("per-Account counts = %v, want %v", got, want)
	}
	for _, table := range []string{"recommendations", "suggestions", "decisions", "ge_offers", "ge_offer_observations"} {
		if wantCounts[0][table] == 0 {
			t.Fatalf("fixture has no %s rows", table)
		}
		if n := countWhere(t, exp, `SELECT count(*) FROM `+table); int64(n) != m.RowCounts[table] {
			t.Errorf("manifest counts %d %s rows, export holds %d", m.RowCounts[table], table, n)
		}
	}
	for _, table := range researchExcludedTables {
		if n := countWhere(t, exp, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("excluded table %s has %d rows", table, n)
		}
	}
	if n := countWhere(t, exp, `SELECT count(*) FROM decisions d JOIN ge_offers o
		ON o.user_id=d.user_id AND o.character_id=d.character_id AND o.uuid=d.offer_uuid`); n != 2 {
		t.Errorf("%d Decisions still name their Offer, want 2", n)
	}
	if n := countWhere(t, exp, `SELECT count(*) FROM ge_offers d JOIN ge_offers o
		ON o.user_id=d.user_id AND o.character_id=d.character_id AND o.uuid=d.duplicate_of`); n != 1 {
		t.Errorf("%d paired Offers still name their original, want 1", n)
	}
	if n := countWhere(t, exp, `SELECT count(*) FROM ge_offers WHERE item_name='Death rune'`); n != 3 {
		t.Errorf("%d Offers carry the server's item name, want 3", n)
	}
	var cfg string
	if err := exp.db.QueryRow(`SELECT config_json FROM recommendations WHERE source='recommendation' LIMIT 1`).Scan(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg != `{"horizon_hours":4,"personal_context":{"membership":"member"}}` {
		t.Errorf("config_json = %s", cfg)
	}
}

func TestResearchExportCarriesNoIdentifyingValue(t *testing.T) {
	source := researchFixture(t)
	out, _ := exportFixture(t, source)
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(ResearchManifestPath(out))
	if err != nil {
		t.Fatal(err)
	}
	// The ids populatedAccount derives from its Account id, plus the fixed
	// values it writes for a Linked device, a Browser session and the
	// Offer, Observation and Decision ids the Plugin chose.
	src := openExport(t, source)
	var hashes []string
	rows, err := src.db.Query(`SELECT CAST(account_hash AS TEXT) FROM characters`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		hashes = append(hashes, h)
	}
	rows.Close()
	needles := append([]string{researchAlpha, researchBravo, "example.com", "laptop", "Firefox", "offer-dup", "event-2"}, hashes...)
	for _, needle := range needles {
		for name, body := range map[string][]byte{"export": raw, "manifest": manifest} {
			if bytes.Contains(body, []byte(needle)) {
				t.Errorf("%s contains %q", name, needle)
			}
		}
	}
}

func TestResearchExportsShareNoIDs(t *testing.T) {
	source := researchFixture(t)
	first, _ := exportFixture(t, source)
	second, _ := exportFixture(t, source)
	ids := func(path string) map[string]bool {
		j := openExport(t, path)
		out := map[string]bool{}
		rows, err := j.db.Query(`SELECT user_id FROM users UNION SELECT character_id FROM characters
			UNION SELECT device_id FROM plugin_devices UNION SELECT uuid FROM ge_offers
			UNION SELECT event_id FROM ge_offer_observations UNION SELECT decision_id FROM decisions
			UNION SELECT CAST(account_hash AS TEXT) FROM characters`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			out[id] = true
		}
		return out
	}
	a, b := ids(first), ids(second)
	if len(a) == 0 {
		t.Fatal("first export holds no ids")
	}
	for id := range a {
		if b[id] {
			t.Errorf("both exports carry id %s", id)
		}
	}
}

func TestResearchExportLeavesTheSourceUnchanged(t *testing.T) {
	source := researchFixture(t)
	digest := func() [32]byte {
		raw, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		return sha256.Sum256(raw)
	}
	entries := func() []string {
		list, err := os.ReadDir(filepath.Dir(source))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range list {
			names = append(names, e.Name())
		}
		return names
	}
	before, beforeEntries := digest(), entries()
	exportFixture(t, source)
	if digest() != before {
		t.Error("the export changed the source journal")
	}
	if got := entries(); !slices.Equal(got, beforeEntries) {
		t.Errorf("source directory = %v, want %v", got, beforeEntries)
	}
}

func TestResearchExportRefusesAnOlderJournalWithoutUpgradingIt(t *testing.T) {
	source := researchFixture(t)
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 36`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	out := filepath.Join(t.TempDir(), "research.db")
	if _, err := ExportResearch(context.Background(), source, out, 1); err == nil {
		t.Fatal("exported a journal at another schema version")
	}
	for _, path := range []string{out, ResearchManifestPath(out)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s left behind: %v", path, err)
		}
	}
	db, err = sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 36 {
		t.Fatalf("source user_version = %d, %v", version, err)
	}
}

func TestResearchExportRefusesAnExistingDestination(t *testing.T) {
	source := researchFixture(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "research.db")
	if err := os.WriteFile(ResearchManifestPath(out), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportResearch(context.Background(), source, out, 1); err == nil {
		t.Fatal("overwrote an existing manifest")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("export left behind: %v", err)
	}
	if err := os.WriteFile(out, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(ResearchManifestPath(out))
	if _, err := ExportResearch(context.Background(), source, out, 1); err == nil {
		t.Fatal("overwrote an existing export")
	}
	if raw, _ := os.ReadFile(out); string(raw) != "keep" {
		t.Error("existing file was changed")
	}
}

// TestResearchExportOmitsAnErasedAccount: erasure is what `flip accounts
// delete` runs, so an Account erased before the export is not in it.
func TestResearchExportOmitsAnErasedAccount(t *testing.T) {
	source := researchFixture(t)
	j, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.EraseAccount(context.Background(), researchAlpha, 2_000_000); err != nil {
		t.Fatal(err)
	}
	j.Close()
	out, m := exportFixture(t, source)
	if len(m.Accounts) != 1 {
		t.Fatalf("manifest Accounts = %v, want only the kept one", m.Accounts)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(researchAlpha)) {
		t.Error("the erased Account's id is in the export")
	}
	exp := openExport(t, out)
	if n := countWhere(t, exp, `SELECT count(*) FROM ge_offers`); n != 2 {
		t.Errorf("export holds %d Offers, want the kept Account's 2", n)
	}
}

// TestResearchExportOpensAsAPortfolio: a personal command's path, OpenPortfolio
// with a pseudonymous --user and --character, reads the exported record.
func TestResearchExportOpensAsAPortfolio(t *testing.T) {
	source := researchFixture(t)
	out, m := exportFixture(t, source)
	exp := openExport(t, out)
	var character string
	if err := exp.db.QueryRow(`SELECT character_id FROM primary_characters WHERE user_id=?`, m.Accounts[0]).Scan(&character); err != nil {
		t.Fatal(err)
	}
	exp.Close()
	j, pf, err := OpenPortfolio(out, "--user", m.Accounts[0], "--character", character)
	if err != nil {
		t.Fatalf("OpenPortfolio: %v", err)
	}
	defer j.Close()
	offers, err := pf.Offers().AllOffers()
	if err != nil {
		t.Fatal(err)
	}
	if len(offers) == 0 {
		t.Error("the exported Portfolio has no Offers")
	}
}

// TestEveryJournalColumnHasAResearchExportDecision: a column the schema
// gains is neither exported nor silently dropped until someone lists it on
// the allowlist or among the exclusions.
func TestEveryJournalColumnHasAResearchExportDecision(t *testing.T) {
	j := newTestJournal(t)
	decided := map[string]bool{}
	mark := func(table, column string) {
		key := table + "." + column
		if decided[key] {
			t.Errorf("%s is decided twice", key)
		}
		decided[key] = true
	}
	excludedTable := map[string]bool{}
	for _, table := range researchExcludedTables {
		excludedTable[table] = true
	}
	for _, table := range researchTables {
		if excludedTable[table.name] {
			t.Errorf("%s is both exported and excluded", table.name)
		}
		for _, c := range table.columns {
			mark(table.name, c.name)
		}
	}
	for table, columns := range researchExcludedColumns {
		for _, c := range columns {
			mark(table, c)
		}
	}
	rows, err := j.db.Query(`SELECT m.name, c.name FROM sqlite_master m JOIN pragma_table_info(m.name) c
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' ORDER BY m.name, c.cid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seenTable := map[string]bool{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			t.Fatal(err)
		}
		seenTable[table] = true
		key := table + "." + column
		switch {
		case excludedTable[table]:
		case decided[key]:
			delete(decided, key)
		default:
			t.Errorf("journal column %s is neither on the research export's allowlist nor excluded from it; "+
				"add it to researchTables or researchExcludedColumns", key)
		}
	}
	for key := range decided {
		t.Errorf("research export lists %s, which the journal does not have", key)
	}
	for table := range excludedTable {
		if !seenTable[table] {
			t.Errorf("research export excludes table %s, which the journal does not have", table)
		}
	}
}

// TestEveryConfigKeyHasAResearchExportDecision does the same for the keys a
// Recommendation's config_json records.
func TestEveryConfigKeyHasAResearchExportDecision(t *testing.T) {
	cfg, err := config.LoadConfig("", config.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	listed := append(slices.Clone(researchConfigKeys), researchExcludedConfigKeys...)
	for key := range config.ToJSONMap(cfg) {
		if !slices.Contains(listed, key) {
			t.Errorf("config_json key %q is neither kept nor excluded by the research export", key)
		}
	}
}
