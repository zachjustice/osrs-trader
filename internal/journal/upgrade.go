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
	"regexp"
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
// initialize (journal.go) holds, on the private pool upgradeJournal opens for it:
// it must not begin, commit or roll back, and it must not set user_version --
// initialize stamps the target version after the last step. Any error rolls the
// whole upgrade back.
//
// Foreign keys are OFF on that connection: that pool is opened without
// foreign_keys and initialize verifies it, which is what makes SQLite's
// documented table-rebuild procedure safe. With them ON, DROP TABLE on a parent
// runs an implicit DELETE whose ON DELETE CASCADE wipes the children, and PRAGMA
// defer_foreign_keys defers only the check, not those actions. initialize runs
// PRAGMA foreign_key_check after the last step and rolls back if a step added a
// violation. Callers' pools, by contrast, have foreign keys ON.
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
	// lockWait bounds how long an opener of an older journal waits for the
	// upgrade lock.
	lockWait time.Duration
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
		lockWait:    defaultUpgradeLockWait,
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

// upgradeLockSuffix names the sibling file lockUpgrade locks.
const upgradeLockSuffix = ".upgrade-lock"

// defaultUpgradeLockWait is how long an opener waits, by default, for another's
// backup and upgrade before giving up. It is generous because the honest outcome
// of waiting is that the opener finds the journal upgraded and proceeds -- the
// right trade for a one-shot command -- while a long-lived server, whose requests
// wait only so long for its open, asks for less (Options.UpgradeLockWait).
const defaultUpgradeLockWait = 30 * time.Second

// upgradeOutcome is what upgrading did, kept even when it failed so
// the caller can say where the backup is.
type upgradeOutcome struct {
	from   int    // the version an upgrade started from; 0 when nothing was upgraded
	backup string // the backup kept for the upgrade, if any
	copied bool   // a full copy of the journal was written, whether or not it was kept
}

// errJournalChanged reports that the journal was upgraded by a process that does
// not take the upgrade lock between an opener's inspection and its copy.
var errJournalChanged = errors.New("journal: the journal changed version while it was being backed up")

// userVersionAt reads a database file's user_version.
func userVersionAt(path string) (int, error) {
	db, err := sql.Open("sqlite", plainDSN(path))
	if err != nil {
		return 0, err
	}
	defer db.Close()
	return userVersionOf(db)
}

// wrap turns a failure that came after the journal was copied into an
// UpgradeError naming the copy that is on disk, if any: opening again would copy
// the journal again, so callers that retry should back off on it. A failure that
// came before anything was copied costs nothing to repeat and stays as it is.
func (o upgradeOutcome) wrap(journalPath string, err error) error {
	var newer *SchemaVersionError
	if err == nil || !o.copied || errors.As(err, &newer) {
		// A journal another binary upgraded past this one is that binary's doing,
		// not a failed upgrade of ours, whatever was copied first.
		return err
	}
	return &UpgradeError{JournalPath: journalPath, BackupPath: o.backup, Err: err}
}

