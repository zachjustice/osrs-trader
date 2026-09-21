package journal

import (
	"context"
	"crypto/sha256"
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
	"unicode/utf8"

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
// supported version-7 source is this schema plus one of the narrow identity
// layouts below. Preflight builds those references in memory and compares every
// table and explicit index definition plus SQLite's parsed column metadata, so
// affinity, nullability, defaults, keys and constraints are all part of the
// adapter contract.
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

// ownerMigrationHistoricalIdentitySchema is a historically written v7 identity
// layout. SQLite permits NULL in a non-INTEGER PRIMARY KEY unless
// NOT NULL is explicit, so it is intentionally not treated as equivalent to
// identitySchema. It is a narrowly supported source layout only: preflight
// still puts every value through the current target schema, and conversion
// rebuilds it with identitySchema before committing.
const ownerMigrationHistoricalIdentitySchema = `
CREATE TABLE IF NOT EXISTS users (
    user_id              TEXT PRIMARY KEY,
    email                TEXT NOT NULL,
    email_key            TEXT NOT NULL UNIQUE,
    display_name         TEXT NOT NULL,
    status               TEXT NOT NULL CHECK (status IN ('pending', 'active', 'deactivated', 'disabled')),
    role                 TEXT NOT NULL CHECK (role IN ('user', 'admin')),
    email_verified_at_ms INTEGER,
    created_at_ms        INTEGER NOT NULL,
    updated_at_ms        INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS password_credentials (
    user_id       TEXT PRIMARY KEY REFERENCES users(user_id) ON DELETE CASCADE,
    password_hash TEXT NOT NULL,
    changed_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS security_events (
    event_id        TEXT PRIMARY KEY,
    occurred_at_ms  INTEGER NOT NULL,
    actor_user_id   TEXT REFERENCES users(user_id) ON DELETE SET NULL,
    subject_user_id TEXT REFERENCES users(user_id) ON DELETE SET NULL,
    event_type      TEXT NOT NULL,
    outcome         TEXT NOT NULL,
    request_id      TEXT,
    metadata_json   TEXT NOT NULL CHECK (json_valid(metadata_json))
);

CREATE INDEX IF NOT EXISTS security_events_time
    ON security_events (occurred_at_ms, event_id);

CREATE TABLE IF NOT EXISTS bootstrap_state (
    singleton        INTEGER PRIMARY KEY CHECK (singleton = 1),
    completed_at_ms  INTEGER NOT NULL,
    initial_owner_id TEXT REFERENCES users(user_id) ON DELETE SET NULL
);
`

// OwnerMigrationPreflight describes a conversion without changing any file.
// Blockers are safe diagnostics: keys may identify records, but personal
// values and credentials never appear in them.
type OwnerMigrationPreflight struct {
	JournalPath          string
	BackupPath           string
	ReportPath           string
	SelectedAccountID    auth.UserID
	SourceVersion        int
	SourceShapeChecked   bool
	SourceShapeAccepted  bool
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
	TargetBytes          uint64
	ReportRequiredBytes  uint64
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
	SourceRowID    int64
	OldIDReference string
	NewID          string
	Reason         string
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
	p, err := newOwnerMigrationPlan(journalPath, backupPath, userID)
	if err != nil {
		return nil, err
	}
	if err := inspectOwnerMigrationDestinations(p); err != nil {
		return nil, err
	}
	if err := measureOwnerMigrationSource(p); err != nil {
		return nil, err
	}
	// A dry run reads through an immutable connection, and SQLite deliberately
	// ignores write-ahead-log content on one. Rather than quietly preview a
	// database that is missing its most recent committed rows, refuse. The
	// converter has no such restriction: it holds the file exclusively and
	// checkpoints the log into the main database before reading anything.
	if wal, err := os.Stat(p.JournalPath + "-wal"); err == nil && wal.Mode().IsRegular() && wal.Size() > 0 {
		return nil, fmt.Errorf("owner migration: source has an uncheckpointed WAL; stop every writer and checkpoint the isolated journal before rerunning --dry-run (no files were changed)")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("owner migration: inspect source -wal sidecar: %w", err)
	}
	planOwnerMigrationStorageRequirements(p)

	db, err := sql.Open("sqlite", readOnlySQLiteDSN(p.JournalPath))
	if err != nil {
		return nil, fmt.Errorf("owner migration: open source read-only: %w", err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("owner migration: connect to source read-only: %w", err)
	}
	defer conn.Close()
	if err := verifyOwnerMigrationMemoryTempStore(ctx, conn, "source"); err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return nil, fmt.Errorf("owner migration: begin source snapshot: %w", err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK") }()

	if err := inspectOwnerMigrationSource(ctx, conn, p); err != nil {
		return nil, err
	}
	return p, nil
}

// inspectOwnerMigrationSource is every judgement the converter makes about a
// source, run against one already-established snapshot of it.
//
// It is deliberately the WHOLE decision and not a preflight-only convenience:
// `--dry-run` calls it through an immutable read-only connection, and
// execution calls it again through the exclusive maintenance connection that
// then performs the conversion. Sharing the function is what makes "preflight
// said READY" and "execution agreed" the same sentence rather than two
// implementations that have to be kept in step by review.
//
// The caller owns the connection, its transaction, and everything outside the
// database file: destination safety, source size, and free-space limits are
// inspected around this call, because those facts live on the filesystem
// rather than in the snapshot.
func inspectOwnerMigrationSource(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&p.SourceVersion); err != nil {
		return fmt.Errorf("owner migration: read source schema version: %w", err)
	}
	if p.SourceVersion != OwnerMigrationSourceVersion {
		reason := fmt.Sprintf("unsupported source schema version %d; this command accepts version %d only", p.SourceVersion, OwnerMigrationSourceVersion)
		if p.SourceVersion >= firstOwnedSchemaVersion && p.SourceVersion <= SchemaVersion {
			// Any already-owned version, not only today's SchemaVersion --
			// see firstOwnedSchemaVersion's doc comment: v8 and v9 are both
			// "already converted", ownership-wise, even though v9 additionally
			// carries browser_sessions. This conversion is a one-time
			// ownership assignment, never re-run for a purely additive
			// schema bump.
			reason = fmt.Sprintf("schema version %d is already Account-owned; no ownership conversion is needed", p.SourceVersion)
		} else if p.SourceVersion > SchemaVersion {
			reason = fmt.Sprintf("source schema version %d is newer than this binary supports (version %d); upgrade the binary", p.SourceVersion, SchemaVersion)
		}
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: "user_version", Reason: reason})
		return nil
	}
	if err := inspectOwnerMigrationSourceShape(ctx, conn, p); err != nil {
		return err
	}
	if len(p.Blockers) > 0 {
		return inspectOwnerMigrationStorage(p)
	}

	account, err := lookupMigrationAccount(ctx, conn, p.SelectedAccountID)
	if err != nil {
		return err
	}
	if account == nil {
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{
			Table: "users", Key: string(p.SelectedAccountID),
			Reason: "selected Account does not exist; run `flip accounts list` and pass an existing id",
		})
	} else {
		p.Account = account
	}

	if err := inspectIntegrity(ctx, conn, p); err != nil {
		return err
	}
	if err := countMigrationRows(ctx, conn, p); err != nil {
		return err
	}
	if err := inspectBlockingRows(ctx, conn, p); err != nil {
		return err
	}
	if err := planRunMappings(ctx, conn, p); err != nil {
		return err
	}
	if err := planDecisionMappings(ctx, conn, p); err != nil {
		return err
	}
	if err := validateOwnerMigrationTarget(ctx, conn, p); err != nil {
		return err
	}
	planOwnerMigrationStorageRequirements(p)
	return inspectOwnerMigrationStorage(p)
}

