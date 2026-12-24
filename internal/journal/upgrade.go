package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// This file is the whole journal-upgrade mechanism, deliberately the smallest
// one that holds for a single operator with a single journal. The decisions
// and their reasons are recorded in docs/adr/0011-upgrade-journal-on-open.md.
//
// The rules a schema change must follow:
//
//   - Every merged schema change bumps SchemaVersion. A version's schema is
//     never changed in place; TestSchemaGoldenMatchesFreshJournal fails when
//     the fresh schema stops matching testdata/schema_v{SchemaVersion}.sql.
//   - The bump comes with an upgradeStep keyed by the version it upgrades
//     FROM, appended to upgradeSteps, and a new golden file written with
//     `go test ./internal/journal -run TestSchemaGolden -update`. The previous
//     version's golden file stays next to it so TestUpgradeFromPreviousGolden
//     has something to run.
//   - Steps the live journal has already passed may be deleted freely, except
//     the latest step and the previous version's golden file.

// upgradeStep upgrades a journal from one schema version to the next. It is a
// Go function, not a SQL string, so a step can backfill data or rebuild a
// table.
//
// A step runs on the schema connection inside the immediate transaction that
// Open already holds: it must not begin, commit or roll back, and it must not
// set user_version -- Open stamps the target version after the last step.
// Any error rolls the whole upgrade back.
//
// Foreign keys are OFF on that connection for the whole initialization
// (SQLite cannot change PRAGMA foreign_keys inside a transaction), which is
// what makes SQLite's documented table-rebuild procedure safe: with them ON,
// DROP TABLE on a parent runs an implicit DELETE whose ON DELETE CASCADE
// wipes the children, and PRAGMA defer_foreign_keys defers only the check, not
// those actions. Open runs PRAGMA foreign_key_check after the last step and
// rolls back on any violation, then restores foreign_keys ON before the
// connection returns to the pool.
type upgradeStep struct {
	from int
	run  func(ctx context.Context, conn *sql.Conn, env upgradeEnv) error
}

// upgradeEnv is what the opener knows that a step may need and the journal
// file cannot say: the legacy Character mapping that Open was given.
type upgradeEnv struct {
	legacyCharacter *LegacyCharacterMapping
}

// upgradeSteps is the ordered list of upgrade steps, ascending by from. The
// first real one is v13 to v14 (upgrade_v14.go), then v14 to v15
// (upgrade_v15.go), then v15 to v16 (upgrade_v16.go), then v16 to v17
// (upgrade_v17.go), then v17 to v18 (upgrade_v18.go); the only journal that had needed an upgrade before this
// mechanism existed was upgraded by hand.
var upgradeSteps = []upgradeStep{
	{from: 13, run: upgradeV13ToV14},
	{from: 14, run: upgradeV14ToV15},
	{from: 15, run: upgradeV15ToV16},
	{from: 16, run: upgradeV16ToV17},
	{from: 17, run: upgradeV17ToV18},
	{from: 18, run: upgradeV18ToV19},
	{from: 19, run: upgradeV19ToV20},
	{from: 20, run: upgradeV20ToV21},
	{from: 21, run: upgradeV21ToV22},
	{from: 22, run: upgradeV22ToV23},
	{from: 23, run: upgradeV23ToV24},
	{from: 24, run: upgradeV24ToV25},
	{from: 25, run: upgradeV25ToV26},
	{from: 26, run: upgradeV26ToV27},
	{from: 27, run: upgradeV27ToV28},
	{from: 28, run: upgradeV28ToV29},
	{from: 29, run: upgradeV29ToV30},
	{from: 30, run: upgradeV30ToV31},
	{from: 31, run: upgradeV31ToV32},
	{from: 32, run: upgradeV32ToV33},
	{from: 33, run: upgradeV33ToV34},
	{from: 34, run: upgradeV34ToV35},
	{from: 35, run: upgradeV35ToV36},
	{from: 36, run: upgradeV36ToV37},
	{from: 37, run: upgradeV37ToV38},
	{from: 38, run: upgradeV38ToV39},
	{from: 39, run: upgradeV39ToV40},
	{from: 40, run: upgradeV40ToV41},
	{from: 41, run: upgradeV41ToV42},
	{from: 42, run: upgradeV42ToV43},
	{from: 43, run: upgradeV43ToV44},
	{from: 44, run: upgradeV44ToV45},
	{from: 45, run: upgradeV45ToV46},
	{from: 46, run: upgradeV46ToV47},
	{from: 47, run: upgradeV47ToV48},
	{from: 48, run: upgradeV48ToV49},
	{from: 49, run: upgradeV49ToV50},
	{from: 50, run: upgradeV50ToV51},
	{from: 51, run: upgradeV51ToV52},
	{from: 52, run: upgradeV52ToV53},
	{from: 53, run: upgradeV53ToV54},
	{from: 54, run: upgradeV54ToV55},
	{from: 55, run: upgradeV55ToV56},
	{from: 56, run: upgradeV56ToV57},
	{from: 57, run: upgradeV57ToV58},
	{from: 58, run: upgradeV58ToV59},
}

