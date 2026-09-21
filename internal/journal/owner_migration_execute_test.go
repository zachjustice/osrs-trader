package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// migrationFixtureOwner is the Account the fixtures below convert to. It is
// not a UUID on purpose: the identifier format is the CLI's validation, and
// the converter's job is to attach rows to whatever existing Account it is
// handed.
const migrationFixtureOwner = auth.UserID("fixture-owner")

// seedConversionSource writes a supported version-7 journal holding one of
// everything the converter has a rule for: a complete scheduler tier group
// (whose score-generation time is recoverable) beside a lone run (whose is
// not), suggestions with predictions both present and absent, offers with and
// without their nullable facts, and Decisions with a retained identifier, a
// duplicated one, and a missing one.
func seedConversionSource(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "journal.db")
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on")
	if err != nil {
		t.Fatalf("open conversion fixture: %v", err)
	}
	defer db.Close()
	for _, schema := range []string{ownerMigrationLegacySchema, identitySchema} {
		if _, err := db.Exec(schema); err != nil {
			t.Fatalf("apply conversion fixture schema: %v", err)
		}
	}
	tierConfig := func(hours float64) string {
		return fmt.Sprintf(`{"trade_horizon_minutes":[30,60],"default_trade_horizon_minutes":30,`+
			`"horizon_hours":%g,"sell_window_hours":%g,"available_gold":5000000}`, hours, hours)
	}
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users (user_id, email, email_key, display_name, status, role,
		    email_verified_at_ms, created_at_ms, updated_at_ms)
		  VALUES (?, 'op@example.com', 'op@example.com', 'Operator', 'pending', 'admin', NULL, 1, 1)`,
			[]any{string(migrationFixtureOwner)}},
		{`INSERT INTO password_credentials (user_id, password_hash, changed_at_ms)
		  VALUES (?, 'argon2id-fixture', 1)`, []any{string(migrationFixtureOwner)}},
		{`INSERT INTO security_events (event_id, occurred_at_ms, actor_user_id, subject_user_id,
		    event_type, outcome, request_id, metadata_json)
		  VALUES ('event-bootstrap', 1, ?, ?, 'bootstrap', 'success', NULL, '{}')`,
			[]any{string(migrationFixtureOwner), string(migrationFixtureOwner)}},
		{`INSERT INTO bootstrap_state (singleton, completed_at_ms, initial_owner_id) VALUES (1, 1, ?)`,
			[]any{string(migrationFixtureOwner)}},

		{`INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES (1750000000, 'sha-tick', 14, ?)`,
			[]any{tierConfig(0.25)}},
		{`INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES (1750000001, 'sha-tick', 14, ?)`,
			[]any{tierConfig(0.5)}},
		{`INSERT INTO runs (run_id, git_sha, semantics, config_json)
		  VALUES (1760000000, 'sha-lone', 15, '{"available_gold":7500000}')`, nil},

		{`INSERT INTO suggestions (run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
		    p_buy, p_sell, p_buy_lcb, p_sell_lcb, ess_buy, ess_sell, q, horizon_hours, sell_window_hours,
		    expected_hold_h, expected_buy_wait_h)
		  VALUES (1750000000, 561, 'Nature rune', 94, 99, 12000, 3.5, 42000.0, 0.81, 0.77,
		    0.62, 0.58, 31.5, 28.25, 0.35, 0.25, 0.25, 1.25, 0.75)`, nil},
		{`INSERT INTO suggestions (run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
		    p_buy, p_sell, q, horizon_hours, sell_window_hours)
		  VALUES (1750000001, 565, 'Blood rune', 310, 322, 4000, 6.1, 24400.0, 0.7, 0.66, 0.4, 0.5, 0.5)`, nil},
		{`INSERT INTO suggestions (run_id, item_id, name, buy_price, sell_price, qty, net_unit, e_profit,
		    p_buy, p_sell, q, horizon_hours)
		  VALUES (1760000000, 554, 'Fire rune', 4, 5, 1000, 0.5, 500.0, 0.9, 0.8, 0.2, 4)`, nil},

		{`INSERT INTO ge_offers (uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
		    slot, state, completed_at_ms, posted_at_ms, imported_at, spent)
		  VALUES ('offer-nature', 561, 'Nature rune', 1, 94, 12000, 12000, 3, 'BOUGHT',
		    1750001800000, 1750000100000, 1750002000, 1128000)`, nil},
		{`INSERT INTO ge_offers (uuid, item_id, item_name, is_buy, price, qty_filled, qty_total,
		    slot, state, completed_at_ms, posted_at_ms, imported_at, spent)
		  VALUES ('offer-blood', 565, 'Blood rune', 1, 310, 0, 4000, NULL, 'BUYING',
		    NULL, 1750003700000, 1750003800, NULL)`, nil},

		{`INSERT INTO ge_offer_observations (event_id, offer_uuid, offer_seq, observed_at_ms,
		    qty_filled, spent, state, kind, imported_at)
		  VALUES ('event-1', 'offer-nature', 0, 1750000100000, 0, NULL, 'BUYING', 'posted', 1750002000)`, nil},
		{`INSERT INTO ge_offer_observations (event_id, offer_uuid, offer_seq, observed_at_ms,
		    qty_filled, spent, state, kind, imported_at)
		  VALUES ('event-2', 'offer-nature', 1, 1750001800000, 12000, 1128000, 'BOUGHT', 'terminal', 1750002000)`, nil},

		// rowid 1 keeps its identifier; rowids 2 and 3 share one, and rowid 4
		// has none. Every one of them must survive as a distinct Decision.
		{`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
		  VALUES (1750000050000, 1750000000, 561, 'accept', 94, 99, 12000, 3.5, 'offer-nature',
		    '22222222-2222-4222-8222-222222222222')`, nil},
		{`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
		  VALUES (1750000051000, 1750000001, 565, 'skip', 310, 322, 4000, 6.1, NULL,
		    '33333333-3333-4333-8333-333333333333')`, nil},
		{`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
		  VALUES (1750000052000, 1750000001, 566, 'skip', 311, 323, 4000, 6.2, NULL,
		    '33333333-3333-4333-8333-333333333333')`, nil},
		{`INSERT INTO decisions (decided_at, run_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
		  VALUES (1760000050000, 1760000000, 554, 'accept', 4, 5, 1000, 0.5, 'offer-blood', NULL)`, nil},

		{`INSERT INTO flip_overrides (uuid, override, updated_at) VALUES ('offer-nature', 'force_flip', 1750002100)`, nil},
		{`INSERT INTO notified_fills (uuid, notified_at) VALUES ('offer-nature', 1750002200)`, nil},

		{fmt.Sprintf("PRAGMA user_version = %d", OwnerMigrationSourceVersion), nil},
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement.query, statement.args...); err != nil {
			t.Fatalf("seed conversion fixture (%s): %v", statement.query, err)
		}
	}
	return path
}

// conversionBackupPath puts the recovery artifacts in their own private
// directory, which is what the converter requires of a destination.
func conversionBackupPath(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "recovery")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("create recovery directory: %v", err)
	}
	return filepath.Join(dir, "journal-before-owner.db")
}

func TestExecuteOwnerMigrationConvertsEveryFactIntoTheFreshTargetSchema(t *testing.T) {
	source := seedConversionSource(t)
	backup := conversionBackupPath(t)

	execution, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1800000000000)
	if err != nil {
		t.Fatalf("ExecuteOwnerMigration: %v", err)
	}
	if execution.Report.Status != OwnerMigrationStatusCommitted {
		t.Fatalf("status = %q, want %q (%s)", execution.Report.Status, OwnerMigrationStatusCommitted, execution.Report.StatusDetail)
	}

	converted := openAsIs(t, source)
	if version := scalarInt(t, converted, "PRAGMA user_version"); version != SchemaVersion {
		t.Fatalf("converted schema version = %d, want %d", version, SchemaVersion)
	}

	// The converted file must be the schema an ordinary fresh journal is
	// created with -- not a renamed approximation of it, and with no table
	// left behind to remember a legacy identity.
	fresh := filepath.Join(t.TempDir(), "fresh.db")
	j, err := Open(fresh)
	if err != nil {
		t.Fatalf("open fresh journal: %v", err)
	}
	defer j.Close()
	freshDB := openAsIs(t, fresh)
	wantSchema := schemaDefinitions(t, freshDB)
	gotSchema := schemaDefinitions(t, converted)
	if gotSchema != wantSchema {
		t.Errorf("converted schema differs from a fresh journal's\nconverted:\n%s\nfresh:\n%s", gotSchema, wantSchema)
	}

	for table, want := range map[string]int64{
		"runs": 3, "suggestions": 3, "decisions": 4, "ge_offers": 2,
		"ge_offer_observations": 2, "flip_overrides": 1, "notified_fills": 1,
		"plugin_devices": 0, "users": 1, "password_credentials": 1,
		"security_events": 1, "bootstrap_state": 1,
	} {
		if got := scalarInt64(t, converted, `SELECT count(*) FROM "`+table+`"`); got != want {
			t.Errorf("converted %s holds %d rows, want %d", table, got, want)
		}
	}
	for _, table := range ownerMigrationPersonalTables {
		if got := scalarInt64(t, converted,
			`SELECT count(*) FROM "`+table+`" WHERE user_id <> ?`, string(migrationFixtureOwner)); got != 0 {
			t.Errorf("%d converted %s row(s) are not owned by the selected Account", got, table)
		}
	}

	// Runs: historical event time preserved, score time recovered only where
	// the scheduler tier group proves it, every import labelled as one.
	type runFact struct {
		created   int64
		score     sql.NullInt64
		source    string
		gitSHA    string
		semantics int64
	}
	runs := map[int64]runFact{}
	rows, err := converted.Query(`SELECT run_id, created_at_ms, score_generated_at_ms, source, git_sha, semantics FROM runs ORDER BY run_id`)
	if err != nil {
		t.Fatalf("read converted runs: %v", err)
	}
	var runIDs []int64
	for rows.Next() {
		var id int64
		var fact runFact
		if err := rows.Scan(&id, &fact.created, &fact.score, &fact.source, &fact.gitSHA, &fact.semantics); err != nil {
			t.Fatalf("scan converted run: %v", err)
		}
		runs[id] = fact
		runIDs = append(runIDs, id)
	}
	rows.Close()
	if len(runIDs) != 3 {
		t.Fatalf("converted run ids = %v, want three", runIDs)
	}
	byOldID := map[int64]int64{}
	for _, mapping := range execution.Report.RunMappings {
		byOldID[mapping.SourceRunID] = mapping.TargetRunID
	}
	for old, want := range map[int64]runFact{
		1750000000: {created: 1750000000000, score: sql.NullInt64{Int64: 1750000000000, Valid: true}, source: SourceImport, gitSHA: "sha-tick", semantics: 14},
		1750000001: {created: 1750000001000, score: sql.NullInt64{Int64: 1750000000000, Valid: true}, source: SourceImport, gitSHA: "sha-tick", semantics: 14},
		1760000000: {created: 1760000000000, source: SourceImport, gitSHA: "sha-lone", semantics: 15},
	} {
		got, ok := runs[byOldID[old]]
		if !ok {
			t.Fatalf("source run %d has no converted run", old)
		}
		if got != want {
			t.Errorf("source run %d converted to %+v, want %+v", old, got, want)
		}
	}
	// A database-allocated identity, not the legacy second-based one.
	for old, allocated := range byOldID {
		if allocated == old {
			t.Errorf("run %d kept its legacy identity instead of being allocated one", old)
		}
		if allocated <= 0 || allocated > int64(len(runIDs)) {
			t.Errorf("run %d was allocated identity %d, want a fresh small integer", old, allocated)
		}
	}

	// Seconds-based stamps become milliseconds; already-millisecond stamps stay exact.
	for _, tc := range []struct {
		query string
		want  int64
	}{
		{`SELECT imported_at_ms FROM ge_offers WHERE uuid='offer-nature'`, 1750002000000},
		{`SELECT completed_at_ms FROM ge_offers WHERE uuid='offer-nature'`, 1750001800000},
		{`SELECT posted_at_ms FROM ge_offers WHERE uuid='offer-nature'`, 1750000100000},
		{`SELECT imported_at_ms FROM ge_offer_observations WHERE event_id='event-2'`, 1750002000000},
		{`SELECT observed_at_ms FROM ge_offer_observations WHERE event_id='event-2'`, 1750001800000},
		{`SELECT updated_at_ms FROM flip_overrides WHERE uuid='offer-nature'`, 1750002100000},
		{`SELECT notified_at_ms FROM notified_fills WHERE uuid='offer-nature'`, 1750002200000},
		{`SELECT decided_at_ms FROM decisions WHERE item_id=561`, 1750000050000},
	} {
		if got := scalarInt64(t, converted, tc.query); got != tc.want {
			t.Errorf("%s = %d, want %d", tc.query, got, tc.want)
		}
	}

	// Nullable prediction facts survive as the nulls they were.
	var pBuyLCB, essBuy sql.NullFloat64
	if err := converted.QueryRow(`SELECT p_buy_lcb, ess_buy FROM suggestions WHERE item_id=565`).Scan(&pBuyLCB, &essBuy); err != nil {
		t.Fatalf("read converted suggestion: %v", err)
	}
	if pBuyLCB.Valid || essBuy.Valid {
		t.Errorf("absent predictions were invented: p_buy_lcb=%v ess_buy=%v", pBuyLCB, essBuy)
	}
	if got := scalarFloat(t, converted, `SELECT p_buy_lcb FROM suggestions WHERE item_id=561`); got != 0.62 {
		t.Errorf("present prediction changed: p_buy_lcb = %v, want 0.62", got)
	}

	// Decision identity: one retained, three replaced, four distinct records,
	// and no Linked device invented for any imported row.
	if got := scalarInt64(t, converted, `SELECT count(*) FROM decisions WHERE decision_id='22222222-2222-4222-8222-222222222222'`); got != 1 {
		t.Errorf("valid unique Decision id was not retained (%d rows)", got)
	}
	if got := scalarInt64(t, converted, `SELECT count(DISTINCT decision_id) FROM decisions`); got != 4 {
		t.Errorf("distinct Decision ids = %d, want 4", got)
	}
	if len(execution.Report.DecisionMappings) != 3 {
		t.Errorf("Decision remappings = %d, want 3 (two duplicates and one missing)", len(execution.Report.DecisionMappings))
	}
	reasons := map[string]int{}
	for _, mapping := range execution.Report.DecisionMappings {
		reasons[mapping.Reason]++
		if mapping.SourceRowID == 0 {
			t.Errorf("Decision remapping does not identify its source row: %+v", mapping)
		}
	}
	if reasons["duplicate"] != 2 || reasons["missing"] != 1 {
		t.Errorf("Decision remapping reasons = %v, want two duplicate and one missing", reasons)
	}
	for _, table := range []string{"ge_offers", "ge_offer_observations", "decisions"} {
		if got := scalarInt64(t, converted, `SELECT count(*) FROM "`+table+`" WHERE device_id IS NOT NULL`); got != 0 {
			t.Errorf("%s fabricated device provenance for %d row(s)", table, got)
		}
	}

	// The backup is a consistent copy of the supported source, openable on
	// its own and still at the legacy version.
	backupDB := openAsIs(t, backup)
	if version := scalarInt(t, backupDB, "PRAGMA user_version"); version != OwnerMigrationSourceVersion {
		t.Errorf("backup schema version = %d, want %d", version, OwnerMigrationSourceVersion)
	}
	if got := scalarInt64(t, backupDB, `SELECT count(*) FROM decisions WHERE decision_id IS NULL`); got != 1 {
		t.Errorf("backup does not hold the legacy Decision record: %d rows with no id", got)
	}
	if !execution.Report.BackupVerified.Verified {
		t.Errorf("backup verification did not pass: %+v", execution.Report.BackupVerified)
	}
	assertPrivateFile(t, backup)
	assertPrivateFile(t, execution.ReportPath)
}

func TestExecuteOwnerMigrationCanonicalizesHistoricalIdentitySchema(t *testing.T) {
	source := seedConversionSource(t)
	rewriteIdentityAsHistoricalV7(t, source)

	preview, err := PreflightOwnerMigration(context.Background(), source, conversionBackupPath(t), migrationFixtureOwner)
	if err != nil {
		t.Fatalf("PreflightOwnerMigration: %v", err)
	}
	if !preview.Ready() {
		t.Fatalf("preflight rejected the historical v7 identity layout: %+v", preview.Blockers)
	}

	execution, err := ExecuteOwnerMigration(context.Background(), source, conversionBackupPath(t), migrationFixtureOwner, 1800000000000)
	if err != nil {
		t.Fatalf("ExecuteOwnerMigration: %v", err)
	}
	if !execution.Report.BackupVerified.Verified {
		t.Fatalf("backup verification failed for historical layout: %+v", execution.Report.BackupVerified)
	}

	converted := openAsIs(t, source)
	freshPath := filepath.Join(t.TempDir(), "fresh.db")
	fresh, err := Open(freshPath)
	if err != nil {
		t.Fatalf("open fresh journal: %v", err)
	}
	defer fresh.Close()
	if got, want := schemaDefinitions(t, converted), schemaDefinitions(t, openAsIs(t, freshPath)); got != want {
		t.Errorf("historical source converted to a non-canonical schema\nconverted:\n%s\nfresh:\n%s", got, want)
	}
}

// rewriteIdentityAsHistoricalV7 recreates a historical v7 identity layout
// whose TEXT primary keys did not spell NOT NULL explicitly. It is a
// fixture-only reproduction of the layout a converter must canonicalize.
func rewriteIdentityAsHistoricalV7(t *testing.T, path string) {
	t.Helper()
	db := openAsIs(t, path)
	if _, err := db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatalf("disable fixture foreign keys: %v", err)
	}
	_, err := db.Exec(`
		BEGIN;
		ALTER TABLE users RENAME TO old_users;
		ALTER TABLE password_credentials RENAME TO old_password_credentials;
		ALTER TABLE security_events RENAME TO old_security_events;
		ALTER TABLE bootstrap_state RENAME TO old_bootstrap_state;

		CREATE TABLE users (
			user_id TEXT PRIMARY KEY, email TEXT NOT NULL, email_key TEXT NOT NULL UNIQUE,
			display_name TEXT NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('pending', 'active', 'deactivated', 'disabled')),
			role TEXT NOT NULL CHECK (role IN ('user', 'admin')), email_verified_at_ms INTEGER,
			created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL
		);
		CREATE TABLE password_credentials (
			user_id TEXT PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
			password_hash TEXT NOT NULL, changed_at_ms INTEGER NOT NULL
		);
		CREATE TABLE security_events (
			event_id TEXT PRIMARY KEY, occurred_at_ms INTEGER NOT NULL,
			actor_user_id TEXT REFERENCES users(user_id) ON DELETE SET NULL,
			subject_user_id TEXT REFERENCES users(user_id) ON DELETE SET NULL,
			event_type TEXT NOT NULL, outcome TEXT NOT NULL, request_id TEXT,
			metadata_json TEXT NOT NULL CHECK (json_valid(metadata_json))
		);
		CREATE TABLE bootstrap_state (
			singleton INTEGER PRIMARY KEY CHECK (singleton = 1), completed_at_ms INTEGER NOT NULL,
			initial_owner_id TEXT REFERENCES users(user_id) ON DELETE SET NULL
		);

		INSERT INTO users SELECT * FROM old_users;
		INSERT INTO password_credentials SELECT * FROM old_password_credentials;
		INSERT INTO security_events SELECT * FROM old_security_events;
		INSERT INTO bootstrap_state SELECT * FROM old_bootstrap_state;
		DROP TABLE old_password_credentials;
		DROP TABLE old_security_events;
		DROP TABLE old_bootstrap_state;
		DROP TABLE old_users;
		CREATE INDEX security_events_time ON security_events (occurred_at_ms, event_id);
		COMMIT;`)
	if err != nil {
		t.Fatalf("rebuild historical identity fixture: %v", err)
	}
}

func TestNormalizeMigrationDDLIgnoresSchemaComments(t *testing.T) {
	plain := normalizeMigrationDDL(`CREATE TABLE sample (id INTEGER, value TEXT)`)
	commented := normalizeMigrationDDL(`CREATE TABLE sample (
		id INTEGER, -- historical annotation
		/* another historical annotation */ value TEXT
	)`)
	if commented != plain {
		t.Fatalf("commented DDL = %q, want %q", commented, plain)
	}
}

func TestExecuteOwnerMigrationWritesAllowlistedRecoveryEvidence(t *testing.T) {
	source := seedConversionSource(t)
	backup := conversionBackupPath(t)
	execution, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1800000000000)
	if err != nil {
		t.Fatalf("ExecuteOwnerMigration: %v", err)
	}
	body, err := os.ReadFile(execution.ReportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	for _, forbidden := range []string{
		"op@example.com", "argon2id", "Nature rune", "Blood rune", "available_gold",
		"password_hash", "Operator", "trade_horizon_minutes",
	} {
		if strings.Contains(string(body), forbidden) {
			t.Errorf("report disclosed %q:\n%s", forbidden, body)
		}
	}
	var report OwnerMigrationReport
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatalf("report is not readable JSON: %v", err)
	}
	if report.Status != OwnerMigrationStatusCommitted || report.FinalizedBy != "converter" || report.FinalizedAtMS == nil {
		t.Errorf("report completion = %+v, want a converter-finalized committed attempt", report)
	}
	if report.SourceVersion != OwnerMigrationSourceVersion || report.TargetVersion != SchemaVersion {
		t.Errorf("report versions = %d -> %d, want %d -> %d",
			report.SourceVersion, report.TargetVersion, OwnerMigrationSourceVersion, SchemaVersion)
	}
	if report.OwnerID != string(migrationFixtureOwner) {
		t.Errorf("report owner = %q, want %q", report.OwnerID, migrationFixtureOwner)
	}
	if report.RecoveredScoreTimes != 2 || report.ScoreTimeEvidence["established_tick_tier_group"] != 2 || report.ScoreTimeEvidence["none"] != 1 {
		t.Errorf("recovered score times = %d, evidence = %v; want two recovered from one tier group",
			report.RecoveredScoreTimes, report.ScoreTimeEvidence)
	}
	if report.NullDeviceProvenance["decisions"] != 4 || report.NullDeviceProvenance["ge_offers"] != 2 {
		t.Errorf("null device provenance = %v, want every imported row counted", report.NullDeviceProvenance)
	}
	if !report.BackupVerified.Verified || report.BackupVerified.IntegrityCheck != "ok" ||
		report.BackupVerified.ForeignKeyCheck != "ok" || report.BackupVerified.SchemaVersion != OwnerMigrationSourceVersion {
		t.Errorf("backup verification = %+v, want a fully verified legacy snapshot", report.BackupVerified)
	}
	if report.TargetIntegrity.IntegrityCheck != "ok" || report.TargetIntegrity.ForeignKeyCheck != "ok" {
		t.Errorf("target integrity = %+v, want ok/ok", report.TargetIntegrity)
	}
	counts := map[string]OwnerMigrationReportCount{}
	for _, count := range report.TableCounts {
		counts[count.Table] = count
	}
	if counts["decisions"].Source != 4 || counts["decisions"].Converted != 4 {
		t.Errorf("Decision accounting = %+v, want 4 -> 4", counts["decisions"])
	}
	if !counts["users"].Unchanged {
		t.Errorf("identity table accounting did not record that it is unchanged: %+v", counts["users"])
	}
}

// TestOwnerMigrationPreflightAndExecutionAgree is the parity contract between
// the two modes: for an unchanged source, the plan a dry run publishes and the
// conversion that actually happens must describe the same work.
func TestOwnerMigrationPreflightAndExecutionAgree(t *testing.T) {
	source := seedConversionSource(t)
	preview, err := PreflightOwnerMigration(context.Background(), source, conversionBackupPath(t), migrationFixtureOwner)
	if err != nil {
		t.Fatalf("PreflightOwnerMigration: %v", err)
	}
	if !preview.Ready() {
		t.Fatalf("preflight blocked an acceptable source: %+v", preview.Blockers)
	}
	execution, err := ExecuteOwnerMigration(context.Background(), source, conversionBackupPath(t), migrationFixtureOwner, 1800000000000)
	if err != nil {
		t.Fatalf("ExecuteOwnerMigration: %v", err)
	}
	for _, table := range ownerMigrationTables {
		planned, converted := preview.Counts[table], execution.Preflight.Counts[table]
		if planned != converted {
			t.Errorf("%s: preflight planned %+v, execution converted %+v", table, planned, converted)
		}
	}
	if len(preview.RunMappings) != len(execution.Report.RunMappings) {
		t.Fatalf("run mappings: preflight %d, execution %d", len(preview.RunMappings), len(execution.Report.RunMappings))
	}
	for i, planned := range preview.RunMappings {
		got := execution.Report.RunMappings[i]
		if planned.OldRunID != got.SourceRunID || planned.CreatedAtMS != got.CreatedAtMS ||
			planned.ScoreTimeEvidence != got.ScoreTimeEvidence {
			t.Errorf("run mapping %d: preflight %+v, execution %+v", i, planned, got)
		}
		if (planned.ScoreGeneratedMS == nil) != (got.ScoreGeneratedMS == nil) {
			t.Errorf("run mapping %d disagreed about a recovered score time", i)
		}
	}
	if preview.RetainedDecisionIDs != execution.Report.RetainedDecisionIDs ||
		len(preview.DecisionMappings) != len(execution.Report.DecisionMappings) {
		t.Errorf("Decision plan: preflight retained=%d fresh=%d, execution retained=%d fresh=%d",
			preview.RetainedDecisionIDs, len(preview.DecisionMappings),
			execution.Report.RetainedDecisionIDs, len(execution.Report.DecisionMappings))
	}
	// The preview's identifiers are previews. Execution must mint its own
	// against the protected source rather than replaying them.
	previewed := map[string]bool{}
	for _, mapping := range preview.DecisionMappings {
		previewed[mapping.NewID] = true
	}
	for _, mapping := range execution.Report.DecisionMappings {
		if previewed[mapping.NewID] {
			t.Errorf("execution reused a dry-run preview identifier %q", mapping.NewID)
		}
	}
}

// TestOwnerMigrationPreflightRefusesWhatTheTargetRefuses is the other half of
// parity: preflight must reject exactly the rows the real owned schema would,
// rather than approving a conversion that then fails against the constraints.
func TestOwnerMigrationPreflightRefusesWhatTheTargetRefuses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		seed   string
		reason string
	}{
		{
			name: "prediction outside its range",
			seed: `INSERT INTO suggestions (run_id,item_id,name,buy_price,sell_price,qty,net_unit,e_profit,
			        p_buy,p_sell,q,horizon_hours) VALUES (1760000000,999,'x',1,2,1,1,1,1.5,0.5,0.5,1)`,
			reason: "p_buy BETWEEN 0 AND 1",
		},
		{
			name:   "negative Offer price",
			seed:   `INSERT INTO ge_offers (uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at) VALUES ('bad',1,'x',1,-1,0,1,'BUYING',1)`,
			reason: "nonnegative constraint",
		},
		{
			name:   "configuration that is not JSON",
			seed:   `INSERT INTO runs (run_id,git_sha,semantics,config_json) VALUES (1770000000,'x',1,'not-json')`,
			reason: "json_valid(config_json)",
		},
		{
			name:   "boolean outside its enumeration",
			seed:   `INSERT INTO ge_offers (uuid,item_id,item_name,is_buy,price,qty_filled,qty_total,state,imported_at) VALUES ('two',1,'x',2,1,0,1,'BUYING',1)`,
			reason: "is_buy IN (0, 1)",
		},
		{
			name:   "override with no Offer parent",
			seed:   `INSERT INTO flip_overrides (uuid,override,updated_at) VALUES ('orphan','not_flip',1)`,
			reason: "missing Offer parent",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := seedConversionSource(t)
			db, err := sql.Open("sqlite", source)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(tc.seed); err != nil {
				t.Fatalf("seed offending row: %v", err)
			}
			db.Close()

			preview, err := PreflightOwnerMigration(context.Background(), source, conversionBackupPath(t), migrationFixtureOwner)
			if err != nil {
				t.Fatalf("PreflightOwnerMigration: %v", err)
			}
			if preview.Ready() {
				t.Fatalf("preflight approved a source the target schema refuses")
			}
			var reported bool
			for _, blocker := range preview.Blockers {
				if strings.Contains(blocker.Reason, tc.reason) {
					reported = true
				}
			}
			if !reported {
				t.Errorf("no blocker mentioned %q; got %+v", tc.reason, preview.Blockers)
			}

			before := snapshotJournalFile(t, source)
			if _, err := ExecuteOwnerMigration(context.Background(), source, conversionBackupPath(t), migrationFixtureOwner, 1); err == nil {
				t.Fatal("execution converted a source preflight refused")
			}
			if after := snapshotJournalFile(t, source); after != before {
				t.Error("a refused conversion changed the source")
			}
		})
	}
}

// TestExecuteOwnerMigrationRollsBackEveryInjectedFailure is the guarantee an
// operator actually depends on: whatever breaks before commit, what is left is
// the complete legacy journal -- never a half-owned one.
func TestExecuteOwnerMigrationRollsBackEveryInjectedFailure(t *testing.T) {
	for _, stage := range []string{
		ownerMigrationFaultTargetCreated,
		ownerMigrationFaultCopying,
		ownerMigrationFaultBeforeReplacement,
		ownerMigrationFaultAfterReplacement,
		ownerMigrationFaultFinalValidation,
		ownerMigrationFaultReportPrepare,
	} {
		t.Run(stage, func(t *testing.T) {
			source := seedConversionSource(t)
			backup := conversionBackupPath(t)
			before := snapshotJournalFile(t, source)
			t.Setenv(OwnerMigrationFaultEnv, stage)

			execution, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1800000000000)
			if err == nil {
				t.Fatal("injected failure did not fail the conversion")
			}
			if after := snapshotJournalFile(t, source); after != before {
				t.Fatalf("failure at %s left a changed source\nbefore:\n%s\nafter:\n%s", stage, before, after)
			}
			if execution == nil {
				t.Fatal("a failure after the backup must still report the attempt")
			}
			report, readErr := readOwnerMigrationReport(execution.ReportPath)
			if readErr != nil {
				t.Fatalf("read rolled-back report: %v", readErr)
			}
			if report.Status != OwnerMigrationStatusRolledBack {
				t.Errorf("report status = %q, want %q", report.Status, OwnerMigrationStatusRolledBack)
			}
			// The backup is a real snapshot of the untouched source, so it
			// stays: a rolled-back attempt loses nothing.
			if _, err := os.Stat(backup); err != nil {
				t.Errorf("rolled-back attempt discarded its backup: %v", err)
			}
		})
	}
}

// TestExecuteOwnerMigrationLeavesTheSourceUnchangedWhenTheBackupFails covers
// both backup failures, which differ in what they leave behind. A creation
// failure removes its own partial artifact, so the paths stay free for a
// retry. A verification failure keeps the artifact -- deleting a copy of an
// operator's journal on the strength of a failed check is not this command's
// call -- and records durable evidence beside it saying it must not be
// restored.
func TestExecuteOwnerMigrationLeavesTheSourceUnchangedWhenTheBackupFails(t *testing.T) {
	for _, tc := range []struct {
		stage        string
		keepsBackup  bool
		writesReport bool
	}{
		{ownerMigrationFaultBackupCreate, false, false},
		{ownerMigrationFaultBackupVerify, true, true},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			source := seedConversionSource(t)
			backup := conversionBackupPath(t)
			before := snapshotJournalFile(t, source)
			t.Setenv(OwnerMigrationFaultEnv, tc.stage)

			_, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1)
			if err == nil {
				t.Fatal("a failed backup did not stop the conversion")
			}
			if !strings.Contains(err.Error(), "unchanged") && !strings.Contains(err.Error(), "unusable") {
				t.Errorf("error does not identify the unusable artifact or the untouched source: %v", err)
			}
			if after := snapshotJournalFile(t, source); after != before {
				t.Error("a failed backup changed the source")
			}

			_, statErr := os.Stat(backup)
			if tc.keepsBackup && statErr != nil {
				t.Errorf("an unverified backup was discarded rather than identified: %v", statErr)
			}
			if !tc.keepsBackup && statErr == nil {
				t.Error("a failed creation left its partial artifact behind")
			}

			report, reportErr := readOwnerMigrationReport(backup + OwnerMigrationReportSuffix)
			if !tc.writesReport {
				if reportErr == nil {
					t.Error("a failed creation wrote a conversion report for an artifact that does not exist")
				}
				return
			}
			if reportErr != nil {
				t.Fatalf("an unverified backup left no durable evidence: %v", reportErr)
			}
			if report.Status != OwnerMigrationStatusRolledBack {
				t.Errorf("report status = %q, want %q", report.Status, OwnerMigrationStatusRolledBack)
			}
			if report.BackupVerified.Verified {
				t.Error("the report claims an unusable backup was verified")
			}
		})
	}
}

// TestExecuteOwnerMigrationNeverOverwritesAnExistingArtifact pins the claim
// that makes the destination checks trustworthy: the artifacts are taken
// exclusively at the moment of writing, not merely looked for beforehand.
// SQLite's VACUUM INTO will happily write over an existing non-empty file, so
// this guarantee is the converter's own, not one it inherits.
func TestExecuteOwnerMigrationNeverOverwritesAnExistingArtifact(t *testing.T) {
	for _, tc := range []struct {
		name string
		path func(string) string
	}{
		{"backup", func(backup string) string { return backup }},
		{"report", func(backup string) string { return backup + OwnerMigrationReportSuffix }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := seedConversionSource(t)
			backup := conversionBackupPath(t)
			existing := tc.path(backup)
			const body = "somebody else's recovery evidence"
			if err := os.WriteFile(existing, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1); err == nil {
				t.Fatal("conversion proceeded over an existing recovery artifact")
			}
			got, err := os.ReadFile(existing)
			if err != nil || string(got) != body {
				t.Errorf("existing artifact was modified: %q (%v)", got, err)
			}
		})
	}
}

// TestExecuteOwnerMigrationReportsACommitItCouldNotFinalize is the asymmetry
// that matters most: a failure after the commit is a reporting gap, and
// describing it as a rollback would tell an operator their converted journal
// is still the legacy one.
func TestExecuteOwnerMigrationReportsACommitItCouldNotFinalize(t *testing.T) {
	source := seedConversionSource(t)
	backup := conversionBackupPath(t)
	t.Setenv(OwnerMigrationFaultEnv, ownerMigrationFaultReportFinalize)

	execution, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1)
	if err == nil {
		t.Fatal("injected finalization failure did not surface")
	}
	if !strings.Contains(err.Error(), "COMMITTED") || !strings.Contains(err.Error(), "--finish-report") {
		t.Errorf("error does not distinguish a committed conversion from a rollback: %v", err)
	}
	if version := scalarInt(t, openAsIs(t, source), "PRAGMA user_version"); version != SchemaVersion {
		t.Fatalf("source schema version = %d, want the committed %d", version, SchemaVersion)
	}
	report, readErr := readOwnerMigrationReport(execution.ReportPath)
	if readErr != nil {
		t.Fatalf("read report: %v", readErr)
	}
	if report.Status != OwnerMigrationStatusPrepared {
		t.Fatalf("report status = %q, want %q -- a committed conversion must never be recorded as rolled back",
			report.Status, OwnerMigrationStatusPrepared)
	}

	os.Unsetenv(OwnerMigrationFaultEnv)
	finished, _, err := FinishOwnerMigrationReport(context.Background(), backup, migrationFixtureOwner, 2)
	if err != nil {
		t.Fatalf("FinishOwnerMigrationReport: %v", err)
	}
	if finished.Status != OwnerMigrationStatusCommitted {
		t.Errorf("recovered status = %q, want %q", finished.Status, OwnerMigrationStatusCommitted)
	}
}

// TestOwnerMigrationMaintenanceAccessExcludesOtherWriters proves the property
// the whole ordering rests on: while the converter holds maintenance access,
// nobody else can change the source between the backup and the conversion it
// describes.
func TestOwnerMigrationMaintenanceAccessExcludesOtherWriters(t *testing.T) {
	source := seedConversionSource(t)
	db, conn, err := openOwnerMigrationMaintenance(context.Background(), source)
	if err != nil {
		t.Fatalf("take maintenance access: %v", err)
	}
	defer db.Close()
	defer conn.Close()

	other, err := sql.Open("sqlite", source+"?_busy_timeout=100")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Exec(`INSERT INTO runs (run_id, git_sha, semantics, config_json) VALUES (1, 'x', 1, '{}')`); err == nil {
		t.Fatal("another connection wrote the source while maintenance access was held")
	}
	if _, err := other.Exec(`SELECT count(*) FROM runs`); err == nil {
		t.Error("another connection read the source while maintenance access was held")
	}
}

func TestExecuteOwnerMigrationRefusesAConcurrentWriter(t *testing.T) {
	source := seedConversionSource(t)
	holder, err := sql.Open("sqlite", source+"?_busy_timeout=100")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holder.SetMaxOpenConns(1)
	conn, err := holder.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "BEGIN EXCLUSIVE"); err != nil {
		t.Fatalf("hold the journal: %v", err)
	}
	defer conn.ExecContext(context.Background(), "ROLLBACK")

	backup := conversionBackupPath(t)
	_, err = ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1)
	if err == nil {
		t.Fatal("conversion proceeded while another writer held the journal")
	}
	if !strings.Contains(err.Error(), "another process is using this journal") {
		t.Errorf("error does not name the contention: %v", err)
	}
	if _, statErr := os.Stat(backup); statErr == nil {
		t.Error("a refused conversion created a recovery artifact")
	}
}

func TestExecuteOwnerMigrationRefusesAnAlreadyConvertedJournal(t *testing.T) {
	source := seedConversionSource(t)
	if _, err := ExecuteOwnerMigration(context.Background(), source, conversionBackupPath(t), migrationFixtureOwner, 1); err != nil {
		t.Fatalf("first conversion: %v", err)
	}
	before := snapshotJournalFile(t, source)
	_, err := ExecuteOwnerMigration(context.Background(), source, conversionBackupPath(t), migrationFixtureOwner, 2)
	if err == nil {
		t.Fatal("a second conversion overwrote a converted journal")
	}
	var blocked *OwnerMigrationBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("second conversion error = %v, want a blocked revalidation", err)
	}
	if after := snapshotJournalFile(t, source); after != before {
		t.Error("a refused rerun changed the converted journal")
	}
}

func TestExecuteOwnerMigrationRefusesAnExistingRecoveryArtifact(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(string) string
	}{
		{"backup", func(backup string) string { return backup }},
		{"report", func(backup string) string { return backup + OwnerMigrationReportSuffix }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := seedConversionSource(t)
			backup := conversionBackupPath(t)
			existing := tc.make(backup)
			if err := os.WriteFile(existing, []byte("previous recovery artifact"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := snapshotJournalFile(t, source)
			if _, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1); err == nil {
				t.Fatal("conversion overwrote an existing recovery artifact")
			}
			body, err := os.ReadFile(existing)
			if err != nil || string(body) != "previous recovery artifact" {
				t.Errorf("existing artifact was modified: %q (%v)", body, err)
			}
			if after := snapshotJournalFile(t, source); after != before {
				t.Error("a refused conversion changed the source")
			}
		})
	}
}

func TestFinishOwnerMigrationReportEstablishesTheOutcomeFromTheSource(t *testing.T) {
	t.Run("committed source finishes as committed", func(t *testing.T) {
		source := seedConversionSource(t)
		backup := conversionBackupPath(t)
		execution, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1)
		if err != nil {
			t.Fatalf("ExecuteOwnerMigration: %v", err)
		}
		// Re-open the attempt in the state an interrupted finalize leaves:
		// the source converted, the report still prepared.
		prepared := execution.Report
		prepared.Status = OwnerMigrationStatusPrepared
		prepared.StatusDetail = "conversion validated and ready to commit"
		prepared.FinalizedBy = ""
		prepared.FinalizedAtMS = nil
		if err := rewriteOwnerMigrationReport(execution.ReportPath, prepared); err != nil {
			t.Fatal(err)
		}

		report, _, err := FinishOwnerMigrationReport(context.Background(), backup, migrationFixtureOwner, 2)
		if err != nil {
			t.Fatalf("FinishOwnerMigrationReport: %v", err)
		}
		if report.Status != OwnerMigrationStatusCommitted || report.FinalizedBy != "recovery" {
			t.Errorf("recovered report = %+v, want a recovery-finalized committed attempt", report)
		}
	})

	t.Run("legacy source finishes as rolled back", func(t *testing.T) {
		source := seedConversionSource(t)
		backup := conversionBackupPath(t)
		t.Setenv(OwnerMigrationFaultEnv, ownerMigrationFaultFinalValidation)
		execution, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1)
		if err == nil {
			t.Fatal("injected failure did not fail the conversion")
		}
		os.Unsetenv(OwnerMigrationFaultEnv)
		stale := execution.Report
		stale.Status = OwnerMigrationStatusPrepared
		stale.FinalizedBy = ""
		stale.FinalizedAtMS = nil
		if err := rewriteOwnerMigrationReport(execution.ReportPath, stale); err != nil {
			t.Fatal(err)
		}
		report, _, err := FinishOwnerMigrationReport(context.Background(), backup, "", 2)
		if err != nil {
			t.Fatalf("FinishOwnerMigrationReport: %v", err)
		}
		if report.Status != OwnerMigrationStatusRolledBack {
			t.Errorf("status = %q, want %q", report.Status, OwnerMigrationStatusRolledBack)
		}
	})

	t.Run("recovery re-verifies the backup it names", func(t *testing.T) {
		source := seedConversionSource(t)
		backup := conversionBackupPath(t)
		execution, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1)
		if err != nil {
			t.Fatalf("ExecuteOwnerMigration: %v", err)
		}
		prepared := execution.Report
		prepared.Status = OwnerMigrationStatusPrepared
		prepared.FinalizedBy = ""
		prepared.FinalizedAtMS = nil
		if err := rewriteOwnerMigrationReport(execution.ReportPath, prepared); err != nil {
			t.Fatal(err)
		}
		// The operator's restore path is gone. The outcome is still knowable
		// from the source, but the diagnosis has to say the backup is not.
		if err := os.Remove(backup); err != nil {
			t.Fatal(err)
		}

		report, _, err := FinishOwnerMigrationReport(context.Background(), backup, migrationFixtureOwner, 2)
		if err != nil {
			t.Fatalf("recovery failed because the backup was gone: %v", err)
		}
		if report.Status != OwnerMigrationStatusCommitted {
			t.Errorf("status = %q, want the outcome the source establishes (%q)", report.Status, OwnerMigrationStatusCommitted)
		}
		if report.BackupVerified.Verified {
			t.Error("recovery reported a missing backup as verified")
		}
		if !strings.Contains(FormatOwnerMigrationReportStatus(report, execution.ReportPath), "WARNING") {
			t.Error("recovery did not warn that the journal has no verified restore path")
		}
	})

	t.Run("a finished report is never re-decided", func(t *testing.T) {
		source := seedConversionSource(t)
		backup := conversionBackupPath(t)
		if _, err := ExecuteOwnerMigration(context.Background(), source, backup, migrationFixtureOwner, 1); err != nil {
			t.Fatalf("ExecuteOwnerMigration: %v", err)
		}
		report, _, err := FinishOwnerMigrationReport(context.Background(), backup, migrationFixtureOwner, 2)
		if err == nil {
			t.Fatal("a committed report was finished again")
		}
		if report == nil || report.Status != OwnerMigrationStatusCommitted {
			t.Errorf("refusal did not report the existing status: %+v", report)
		}
	})
}

// -- small test helpers -------------------------------------------------------

func openAsIs(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func scalarInt(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var out int
	if err := db.QueryRow(query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func scalarInt64(t *testing.T, db *sql.DB, query string, args ...any) int64 {
	t.Helper()
	var out int64
	if err := db.QueryRow(query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func scalarFloat(t *testing.T, db *sql.DB, query string, args ...any) float64 {
	t.Helper()
	var out float64
	if err := db.QueryRow(query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

// schemaDefinitions renders every schema object through the converter's own
// normalizer, so quoting and formatting differences do not hide a real one.
func schemaDefinitions(t *testing.T, db *sql.DB) string {
	t.Helper()
	definitions, err := migrationSchemaDefinitions(context.Background(), db)
	if err != nil {
		t.Fatalf("inspect schema: %v", err)
	}
	keys := make([]string, 0, len(definitions))
	for key := range definitions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, key := range keys {
		fmt.Fprintf(&b, "%s\n  %s\n", key, definitions[key])
	}
	return b.String()
}

func assertPrivateFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Errorf("%s is readable beyond its owner (mode %v)", path, info.Mode().Perm())
	}
}
