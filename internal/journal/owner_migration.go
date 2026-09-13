package journal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// OwnerMigrationSourceVersion is the only proof-of-concept journal shape the
// ownership converter accepts. Versions 1..6 lack the Account identity
// foundation; version 7 is the version-6 personal record plus that foundation.
const OwnerMigrationSourceVersion = 7

// OwnerMigrationReportSuffix is appended to the backup path. The report is
// external recovery evidence and never becomes another journal table.
const OwnerMigrationReportSuffix = ".conversion-report.json"

var ownerMigrationTables = []string{
	"users", "password_credentials", "security_events", "bootstrap_state",
	"plugin_devices", "runs", "suggestions", "decisions", "ge_offers",
	"ge_offer_observations", "flip_overrides", "notified_fills",
}

var ownerMigrationSourceColumns = map[string][]string{
	"runs":                  {"run_id", "git_sha", "semantics", "config_json"},
	"suggestions":           {"run_id", "item_id", "name", "buy_price", "sell_price", "qty", "net_unit", "e_profit", "p_buy", "p_sell", "p_buy_lcb", "p_sell_lcb", "ess_buy", "ess_sell", "q", "horizon_hours", "sell_window_hours", "expected_hold_h", "expected_buy_wait_h"},
	"decisions":             {"decided_at", "run_id", "item_id", "action", "buy", "sell", "qty", "net_unit", "offer_uuid", "decision_id"},
	"ge_offers":             {"uuid", "item_id", "item_name", "is_buy", "price", "qty_filled", "qty_total", "slot", "state", "completed_at_ms", "posted_at_ms", "imported_at", "spent"},
	"flip_overrides":        {"uuid", "override", "updated_at"},
	"notified_fills":        {"uuid", "notified_at"},
	"ge_offer_observations": {"event_id", "offer_uuid", "offer_seq", "observed_at_ms", "qty_filled", "spent", "state", "kind", "imported_at"},
	"users":                 {"user_id", "email", "email_key", "display_name", "status", "role", "email_verified_at_ms", "created_at_ms", "updated_at_ms"},
	"password_credentials":  {"user_id", "password_hash", "changed_at_ms"},
	"security_events":       {"event_id", "occurred_at_ms", "actor_user_id", "subject_user_id", "event_type", "outcome", "request_id", "metadata_json"},
	"bootstrap_state":       {"singleton", "completed_at_ms", "initial_owner_id"},
}

// These fragments pin the structural part of the supported v7 adapter that
// PRAGMA table_info cannot express: checks, foreign keys, compound keys and
// WITHOUT ROWID. Whitespace and identifier quoting are ignored, but a
// semantically different hand-built schema is not guessed into support.
var ownerMigrationSourceDDLFragments = map[string][]string{
	"runs": {
		"run_id integer primary key", "git_sha text not null", "semantics integer not null", "config_json text not null",
	},
	"suggestions": {
		"primary key (run_id, item_id)", "references runs(run_id)", "without rowid",
	},
	"decisions": {
		"references runs(run_id)", "check (action in ('accept', 'skip'))",
	},
	"ge_offers": {
		"uuid text primary key", "without rowid",
	},
	"ge_offer_observations": {
		"event_id text primary key", "references ge_offers(uuid)", "unique (offer_uuid, offer_seq)",
		"check (offer_seq >= 0)", "check (observed_at_ms >= 0)", "check (qty_filled >= 0)",
		"check (kind in ('posted', 'fill_change', 'snapshot', 'terminal'))", "without rowid",
	},
	"flip_overrides": {
		"uuid text primary key", "check (override in ('not_flip', 'force_flip'))", "without rowid",
	},
	"notified_fills": {
		"uuid text primary key", "without rowid",
	},
	"users": {
		"user_id text not null primary key", "email_key text not null unique",
		"check (status in ('pending', 'active', 'deactivated', 'disabled'))",
		"check (role in ('user', 'admin'))",
	},
	"password_credentials": {
		"user_id text not null primary key references users(user_id) on delete cascade",
	},
	"security_events": {
		"actor_user_id text references users(user_id) on delete set null",
		"subject_user_id text references users(user_id) on delete set null",
		"check (json_valid(metadata_json))",
	},
	"bootstrap_state": {
		"singleton integer primary key check (singleton = 1)",
		"initial_owner_id text references users(user_id) on delete set null",
	},
}

// OwnerMigrationPreflight describes a conversion without changing any file.
// Blockers are safe diagnostics: keys may identify records, but personal
// values and credentials never appear in them.
type OwnerMigrationPreflight struct {
	JournalPath          string
	BackupPath           string
	ReportPath           string
	SourceVersion        int
	TargetVersion        int
	Account              *User
	Counts               map[string]OwnerMigrationCount
	RunMappings          []OwnerMigrationRunMapping
	DecisionMappings     []OwnerMigrationDecisionMapping
	RetainedDecisionIDs  int64
	IntegrityOK          bool
	ForeignKeysOK        bool
	TargetConstraintsOK  bool
	SourceBytes          uint64
	RequiredFreeBytes    uint64
	BackupRequiredBytes  uint64
	SourceWorkBytes      uint64
	SourceAvailableBytes uint64
	AvailableBytes       uint64
	Blockers             []OwnerMigrationBlocker
}

type OwnerMigrationCount struct {
	Source int64
	Target int64
}

type OwnerMigrationRunMapping struct {
	OldRunID          int64
	NewRunID          int64
	CreatedAtMS       int64
	ScoreGeneratedMS  *int64
	ScoreTimeEvidence string
}

type OwnerMigrationDecisionMapping struct {
	SourceRowID int64
	OldID       string
	NewID       string
	Reason      string
}

