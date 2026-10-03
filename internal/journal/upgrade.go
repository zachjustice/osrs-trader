package journal

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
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
	// checkBackup reopens a finished copy and returns the user_version it
	// carries. When that is wantVersion it must also require an intact
	// database; a copy at any other version is about to be discarded, so it is
	// not worth scanning.
	checkBackup func(path string, wantVersion int) (version int, err error)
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
// named journal.db.v{old}-pre-v{new}-{UTC timestamp}, or "" when the journal
// turns out to be at another version.
//
// It writes a VACUUM INTO copy next to the journal and reopens it once to check
// that it is intact and carries user_version stored. A copy that fails the
// check is left in place for inspection -- the path is returned with the error,
// so the caller can say where it is -- and the upgrade does not proceed. A copy
// whose user_version is not stored means another process upgraded the journal
// between the caller's inspection and this copy: it is not a backup of what the
// caller is about to upgrade, so it is removed and "" is returned; the caller
// inspects again and, if anything is still to upgrade, backs up the new state.
//
// VACUUM INTO writes the same bytes for the same content whatever the WAL's
// state, so a copy identical to an earlier backup of this same upgrade is
// redundant: it is removed and the earlier one returned. That bounds what a
// failing upgrade retried by a supervisor, a cron job or openers that raced
// leaves on disk to one backup per distinct journal state, with no guess about
// whether the journal changed -- only the bytes decide. Backups are otherwise
// never pruned automatically.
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
	version, err := spec.checkBackup(path, stored)
	if err != nil && busyError(err) {
		// The check could not run, which says nothing about the copy: it is
		// neither verified nor damaged, so it is not kept as either.
		_ = os.Remove(path)
		return "", &copyCompletedError{fmt.Errorf("journal: could not check the backup of %s, journal not upgraded: %w", journalPath, err)}
	}
	if err != nil {
		// The bad copy is evidence, but a second identical one is not.
		path = dedupeBackup(journalPath, stored, spec.version, path)
		return path, fmt.Errorf("journal: backup %s of %s failed its check, journal not upgraded: %w", path, journalPath, err)
	}
	if version != stored {
		// A real race leaves the journal at, or beyond, the version the copy
		// carries (other processes may have gone on to later versions since).
		// A copy that disagrees with the journal is damaged, and is evidence:
		// keep it and refuse, rather than discard it as a race.
		current, err := readUserVersion(journalPath)
		if err != nil {
			path = dedupeBackup(journalPath, stored, spec.version, path)
			return path, fmt.Errorf("journal: backup %s of %s reports schema version %d and the journal's own version could not be read, journal not upgraded: %w",
				path, journalPath, version, err)
		}
		if version <= stored || version > current {
			path = dedupeBackup(journalPath, stored, spec.version, path)
			return path, fmt.Errorf("journal: backup %s of %s reports schema version %d but the journal was at %d and is now at %d, journal not upgraded",
				path, journalPath, version, stored, current)
		}
		_ = os.Remove(path)
		return "", nil
	}
	return dedupeBackup(journalPath, stored, spec.version, path), nil
}

// copyCompletedError marks a backup failure that came after a full copy of the
// journal had been written and read, so retrying it repeats that cost -- as
// opposed to one that failed before copying anything.
type copyCompletedError struct{ error }

func (e *copyCompletedError) Unwrap() error { return e.error }

// dedupeAttempts bounds how often dedupeBackup starts over because the twin it
// found vanished. Past it the fresh copy is simply kept: an extra backup is the
// safe way to lose a race, so the bound on backups is "one per distinct state
// unless openers keep racing", never a missing backup.
const dedupeAttempts = 4

// dedupeBackup returns the path to keep for the fresh copy at path: an earlier
// identical backup of the same upgrade when there is one (the fresh copy is then
// removed), otherwise path itself. This is the one place the rule lives.
//
// The fresh copy is not deleted until the twin it was compared against is
// confirmed to still exist: an opener racing this one may remove that twin the
// moment after the comparison, having found a still earlier identical copy. So
// the fresh copy is first moved aside, under a name that is still an ordinary
// backup of this upgrade (one stranded by a crash is then found, deduped and
// reported like any other), where it stays available as the byte-for-byte
// reference, and is only discarded once the twin is seen to survive. If the twin
// vanished, the copy moves back and the search starts again. The path returned
// names a file that existed after this copy was set aside; openWith checks it
// again immediately before the upgrade transaction.
func dedupeBackup(journalPath string, stored, target int, path string) string {
	for range dedupeAttempts {
		twin := identicalEarlierBackup(journalPath, stored, target, path)
		if twin == "" {
			return path
		}
		aside := path + "-dup"
		if err := os.Rename(path, aside); err != nil {
			return path
		}
		if _, err := os.Stat(twin); err == nil {
			_ = os.Remove(aside)
			return twin
		}
		if err := os.Rename(aside, path); err != nil {
			return aside // still a complete copy, merely under another name
		}
	}
	return path
}

