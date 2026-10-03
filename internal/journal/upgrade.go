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
// Foreign keys are OFF on that connection: initialization runs on its own pool
// opened without foreign_keys (see openWith), which is what makes SQLite's
// documented table-rebuild procedure safe. With them ON, DROP TABLE on a parent
// runs an implicit DELETE whose ON DELETE CASCADE wipes the children, and PRAGMA
// defer_foreign_keys defers only the check, not those actions. Open runs PRAGMA
// foreign_key_check after the last step and rolls back if a step added a
// violation.
type upgradeStep struct {
	from int
	run  func(ctx context.Context, conn *sql.Conn) error
}

// upgradeSteps is the ordered list of upgrade steps, ascending by from. The
// first real one is v13 to v14 (upgrade_v14.go); the only journal that had
// needed an upgrade before this mechanism existed was upgraded by hand.
var upgradeSteps = []upgradeStep{
	{from: 13, run: upgradeV13ToV14},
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
	version int
	create  func(ctx context.Context, conn *sql.Conn) error
	steps   []upgradeStep
	// checkBackup reopens a finished copy, requires an intact database, and
	// returns the user_version it carries.
	checkBackup func(path string) (version int, err error)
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

// backupJournal returns a checked backup of the journal at version stored,
// named journal.db.v{old}-pre-v{new}-{UTC timestamp}, and "" when the journal
// turns out to be at another version.
//
// It first looks for one already taken for this same upgrade that is still an
// exact copy: the journal's database and WAL files have not been modified since
// it was written, and it passes its checks again. Reusing it keeps a failing
// upgrade that is retried -- by a supervisor, by a cron job, or by openers that
// raced -- from writing one more full copy of the journal each time. Otherwise
// it writes a VACUUM INTO copy next to the journal and reopens it once to
// check quick_check and user_version. A copy that fails the check is left in
// place for inspection and the upgrade does not proceed. Backups are never
// deleted automatically.
//
// The one exception to keeping a copy is one whose user_version is not stored
// -- another process upgraded the journal between the caller's inspection and
// this copy. That copy is not a backup of what the caller is about to upgrade,
// so it is removed and "" is returned; the caller inspects again and, if
// anything is still to upgrade, backs up the new state.
//
// The copy is created 0600 before SQLite fills it: the journal holds password
// hashes, and VACUUM INTO would otherwise give it the process umask's mode.
// Creating it exclusively also makes concurrent openers of one old journal
// land on different names rather than clobber each other.
func backupJournal(journalPath string, stored int, spec schemaSpec) (string, error) {
	if path := reusableBackup(journalPath, stored, spec); path != "" {
		return path, nil
	}
	base := fmt.Sprintf("%s.v%d-pre-v%d-%s", journalPath, stored, spec.version, upgradeClock().UTC().Format("20060102T150405Z"))
	path, err := claimBackupFile(base)
	if err != nil {
		return "", fmt.Errorf("journal: create backup of %s: %w", journalPath, err)
	}

	db, err := sql.Open("sqlite", plainDSN(journalPath))
	if err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("journal: back up %s: %w", journalPath, err)
	}
	_, err = db.Exec("VACUUM INTO ?", path)
	closeErr := db.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		// Nothing was written that a retry needs; do not leave an empty file
		// that looks like a backup.
		_ = os.Remove(path)
		return "", fmt.Errorf("journal: back up %s to %s: %w", journalPath, path, err)
	}
	version, err := spec.checkBackup(path)
	if err != nil {
		return "", fmt.Errorf("journal: backup %s of %s failed its check, journal not upgraded: %w", path, journalPath, err)
	}
	if version != stored {
		_ = os.Remove(path)
		return "", nil
	}
	return path, nil
}

// reusableBackup returns the newest earlier backup of this same upgrade that is
// still an exact copy of the journal, or "". It is deliberately conservative:
// any doubt -- an unreadable file, a modification time at or after the
// backup's, a failed check -- means "take a new one".
func reusableBackup(journalPath string, stored int, spec schemaSpec) string {
	changed := time.Time{}
	for _, f := range []string{journalPath, journalPath + "-wal"} {
		if info, err := os.Stat(f); err == nil && info.ModTime().After(changed) {
			changed = info.ModTime()
		}
	}
	candidates, err := filepath.Glob(fmt.Sprintf("%s.v%d-pre-v%d-*", journalPath, stored, spec.version))
	if err != nil {
		return ""
	}
	best, bestTime := "", time.Time{}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && info.Size() > 0 && info.ModTime().After(changed) && info.ModTime().After(bestTime) {
			best, bestTime = c, info.ModTime()
		}
	}
	if best == "" {
		return ""
	}
	if version, err := spec.checkBackup(best); err != nil || version != stored {
		return ""
	}
	return best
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

// checkBackup reopens a backup once, requires PRAGMA quick_check to say ok, and
// returns the user_version it carries.
func checkBackup(path string) (int, error) {
	db, err := sql.Open("sqlite", plainDSN(path))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var check string
	if err := db.QueryRow("PRAGMA quick_check").Scan(&check); err != nil {
		return 0, fmt.Errorf("quick_check: %w", err)
	}
	if check != "ok" {
		return 0, fmt.Errorf("quick_check: %s", check)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	return version, nil
}

// plainDSN opens a database file as it is, with a busy timeout and none of the
// journal's own pragmas (no WAL switch, no foreign keys), for inspection and
// backup connections that must not change the file.
func plainDSN(path string) string { return path + "?_busy_timeout=5000" }
