package journal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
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
	// reference within ge_offers even when the duplicate sorts first.
	if _, err := j.db.Exec(`INSERT INTO ge_offers(user_id,character_id,uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at_ms,pairing,duplicate_of)
		VALUES(?1,?1||'-main','duplicate-offer',560,'Death rune',1,100,10,10,'BOUGHT',21,'paired','offer')`, researchBravo); err != nil {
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
	needles := append([]string{researchAlpha, researchBravo, "example.com", "laptop", "Firefox", "duplicate-offer", "event-2"}, hashes...)
	for _, needle := range needles {
		for name, body := range map[string][]byte{"export": raw, "manifest": manifest} {
			if bytes.Contains(body, []byte(needle)) {
				t.Errorf("%s contains %q", name, needle)
			}
		}
	}
}

func TestResearchExportNormalizesEveryGEState(t *testing.T) {
	source := researchFixture(t)
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	sentinel := "Player name " + researchAlpha
	if _, err := db.Exec(`INSERT INTO ge_offers
		(user_id,character_id,uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at_ms,origin,first_state,first_qty_filled)
		VALUES(?,?||'-main','adopted-sentinel',560,'Death rune',1,100,0,10,'BUYING',22,'adopted',?,0)`, researchAlpha, researchAlpha, sentinel); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ge_offer_observations
		(user_id,character_id,event_id,offer_uuid,offer_seq,observed_at_ms,qty_filled,state,kind,received_at_ms)
		VALUES(?,?||'-main','event-sentinel','offer',2,24,10,?,'snapshot',25)`, researchAlpha, researchAlpha, sentinel); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	out, _ := exportFixture(t, source)
	exp := openExport(t, out)
	for _, tc := range []struct{ table, column string }{
		{"ge_offers", "first_state"}, {"ge_offer_observations", "state"},
	} {
		var got string
		err := exp.db.QueryRow(`SELECT ` + tc.column + ` FROM ` + tc.table + ` WHERE ` + tc.column + `='UNKNOWN' LIMIT 1`).Scan(&got)
		if err != nil || got != "UNKNOWN" {
			t.Errorf("%s.%s = %q, %v; want UNKNOWN", tc.table, tc.column, got, err)
		}
		if n := countWhere(t, exp, `SELECT count(*) FROM `+tc.table+` WHERE `+tc.column+`=?`, sentinel); n != 0 {
			t.Errorf("%s.%s still holds %d identifying values", tc.table, tc.column, n)
		}
	}
	if n := countWhere(t, exp, `SELECT count(*) FROM ge_offers WHERE first_state IS NULL`); n == 0 {
		t.Error("NULL first_state was not preserved")
	}
	if n := countWhere(t, exp, `SELECT count(*) FROM ge_offers WHERE state='BOUGHT'`); n == 0 {
		t.Error("known GE state was not preserved")
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(sentinel)) {
		t.Error("identifying GE state is present in export bytes")
	}
}

func TestResearchExportReplacesIntegerIDsAndPreservesReferences(t *testing.T) {
	source := researchFixture(t)
	first, _ := exportFixture(t, source)
	second, _ := exportFixture(t, source)
	ids := func(path string, requireUnique bool) map[int64]bool {
		j := openExport(t, path)
		out := map[int64]bool{}
		rows, err := j.db.Query(`SELECT recommendation_id FROM recommendations UNION ALL SELECT row_id FROM decisions`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			if id <= 0 || id > (1<<53)-1 || (requireUnique && out[id]) {
				t.Errorf("%s has invalid or repeated integer id %d", path, id)
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	sourceIDs, firstIDs, secondIDs := ids(source, false), ids(first, true), ids(second, true)
	src := openExport(t, source)
	wantCount := countWhere(t, src, `SELECT count(*) FROM recommendations`) + countWhere(t, src, `SELECT count(*) FROM decisions`)
	if len(firstIDs) != wantCount || len(secondIDs) != wantCount {
		t.Fatalf("integer id counts: source rows %d, first %d, second %d", wantCount, len(firstIDs), len(secondIDs))
	}
	for id := range firstIDs {
		if sourceIDs[id] || secondIDs[id] {
			t.Errorf("first export shares integer id %d with source or second export", id)
		}
	}
	for id := range secondIDs {
		if sourceIDs[id] {
			t.Errorf("second export retained source integer id %d", id)
		}
	}
	for _, path := range []string{first, second} {
		j := openExport(t, path)
		for _, child := range []string{"suggestions", "decisions"} {
			total := countWhere(t, j, `SELECT count(*) FROM `+child)
			resolved := countWhere(t, j, `SELECT count(*) FROM `+child+` c JOIN recommendations r
				ON r.user_id=c.user_id AND r.character_id=c.character_id AND r.recommendation_id=c.recommendation_id`)
			if resolved != total {
				t.Errorf("%s: %d of %d %s references resolve", path, resolved, total, child)
			}
		}
	}
}

// TestResearchExportKeepsSameMillisecondOrder: the journal breaks ties
// between rows of the same millisecond by Recommendation id and Decision row
// id, so their replacements must sort as the originals did.
func TestResearchExportKeepsSameMillisecondOrder(t *testing.T) {
	source := researchFixture(t)
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []int{3, 1, 5, 2, 4} {
		if _, err := db.Exec(`INSERT INTO recommendations(user_id,character_id,created_at_ms,source,git_sha,semantics,config_json)
			VALUES(?1,?1||'-main',50,'cli','tie-'||?2,1,'{}')`, researchAlpha, mark); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO decisions(user_id,character_id,decided_at_ms,recommendation_id,item_id,action,buy,sell,qty,net_unit,decision_id)
			SELECT ?1,?1||'-main',60,min(recommendation_id),560,'skip',100,110,?2,5,'tie-'||?2 FROM recommendations WHERE user_id=?1`,
			researchAlpha, mark); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	out, _ := exportFixture(t, source)
	sequence := func(j *Journal, query string) []string {
		rows, err := j.db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				t.Fatal(err)
			}
			out = append(out, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	src, exp := openExport(t, source), openExport(t, out)
	for _, query := range []string{
		`SELECT git_sha FROM recommendations WHERE created_at_ms=50 ORDER BY created_at_ms, recommendation_id`,
		`SELECT CAST(qty AS TEXT) FROM decisions WHERE decided_at_ms=60 ORDER BY decided_at_ms, row_id`,
	} {
		want, got := sequence(src, query), sequence(exp, query)
		if len(want) != 5 || !slices.Equal(got, want) {
			t.Errorf("%s: export order %v, source order %v", query, got, want)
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

// researchPairUnpublished fails if either half of the export at out exists.
func researchPairUnpublished(t *testing.T, out string) {
	t.Helper()
	for _, path := range []string{out, ResearchManifestPath(out)} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s exists: %v", path, err)
		}
	}
}

// researchPairAbsent also fails on a staging directory left beside out.
func researchPairAbsent(t *testing.T, out string) {
	t.Helper()
	researchPairUnpublished(t, out)
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(out), ".research-export-*")); len(left) != 0 {
		t.Errorf("staging left behind: %v", left)
	}
}

