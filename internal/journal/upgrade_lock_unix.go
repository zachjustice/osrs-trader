//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package journal

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// lockUpgrade takes an exclusive advisory lock that serializes the openers of
// one older journal -- across processes -- for the length of its backup and
// upgrade, and returns the function that releases it.
//
// It is a flock on a sibling file, journal.db.upgrade-lock, created 0600 the
// first time an older journal is opened and left in place afterwards (an empty
// file; deleting it would race another opener's lock). The kernel releases it
// when the holder exits, however it exits, so there is no stale lock to detect.
// A waiter polls for at most wait and then fails, so a caller that
// holds a lock of its own meanwhile (flip web's journal lock, say) is held for a
// bounded time, never indefinitely behind someone else's backup.
//
// The lock is advisory: it orders openers of THIS package, which is what has to
// be ordered for one of them to take the backup and the rest to find the journal
// upgraded. It does not stop a writer on the old binary, and does not need to:
// the backup is taken outside any SQLite lock, so writers are never blocked by
// it.
func lockUpgrade(journalPath string, wait time.Duration) (func(), error) {
	f, err := os.OpenFile(journalPath+upgradeLockSuffix, os.O_RDWR|os.O_CREATE, journalFileMode)
	if err != nil {
		return nil, fmt.Errorf("journal: open the upgrade lock for %s: %w", journalPath, err)
	}
	deadline := time.Now().Add(wait)
	delay := openBusyRetryDelay
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			f.Close()
			return nil, fmt.Errorf("journal: lock %s for upgrade: %w", journalPath, err)
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, fmt.Errorf("journal: another process is upgrading %s; try again shortly", journalPath)
		}
		time.Sleep(delay)
		// Poll quickly at first, then less often: a holder that is backing up a
		// large journal is not going to finish in the next few milliseconds.
		delay = min(delay*2, 250*time.Millisecond)
	}
}
