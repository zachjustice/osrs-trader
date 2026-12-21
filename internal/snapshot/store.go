package snapshot

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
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

// Outcome is how an installed generation's cycle ended: the one state
// Lookup, and every report of the generation, reason from.
type Outcome string

const (
	// OutcomeNone: no generation is installed.
	OutcomeNone Outcome = ""
	// OutcomeScored: one Snapshot for every configured tier.
	OutcomeScored Outcome = "scored"
	// OutcomePartial: the cycle scored, but not exactly one Snapshot per
	// configured tier.
	OutcomePartial Outcome = "partial"
	// OutcomeFailed: the cycle failed before scoring.
	OutcomeFailed Outcome = "failed"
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

// Generation is one scheduler cycle's whole output, and the whole interface
// between the scorer and the requests that read it (ADR 0021): Store installs
// it whole, and Recommendations, Quotes and GET /health read nothing about
// the market that it does not hold.
//
// Its outcome is one of three. A failed cycle carries its cause in Err. A
// scored cycle carries exactly one Snapshot per configured tier. Any other
// set of Snapshots -- a nil entry, a missing tier, a tier given twice -- is a
// partial cycle, and Store publishes none of its tiers.
type Generation struct {
	// Number orders generations: Store drops one that is not newer than its
	// current generation, and the on-demand Quote cache is keyed by it.
	Number uint64
	// StartedAtMs and CompletedAtMs are when the cycle began and ended, in
	// wall-clock Unix milliseconds.
	StartedAtMs   int64
	CompletedAtMs int64
	// Snapshots is each tier's Snapshot; ignored when Err is set.
	Snapshots []*Snapshot
	// Err is a failed cycle's cause.
	Err error
	// Listed is the Prefilter measurement of every item the cycle's
	// /mapping listed (evaluate.MeasureItem), not only the global
	// Prefilter's admitted set: an on-demand Quote of an item outside every
	// Snapshot reads its evidence from here rather than from market.db.
	// Install takes ownership of the slice; see View.Measurement.
	Listed []evaluate.PrefilterMeasurement
}

// generation is an installed Generation, never modified once stored. Only
// an OutcomeScored generation has snapshots (one per configured tier); only
// an OutcomeFailed one has err.
type generation struct {
	number        uint64
	startedAtMs   int64
	completedAtMs int64
	outcome       Outcome
	snapshots     map[int]*Snapshot
	err           error
	// listed and listedByID are Generation.Listed and its index by item id.
	listed     []evaluate.PrefilterMeasurement
	listedByID map[int64]int
}

// Store holds the current generation of Market Snapshots. Retention is
// bounded to that one generation: installing replaces it whole, so an
// older generation lives only as long as a reader still holds it.
//
// Installation is atomic across tiers. A generation is installed with one
// pointer store, and View reads it with one pointer load, so a reader of
// several tiers through one View can never see tiers from different ticks.
// Installs are serialized and ordered by generation number: a tick whose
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

// Install makes g the current generation and reports whether it did. It
// returns false, changing nothing, when g is not newer than the current
// generation.
//
// A failed g drops the previous generation's snapshots: a failed scheduler
// is unhealthy, and its last scores are not served. A partial g publishes
// none of its tiers, and every lookup reports ReasonPartialTick until a later
// tick succeeds. A Snapshot for an unconfigured tier is ignored.
func (s *Store) Install(g Generation) bool {
	installed := &generation{number: g.Number, startedAtMs: g.StartedAtMs, completedAtMs: g.CompletedAtMs,
		outcome: OutcomeFailed, err: g.Err, listed: g.Listed, listedByID: make(map[int64]int, len(g.Listed))}
	for i, m := range g.Listed {
		installed.listedByID[m.ID] = i
	}
	if g.Err == nil {
		installed.outcome = OutcomePartial
		if snaps, partial := s.tierSet(g.Number, g.Snapshots); !partial {
			installed.outcome, installed.snapshots = OutcomeScored, snaps
		}
	}
	return s.install(installed)
}

// tierSet indexes snapshots by configured tier, stamped with gen, or reports
// the set partial when it is not exactly one Snapshot per configured tier.
func (s *Store) tierSet(gen uint64, snapshots []*Snapshot) (map[int]*Snapshot, bool) {
	byTier := make(map[int]*Snapshot, len(s.tiers))
	partial := false
	for _, snap := range snapshots {
		if snap == nil {
			partial = true
			continue
		}
		if _, ok := s.tiers[snap.tier]; !ok {
			continue
		}
		if _, dup := byTier[snap.tier]; dup {
			partial = true
			continue
		}
		byTier[snap.tier] = snap.withGeneration(gen)
	}
	if partial || len(byTier) != len(s.tiers) {
		return nil, true
	}
	return byTier, false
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

// Outcome is the viewed generation's outcome, OutcomeNone before the first
// tick.
func (v View) Outcome() Outcome {
	if v.g == nil {
		return OutcomeNone
	}
	return v.g.outcome
}

// CycleTimes are when the viewed generation's cycle began and ended
// (Generation.StartedAtMs and CompletedAtMs), zero before the first tick.
func (v View) CycleTimes() (startedAtMs, completedAtMs int64) {
	if v.g == nil {
		return 0, 0
	}
	return v.g.startedAtMs, v.g.completedAtMs
}

// ScoredAtMs is the newest score time among the viewed generation's
// Snapshots, and LatestObservedAtMs the newest market trade time behind
// them. Both are zero unless the generation is OutcomeScored: a partial or
// failed cycle's Snapshots are never served, so they were never usably
// scored.
func (v View) ScoredAtMs() int64 {
	var at int64
	for _, snap := range v.scored() {
		at = max(at, snap.generatedAtMs)
	}
	return at
}

func (v View) LatestObservedAtMs() int64 {
	var at int64
	for _, snap := range v.scored() {
		at = max(at, snap.latestObservedAtMs)
	}
	return at
}

func (v View) scored() map[int]*Snapshot {
	if v.Outcome() != OutcomeScored {
		return nil
	}
	return v.g.snapshots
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
	switch v.Outcome() {
	case OutcomeNone:
		return unavailable(ReasonNotReady, nil)
	case OutcomeFailed:
		return unavailable(ReasonSchedulerError, v.g.err)
	case OutcomePartial:
		return unavailable(ReasonPartialTick, nil)
	}
	snap := v.g.snapshots[tier]
	if v.store.nowMs()-snap.generatedAtMs > v.store.maxAgeMs {
		return unavailable(ReasonStale, nil)
	}
	return snap, nil
}

// Measurement returns a deep copy of itemID's Prefilter measurement in the
// viewed generation (Generation.Listed). It reports false before the first
// generation and for an item that generation did not measure -- one /mapping
// did not list when the cycle ran.
func (v View) Measurement(itemID int64) (evaluate.PrefilterMeasurement, bool) {
	if v.g == nil {
		return evaluate.PrefilterMeasurement{}, false
	}
	i, ok := v.g.listedByID[itemID]
	if !ok {
		return evaluate.PrefilterMeasurement{}, false
	}
	return v.g.listed[i].Clone(), true
}
