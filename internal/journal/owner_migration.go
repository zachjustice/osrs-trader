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

// ownerMigrationLegacySchema is the complete version-6 personal schema. The
// supported version-7 source is this schema plus identitySchema. Preflight
// builds that reference schema in memory and compares every table and explicit
// index definition, so affinity, nullability, defaults, keys and constraints
// are all part of the adapter contract.
const ownerMigrationLegacySchema = `
CREATE TABLE runs (
    run_id INTEGER PRIMARY KEY,
    git_sha TEXT NOT NULL,
    semantics INTEGER NOT NULL,
    config_json TEXT NOT NULL
);
CREATE TABLE suggestions (
    run_id INTEGER NOT NULL REFERENCES runs(run_id),
    item_id INTEGER NOT NULL,
    name TEXT NOT NULL,
    buy_price INTEGER NOT NULL,
    sell_price INTEGER NOT NULL,
    qty INTEGER NOT NULL,
    net_unit REAL NOT NULL,
    e_profit REAL NOT NULL,
    p_buy REAL NOT NULL,
    p_sell REAL NOT NULL,
    p_buy_lcb REAL,
    p_sell_lcb REAL,
    ess_buy REAL,
    ess_sell REAL,
    q REAL NOT NULL,
    horizon_hours REAL NOT NULL,
    sell_window_hours REAL,
    expected_hold_h REAL,
    expected_buy_wait_h REAL,
    PRIMARY KEY (run_id, item_id)
) WITHOUT ROWID;
CREATE TABLE decisions (
    decided_at INTEGER NOT NULL,
    run_id INTEGER NOT NULL REFERENCES runs(run_id),
    item_id INTEGER NOT NULL,
    action TEXT NOT NULL CHECK (action IN ('accept', 'skip')),
    buy INTEGER NOT NULL,
    sell INTEGER NOT NULL,
    qty INTEGER NOT NULL,
    net_unit REAL NOT NULL,
    offer_uuid TEXT,
    decision_id TEXT
);
CREATE TABLE ge_offers (
    uuid TEXT PRIMARY KEY,
    item_id INTEGER NOT NULL,
    item_name TEXT NOT NULL,
    is_buy INTEGER NOT NULL,
    price INTEGER NOT NULL,
    qty_filled INTEGER NOT NULL,
    qty_total INTEGER NOT NULL,
    slot INTEGER,
    state TEXT NOT NULL,
    completed_at_ms INTEGER,
    posted_at_ms INTEGER,
    imported_at INTEGER NOT NULL,
    spent INTEGER
) WITHOUT ROWID;
CREATE TABLE flip_overrides (
    uuid TEXT PRIMARY KEY,
    override TEXT NOT NULL CHECK (override IN ('not_flip', 'force_flip')),
    updated_at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE notified_fills (
    uuid TEXT PRIMARY KEY,
    notified_at INTEGER NOT NULL
) WITHOUT ROWID;
CREATE TABLE ge_offer_observations (
    event_id TEXT PRIMARY KEY,
    offer_uuid TEXT NOT NULL REFERENCES ge_offers(uuid),
    offer_seq INTEGER NOT NULL CHECK (offer_seq >= 0),
    observed_at_ms INTEGER NOT NULL CHECK (observed_at_ms >= 0),
    qty_filled INTEGER NOT NULL CHECK (qty_filled >= 0),
    spent INTEGER,
    state TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('posted', 'fill_change', 'snapshot', 'terminal')),
    imported_at INTEGER NOT NULL,
    UNIQUE (offer_uuid, offer_seq)
) WITHOUT ROWID;
CREATE INDEX ge_offer_observations_offer_time
    ON ge_offer_observations (offer_uuid, observed_at_ms, offer_seq);
`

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
	IntegrityChecked     bool
	IntegrityOK          bool
	ForeignKeysChecked   bool
	ForeignKeysOK        bool
	TargetChecked        bool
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
	CreatedAtValid    bool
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
	kind   ownerMigrationBlockerKind
}

type ownerMigrationBlockerKind uint8