// TestResearchExportInterruptedLeavesNoPairAndRetries: an export stopped at
// any stage publishes nothing, and a retry to the same path completes a
// verified pair.
func TestResearchExportInterruptedLeavesNoPairAndRetries(t *testing.T) {
	source := researchFixture(t)
	for _, stage := range []researchExportStage{
		researchStageBeforeCheck, researchStageManifestWrite, researchStageManifestPublished,
	} {
		t.Run(string(stage), func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "research.db")
			reached := false
			researchExportStageHook = func(s researchExportStage) error {
				if s != stage {
					return nil
				}
				reached = true
				if stage != researchStageManifestPublished {
					researchPairUnpublished(t, out)
				}
				return context.Canceled
			}
			t.Cleanup(func() { researchExportStageHook = nil })
			if _, err := ExportResearch(context.Background(), source, out, 1); err == nil {
				t.Fatal("an interrupted export succeeded")
			}
			if !reached {
				t.Fatalf("stage %s was never reached", stage)
			}
			researchPairAbsent(t, out)

			researchExportStageHook = nil
			m, err := ExportResearch(context.Background(), source, out, 2)
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			got, err := VerifyResearchExport(out)
			if err != nil {
				t.Fatalf("VerifyResearchExport: %v", err)
			}
			if got.DatabaseSHA256 != m.DatabaseSHA256 || got.ExportedAtMs != 2 || len(got.Accounts) != 2 {
				t.Errorf("published manifest = %+v, returned %+v", got, m)
			}
		})
	}
}