// upgradeNotice and upgradeClock are test seams: package variables rather than
// schemaSpec fields because production Open has exactly one value for each, and
// no test in this package runs in parallel with another Open caller.
//
// upgradeNotice is where Open reports an upgrade. It is stderr so that stdout,
// which commands print machine-readable results on, is unchanged.
var upgradeNotice io.Writer = os.Stderr

// upgradeClock timestamps backup names.
var upgradeClock = time.Now

// schemaSpec is one binary's idea of the schema: the version it creates, how
// it creates it, and the steps that reach it. Open always uses
// productionSchema; tests build others to stand in for a binary one version
// ahead.
type schemaSpec struct {
	version     int
	create      func(ctx context.Context, conn *sql.Conn) error
	steps       []upgradeStep
	checkBackup func(path string, wantVersion int) error
}

func productionSchema() schemaSpec {
	return schemaSpec{
		version:     SchemaVersion,
		create:      createCurrentSchema,
		steps:       upgradeSteps,
		checkBackup: checkBackup,
	}
}

// stepsFrom returns the steps that take a journal at stored to s.version, in
// order, and false when any version on the way has no step.
func (s schemaSpec) stepsFrom(stored int) ([]upgradeStep, bool) {
	var out []upgradeStep
	for v := stored; v < s.version; v++ {
		found := false
		for _, step := range s.steps {
			if step.from == v {
				out = append(out, step)
				found = true
				break
			}
		}
		if !found {
			return nil, false
		}
	}
	return out, true
}

// backupJournal writes a VACUUM INTO copy of the journal next to it, named
// journal.db.v{old}-pre-v{new}-{UTC timestamp}, then reopens the copy to check
// quick_check and user_version. It returns the backup's path. A copy that
// fails either check is left in place for inspection and the upgrade does not
// proceed. Backups are never deleted automatically.
//
// The one exception is a copy that turns out to be of a journal at a version
// other than stored -- another process upgraded it between the caller's
// inspection and this copy. That copy is not a backup of what the caller is
// about to upgrade, so it is removed and "" is returned; the caller inspects
// again and, if anything is still to upgrade, backs up the new state.
//
// The copy is created 0600 before SQLite fills it: the journal holds password
// hashes, and VACUUM INTO would otherwise give it the process umask's mode.
// Creating it exclusively also makes concurrent openers of one old journal
// land on different names rather than clobber each other.
func backupJournal(journalPath string, stored int, spec schemaSpec) (string, error) {
	base := fmt.Sprintf("%s.v%d-pre-v%d-%s", journalPath, stored, spec.version, upgradeClock().UTC().Format("20060102T150405Z"))
	path, err := claimBackupFile(base)
	if err != nil {
		return "", fmt.Errorf("journal: create backup of %s: %w", journalPath, err)
	}

	if err := vacuumInto(context.Background(), journalPath, path); err != nil {
		// Nothing was written that a retry needs; do not leave an empty file
		// that looks like a backup.
		_ = os.Remove(path)
		return "", fmt.Errorf("journal: back up %s to %s: %w", journalPath, path, err)
	}
	raced, err := copiedAtOtherVersion(path, stored)
	if err != nil {
		return "", fmt.Errorf("journal: backup %s of %s failed its check, journal not upgraded: %w", path, journalPath, err)
	}
	if raced {
		_ = os.Remove(path)
		return "", nil
	}
	if err := spec.checkBackup(path, stored); err != nil {
		return "", fmt.Errorf("journal: backup %s of %s failed its check, journal not upgraded: %w", path, journalPath, err)
	}
	return path, nil
}