type OwnerMigrationBlocker struct {
	Table  string
	Key    string
	Reason string
}

func (p *OwnerMigrationPreflight) Ready() bool { return len(p.Blockers) == 0 }

// PreflightOwnerMigration reads a supported journal through one read-only
// SQLite snapshot. It never calls Open, never enables WAL, and never creates a
// backup, report, journal, or sidecar file.
func PreflightOwnerMigration(ctx context.Context, journalPath, backupPath string, userID auth.UserID) (*OwnerMigrationPreflight, error) {
	journalAbs, err := filepath.Abs(journalPath)
	if err != nil {
		return nil, fmt.Errorf("owner migration: resolve journal path: %w", err)
	}
	backupAbs, err := filepath.Abs(backupPath)
	if err != nil {
		return nil, fmt.Errorf("owner migration: resolve backup path: %w", err)
	}
	p := &OwnerMigrationPreflight{
		JournalPath:   journalAbs,
		BackupPath:    backupAbs,
		ReportPath:    backupAbs + OwnerMigrationReportSuffix,
		TargetVersion: SchemaVersion,
		Counts:        make(map[string]OwnerMigrationCount, len(ownerMigrationTables)),
	}

	if err := inspectOwnerMigrationDestinations(p); err != nil {
		return nil, err
	}

	info, err := os.Stat(journalAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("owner migration: source journal does not exist: %s", journalAbs)
		}
		return nil, fmt.Errorf("owner migration: inspect source journal: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("owner migration: source journal is not a regular file: %s", journalAbs)
	}
	p.SourceBytes = uint64(info.Size())
	if wal, err := os.Stat(journalAbs + "-wal"); err == nil && wal.Mode().IsRegular() {
		if wal.Size() > 0 {
			return nil, fmt.Errorf("owner migration: source has an uncheckpointed WAL; stop every writer and checkpoint the isolated journal before rerunning --dry-run (no files were changed)")
		}
		p.SourceBytes = saturatingAdd(p.SourceBytes, uint64(wal.Size()))
	}
	p.BackupRequiredBytes = saturatingAdd(p.SourceBytes, 1<<20)
	p.SourceWorkBytes = saturatingMultiply(p.SourceBytes, 2)
	p.RequiredFreeBytes = saturatingAdd(p.BackupRequiredBytes, p.SourceWorkBytes)

	db, err := sql.Open("sqlite", readOnlySQLiteDSN(journalAbs))
	if err != nil {
		return nil, fmt.Errorf("owner migration: open source read-only: %w", err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("owner migration: connect to source read-only: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return nil, fmt.Errorf("owner migration: begin source snapshot: %w", err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()

	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&p.SourceVersion); err != nil {
		return nil, fmt.Errorf("owner migration: read source schema version: %w", err)
	}
	if p.SourceVersion != OwnerMigrationSourceVersion {
		reason := fmt.Sprintf("unsupported source schema version %d; this command accepts version %d only", p.SourceVersion, OwnerMigrationSourceVersion)
		if p.SourceVersion == SchemaVersion {
			reason = fmt.Sprintf("schema version %d is already Account-owned; no ownership conversion is needed", p.SourceVersion)
		} else if p.SourceVersion > SchemaVersion {
			reason = fmt.Sprintf("source schema version %d is newer than this binary supports (version %d); upgrade the binary", p.SourceVersion, SchemaVersion)
		}
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: "user_version", Reason: reason})
		return p, nil
	}
	if err := inspectOwnerMigrationSourceShape(ctx, conn, p); err != nil {
		return nil, err
	}
	if len(p.Blockers) > 0 {
		if err := inspectOwnerMigrationStorage(p); err != nil {
			return nil, err
		}
		return p, nil
	}

	account, err := lookupMigrationAccount(ctx, conn, userID)
	if err != nil {
		return nil, err
	}
	if account == nil {
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{
			Table: "users", Key: string(userID),
			Reason: "selected Account does not exist; run `flip accounts list` and pass an existing id",
		})
	} else {
		p.Account = account
	}

	if err := inspectIntegrity(ctx, conn, p); err != nil {
		return nil, err
	}
	if err := countMigrationRows(ctx, conn, p); err != nil {
		return nil, err
	}
	if err := inspectBlockingRows(ctx, conn, p); err != nil {
		return nil, err
	}
	if err := planRunMappings(ctx, conn, p); err != nil {
		return nil, err
	}
	if err := planDecisionMappings(ctx, conn, p); err != nil {
		return nil, err
	}
	if err := validateOwnerMigrationTarget(ctx, conn, p); err != nil {
		return nil, err
	}
	if err := inspectOwnerMigrationStorage(p); err != nil {
		return nil, err
	}
	return p, nil
}

type migrationSourceRow struct {
	key    string
	values []any
}