func TestResearchExportRejectsSymlinkLockWithoutChangingTarget(t *testing.T) {
	source := researchFixture(t)
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "research.db")
	if err := os.Symlink(source, out+".lock"); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportResearch(context.Background(), source, out, 1); err == nil {
		t.Fatal("accepted a symlink lock")
	}
	after, err := os.ReadFile(source)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("source journal changed through lock symlink: %v", err)
	}
	if target, err := os.Readlink(out + ".lock"); err != nil || target != source {
		t.Fatalf("lock symlink changed: %q, %v", target, err)
	}
	researchPairAbsent(t, out)
}

func TestResearchExportPreservesUnrelatedLock(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	lockPath := out + ".lock"
	original := []byte("another application's lock\n")
	if err := os.WriteFile(lockPath, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportResearch(context.Background(), source, out, 1); err == nil {
		t.Fatal("accepted an unrelated lock")
	}
	got, err := os.ReadFile(lockPath)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("unrelated lock changed: %q, %v", got, err)
	}
	researchPairAbsent(t, out)
}

// A valid-looking manifest made independently must be preserved.
func TestResearchExportPreservesIndependentManifest(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	raw := []byte("{\"database_sha256\":\"0123456789abcdef\",\"schema_version\":1}")
	if err := os.WriteFile(ResearchManifestPath(out), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// A stale marker for another inode must not authorize removal.
	other := filepath.Join(filepath.Dir(out), "other.manifest.json")
	if err := os.WriteFile(other, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := openResearchExportLock(out + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := recordResearchPublication(lock, other); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportResearch(context.Background(), source, out, 1); err == nil {
		t.Fatal("accepted an independently created manifest")
	}
	got, err := os.ReadFile(ResearchManifestPath(out))
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("manifest changed: %q, %v", got, err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("database published: %v", err)
	}
}

func TestResearchExportRecoversTemporaryLockLink(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), ".research-lock-x")
	lock, err := openResearchExportLock(out + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(filepath.Dir(out), ".research-lock-crashed")
	if err := os.Link(lock.Name(), leftover); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(filepath.Dir(out), ".research-lock-unrelated")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if _, err := ExportResearch(context.Background(), source, out, 1); err != nil {
		t.Fatalf("retry with leftover link: %v", err)
	}
	if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
		t.Fatalf("leftover lock link remains: %v", err)
	}
	if got, err := os.ReadFile(unrelated); err != nil || string(got) != "keep" {
		t.Fatalf("unrelated temporary name changed: %q, %v", got, err)
	}
	if _, err := VerifyResearchExport(out); err != nil {
		t.Fatal(err)
	}
}

func TestResearchExportSimultaneousLockCreation(t *testing.T) {
	out := filepath.Join(t.TempDir(), "research.db")
	const count = 16
	start := make(chan struct{})
	results := make(chan error, count)
	var wg sync.WaitGroup
	for range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			lock, err := openResearchExportLock(out + ".lock")
			if err == nil {
				err = lock.Close()
			}
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	lock, err := openResearchExportLock(out + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := lockResearchExport(context.Background(), lock); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if err := recoverResearchExportLockLinks(lock); err != nil {
		t.Fatal(err)
	}
}

func TestResearchExportInterruptedPublicationMarkerWrite(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	reached := false
	researchExportStageHook = func(s researchExportStage) error {
		if s == researchStagePublicationWrite {
			reached = true
			return context.Canceled
		}
		return nil
	}
	defer func() { researchExportStageHook = nil }()
	if _, err := ExportResearch(context.Background(), source, out, 1); err == nil {
		t.Fatal("interrupted marker write succeeded")
	}
	if !reached {
		t.Fatal("marker write was not reached")
	}
	researchPairAbsent(t, out)
	if _, err := os.Lstat(out + ".lock.publication"); !os.IsNotExist(err) {
		t.Fatalf("partial marker published: %v", err)
	}
	lock, err := openResearchExportLock(out + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := validateResearchExportLock(lock, true); err != nil {
		t.Fatalf("stable lock was changed: %v", err)
	}
	lock.Close()
	researchExportStageHook = nil
	if _, err := ExportResearch(context.Background(), source, out, 2); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if _, err := VerifyResearchExport(out); err != nil {
		t.Fatal(err)
	}
}

func TestResearchExportRecoversTemporaryPublicationLink(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	lock, err := openResearchExportLock(out + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(filepath.Dir(out), "staged.manifest.json")
	if err := os.WriteFile(staged, []byte(`{"database_sha256":"abc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordResearchPublication(lock, staged); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(filepath.Dir(out), ".research-publication-crashed")
	if err := os.Link(researchPublicationPath(lock), leftover); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(filepath.Dir(out), ".research-publication-unrelated")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	researchPairUnpublished(t, out)
	if _, err := ExportResearch(context.Background(), source, out, 2); err != nil {
		t.Fatalf("retry with leftover publication link: %v", err)
	}
	if _, err := os.Lstat(leftover); !os.IsNotExist(err) {
		t.Fatalf("leftover publication link remains: %v", err)
	}
	if got, err := os.ReadFile(unrelated); err != nil || string(got) != "keep" {
		t.Fatalf("unrelated temporary name changed: %q, %v", got, err)
	}
	if _, err := os.Lstat(researchPublicationPath(lock)); !os.IsNotExist(err) {
		t.Fatalf("publication marker remains: %v", err)
	}
	if got, err := VerifyResearchExport(out); err != nil || got.ExportedAtMs != 2 {
		t.Fatalf("retry did not publish verified pair: %+v, %v", got, err)
	}
}

func TestResearchExportClearsMarkerBeforeManifestLink(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	lock, err := openResearchExportLock(out + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(filepath.Dir(out), "staged.manifest.json")
	if err := os.WriteFile(staged, []byte(`{"database_sha256":"abc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := recordResearchPublication(lock, staged); err != nil {
		t.Fatal(err)
	}
	lock.Close()
	if _, err := ExportResearch(context.Background(), source, out, 2); err != nil {
		t.Fatalf("retry after marker publication: %v", err)
	}
	if _, err := os.Lstat(out + ".lock.publication"); !os.IsNotExist(err) {
		t.Fatalf("marker remains: %v", err)
	}
	if _, err := VerifyResearchExport(out); err != nil {
		t.Fatal(err)
	}
}

func TestResearchExportClearsMarkerAfterCompletedPair(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	// An extra lock link prevents marker cleanup after the pair is synced.
	link := out + ".extra"
	researchExportStageHook = func(stage researchExportStage) error {
		if stage == researchStageManifestPublished {
			return os.Link(out+".lock", link)
		}
		return nil
	}
	t.Cleanup(func() { researchExportStageHook = nil })
	if _, err := ExportResearch(context.Background(), source, out, 1); err != nil {
		t.Fatal(err)
	}
	researchExportStageHook = nil
	if _, err := os.Stat(out + ".lock.publication"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportResearch(context.Background(), source, out, 2); err == nil {
		t.Fatal("overwrote completed pair")
	}
	if _, err := os.Lstat(out + ".lock.publication"); !os.IsNotExist(err) {
		t.Fatalf("marker remains: %v", err)
	}
	if got, err := VerifyResearchExport(out); err != nil || got.ExportedAtMs != 1 {
		t.Fatalf("original pair changed: %+v, %v", got, err)
	}
}

// A panic at the boundary simulates process death, leaving the linked
// manifest and durable pending marker for retry.
func TestResearchExportRetriesInterruptedPublication(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), ".research-publication-x")
	researchExportStageHook = func(s researchExportStage) error {
		if s == researchStageManifestPublished {
			panic("simulated process death")
		}
		return nil
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("export did not stop at manifest publication")
			}
		}()
		_, _ = ExportResearch(context.Background(), source, out, 1)
	}()
	researchExportStageHook = nil
	t.Cleanup(func() { researchExportStageHook = nil })
	if _, err := os.Stat(ResearchManifestPath(out)); err != nil {
		t.Fatalf("orphaned manifest missing: %v", err)
	}
	if _, err := os.Stat(out + ".lock.publication"); err != nil {
		t.Fatalf("publication marker missing: %v", err)
	}
	if _, err := VerifyResearchExport(out); err == nil {
		t.Fatal("verified a manifest without its database")
	}
	m, err := ExportResearch(context.Background(), source, out, 3)
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if got, err := VerifyResearchExport(out); err != nil || got.DatabaseSHA256 != m.DatabaseSHA256 {
		t.Fatalf("VerifyResearchExport = %+v, %v", got, err)
	}
	if _, err := os.Lstat(out + ".lock.publication"); !os.IsNotExist(err) {
		t.Fatalf("publication marker remains after recovery: %v", err)
	}
}

func TestVerifyResearchExportRejectsAnAlteredDatabase(t *testing.T) {
	source := researchFixture(t)
	out, m := exportFixture(t, source)
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(raw); m.DatabaseSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("manifest digest %s does not match the database", m.DatabaseSHA256)
	}
	raw[len(raw)-1] ^= 0xff
	if err := os.WriteFile(out, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyResearchExport(out); err == nil {
		t.Fatal("verified a database that no longer matches its manifest")
	}
	// A complete pair, even one that fails verification, is never replaced.
	if _, err := ExportResearch(context.Background(), source, out, 4); err == nil {
		t.Fatal("overwrote an existing export")
	}
}

func TestResearchExportToBuildDB(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "build.db")
	m, err := ExportResearch(context.Background(), source, out, 7)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyResearchExport(out)
	if err != nil || got.DatabaseSHA256 != m.DatabaseSHA256 {
		t.Fatalf("verified manifest = %+v, %v; exported %+v", got, err, m)
	}
}

func TestResearchExportSerializesOverlappingPublish(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	atManifest := make(chan struct{})
	release := make(chan struct{})
	researchExportStageHook = func(s researchExportStage) error {
		if s == researchStageManifestPublished {
			close(atManifest)
			<-release
		}
		return nil
	}
	defer func() { researchExportStageHook = nil }()
	first := make(chan error, 1)
	go func() {
		_, err := ExportResearch(context.Background(), source, out, 1)
		first <- err
	}()
	select {
	case <-atManifest:
	case <-time.After(30 * time.Second):
		close(release)
		t.Fatal("first export did not reach manifest link")
	}
	second := make(chan error, 1)
	go func() {
		_, err := ExportResearch(context.Background(), source, out, 2)
		second <- err
	}()
	select {
	case err := <-second:
		close(release)
		t.Fatalf("second export finished while first was publishing: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first export: %v", err)
	}
	if err := <-second; err == nil {
		t.Fatal("second export replaced the first")
	}
	got, err := VerifyResearchExport(out)
	if err != nil || got.ExportedAtMs != 1 {
		t.Fatalf("published pair = %+v, %v", got, err)
	}
}

func TestResearchExportCancelsWhileWaitingForLock(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	atManifest := make(chan struct{})
	release := make(chan struct{})
	researchExportStageHook = func(s researchExportStage) error {
		if s == researchStageManifestPublished {
			close(atManifest)
			<-release
		}
		return nil
	}
	defer func() { researchExportStageHook = nil }()
	first := make(chan error, 1)
	go func() {
		_, err := ExportResearch(context.Background(), source, out, 1)
		first <- err
	}()
	select {
	case <-atManifest:
	case <-time.After(30 * time.Second):
		close(release)
		t.Fatal("first export did not acquire the lock")
	}
	ctx, cancel := context.WithCancel(context.Background())
	second := make(chan error, 1)
	go func() {
		_, err := ExportResearch(ctx, source, out, 2)
		second <- err
	}()
	select {
	case err := <-second:
		close(release)
		t.Fatalf("waiting export finished before cancellation: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-second:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("waiting export error = %v, want cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("waiting export ignored cancellation")
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first export: %v", err)
	}
	if got, err := VerifyResearchExport(out); err != nil || got.ExportedAtMs != 1 {
		t.Fatalf("published pair = %+v, %v", got, err)
	}
}

// researchDirSync is one successful sync through researchExportSyncDir:
// whether the directory synced was the export's destination, and the names it
// held when the sync returned.
type researchDirSync struct {
	destination bool
	names       map[string]bool
}

// researchSyncRecorder observes directory syncs during an export to out. It
// identifies the destination by inode, so a staging directory holding the
// same basenames does not pass for it.
type researchSyncRecorder struct {
	t     *testing.T
	out   string
	dest  os.FileInfo
	syncs []researchDirSync
	calls int
	// redirect, when set, picks the directory the nth seam call really syncs,
	// standing in for a publication that syncs the wrong one; "" skips it.
	redirect func(call int, dir string) string
	sync     func(string) error
}

func recordResearchSyncs(t *testing.T, out string) *researchSyncRecorder {
	t.Helper()
	dest, err := os.Stat(filepath.Dir(out))
	if err != nil {
		t.Fatal(err)
	}
	r := &researchSyncRecorder{t: t, out: out, dest: dest, sync: researchExportSyncDir}
	t.Cleanup(func() { researchExportSyncDir = r.sync })
	researchExportSyncDir = func(dir string) error {
		r.calls++
		if r.redirect != nil {
			if dir = r.redirect(r.calls, dir); dir == "" {
				return nil
			}
		}
		return r.syncAndObserve(dir)
	}
	return r
}

func (r *researchSyncRecorder) syncAndObserve(dir string) error {
	if err := r.sync(dir); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		r.t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		r.t.Fatal(err)
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	r.syncs = append(r.syncs, researchDirSync{destination: os.SameFile(info, r.dest), names: names})
	return nil
}

// stagingDir is the export's private staging directory beside out.
func (r *researchSyncRecorder) stagingDir() string {
	found, _ := filepath.Glob(filepath.Join(filepath.Dir(r.out), ".research-export-*"))
	if len(found) != 1 {
		r.t.Fatalf("staging directories = %v, want one", found)
	}
	return found[0]
}

// manifestBoundary is the index of the first destination sync that saw the
// manifest without the database, or -1 when no such sync preceded every
// destination sync that saw the database.
func (r *researchSyncRecorder) manifestBoundary() int {
	db, manifest := filepath.Base(r.out), filepath.Base(ResearchManifestPath(r.out))
	for i, s := range r.syncs {
		switch {
		case !s.destination:
		case s.names[db]:
			return -1
		case s.names[manifest]:
			return i
		}
	}
	return -1
}

// publicationError explains why the recorded syncs do not make the pair
// durable in order: the manifest's entry before the database is linked, then
// both entries before the export reports success.
func (r *researchSyncRecorder) publicationError() error {
	i := r.manifestBoundary()
	if i < 0 {
		return errors.New("no destination sync saw the manifest before the database was linked")
	}
	db, manifest := filepath.Base(r.out), filepath.Base(ResearchManifestPath(r.out))
	for _, s := range r.syncs[i+1:] {
		if s.destination && s.names[db] && s.names[manifest] {
			return nil
		}
	}
	return errors.New("no later destination sync saw both the manifest and the database")
}

// researchCollidingBasenames include the staging directory's own file names,
// so a sync of staging would show the same names as the destination.
var researchCollidingBasenames = []string{"research.db", "export.db", "build.db"}

// requireReadableResearchPair checks that the pair at out verifies against m
// and opens as a journal holding every Account.
func requireReadableResearchPair(t *testing.T, out string, m ResearchManifest) {
	t.Helper()
	got, err := VerifyResearchExport(out)
	if err != nil || got.DatabaseSHA256 != m.DatabaseSHA256 {
		t.Fatalf("VerifyResearchExport = %+v, %v; exported %+v", got, err, m)
	}
	if n := countWhere(t, openExport(t, out), `SELECT count(*) FROM users`); n != len(m.Accounts) || n == 0 {
		t.Fatalf("export holds %d Accounts, manifest lists %v", n, m.Accounts)
	}
}

// These tests observe the order of directory entries at each sync; they do
// not simulate power loss.
func TestResearchExportSyncsManifestThenPairInTheDestination(t *testing.T) {
	source := researchFixture(t)
	for _, base := range researchCollidingBasenames {
		for _, extra := range []bool{false, true} {
			name := base
			if extra {
				name += "/extra-syncs"
			}
			t.Run(name, func(t *testing.T) {
				out := filepath.Join(t.TempDir(), base)
				r := recordResearchSyncs(t, out)
				if extra {
					// Syncs of the destination before its manifest exists and
					// of staging are harmless and must not confuse the check.
					researchExportStageHook = func(s researchExportStage) error {
						if s != researchStagePublicationWrite {
							return nil
						}
						return errors.Join(r.syncAndObserve(filepath.Dir(out)), r.syncAndObserve(r.stagingDir()))
					}
					t.Cleanup(func() { researchExportStageHook = nil })
				}
				m, err := ExportResearch(context.Background(), source, out, 1)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.publicationError(); err != nil {
					t.Fatal(err)
				}
				requireReadableResearchPair(t, out, m)
			})
		}
	}
}

func TestResearchExportInterruptedAfterManifestSyncRetries(t *testing.T) {
	source := researchFixture(t)
	for _, base := range researchCollidingBasenames {
		t.Run(base, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), base)
			r := recordResearchSyncs(t, out)
			reached := false
			researchExportStageHook = func(s researchExportStage) error {
				if s != researchStageManifestPublished {
					return nil
				}
				reached = true
				if r.manifestBoundary() < 0 {
					t.Error("manifest was not synced in the destination before the interruption")
				}
				if _, err := os.Lstat(out); !os.IsNotExist(err) {
					t.Errorf("database exists before its link: %v", err)
				}
				return context.Canceled
			}
			t.Cleanup(func() { researchExportStageHook = nil })
			if _, err := ExportResearch(context.Background(), source, out, 1); !errors.Is(err, context.Canceled) {
				t.Fatalf("interrupted export error = %v, want cancellation", err)
			}
			if !reached {
				t.Fatal("manifest boundary was never reached")
			}
			researchPairAbsent(t, out)

			researchExportStageHook = nil
			r.syncs = nil
			m, err := ExportResearch(context.Background(), source, out, 2)
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if err := r.publicationError(); err != nil {
				t.Fatalf("retry: %v", err)
			}
			requireReadableResearchPair(t, out, m)
		})
	}
}