// takeBackup writes a checked backup of the journal at version stored, named
// journal.db.v{old}-pre-v{new}-{UTC timestamp}, and returns its path and whether
// it got as far as reading the journal for a copy (retrying a failure after that
// repeats the cost; a failure before it, such as being unable to create the
// file, costs nothing).
//
// The caller holds the upgrade lock (lockUpgrade), so openers of one old journal
// take turns: one backs it up and the rest find it upgraded, and nothing here has
// to reason about another opener creating or removing backups of the same
// journal. The copy is taken outside any SQLite write lock, so writers are never
// blocked by it; a write between the copy and the upgrade transaction can
// therefore be missing from it, which is accepted -- the backup is a safety net,
// not an exact snapshot.
//
// The copy is reopened once to check it is intact and carries user_version
// stored. One that is not is kept (unless an earlier copy is byte-identical, which
// then stands for it), its path returned with the error, so the operator can
// inspect it. One whose check could not run (a lock) is neither verified nor
// damaged and is removed. A copy identical to an earlier backup of this same
// upgrade is redundant -- VACUUM INTO writes the same bytes for the same content
// whatever the WAL's state -- so it is removed and the earlier one returned: a
// failing upgrade retried by a supervisor or a cron job leaves one backup per
// distinct journal state, not one per attempt. Backups are otherwise never pruned
// automatically.
//
// The copy is created 0600 before SQLite fills it: the journal holds password
// hashes, and VACUUM INTO would otherwise give it the process umask's mode.
func takeBackup(journalPath string, stored int, spec schemaSpec) (path string, copied bool, err error) {
	base := fmt.Sprintf("%s.v%d-pre-v%d-%s", journalPath, stored, spec.version, upgradeClock().UTC().Format("20060102T150405Z"))
	path, err = claimBackupFile(base)
	if err != nil {
		return "", false, fmt.Errorf("journal: create backup of %s: %w", journalPath, err)
	}

	partial := path + partialSuffix
	db, err := sql.Open("sqlite", plainDSN(journalPath))
	if err != nil {
		_ = os.Remove(partial)
		return "", false, fmt.Errorf("journal: back up %s: %w", journalPath, err)
	}
	// A lock held for a moment (a checkpoint, a writer) is waited out.
	attempted := false // whether VACUUM INTO has been tried: only then was the journal read
	err = waitOutContention(func() error {
		// VACUUM INTO refuses a non-empty target, and an attempt that failed
		// partway may have written some of it.
		if err := os.Truncate(partial, 0); err != nil {
			return err
		}
		_, err := db.Exec("VACUUM INTO ?", partial)
		// A lock refused at the start read nothing; any other outcome read (some
		// of) the journal, so repeating it repeats that cost.
		if err == nil || !busyError(err) {
			attempted = true
		}
		return err
	})
	_ = db.Close() // a failed close of the reading connection says nothing about the copy
	if err != nil {
		// Whatever was written is not a backup. The attempt read the journal,
		// though, so repeating it repeats that cost.
		_ = os.Remove(partial)
		return "", attempted, fmt.Errorf("journal: back up %s to %s: %w", journalPath, path, err)
	}
	// Complete: only now does it take its backup name.
	err = finishBackup(partial, path)
	// Only the .partial name was reserved, so an opener that does not take the upgrade
	// lock may have finished a backup under this final name meanwhile: the copy is
	// complete and good, it just needs another name.
	for n := 2; errors.Is(err, fs.ErrExist) && n <= 100; n++ {
		other := fmt.Sprintf("%s-%03d", base, n)
		if err = finishBackup(partial, other); err == nil {
			path = other
		}
	}
	if err != nil {
		_ = os.Remove(partial)
		return "", true, fmt.Errorf("journal: finish the backup of %s at %s: %w", journalPath, path, err)
	}

	version, err := spec.checkBackup(path, stored)
	if err != nil && busyError(err) {
		// The copy is gone and nothing says it was bad, but the whole journal was
		// read to make it: repeating this costs another copy, so it is an
		// UpgradeError (naming no backup) and not a plain error.
		_ = os.Remove(path)
		return "", true, fmt.Errorf("journal: could not check the backup of %s, journal not upgraded: %w", journalPath, err)
	}
	if err != nil {
		path = dedupeBackup(journalPath, stored, spec.version, path)
		return path, true, fmt.Errorf("journal: the backup of %s failed its check, journal not upgraded: %w", journalPath, err)
	}
	if version != stored {
		// Openers of this package cannot upgrade the journal while this one
		// holds the upgrade lock, but a process on a binary that predates the
		// lock can. A real race of that kind leaves the journal at, or beyond,
		// the version the copy carries: the copy is not a backup of what is about
		// to be upgraded, so it is removed and the caller looks again. A copy
		// that disagrees with the journal is damaged, and is evidence.
		current, err := userVersionAt(journalPath)
		if err != nil {
			// Cannot tell a race from damage: the copy is neither verified nor
			// known to be damaged, so it is not kept as either.
			_ = os.Remove(path)
			return "", true, fmt.Errorf("journal: could not read the version of %s to judge its backup, journal not upgraded: %w", journalPath, err)
		}
		if version > stored && version <= current {
			_ = os.Remove(path)
			return "", true, errJournalChanged
		}
		path = dedupeBackup(journalPath, stored, spec.version, path)
		return path, true, fmt.Errorf("journal: the backup of %s reports schema version %d but the journal is at %d, journal not upgraded",
			journalPath, version, current)
	}
	return dedupeBackup(journalPath, stored, spec.version, path), true, nil
}

// dedupeBackup returns the path to keep for the fresh copy at path: an earlier
// identical backup of the same upgrade when there is one (the fresh copy is then
// removed), otherwise path itself. The caller holds the upgrade lock, so
// no other opener is creating or removing backups of this journal meanwhile.
func dedupeBackup(journalPath string, stored, target int, path string) string {
	if twin := identicalEarlierBackup(journalPath, stored, target, path); twin != "" {
		_ = os.Remove(path)
		return twin
	}
	return path
}