type migrationSourceRow struct {
	key    string
	values map[string]any
}

// selected returns named values for the requested columns. Migration rows
// deliberately keep SQLite's dynamic values as any: coercing malformed source
// data into Go field types would hide the exact value from the target schema
// simulation. Target inserts also remain named so same-affinity values cannot
// be silently transposed in a parallel column/value list.
func (r migrationSourceRow) selected(columns []string) migrationTargetRow {
	values := make(migrationTargetRow, len(columns))
	for _, column := range columns {
		values[column] = r.values[column]
	}
	return values
}

func (r migrationSourceRow) value(column string) any { return r.values[column] }

type migrationTargetRow map[string]any

// validateOwnerMigrationTarget creates the exact current target schema in
// memory and inserts every planned record through it. The DDL is the same
// identitySchema/ownedSchema used by Open, so a target CHECK, UNIQUE, NOT
// NULL, or composite foreign key cannot drift away from preflight.
func validateOwnerMigrationTarget(ctx context.Context, source *sql.Conn, p *OwnerMigrationPreflight) error {
	if p.Account == nil {
		return nil
	}
	target, err := sql.Open("sqlite", ":memory:?_foreign_keys=on&_pragma=temp_store(MEMORY)")
	if err != nil {
		return fmt.Errorf("owner migration: create target validator: %w", err)
	}
	defer target.Close()
	target.SetMaxOpenConns(1)
	if err := verifyOwnerMigrationMemoryTempStore(ctx, target, "target validator"); err != nil {
		return err
	}
	var sourcePageSize int64
	if err := source.QueryRowContext(ctx, "PRAGMA page_size").Scan(&sourcePageSize); err != nil {
		return fmt.Errorf("owner migration: read source page size: %w", err)
	}
	if sourcePageSize <= 0 {
		return fmt.Errorf("owner migration: invalid source page size %d", sourcePageSize)
	}
	if _, err := target.ExecContext(ctx, fmt.Sprintf("PRAGMA page_size = %d", sourcePageSize)); err != nil {
		return fmt.Errorf("owner migration: set target page size: %w", err)
	}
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
			columns := ownerMigrationSourceColumns[table]
			insertTargetRow(ctx, target, p, table, row.key, row.selected(columns))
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
		old, ok := int64Value(row.value("run_id"))
		if !ok {
			addTargetBlocker(p, "runs", row.key, "run_id is not an integer")
			continue
		}
		mapping, ok := runMap[old]
		if !ok {
			addTargetBlocker(p, "runs", row.key, "run_id has no planned target identity")
			continue
		}
		insertTargetRow(ctx, target, p, "runs", row.key, migrationTargetRow{
			"run_id": mapping.NewRunID, "user_id": owner,
			"created_at_ms": mapping.CreatedAtMS, "score_generated_at_ms": mapping.ScoreGeneratedMS,
			"source": SourceImport, "git_sha": row.value("git_sha"), "semantics": row.value("semantics"),
			"config_json": row.value("config_json"), "request_key": nil, "request_hash": nil,
			"response_json": nil, "preferences_version": nil,
		})
	}

	suggestions, err := loadMigrationRows(ctx, source, "suggestions", ownerMigrationSourceColumns["suggestions"], "")
	if err != nil {
		return err
	}
	for _, row := range suggestions {
		old, _ := int64Value(row.value("run_id"))
		mapping, ok := runMap[old]
		if !ok {
			// A separate relationship blocker identifies the missing parent.
			// Use an impossible target id here so this row still passes through
			// the target engine and exposes its other constraints.
			mapping.NewRunID = -1
		}
		payloadColumns := ownerMigrationSourceColumns["suggestions"][1:]
		values := row.selected(payloadColumns)
		values["user_id"] = owner
		values["run_id"] = mapping.NewRunID
		insertTargetRow(ctx, target, p, "suggestions", row.key, values)
	}

	offers, err := loadMigrationRows(ctx, source, "ge_offers", ownerMigrationSourceColumns["ge_offers"], "")
	if err != nil {
		return err
	}
	for _, row := range offers {
		imported := secondToMillisecond(p, "ge_offers", row.key, "imported_at", row.value("imported_at"))
		insertTargetRow(ctx, target, p, "ge_offers", row.key, migrationTargetRow{
			"user_id": owner, "uuid": row.value("uuid"), "device_id": nil,
			"item_id": row.value("item_id"), "item_name": row.value("item_name"), "is_buy": row.value("is_buy"),
			"price": row.value("price"), "qty_filled": row.value("qty_filled"), "qty_total": row.value("qty_total"),
			"slot": row.value("slot"), "state": row.value("state"), "completed_at_ms": row.value("completed_at_ms"),
			"posted_at_ms": row.value("posted_at_ms"), "imported_at_ms": imported, "spent": row.value("spent"),
		})
	}

	observations, err := loadMigrationRows(ctx, source, "ge_offer_observations", ownerMigrationSourceColumns["ge_offer_observations"], "")
	if err != nil {
		return err
	}
	for _, row := range observations {
		imported := secondToMillisecond(p, "ge_offer_observations", row.key, "imported_at", row.value("imported_at"))
		insertTargetRow(ctx, target, p, "ge_offer_observations", row.key, migrationTargetRow{
			"user_id": owner, "event_id": row.value("event_id"), "device_id": nil,
			"offer_uuid": row.value("offer_uuid"), "offer_seq": row.value("offer_seq"),
			"observed_at_ms": row.value("observed_at_ms"), "qty_filled": row.value("qty_filled"),
			"spent": row.value("spent"), "state": row.value("state"), "kind": row.value("kind"),
			"imported_at_ms": imported,
		})
	}

	decisions, err := loadMigrationRows(ctx, source, "decisions", ownerMigrationSourceColumns["decisions"], "rowid")
	if err != nil {
		return err
	}
	for _, row := range decisions {
		rowID, _ := int64Value(row.value("rowid"))
		oldRun, _ := int64Value(row.value("run_id"))
		mapping, ok := runMap[oldRun]
		if !ok {
			mapping.NewRunID = -1
		}
		decisionID, _ := row.value("decision_id").(string)
		if replacement, ok := decisionMap[rowID]; ok {
			decisionID = replacement
		}
		insertTargetRow(ctx, target, p, "decisions", row.key, migrationTargetRow{
			"user_id": owner, "device_id": nil, "decided_at_ms": row.value("decided_at"),
			"run_id": mapping.NewRunID, "item_id": row.value("item_id"), "action": row.value("action"),
			"buy": row.value("buy"), "sell": row.value("sell"), "qty": row.value("qty"),
			"net_unit": row.value("net_unit"), "offer_uuid": row.value("offer_uuid"), "decision_id": decisionID,
		})
	}

	overrides, err := loadMigrationRows(ctx, source, "flip_overrides", ownerMigrationSourceColumns["flip_overrides"], "")
	if err != nil {
		return err
	}
	for _, row := range overrides {
		updated := secondToMillisecond(p, "flip_overrides", row.key, "updated_at", row.value("updated_at"))
		insertTargetRow(ctx, target, p, "flip_overrides", row.key, migrationTargetRow{
			"user_id": owner, "uuid": row.value("uuid"), "override": row.value("override"), "updated_at_ms": updated,
		})
	}

	notifications, err := loadMigrationRows(ctx, source, "notified_fills", ownerMigrationSourceColumns["notified_fills"], "")
	if err != nil {
		return err
	}
	for _, row := range notifications {
		notified := secondToMillisecond(p, "notified_fills", row.key, "notified_at", row.value("notified_at"))
		insertTargetRow(ctx, target, p, "notified_fills", row.key, migrationTargetRow{
			"user_id": owner, "uuid": row.value("uuid"), "notified_at_ms": notified,
		})
	}
	var targetPageCount, targetPageSize int64
	if err := target.QueryRowContext(ctx, "PRAGMA page_count").Scan(&targetPageCount); err != nil {
		return fmt.Errorf("owner migration: measure target page count: %w", err)
	}
	if err := target.QueryRowContext(ctx, "PRAGMA page_size").Scan(&targetPageSize); err != nil {
		return fmt.Errorf("owner migration: measure target page size: %w", err)
	}
	if targetPageCount < 0 || targetPageSize < 0 {
		return errors.New("owner migration: target validator reported a negative storage size")
	}
	p.TargetBytes = saturatingMultiply(uint64(targetPageCount), uint64(targetPageSize))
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
		rawValues := make([]any, len(selected))
		dest := make([]any, len(selected))
		for i := range rawValues {
			dest[i] = &rawValues[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("owner migration: scan %s for target validation: %w", table, err)
		}
		values := make(map[string]any, len(selected))
		for i, column := range selected {
			values[strings.Trim(column, `"`)] = rawValues[i]
		}
		out = append(out, migrationSourceRow{key: migrationRowKey(table, values), values: values})
	}
	return out, rows.Err()
}

