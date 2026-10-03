package journal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrUpgradeLocked is wrapped by the error an opener gets when another process
// held the upgrade lock for the whole of its wait: nothing was read or changed,
// and trying again later is the remedy.
var ErrUpgradeLocked = errors.New("journal: upgrade lock is held by another process")

// lockWaitNoticeAfter is how long a waiter for the upgrade lock waits before it
// says it is waiting.
const lockWaitNoticeAfter = time.Second

// enolckRetryFor is how long a run of ENOLCK answers is retried before locking is
// taken to be unavailable on this filesystem.
const enolckRetryFor = time.Second

// errLockingUnavailable is what tryLockFile reports when file locking cannot be
// had here at all (as opposed to being held by someone else).
var errLockingUnavailable = errors.New("journal: file locking is not available")

// errNoLockSpace is ENOLCK: no lock could be had for want of lock resources. It
// is either a permanent answer of the filesystem (NFS without a lock daemon) or
// a transient one (a full kernel table); lockUpgrade retries it for
// enolckRetryFor and only then treats locking as unavailable.
var errNoLockSpace = errors.New("journal: no lock resources")

// lockUpgrade takes an exclusive advisory lock that serializes the openers of
// one older journal -- across processes -- for the length of its backup and
// upgrade, and returns the function that releases it.
//
// It is a lock on a sibling file, journal.db.upgrade-lock, created 0600 the first
// time an older journal is opened and left in place afterwards (an empty file;
// deleting it would race another opener's lock). The operating system releases
// it when the holder exits, however it exits, so there is no stale lock to
// detect. A waiter polls for at most wait and then fails, so a caller with clients
// of its own waiting on it (flip web's requests, say) is held for a bounded
// time, never indefinitely behind someone else's backup.
//
// The lock is advisory: it orders openers of THIS package, which is what has to
// be ordered for one of them to take the backup and the rest to find the journal
// upgraded. It does not stop a writer on the old binary, and does not need to:
// the backup is taken outside any SQLite lock, so writers are never blocked by
// it.
//
// Where a file lock cannot be had -- a platform without one, a filesystem that
// rejects it (some NFS and FUSE mounts), a directory the lock file cannot be
// created in -- the upgrade goes ahead without it rather than refusing. That is
// safe, because correctness never rested on the lock: SQLite's own write lock
// still lets exactly one opener run the steps and the rest find the journal
// upgraded, takeBackup discards a copy another upgrader invalidated and tries
// again, and the dedupe keeps one copy of every identical set. What the lock buys
// is that openers do not duplicate each other's backups; without it they
// occasionally can. held reports whether the lock is held;
// when it is not, unlockedWhy says why, for the operator to be told.
func lockUpgrade(journalPath string, wait time.Duration) (unlock func(), held bool, unlockedWhy string, err error) {
	f, err := os.OpenFile(canonicalPath(journalPath)+upgradeLockSuffix, os.O_RDWR|os.O_CREATE, journalFileMode)
	if err != nil {
		return func() {}, false, "the lock file cannot be created: " + err.Error(), nil
	}
	if wait <= 0 {
		wait = defaultUpgradeLockWait // zero means "unset" here as in Options
	}
	started := time.Now()
	deadline := started.Add(wait)
	delay := openBusyRetryDelay
	told := false
	var noSpaceSince time.Time // when a run of ENOLCK answers began
	for {
		acquired, err := tryLockFile(f)
		if errors.Is(err, errNoLockSpace) {
			if noSpaceSince.IsZero() {
				noSpaceSince = time.Now()
			}
			if remaining := time.Until(deadline); remaining <= 0 {
				f.Close()
				return nil, false, "", fmt.Errorf("journal: no lock resources to lock %s for upgrade; try again shortly: %w", journalPath, ErrUpgradeLocked)
			} else if time.Since(noSpaceSince) < enolckRetryFor {
				time.Sleep(min(delay, remaining))
				delay = min(delay*2, 250*time.Millisecond)
				continue
			}
			err = errLockingUnavailable // it is not going away
		} else {
			noSpaceSince = time.Time{}
		}
		if errors.Is(err, errLockingUnavailable) {
			f.Close()
			why := "file locking is not available here"
			if detail := strings.TrimPrefix(err.Error(), errLockingUnavailable.Error()+": "); detail != err.Error() {
				why += " (" + detail + ")"
			}
			return func() {}, false, why, nil
		}
		if err != nil {
			f.Close()
			return nil, false, "", fmt.Errorf("journal: lock %s for upgrade: %w", journalPath, err)
		}
		if acquired {
			return func() {
				unlockFile(f)
				_ = f.Close()
			}, true, "", nil
		}
		// Say so once the wait is noticeable, not on every ordinary race that
		// resolves in milliseconds.
		if !told && time.Since(started) > lockWaitNoticeAfter {
			told = true
			fmt.Fprintf(upgradeNotice, "journal: waiting for another process to finish upgrading %s\n", journalPath)
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			f.Close()
			return nil, false, "", fmt.Errorf("journal: another process is upgrading %s; try again shortly: %w", journalPath, ErrUpgradeLocked)
		}
		time.Sleep(min(delay, remaining))
		// Poll quickly at first, then less often: a holder that is backing up a
		// large journal is not going to finish in the next few milliseconds.
		delay = min(delay*2, 250*time.Millisecond)
	}
}

// canonicalPath names a journal the same way however it was spelled -- relative
// or absolute, through a symlink or not -- so that every opener of one journal
// derives the same lock file. If the path cannot be resolved (the file does not
// exist yet) the best spelling available is used.
func canonicalPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return path
}
