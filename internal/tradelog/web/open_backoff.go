package web

import (
	"errors"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// openBackoff remembers a failed lazy journal open so a request storm does not
// repeat it -- and so repeat an upgrade's full copy of the journal -- on every
// request while the server holds its journal lock.
//
// A failed upgrade (a *journal.UpgradeError: it read the journal to copy it) is
// the costly kind, so consecutive ones back off, 5 seconds doubling to 5 minutes.
// Doubling is also what lets a lock another process holds be noticed soon: the
// first retries come within seconds, while a failure that persists is retried
// only every few minutes. Any other failure costs nothing but the attempt and is
// remembered for the 5-second base, however long a streak is running. That cannot
// bring costly attempts closer together: an attempt only happens once the
// previous failure's cooldown has run out, and a costly attempt always follows
// the last costly one by at least that cooldown plus whatever cheap attempts came
// between. The streak is forgotten streakDecay after the last failed upgrade, so
// an old failure does not lengthen a new one's cooldown.
type openBackoff struct {
	err      error     // the remembered failure
	until    time.Time // err is returned until then
	failures int       // consecutive failed upgrades
	failedAt time.Time // the last failed upgrade
}

const (
	openBaseCooldown = 5 * time.Second
	openMaxCooldown  = 5 * time.Minute
	streakDecay      = 15 * time.Minute
)

// blocked returns the remembered failure while its cooldown lasts, or nil.
func (b *openBackoff) blocked(now time.Time) error {
	if b.err != nil && now.Before(b.until) {
		return b.err
	}
	return nil
}

// record remembers a failed open.
func (b *openBackoff) record(err error, now time.Time) {
	if now.Sub(b.failedAt) > streakDecay {
		b.failures = 0
	}
	cooldown := openBaseCooldown
	var upgradeErr *journal.UpgradeError
	if errors.As(err, &upgradeErr) {
		b.failures++
		b.failedAt = now
		cooldown = cooldownFor(b.failures)
	}
	b.err, b.until = err, now.Add(cooldown)
}

// clear forgets everything after a successful open.
func (b *openBackoff) clear() { *b = openBackoff{} }

// cooldownFor is the cooldown after the given number of consecutive failed
// upgrades.
func cooldownFor(failures int) time.Duration {
	d := openBaseCooldown
	for i := 1; i < failures && d < openMaxCooldown; i++ {
		d *= 2
	}
	return min(d, openMaxCooldown)
}