func migrationRowKey(table string, values map[string]any) string {
	switch table {
	case "users", "password_credentials":
		return safeDiagnosticValue(values["user_id"])
	case "security_events":
		return safeDiagnosticValue(values["event_id"])
	case "bootstrap_state":
		return "singleton=" + safeDiagnosticValue(values["singleton"])
	case "runs":
		return "run_id=" + safeDiagnosticValue(values["run_id"])
	case "suggestions":
		return fmt.Sprintf("(run_id=%s,item_id=%s)", safeDiagnosticValue(values["run_id"]), safeDiagnosticValue(values["item_id"]))
	case "decisions":
		return "rowid=" + safeDiagnosticValue(values["rowid"])
	case "ge_offers", "flip_overrides", "notified_fills":
		return safeDiagnosticValue(values["uuid"])
	case "ge_offer_observations":
		return safeDiagnosticValue(values["event_id"])
	default:
		return "row"
	}
}

func safeDiagnosticValue(value any) string {
	switch value := value.(type) {
	case string:
		return safeDiagnosticText(value)
	case []byte:
		return safeDiagnosticText(string(value))
	case nil:
		return "<null>"
	default:
		return fmt.Sprint(value)
	}
}

func safeDiagnosticText(value string) string {
	if value != "" && len(value) <= 128 {
		safe := true
		for i := 0; i < len(value); i++ {
			c := value[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
				(c >= '0' && c <= '9') || strings.ContainsRune("-_.:", rune(c))) {
				safe = false
				break
			}
		}
		if safe {
			return value
		}
	}
	digest := sha256.Sum256([]byte(value))
	return fmt.Sprintf("sha256:%x", digest)
}

