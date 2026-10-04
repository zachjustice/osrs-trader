package web

import (
	"errors"
	"time"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// openBackoff remembers a failed lazy journal open so a request storm does not
// repeat it -- and, for an upgrade, repeat a full copy of the journal -- on every
// request.
//
// One streak counts consecutive failures, and the cooldown is the base doubled
// once per failure after the first: 5 seconds, 10, 20 ... so a lock another
// process holds is noticed within seconds. What differs by kind is the ceiling.
// A failed upgrade (a *journal.UpgradeError: it read the journal to copy it) or a
// panic is costly to repeat and does not fix itself, so it climbs to 5 minutes;
// any other failure costs only the attempt and climbs to one minute; a streak keeps the highest
// ceiling any of its failures asked for. The streak
// is forgotten streakDecay after the last failure, so an old one does not
// lengthen a new one's cooldown, and a successful open clears it. A failure to take
// the upgrade lock (journal.ErrUpgradeLocked) or a busy lock before any copy
// is outside the streak: it costs
// nothing to repeat, so it is remembered for the base cooldown and no longer.
type openBackoff struct {
	err      error         // the remembered failure
	until    time.Time     // err is returned until then
	failures int           // consecutive failures
	lastAt   time.Time     // the last of them
	limit    time.Duration // the highest ceiling any failure of the streak asked for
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
	if now.Sub(b.lastAt) > streakDecay {
		b.failures, b.limit = 0, 0 // an old streak is forgotten before anything new is counted
	}
	if isTransientOpenFailure(err) {
		// Another process holds the upgrade lock or the journal (a busy lock that
		// outlasted the open's own wait): nothing was copied, so retrying costs
		// nothing and the wait is as long as that process takes.
		// Remember it for the base cooldown only, outside the streak.
		b.lastAt = now // activity: the streak decay runs from the latest failure of any kind
		// (No cooldown can be running: rawJournal starts no open during one.)
		b.err, b.until = err, now.Add(openBaseCooldown)
		return
	}
	b.failures++
	b.lastAt = now

	limit := plainMaxCooldown
	var upgradeFailure *journal.UpgradeError
	if errors.As(err, &upgradeFailure) || errors.Is(err, errOpenPanicked) || errors.Is(err, errOpenAbandoned) {
		limit = openMaxCooldown
	}
	// A cheap failure in the middle of a failing upgrade's streak must not
	// shorten its backoff: the streak keeps the highest ceiling it has asked for.
	b.limit = max(b.limit, limit)
	b.err, b.until = err, now.Add(cooldownFor(b.failures, b.limit))
}

// clear forgets everything after a successful open.
func (b *openBackoff) clear() { *b = openBackoff{} }

// cooldownFor is the cooldown after the given number of consecutive failures:
// the base, doubling with each one after the first, up to limit.
func cooldownFor(failures int, limit time.Duration) time.Duration {
	d := openBaseCooldown
	for i := 1; i < failures && d < limit; i++ {
		d *= 2
	}
	return min(d, limit)
}

// isTransientOpenFailure reports whether a failed open only found the journal
// held by another process -- the upgrade lock, or a busy lock before any copy was
// made -- so repeating it costs nothing and it passes by itself. The backoff keeps
// such a failure outside its streak and a request refused by one is answered 503;
// both decide through here.
func isTransientOpenFailure(err error) bool {
	var upgradeFailure *journal.UpgradeError
	return errors.Is(err, journal.ErrUpgradeLocked) || (journal.IsBusy(err) && !errors.As(err, &upgradeFailure))
}