// validateOwnerMigrationTarget creates the exact current target schema in
// memory and inserts every planned record through it. The DDL is the same
// identitySchema/ownedSchema used by Open, so a target CHECK, UNIQUE, NOT
// NULL, or composite foreign key cannot drift away from preflight.
func validateOwnerMigrationTarget(ctx context.Context, source *sql.Conn, p *OwnerMigrationPreflight) error {
	if p.Account == nil {
		return nil
	}
	target, err := sql.Open("sqlite", ":memory:?_foreign_keys=on")
	if err != nil {
		return fmt.Errorf("owner migration: create target validator: %w", err)
	}
	defer target.Close()
	target.SetMaxOpenConns(1)
	if _, err := target.ExecContext(ctx, identitySchema); err != nil {
		return fmt.Errorf("owner migration: create target identity schema: %w", err)
	}
	if _, err := target.ExecContext(ctx, ownedSchema); err != nil {
		return fmt.Errorf("owner migration: create target owned schema: %w", err)
	}

	identityTables := []string{"users", "password_credentials", "security_events", "bootstrap_state"}
	for _, table := range identityTables {
		rows, err := loadMigrationRows(ctx, source, table, ownerMigrationSourceColumns[table], "")
		if err != nil {
			return err
		}
		for _, row := range rows {
			insertTargetRow(ctx, target, p, table, row.key, ownerMigrationSourceColumns[table], row.values)
		}
	}

	runMap := make(map[int64]OwnerMigrationRunMapping, len(p.RunMappings))
	for _, mapping := range p.RunMappings {
		runMap[mapping.OldRunID] = mapping
	}
	decisionMap := make(map[int64]string, len(p.DecisionMappings))
	for _, mapping := range p.DecisionMappings {
		decisionMap[mapping.SourceRowID] = mapping.NewID
	}
	owner := string(p.Account.UserID)

	runs, err := loadMigrationRows(ctx, source, "runs", ownerMigrationSourceColumns["runs"], "")
	if err != nil {
		return err
	}
	for _, row := range runs {
		old, ok := int64Value(row.values[0])
		if !ok {
			addTargetBlocker(p, "runs", row.key, "run_id is not an integer")
			continue
		}
		mapping, ok := runMap[old]
		if !ok {
			continue
		}
		insertTargetRow(ctx, target, p, "runs", row.key,
			[]string{"run_id", "user_id", "created_at_ms", "score_generated_at_ms", "source", "git_sha", "semantics", "config_json", "request_key", "request_hash", "response_json", "preferences_version"},
			[]any{mapping.NewRunID, owner, mapping.CreatedAtMS, mapping.ScoreGeneratedMS, SourceImport, row.values[1], row.values[2], row.values[3], nil, nil, nil, nil})
	}

	suggestions, err := loadMigrationRows(ctx, source, "suggestions", ownerMigrationSourceColumns["suggestions"], "")
	if err != nil {
		return err
	}
	for _, row := range suggestions {
		old, _ := int64Value(row.values[0])
		mapping, ok := runMap[old]
		if !ok {
			continue
		}
		values := append([]any{owner, mapping.NewRunID}, row.values[1:]...)
		columns := append([]string{"user_id", "run_id"}, ownerMigrationSourceColumns["suggestions"][1:]...)
		insertTargetRow(ctx, target, p, "suggestions", row.key, columns, values)
	}

	offers, err := loadMigrationRows(ctx, source, "ge_offers", ownerMigrationSourceColumns["ge_offers"], "")
	if err != nil {
		return err
	}
	for _, row := range offers {
		imported, ok := secondToMillisecond(p, "ge_offers", row.key, "imported_at", row.values[11])
		if !ok {
			continue
		}
		insertTargetRow(ctx, target, p, "ge_offers", row.key,
			[]string{"user_id", "uuid", "device_id", "item_id", "item_name", "is_buy", "price", "qty_filled", "qty_total", "slot", "state", "completed_at_ms", "posted_at_ms", "imported_at_ms", "spent"},
			[]any{owner, row.values[0], nil, row.values[1], row.values[2], row.values[3], row.values[4], row.values[5], row.values[6], row.values[7], row.values[8], row.values[9], row.values[10], imported, row.values[12]})
	}

	observations, err := loadMigrationRows(ctx, source, "ge_offer_observations", ownerMigrationSourceColumns["ge_offer_observations"], "")
	if err != nil {
		return err
	}
	for _, row := range observations {
		imported, ok := secondToMillisecond(p, "ge_offer_observations", row.key, "imported_at", row.values[8])
		if !ok {
			continue
		}
		insertTargetRow(ctx, target, p, "ge_offer_observations", row.key,
			[]string{"user_id", "event_id", "device_id", "offer_uuid", "offer_seq", "observed_at_ms", "qty_filled", "spent", "state", "kind", "imported_at_ms"},
			[]any{owner, row.values[0], nil, row.values[1], row.values[2], row.values[3], row.values[4], row.values[5], row.values[6], row.values[7], imported})
	}

	decisions, err := loadMigrationRows(ctx, source, "decisions", ownerMigrationSourceColumns["decisions"], "rowid")
	if err != nil {
		return err
	}
	for _, row := range decisions {
		rowID, _ := int64Value(row.values[0])
		oldRun, _ := int64Value(row.values[2])
		mapping, ok := runMap[oldRun]
		if !ok {
			continue
		}
		decisionID, _ := row.values[10].(string)
		if replacement, ok := decisionMap[rowID]; ok {
			decisionID = replacement
		}
		insertTargetRow(ctx, target, p, "decisions", row.key,
			[]string{"user_id", "device_id", "decided_at_ms", "run_id", "item_id", "action", "buy", "sell", "qty", "net_unit", "offer_uuid", "decision_id"},
			[]any{owner, nil, row.values[1], mapping.NewRunID, row.values[3], row.values[4], row.values[5], row.values[6], row.values[7], row.values[8], row.values[9], decisionID})
	}

	overrides, err := loadMigrationRows(ctx, source, "flip_overrides", ownerMigrationSourceColumns["flip_overrides"], "")
	if err != nil {
		return err
	}
	for _, row := range overrides {
		updated, ok := secondToMillisecond(p, "flip_overrides", row.key, "updated_at", row.values[2])
		if !ok {
			continue
		}
		insertTargetRow(ctx, target, p, "flip_overrides", row.key,
			[]string{"user_id", "uuid", "override", "updated_at_ms"},
			[]any{owner, row.values[0], row.values[1], updated})
	}

	notifications, err := loadMigrationRows(ctx, source, "notified_fills", ownerMigrationSourceColumns["notified_fills"], "")
	if err != nil {
		return err
	}
	for _, row := range notifications {
		notified, ok := secondToMillisecond(p, "notified_fills", row.key, "notified_at", row.values[1])
		if !ok {
			continue
		}
		insertTargetRow(ctx, target, p, "notified_fills", row.key,
			[]string{"user_id", "uuid", "notified_at_ms"},
			[]any{owner, row.values[0], notified})
	}
	p.TargetConstraintsOK = !hasTargetConstraintBlocker(p)
	return nil
}

