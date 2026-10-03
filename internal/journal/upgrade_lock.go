package journal

import (
	"errors"
	"fmt"
	"os"
	"time"
)

// lockUpgrade takes an exclusive advisory lock that serializes the openers of
// one older journal -- across processes -- for the length of its backup and
// upgrade, and returns the function that releases it.
//
// It is a lock on a sibling file, journal.db.upgrade-lock, created 0600 the first
// time an older journal is opened and left in place afterwards (an empty file;
// deleting it would race another opener's lock). The operating system releases
// it when the holder exits, however it exits, so there is no stale lock to
// detect. A waiter polls for at most wait and then fails, so a caller that holds
// a lock of its own meanwhile (flip web's journal lock, say) is held for a
// bounded time, never indefinitely behind someone else's backup.
//
// The lock is advisory: it orders openers of THIS package, which is what has to
// be ordered for one of them to take the backup and the rest to find the journal
// upgraded. It does not stop a writer on the old binary, and does not need to:
// the backup is taken outside any SQLite lock, so writers are never blocked by
// it. Where the platform has no file locking (see upgrade_lock_other.go) the
// upgrade of an older journal is refused instead, because the
// one-opener-at-a-time guarantee cannot be given there.
func lockUpgrade(journalPath string, wait time.Duration) (func(), error) {
	if !upgradeLockingSupported {
		return nil, fmt.Errorf("journal: upgrading %s needs file locking, which this platform does not provide: %w",
			journalPath, errors.ErrUnsupported)
	}
	f, err := os.OpenFile(journalPath+upgradeLockSuffix, os.O_RDWR|os.O_CREATE, journalFileMode)
	if err != nil {
		return nil, fmt.Errorf("journal: open the upgrade lock for %s: %w", journalPath, err)
	}
	deadline := time.Now().Add(wait)
	delay := openBusyRetryDelay
	for {
		acquired, err := tryLockFile(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("journal: lock %s for upgrade: %w", journalPath, err)
		}
		if acquired {
			return func() {
				unlockFile(f)
				_ = f.Close()
			}, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			f.Close()
			return nil, fmt.Errorf("journal: another process is upgrading %s; try again shortly", journalPath)
		}
		time.Sleep(min(delay, remaining))
		// Poll quickly at first, then less often: a holder that is backing up a
		// large journal is not going to finish in the next few milliseconds.
		delay = min(delay*2, 250*time.Millisecond)
	}
}
