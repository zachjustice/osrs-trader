//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package journal

import "os"

// There is no file locking here, so lockUpgrade refuses: the backup-then-upgrade
// of an older journal must be taken by one opener at a time, and without a file
// lock this package cannot promise that across processes. Refusing is the safe
// default -- it is what every older journal got before upgrades existed -- so an
// operator upgrades on Linux, macOS or Windows.
const upgradeLockingSupported = false

func tryLockFile(*os.File) (bool, error) { return false, nil }

func unlockFile(*os.File) {}