func loadMigrationRows(ctx context.Context, conn *sql.Conn, table string, columns []string, prefix string) ([]migrationSourceRow, error) {
	selected := make([]string, 0, len(columns)+1)
	if prefix != "" {
		selected = append(selected, prefix)
	}
	for _, column := range columns {
		selected = append(selected, `"`+column+`"`)
	}
	rows, err := conn.QueryContext(ctx, `SELECT `+strings.Join(selected, ",")+` FROM "`+table+`"`)
	if err != nil {
		return nil, fmt.Errorf("owner migration: read %s for target validation: %w", table, err)
	}
	defer rows.Close()
	var out []migrationSourceRow
	for rows.Next() {
		values := make([]any, len(selected))
		dest := make([]any, len(selected))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("owner migration: scan %s for target validation: %w", table, err)
		}
		keyValues := values
		if prefix != "" {
			keyValues = values[1:]
		}
		out = append(out, migrationSourceRow{key: migrationRowKey(table, values, keyValues), values: values})
	}
	return out, rows.Err()
}

func migrationRowKey(table string, all, values []any) string {
	switch table {
	case "users", "password_credentials":
		return fmt.Sprint(values[0])
	case "security_events":
		return fmt.Sprint(values[0])
	case "bootstrap_state":
		return fmt.Sprintf("singleton=%v", values[0])
	case "runs":
		return fmt.Sprintf("run_id=%v", values[0])
	case "suggestions":
		return fmt.Sprintf("(run_id=%v,item_id=%v)", values[0], values[1])
	case "decisions":
		return fmt.Sprintf("rowid=%v", all[0])
	case "ge_offers", "flip_overrides", "notified_fills":
		return fmt.Sprint(values[0])
	case "ge_offer_observations":
		return fmt.Sprint(values[0])
	default:
		return "row"
	}
}

func insertTargetRow(ctx context.Context, target *sql.DB, p *OwnerMigrationPreflight, table, key string, columns []string, values []any) {
	quoted := make([]string, len(columns))
	marks := make([]string, len(columns))
	for i, column := range columns {
		quoted[i] = `"` + column + `"`
		marks[i] = "?"
	}
	_, err := target.ExecContext(ctx, `INSERT INTO "`+table+`" (`+strings.Join(quoted, ",")+`) VALUES (`+strings.Join(marks, ",")+`)`, values...)
	if err != nil {
		addTargetBlocker(p, table, key, targetConstraintReason(err))
	}
}

func targetConstraintReason(err error) string {
	message := err.Error()
	for _, marker := range []string{"CHECK constraint failed:", "NOT NULL constraint failed:", "UNIQUE constraint failed:", "FOREIGN KEY constraint failed"} {
		if at := strings.Index(message, marker); at >= 0 {
			detail := message[at:]
			if len(detail) > 180 {
				detail = detail[:180]
			}
			return "does not satisfy actual target schema: " + detail
		}
	}
	return "does not satisfy actual target schema constraints"
}

func addTargetBlocker(p *OwnerMigrationPreflight, table, key, reason string) {
	p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: table, Key: key, Reason: reason})
}

func hasTargetConstraintBlocker(p *OwnerMigrationPreflight) bool {
	for _, blocker := range p.Blockers {
		if strings.Contains(blocker.Reason, "target") {
			return true
		}
	}
	return false
}

func secondToMillisecond(p *OwnerMigrationPreflight, table, key, column string, value any) (int64, bool) {
	seconds, ok := int64Value(value)
	if !ok {
		addTargetBlocker(p, table, key, column+" is not an integer")
		return 0, false
	}
	if seconds < 0 || seconds > math.MaxInt64/1000 {
		addTargetBlocker(p, table, key, column+" cannot be converted from seconds to milliseconds without violating the target timestamp constraint")
		return 0, false
	}
	return seconds * 1000, true
}

func int64Value(value any) (int64, bool) {
	switch value := value.(type) {
	case int64:
		return value, true
	case int:
		return int64(value), true
	default:
		return 0, false
	}
}

