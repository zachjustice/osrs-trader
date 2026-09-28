package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// ownerMigrationLegacyPrefix names the legacy tables while they are being
// drained. They exist only between two statements of one transaction and are
// dropped before it commits, so no committed schema ever carries them: the
// target this converter produces is the fresh schema and nothing else.
const ownerMigrationLegacyPrefix = "owner_migration_legacy_"

// ownerMigrationMaintenanceWaitMS bounds how long execution waits for
// exclusive maintenance access. A converter that waited forever would hang
// behind whatever else holds the file instead of telling the operator to
// stop it. It
// matches the busy timeout the rest of this package opens journals with.
const ownerMigrationMaintenanceWaitMS = 5000

// ownerMigrationPersonalTables are the seven legacy personal tables, in the
// order a conversion may copy them: parents before the rows that reference
// them, so foreign keys hold at every intermediate statement rather than only
// at the end.
var ownerMigrationPersonalTables = []string{
	"runs", "suggestions", "ge_offers", "ge_offer_observations",
	"decisions", "flip_overrides", "notified_fills",
}

// ownerMigrationIdentityTables are the authoritative Account records. Their
// values are copied unchanged into the current identity schema so a supported
// historical v7 layout cannot leave an older constraint behind in the target.
var ownerMigrationIdentityTables = []string{
	"users", "password_credentials", "security_events", "bootstrap_state",
}

// ownerMigrationSourceTables is in parent-before-child order. The converter
// stages every source table so both the personal and identity definitions in
// the committed file are the exact schemas a fresh Open creates.
var ownerMigrationSourceTables = append(
	append([]string{}, ownerMigrationIdentityTables...),
	ownerMigrationPersonalTables...,
)

// OwnerMigrationExecution is one real conversion attempt: what was
// revalidated under maintenance access, where the recovery artifacts are, and
// what the report says happened.
type OwnerMigrationExecution struct {
	Preflight  *OwnerMigrationPreflight
	Report     *OwnerMigrationReport
	ReportPath string
	BackupPath string
}

// ExecuteOwnerMigration converts one supported legacy journal into the
// Account-owned schema, leaving a verified backup and an external report.
//
// The order of operations is the whole design, and each step exists because
// the step after it would otherwise be unrecoverable:
//
//  1. Take exclusive maintenance access on ONE dedicated connection, with a
//     bounded wait, and hold it for the rest of the run. Everything below
//     reads and writes the same protected source, so no writer can slip
//     between the snapshot the backup captures and the rows the conversion
//     reads.
//  2. Repeat every preflight judgement under that protection. An earlier
//     `--dry-run` proves nothing about this moment.
//  3. Create the backup and verify it by reopening it independently. Nothing
//     has changed the source yet, so a failure here is free.
//  4. Convert inside one transaction: rename the legacy tables aside, create
//     the fresh owned schema, copy every row into it, account for all of it,
//     drop the legacy tables, and advance the schema version.
//  5. Persist the report BEFORE commit. Commit is what discards the legacy
//     identities the report maps, so the mapping has to already be durable
//     outside the source when it happens.
//  6. Commit, then finalize the report's status.
//
// A failure anywhere before step 6 leaves the complete legacy journal, and
// says so in the report. A failure after it leaves the complete owned
// journal; a report still reading "prepared" is then a reporting gap, never
// evidence of a rollback.
func ExecuteOwnerMigration(ctx context.Context, journalPath, backupPath string, userID auth.UserID, nowMS int64) (execution *OwnerMigrationExecution, err error) {
	if err := validateOwnerMigrationFaultStage(); err != nil {
		return nil, err
	}
	p, err := newOwnerMigrationPlan(journalPath, backupPath, userID)
	if err != nil {
		return nil, err
	}

	db, conn, err := openOwnerMigrationMaintenance(ctx, p.JournalPath)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	defer conn.Close()

	if err := revalidateOwnerMigrationSource(ctx, conn, p); err != nil {
		return nil, err
	}

	report := newOwnerMigrationReport(p, nowMS)
	reportFile := &ownerMigrationReportFile{path: p.ReportPath}
	if err := createOwnerMigrationBackup(ctx, conn, p, report, reportFile, nowMS); err != nil {
		return nil, err
	}

	execution = &OwnerMigrationExecution{
		Preflight: p, Report: report,
		ReportPath: p.ReportPath, BackupPath: p.BackupPath,
	}
	if err := convertOwnerMigration(ctx, conn, p, report, reportFile, nowMS); err != nil {
		// A failure AFTER the commit is a reporting gap, not a rollback. The
		// prepared evidence on disk already describes a conversion that
		// happened; rewriting it as rolled back here would turn a recoverable
		// interruption into a false record of an untouched source.
		var postCommit *ownerMigrationPostCommitError
		if errors.As(err, &postCommit) {
			return execution, err
		}
		completeOwnerMigrationReport(p, report)
		report.Status = OwnerMigrationStatusRolledBack
		report.StatusDetail = "conversion failed before commit; the source is the complete legacy journal"
		report.FinalizedBy = "converter"
		report.FinalizedAtMS = &nowMS
		if writeErr := reportFile.persist(report); writeErr != nil {
			return execution, fmt.Errorf("%w (and the rolled-back attempt could not be recorded: %v)", err, writeErr)
		}
		return execution, err
	}
	return execution, nil
}

func newOwnerMigrationPlan(journalPath, backupPath string, userID auth.UserID) (*OwnerMigrationPreflight, error) {
	journalAbs, err := filepath.Abs(journalPath)
	if err != nil {
		return nil, fmt.Errorf("owner migration: resolve journal path: %w", err)
	}
	backupAbs, err := filepath.Abs(backupPath)
	if err != nil {
		return nil, fmt.Errorf("owner migration: resolve backup path: %w", err)
	}
	return &OwnerMigrationPreflight{
		JournalPath:       journalAbs,
		BackupPath:        backupAbs,
		ReportPath:        backupAbs + OwnerMigrationReportSuffix,
		SelectedAccountID: userID,
		TargetVersion:     SchemaVersion,
		Counts:            make(map[string]OwnerMigrationCount, len(ownerMigrationTables)),
	}, nil
}

