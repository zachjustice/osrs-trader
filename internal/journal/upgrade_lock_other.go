//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package journal

// lockUpgrade is a no-op where there is no flock: openers of one older journal
// are then ordered only by SQLite's own write lock, which still lets exactly one
// of them run the steps (the others find the journal upgraded) but can leave an
// extra, redundant backup when they race.
func lockUpgrade(string) (func(), error) { return func() {}, nil }
