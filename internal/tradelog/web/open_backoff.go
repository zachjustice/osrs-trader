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
// only every few minutes. Any other failure costs only the attempt itself, but a
// persistent one is not retried at a fixed 5 seconds forever either: it has its
// own streak, doubling from the same base to one minute. The two streaks are
// independent -- a plain failure neither lengthens nor shortens an upgrade's
// cooldown -- and a costly attempt always follows the last costly one by at
// least that one's cooldown, because attempts only happen once it has run out.
// Both streaks are forgotten streakDecay after their last failure, so an old
// failure does not lengthen a new one's cooldown.
type openBackoff struct {
	err      error     // the remembered failure
	until    time.Time // err is returned until then
	failures int       // consecutive failed upgrades
	failedAt time.Time // the last failed upgrade

	plainFailures int       // consecutive failures that were not failed upgrades
	plainAt       time.Time // the last of them
}

const (
	openBaseCooldown = 5 * time.Second
	openMaxCooldown  = 5 * time.Minute
	plainMaxCooldown = time.Minute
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
	if now.Sub(b.plainAt) > streakDecay {
		b.plainFailures = 0
	}
	var cooldown time.Duration
	var upgradeErr *journal.UpgradeError
	// A panic is treated as costly too: it may have come after the journal was
	// copied, and it is deterministic until someone acts.
	if errors.As(err, &upgradeErr) || errors.Is(err, errOpenPanicked) || errors.Is(err, errOpenAbandoned) {
		b.failures++
		b.failedAt = now
		cooldown = cooldownFor(b.failures, openMaxCooldown)
	} else {
		b.plainFailures++
		b.plainAt = now
		cooldown = cooldownFor(b.plainFailures, plainMaxCooldown)
	}
	// openedJournal gates every open on blocked() under the same lock that
	// records the result, so a failure is recorded only once the previous
	// deadline has passed; the new one simply replaces it.
	b.err, b.until = err, now.Add(cooldown)
}

// clear forgets everything after a successful open.
func (b *openBackoff) clear() { *b = openBackoff{} }

// cooldownFor is the cooldown after the given number of consecutive failures:
// the base, doubling with each one, up to limit.
func cooldownFor(failures int, limit time.Duration) time.Duration {
	d := openBaseCooldown
	for i := 1; i < failures && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}