// openOwnerMigrationMaintenance takes the exclusive maintenance access every
// later step depends on.
//
// `PRAGMA locking_mode = EXCLUSIVE` is the load-bearing statement: it makes
// this connection keep the file lock it acquires instead of releasing it at
// each COMMIT. That is what lets the backup (which SQLite refuses to run
// inside a transaction) and the conversion transaction share ONE uninterrupted
// window of exclusive access. Without it there would be a gap between them in
// which another process could write rows the backup does not contain.
//
// The DSN deliberately names no journal mode. Switching a legacy journal to
// WAL is a durable change to its header, and a run that is about to refuse
// this file -- because another writer holds it, or because revalidation finds
// a blocker -- must leave it exactly as it found it.
//
// One hazard is worth naming for anyone editing the steps that run while this
// access is held: POSIX advisory locks belong to a PROCESS, not to a
// descriptor, and closing ANY descriptor on the locked file drops every lock
// this process holds on it. Nothing between here and the final COMMIT may
// open the source journal a second time -- os.Stat and EvalSymlinks are safe
// because they open nothing; an os.ReadFile of the journal would silently
// hand the file back to whatever else is waiting for it.
func openOwnerMigrationMaintenance(ctx context.Context, journalPath string) (*sql.DB, *sql.Conn, error) {
	dsn := fmt.Sprintf("%s?_foreign_keys=on&_busy_timeout=%d&_pragma=temp_store(MEMORY)",
		journalPath, ownerMigrationMaintenanceWaitMS)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("owner migration: open source for maintenance: %w", err)
	}
	// One physical connection, because the exclusive lock, the temporary
	// mapping tables, and the conversion transaction are all properties of a
	// connection rather than of the pool.
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		db.Close()
		return nil, nil, fmt.Errorf("owner migration: connect to source for maintenance: %w", err)
	}
	fail := func(err error) (*sql.DB, *sql.Conn, error) {
		conn.Close()
		db.Close()
		return nil, nil, err
	}
	if err := verifyOwnerMigrationMemoryTempStore(ctx, conn, "maintenance"); err != nil {
		return fail(err)
	}
	var mode string
	if err := conn.QueryRowContext(ctx, "PRAGMA locking_mode = EXCLUSIVE").Scan(&mode); err != nil {
		return fail(fmt.Errorf("owner migration: request exclusive maintenance access: %w", err))
	}
	if !strings.EqualFold(mode, "exclusive") {
		return fail(fmt.Errorf("owner migration: source refused exclusive maintenance access (locking mode is %q)", safeDiagnosticText(mode)))
	}
	// Claim the lock now, while a refusal is still free. In exclusive locking
	// mode the COMMIT does not give it back.
	if _, err := conn.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		if busyError(err) {
			return fail(errors.New("owner migration: another process is using this journal; stop every `flip` command and any other process holding it, then rerun (nothing was changed)"))
		}
		return fail(fmt.Errorf("owner migration: acquire exclusive maintenance access: %w", err))
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fail(fmt.Errorf("owner migration: establish exclusive maintenance access: %w", err))
	}
	// A legacy journal in WAL mode keeps committed rows in its sidecar. Fold
	// them into the main file now, under the lock, so the backup and the
	// conversion read one settled database rather than a file plus a log.
	var journalMode string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		return fail(fmt.Errorf("owner migration: read source journal mode: %w", err))
	}
	if strings.EqualFold(journalMode, "wal") {
		var busy, logFrames, checkpointed int64
		if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
			return fail(fmt.Errorf("owner migration: checkpoint source write-ahead log: %w", err))
		}
		if busy != 0 {
			return fail(errors.New("owner migration: could not checkpoint the source write-ahead log; stop every writer and rerun (nothing was changed)"))
		}
	}
	return db, conn, nil
}

// measureOwnerMigrationSource records the source's on-disk size under the
// maintenance lock, so the free-space plan is computed from the file the
// conversion will actually read rather than from whatever it was during an
// earlier dry run.
func measureOwnerMigrationSource(p *OwnerMigrationPreflight) error {
	info, err := os.Stat(p.JournalPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("owner migration: source journal does not exist: %s", p.JournalPath)
		}
		return fmt.Errorf("owner migration: inspect source journal: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("owner migration: source journal is not a regular file: %s", p.JournalPath)
	}
	p.SourceBytes = uint64(info.Size())
	for _, suffix := range []string{"-wal", "-shm"} {
		if sidecar, err := os.Stat(p.JournalPath + suffix); err == nil && sidecar.Mode().IsRegular() {
			p.SourceBytes = saturatingAdd(p.SourceBytes, uint64(sidecar.Size()))
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("owner migration: inspect source %s sidecar: %w", suffix, err)
		}
	}
	return nil
}

// revalidateOwnerMigrationSource repeats every dry-run judgement against the
// protected source and refuses the conversion unless all of them still pass.
//
// The destination and free-space checks are deliberately made HERE, inside the
// maintenance window, rather than on the way to it. A destination that was
// free a moment ago is not the fact the conversion needs; the fact it needs is
// that the destination is free now, while it holds the source and is about to
// write. (These are all path-metadata calls -- Lstat, Stat, statfs, symlink
// resolution -- none of which opens the source journal, so none of them can
// drop the POSIX lock this window rests on.)
func revalidateOwnerMigrationSource(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	if err := inspectOwnerMigrationDestinations(p); err != nil {
		return err
	}
	if err := measureOwnerMigrationSource(p); err != nil {
		return err
	}
	planOwnerMigrationStorageRequirements(p)
	if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return fmt.Errorf("owner migration: begin revalidation snapshot: %w", err)
	}
	inspectErr := inspectOwnerMigrationSource(ctx, conn, p)
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil && inspectErr == nil {
		return fmt.Errorf("owner migration: end revalidation snapshot: %w", err)
	}
	if inspectErr != nil {
		return inspectErr
	}
	if !p.Ready() {
		return &OwnerMigrationBlockedError{Preflight: p}
	}
	return nil
}

// OwnerMigrationBlockedError reports that revalidation under maintenance
// access found conditions the conversion must not proceed through. It carries
// the whole preflight so the command can print the same operator report a
// `--dry-run` would have produced.
type OwnerMigrationBlockedError struct {
	Preflight *OwnerMigrationPreflight
}

func (e *OwnerMigrationBlockedError) Error() string {
	return fmt.Sprintf("owner migration: revalidation under maintenance access found %d blocker(s); nothing was changed and no recovery artifact was created",
		len(e.Preflight.Blockers))
}