func insertTargetRow(ctx context.Context, target *sql.DB, p *OwnerMigrationPreflight, table, key string, row migrationTargetRow) {
	columns := make([]string, 0, len(row))
	for column := range row {
		columns = append(columns, column)
	}
	sort.Strings(columns)
	quoted := make([]string, len(columns))
	marks := make([]string, len(columns))
	values := make([]any, len(columns))
	for i, column := range columns {
		quoted[i] = `"` + column + `"`
		marks[i] = "?"
		values[i] = row[column]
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
	expected, err := ownerMigrationSourceShapeDefinitions(ctx)
	if err != nil {
		return err
	}
	actual, err := migrationSchemaDefinitions(ctx, conn)
	if err != nil {
		return fmt.Errorf("owner migration: inspect source schema: %w", err)
	}
	p.SourceShapeChecked = true
	p.SourceShapeAccepted = true
	for key, got := range actual {
		layouts, ok := expected[key]
		if !ok {
			p.SourceShapeAccepted = false
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: safeDiagnosticText(key), Reason: "unsupported schema object for version 7; use the exact version-6 personal schema plus the Account identity foundation"})
			continue
		}
		if _, ok := layouts[got]; !ok {
			p.SourceShapeAccepted = false
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: key, Reason: "schema object does not have a supported version-7 shape"})
		}
	}
	for key := range expected {
		_, ok := actual[key]
		if !ok {
			p.SourceShapeAccepted = false
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "schema", Key: key, Reason: "required version-7 schema object is missing"})
		}
	}
	return nil
}

