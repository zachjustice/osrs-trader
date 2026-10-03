//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package journal

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// tryLockFile makes one non-blocking attempt at an exclusive flock.
func tryLockFile(f *os.File) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EINTR):
			continue // interrupted by a signal: try again
		case errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN):
			return false, nil
		case errors.Is(err, syscall.ENOLCK):
			// NFS without a lock daemon answers this for good; a full kernel lock
			// table answers it for a moment. lockUpgrade tells them apart by how
			// long it lasts.
			return false, errNoLockSpace
		case errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENOTSUP):
			// A filesystem without flock: the upgrade goes ahead unlocked (and says
			// so), which is safe -- see lockUpgrade.
			return false, errLockingUnavailable
		default:
			// Any other errno (FUSE, 9p and WSL mounts answer EINVAL, EPERM, ENODEV
			// ...): the lock only spares openers a redundant backup, and correctness
			// never rested on it, so a filesystem that cannot give it does not get to
			// refuse the open. The errno goes in the notice.
			return false, fmt.Errorf("%w: %v", errLockingUnavailable, err)
		}
	}
}

func unlockFile(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