const ownerMigrationTargetBlocker ownerMigrationBlockerKind = 1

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
	var foreignKeysEnabled int
	if err := target.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeysEnabled); err != nil {
		return fmt.Errorf("owner migration: verify target foreign keys: %w", err)
	}
	if foreignKeysEnabled != 1 {
		return errors.New("owner migration: target validator did not enable foreign keys")
	}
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
			addTargetBlocker(p, "runs", row.key, "run_id has no planned target identity")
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
			// A separate relationship blocker identifies the missing parent.
			// Use an impossible target id here so this row still passes through
			// the target engine and exposes its other constraints.
			mapping.NewRunID = -1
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
		imported := secondToMillisecond(p, "ge_offers", row.key, "imported_at", row.values[11])
		insertTargetRow(ctx, target, p, "ge_offers", row.key,
			[]string{"user_id", "uuid", "device_id", "item_id", "item_name", "is_buy", "price", "qty_filled", "qty_total", "slot", "state", "completed_at_ms", "posted_at_ms", "imported_at_ms", "spent"},
			[]any{owner, row.values[0], nil, row.values[1], row.values[2], row.values[3], row.values[4], row.values[5], row.values[6], row.values[7], row.values[8], row.values[9], row.values[10], imported, row.values[12]})
	}

	observations, err := loadMigrationRows(ctx, source, "ge_offer_observations", ownerMigrationSourceColumns["ge_offer_observations"], "")
	if err != nil {
		return err
	}
	for _, row := range observations {
		imported := secondToMillisecond(p, "ge_offer_observations", row.key, "imported_at", row.values[8])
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
			mapping.NewRunID = -1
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
		updated := secondToMillisecond(p, "flip_overrides", row.key, "updated_at", row.values[2])
		insertTargetRow(ctx, target, p, "flip_overrides", row.key,
			[]string{"user_id", "uuid", "override", "updated_at_ms"},
			[]any{owner, row.values[0], row.values[1], updated})
	}

	notifications, err := loadMigrationRows(ctx, source, "notified_fills", ownerMigrationSourceColumns["notified_fills"], "")
	if err != nil {
		return err
	}
	for _, row := range notifications {
		notified := secondToMillisecond(p, "notified_fills", row.key, "notified_at", row.values[1])
		insertTargetRow(ctx, target, p, "notified_fills", row.key,
			[]string{"user_id", "uuid", "notified_at_ms"},
			[]any{owner, row.values[0], notified})
	}
	p.TargetChecked = true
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
	p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: table, Key: key, Reason: reason, kind: ownerMigrationTargetBlocker})
}

func hasTargetConstraintBlocker(p *OwnerMigrationPreflight) bool {
	for _, blocker := range p.Blockers {
		if blocker.kind == ownerMigrationTargetBlocker {
			return true
		}
	}
	return false
}

func secondToMillisecond(p *OwnerMigrationPreflight, table, key, column string, value any) int64 {
	seconds, ok := int64Value(value)
	if !ok {
		addTargetBlocker(p, table, key, column+" is not an integer")
		return 0
	}
	if seconds < 0 || seconds > math.MaxInt64/1000 {
		addTargetBlocker(p, table, key, column+" cannot be converted from seconds to milliseconds without violating the target timestamp constraint")
		// A valid placeholder lets the same source row exercise all remaining
		// target constraints. It is validation-only and never a conversion
		// proposal; the conversion blocker above remains fatal.
		return 0
	}
	return seconds * 1000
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
	reference, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return fmt.Errorf("owner migration: create source schema reference: %w", err)
	}
	defer reference.Close()
	reference.SetMaxOpenConns(1)
	if _, err := reference.ExecContext(ctx, ownerMigrationLegacySchema); err != nil {
		return fmt.Errorf("owner migration: create legacy schema reference: %w", err)
	}
	if _, err := reference.ExecContext(ctx, identitySchema); err != nil {
		return fmt.Errorf("owner migration: create identity schema reference: %w", err)
	}

	expected, err := migrationSchemaDefinitions(ctx, reference)
	if err != nil {
		return fmt.Errorf("owner migration: inspect source schema reference: %w", err)
	}
	actual, err := migrationSchemaDefinitions(ctx, conn)
	if err != nil {
		return fmt.Errorf("owner migration: inspect source schema: %w", err)
	}
	for key := range actual {
		if _, ok := expected[key]; !ok {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: key, Reason: "unsupported schema object for version 7; use the exact version-6 personal schema plus the Account identity foundation"})
		}
	}
	for key, want := range expected {
		got, ok := actual[key]
		if !ok {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: key, Reason: "required version-7 schema object is missing"})
			continue
		}
		if got != want {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: key, Reason: "schema object does not have the exact supported version-7 shape"})
		}
	}
	return nil
}

type migrationSchemaQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func migrationSchemaDefinitions(ctx context.Context, db migrationSchemaQuerier) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT type, name, sql
		FROM sqlite_master
		WHERE type IN ('table', 'index', 'trigger', 'view') AND sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
		ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	definitions := map[string]string{}
	for rows.Next() {
		var objectType, name, ddl string
		if err := rows.Scan(&objectType, &name, &ddl); err != nil {
			return nil, err
		}
		definitions[objectType+":"+name] = normalizeMigrationDDL(ddl)
	}
	return definitions, rows.Err()
}

func normalizeMigrationDDL(value string) string {
	normalized := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || r == '"' || r == '`' || r == '[' || r == ']' {
			return -1
		}
		return unicode.ToLower(r)
	}, value)
	return strings.ReplaceAll(normalized, "ifnotexists", "")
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
	p.IntegrityChecked = true
	p.IntegrityOK = result == "ok"
	if !p.IntegrityOK {
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "database", Key: "integrity_check", Reason: "SQLite integrity check failed; restore or repair a copy before conversion"})
	}
	rows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return fmt.Errorf("owner migration: run source foreign_key_check: %w", err)
	}
	defer rows.Close()
	p.ForeignKeysChecked = true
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
	type evidenceKey struct {
		base      int64
		signature string
	}
	groups := map[evidenceKey]*evidenceGroup{}
	for rows.Next() {
		var old int64
		var configJSON string
		if err := rows.Scan(&old, &configJSON); err != nil {
			return fmt.Errorf("owner migration: scan run identity: %w", err)
		}
		createdAtMS := int64(0)
		createdAtValid := old >= 0 && old <= math.MaxInt64/1000
		if !createdAtValid {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "runs", Key: fmt.Sprint(old), Reason: "run_id cannot be converted to created_at_ms without overflow"})
		} else {
			createdAtMS = old * 1000
		}
		mappingIndex := len(p.RunMappings)
		p.RunMappings = append(p.RunMappings, OwnerMigrationRunMapping{
			OldRunID: old, NewRunID: next, CreatedAtMS: createdAtMS, CreatedAtValid: createdAtValid,
			ScoreTimeEvidence: "none",
		})
		if tiers, tierIndex, signature, ok := parseRunTierEvidence(configJSON); ok {
			base := old - int64(tierIndex)
			key := evidenceKey{base: base, signature: signature}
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
		base := key.base
		if base < 0 || base > math.MaxInt64/1000 {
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
		} else if parsed, err := uuid.Parse(old); err != nil || len(old) != 36 || !strings.EqualFold(parsed.String(), old) {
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
			continue
		}
		var parentStat unix.Stat_t
		if err := unix.Stat(parent, &parentStat); err != nil {
			return fmt.Errorf("owner migration: inspect %s destination ownership: %w", label, err)
		}
		if parentStat.Uid != uint32(os.Geteuid()) || info.Mode().Perm()&0o022 != 0 {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{
				Table: "destination", Key: label,
				Reason: "parent directory is unsafe; use a directory owned by the current user and not writable by group or others",
			})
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
	if !p.IntegrityChecked {
		b.WriteString("integrity_check: not checked\n")
	} else if p.IntegrityOK {
		b.WriteString("integrity_check: ok\n")
	} else {
		b.WriteString("integrity_check: failed\n")
	}
	if !p.ForeignKeysChecked {
		b.WriteString("foreign_key_check: not checked\n")
	} else if p.ForeignKeysOK {
		b.WriteString("foreign_key_check: ok\n")
	} else {
		b.WriteString("foreign_key_check: failed\n")
	}
	if !p.TargetChecked {
		b.WriteString("target-schema simulation: not checked\n")
	} else if p.TargetConstraintsOK {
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
		created := "blocked"
		if m.CreatedAtValid {
			created = fmt.Sprint(m.CreatedAtMS)
		}
		score := "unknown"
		if m.ScoreGeneratedMS != nil {
			score = fmt.Sprint(*m.ScoreGeneratedMS)
		}
		fmt.Fprintf(&b, "  old_run_id=%d new_run_id=%d created_at_ms=%s score_generated_at_ms=%s evidence=%s\n", m.OldRunID, m.NewRunID, created, score, m.ScoreTimeEvidence)
	}
	b.WriteString("dependent reference plan: Suggestions and Decisions are rewritten through the old-to-new run mapping\n")
	fmt.Fprintf(&b, "Decision IDs: total=%d retained=%d fresh=%d\n", p.Counts["decisions"].Source, p.RetainedDecisionIDs, len(p.DecisionMappings))
	b.WriteString("Decision UUID allocations are dry-run previews; execution discards them and recalculates them against the protected source\n")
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