// ownerMigrationSourceShapeDefinitions returns the exact source objects the
// converter understands. A key may have more than one historical definition,
// but each is still exact after insignificant whitespace, identifier quoting,
// and comments are removed.
func ownerMigrationSourceShapeDefinitions(ctx context.Context) (map[string]map[string]struct{}, error) {
	layouts := [][]string{
		{ownerMigrationLegacySchema, identitySchema},
		{ownerMigrationLegacySchema, ownerMigrationHistoricalIdentitySchema},
	}
	expected := map[string]map[string]struct{}{}
	for _, schema := range layouts {
		reference, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			return nil, fmt.Errorf("owner migration: create source schema reference: %w", err)
		}
		reference.SetMaxOpenConns(1)
		for _, statement := range schema {
			if _, err := reference.ExecContext(ctx, statement); err != nil {
				reference.Close()
				return nil, fmt.Errorf("owner migration: create source schema reference: %w", err)
			}
		}
		definitions, err := migrationSchemaDefinitions(ctx, reference)
		reference.Close()
		if err != nil {
			return nil, fmt.Errorf("owner migration: inspect source schema reference: %w", err)
		}
		for key, definition := range definitions {
			if expected[key] == nil {
				expected[key] = map[string]struct{}{}
			}
			expected[key][definition] = struct{}{}
		}
	}
	return expected, nil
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
	definitions := map[string]string{}
	var tableNames []string
	for rows.Next() {
		var objectType, name, ddl string
		if err := rows.Scan(&objectType, &name, &ddl); err != nil {
			rows.Close()
			return nil, err
		}
		definitions[asciiLower(objectType)+":"+asciiLower(name)] = normalizeMigrationDDL(ddl)
		if objectType == "table" {
			tableNames = append(tableNames, name)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, name := range tableNames {
		metadata, err := migrationTableMetadata(ctx, db, name)
		if err != nil {
			return nil, fmt.Errorf("inspect parsed columns for table %s: %w", safeDiagnosticText(name), err)
		}
		definitions["table:"+asciiLower(name)] += "\x1e" + metadata
	}
	return definitions, nil
}

type migrationColumnMetadata struct {
	Ordinal      int    `json:"ordinal"`
	Name         string `json:"name"`
	DeclaredType string `json:"declared_type"`
	NotNull      int    `json:"not_null"`
	DefaultValid bool   `json:"default_valid"`
	DefaultValue string `json:"default_value"`
	PrimaryKey   int    `json:"primary_key"`
	Hidden       int    `json:"hidden"`
}

// migrationTableMetadata asks SQLite to parse each table definition. This is
// independent evidence for column affinity, nullability, defaults, key order,
// and generated/hidden state. It closes the ambiguity left by normalizing
// identifier quote style in DDL text: for example, TEXT "not" NULL and TEXT
// NOT NULL have different parsed type and nullability even though their word
// tokens are otherwise identical.
func migrationTableMetadata(ctx context.Context, db migrationSchemaQuerier, table string) (string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT cid, name, type, "notnull", dflt_value, pk, hidden
		FROM pragma_table_xinfo(?)
		ORDER BY cid`, table)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var columns []migrationColumnMetadata
	for rows.Next() {
		var column migrationColumnMetadata
		var defaultValue sql.NullString
		if err := rows.Scan(&column.Ordinal, &column.Name, &column.DeclaredType, &column.NotNull,
			&defaultValue, &column.PrimaryKey, &column.Hidden); err != nil {
			return "", err
		}
		column.Name = asciiLower(column.Name)
		column.DeclaredType = normalizeMigrationMetadataSQL(column.DeclaredType)
		column.DefaultValid = defaultValue.Valid
		if defaultValue.Valid {
			column.DefaultValue = normalizeMigrationMetadataSQL(defaultValue.String)
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	encoded, err := json.Marshal(columns)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func normalizeMigrationMetadataSQL(value string) string {
	tokens := migrationDDLTokens(value)
	parts := make([]string, len(tokens))
	for i, token := range tokens {
		kind := "u:"
		if token.quoted {
			kind = "q:"
		}
		parts[i] = kind + token.text
	}
	return strings.Join(parts, "\x1f")
}

func normalizeMigrationDDL(value string) string {
	tokens := migrationDDLTokens(value)
	if guard := migrationCreateGuardIndex(tokens); guard >= 0 {
		tokens = append(tokens[:guard], tokens[guard+3:]...)
	}
	// A separator prevents token-boundary changes ("integer primary" versus
	// "integerprimary") from comparing equal while still ignoring formatting.
	parts := make([]string, len(tokens))
	for i, token := range tokens {
		parts[i] = token.text
	}
	return strings.Join(parts, "\x1f")
}

type migrationDDLToken struct {
	text   string
	quoted bool
}

// migrationCreateGuardIndex recognizes only SQLite's optional CREATE guard.
// Token text elsewhere in the definition is schema content, even when three
// quoted identifiers happen to spell "if", "not", and "exists".
func migrationCreateGuardIndex(tokens []migrationDDLToken) int {
	if len(tokens) < 5 || !tokens[0].keyword("create") {
		return -1
	}
	i := 1
	if i < len(tokens) && tokens[i].keyword("unique") {
		i++
	}
	if i >= len(tokens) || !(tokens[i].keyword("table") || tokens[i].keyword("index") ||
		tokens[i].keyword("trigger") || tokens[i].keyword("view")) {
		return -1
	}
	i++
	if i+2 < len(tokens) && tokens[i].keyword("if") && tokens[i+1].keyword("not") && tokens[i+2].keyword("exists") {
		return i
	}
	return -1
}

func (t migrationDDLToken) keyword(value string) bool { return !t.quoted && t.text == value }

// migrationDDLTokens ignores SQLite's insignificant formatting and identifier
// quote style without ever rewriting a quoted string literal. String contents
// are part of CHECK/default semantics, so changing their case or whitespace
// must make the supported source shape compare different.
func migrationDDLTokens(value string) []migrationDDLToken {
	var tokens []migrationDDLToken
	for i := 0; i < len(value); {
		r := rune(value[i])
		size := 1
		if r >= utf8.RuneSelf {
			decoded, decodedSize := utf8.DecodeRuneInString(value[i:])
			r = decoded
			size = decodedSize
			if unicode.IsSpace(r) {
				i += decodedSize
				continue
			}
		}
		if unicode.IsSpace(r) {
			i++
			continue
		}
		// Schema comments are not part of SQLite's parsed definition. Historical
		// v7 journals retain explanatory comments in sqlite_master, while later
		// references do not, so compare the SQL SQLite executes rather than its
		// source commentary.
		if i+1 < len(value) && value[i] == '-' && value[i+1] == '-' {
			i += 2
			for i < len(value) && value[i] != '\n' && value[i] != '\r' {
				i++
			}
			continue
		}
		if i+1 < len(value) && value[i] == '/' && value[i+1] == '*' {
			i += 2
			for i+1 < len(value) && !(value[i] == '*' && value[i+1] == '/') {
				i++
			}
			if i+1 < len(value) {
				i += 2
			}
			continue
		}
		if value[i] == '\'' {
			start := i
			i++
			for i < len(value) {
				if value[i] != '\'' {
					i++
					continue
				}
				i++
				if i < len(value) && value[i] == '\'' {
					i++
					continue
				}
				break
			}
			tokens = append(tokens, migrationDDLToken{text: value[start:i], quoted: true})
			continue
		}
		if value[i] == '"' || value[i] == '`' || value[i] == '[' {
			open := value[i]
			close := open
			if open == '[' {
				close = ']'
			}
			i++
			var identifier strings.Builder
			for i < len(value) {
				if value[i] == close {
					i++
					if open != '[' && i < len(value) && value[i] == close {
						identifier.WriteByte(close)
						i++
						continue
					}
					break
				}
				r, size := utf8.DecodeRuneInString(value[i:])
				identifier.WriteRune(asciiLowerRune(r))
				i += size
			}
			tokens = append(tokens, migrationDDLToken{text: identifier.String(), quoted: true})
			continue
		}
		if isMigrationDDLWordRune(r) {
			var word strings.Builder
			for i < len(value) {
				r, size := utf8.DecodeRuneInString(value[i:])
				if !isMigrationDDLWordRune(r) {
					break
				}
				word.WriteRune(asciiLowerRune(r))
				i += size
			}
			tokens = append(tokens, migrationDDLToken{text: word.String()})
			continue
		}
		tokens = append(tokens, migrationDDLToken{text: string(r)})
		i += size
	}
	return tokens
}