// vacuumInto writes SQLite's consistent copy of journalPath, committed WAL
// frames included, into the empty file at path. It holds only a read
// transaction, so concurrent writers proceed while it runs.
func vacuumInto(ctx context.Context, journalPath, path string) error {
	db, err := sql.Open("sqlite", journalPath+"?_busy_timeout=5000")
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", path)
	return errors.Join(err, db.Close())
}

// claimBackupFile creates an empty private file at base, or at base with a
// numeric suffix when that name is taken, and returns its path. VACUUM INTO
// accepts an existing empty file as its target.
func claimBackupFile(base string) (string, error) {
	for n := 0; n < 100; n++ {
		path := base
		if n > 0 {
			path = fmt.Sprintf("%s-%d", base, n+1)
		}
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, journalFileMode)
		if err == nil {
			return path, f.Close()
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return "", fmt.Errorf("no free backup name starting %s", filepath.Base(base))
}

// checkBackup reopens a backup and requires PRAGMA quick_check to say ok and
// user_version to equal the version the journal had when it was copied.
func checkBackup(path string, wantVersion int) error {
	return checkBackupContext(context.Background(), path, wantVersion)
}

func checkBackupContext(ctx context.Context, path string, wantVersion int) error {
	db, err := sql.Open("sqlite", path+"?_busy_timeout=5000")
	if err != nil {
		return err
	}
	defer db.Close()
	var check string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&check); err != nil {
		return fmt.Errorf("quick_check: %w", err)
	}
	if check != "ok" {
		return fmt.Errorf("quick_check: %s", check)
	}
	var got int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&got); err != nil {
		return fmt.Errorf("read user_version: %w", err)
	}
	if got != wantVersion {
		return fmt.Errorf("user_version is %d, want %d", got, wantVersion)
	}
	return nil
}

// copiedAtOtherVersion reports whether a fresh copy carries a user_version
// other than the one the journal was inspected at: another process upgraded it
// between this opener's version inspection and its backup.
func copiedAtOtherVersion(path string, inspected int) (bool, error) {
	db, err := sql.Open("sqlite", path+"?_busy_timeout=5000")
	if err != nil {
		return false, err
	}
	defer db.Close()
	var got int
	if err := db.QueryRow("PRAGMA user_version").Scan(&got); err != nil {
		return false, err
	}
	return got != inspected, nil
}

// Legacy retry links discarded the submitted password. They cannot safely
// activate the first registrant's credential under token-only verification.
func upgradeV58ToV59(ctx context.Context, conn *sql.Conn, _ upgradeEnv) error {
	_, err := conn.ExecContext(ctx, `
		ALTER TABLE account_actions ADD COLUMN resend_key TEXT CHECK (resend_key IS NULL OR purpose = 'verify_email');
		ALTER TABLE account_actions ADD COLUMN registration_hash TEXT CHECK (registration_hash IS NULL OR purpose = 'verify_email');
		UPDATE account_actions SET expires_at_ms = created_at_ms
		WHERE purpose = 'verify_email' AND consumed_at_ms IS NULL
		AND user_id IN (SELECT subject_user_id FROM security_events WHERE event_type = 'account.verification_requested'
 AND json_extract(metadata_json, '$.source') = 'registration');`)
	return err
}
