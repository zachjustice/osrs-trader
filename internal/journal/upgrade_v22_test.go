package journal

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
)

// legacyIdentityJournal is a populated v21 journal for the Character upgrade:
// a surviving Recommendation, and a later Recommendation with its Decision
// that have been deleted, so the highest ids each table allocated are held by
// no row. Character c1 is already linked but is not the one the mapping names.
type legacyIdentityJournal struct {
	path              string
	survivingRec      int64
	retiredRec        int64
	retiredDecision   int64
	retiredDecisionID string
}

func newLegacyIdentityJournal(t *testing.T) legacyIdentityJournal {
	t.Helper()
	_, golden := readGolden(t, 21)
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(golden); err != nil {
		t.Fatalf("execute %s: %v", goldenPath(21), err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 21`); err != nil {
		t.Fatal(err)
	}
	seedIdentityRows(t, db)
	seedCharacterRows(t, db)

	insertID := func(query string, args ...any) int64 {
		t.Helper()
		res, err := db.Exec(query, args...)
		if err != nil {
			t.Fatalf("seed %q: %v", query, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	recommend := func(createdAtMs int64) int64 {
		t.Helper()
		id := insertID(`INSERT INTO recommendations (user_id, created_at_ms, source, git_sha, semantics, config_json)
			VALUES ('u1', ?, 'cli', 'abc', 6, '{}')`, createdAtMs)
		insertID(`INSERT INTO suggestions (user_id, recommendation_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit, p_buy, p_sell, q, horizon_hours)
			VALUES ('u1', ?, 554, 'Fire rune', 100, 110, 10, 8, 80, 0.9, 0.9, 0.1, 4)`, id)
		return id
	}
	l := legacyIdentityJournal{path: path, retiredDecisionID: "click-1"}
	l.survivingRec = recommend(1_700_000_000_000)
	l.retiredRec = recommend(1_700_000_060_000)
	l.retiredDecision = insertID(`INSERT INTO decisions (user_id, device_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, decision_id)
		VALUES ('u1', 'd1', 1_700_000_061_000, ?, 554, 'accept', 100, 110, 10, 8, ?)`, l.retiredRec, l.retiredDecisionID)
	for _, retire := range []struct {
		query string
		id    int64
	}{
		{`DELETE FROM decisions WHERE row_id = ?`, l.retiredDecision},
		{`DELETE FROM recommendations WHERE recommendation_id = ?`, l.retiredRec},
	} {
		if _, err := db.Exec(retire.query, retire.id); err != nil {
			t.Fatalf("retire %q: %v", retire.query, err)
		}
	}
	return l
}

// legacyIdentityMappedHash is the RuneLite account hash the mapping names;
// c1's is 42.
const legacyIdentityMappedHash = "77"

// retiredIDProblems are what is wrong after a v21 journal crosses the
// Character upgrade, by the check that found it.
type retiredIDProblems struct {
	schema, history, recommendation, decision []string
}

// retiredIDUpgradeProblems opens l with spec and the legacy mapping, then
// records a new Recommendation and Decision in the mapped Character. Setup
// failures are fatal.
func retiredIDUpgradeProblems(t *testing.T, l legacyIdentityJournal, spec schemaSpec) (p retiredIDProblems) {
	t.Helper()
	captureNotice(t)
	hash, err := ParseAccountHash(legacyIdentityMappedHash)
	if err != nil {
		t.Fatal(err)
	}
	mapping, err := NewLegacyCharacterMapping("u1", hash, "Legacy Main")
	if err != nil {
		t.Fatal(err)
	}
	j, err := openWith(l.path, spec, WithLegacyCharacterMapping(mapping))
	if err != nil {
		t.Fatalf("open the v21 journal: %v", err)
	}
	defer j.Close()

	fresh, err := openWith(filepath.Join(t.TempDir(), "fresh.db"), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if got, want := schemaStructure(t, j.db.DB), schemaStructure(t, fresh.db.DB); got != want {
		p.schema = append(p.schema, "upgraded structure differs from a fresh journal's: "+firstDifference(got, want))
	}

	var mappedID string
	if err := j.db.QueryRow(`SELECT character_id FROM characters WHERE user_id = 'u1' AND account_hash = ?`,
		legacyIdentityMappedHash).Scan(&mappedID); err != nil {
		t.Fatalf("find the mapped Character: %v", err)
	}
	u, err := j.ForUser("u1")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	mapped, err := u.CharacterPortfolio(ctx, mappedID)
	if err != nil {
		t.Fatal(err)
	}
	decoy, err := u.CharacterPortfolio(ctx, "c1")
	if err != nil {
		t.Fatal(err)
	}

	recs, err := mapped.AllRecommendations()
	if err != nil {
		t.Fatal(err)
	}
	var recIDs []int64
	for _, r := range recs {
		recIDs = append(recIDs, r.RecommendationID)
	}
	if !slices.Equal(recIDs, []int64{l.survivingRec}) {
		p.history = append(p.history, fmt.Sprintf("mapped Character holds Recommendations %v, want only the surviving %d", recIDs, l.survivingRec))
	}
	if suggestions, err := mapped.LoadSuggestions(nil, nil); err != nil {
		t.Fatal(err)
	} else if len(suggestions) != 1 || suggestions[0].RecommendationID != l.survivingRec {
		p.history = append(p.history, fmt.Sprintf("mapped Character holds Suggestions %+v, want the surviving Recommendation's one", suggestions))
	}
	if decisions, err := mapped.AllDecisions(); err != nil {
		t.Fatal(err)
	} else if len(decisions) != 0 {
		p.history = append(p.history, fmt.Sprintf("mapped Character holds Decisions %+v before any new one, want none", decisions))
	}
	if decoyRecs, err := decoy.AllRecommendations(); err != nil {
		t.Fatal(err)
	} else if len(decoyRecs) != 0 {
		p.history = append(p.history, fmt.Sprintf("unmapped Character c1 holds Recommendations %+v, want none", decoyRecs))
	}

	newRec, err := mapped.RecordRecommendation(mkRun(1_700_000_120_000), []Suggestion{mkSuggestion(554, "Fire rune")})
	if err != nil {
		t.Fatalf("RecordRecommendation: %v", err)
	}
	if newRec <= l.retiredRec {
		p.recommendation = append(p.recommendation, fmt.Sprintf("new Recommendation id %d does not advance past the retired %d", newRec, l.retiredRec))
	}

	// The caller reuses the deleted Decision's key, which its Character no
	// longer holds; the row it gets must still be a new identity.
	if recorded, err := mapped.RecordDecision(ctx, decisionFor(newRec, 554, l.retiredDecisionID, "accept")); err != nil || !recorded {
		t.Fatalf("RecordDecision = %v, %v; want recorded", recorded, err)
	}
	decisions, err := mapped.AllDecisions()
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 1 || decisions[0].DecisionID == nil || *decisions[0].DecisionID != l.retiredDecisionID {
		t.Fatalf("AllDecisions = %+v, want the one Decision keyed %q", decisions, l.retiredDecisionID)
	}
	if row := decisions[0].RowID; row <= l.retiredDecision {
		p.decision = append(p.decision, fmt.Sprintf("new Decision row id %d does not advance past the retired %d", row, l.retiredDecision))
	}
	return p
}

func TestCharacterUpgradeKeepsDeletedRecommendationAndDecisionIDsRetired(t *testing.T) {
	l := newLegacyIdentityJournal(t)
	if l.survivingRec >= l.retiredRec {
		t.Fatalf("seeded Recommendation ids %d then %d; the retired one must be the highest allocated", l.survivingRec, l.retiredRec)
	}
	p := retiredIDUpgradeProblems(t, l, productionSchema())
	for _, problem := range slices.Concat(p.schema, p.history, p.recommendation, p.decision) {
		t.Error(problem)
	}
}

// TestRetiredIDChecksCatchALostCounter runs the upgrade with one counter
// reset to the highest surviving id after the v22 step, as a rebuild that did
// not carry it leaves it, and requires that counter's check, and only it, to
// fail.
func TestRetiredIDChecksCatchALostCounter(t *testing.T) {
	for _, tc := range []struct {
		table, idColumn string
		failed          func(retiredIDProblems) []string
	}{
		{"recommendations", "recommendation_id", func(p retiredIDProblems) []string { return p.recommendation }},
		{"decisions", "row_id", func(p retiredIDProblems) []string { return p.decision }},
	} {
		t.Run(tc.table, func(t *testing.T) {
			spec := productionSchema()
			spec.steps = slices.Clone(spec.steps)
			i := slices.IndexFunc(spec.steps, func(s upgradeStep) bool { return s.from == characterUpgradeVersion-1 })
			if i < 0 {
				t.Fatal("no upgrade step to the Character schema")
			}
			carry := spec.steps[i].run
			spec.steps[i].run = func(ctx context.Context, conn *sql.Conn, env upgradeEnv) error {
				if err := carry(ctx, conn, env); err != nil {
					return err
				}
				_, err := conn.ExecContext(ctx, fmt.Sprintf(`UPDATE sqlite_sequence
					SET seq = (SELECT coalesce(max(%s), 0) FROM %s) WHERE name = ?`, tc.idColumn, tc.table), tc.table)
				return err
			}

			p := retiredIDUpgradeProblems(t, newLegacyIdentityJournal(t), spec)
			if len(tc.failed(p)) == 0 {
				t.Errorf("losing the %s counter passed its check", tc.table)
			}
			others := slices.Concat(p.schema, p.history, p.recommendation, p.decision)
			others = slices.DeleteFunc(others, func(s string) bool { return slices.Contains(tc.failed(p), s) })
			for _, problem := range others {
				t.Errorf("losing only the %s counter also failed: %s", tc.table, problem)
			}
		})
	}
}