// identicalEarlierBackup returns the first backup of the same upgrade, in name
// order, that sorts before fresh and whose bytes equal fresh's, or "". Only same-size files
// are read in full, and any file it cannot read is simply not a match.
func identicalEarlierBackup(journalPath string, stored, target int, fresh string) string {
	dir, name, entries := journalSiblings(journalPath)
	freshInfo, err := os.Stat(fresh)
	if err != nil {
		return ""
	}
	prefix := fmt.Sprintf("%s.v%d-pre-v%d-", name, stored, target)
	freshName := filepath.Base(fresh)
	for _, e := range entries { // ReadDir sorts by name
		// Only an EARLIER name counts as a twin: of any set of identical copies the
		// first is never removed by this rule, so even openers that raced without
		// the upgrade lock cannot delete every one of them.
		if !strings.HasPrefix(e.Name(), prefix) || e.Name() >= freshName || strings.HasSuffix(e.Name(), partialSuffix) {
			continue
		}
		candidate := filepath.Join(dir, e.Name())
		if info, err := os.Stat(candidate); err != nil || info.Size() != freshInfo.Size() {
			continue
		}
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

// journalSiblings lists the directory a journal lives in: the directory, the
// journal's file name, and the entries (sorted by name; none if it cannot be
// read). Everything that looks for a journal's backups and partials goes through
// it, so they all look in the same place.
func journalSiblings(journalPath string) (dir, name string, entries []os.DirEntry) {
	dir, name = filepath.Split(journalPath)
	if dir == "" {
		dir = "."
	}
	entries, _ = os.ReadDir(dir)
	return dir, name, entries
}

// stalePartialAge is how long a *.partial file must have gone unmodified to be
// taken for a crash's leftover. A copy still being written is modified
// continuously, so a file this quiet is not one -- which is what makes the
// cleanup safe whether or not the upgrade lock really excluded every other
// opener (a filesystem can accept a lock without enforcing it).
const stalePartialAge = time.Hour

// removeStalePartials deletes *.partial files, at any version pair, that have not
// been modified for stalePartialAge: copies that died mid-write. A partial file is
// by definition not a backup. (takeBackup also removes the copy it has just made
// when that copy is redundant, unchecked or discarded as raced; see there.)
func removeStalePartials(journalPath string) {
	dir, name, entries := journalSiblings(journalPath)
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), name)
		if !ok || !partialName.MatchString(rest) {
			continue
		}
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > stalePartialAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// partialName matches what follows a journal's file name in the name of one of
// its stranded partial copies: ".v{N}-pre-v{M}-{timestamp}[-{n}].partial".
var partialName = regexp.MustCompile(`^\.v\d+-pre-v\d+-[0-9TZ]+(-\d+)?` + regexp.QuoteMeta(partialSuffix) + `$`)

// finishBackup gives a completed copy its backup name without ever replacing a
// file already at that name: a hard link fails if the name is taken, where a
// rename would silently overwrite someone's finished backup (an opener that
// raced this one without the lock, say). Where hard links are not available it
// falls back to checking and renaming, which narrows that to a check-then-rename
// window rather than closing it: the weaker guarantee only applies on such a
// filesystem and only to openers that raced without the upgrade lock.
func finishBackup(partial, path string) error {
	err := os.Link(partial, path)
	if err == nil {
		// The backup is complete under its final name; a leftover link under the
		// .partial name is harmless (and cleaned up later), not a failed backup.
		_ = os.Remove(partial)
		return nil
	}
	if errors.Is(err, fs.ErrExist) {
		return err
	}
	if _, statErr := os.Lstat(path); statErr == nil {
		return fs.ErrExist
	}
	return os.Rename(partial, path)
}

// partialSuffix marks a copy that VACUUM INTO has not finished writing. A copy
// only gets its backup name once it is complete, so a process killed mid-copy
// leaves a *.partial file -- never something that looks like a backup.
const partialSuffix = ".partial"

// claimBackupFile picks a backup name -- base, or base with a numeric suffix when
// that name is taken -- and reserves it by creating the empty private file
// name+partialSuffix, which is where the copy is written until it is complete. It
// returns the (not yet existing) final name. VACUUM INTO accepts an existing
// empty file as its target.
func claimBackupFile(base string) (string, error) {
	for n := 0; n < 100; n++ {
		path := base
		if n > 0 {
			path = fmt.Sprintf("%s-%03d", base, n+1) // zero-padded: names sort in claim order
		}
		if _, err := os.Lstat(path); err == nil {
			continue // that name is a backup already
		}
		f, err := os.OpenFile(path+partialSuffix, os.O_RDWR|os.O_CREATE|os.O_EXCL, journalFileMode)
		if err == nil {
			if err := f.Close(); err != nil {
				_ = os.Remove(path + partialSuffix)
				return "", err
			}
			return path, nil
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
