//go:build windows

package journal

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// tryLockFile makes one non-blocking attempt at an exclusive LockFileEx on the
// first byte of f.
func tryLockFile(f *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, new(windows.Overlapped))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return false, nil
	}
	// Anything else (a network share or virtual drive answering ERROR_ACCESS_DENIED,
	// ERROR_NOT_SUPPORTED ...): as on Unix, a filesystem that cannot give the lock
	// does not get to refuse the open. The error goes in the notice.
	return false, fmt.Errorf("%w: %v", errLockingUnavailable, err)
}

func unlockFile(f *os.File) {
	_ = windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, new(windows.Overlapped))
}