// TestResearchExportSyncCheckRejectsMisdirectedSyncs runs real exports whose
// boundary syncs are moved, and shows the recorder refuses each.
func TestResearchExportSyncCheckRejectsMisdirectedSyncs(t *testing.T) {
	source := researchFixture(t)
	for _, base := range researchCollidingBasenames {
		for _, tc := range []struct {
			name string
			// call is the boundary sync moved: 1 after the manifest link,
			// 2 after the database link.
			call      int
			toStaging bool
		}{
			{"staging-at-manifest", 1, true},
			{"staging-at-pair", 2, true},
			{"before-manifest", 1, false},
		} {
			t.Run(base+"/"+tc.name, func(t *testing.T) {
				out := filepath.Join(t.TempDir(), base)
				r := recordResearchSyncs(t, out)
				r.redirect = func(call int, dir string) string {
					switch {
					case call != tc.call:
						return dir
					case tc.toStaging:
						return r.stagingDir()
					default:
						return ""
					}
				}
				if !tc.toStaging {
					// The destination is synced while the marker is written,
					// before the manifest is linked, instead of after it.
					researchExportStageHook = func(s researchExportStage) error {
						if s == researchStagePublicationWrite {
							return r.syncAndObserve(filepath.Dir(out))
						}
						return nil
					}
					t.Cleanup(func() { researchExportStageHook = nil })
				}
				if _, err := ExportResearch(context.Background(), source, out, 1); err != nil {
					t.Fatal(err)
				}
				if err := r.publicationError(); err == nil {
					t.Fatal("accepted a misdirected sync")
				}
			})
		}
	}
}