func inspectOwnerMigrationSourceShape(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	rows, err := conn.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return fmt.Errorf("owner migration: inspect source table set: %w", err)
	}
	var actual []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return fmt.Errorf("owner migration: scan source table set: %w", err)
		}
		actual = append(actual, name)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	expected := make([]string, 0, len(ownerMigrationSourceColumns))
	for table := range ownerMigrationSourceColumns {
		expected = append(expected, table)
	}
	sort.Strings(expected)
	if strings.Join(actual, "\x00") != strings.Join(expected, "\x00") {
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: "tables", Reason: "unsupported table set for version 7; use the exact version-6 personal schema plus the Account identity foundation"})
		return nil
	}
	for _, table := range expected {
		columnRows, err := conn.QueryContext(ctx, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, table)
		if err != nil {
			return fmt.Errorf("owner migration: inspect %s columns: %w", table, err)
		}
		var actualColumns []string
		for columnRows.Next() {
			var name string
			if err := columnRows.Scan(&name); err != nil {
				columnRows.Close()
				return fmt.Errorf("owner migration: scan %s columns: %w", table, err)
			}
			actualColumns = append(actualColumns, name)
		}
		if err := columnRows.Close(); err != nil {
			return err
		}
		if strings.Join(actualColumns, "\x00") != strings.Join(ownerMigrationSourceColumns[table], "\x00") {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: table, Reason: "unsupported column shape for version 7"})
			continue
		}
		var ddl string
		if err := conn.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&ddl); err != nil {
			return fmt.Errorf("owner migration: read %s definition: %w", table, err)
		}
		normalized := normalizeMigrationDDL(ddl)
		for _, fragment := range ownerMigrationSourceDDLFragments[table] {
			if !strings.Contains(normalized, normalizeMigrationDDL(fragment)) {
				p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: table, Reason: "unsupported keys or constraints for version 7"})
				break
			}
		}
	}
	for index, fragment := range map[string]string{
		"ge_offer_observations_offer_time": "on ge_offer_observations (offer_uuid, observed_at_ms, offer_seq)",
		"security_events_time":             "on security_events (occurred_at_ms, event_id)",
	} {
		var ddl string
		if err := conn.QueryRowContext(ctx, `SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='index' AND name=?`, index).Scan(&ddl); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: index, Reason: "required version-7 index is missing"})
				continue
			}
			return fmt.Errorf("owner migration: read %s definition: %w", index, err)
		}
		if !strings.Contains(normalizeMigrationDDL(ddl), normalizeMigrationDDL(fragment)) {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: index, Reason: "required version-7 index has an unsupported shape"})
		}
	}
	return nil
}

func normalizeMigrationDDL(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '"' || r == '`' || r == '[' || r == ']' {
			return -1
		}
		return unicode.ToLower(r)
	}, value)
}

func readOnlySQLiteDSN(path string) string {
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	q.Set("mode", "ro")
	// immutable suppresses SQLite's locking and shared-memory machinery. A
	// dry-run must not create or touch -wal/-shm sidecars merely by reading a
	// quiescent isolated fixture. Preflight rejects a nonempty WAL before this
	// point, because immutable databases deliberately ignore WAL content.
	q.Set("immutable", "1")
	q.Set("_pragma", "query_only(1)")
	q.Set("_busy_timeout", "5000")
	u.RawQuery = q.Encode()
	return u.String()
}

func lookupMigrationAccount(ctx context.Context, conn *sql.Conn, id auth.UserID) (*User, error) {
	var out User
	var rawID, status, role string
	err := conn.QueryRowContext(ctx,
		`SELECT user_id, email, display_name, status, role FROM users WHERE user_id = ?`, string(id),
	).Scan(&rawID, &out.Email, &out.DisplayName, &status, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("owner migration: read selected Account: %w", err)
	}
	out.UserID = auth.UserID(rawID)
	out.Status = auth.Status(status)
	out.Role = auth.Role(role)
	return &out, nil
}

func inspectIntegrity(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	var result string
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("owner migration: run source integrity_check: %w", err)
	}
	p.IntegrityOK = result == "ok"
	if !p.IntegrityOK {
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "database", Key: "integrity_check", Reason: "SQLite integrity check failed; restore or repair a copy before conversion"})
	}
	rows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("owner migration: run source foreign_key_check: %w", err)
	}
	defer rows.Close()
	p.ForeignKeysOK = true
	for rows.Next() {
		var table string
		var rowID sql.NullInt64
		var parent string
		var fkID int64
		if err := rows.Scan(&table, &rowID, &parent, &fkID); err != nil {
			return fmt.Errorf("owner migration: scan foreign_key_check: %w", err)
		}
		p.ForeignKeysOK = false
		key := "row"
		if rowID.Valid {
			key = fmt.Sprint(rowID.Int64)
		}
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: table, Key: key, Reason: "source foreign key has no parent"})
	}
	return rows.Err()
}

func countMigrationRows(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	for _, table := range ownerMigrationTables {
		if table == "plugin_devices" {
			p.Counts[table] = OwnerMigrationCount{}
			continue
		}
		var n int64
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil {
			return fmt.Errorf("owner migration: inventory %s: %w", table, err)
		}
		p.Counts[table] = OwnerMigrationCount{Source: n, Target: n}
	}
	return nil
}