// SQLite recognizes identifier case only in the ASCII range. Keep every
// non-ASCII code point untouched so Unicode-distinct identifiers remain
// distinct during source-shape comparison.
func asciiLower(value string) string {
	var lower strings.Builder
	for _, r := range value {
		lower.WriteRune(asciiLowerRune(r))
	}
	return lower.String()
}

func asciiLowerRune(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}

func isMigrationDDLWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$'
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
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Set("_busy_timeout", "5000")
	u.RawQuery = q.Encode()
	return u.String()
}

type migrationPragmaQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func verifyOwnerMigrationMemoryTempStore(ctx context.Context, db migrationPragmaQuerier, label string) error {
	var tempStore int
	if err := db.QueryRowContext(ctx, "PRAGMA temp_store").Scan(&tempStore); err != nil {
		return fmt.Errorf("owner migration: verify %s temporary storage: %w", label, err)
	}
	if tempStore != 2 {
		return fmt.Errorf("owner migration: %s temporary storage is not memory-only", label)
	}
	return nil
}

func lookupMigrationAccount(ctx context.Context, conn *sql.Conn, id auth.UserID) (*User, error) {
	var out User
	var rawID, status, role string
	err := conn.QueryRowContext(ctx,
		`SELECT user_id, status, role FROM users WHERE user_id = ?`, string(id),
	).Scan(&rawID, &status, &role)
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
			key: func(v []any) string {
				return fmt.Sprintf("(run_id=%s,item_id=%s)", safeDiagnosticValue(v[0]), safeDiagnosticValue(v[1]))
			},
		},
		{
			query: `SELECT d.rowid FROM decisions d LEFT JOIN runs r ON r.run_id=d.run_id WHERE r.run_id IS NULL ORDER BY d.rowid`,
			table: "decisions", reason: "missing run parent",
			key: func(v []any) string { return "rowid=" + safeDiagnosticValue(v[0]) },
		},
		{
			query: `SELECT d.rowid FROM decisions d LEFT JOIN ge_offers o ON o.uuid=d.offer_uuid WHERE d.offer_uuid IS NOT NULL AND o.uuid IS NULL ORDER BY d.rowid`,
			table: "decisions", reason: "Decision-to-Offer link has no Offer parent",
			key: func(v []any) string { return "rowid=" + safeDiagnosticValue(v[0]) },
		},
		{
			query: `SELECT x.event_id FROM ge_offer_observations x LEFT JOIN ge_offers o ON o.uuid=x.offer_uuid WHERE o.uuid IS NULL ORDER BY x.event_id`,
			table: "ge_offer_observations", reason: "missing Offer parent",
			key: func(v []any) string { return safeDiagnosticValue(v[0]) },
		},
		{
			query: `SELECT x.uuid FROM flip_overrides x LEFT JOIN ge_offers o ON o.uuid=x.uuid WHERE o.uuid IS NULL ORDER BY x.uuid`,
			table: "flip_overrides", reason: "missing Offer parent",
			key: func(v []any) string { return safeDiagnosticValue(v[0]) },
		},
		{
			query: `SELECT x.uuid FROM notified_fills x LEFT JOIN ge_offers o ON o.uuid=x.uuid WHERE o.uuid IS NULL ORDER BY x.uuid`,
			table: "notified_fills", reason: "missing Offer parent",
			key: func(v []any) string { return safeDiagnosticValue(v[0]) },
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
		p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "ge_offers", Key: safeDiagnosticText(id), Reason: "price violates target nonnegative constraint"})
	}
	return rows.Close()
}

