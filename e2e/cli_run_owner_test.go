package e2e

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// This file covers what the owned journal changed about `flip run`: who a
// run belongs to, what its identity is, and where its time lives.
//
// The three are one subject. A shared journal needs an explicit owner; an
// owner makes two records with the same clock reading legitimate; and once
// two runs can share a millisecond, identity cannot be a timestamp any
// more. Each test below pins one face of that, through the compiled binary.

// -- explicit owner validation ----------------------------------------------

// TestRunRequiresAnExplicitAccount pins the three ways of getting --user
// wrong, and that all three fail BEFORE any personal work: no run row, no
// suggestion row, nothing.
//
// They are three separate messages because they are three separate
// mistakes: you did not say whose journal this is; that is not an account
// id at all; no such account exists here. Collapsing them would leave an
// operator guessing which.
func TestRunRequiresAnExplicitAccount(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "omitted",
			args: []string{"run"},
			want: "--user is required",
		},
		{
			name: "malformed",
			args: []string{"run", "--user", "not-an-account"},
			want: "is not an account id",
		},
		{
			name: "nonexistent",
			args: []string{"run", "--user", "11111111-2222-4333-8444-555555555555"},
			want: "no account",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			fw := harness.NewFakeWiki(t, "testdata/wiki")
			w.WriteConfig(t, runBaseCfg())
			w.SeedDefaultOwner(t) // a real account exists; none of these name it

			// RunRaw: the harness's ordinary Run would supply the very flag
			// these cases are about.
			res := w.RunRaw(t, fw.BaseURL(), runNow, tc.args...)
			if res.ExitCode == 0 {
				t.Fatalf("expected a nonzero exit, got 0\nstdout:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stderr, tc.want) {
				t.Errorf("stderr = %q, want it to contain %q", res.Stderr, tc.want)
			}
			if !strings.Contains(res.Stderr, "flip accounts list") {
				t.Errorf("stderr = %q, want it to point at `flip accounts list`", res.Stderr)
			}

			db := harness.OpenJournalDB(t, w.JournalPath())
			defer db.Close()
			for _, table := range []string{"runs", "suggestions"} {
				var count int
				if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil {
					t.Fatalf("count %s: %v", table, err)
				}
				if count != 0 {
					t.Errorf("a refused invocation wrote %d %s rows; owner validation must come first", count, table)
				}
			}
		})
	}
}

// TestRunBrowseOnlyNeedsNoAccount is the other half of the rule: `--no-journal`
// browsing reads and writes nothing personal, so it must not demand an
// account. Requiring one there would be asking for an owner for market data,
// which has none.
func TestRunBrowseOnlyNeedsNoAccount(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())

	res := w.RunRaw(t, fw.BaseURL(), runNow, "run", "--no-journal", "--json")
	if res.ExitCode != 0 {
		t.Fatalf("browse-only run exited %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	var out runJSONOut
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse run --json: %v\nstdout: %s", err, res.Stdout)
	}
	if out.RunID != nil || out.CreatedAtMs != nil {
		t.Errorf("a browse-only run reported run_id=%v created_at_ms=%v, want both null", out.RunID, out.CreatedAtMs)
	}
}

// -- opaque identity, explicit time -----------------------------------------