// createOwnerMigrationBackup writes the pre-conversion snapshot and proves it
// is usable before the source is touched.
//
// VACUUM INTO is SQLite's own backup facility and reads through this
// connection's normal read path, so committed write-ahead-log content is part
// of the copy rather than being left behind in a sidecar.
//
// The destination is claimed first, with O_EXCL and owner-only permissions,
// and VACUUM INTO then fills that file in place. Both halves of that matter.
// VACUUM INTO will happily write over an existing non-empty file, so the
// exclusive create -- not SQLite -- is what enforces the rule that a recovery
// artifact is never clobbered, at the instant of writing rather than at the
// instant of checking. And the backup holds the same credential hashes and
// personal records as the source, so being born 0600 is what keeps it private;
// a chmod afterwards would leave a window in which it was not, and setting the
// process umask around the call would reach outside this function to do it.
func createOwnerMigrationBackup(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight, report *OwnerMigrationReport, reportFile *ownerMigrationReportFile, nowMS int64) error {
	claim, err := os.OpenFile(p.BackupPath, os.O_RDWR|os.O_CREATE|os.O_EXCL, journalFileMode)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("owner migration: a recovery artifact already exists at %s; choose a new backup path or move the existing one aside (the source is unchanged)", p.BackupPath)
		}
		return fmt.Errorf("owner migration: claim backup destination: %w (the source is unchanged)", err)
	}
	if err := claim.Close(); err != nil {
		return fmt.Errorf("owner migration: claim backup destination: %w (the source is unchanged)", err)
	}

	// An injected creation failure joins the real one here, so the test seam
	// exercises this function's recovery path rather than bypassing it.
	err = injectedOwnerMigrationFault(ownerMigrationFaultBackupCreate)
	if err == nil {
		_, err = conn.ExecContext(ctx, "VACUUM INTO ?", p.BackupPath)
	}
	if err != nil {
		// Removing this is safe precisely because the O_EXCL above proved the
		// file did not exist a moment ago: it is this run's own leavings.
		if removeErr := os.Remove(p.BackupPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return fmt.Errorf("owner migration: create backup: %w (an unusable partial artifact remains at %s)", err, p.BackupPath)
		}
		return fmt.Errorf("owner migration: create backup: %w (the source is unchanged)", err)
	}
	if err := syncPathAndParent(p.BackupPath); err != nil {
		return fmt.Errorf("owner migration: flush backup to storage: %w", err)
	}

	verification, err := verifyOwnerMigrationBackup(ctx, p)
	if err != nil {
		return err
	}
	report.BackupVerified = verification
	if verification.Verified {
		return nil
	}
	// The unusable artifact stays: deleting a copy of an operator's journal on
	// the strength of a failed check is not this command's call to make. What
	// it can do is leave durable evidence BESIDE it saying why it must not be
	// trusted, so the file is identified by something more lasting than the
	// error text on somebody's terminal.
	completeOwnerMigrationReport(p, report)
	report.Status = OwnerMigrationStatusRolledBack
	report.StatusDetail = "backup verification failed; the backup is unusable and the source is unchanged"
	report.FinalizedBy = "converter"
	report.FinalizedAtMS = &nowMS
	failure := fmt.Errorf("owner migration: the backup at %s is unusable (%s); the source is unchanged. Do not restore it. Retry with a new backup path, or move that artifact and its report aside first",
		p.BackupPath, verification.Detail)
	if writeErr := reportFile.persist(report); writeErr != nil {
		return fmt.Errorf("%w (and the failure could not be recorded: %v)", failure, writeErr)
	}
	return failure
}

// verifyOwnerMigrationBackup reopens the finished artifact as an independent
// database and asks it the questions a restore would: is it the supported
// source schema, does it hold every row, and is SQLite itself satisfied with
// it. Verifying through the connection that wrote it would only prove the
// writer believed itself.
func verifyOwnerMigrationBackup(ctx context.Context, p *OwnerMigrationPreflight) (OwnerMigrationBackupReport, error) {
	out := OwnerMigrationBackupReport{}
	db, err := sql.Open("sqlite", readOnlySQLiteDSN(p.BackupPath))
	if err != nil {
		return out, fmt.Errorf("owner migration: reopen backup for verification: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return out, fmt.Errorf("owner migration: connect to backup for verification: %w", err)
	}
	defer conn.Close()

	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&out.SchemaVersion); err != nil {
		out.Detail = "backup schema version is unreadable"
		return out, nil
	}
	if out.SchemaVersion != OwnerMigrationSourceVersion {
		out.Detail = fmt.Sprintf("backup schema version is %d, not the supported source version %d", out.SchemaVersion, OwnerMigrationSourceVersion)
		return out, nil
	}
	shape := &OwnerMigrationPreflight{}
	if err := inspectOwnerMigrationSourceShape(ctx, conn, shape); err != nil {
		return out, fmt.Errorf("owner migration: inspect backup schema: %w", err)
	}
	out.ShapeMatched = shape.SourceShapeAccepted
	if !out.ShapeMatched {
		out.Detail = "backup does not carry the exact supported source schema"
		return out, nil
	}
	out.CountsMatched = true
	for _, table := range ownerMigrationTables {
		if table == "plugin_devices" {
			continue
		}
		var n int64
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil {
			return out, fmt.Errorf("owner migration: count %s in backup: %w", table, err)
		}
		if n != p.Counts[table].Source {
			out.CountsMatched = false
			out.Detail = fmt.Sprintf("backup holds %d %s rows, the source holds %d", n, table, p.Counts[table].Source)
			return out, nil
		}
	}
	consistency, err := checkDatabaseConsistency(ctx, conn)
	if err != nil {
		return out, fmt.Errorf("owner migration: verify backup consistency: %w", err)
	}
	out.IntegrityCheck, out.ForeignKeyCheck = consistency.IntegrityCheck, consistency.ForeignKeyCheck
	if !consistency.OK() {
		out.Detail = fmt.Sprintf("backup consistency check failed (integrity_check=%s foreign_key_check=%s)", out.IntegrityCheck, out.ForeignKeyCheck)
		return out, nil
	}
	if err := injectedOwnerMigrationFault(ownerMigrationFaultBackupVerify); err != nil {
		out.Detail = "injected backup verification failure"
		return out, nil
	}
	out.Verified = true
	return out, nil
}

// checkDatabaseConsistency runs SQLite's own two whole-database audits and
// renders each as "ok" or a bounded, safe summary.
func checkDatabaseConsistency(ctx context.Context, conn *sql.Conn) (OwnerMigrationIntegrity, error) {
	var out OwnerMigrationIntegrity
	if err := conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&out.IntegrityCheck); err != nil {
		return out, fmt.Errorf("run integrity_check: %w", err)
	}
	if out.IntegrityCheck != "ok" {
		out.IntegrityCheck = "failed"
	}
	rows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return out, fmt.Errorf("run foreign_key_check: %w", err)
	}
	defer rows.Close()
	violations := 0
	for rows.Next() {
		violations++
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("scan foreign_key_check: %w", err)
	}
	out.ForeignKeyCheck = "ok"
	if violations > 0 {
		out.ForeignKeyCheck = fmt.Sprintf("failed (%d violation(s))", violations)
	}
	return out, nil
}

// OK reports whether both whole-database audits passed.
func (i OwnerMigrationIntegrity) OK() bool {
	return i.IntegrityCheck == "ok" && i.ForeignKeyCheck == "ok"
}