func TestResearchExportRollbackKeepsPairWhenDatabaseRemovalFails(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	oldSync := researchExportSyncDir
	t.Cleanup(func() {
		researchExportSyncDir = oldSync
		researchExportStageHook = nil
	})
	researchExportSyncDir = func(dir string) error {
		if _, err := os.Lstat(out); err == nil {
			return syscall.EIO
		}
		return oldSync(dir)
	}
	researchExportStageHook = func(stage researchExportStage) error {
		if stage == researchStageDatabaseRemoval {
			return syscall.EPERM
		}
		return nil
	}
	_, err := ExportResearch(context.Background(), source, out, 1)
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, syscall.EPERM) {
		t.Errorf("expected sync and removal errors, got %v", err)
	}
	if _, err := VerifyResearchExport(out); err != nil {
		t.Fatalf("expected complete pair after failed removal: %v", err)
	}
}

func TestResearchExportRollbackRetainsManifestUntilDatabaseRemovalIsDurable(t *testing.T) {
	source := researchFixture(t)
	out := filepath.Join(t.TempDir(), "research.db")
	oldSync := researchExportSyncDir
	t.Cleanup(func() { researchExportSyncDir = oldSync })
	linked := false
	researchExportSyncDir = func(dir string) error {
		if _, err := os.Lstat(out); err == nil {
			linked = true
			return syscall.EIO
		}
		if linked {
			return syscall.ENOSPC
		}
		return oldSync(dir)
	}
	_, err := ExportResearch(context.Background(), source, out, 1)
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("expected publication and rollback sync errors, got %v", err)
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		t.Fatalf("expected database removed, got %v", err)
	}
	if _, err := os.Lstat(ResearchManifestPath(out)); err != nil {
		t.Fatalf("expected manifest retained: %v", err)
	}
	if _, err := ExportResearch(context.Background(), source, out, 2); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("expected retry blocked by continuing sync error, got %v", err)
	}
	if _, err := os.Lstat(ResearchManifestPath(out)); err != nil {
		t.Fatalf("retry lost manifest: %v", err)
	}
	researchExportSyncDir = oldSync
	if _, err := ExportResearch(context.Background(), source, out, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyResearchExport(out); err != nil {
		t.Fatal(err)
	}
}
