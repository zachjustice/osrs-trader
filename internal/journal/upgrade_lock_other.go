//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)

package journal

import (
	"errors"
	"fmt"
	"time"
)

// lockUpgrade refuses where there is no flock: the backup-then-upgrade of an
// older journal must be taken by one opener at a time, and without a file lock
// this package cannot promise that across processes. Refusing is the safe
// default -- it is what every older journal got before upgrades existed -- so an
// operator upgrades on Linux or macOS.
func lockUpgrade(journalPath string, _ time.Duration) (func(), error) {
	return nil, fmt.Errorf("journal: upgrading %s needs file locking, which this platform does not provide: %w",
		journalPath, errors.ErrUnsupported)
}
