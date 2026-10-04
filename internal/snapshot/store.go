package snapshot

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// MaxAgeIntervals is how many scheduler intervals a generation stays
// usable after its score time. One missed tick is tolerated; two are not,
// so a wedged or failing scheduler surfaces as unavailable rather than as
// old scores under a fresh request time.
const MaxAgeIntervals = 2

// Reason is why no usable Snapshot exists for a tier.
type Reason string

const (
	// ReasonNotReady: no tick has completed since startup.
	ReasonNotReady Reason = "not_ready"
	// ReasonMissingTier: the tier is not one of the configured tiers.
	ReasonMissingTier Reason = "missing_tier"
	// ReasonSchedulerError: the latest tick failed before scoring.
	ReasonSchedulerError Reason = "scheduler_error"
	// ReasonPartialTick: the latest tick did not produce every configured
	// tier, so none of its tiers are published.
	ReasonPartialTick Reason = "partial_tick"
	// ReasonStale: the latest generation's score time is older than
	// MaxAgeIntervals scheduler intervals.
	ReasonStale Reason = "stale"
)

// UnavailableError is Lookup's answer when a tier has no usable Snapshot.
type UnavailableError struct {
	Tier   int
	Reason Reason
	// Cause is the tick's own error, for ReasonSchedulerError only.
	Cause error
}

func (e *UnavailableError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("market snapshot for tier %d unavailable: %s: %v", e.Tier, e.Reason, e.Cause)
	}
	return fmt.Sprintf("market snapshot for tier %d unavailable: %s", e.Tier, e.Reason)
}

func (e *UnavailableError) Unwrap() error { return e.Cause }

// generation is one tick's published outcome. Exactly one of three shapes:
// a complete set of snapshots (one per configured tier), a failed tick
// (err), or a partial one (partial). It is never modified once stored.
type generation struct {
	number    uint64
	snapshots map[int]*Snapshot
	err       error
	partial   bool
}

// Store holds the current generation of Market Snapshots. Retention is
// bounded to that one generation: publishing replaces it whole, so an
// older generation lives only as long as a reader still holds it.
//
// Publication is atomic across tiers. A generation is installed with one
// pointer store, and View reads it with one pointer load, so a reader of
// several tiers through one View can never see tiers from different ticks.
// Publishers are serialized and ordered by generation number: a tick whose
// number is not newer than the current generation's -- because a later
// tick already published or failed -- discards its result.
type Store struct {
	tiers    map[int]struct{}
	maxAgeMs int64
	nowMs    func() int64

	mu      sync.Mutex
	current atomic.Pointer[generation]
}

// NewStore returns an empty Store for the configured tiers, whose
// scheduler ticks every interval. nowMs is the clock freshness is judged
// by, in Unix milliseconds.
func NewStore(tiers []int, interval time.Duration, nowMs func() int64) *Store {
	s := &Store{
		tiers:    make(map[int]struct{}, len(tiers)),
		maxAgeMs: MaxAgeIntervals * interval.Milliseconds(),
		nowMs:    nowMs,
	}
	for _, t := range tiers {
		s.tiers[t] = struct{}{}
	}
	return s
}

// Publish installs tick gen's snapshots as the current generation and
// reports whether it did. It returns false, changing nothing, when gen is
// not newer than the current generation.
//
// The set must hold exactly one Snapshot per configured tier. A nil entry,
// a missing tier, or a tier given twice makes the whole tick partial: none
// of its tiers are published, and every lookup reports ReasonPartialTick
// until a later tick succeeds. A Snapshot for an unconfigured tier is
// ignored.
func (s *Store) Publish(gen uint64, snapshots []*Snapshot) bool {
	g := &generation{number: gen, snapshots: make(map[int]*Snapshot, len(s.tiers))}
	for _, snap := range snapshots {
		if snap == nil {
			g.partial = true
			continue
		}
		if _, ok := s.tiers[snap.tier]; !ok {
			continue
		}
		if _, dup := g.snapshots[snap.tier]; dup {
			g.partial = true
			continue
		}
		g.snapshots[snap.tier] = snap.withGeneration(gen)
	}
	if len(g.snapshots) != len(s.tiers) {
		g.partial = true
	}
	if g.partial {
		g.snapshots = nil
	}
	return s.install(g)
}

// Fail records that tick gen failed with err before it could score. Like
// Publish it is ignored, returning false, when gen is not newer than the
// current generation. The previous generation's snapshots are dropped: a
// failed scheduler is unhealthy, and its last scores are not served.
func (s *Store) Fail(gen uint64, err error) bool {
	return s.install(&generation{number: gen, err: err})
}

func (s *Store) install(g *generation) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur := s.current.Load(); cur != nil && g.number <= cur.number {
		return false
	}
	s.current.Store(g)
	return true
}

// View is one consistent read of the Store: every Lookup through it
// answers from the same generation.
type View struct {
	store *Store
	g     *generation
}

// View returns the current generation for reading.
func (s *Store) View() View {
	return View{store: s, g: s.current.Load()}
}

// Lookup is View().Lookup(tier).
func (s *Store) Lookup(tier int) (*Snapshot, error) {
	return s.View().Lookup(tier)
}

// Generation is the viewed generation's number, zero before the first
// tick.
func (v View) Generation() uint64 {
	if v.g == nil {
		return 0
	}
	return v.g.number
}

// Lookup returns tier's Snapshot if it is usable now, or an
// *UnavailableError naming why not: the tier is not configured, no tick has
// completed, the latest tick failed or was partial, or its score time is
// more than MaxAgeIntervals scheduler intervals old. A score time exactly
// that old is still usable.
func (v View) Lookup(tier int) (*Snapshot, error) {
	unavailable := func(r Reason, cause error) (*Snapshot, error) {
		return nil, &UnavailableError{Tier: tier, Reason: r, Cause: cause}
	}
	if _, ok := v.store.tiers[tier]; !ok {
		return unavailable(ReasonMissingTier, nil)
	}
	switch {
	case v.g == nil:
		return unavailable(ReasonNotReady, nil)
	case v.g.err != nil:
		return unavailable(ReasonSchedulerError, v.g.err)
	case v.g.partial:
		return unavailable(ReasonPartialTick, nil)
	}
	snap := v.g.snapshots[tier]
	if v.store.nowMs()-snap.generatedAtMs > v.store.maxAgeMs {
		return unavailable(ReasonStale, nil)
	}
	return snap, nil
}