func inspectBlockingRows(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	checks := []struct {
		query  string
		table  string
		reason string
		key    func([]any) string
	}{
		{
			query: `SELECT s.run_id, s.item_id FROM suggestions s LEFT JOIN runs r ON r.run_id=s.run_id WHERE r.run_id IS NULL ORDER BY s.run_id,s.item_id`,
			table: "suggestions", reason: "missing run parent",
			key: func(v []any) string { return fmt.Sprintf("(run_id=%d,item_id=%d)", v[0], v[1]) },
		},
		{
			query: `SELECT d.rowid FROM decisions d LEFT JOIN runs r ON r.run_id=d.run_id WHERE r.run_id IS NULL ORDER BY d.rowid`,
			table: "decisions", reason: "missing run parent",
			key: func(v []any) string { return fmt.Sprintf("rowid=%d", v[0]) },
		},
		{
			query: `SELECT d.rowid FROM decisions d LEFT JOIN ge_offers o ON o.uuid=d.offer_uuid WHERE d.offer_uuid IS NOT NULL AND o.uuid IS NULL ORDER BY d.rowid`,
			table: "decisions", reason: "Decision-to-Offer link has no Offer parent",
			key: func(v []any) string { return fmt.Sprintf("rowid=%d", v[0]) },
		},
		{
			query: `SELECT x.event_id FROM ge_offer_observations x LEFT JOIN ge_offers o ON o.uuid=x.offer_uuid WHERE o.uuid IS NULL ORDER BY x.event_id`,
			table: "ge_offer_observations", reason: "missing Offer parent",
			key: func(v []any) string { return fmt.Sprint(v[0]) },
		},
		{
			query: `SELECT x.uuid FROM flip_overrides x LEFT JOIN ge_offers o ON o.uuid=x.uuid WHERE o.uuid IS NULL ORDER BY x.uuid`,
			table: "flip_overrides", reason: "missing Offer parent",
			key: func(v []any) string { return fmt.Sprint(v[0]) },
		},
		{
			query: `SELECT x.uuid FROM notified_fills x LEFT JOIN ge_offers o ON o.uuid=x.uuid WHERE o.uuid IS NULL ORDER BY x.uuid`,
			table: "notified_fills", reason: "missing Offer parent",
			key: func(v []any) string { return fmt.Sprint(v[0]) },
		},
	}
	for _, check := range checks {
		rows, err := conn.QueryContext(ctx, check.query)
		if err != nil {
			return fmt.Errorf("owner migration: inspect %s relationships: %w", check.table, err)
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			return err
		}
		for rows.Next() {
			values := make([]any, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if err := rows.Scan(dest...); err != nil {
				rows.Close()
				return fmt.Errorf("owner migration: scan %s relationship: %w", check.table, err)
			}
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: check.table, Key: check.key(values), Reason: check.reason})
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}

	rows, err := conn.QueryContext(ctx, `SELECT uuid FROM ge_offers WHERE price < 0 ORDER BY uuid`)
	if err != nil {
		return fmt.Errorf("owner migration: inspect Offer target constraints: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "ge_offers", Key: id, Reason: "price violates target nonnegative constraint"})
	}
	return rows.Close()
}

func planRunMappings(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	rows, err := conn.QueryContext(ctx, "SELECT run_id, config_json FROM runs ORDER BY run_id")
	if err != nil {
		return fmt.Errorf("owner migration: plan run identities: %w", err)
	}
	defer rows.Close()
	var next int64 = 1
	type evidenceGroup struct {
		tiers     []int
		positions map[int]int
	}
	groups := map[string]*evidenceGroup{}
	for rows.Next() {
		var old int64
		var configJSON string
		if err := rows.Scan(&old, &configJSON); err != nil {
			return fmt.Errorf("owner migration: scan run identity: %w", err)
		}
		if old < 0 || old > math.MaxInt64/1000 {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "runs", Key: fmt.Sprint(old), Reason: "run_id cannot be converted to created_at_ms without overflow"})
			continue
		}
		mappingIndex := len(p.RunMappings)
		p.RunMappings = append(p.RunMappings, OwnerMigrationRunMapping{
			OldRunID: old, NewRunID: next, CreatedAtMS: old * 1000,
			ScoreTimeEvidence: "none",
		})
		if tiers, tierIndex, signature, ok := parseRunTierEvidence(configJSON); ok {
			base := old - int64(tierIndex)
			key := fmt.Sprintf("%d:%s", base, signature)
			group := groups[key]
			if group == nil {
				group = &evidenceGroup{tiers: tiers, positions: map[int]int{}}
				groups[key] = group
			}
			group.positions[tierIndex] = mappingIndex
		}
		next++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for key, group := range groups {
		if len(group.positions) != len(group.tiers) {
			continue
		}
		var base int64
		if _, err := fmt.Sscanf(key, "%d:", &base); err != nil || base < 0 || base > math.MaxInt64/1000 {
			continue
		}
		complete := true
		for i := range group.tiers {
			mappingIndex, ok := group.positions[i]
			if !ok || p.RunMappings[mappingIndex].OldRunID != base+int64(i) {
				complete = false
				break
			}
		}
		if !complete {
			continue
		}
		scoreMS := base * 1000
		for _, mappingIndex := range group.positions {
			p.RunMappings[mappingIndex].ScoreGeneratedMS = &scoreMS
			p.RunMappings[mappingIndex].ScoreTimeEvidence = "established_tick_tier_group"
		}
	}
	return nil
}

// parseRunTierEvidence recognizes the old scheduler's complete tier-group
// identity rule. A lone offset-looking id proves nothing: recovery is only
// possible when every configured tier is present at base+its exact index and
// the configs agree in every field except their derived per-tier windows.
func parseRunTierEvidence(raw string) ([]int, int, string, bool) {
	var config map[string]any
	if json.Unmarshal([]byte(raw), &config) != nil {
		return nil, 0, "", false
	}
	rawTiers, ok := config["trade_horizon_minutes"].([]any)
	if !ok || len(rawTiers) < 2 {
		return nil, 0, "", false
	}
	tiers := make([]int, len(rawTiers))
	for i, value := range rawTiers {
		number, ok := value.(float64)
		if !ok || number <= 0 || number != math.Trunc(number) || number > math.MaxInt {
			return nil, 0, "", false
		}
		tiers[i] = int(number)
		if i > 0 && tiers[i] <= tiers[i-1] {
			return nil, 0, "", false
		}
	}
	horizon, okHorizon := config["horizon_hours"].(float64)
	sellWindow, okSell := config["sell_window_hours"].(float64)
	if !okHorizon || !okSell || math.Abs(horizon-sellWindow) > 1e-12 {
		return nil, 0, "", false
	}
	minutesFloat := horizon * 120
	minutes := int(math.Round(minutesFloat))
	if math.Abs(minutesFloat-float64(minutes)) > 1e-9 {
		return nil, 0, "", false
	}
	tierIndex := -1
	for i, tier := range tiers {
		if tier == minutes {
			tierIndex = i
			break
		}
	}
	if tierIndex < 0 {
		return nil, 0, "", false
	}
	delete(config, "horizon_hours")
	delete(config, "sell_window_hours")
	encoded, err := json.Marshal(config)
	if err != nil {
		return nil, 0, "", false
	}
	return tiers, tierIndex, string(encoded), true
}