// convertOwnerMigration performs the conversion, persists the report, and
// commits -- in that order, and all of the database work in one transaction.
func convertOwnerMigration(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight, report *OwnerMigrationReport, reportFile *ownerMigrationReportFile, nowMS int64) error {
	if err := createOwnerMigrationMaps(ctx, conn); err != nil {
		return err
	}
	defer dropOwnerMigrationMaps(conn)

	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("owner migration: begin conversion: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	if err := renameOwnerMigrationSourceTables(ctx, conn); err != nil {
		return err
	}
	// The index moved with the staged historical security_events table. Free
	// its stable name before identitySchema creates the target counterpart.
	if _, err := conn.ExecContext(ctx, `DROP INDEX security_events_time`); err != nil {
		return fmt.Errorf("owner migration: retire source security-events index: %w", err)
	}
	if _, err := conn.ExecContext(ctx, identitySchema); err != nil {
		return fmt.Errorf("owner migration: create target identity schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, ownedSchema); err != nil {
		return fmt.Errorf("owner migration: create target schema: %w", err)
	}
	// The source v7 file already carries identitySchema's tables (v7 added
	// them), but never browser_sessions, account_actions, or the step-05
	// device/Plugin-credential tables -- those arrived in v9's sessionSchema,
	// v10's actionSchema, and v11's deviceSchema, after this conversion path
	// was written. Applying them here, alongside ownedSchema, is what keeps
	// a converted journal identical to one Open creates fresh (see
	// TestExecuteOwnerMigrationConvertsEveryFactIntoTheFreshTargetSchema).
	// Every later additive table belongs in this list for the same reason.
	if _, err := conn.ExecContext(ctx, sessionSchema); err != nil {
		return fmt.Errorf("owner migration: create session schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, actionSchema); err != nil {
		return fmt.Errorf("owner migration: create action schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, deviceSchema); err != nil {
		return fmt.Errorf("owner migration: create device schema: %w", err)
	}
	if _, err := conn.ExecContext(ctx, pluginAuthorizationSchema); err != nil {
		return fmt.Errorf("owner migration: create plugin authorization schema: %w", err)
	}
	if err := injectedOwnerMigrationFault(ownerMigrationFaultTargetCreated); err != nil {
		return err
	}
	if err := copyOwnerMigrationIdentityRows(ctx, conn); err != nil {
		return err
	}
	if err := copyOwnerMigrationRows(ctx, conn, p); err != nil {
		return err
	}
	if err := validateOwnerMigrationConversion(ctx, conn, p); err != nil {
		return err
	}
	if err := injectedOwnerMigrationFault(ownerMigrationFaultBeforeReplacement); err != nil {
		return err
	}
	if err := dropOwnerMigrationSourceTables(ctx, conn); err != nil {
		return err
	}
	if err := injectedOwnerMigrationFault(ownerMigrationFaultAfterReplacement); err != nil {
		return err
	}
	if err := injectedOwnerMigrationFault(ownerMigrationFaultFinalValidation); err != nil {
		return err
	}
	consistency, err := checkDatabaseConsistency(ctx, conn)
	if err != nil {
		return fmt.Errorf("owner migration: %w", err)
	}
	report.TargetIntegrity = consistency
	if !consistency.OK() {
		return fmt.Errorf("owner migration: converted journal failed its final consistency check (integrity_check=%s foreign_key_check=%s); the conversion was rolled back",
			consistency.IntegrityCheck, consistency.ForeignKeyCheck)
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion)); err != nil {
		return fmt.Errorf("owner migration: advance schema version: %w", err)
	}

	// Commit is the moment the legacy identities stop existing. The mapping
	// that explains them has to be durable outside the source first, or a
	// crash immediately afterwards would leave rows nobody can trace back.
	completeOwnerMigrationReport(p, report)
	report.Status = OwnerMigrationStatusPrepared
	report.StatusDetail = "conversion validated and ready to commit"
	if err := injectedOwnerMigrationFault(ownerMigrationFaultReportPrepare); err != nil {
		return err
	}
	if err := reportFile.persist(report); err != nil {
		return fmt.Errorf("owner migration: could not persist recovery evidence before commit, so the conversion was rolled back: %w", err)
	}

	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("owner migration: commit conversion: %w", err)
	}
	committed = true
	interruptOwnerMigrationIfRequested(ownerMigrationFaultInterruptAfterCommit)

	finalized := report.Status
	report.Status = OwnerMigrationStatusCommitted
	report.StatusDetail = "conversion committed; the source is the Account-owned journal"
	report.FinalizedBy = "converter"
	report.FinalizedAtMS = &nowMS
	err = injectedOwnerMigrationFault(ownerMigrationFaultReportFinalize)
	if err == nil {
		err = reportFile.persist(report)
	}
	if err != nil {
		// Say what is true on disk rather than what this struct now holds:
		// the report file is still the prepared one.
		report.Status = finalized
		report.StatusDetail = "conversion committed, but the report was not finalized; finish it from the durable evidence"
		report.FinalizedBy = ""
		report.FinalizedAtMS = nil
		return &ownerMigrationPostCommitError{BackupPath: p.BackupPath, Cause: err}
	}
	return nil
}

// ownerMigrationPostCommitError reports a failure that happened after the
// conversion committed. It exists so the caller can tell a rollback (rewrite
// the report as rolled back) apart from a reporting gap (leave the prepared
// evidence exactly where it is, and tell the operator how to finish it).
type ownerMigrationPostCommitError struct {
	BackupPath string
	Cause      error
}

func (e *ownerMigrationPostCommitError) Error() string {
	return fmt.Sprintf("owner migration: the conversion COMMITTED, but its report could not be finalized: %v. "+
		"The source is the converted journal -- do not rerun the conversion. Finish the report from its durable evidence:\n"+
		"    flip accounts migrate-owner --backup %s --finish-report", e.Cause, e.BackupPath)
}

func (e *ownerMigrationPostCommitError) Unwrap() error { return e.Cause }

// createOwnerMigrationMaps builds the two identity translations the copy
// needs. They are TEMP tables: they live in this connection's in-memory
// temporary database, never in journal.db, so the converted journal gains no
// table that remembers a legacy identifier.
func createOwnerMigrationMaps(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, `
		CREATE TEMP TABLE owner_migration_run_map (
		    old_run_id INTEGER PRIMARY KEY,
		    new_run_id INTEGER NOT NULL
		);
		CREATE TEMP TABLE owner_migration_decision_map (
		    source_row_id INTEGER PRIMARY KEY,
		    new_decision_id TEXT NOT NULL
		);`)
	if err != nil {
		return fmt.Errorf("owner migration: create identity mapping tables: %w", err)
	}
	return nil
}

func dropOwnerMigrationMaps(conn *sql.Conn) {
	_, _ = conn.ExecContext(context.Background(),
		`DROP TABLE IF EXISTS temp.owner_migration_run_map;
		 DROP TABLE IF EXISTS temp.owner_migration_decision_map;`)
}

// renameOwnerMigrationSourceTables moves every source table aside so the
// fresh identity and owned schemas can be created under their real names.
//
// SQLite rewrites the references between renamed tables as it goes, so the
// legacy set stays internally consistent and foreign keys remain enforced for
// the whole transaction. The alternative -- copying into differently named
// target tables and renaming them afterwards -- would leave the committed
// schema carrying SQLite's rewritten DDL rather than the exact text a fresh
// journal is created from.
func renameOwnerMigrationSourceTables(ctx context.Context, conn *sql.Conn) error {
	for _, table := range ownerMigrationSourceTables {
		statement := fmt.Sprintf(`ALTER TABLE "%s" RENAME TO "%s%s"`, table, ownerMigrationLegacyPrefix, table)
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("owner migration: set %s aside for conversion: %w", table, err)
		}
	}
	return nil
}