// TestTwoRunsAtOneMillisecondAreTwoRecords is the case the proof-of-concept
// schema could not represent: its run id WAS the clock, so a second
// invocation inside the same tick silently reused the first one's row. Under
// FLIP_NOW both invocations here read the exact same millisecond.
//
// Two records, two identities, one timestamp -- and the JSON says so in two
// separate fields.
func TestTwoRunsAtOneMillisecondAreTwoRecords(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())

	first := runOnce(t, w, fw)
	second := runOnce(t, w, fw)

	if first.RunID == nil || second.RunID == nil {
		t.Fatalf("expected both invocations to journal a run, got %v and %v", first.RunID, second.RunID)
	}
	if *first.RunID == *second.RunID {
		t.Fatalf("two invocations at the same millisecond reused run id %d", *first.RunID)
	}
	if first.CreatedAtMs == nil || second.CreatedAtMs == nil {
		t.Fatalf("expected an explicit created_at_ms from both, got %v and %v", first.CreatedAtMs, second.CreatedAtMs)
	}
	if *first.CreatedAtMs != *second.CreatedAtMs {
		t.Errorf("created_at_ms differs (%d vs %d) although FLIP_NOW pinned both invocations to one instant",
			*first.CreatedAtMs, *second.CreatedAtMs)
	}
	if *first.CreatedAtMs != int64(runNow*1000) {
		t.Errorf("created_at_ms = %d, want the pinned invocation clock %d", *first.CreatedAtMs, int64(runNow*1000))
	}
	// The identity must not BE the time, in either unit.
	for _, id := range []int64{*first.RunID, *second.RunID} {
		if id == int64(runNow) || id == int64(runNow*1000) {
			t.Errorf("run id %d is the invocation clock; identity must be opaque", id)
		}
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()

	var runCount int
	if err := db.QueryRow(`SELECT count(*) FROM runs`).Scan(&runCount); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if runCount != 2 {
		t.Fatalf("expected 2 runs rows, got %d -- the second invocation must not merge into the first", runCount)
	}

	// Both records are complete: each run carries its own suggestions, and
	// every row belongs to the account that was named on the command line.
	for _, id := range []int64{*first.RunID, *second.RunID} {
		var sugs int
		if err := db.QueryRow(
			`SELECT count(*) FROM suggestions WHERE user_id = ? AND run_id = ?`, harness.DefaultOwnerID, id,
		).Scan(&sugs); err != nil {
			t.Fatalf("count suggestions for run %d: %v", id, err)
		}
		if sugs == 0 {
			t.Errorf("run %d journaled no suggestions; a run and its shortlist are one record", id)
		}
	}

	var owner, source string
	var createdAtMs int64
	var scoreGeneratedAtMs sql.NullInt64
	if err := db.QueryRow(
		`SELECT user_id, source, created_at_ms, score_generated_at_ms FROM runs WHERE run_id = ?`, *first.RunID,
	).Scan(&owner, &source, &createdAtMs, &scoreGeneratedAtMs); err != nil {
		t.Fatalf("read run %d: %v", *first.RunID, err)
	}
	if owner != harness.DefaultOwnerID {
		t.Errorf("runs.user_id = %q, want the account named by --user", owner)
	}
	if source != "cli" {
		t.Errorf("runs.source = %q, want cli", source)
	}
	if createdAtMs != *first.CreatedAtMs {
		t.Errorf("runs.created_at_ms = %d, but the command reported %d", createdAtMs, *first.CreatedAtMs)
	}
	// A CLI run scores and records in one breath: there is no separate
	// snapshot time, and inventing one from the id is exactly what this
	// schema exists to stop.
	if scoreGeneratedAtMs.Valid {
		t.Errorf("runs.score_generated_at_ms = %d, want NULL for a CLI run", scoreGeneratedAtMs.Int64)
	}
}

func runOnce(t *testing.T, w *harness.Workdir, fw *harness.FakeWiki) runJSONOut {
	t.Helper()
	res := w.MustRun(t, fw.BaseURL(), runNow, "run", "--json")
	var out runJSONOut
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		t.Fatalf("parse run --json: %v\nstdout: %s", err, res.Stdout)
	}
	return out
}

// -- one Account's calibration ----------------------------------------------

// TestCalibrationFooterReadsOnlyTheSelectedAccount pins the browse-mode
// footer's scope. It is a sentence about how the operator's OWN past
// suggestions turned out; built from a shared journal without an owner it
// would quietly report somebody else's fills as theirs.
//
// The other account's history is the only graded history in the journal, so
// a footer appearing at all under our account would be the bug.
func TestCalibrationFooterReadsOnlyTheSelectedAccount(t *testing.T) {
	const otherAccount = "22222222-2222-4222-8222-222222222222"

	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())

	// A fully gradeable, filled round trip -- for somebody else. The run is
	// old enough that its whole buy+sell window has elapsed by runNow.
	const otherRunID = 4242
	otherRunTS := int64(runNow) - 41*3600
	horizonS, sellWinS := int64(4*3600), int64(36*3600)
	w.SeedMarket(t, genGradeRows(981, otherRunTS, otherRunTS+horizonS+sellWinS, 95, 115, 0))
	w.SeedRuns(t, []harness.Run{{
		Owner: otherAccount, RunID: otherRunID, CreatedAtMs: otherRunTS * 1000,
		GitSHA: "other", Semantics: 6, ConfigJSON: map[string]any{},
	}})
	sw := 36.0
	w.SeedSuggestions(t, []harness.Suggestion{{
		Owner: otherAccount, RunID: otherRunID, ItemID: 981, Name: "Other account's item",
		BuyPrice: 100, SellPrice: 110, Qty: 10, NetUnit: 8, EProfit: 80,
		PBuy: 0.9, PSell: 0.9, Q: 0.1, HorizonHours: 4, SellWindowHours: &sw,
	}})

	ours := w.MustRun(t, fw.BaseURL(), runNow, "run")
	if strings.Contains(ours.Stdout, "Latest calibration") {
		t.Errorf("our account's run printed a calibration footer built from another account's history:\n%s", ours.Stdout)
	}

	// The same journal, read as the account that DOES have that history,
	// reports it -- so the absence above is scoping, not a footer that
	// silently stopped working.
	theirs := w.Run(t, fw.BaseURL(), runNow, "run", "--user", otherAccount)
	if theirs.ExitCode != 0 {
		t.Fatalf("run as the other account exited %d\nstderr:\n%s", theirs.ExitCode, theirs.Stderr)
	}
	if !strings.Contains(theirs.Stdout, "Latest calibration") {
		t.Errorf("the account that owns the graded history got no calibration footer:\n%s", theirs.Stdout)
	}
}