func planDecisionMappings(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	counts := map[string]int64{}
	rows, err := conn.QueryContext(ctx, `SELECT decision_id, count(*) FROM decisions WHERE decision_id IS NOT NULL AND decision_id <> '' GROUP BY decision_id`)
	if err != nil {
		return fmt.Errorf("owner migration: count Decision identifiers: %w", err)
	}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			rows.Close()
			return fmt.Errorf("owner migration: scan Decision identifier count: %w", err)
		}
		counts[id] = n
	}
	if err := rows.Close(); err != nil {
		return err
	}

	rows, err = conn.QueryContext(ctx, `SELECT rowid, COALESCE(decision_id, '') FROM decisions ORDER BY rowid`)
	if err != nil {
		return fmt.Errorf("owner migration: plan Decision identifiers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var rowID int64
		var old string
		if err := rows.Scan(&rowID, &old); err != nil {
			return fmt.Errorf("owner migration: scan Decision identifier: %w", err)
		}
		reason := ""
		if old == "" {
			reason = "missing"
		} else if counts[old] > 1 {
			reason = "duplicate"
		} else if parsed, err := uuid.Parse(old); err != nil || len(old) != 36 || parsed.String() != strings.ToLower(old) {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "decisions", Key: fmt.Sprintf("rowid=%d", rowID), Reason: "unique nonmissing decision_id is not a valid hyphenated UUID"})
			continue
		}
		if reason != "" {
			fresh, err := uuid.NewRandom()
			if err != nil {
				return fmt.Errorf("owner migration: allocate Decision preview id: %w", err)
			}
			p.DecisionMappings = append(p.DecisionMappings, OwnerMigrationDecisionMapping{SourceRowID: rowID, OldID: old, NewID: fresh.String(), Reason: reason})
		} else {
			p.RetainedDecisionIDs++
		}
	}
	return rows.Err()
}

func inspectOwnerMigrationDestinations(p *OwnerMigrationPreflight) error {
	sourceResolved, err := resolvePathForAlias(p.JournalPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("owner migration: resolve source aliases: %w", err)
	}
	for label, path := range map[string]string{"backup": p.BackupPath, "report": p.ReportPath} {
		if _, err := os.Lstat(path); err == nil {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "destination", Key: label, Reason: "destination already exists; choose a new path"})
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("owner migration: inspect %s destination: %w", label, err)
		}
		resolved, err := resolvePathForAlias(path)
		if err != nil {
			return fmt.Errorf("owner migration: resolve %s destination: %w", label, err)
		}
		if sourceResolved != "" && resolved == sourceResolved {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "destination", Key: label, Reason: "destination aliases the source journal"})
		}
		parent := filepath.Dir(path)
		info, err := os.Stat(parent)
		if err != nil {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "destination", Key: label, Reason: "parent directory is unavailable; create a private writable directory first"})
			continue
		}
		if !info.IsDir() || unix.Access(parent, unix.W_OK|unix.X_OK) != nil {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "destination", Key: label, Reason: "parent directory is not writable"})
		}
	}
	return nil
}

func resolvePathForAlias(path string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	current := filepath.Clean(path)
	var missing []string
	for {
		if _, err := os.Lstat(current); err == nil {
			resolved, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return current, nil
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func inspectOwnerMigrationStorage(p *OwnerMigrationPreflight) error {
	var destinationFS unix.Statfs_t
	if err := unix.Statfs(filepath.Dir(p.BackupPath), &destinationFS); err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			return nil
		}
		return fmt.Errorf("owner migration: inspect destination storage: %w", err)
	}
	p.AvailableBytes = saturatingMultiply(destinationFS.Bavail, uint64(destinationFS.Bsize))
	var sourceFS unix.Statfs_t
	if err := unix.Statfs(filepath.Dir(p.JournalPath), &sourceFS); err != nil {
		return fmt.Errorf("owner migration: inspect source storage: %w", err)
	}
	p.SourceAvailableBytes = saturatingMultiply(sourceFS.Bavail, uint64(sourceFS.Bsize))

	var sourcePath, destinationPath unix.Stat_t
	if err := unix.Stat(filepath.Dir(p.JournalPath), &sourcePath); err != nil {
		return fmt.Errorf("owner migration: identify source filesystem: %w", err)
	}
	if err := unix.Stat(filepath.Dir(p.BackupPath), &destinationPath); err != nil {
		return fmt.Errorf("owner migration: identify destination filesystem: %w", err)
	}
	if sourcePath.Dev == destinationPath.Dev {
		if p.AvailableBytes < p.RequiredFreeBytes {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "storage", Key: "shared_filesystem", Reason: fmt.Sprintf("insufficient free storage: need at least %d bytes for backup and conversion work", p.RequiredFreeBytes)})
		}
		return nil
	}
	if p.AvailableBytes < p.BackupRequiredBytes {
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "storage", Key: "backup_filesystem", Reason: fmt.Sprintf("insufficient free storage: need at least %d bytes for the backup and external report", p.BackupRequiredBytes)})
	}
	if p.SourceAvailableBytes < p.SourceWorkBytes {
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "storage", Key: "source_filesystem", Reason: fmt.Sprintf("insufficient free storage: need at least %d bytes for conversion work", p.SourceWorkBytes)})
	}
	return nil
}

