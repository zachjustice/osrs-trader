//go:build windows

package journal

import (
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// lockUpgrade is the Windows counterpart of the flock implementation: an
// exclusive LockFileEx on the first byte of a sibling file,
// journal.db.upgrade-lock, polled for at most wait. Windows releases the lock
// when the holder's handle closes, including when it exits, so it cannot go
// stale either. See upgrade_lock_unix.go for what the lock is for.
func lockUpgrade(journalPath string, wait time.Duration) (func(), error) {
	f, err := os.OpenFile(journalPath+upgradeLockSuffix, os.O_RDWR|os.O_CREATE, journalFileMode)
	if err != nil {
		return nil, fmt.Errorf("journal: open the upgrade lock for %s: %w", journalPath, err)
	}
	handle := windows.Handle(f.Fd())
	deadline := time.Now().Add(wait)
	delay := openBusyRetryDelay
	for {
		overlapped := new(windows.Overlapped)
		err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, overlapped)
		if err == nil {
			return func() {
				_ = windows.UnlockFileEx(handle, 0, 1, 0, new(windows.Overlapped))
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			f.Close()
			return nil, fmt.Errorf("journal: lock %s for upgrade: %w", journalPath, err)
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, fmt.Errorf("journal: another process is upgrading %s; try again shortly", journalPath)
		}
		time.Sleep(delay)
		delay = min(delay*2, 250*time.Millisecond)
	}
}