func planRunMappings(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	rows, err := conn.QueryContext(ctx, "SELECT run_id, git_sha, semantics, config_json FROM runs ORDER BY run_id")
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
		gitSHA    string
		semantics int64
		signature string
	}
	groups := map[evidenceKey]*evidenceGroup{}
	for rows.Next() {
		var old int64
		var gitSHA, configJSON string
		var semantics int64
		if err := rows.Scan(&old, &gitSHA, &semantics, &configJSON); err != nil {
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
			key := evidenceKey{base: base, gitSHA: gitSHA, semantics: semantics, signature: signature}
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
	if err := rows.Close(); err != nil {
		return fmt.Errorf("owner migration: close run identity rows: %w", err)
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
			matches, err := hasTierSuggestionEvidence(ctx, conn, p.RunMappings[mappingIndex].OldRunID, group.tiers[i])
			if err != nil {
				return err
			}
			if !matches {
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

// hasTierSuggestionEvidence confirms the other durable half of the legacy
// scheduler contract: a scheduler-created run was only written when it had at
// least one Suggestion, and every Suggestion carried that tier's equal buy and
// sell windows. Adjacent IDs and similar config alone are not independent
// evidence that unrelated runs came from one scheduler tick.
func hasTierSuggestionEvidence(ctx context.Context, conn *sql.Conn, runID int64, tierMinutes int) (bool, error) {
	wantWindow := float64(tierMinutes) / 120
	var total, mismatched int64
	err := conn.QueryRowContext(ctx, `
		SELECT count(*), COALESCE(sum(CASE
			WHEN typeof(horizon_hours) NOT IN ('integer', 'real')
			  OR typeof(sell_window_hours) NOT IN ('integer', 'real')
			  OR abs(horizon_hours - ?) > 1e-12
			  OR abs(sell_window_hours - ?) > 1e-12
			THEN 1 ELSE 0 END), 0)
		FROM suggestions WHERE run_id = ?`, wantWindow, wantWindow, runID).Scan(&total, &mismatched)
	if err != nil {
		return false, fmt.Errorf("owner migration: verify run %d tier evidence: %w", runID, err)
	}
	return total > 0 && mismatched == 0, nil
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
	// Replacements allocated during this pass. Kept apart from counts, which
	// answers a different question -- how many source rows spend an id -- and
	// would have to lie about it to double as a reservation set.
	claimed := map[string]struct{}{}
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
			fresh, err := freshDecisionID(counts, claimed)
			if err != nil {
				return err
			}
			p.DecisionMappings = append(p.DecisionMappings, OwnerMigrationDecisionMapping{
				SourceRowID: rowID, OldIDReference: safeDecisionIDReference(old), NewID: fresh, Reason: reason,
			})
		} else {
			p.RetainedDecisionIDs++
		}
	}
	return rows.Err()
}

// freshDecisionID allocates a replacement Decision identifier that neither the
// source's surviving identifiers nor this pass's earlier replacements already
// use, and claims it.
//
// A random UUID colliding with a source identifier is not a realistic risk,
// and the target's per-Account UNIQUE index would roll the conversion back
// rather than merge two Decisions if it ever happened. The claim is here for
// the case this function genuinely can cause: two replacements drawn in one
// pass must not be handed the same id.
func freshDecisionID(source map[string]int64, claimed map[string]struct{}) (string, error) {
	for attempt := 0; attempt < 8; attempt++ {
		fresh, err := uuid.NewRandom()
		if err != nil {
			return "", fmt.Errorf("owner migration: allocate Decision id: %w", err)
		}
		id := fresh.String()
		if _, spent := source[id]; spent {
			continue
		}
		if _, taken := claimed[id]; taken {
			continue
		}
		claimed[id] = struct{}{}
		return id, nil
	}
	return "", errors.New("owner migration: could not allocate an unused Decision id")
}

func safeDecisionIDReference(value string) string {
	if value == "" {
		return "<missing>"
	}
	if parsed, err := uuid.Parse(value); err == nil && len(value) == 36 && strings.EqualFold(parsed.String(), value) {
		return value
	}
	digest := sha256.Sum256([]byte(value))
	return fmt.Sprintf("sha256:%x", digest)
}

func inspectOwnerMigrationDestinations(p *OwnerMigrationPreflight) error {
	sourceResolved, err := resolvePathForAlias(p.JournalPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("owner migration: resolve source aliases: %w", err)
	}
	reserved, err := ownerMigrationReservedSourcePaths(p.JournalPath, sourceResolved)
	if err != nil {
		return fmt.Errorf("owner migration: resolve SQLite source sidecars: %w", err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		path := p.BackupPath + suffix
		if _, err := os.Lstat(path); err == nil {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{
				Table: "destination", Key: "backup" + suffix,
				Reason: "backup SQLite sidecar already exists; choose a new backup path or remove the conflicting artifact safely",
			})
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("owner migration: inspect backup SQLite sidecar %s: %w", suffix, err)
		}
	}
	destinations := []struct {
		label string
		path  string
	}{{"backup", p.BackupPath}, {"report", p.ReportPath}}
	for _, destination := range destinations {
		label, path := destination.label, destination.path
		if _, err := os.Lstat(path); err == nil {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{Table: "destination", Key: label, Reason: "destination already exists; choose a new path"})
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("owner migration: inspect %s destination: %w", label, err)
		}
		resolved, err := resolvePathForAlias(path)
		if err != nil {
			return fmt.Errorf("owner migration: resolve %s destination: %w", label, err)
		}
		if _, unsafe := reserved[filepath.Clean(resolved)]; unsafe {
			p.Blockers = append(p.Blockers, OwnerMigrationBlocker{
				Table: "destination", Key: label,
				Reason: "destination aliases the source journal or a reserved SQLite source sidecar (-wal, -shm, or -journal)",
			})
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

func ownerMigrationReservedSourcePaths(sourcePath, sourceResolved string) (map[string]struct{}, error) {
	reserved := map[string]struct{}{}
	for _, base := range []string{sourcePath, sourceResolved} {
		if base == "" {
			continue
		}
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			candidate := filepath.Clean(base + suffix)
			reserved[candidate] = struct{}{}
			resolved, err := resolvePathForAlias(candidate)
			if err != nil {
				return nil, err
			}
			reserved[filepath.Clean(resolved)] = struct{}{}
		}
	}
	return reserved, nil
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

const (
	ownerMigrationSpaceMarginBytes        = uint64(1 << 20)
	ownerMigrationReportMappingUpperBound = uint64(512)
)

// planOwnerMigrationStorageRequirements names every disk consumer the later
// converter must revalidate. TargetBytes comes from the populated target DDL
// simulation. Before that simulation is possible (for example, on a malformed
// source), two source sizes are used as a deliberately conservative target
// estimate. The source-work allowance covers rollback of the existing file,
// one target copy, one target-sized index/temp copy, and fixed filesystem/report
// overhead. Report mappings are bounded independently so a journal with many
// remapped Decisions cannot hide behind a fixed one-megabyte allowance.
func planOwnerMigrationStorageRequirements(p *OwnerMigrationPreflight) {
	mappingCount := saturatingAdd(uint64(len(p.RunMappings)), uint64(len(p.DecisionMappings)))
	mappingBytes := saturatingMultiply(mappingCount, ownerMigrationReportMappingUpperBound)
	p.ReportRequiredBytes = saturatingAdd(ownerMigrationSpaceMarginBytes, mappingBytes)
	p.BackupRequiredBytes = saturatingAdd(p.SourceBytes, p.ReportRequiredBytes)

	targetBytes := p.TargetBytes
	if targetBytes == 0 {
		targetBytes = saturatingMultiply(p.SourceBytes, 2)
	}
	p.SourceWorkBytes = saturatingAdd(
		ownerMigrationSpaceMarginBytes,
		saturatingAdd(p.SourceBytes, saturatingMultiply(targetBytes, 2)),
	)
	p.RequiredFreeBytes = saturatingAdd(p.BackupRequiredBytes, p.SourceWorkBytes)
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
	if p.SourceVersion == OwnerMigrationSourceVersion && p.SourceShapeAccepted {
		fmt.Fprintf(&b, "source schema: version %d (supported proof-of-concept)\n", p.SourceVersion)
	} else if p.SourceVersion == OwnerMigrationSourceVersion && p.SourceShapeChecked {
		fmt.Fprintf(&b, "source schema: version %d (unsupported shape)\n", p.SourceVersion)
	} else {
		fmt.Fprintf(&b, "source schema: version %d (unsupported)\n", p.SourceVersion)
	}
	fmt.Fprintf(&b, "target schema: version %d (Account-owned)\n", p.TargetVersion)
	fmt.Fprintf(&b, "selected Account ID: %s\n", p.SelectedAccountID)
	if p.Account != nil {
		if recognizedOwnerMigrationAccountState(p.Account.Status, p.Account.Role) {
			fmt.Fprintf(&b, "selected Account state: %s, %s\n", p.Account.Status, p.Account.Role)
		} else {
			b.WriteString("selected Account state: unrecognized stored status or role (target validation will block conversion)\n")
		}
	}
	if p.Account != nil {
		b.WriteString("source identity: existing Account retained; identity records preserved\n")
	} else {
		b.WriteString("source identity: not validated because source schema or selected Account validation did not complete\n")
	}
	fmt.Fprintf(&b, "backup: %s\nreport: %s\n", p.BackupPath, p.ReportPath)
	fmt.Fprintf(&b, "source bytes: %d\nsimulated target bytes: %d\nexternal report allowance bytes: %d\nbackup filesystem required bytes: %d\nsource conversion-work bytes: %d\ncombined same-filesystem required free bytes: %d\nsource filesystem available bytes: %d\nbackup filesystem available bytes: %d\n",
		p.SourceBytes, p.TargetBytes, p.ReportRequiredBytes, p.BackupRequiredBytes,
		p.SourceWorkBytes, p.RequiredFreeBytes, p.SourceAvailableBytes, p.AvailableBytes)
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
		fmt.Fprintf(&b, "  source_rowid=%d old_id=%s new_id=%s reason=%s\n", m.SourceRowID, m.OldIDReference, m.NewID, m.Reason)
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

func recognizedOwnerMigrationAccountState(status auth.Status, role auth.Role) bool {
	validStatus := status == auth.StatusPending || status == auth.StatusActive ||
		status == auth.StatusDeactivated || status == auth.StatusDisabled
	validRole := role == auth.RoleUser || role == auth.RoleAdmin
	return validStatus && validRole
}