// identicalEarlierBackup returns another backup of the same upgrade whose bytes
// equal those of fresh AND whose name sorts before fresh's, or "": the smallest
// such twin. Names are compared as plain strings, a strict total order, so of
// any set of identical copies the smallest is never removed by this rule however
// many openers race: each one deletes only a copy that has an earlier twin, so
// one always survives. (Names embed a UTC timestamp, so earlier usually also
// means older, but only the order matters.) Any file it cannot read is simply
// not a match.
func identicalEarlierBackup(journalPath string, stored, target int, fresh string) string {
	dir, name := filepath.Split(journalPath)
	if dir == "" {
		dir = "."
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	prefix := fmt.Sprintf("%s.v%d-pre-v%d-", name, stored, target)
	freshInfo, err := os.Stat(fresh)
	if err != nil {
		return ""
	}
	// Earlier same-size twins. Only copies the same size as the fresh one can
	// match, so this reads a file in full only for those; they accumulate only
	// as the journal's content changes between failed attempts.
	var candidates []string
	freshName := filepath.Base(fresh)
	for _, e := range entries {
		candidate := filepath.Join(dir, e.Name())
		// Compare file names, which share a directory, never spelled paths.
		if !strings.HasPrefix(e.Name(), prefix) || e.Name() >= freshName {
			continue
		}
		if info, err := os.Stat(candidate); err != nil || info.Size() != freshInfo.Size() {
			continue
		}
		candidates = append(candidates, candidate)
	}
	// ReadDir sorts by name, so candidates are ascending and the first that
	// matches is the smallest identical twin -- the one that is never itself on
	// its way out -- and the rest need not be read.
	for _, candidate := range candidates {
		if sameBytes(candidate, fresh) {
			return candidate
		}
	}
	return ""
}

// sameBytes reports whether two files have identical contents.
func sameBytes(a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()
	bufA, bufB := make([]byte, 1<<16), make([]byte, 1<<16)
	for {
		na, errA := io.ReadFull(fa, bufA)
		nb, errB := io.ReadFull(fb, bufB)
		if na != nb || !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false
		}
		if errA != nil || errB != nil {
			return errA == errB
		}
	}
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

// checkBackup reopens a backup once and returns its user_version. When that is
// wantVersion it first requires PRAGMA quick_check to say ok; a copy at another
// version is reported without the O(size) scan, since it will be discarded.
func checkBackup(path string, wantVersion int) (int, error) {
	db, err := sql.Open("sqlite", plainDSN(path))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	version, err := userVersionOf(db)
	if err != nil {
		return 0, err
	}
	if version != wantVersion {
		return version, nil
	}
	var check string
	if err := db.QueryRow("PRAGMA quick_check").Scan(&check); err != nil {
		return 0, fmt.Errorf("quick_check: %w", err)
	}
	if check != "ok" {
		return 0, fmt.Errorf("quick_check: %s", check)
	}
	return version, nil
}

// userVersionOf reads PRAGMA user_version from an open database.
func userVersionOf(db *sql.DB) (int, error) {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("read user_version: %w", err)
	}
	return version, nil
}

// readUserVersion opens a database file as plainDSN does and reads its
// user_version.
func readUserVersion(path string) (int, error) {
	db, err := sql.Open("sqlite", plainDSN(path))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	return userVersionOf(db)
}

// plainDSN opens a database file as it is, with a busy timeout and none of the
// journal's own pragmas (no WAL switch, no foreign keys), for inspection and
// backup connections that must not change the file.
func plainDSN(path string) string { return sqliteDSN(path, busyPragma) }

// The DSN pragmas this package uses. modernc.org/sqlite applies them when a
// physical connection opens, so they hold for every connection a pool creates.
const (
	busyPragma = "_busy_timeout=5000"
	walPragma  = "_journal_mode=WAL"
	fkPragma   = "_foreign_keys=on"
)

// sqliteDSN builds a DSN from the bare filesystem path (modernc.org/sqlite does
// not URL-escape it, so it is concatenated rather than put through net/url,
// which would mangle a path containing "/") and query-string pragmas.
func sqliteDSN(path string, pragmas ...string) string {
	return path + "?" + strings.Join(pragmas, "&")
}
