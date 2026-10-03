//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package journal

import "os"

// There is no file locking here: lockUpgrade then lets the upgrade go ahead
// without one (see lockUpgrade for why that is safe).
func tryLockFile(*os.File) (bool, error) { return false, errLockingUnavailable }

func unlockFile(*os.File) {}