func dropOwnerMigrationSourceTables(ctx context.Context, conn *sql.Conn) error {
	// Reverse order: children before the parents they reference, so no drop
	// is performed against a table something still points at.
	for i := len(ownerMigrationSourceTables) - 1; i >= 0; i-- {
		table := ownerMigrationLegacyPrefix + ownerMigrationSourceTables[i]
		if _, err := conn.ExecContext(ctx, fmt.Sprintf(`DROP TABLE "%s"`, table)); err != nil {
			return fmt.Errorf("owner migration: retire source %s: %w", ownerMigrationSourceTables[i], err)
		}
	}
	return nil
}

func legacyTable(name string) string { return `"` + ownerMigrationLegacyPrefix + name + `"` }

// copyOwnerMigrationIdentityRows preserves the Account records before the
// personal rows need their selected owner. This is a structural rewrite only:
// preflight has already inserted the same values into the current identity
// schema in memory, and conversion copies every column unchanged.
func copyOwnerMigrationIdentityRows(ctx context.Context, conn *sql.Conn) error {
	for _, table := range ownerMigrationIdentityTables {
		columns := ownerMigrationSourceColumns[table]
		quoted := make([]string, len(columns))
		for i, column := range columns {
			quoted[i] = `"` + column + `"`
		}
		statement := fmt.Sprintf(`INSERT INTO "%s" (%s) SELECT %s FROM %s`,
			table, strings.Join(quoted, ", "), strings.Join(quoted, ", "), legacyTable(table))
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("owner migration: preserve identity %s: %w", table, err)
		}
	}
	return nil
}

// copyOwnerMigrationRows moves every legacy personal row into the owned
// schema under the selected Account.
//
// Runs go first and one at a time, because their target identities come from
// the target's own allocator rather than from the legacy ids: that is what
// makes an imported run indistinguishable from one this schema allocated
// itself. Everything that references a run is then copied set-wise through the
// recorded mapping.
func copyOwnerMigrationRows(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	owner := string(p.Account.UserID)

	insertRun, err := conn.PrepareContext(ctx, `
		INSERT INTO runs (user_id, created_at_ms, score_generated_at_ms, source,
		                  git_sha, semantics, config_json)
		SELECT ?, ?, ?, ?, git_sha, semantics, config_json
		FROM `+legacyTable("runs")+` WHERE run_id = ?`)
	if err != nil {
		return fmt.Errorf("owner migration: prepare run import: %w", err)
	}
	defer insertRun.Close()
	mapRun, err := conn.PrepareContext(ctx,
		`INSERT INTO temp.owner_migration_run_map (old_run_id, new_run_id) VALUES (?, ?)`)
	if err != nil {
		return fmt.Errorf("owner migration: prepare run mapping: %w", err)
	}
	defer mapRun.Close()

	for i := range p.RunMappings {
		mapping := &p.RunMappings[i]
		result, err := insertRun.ExecContext(ctx, owner, mapping.CreatedAtMS,
			mapping.ScoreGeneratedMS, SourceImport, mapping.OldRunID)
		if err != nil {
			return fmt.Errorf("owner migration: import run %d: %w", mapping.OldRunID, err)
		}
		allocated, err := result.LastInsertId()
		if err != nil {
			return fmt.Errorf("owner migration: read allocated run identity: %w", err)
		}
		if allocated <= 0 || allocated > MaxSafeInteger {
			return fmt.Errorf("owner migration: allocated run identity %d is outside the supported range", allocated)
		}
		mapping.NewRunID = allocated
		if _, err := mapRun.ExecContext(ctx, mapping.OldRunID, allocated); err != nil {
			return fmt.Errorf("owner migration: record run mapping for %d: %w", mapping.OldRunID, err)
		}
	}
	if err := injectedOwnerMigrationFault(ownerMigrationFaultCopying); err != nil {
		return err
	}

	mapDecision, err := conn.PrepareContext(ctx,
		`INSERT INTO temp.owner_migration_decision_map (source_row_id, new_decision_id) VALUES (?, ?)`)
	if err != nil {
		return fmt.Errorf("owner migration: prepare Decision mapping: %w", err)
	}
	defer mapDecision.Close()
	for _, mapping := range p.DecisionMappings {
		if _, err := mapDecision.ExecContext(ctx, mapping.SourceRowID, mapping.NewID); err != nil {
			return fmt.Errorf("owner migration: record Decision mapping: %w", err)
		}
	}

	// Each statement below is one table's complete conversion contract:
	// ownership, the normalized unit, and the honest null for a fact the
	// legacy record never held.
	statements := []struct {
		table     string
		statement string
	}{
		{"suggestions", `
			INSERT INTO suggestions (user_id, run_id, item_id, name, buy_price, sell_price,
			    qty, net_unit, e_profit, p_buy, p_sell, p_buy_lcb, p_sell_lcb, ess_buy,
			    ess_sell, q, horizon_hours, sell_window_hours, expected_hold_h, expected_buy_wait_h)
			SELECT ?, m.new_run_id, s.item_id, s.name, s.buy_price, s.sell_price,
			    s.qty, s.net_unit, s.e_profit, s.p_buy, s.p_sell, s.p_buy_lcb, s.p_sell_lcb,
			    s.ess_buy, s.ess_sell, s.q, s.horizon_hours, s.sell_window_hours,
			    s.expected_hold_h, s.expected_buy_wait_h
			FROM ` + legacyTable("suggestions") + ` s
			JOIN temp.owner_migration_run_map m ON m.old_run_id = s.run_id`},
		{"ge_offers", `
			INSERT INTO ge_offers (user_id, uuid, device_id, item_id, item_name, is_buy,
			    price, qty_filled, qty_total, slot, state, completed_at_ms, posted_at_ms,
			    imported_at_ms, spent)
			SELECT ?, o.uuid, NULL, o.item_id, o.item_name, o.is_buy,
			    o.price, o.qty_filled, o.qty_total, o.slot, o.state, o.completed_at_ms,
			    o.posted_at_ms, o.imported_at * 1000, o.spent
			FROM ` + legacyTable("ge_offers") + ` o`},
		{"ge_offer_observations", `
			INSERT INTO ge_offer_observations (user_id, event_id, device_id, offer_uuid,
			    offer_seq, observed_at_ms, qty_filled, spent, state, kind, imported_at_ms)
			SELECT ?, x.event_id, NULL, x.offer_uuid, x.offer_seq, x.observed_at_ms,
			    x.qty_filled, x.spent, x.state, x.kind, x.imported_at * 1000
			FROM ` + legacyTable("ge_offer_observations") + ` x`},
		{"decisions", `
			INSERT INTO decisions (user_id, device_id, decided_at_ms, run_id, item_id,
			    action, buy, sell, qty, net_unit, offer_uuid, decision_id)
			SELECT ?, NULL, d.decided_at, m.new_run_id, d.item_id, d.action, d.buy,
			    d.sell, d.qty, d.net_unit, d.offer_uuid,
			    COALESCE(f.new_decision_id, d.decision_id)
			FROM ` + legacyTable("decisions") + ` d
			JOIN temp.owner_migration_run_map m ON m.old_run_id = d.run_id
			LEFT JOIN temp.owner_migration_decision_map f ON f.source_row_id = d.rowid
			ORDER BY d.rowid`},
		{"flip_overrides", `
			INSERT INTO flip_overrides (user_id, uuid, override, updated_at_ms)
			SELECT ?, v.uuid, v.override, v.updated_at * 1000
			FROM ` + legacyTable("flip_overrides") + ` v`},
		{"notified_fills", `
			INSERT INTO notified_fills (user_id, uuid, notified_at_ms)
			SELECT ?, n.uuid, n.notified_at * 1000
			FROM ` + legacyTable("notified_fills") + ` n`},
	}
	for _, s := range statements {
		if _, err := conn.ExecContext(ctx, s.statement, owner); err != nil {
			return fmt.Errorf("owner migration: import %s: %w", s.table, err)
		}
	}
	return nil
}

