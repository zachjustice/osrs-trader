package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// The conversion's fault-injection seam. It is a hermetic test seam in the
// same family as FLIP_NOW: a real operator never sets it, and with it unset
// every injection point below is inert. It exists because the guarantees this
// command is for -- "a precommit failure leaves the complete legacy journal",
// "an interruption after commit leaves the complete owned journal" -- cannot be
// observed from a suite that can only ask for success.
const (
	migrationFaultEnv       = "FLIP_OWNER_MIGRATION_FAIL_AT"
	migrationInterruptCode  = 70
	migrationReportSuffix   = ".conversion-report.json"
	migrationTierGroupRunID = int64(1751000000)
	migrationDuplicateID    = "44444444-4444-4444-8444-444444444444"
)

// seedConversionSource builds the version-7 journal every test below converts:
// the shared fixture plus the two cases it does not carry on its own -- a
// complete scheduler tier group, whose score-generation time is recoverable,
// and a duplicated Decision identifier.
func seedConversionSource(t *testing.T, w *harness.Workdir) {
	t.Helper()
	harness.SeedV7Journal(t, w.JournalPath())
	seedConversionExtras(t, w)
}

// seedConversionExtras adds the two cases the shared version-7 fixture does
// not carry to whatever version-7 journal already exists at w's journal
// path. It is separate from seedConversionSource so the integration
// rehearsal can put the same personal record under an Account that `flip
// accounts bootstrap` created rather than under the fixture's hand-written
// one (see harness.SeedV7JournalWithAccount).
func seedConversionExtras(t *testing.T, w *harness.Workdir) {
	t.Helper()
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	for index, hours := range []float64{0.25, 0.5} {
		runID := migrationTierGroupRunID + int64(index)
		config := fmt.Sprintf(`{"trade_horizon_minutes":[30,60],"default_trade_horizon_minutes":30,`+
			`"horizon_hours":%g,"sell_window_hours":%g,"available_gold":5000000}`, hours, hours)
		if _, err := db.Exec(`INSERT INTO runs (run_id,git_sha,semantics,config_json) VALUES (?,'tick-sha',14,?)`,
			runID, config); err != nil {
			t.Fatalf("seed tier-group run: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO suggestions
			(run_id,item_id,name,buy_price,sell_price,qty,net_unit,e_profit,p_buy,p_sell,q,horizon_hours,sell_window_hours)
			VALUES (?,?,'Death rune',180,190,3000,4.2,12600,0.72,0.69,0.3,?,?)`,
			runID, 560+index, hours, hours); err != nil {
			t.Fatalf("seed tier-group suggestion: %v", err)
		}
	}
	for i := 0; i < 2; i++ {
		if _, err := db.Exec(`INSERT INTO decisions
			(decided_at,run_id,item_id,action,buy,sell,qty,net_unit,decision_id)
			VALUES (?,1750000000,?,'skip',1,2,1,1.0,?)`,
			1750000060000+int64(i), 700+i, migrationDuplicateID); err != nil {
			t.Fatalf("seed duplicate Decision id: %v", err)
		}
	}
}

// recoveryDir is the private directory an operator is told to put recovery
// artifacts in, and that the converter requires.
func recoveryDir(t *testing.T, w *harness.Workdir) string {
	t.Helper()
	dir := w.Path("recovery")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create recovery directory: %v", err)
	}
	return dir
}

func TestAccountsMigrateOwnerConvertsToACompleteOwnedJournal(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedConversionSource(t, w)
	backup := filepath.Join(recoveryDir(t, w), "journal-before-owner.db")
	report := backup + migrationReportSuffix
	legacyRows := harness.PersonalRowSnapshot(t,
		harness.OpenJournalDBAsIs(t, w.JournalPath()), harness.V6PersonalTables)

	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID, "--backup", backup)
	if res.ExitCode != 0 {
		t.Fatalf("conversion exit=%d, want 0\nstdout:\n%s\nstderr:\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	for _, want := range []string{
		"Ownership migration: COMMITTED",
		"source schema: version 7 (supported proof-of-concept)",
		fmt.Sprintf("target schema: version %d (Account-owned)", harness.JournalSchemaVersion),
		"owner Account ID: " + harness.V7OwnerID,
		"verified backup: " + backup,
		"conversion report: " + report,
		"backup verification: verified=true schema_version=7 shape=true counts=true integrity_check=ok foreign_key_check=ok",
		"converted journal: integrity_check=ok foreign_key_check=ok",
		"runs: source=4 converted=4",
		"suggestions: source=4 converted=4",
		"decisions: source=4 converted=4",
		"ge_offers: source=2 converted=2",
		"ge_offer_observations: source=2 converted=2",
		"flip_overrides: source=1 converted=1",
		"notified_fills: source=1 converted=1",
		"plugin_devices: source=0 converted=0",
		"users: source=1 converted=1 unchanged",
		"old_run_id=1750000000 new_run_id=1 created_at_ms=1750000000000 score_generated_at_ms=unknown evidence=none",
		"old_run_id=1751000000 new_run_id=3 created_at_ms=1751000000000 score_generated_at_ms=1751000000000 evidence=established_tick_tier_group",
		"old_run_id=1751000001 new_run_id=4 created_at_ms=1751000001000 score_generated_at_ms=1751000000000 evidence=established_tick_tier_group",
		"Decision IDs: total=4 retained=1 fresh=3",
		"null device provenance: decisions=4 ge_offer_observations=2 ge_offers=2",
		"retain the verified backup",
	} {
		if !strings.Contains(res.Stdout, want) {
			t.Errorf("stdout missing %q:\n%s", want, res.Stdout)
		}
	}

	// The source is now a complete, valid, Account-owned journal -- proved by
	// opening it with the real binary, which refuses any other schema.
	list := w.RunRaw(t, "", 0, "accounts", "list")
	if list.ExitCode != 0 || !strings.Contains(list.Stdout, harness.V7OwnerID) {
		t.Fatalf("converted journal is not openable\nexit=%d\nstdout:\n%s\nstderr:\n%s", list.ExitCode, list.Stdout, list.Stderr)
	}

	converted := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if version := queryInt(t, converted, "PRAGMA user_version"); version != harness.JournalSchemaVersion {
		t.Fatalf("converted user_version = %d, want the current %d", version, harness.JournalSchemaVersion)
	}
	for table, want := range map[string]int64{
		"runs": 4, "suggestions": 4, "decisions": 4, "ge_offers": 2,
		"ge_offer_observations": 2, "flip_overrides": 1, "notified_fills": 1,
		"plugin_devices": 0, "users": 1, "password_credentials": 1,
		"security_events": 1, "bootstrap_state": 1,
	} {
		if got := queryInt64(t, converted, `SELECT count(*) FROM "`+table+`"`); got != want {
			t.Errorf("converted %s = %d rows, want %d", table, got, want)
		}
	}
	for _, table := range harness.V6PersonalTables {
		if got := queryInt64(t, converted,
			`SELECT count(*) FROM "`+table+`" WHERE user_id <> ?`, harness.V7OwnerID); got != 0 {
			t.Errorf("%d converted %s row(s) are owned by somebody else", got, table)
		}
	}

	// Every supported fact, against its target value or documented mapping.
	// Runs: the legacy second-based id becomes event time, the id itself is
	// reallocated, and provenance survives.
	assertRow(t, converted, `SELECT created_at_ms, score_generated_at_ms, source, git_sha, semantics
		FROM runs WHERE created_at_ms = 1750000000000`,
		int64(1750000000000), nil, "import", "abc123", int64(13))
	assertRow(t, converted, `SELECT created_at_ms, score_generated_at_ms, source, git_sha, semantics
		FROM runs WHERE created_at_ms = 1751000001000`,
		int64(1751000001000), int64(1751000000000), "import", "tick-sha", int64(14))
	if got := queryInt64(t, converted, `SELECT count(*) FROM runs WHERE run_id > 4`); got != 0 {
		t.Errorf("%d run(s) kept a legacy second-based identity", got)
	}
	if got := queryInt64(t, converted, `SELECT count(*) FROM runs WHERE json_valid(config_json) = 0`); got != 0 {
		t.Errorf("%d converted run(s) lost their configuration JSON", got)
	}

	// Suggestions: predictions present stay exact, predictions absent stay absent.
	assertRow(t, converted, `SELECT buy_price, sell_price, qty, p_buy_lcb, ess_sell, expected_hold_h
		FROM suggestions WHERE item_id = 561`,
		int64(94), int64(99), int64(12000), 0.62, 28.25, 1.25)
	assertRow(t, converted, `SELECT p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, sell_window_hours, expected_hold_h
		FROM suggestions WHERE item_id = 565`, nil, nil, nil, nil, nil, nil)

	// Offers and observations: seconds become milliseconds, milliseconds stay exact.
	assertRow(t, converted, `SELECT imported_at_ms, posted_at_ms, completed_at_ms, spent, slot, device_id
		FROM ge_offers WHERE uuid = 'offer-nature-buy'`,
		int64(1750002000000), int64(1750000100000), int64(1750001800000), int64(1128000), int64(3), nil)
	assertRow(t, converted, `SELECT imported_at_ms, posted_at_ms, completed_at_ms, spent, slot
		FROM ge_offers WHERE uuid = 'offer-blood-open'`,
		int64(1750003800000), int64(1750003700000), nil, nil, nil)
	assertRow(t, converted, `SELECT observed_at_ms, imported_at_ms, qty_filled, spent, kind, device_id
		FROM ge_offer_observations WHERE event_id = 'event-2'`,
		int64(1750001800000), int64(1750002000000), int64(12000), int64(1128000), "terminal", nil)
	assertRow(t, converted, `SELECT updated_at_ms FROM flip_overrides WHERE uuid = 'offer-nature-buy'`,
		int64(1750002100000))
	assertRow(t, converted, `SELECT notified_at_ms FROM notified_fills WHERE uuid = 'offer-nature-buy'`,
		int64(1750002200000))

	// Decisions: millisecond event time retained, the one valid identifier
	// kept, the duplicated pair and the missing one replaced, all four
	// records preserved as distinct, no device provenance invented.
	assertRow(t, converted, `SELECT decided_at_ms, offer_uuid, decision_id, device_id
		FROM decisions WHERE item_id = 561`,
		int64(1750000050000), "offer-nature-buy", "22222222-2222-4222-8222-222222222222", nil)
	if got := queryInt64(t, converted, `SELECT count(*) FROM decisions WHERE decision_id = ?`, migrationDuplicateID); got != 0 {
		t.Errorf("%d Decision(s) kept the duplicated identifier", got)
	}
	if got := queryInt64(t, converted, `SELECT count(DISTINCT decision_id) FROM decisions`); got != 4 {
		t.Errorf("distinct Decision ids = %d, want 4 (no record merged away)", got)
	}
	for _, table := range []string{"ge_offers", "ge_offer_observations", "decisions"} {
		if got := queryInt64(t, converted, `SELECT count(*) FROM "`+table+`" WHERE device_id IS NOT NULL`); got != 0 {
			t.Errorf("%s invented Linked-device provenance on %d row(s)", table, got)
		}
	}

	// The backup is an independent, consistent snapshot of the exact source
	// that was converted -- still the legacy schema, still holding the legacy
	// identities the target no longer has.
	backupDB := harness.OpenJournalDBAsIs(t, backup)
	if version := queryInt(t, backupDB, "PRAGMA user_version"); version != 7 {
		t.Errorf("backup user_version = %d, want 7", version)
	}
	if got := harness.PersonalRowSnapshot(t, backupDB, harness.V6PersonalTables); got != legacyRows {
		t.Errorf("backup is not the source that was converted\nsource:\n%s\nbackup:\n%s", legacyRows, got)
	}
	var integrity string
	if err := backupDB.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Errorf("backup integrity_check = %q (%v)", integrity, err)
	}
	assertPrivate(t, backup)
	assertPrivate(t, report)

	body := readReport(t, report)
	for _, forbidden := range []string{"operator@example.com", "argon2id", "Nature rune", "available_gold"} {
		if strings.Contains(string(body), forbidden) {
			t.Errorf("report disclosed %q:\n%s", forbidden, body)
		}
	}
	decoded := decodeReport(t, body)
	if decoded["status"] != "committed" || decoded["finalized_by"] != "converter" {
		t.Errorf("report completion = %v / %v, want a converter-finalized committed attempt",
			decoded["status"], decoded["finalized_by"])
	}
	if decoded["owner_account_id"] != harness.V7OwnerID {
		t.Errorf("report owner = %v, want %s", decoded["owner_account_id"], harness.V7OwnerID)
	}
	if decoded["recovered_score_times"] != float64(2) {
		t.Errorf("report recovered score times = %v, want 2", decoded["recovered_score_times"])
	}
	evidence, _ := decoded["score_time_evidence_categories"].(map[string]any)
	if evidence["established_tick_tier_group"] != float64(2) || evidence["none"] != float64(2) {
		t.Errorf("report score-time evidence = %v, want two of each case", evidence)
	}
	provenance, _ := decoded["null_device_provenance"].(map[string]any)
	if provenance["decisions"] != float64(4) || provenance["ge_offers"] != float64(2) {
		t.Errorf("report null device provenance = %v", provenance)
	}
	mappings, _ := decoded["decision_mappings"].([]any)
	if len(mappings) != 3 {
		t.Fatalf("report Decision remappings = %d, want 3", len(mappings))
	}
	reasons := map[string]int{}
	for _, entry := range mappings {
		mapping, _ := entry.(map[string]any)
		reasons[fmt.Sprint(mapping["reason"])]++
		if mapping["source_row_id"] == nil {
			t.Errorf("Decision remapping does not identify its source row: %v", mapping)
		}
	}
	if reasons["duplicate"] != 2 || reasons["missing"] != 1 {
		t.Errorf("report Decision remapping reasons = %v", reasons)
	}
}

func TestAccountsMigrateOwnerRefusesToConvertAConvertedJournal(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedConversionSource(t, w)
	dir := recoveryDir(t, w)
	first := w.RunRaw(t, "", 0, "accounts", "migrate-owner",
		"--user", harness.V7OwnerID, "--backup", filepath.Join(dir, "first.db"))
	if first.ExitCode != 0 {
		t.Fatalf("first conversion failed:\n%s\n%s", first.Stdout, first.Stderr)
	}
	before := snapshotDirectory(t, w.Path("data"))

	second := w.RunRaw(t, "", 0, "accounts", "migrate-owner",
		"--user", harness.V7OwnerID, "--backup", filepath.Join(dir, "second.db"))
	if second.ExitCode == 0 {
		t.Fatalf("a second conversion overwrote a converted journal:\n%s", second.Stdout)
	}
	if !strings.Contains(second.Stdout+second.Stderr, "already Account-owned") {
		t.Errorf("rerun refusal does not explain itself:\n%s\n%s", second.Stdout, second.Stderr)
	}
	if after := snapshotDirectory(t, w.Path("data")); after != before {
		t.Error("a refused rerun changed the converted journal")
	}
	if _, err := os.Stat(filepath.Join(dir, "second.db")); err == nil {
		t.Error("a refused rerun created a recovery artifact")
	}
}

// TestAccountsMigrateOwnerRollsBackInjectedConversionFailures inspects the
// result of each injected failure independently: the journal must be the
// complete legacy source -- which the real binary proves by still refusing to
// open it -- and never a mixture of the two schemas.
func TestAccountsMigrateOwnerRollsBackInjectedConversionFailures(t *testing.T) {
	for _, stage := range []string{
		"target_created", "copying", "before_replacement",
		"after_replacement", "final_validation", "report_prepare",
	} {
		t.Run(stage, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			seedConversionSource(t, w)
			backup := filepath.Join(recoveryDir(t, w), "journal-before-owner.db")
			before := snapshotDirectory(t, w.Path("data"))

			res := w.RunRawEnv(t, map[string]string{migrationFaultEnv: stage}, "", 0,
				"accounts", "migrate-owner", "--user", harness.V7OwnerID, "--backup", backup)
			if res.ExitCode == 0 {
				t.Fatalf("injected failure at %s did not fail the conversion:\n%s", stage, res.Stdout)
			}
			if after := snapshotDirectory(t, w.Path("data")); after != before {
				t.Fatalf("failure at %s changed the source\nbefore:\n%s\nafter:\n%s", stage, before, after)
			}

			source := harness.OpenJournalDBAsIs(t, w.JournalPath())
			if version := queryInt(t, source, "PRAGMA user_version"); version != 7 {
				t.Fatalf("source user_version = %d, want the untouched 7", version)
			}
			// A complete legacy source, not a partially owned one: every
			// legacy table still carries its legacy columns and no target
			// column, and the converter's scratch tables are gone.
			for table, column := range map[string]string{
				"ge_offers": "imported_at", "flip_overrides": "updated_at", "notified_fills": "notified_at",
			} {
				if !hasColumn(t, source, table, column) {
					t.Errorf("legacy %s lost its %s column", table, column)
				}
				if hasColumn(t, source, table, "user_id") {
					t.Errorf("legacy %s gained an ownership column", table)
				}
			}
			if got := queryInt64(t, source,
				`SELECT count(*) FROM sqlite_master WHERE name LIKE 'owner_migration_legacy_%' OR name = 'plugin_devices'`); got != 0 {
				t.Errorf("%d conversion scratch object(s) survived the rollback", got)
			}
			if got := queryInt64(t, source, `SELECT count(*) FROM decisions`); got != 4 {
				t.Errorf("legacy Decisions = %d, want the original 4", got)
			}

			// The binary still refuses the journal, which is what a complete
			// unconverted source looks like from outside.
			list := w.RunRaw(t, "", 0, "accounts", "list")
			if list.ExitCode == 0 || !strings.Contains(list.Stdout+list.Stderr, "proof-of-concept personal schema") {
				t.Errorf("rolled-back source is not recognizably legacy\nexit=%d\n%s\n%s", list.ExitCode, list.Stdout, list.Stderr)
			}

			decoded := decodeReport(t, readReport(t, backup+migrationReportSuffix))
			if decoded["status"] != "rolled_back" {
				t.Errorf("report status = %v, want rolled_back", decoded["status"])
			}
		})
	}
}

// TestAccountsMigrateOwnerRecoversAnInterruptedCommit covers the one failure
// that is NOT a rollback: the process died between committing and finishing
// its report. The evidence must be enough to establish that, and no rerun may
// overwrite the converted journal.
func TestAccountsMigrateOwnerRecoversAnInterruptedCommit(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedConversionSource(t, w)
	backup := filepath.Join(recoveryDir(t, w), "journal-before-owner.db")
	report := backup + migrationReportSuffix

	res := w.RunRawEnv(t, map[string]string{migrationFaultEnv: "interrupt_after_commit"}, "", 0,
		"accounts", "migrate-owner", "--user", harness.V7OwnerID, "--backup", backup)
	if res.ExitCode != migrationInterruptCode {
		t.Fatalf("interrupted run exit=%d, want %d\nstdout:\n%s\nstderr:\n%s",
			res.ExitCode, migrationInterruptCode, res.Stdout, res.Stderr)
	}
	source := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if version := queryInt(t, source, "PRAGMA user_version"); version != harness.JournalSchemaVersion {
		t.Fatalf("interrupted run left user_version=%d; the commit was lost", version)
	}
	prepared := decodeReport(t, readReport(t, report))
	if prepared["status"] != "prepared" {
		t.Fatalf("interrupted report status = %v, want prepared", prepared["status"])
	}

	// Rerunning the conversion must not touch the converted journal.
	rerun := w.RunRaw(t, "", 0, "accounts", "migrate-owner",
		"--user", harness.V7OwnerID, "--backup", filepath.Join(recoveryDir(t, w), "retry.db"))
	if rerun.ExitCode == 0 || !strings.Contains(rerun.Stdout+rerun.Stderr, "already Account-owned") {
		t.Fatalf("a rerun did not refuse the converted journal\nexit=%d\n%s\n%s", rerun.ExitCode, rerun.Stdout, rerun.Stderr)
	}

	finish := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--backup", backup, "--finish-report")
	if finish.ExitCode != 0 {
		t.Fatalf("finishing the report failed\nstdout:\n%s\nstderr:\n%s", finish.Stdout, finish.Stderr)
	}
	if !strings.Contains(finish.Stdout, "Ownership migration report: COMMITTED") {
		t.Errorf("recovery did not establish the committed outcome:\n%s", finish.Stdout)
	}
	finished := decodeReport(t, readReport(t, report))
	if finished["status"] != "committed" || finished["finalized_by"] != "recovery" {
		t.Errorf("finished report = %v / %v, want a recovery-finalized committed attempt",
			finished["status"], finished["finalized_by"])
	}

	// A finished report is never re-decided.
	again := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--backup", backup, "--finish-report")
	if again.ExitCode == 0 || !strings.Contains(again.Stdout+again.Stderr, "already committed") {
		t.Errorf("a committed report was finished again\nexit=%d\n%s\n%s", again.ExitCode, again.Stdout, again.Stderr)
	}
}

// TestAccountsMigrateOwnerReportsACommitItCouldNotFinalize is the interrupted
// commit's sibling: the process survived, so it must say plainly that the
// conversion happened rather than reporting a rollback it did not perform.
func TestAccountsMigrateOwnerReportsACommitItCouldNotFinalize(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedConversionSource(t, w)
	backup := filepath.Join(recoveryDir(t, w), "journal-before-owner.db")

	res := w.RunRawEnv(t, map[string]string{migrationFaultEnv: "report_finalize"}, "", 0,
		"accounts", "migrate-owner", "--user", harness.V7OwnerID, "--backup", backup)
	if res.ExitCode == 0 {
		t.Fatalf("a failed finalization was reported as success:\n%s", res.Stdout)
	}
	combined := res.Stdout + res.Stderr
	if !strings.Contains(combined, "COMMITTED") || !strings.Contains(combined, "--finish-report") {
		t.Errorf("output does not distinguish a committed conversion from a rollback:\n%s", combined)
	}
	if strings.Contains(res.Stdout, "Ownership migration: ROLLED_BACK") {
		t.Errorf("a committed conversion was reported as rolled back:\n%s", res.Stdout)
	}
	source := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if version := queryInt(t, source, "PRAGMA user_version"); version != harness.JournalSchemaVersion {
		t.Fatalf("source user_version = %d, want the committed %d", version, harness.JournalSchemaVersion)
	}
	decoded := decodeReport(t, readReport(t, backup+migrationReportSuffix))
	if decoded["status"] != "prepared" {
		t.Errorf("report status = %v, want the durable prepared evidence", decoded["status"])
	}
}

func TestAccountsMigrateOwnerFailedBackupVerificationLeavesTheSourceUnchanged(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedConversionSource(t, w)
	backup := filepath.Join(recoveryDir(t, w), "journal-before-owner.db")
	before := snapshotDirectory(t, w.Path("data"))

	res := w.RunRawEnv(t, map[string]string{migrationFaultEnv: "backup_verify"}, "", 0,
		"accounts", "migrate-owner", "--user", harness.V7OwnerID, "--backup", backup)
	if res.ExitCode == 0 {
		t.Fatalf("an unverified backup did not stop the conversion:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stdout+res.Stderr, "unusable") {
		t.Errorf("failure does not identify the artifact as unusable:\n%s\n%s", res.Stdout, res.Stderr)
	}
	if after := snapshotDirectory(t, w.Path("data")); after != before {
		t.Error("a failed backup verification changed the source")
	}
	// The unusable artifact is kept and identified by durable evidence beside
	// it, rather than by an error message on a terminal somebody has closed.
	if _, err := os.Stat(backup); err != nil {
		t.Errorf("the unverified backup was discarded rather than identified: %v", err)
	}
	decoded := decodeReport(t, readReport(t, backup+migrationReportSuffix))
	if decoded["status"] != "rolled_back" {
		t.Errorf("report status = %v, want rolled_back", decoded["status"])
	}
	verification, _ := decoded["backup_verification"].(map[string]any)
	if verification["verified"] != false {
		t.Errorf("report claims an unusable backup was verified: %v", verification)
	}
	// The journal is still legacy, which the binary proves by refusing it.
	list := w.RunRaw(t, "", 0, "accounts", "list")
	if list.ExitCode == 0 || !strings.Contains(list.Stdout+list.Stderr, "proof-of-concept personal schema") {
		t.Errorf("source is not recognizably the untouched legacy journal\n%s\n%s", list.Stdout, list.Stderr)
	}
}

func TestAccountsMigrateOwnerRefusesMaintenanceContention(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedConversionSource(t, w)
	backup := filepath.Join(recoveryDir(t, w), "journal-before-owner.db")
	before := snapshotDirectory(t, w.Path("data"))

	// The lock is taken and released inside this function on purpose. POSIX
	// advisory locks are per PROCESS, not per descriptor: this test process
	// closing ANY descriptor on journal.db -- which reading the file for a
	// snapshot does -- would drop the lock it is holding. So nothing reads
	// the journal between acquiring it and observing the refusal.
	res := func() harness.Result {
		holder, err := sql.Open("sqlite", w.JournalPath()+"?_busy_timeout=100")
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Close()
		holder.SetMaxOpenConns(1)
		conn, err := holder.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		// Stand in for a running `flip web` or a second CLI holding the file.
		if _, err := conn.ExecContext(t.Context(), "BEGIN EXCLUSIVE"); err != nil {
			t.Fatalf("hold the journal: %v", err)
		}
		defer conn.ExecContext(t.Context(), "ROLLBACK")
		return w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID, "--backup", backup)
	}()

	if res.ExitCode == 0 {
		t.Fatalf("conversion proceeded while another process held the journal:\n%s", res.Stdout)
	}
	if !strings.Contains(res.Stdout+res.Stderr, "another process is using this journal") {
		t.Errorf("contention refusal does not explain itself:\n%s\n%s", res.Stdout, res.Stderr)
	}
	if after := snapshotDirectory(t, w.Path("data")); after != before {
		t.Error("a contended conversion changed the source")
	}
	if _, err := os.Stat(backup); err == nil {
		t.Error("a contended conversion created a recovery artifact")
	}
}

func TestAccountsMigrateOwnerRefusesUnsafeDestinationsWithoutConverting(t *testing.T) {
	for _, tc := range []struct {
		name   string
		backup func(*harness.Workdir) string
		setup  func(*testing.T, string)
		want   string
	}{
		{"source alias", func(w *harness.Workdir) string { return w.JournalPath() }, nil, "destination aliases the source journal"},
		{"source WAL sidecar", func(w *harness.Workdir) string { return w.JournalPath() + "-wal" }, nil, "reserved SQLite source sidecar"},
		{"unavailable parent", func(w *harness.Workdir) string { return w.Path("missing", "backup.db") }, nil, "parent directory is unavailable"},
		{"unsafe shared parent", func(w *harness.Workdir) string { return w.Path("shared", "backup.db") }, func(t *testing.T, backup string) {
			parent := filepath.Dir(backup)
			if err := os.MkdirAll(parent, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(parent, 0o777); err != nil {
				t.Fatal(err)
			}
		}, "parent directory is unsafe"},
		{"existing backup", func(w *harness.Workdir) string { return w.Path("recovery", "backup.db") }, func(t *testing.T, backup string) {
			if err := os.MkdirAll(filepath.Dir(backup), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(backup, []byte("previous recovery artifact"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, "destination already exists"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := harness.NewWorkdir(t)
			seedConversionSource(t, w)
			backup := tc.backup(w)
			if tc.setup != nil {
				tc.setup(t, backup)
			}
			before := snapshotDirectory(t, w.Dir)
			res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID, "--backup", backup)
			if res.ExitCode == 0 || !strings.Contains(res.Stdout+res.Stderr, tc.want) {
				t.Fatalf("want %q\nexit=%d\nstdout:\n%s\nstderr:\n%s", tc.want, res.ExitCode, res.Stdout, res.Stderr)
			}
			if after := snapshotDirectory(t, w.Dir); after != before {
				t.Fatalf("destination refusal changed the filesystem\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

func TestAccountsMigrateOwnerRefusesAValidationFailureWithoutConverting(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedConversionSource(t, w)
	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	if _, err := db.Exec("PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO flip_overrides (uuid,override,updated_at) VALUES ('orphan-override','not_flip',1)`); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(recoveryDir(t, w), "journal-before-owner.db")
	before := snapshotDirectory(t, w.Dir)

	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID, "--backup", backup)
	if res.ExitCode == 0 {
		t.Fatalf("an orphan row did not block the conversion:\n%s", res.Stdout)
	}
	for _, want := range []string{
		"table=flip_overrides key=orphan-override reason=missing Offer parent",
		"repair workflow: export the identified rows, repair only a copy",
	} {
		if !strings.Contains(res.Stdout, want) {
			t.Errorf("blocked conversion did not print %q:\n%s", want, res.Stdout)
		}
	}
	if after := snapshotDirectory(t, w.Dir); after != before {
		t.Error("a blocked conversion changed the filesystem")
	}
}

func TestAccountsMigrateOwnerRefusesInsufficientStorageWithoutConverting(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedConversionSource(t, w)
	var fs unix.Statfs_t
	if err := unix.Statfs(w.Dir, &fs); err != nil {
		t.Fatal(err)
	}
	available := uint64(fs.Bavail) * uint64(fs.Bsize)
	sparse := available/2 + 2<<20
	if sparse > uint64(^uint64(0)>>1) {
		t.Skip("filesystem size exceeds sparse-file test range")
	}
	if err := os.Truncate(w.JournalPath(), int64(sparse)); err != nil {
		t.Fatalf("extend sparse source: %v", err)
	}
	backup := filepath.Join(recoveryDir(t, w), "journal-before-owner.db")
	before := snapshotDirectoryMetadata(t, w.Dir)

	res := w.RunRaw(t, "", 0, "accounts", "migrate-owner", "--user", harness.V7OwnerID, "--backup", backup)
	if res.ExitCode == 0 || !strings.Contains(res.Stdout+res.Stderr, "insufficient free storage") {
		t.Fatalf("inadequate space did not block the conversion\nexit=%d\nstdout:\n%s\nstderr:\n%s",
			res.ExitCode, res.Stdout, res.Stderr)
	}
	if after := snapshotDirectoryMetadata(t, w.Dir); after != before {
		t.Error("a storage refusal changed the filesystem")
	}
}

func TestAccountsMigrateOwnerRejectsIncompatibleModes(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedConversionSource(t, w)
	backup := filepath.Join(recoveryDir(t, w), "journal-before-owner.db")
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"both modes", []string{"--user", harness.V7OwnerID, "--backup", backup, "--dry-run", "--finish-report"}, "separate modes"},
		{"no backup", []string{"--user", harness.V7OwnerID}, "--backup is required"},
		{"no owner", []string{"--backup", backup}, "--user is required"},
		{"finish without a report", []string{"--backup", backup, "--finish-report"}, "no conversion report"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := snapshotDirectory(t, w.Dir)
			res := w.RunRaw(t, "", 0, append([]string{"accounts", "migrate-owner"}, tc.args...)...)
			if res.ExitCode == 0 || !strings.Contains(res.Stdout+res.Stderr, tc.want) {
				t.Fatalf("want %q\nexit=%d\nstdout:\n%s\nstderr:\n%s", tc.want, res.ExitCode, res.Stdout, res.Stderr)
			}
			if after := snapshotDirectory(t, w.Dir); after != before {
				t.Error("an argument refusal changed the filesystem")
			}
		})
	}
}

// -- small assertions ---------------------------------------------------------

func queryInt(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var out int
	if err := db.QueryRow(query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func queryInt64(t *testing.T, db *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var out int64
	if err := db.QueryRow(query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

// assertRow compares one row column by column against expected values, where
// a nil expectation means the target must have kept the fact absent rather
// than invented a value for it.
func assertRow(t *testing.T, db *sql.DB, query string, want ...any) {
	t.Helper()
	values := make([]any, len(want))
	dest := make([]any, len(want))
	for i := range values {
		dest[i] = &values[i]
	}
	if err := db.QueryRow(query).Scan(dest...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	for i, expected := range want {
		if fmt.Sprint(values[i]) != fmt.Sprint(expected) {
			t.Errorf("%s: column %d = %v (%T), want %v", query, i, values[i], values[i], expected)
		}
	}
}

func hasColumn(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
		t.Fatalf("inspect %s.%s: %v", table, column, err)
	}
	return n > 0
}

func readReport(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read conversion report: %v", err)
	}
	return body
}

func decodeReport(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("conversion report is not readable JSON: %v\n%s", err, body)
	}
	return decoded
}

func assertPrivate(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Errorf("%s is readable beyond its owner (mode %v)", path, info.Mode().Perm())
	}
}