// -- opening an unconverted journal -----------------------------------------

// TestRunRefusesTheProofOfConceptJournalWithoutTouchingIt pins the ordinary
// path's refusal at the binary boundary: a journal whose personal rows have
// no owner is not silently upgraded by a command an operator happened to
// run. They are told which command converts it, and their records are
// exactly as they left them.
func TestRunRefusesTheProofOfConceptJournalWithoutTouchingIt(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	harness.SeedV6Journal(t, w.JournalPath())

	before := func() string {
		db := harness.OpenJournalDBAsIs(t, w.JournalPath())
		defer db.Close()
		return harness.PersonalRowSnapshot(t, db, harness.V6PersonalTables)
	}()

	res := w.RunRaw(t, fw.BaseURL(), runNow, "run", "--user", harness.DefaultOwnerID)
	if res.ExitCode == 0 {
		t.Fatalf("expected `flip run` to refuse an unowned journal, got exit 0\nstdout:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stderr, "accounts migrate-owner") {
		t.Errorf("stderr = %q, want the owner-migration guidance", res.Stderr)
	}

	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	defer db.Close()
	if after := harness.PersonalRowSnapshot(t, db, harness.V6PersonalTables); after != before {
		t.Errorf("a refused run changed the trade records\nbefore:\n%s\nafter:\n%s", before, after)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if version != 6 {
		t.Errorf("user_version = %d, want the untouched 6", version)
	}
}

// TestFreshJournalIsCreatedOwned pins the other side: a brand-new
// installation gets the owned schema directly, never a legacy shape it
// would then have to convert.
func TestFreshJournalIsCreatedOwned(t *testing.T) {
	w := harness.NewWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	w.WriteConfig(t, runBaseCfg())
	w.MustRun(t, fw.BaseURL(), runNow, "run")

	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	defer db.Close()

	// Every personal table carries an owner, and the tables a later ticket
	// needs as real foreign-key parents exist from the start.
	owned := []string{
		"runs", "suggestions", "decisions", "ge_offers",
		"ge_offer_observations", "flip_overrides", "notified_fills",
	}
	for _, table := range owned {
		var count int
		if err := db.QueryRow(
			`SELECT count(*) FROM pragma_table_info(?) WHERE name='user_id'`, table,
		).Scan(&count); err != nil {
			t.Fatalf("inspect %s: %v", table, err)
		}
		if count != 1 {
			t.Errorf("%s has no user_id column; a fresh journal must be created owned", table)
		}
	}
	var devices int
	if err := db.QueryRow(
		`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='plugin_devices'`,
	).Scan(&devices); err != nil {
		t.Fatalf("inspect plugin_devices: %v", err)
	}
	if devices != 1 {
		t.Error("plugin_devices is missing; device provenance columns must point at a real table")
	}

	// And the old seconds-based timestamp columns are gone, not aliased.
	for _, col := range []struct{ table, column string }{
		{"ge_offers", "imported_at"},
		{"flip_overrides", "updated_at"},
		{"notified_fills", "notified_at"},
		{"decisions", "decided_at"},
	} {
		var count int
		if err := db.QueryRow(
			`SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, col.table, col.column,
		).Scan(&count); err != nil {
			t.Fatalf("inspect %s.%s: %v", col.table, col.column, err)
		}
		if count != 0 {
			t.Errorf("%s.%s still exists; the owned schema names its times in milliseconds", col.table, col.column)
		}
	}
}