// validateOwnerMigrationConversion proves, while the legacy tables are still
// present to be compared against, that the target holds exactly the source's
// record under exactly the selected owner.
//
// The target's own constraints already refused anything malformed during the
// copy. What they cannot notice is a row that never arrived, so this is
// deliberately an accounting check rather than another constraint check.
func validateOwnerMigrationConversion(ctx context.Context, conn *sql.Conn, p *OwnerMigrationPreflight) error {
	owner := string(p.Account.UserID)
	for _, table := range ownerMigrationPersonalTables {
		var source, target int64
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM `+legacyTable(table)).Scan(&source); err != nil {
			return fmt.Errorf("owner migration: recount legacy %s: %w", table, err)
		}
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&target); err != nil {
			return fmt.Errorf("owner migration: count converted %s: %w", table, err)
		}
		if source != target {
			return fmt.Errorf("owner migration: %s converted %d of %d rows; the conversion was rolled back", table, target, source)
		}
		if source != p.Counts[table].Source {
			return fmt.Errorf("owner migration: %s changed from %d to %d rows under maintenance access; the conversion was rolled back",
				table, p.Counts[table].Source, source)
		}
		count := p.Counts[table]
		count.Target = target
		p.Counts[table] = count

		var foreign int64
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM "`+table+`" WHERE user_id <> ?`, owner).Scan(&foreign); err != nil {
			return fmt.Errorf("owner migration: verify %s ownership: %w", table, err)
		}
		if foreign != 0 {
			return fmt.Errorf("owner migration: %d converted %s row(s) are not owned by the selected Account; the conversion was rolled back", foreign, table)
		}
	}
	for _, table := range ownerMigrationIdentityTables {
		var source, target int64
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM `+legacyTable(table)).Scan(&source); err != nil {
			return fmt.Errorf("owner migration: recount source identity %s: %w", table, err)
		}
		if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&target); err != nil {
			return fmt.Errorf("owner migration: count target identity %s: %w", table, err)
		}
		if source != target || source != p.Counts[table].Source {
			return fmt.Errorf("owner migration: identity table %s changed from %d to %d rows; the conversion was rolled back", table, source, target)
		}
	}
	var devices int64
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil {
		return fmt.Errorf("owner migration: count plugin_devices: %w", err)
	}
	if devices != 0 {
		return fmt.Errorf("owner migration: conversion fabricated %d Linked device row(s); the conversion was rolled back", devices)
	}

	// Every mapped relationship, restated as a query rather than trusted to
	// the foreign keys that also enforce it. A composite key cannot notice a
	// run whose mapping silently pointed two source runs at one target id.
	relationships := []struct {
		name  string
		query string
	}{
		{"run identity mapping", `
			SELECT count(*) FROM (
			    SELECT new_run_id FROM temp.owner_migration_run_map
			    GROUP BY new_run_id HAVING count(*) > 1)`},
		{"Suggestion run reference", `
			SELECT count(*) FROM suggestions s
			LEFT JOIN runs r ON r.user_id = s.user_id AND r.run_id = s.run_id
			WHERE r.run_id IS NULL`},
		{"Decision run reference", `
			SELECT count(*) FROM decisions d
			LEFT JOIN runs r ON r.user_id = d.user_id AND r.run_id = d.run_id
			WHERE r.run_id IS NULL`},
		{"Decision Offer reference", `
			SELECT count(*) FROM decisions d
			LEFT JOIN ge_offers o ON o.user_id = d.user_id AND o.uuid = d.offer_uuid
			WHERE d.offer_uuid IS NOT NULL AND o.uuid IS NULL`},
		{"observation Offer reference", `
			SELECT count(*) FROM ge_offer_observations x
			LEFT JOIN ge_offers o ON o.user_id = x.user_id AND o.uuid = x.offer_uuid
			WHERE o.uuid IS NULL`},
		{"override Offer reference", `
			SELECT count(*) FROM flip_overrides v
			LEFT JOIN ge_offers o ON o.user_id = v.user_id AND o.uuid = v.uuid
			WHERE o.uuid IS NULL`},
		{"notification Offer reference", `
			SELECT count(*) FROM notified_fills n
			LEFT JOIN ge_offers o ON o.user_id = n.user_id AND o.uuid = n.uuid
			WHERE o.uuid IS NULL`},
		{"Decision identifier uniqueness", `
			SELECT count(*) FROM (
			    SELECT decision_id FROM decisions
			    GROUP BY user_id, decision_id HAVING count(*) > 1)`},
		{"Linked-device provenance", `
			SELECT (SELECT count(*) FROM ge_offers WHERE device_id IS NOT NULL)
			     + (SELECT count(*) FROM ge_offer_observations WHERE device_id IS NOT NULL)
			     + (SELECT count(*) FROM decisions WHERE device_id IS NOT NULL)`},
	}
	for _, check := range relationships {
		var broken int64
		if err := conn.QueryRowContext(ctx, check.query).Scan(&broken); err != nil {
			return fmt.Errorf("owner migration: verify %s: %w", check.name, err)
		}
		if broken != 0 {
			return fmt.Errorf("owner migration: %s failed on %d row(s); the conversion was rolled back", check.name, broken)
		}
	}
	return nil
}

// newOwnerMigrationReport renders the revalidated plan as the external
// evidence document, before any of it has happened.
func newOwnerMigrationReport(p *OwnerMigrationPreflight, nowMS int64) *OwnerMigrationReport {
	report := &OwnerMigrationReport{
		ReportVersion: OwnerMigrationReportVersion,
		Status:        OwnerMigrationStatusRolledBack,
		StatusDetail:  "attempt did not reach a validated conversion",
		PreparedAtMS:  nowMS,
		JournalPath:   p.JournalPath,
		BackupPath:    p.BackupPath,
		SourceVersion: p.SourceVersion,
		TargetVersion: p.TargetVersion,
		OwnerID:       safeDiagnosticText(string(p.SelectedAccountID)),
		SourceIntegrity: OwnerMigrationIntegrity{
			IntegrityCheck:  consistencyLabel(p.IntegrityChecked, p.IntegrityOK),
			ForeignKeyCheck: consistencyLabel(p.ForeignKeysChecked, p.ForeignKeysOK),
		},
		RetainedDecisionIDs: p.RetainedDecisionIDs,
		ScoreTimeEvidence:   map[string]int{},
		NormalizedUnits: []string{
			"ge_offers.imported_at seconds -> ge_offers.imported_at_ms milliseconds",
			"ge_offer_observations.imported_at seconds -> ge_offer_observations.imported_at_ms milliseconds",
			"flip_overrides.updated_at seconds -> flip_overrides.updated_at_ms milliseconds",
			"notified_fills.notified_at seconds -> notified_fills.notified_at_ms milliseconds",
			"runs.run_id seconds -> runs.created_at_ms milliseconds",
			"decisions.decided_at milliseconds retained exactly",
			"ge_offers and ge_offer_observations event milliseconds retained exactly",
		},
	}
	return report
}

// completeOwnerMigrationReport fills in everything that is only knowable once
// the conversion itself has run: the allocated identities and the final
// per-table accounting.
func completeOwnerMigrationReport(p *OwnerMigrationPreflight, report *OwnerMigrationReport) {
	report.TableCounts = report.TableCounts[:0]
	for _, table := range ownerMigrationTables {
		count := p.Counts[table]
		report.TableCounts = append(report.TableCounts, OwnerMigrationReportCount{
			Table: table, Source: count.Source, Converted: count.Target,
			Unchanged: isOwnerMigrationIdentityTable(table),
		})
	}
	report.RunMappings = report.RunMappings[:0]
	report.ScoreTimeEvidence = map[string]int{}
	report.RecoveredScoreTimes = 0
	for _, mapping := range p.RunMappings {
		report.RunMappings = append(report.RunMappings, OwnerMigrationReportRun{
			SourceRunID: mapping.OldRunID, TargetRunID: mapping.NewRunID,
			CreatedAtMS: mapping.CreatedAtMS, ScoreGeneratedMS: mapping.ScoreGeneratedMS,
			ScoreTimeEvidence: mapping.ScoreTimeEvidence,
		})
		report.ScoreTimeEvidence[mapping.ScoreTimeEvidence]++
		if mapping.ScoreGeneratedMS != nil {
			report.RecoveredScoreTimes++
		}
	}
	report.DecisionMappings = report.DecisionMappings[:0]
	for _, mapping := range p.DecisionMappings {
		report.DecisionMappings = append(report.DecisionMappings, OwnerMigrationReportID{
			SourceRowID: mapping.SourceRowID, OldIDReference: mapping.OldIDReference,
			NewID: mapping.NewID, Reason: mapping.Reason,
		})
	}
	report.RetainedDecisionIDs = p.RetainedDecisionIDs
	report.NullDeviceProvenance = map[string]int64{
		"ge_offers":             p.Counts["ge_offers"].Target,
		"ge_offer_observations": p.Counts["ge_offer_observations"].Target,
		"decisions":             p.Counts["decisions"].Target,
	}
}

func isOwnerMigrationIdentityTable(table string) bool {
	for _, identity := range ownerMigrationIdentityTables {
		if identity == table {
			return true
		}
	}
	return false
}

func consistencyLabel(checked, ok bool) string {
	switch {
	case !checked:
		return "not checked"
	case ok:
		return "ok"
	default:
		return "failed"
	}
}

// FinishOwnerMigrationReport completes a report an interrupted run left in the
// prepared state.
//
// It is a diagnostic, not a second conversion: it opens nothing for writing
// except the report file, and it decides what happened from the one fact that
// cannot lie -- the source journal's schema version. A source still at the
// legacy version never committed; a source at the owned version did. It
// refuses to touch a report that already reached a final status, so a
// successfully converted journal can never be re-described as rolled back.
func FinishOwnerMigrationReport(ctx context.Context, backupPath string, userID auth.UserID, nowMS int64) (*OwnerMigrationReport, string, error) {
	backupAbs, err := filepath.Abs(backupPath)
	if err != nil {
		return nil, "", fmt.Errorf("owner migration: resolve backup path: %w", err)
	}
	reportPath := backupAbs + OwnerMigrationReportSuffix
	report, err := readOwnerMigrationReport(reportPath)
	if err != nil {
		return nil, reportPath, err
	}
	// Compare like with like: the report stores the owner through the same
	// diagnostic-safety filter every other identifier goes through, so the
	// supplied id has to be put through it too before it can match.
	if userID != "" && report.OwnerID != safeDiagnosticText(string(userID)) {
		return nil, reportPath, fmt.Errorf("owner migration: report at %s records a different owner than --user names", reportPath)
	}
	if report.Status != OwnerMigrationStatusPrepared {
		return report, reportPath, fmt.Errorf("owner migration: the report at %s is already %s; it does not need finishing", reportPath, report.Status)
	}

	// Re-verify the backup as part of the diagnosis. Whatever the outcome
	// turns out to be, the operator is about to rely on this artifact -- as
	// the restore path if the attempt rolled back, and as the only copy of
	// the legacy journal if it committed -- so "is it still usable?" is part
	// of the question, not a separate errand.
	report.BackupVerified = recheckOwnerMigrationBackup(ctx, report)

	version, err := readSchemaVersionAsIs(ctx, report.JournalPath)
	if err != nil {
		return report, reportPath, err
	}
	switch version {
	case SchemaVersion:
		report.Status = OwnerMigrationStatusCommitted
		report.StatusDetail = fmt.Sprintf("recovery found the source at schema version %d: the conversion this report describes committed", version)
	case OwnerMigrationSourceVersion:
		report.Status = OwnerMigrationStatusRolledBack
		report.StatusDetail = fmt.Sprintf("recovery found the source still at schema version %d: the conversion this report describes never committed", version)
	default:
		return report, reportPath, fmt.Errorf("owner migration: the source at %s is at schema version %d, which is neither the supported source version %d nor the target version %d; do not modify it and investigate the backup at %s",
			report.JournalPath, version, OwnerMigrationSourceVersion, SchemaVersion, report.BackupPath)
	}
	report.FinalizedBy = "recovery"
	report.FinalizedAtMS = &nowMS
	if err := rewriteOwnerMigrationReport(reportPath, report); err != nil {
		return report, reportPath, err
	}
	return report, reportPath, nil
}

// recheckOwnerMigrationBackup re-runs the backup verification during recovery,
// from the counts the prepared report recorded.
//
// It never fails the recovery: the source's schema version is what establishes
// what happened, and that answer is just as true when the backup has since
// been moved or damaged. An unusable backup is reported, loudly, as its own
// fact -- the operator needs to know their restore path is gone.
func recheckOwnerMigrationBackup(ctx context.Context, report *OwnerMigrationReport) OwnerMigrationBackupReport {
	p := &OwnerMigrationPreflight{
		BackupPath: report.BackupPath,
		Counts:     make(map[string]OwnerMigrationCount, len(report.TableCounts)),
	}
	for _, count := range report.TableCounts {
		p.Counts[count.Table] = OwnerMigrationCount{Source: count.Source}
	}
	if _, err := os.Stat(report.BackupPath); err != nil {
		return OwnerMigrationBackupReport{Detail: "backup is missing or unreadable at the path this report names"}
	}
	verification, err := verifyOwnerMigrationBackup(ctx, p)
	if err != nil {
		return OwnerMigrationBackupReport{Detail: "backup could not be reopened for verification"}
	}
	return verification
}

// readSchemaVersionAsIs reads one database's stored schema version without
// creating it, changing its journal mode, or applying any schema. A recovery
// diagnostic must be able to look at a journal it is not sure about.
func readSchemaVersionAsIs(ctx context.Context, path string) (int, error) {
	if _, err := os.Stat(path); err != nil {
		return 0, fmt.Errorf("owner migration: inspect source journal %s: %w", path, err)
	}
	db, err := sql.Open("sqlite", readOnlySQLiteDSN(path))
	if err != nil {
		return 0, fmt.Errorf("owner migration: open %s read-only: %w", path, err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("owner migration: read schema version of %s: %w", path, err)
	}
	return version, nil
}

// FormatOwnerMigrationExecution renders the operator-facing execution report.
// It repeats the facts the JSON report records, in the same fixed order a
// dry-run uses, so the two can be compared line by line during a rehearsal.
func FormatOwnerMigrationExecution(x *OwnerMigrationExecution) string {
	p, report := x.Preflight, x.Report
	var b strings.Builder
	fmt.Fprintf(&b, "Ownership migration: %s\n", strings.ToUpper(report.Status))
	fmt.Fprintf(&b, "detail: %s\n", report.StatusDetail)
	fmt.Fprintf(&b, "source journal: %s\n", p.JournalPath)
	fmt.Fprintf(&b, "source schema: version %d (supported proof-of-concept)\n", report.SourceVersion)
	fmt.Fprintf(&b, "target schema: version %d (Account-owned)\n", report.TargetVersion)
	fmt.Fprintf(&b, "owner Account ID: %s\n", report.OwnerID)
	fmt.Fprintf(&b, "verified backup: %s\n", p.BackupPath)
	fmt.Fprintf(&b, "conversion report: %s\n", x.ReportPath)
	fmt.Fprintf(&b, "backup verification: verified=%t schema_version=%d shape=%t counts=%t integrity_check=%s foreign_key_check=%s\n",
		report.BackupVerified.Verified, report.BackupVerified.SchemaVersion, report.BackupVerified.ShapeMatched,
		report.BackupVerified.CountsMatched, report.BackupVerified.IntegrityCheck, report.BackupVerified.ForeignKeyCheck)
	fmt.Fprintf(&b, "converted journal: integrity_check=%s foreign_key_check=%s\n",
		report.TargetIntegrity.IntegrityCheck, report.TargetIntegrity.ForeignKeyCheck)
	b.WriteString("converted counts:\n")
	for _, count := range report.TableCounts {
		fmt.Fprintf(&b, "  %s: source=%d converted=%d", count.Table, count.Source, count.Converted)
		if count.Unchanged {
			b.WriteString(" unchanged")
		}
		b.WriteByte('\n')
	}
	b.WriteString("run identity and score-time result:\n")
	for _, mapping := range report.RunMappings {
		score := "unknown"
		if mapping.ScoreGeneratedMS != nil {
			score = fmt.Sprint(*mapping.ScoreGeneratedMS)
		}
		fmt.Fprintf(&b, "  old_run_id=%d new_run_id=%d created_at_ms=%d score_generated_at_ms=%s evidence=%s\n",
			mapping.SourceRunID, mapping.TargetRunID, mapping.CreatedAtMS, score, mapping.ScoreTimeEvidence)
	}
	fmt.Fprintf(&b, "Decision IDs: total=%d retained=%d fresh=%d\n",
		reportedTableCount(report, "decisions"), report.RetainedDecisionIDs, len(report.DecisionMappings))
	b.WriteString("Decision ID result:\n")
	for _, mapping := range report.DecisionMappings {
		fmt.Fprintf(&b, "  source_rowid=%d old_id=%s new_id=%s reason=%s\n",
			mapping.SourceRowID, mapping.OldIDReference, mapping.NewID, mapping.Reason)
	}
	keys := make([]string, 0, len(report.NullDeviceProvenance))
	for table := range report.NullDeviceProvenance {
		keys = append(keys, table)
	}
	sort.Strings(keys)
	b.WriteString("null device provenance:")
	for _, table := range keys {
		fmt.Fprintf(&b, " %s=%d", table, report.NullDeviceProvenance[table])
	}
	b.WriteByte('\n')
	b.WriteString("retain the verified backup: it is the only complete copy of the legacy journal this conversion replaced\n")
	return b.String()
}

// reportedTableCount reads one table's converted count out of the report's
// accounting, tolerating an attempt that failed before there was any.
func reportedTableCount(report *OwnerMigrationReport, table string) int64 {
	for _, count := range report.TableCounts {
		if count.Table == table {
			return count.Converted
		}
	}
	return 0
}

// FormatOwnerMigrationReportStatus renders one line per durable fact a
// recovery check needs from a finished or interrupted attempt.
func FormatOwnerMigrationReportStatus(report *OwnerMigrationReport, reportPath string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Ownership migration report: %s\n", strings.ToUpper(report.Status))
	fmt.Fprintf(&b, "detail: %s\n", report.StatusDetail)
	fmt.Fprintf(&b, "report: %s\n", reportPath)
	fmt.Fprintf(&b, "source journal: %s\n", report.JournalPath)
	fmt.Fprintf(&b, "verified backup: %s\n", report.BackupPath)
	fmt.Fprintf(&b, "owner Account ID: %s\n", report.OwnerID)
	fmt.Fprintf(&b, "backup re-verification: verified=%t schema_version=%d integrity_check=%s foreign_key_check=%s\n",
		report.BackupVerified.Verified, report.BackupVerified.SchemaVersion,
		report.BackupVerified.IntegrityCheck, report.BackupVerified.ForeignKeyCheck)
	if !report.BackupVerified.Verified {
		fmt.Fprintf(&b, "WARNING: the backup is no longer usable (%s); this journal has no verified restore path\n",
			report.BackupVerified.Detail)
	}
	if report.FinalizedBy != "" {
		fmt.Fprintf(&b, "finalized by: %s\n", report.FinalizedBy)
	}
	return b.String()
}

// syncPathAndParent forces a file and the directory entry naming it out to
// storage. A recovery artifact that is only in the page cache is not recovery
// evidence: the very failures it exists for are the ones that lose it.
//
// Only ever call this on an artifact this package is writing. Opening a file
// takes a descriptor, and closing any descriptor on a file drops every POSIX
// lock this process holds on it -- so pointing it at the source journal during
// the maintenance window would quietly hand that journal to another writer.
func syncPathAndParent(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

// syncDirectory forces a directory's entries out to storage, which is what
// makes a rename or a create durable rather than merely visible.
func syncDirectory(dir string) error {
	parent, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("owner migration: flush directory %s: %w", dir, err)
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return fmt.Errorf("owner migration: flush directory %s: %w", dir, err)
	}
	return nil
}