func saturatingMultiply(a, b uint64) uint64 {
	if a != 0 && b > math.MaxUint64/a {
		return math.MaxUint64
	}
	return a * b
}

func saturatingAdd(a, b uint64) uint64 {
	if b > math.MaxUint64-a {
		return math.MaxUint64
	}
	return a + b
}

// FormatOwnerMigrationPreflight renders the operator report. Ordering is
// fixed so it can be saved and compared during a rehearsal.
func FormatOwnerMigrationPreflight(p *OwnerMigrationPreflight) string {
	var b strings.Builder
	status := "READY"
	if !p.Ready() {
		status = fmt.Sprintf("BLOCKED (%d blocker(s))", len(p.Blockers))
	}
	fmt.Fprintf(&b, "Ownership migration preflight: %s\n", status)
	fmt.Fprintf(&b, "source journal: %s\n", p.JournalPath)
	if p.SourceVersion == OwnerMigrationSourceVersion {
		fmt.Fprintf(&b, "source schema: version %d (supported proof-of-concept)\n", p.SourceVersion)
	} else {
		fmt.Fprintf(&b, "source schema: version %d (unsupported)\n", p.SourceVersion)
	}
	fmt.Fprintf(&b, "target schema: version %d (Account-owned)\n", p.TargetVersion)
	if p.Account != nil {
		fmt.Fprintf(&b, "selected Account: %s (%s, %s)\n", p.Account.UserID, p.Account.Status, p.Account.Role)
	}
	fmt.Fprintf(&b, "source identity: existing Account retained; identity records are unchanged\n")
	fmt.Fprintf(&b, "backup: %s\nreport: %s\n", p.BackupPath, p.ReportPath)
	fmt.Fprintf(&b, "source bytes: %d\nrequired free bytes: %d (backup plus conservative conversion work)\nsource filesystem available bytes: %d\nbackup filesystem available bytes: %d\n", p.SourceBytes, p.RequiredFreeBytes, p.SourceAvailableBytes, p.AvailableBytes)
	if p.IntegrityOK {
		b.WriteString("integrity_check: ok\n")
	} else {
		b.WriteString("integrity_check: failed\n")
	}
	if p.ForeignKeysOK {
		b.WriteString("foreign_key_check: ok\n")
	} else {
		b.WriteString("foreign_key_check: failed\n")
	}
	if p.TargetConstraintsOK {
		b.WriteString("target-schema simulation: passed\n")
	} else {
		b.WriteString("target-schema simulation: blocked\n")
	}
	b.WriteString("planned counts:\n")
	for _, table := range ownerMigrationTables {
		c := p.Counts[table]
		fmt.Fprintf(&b, "  %s: source=%d target=%d", table, c.Source, c.Target)
		if table == "users" || table == "password_credentials" || table == "security_events" || table == "bootstrap_state" {
			b.WriteString(" unchanged")
		}
		b.WriteByte('\n')
	}
	b.WriteString("run identity and score-time plan:\n")
	for _, m := range p.RunMappings {
		score := "unknown"
		if m.ScoreGeneratedMS != nil {
			score = fmt.Sprint(*m.ScoreGeneratedMS)
		}
		fmt.Fprintf(&b, "  old_run_id=%d new_run_id=%d created_at_ms=%d score_generated_at_ms=%s evidence=%s\n", m.OldRunID, m.NewRunID, m.CreatedAtMS, score, m.ScoreTimeEvidence)
	}
	b.WriteString("dependent reference plan: Suggestions and Decisions are rewritten through the old-to-new run mapping\n")
	fmt.Fprintf(&b, "Decision IDs: total=%d retained=%d fresh=%d\n", p.Counts["decisions"].Source, p.RetainedDecisionIDs, len(p.DecisionMappings))
	b.WriteString("Decision ID plan:\n")
	for _, m := range p.DecisionMappings {
		old := m.OldID
		if old == "" {
			old = "<missing>"
		}
		fmt.Fprintf(&b, "  source_rowid=%d old_id=%s new_id=%s reason=%s\n", m.SourceRowID, old, m.NewID, m.Reason)
	}
	b.WriteString("timestamp units:\n")
	b.WriteString("  legacy Offer/observation imported_at: seconds -> milliseconds\n")
	b.WriteString("  legacy override updated_at and notification notified_at: seconds -> milliseconds\n")
	b.WriteString("  Offer/observation/Decision event timestamps: milliseconds retained exactly\n")
	fmt.Fprintf(&b, "null device provenance: ge_offers=%d ge_offer_observations=%d decisions=%d\n", p.Counts["ge_offers"].Target, p.Counts["ge_offer_observations"].Target, p.Counts["decisions"].Target)
	b.WriteString("preserved run facts: git_sha, semantics, configuration JSON, and nullable prediction values\n")
	if len(p.Blockers) > 0 {
		sort.SliceStable(p.Blockers, func(i, j int) bool {
			if p.Blockers[i].Table != p.Blockers[j].Table {
				return p.Blockers[i].Table < p.Blockers[j].Table
			}
			return p.Blockers[i].Key < p.Blockers[j].Key
		})
		b.WriteString("blockers:\n")
		for _, blocker := range p.Blockers {
			fmt.Fprintf(&b, "  table=%s key=%s reason=%s\n", blocker.Table, blocker.Key, blocker.Reason)
		}
		b.WriteString("repair workflow: export the identified rows, repair only a copy of the journal, rerun this dry-run against that copy, then repeat against the protected source. The converter has no silent repair mode.\n")
	}
	b.WriteString("dry-run made no files; execution revalidates the source and every destination condition\n")
	return b.String()
}
