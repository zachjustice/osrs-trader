// Package snapshot owns shared Market Snapshots: one immutable scored view
// of the market per configured trade-horizon tier, built once per
// scheduler tick and readable by every Account at once.
//
// A Snapshot is scored under evaluate.GlobalAdmissionProfile and holds no
// Account data -- no owner, gold, Slots, blacklist,
// holdings, recent buys or Offer state. An Account's Recommendations are
// derived from it by applying that Account's Profile to the retained
// measurements and evaluations through the internal forProfile read path,
// then allocating against
// the Account's own Portfolio, without refetching history or refitting a
// model. Because the global profile is the least restrictive one a Personal
// request can use, no Account can remove a candidate from
// another's view.
//
// Snapshots are shared across goroutines, so they are immutable: every
// slice, map, Evaluation, Quote and Fill ladder is deep-copied on the way
// in, never written afterwards, and deep-copied again on the way out.
// Callers of exported accessors hold deep copies they may filter, cap and
// mutate. Recommend instead reads Evaluations in place and copies only the
// picks it returns. The one thing a Snapshot writes later is its cache of rankings derived
// from those measurements (admissions), behind its own lock.
//
// Store installs one scheduler cycle's Generation -- every tier's Snapshot
// and every listed item's Prefilter measurement -- as one unit and answers
// whether a tier's snapshot is currently usable. See store.go. The one
// slice Store does not copy on the way in is Generation.Listed: it holds
// the measurement of every item the market lists, several times the
// admitted set, and copying it would double a cycle's largest allocation in
// the request process. Install takes ownership instead, and readers still
// get a deep copy.
//
// PublishGeneration and LoadGeneration write and read one Generation as one
// file, the interface between the scorer process and flip web (ADR 0021).
// See file.go.
package snapshot

import (
	"sync"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// Series is one item's fetched (5-minute, 1-hour) market history.
type Series struct {
	S5m series.MarketSeries
	S1h series.MarketSeries
}

// Inputs is everything one market fetch yields, shared by every tier: the
// horizon-independent half of a tick. Measurements are the Prefilter's
// evidence under the global admission profile (evaluate.MeasurePrefilter),
// in mapping order and untruncated; Series and Latest are keyed by item id
// for the items whose history was fetched. Listed is the measurement of
// every item /mapping lists (evaluate.MeasureItem), admitted or not, which
// Score does not read: the cycle carries it into its Generation. Now is the
// instant every tier is scored at, in Unix seconds.
type Inputs struct {
	Now          float64
	Measurements []evaluate.PrefilterMeasurement
	Listed       []evaluate.PrefilterMeasurement
	Series       map[int64]Series
	Latest       map[int64]evaluate.Latest
}

// Scorer is the model pass Score runs once per item. Production passes
// evaluate.EvaluateGlobal; a test may count calls.
type Scorer func(item evaluate.ItemMeta, s5m, s1h series.MarketSeries, latest *evaluate.Latest, cfg *config.Config, now float64) evaluate.Evaluation

// Snapshot is one tier's shared Market Snapshot. Its fields are unexported
// and never written after construction; every accessor returns a deep copy.
type Snapshot struct {
	tier          int
	generatedAtMs int64
	// latestObservedAtMs is the newest trade time /latest reported for any
	// scored item, zero when none reported one.
	latestObservedAtMs int64
	generation         uint64
	// measurements are the global admission's Prefilter evidence: the
	// retained hourly measurements the min_net_margin, members and
	// blacklist checks re-run over, and the inputs AdmitPrefilter ranks by.
	measurements []evaluate.PrefilterMeasurement
	// evaluations hold one global-profile Evaluation per measured item
	// whose history was fetched, in measurement order: the market facts,
	// the check evidence and the selected Quote with both Fill ladders.
	// Quote selection is profile-independent (evaluate.ApplyProfile), so
	// the selected Quote is the only one a personal check or allocation
	// reads.
	evaluations []evaluate.Evaluation
	byID        map[int64]int
	// measuredByID indexes measurements by item id.
	measuredByID map[int64]int
	// admissions is the one cache a Snapshot writes after construction.
	admissions *admissions
}

// maxRetainedAdmissions is how many margin floors one Snapshot retains a
// ranked admission for, a fixed review decision: most Accounts keep the
// default floor, and each retained one is about a thousand ranked items.
const maxRetainedAdmissions = 8

// admissions memoizes evaluate.AdmitAtMargin per margin floor. Ranking is
// most of a Recommendation's work and depends only on the Snapshot's own
// measurements and the floor, so Accounts at one floor share it: a burst of
// Recommendations ranks the market once instead of once each (#466). A
// floor arriving once maxRetainedAdmissions are held is ranked for its own
// request and not retained; nothing retained is evicted. It holds no
// Account data: a floor is a number any Account may choose, and a ranking
// is market facts.
type admissions struct {
	mu      sync.Mutex
	byFloor map[float64]*admission
}

// admission is one floor's ranking, built once by whichever request asks
// first while the others wait for it.
type admission struct {
	once   sync.Once
	ranked *evaluate.MarginAdmission
}

// at returns measurements' ranked admission at floor.
func (a *admissions) at(measurements []evaluate.PrefilterMeasurement, floor float64) *evaluate.MarginAdmission {
	a.mu.Lock()
	entry, ok := a.byFloor[floor]
	if !ok {
		if len(a.byFloor) >= maxRetainedAdmissions {
			a.mu.Unlock()
			return evaluate.AdmitAtMargin(measurements, floor)
		}
		entry = &admission{}
		a.byFloor[floor] = entry
	}
	a.mu.Unlock()
	entry.once.Do(func() { entry.ranked = evaluate.AdmitAtMargin(measurements, floor) })
	return entry.ranked
}

// Score scores in at one configured tier: exactly one model pass per
// measured item with fetched history, under the global admission profile.
//
// The scorer is handed MarketConfig(cfg, tier), never cfg itself, so the
// operator configuration's own trading values (gold, Slots, members,
// blacklist, floors, holdings) cannot reach a shared Snapshot even through
// a scorer that reads them.
func Score(in Inputs, cfg *config.Config, tier int, score Scorer) (*Snapshot, error) {
	marketCfg, err := MarketConfig(cfg, tier)
	if err != nil {
		return nil, err
	}
	evaluations := make([]evaluate.Evaluation, 0, len(in.Measurements))
	var latestS int64
	for _, m := range in.Measurements {
		sp, ok := in.Series[m.ID]
		if !ok {
			continue
		}
		meta := evaluate.ItemMeta{ID: m.ID, Name: m.Name, Limit: m.Limit, Members: m.Members}
		live := in.Latest[m.ID]
		for _, ts := range []*int64{live.HighTS, live.LowTS} {
			if ts != nil && *ts > latestS {
				latestS = *ts
			}
		}
		evaluations = append(evaluations, score(meta, sp.S5m, sp.S1h, &live, marketCfg, in.Now))
	}
	snap := New(tier, int64(in.Now*1000), in.Measurements, evaluations)
	snap.latestObservedAtMs = latestS * 1000
	return snap, nil
}

// MarketConfig is cfg priced at tier with every Account-dependent value
// cleared: the global admission profile's members and floors, no
// blacklist, no gold, no Slots and no holdings. Only the tier's windows
// and infrastructure settings survive, which is all a shared scoring pass
// may read.
func MarketConfig(cfg *config.Config, tier int) (*config.Config, error) {
	tierCfg, err := cfg.TierConfig(tier)
	if err != nil {
		return nil, err
	}
	tierCfg.AvailableGold = 0
	tierCfg.NSlots = 0
	tierCfg.Members = true
	tierCfg.BlacklistIDs = nil
	tierCfg.MinNetMargin = 0
	tierCfg.MinProfitPerSlot = 0
	tierCfg.Holdings = nil
	return tierCfg, nil
}

// New builds a Snapshot for tier from deep copies of measurements and
// evaluations, generated at generatedAtMs (Unix milliseconds). The caller
// keeps ownership of its arguments; nothing it does to them afterwards
// reaches the Snapshot.
func New(tier int, generatedAtMs int64, measurements []evaluate.PrefilterMeasurement, evaluations []evaluate.Evaluation) *Snapshot {
	ms := make([]evaluate.PrefilterMeasurement, len(measurements))
	for i, m := range measurements {
		ms[i] = m.Clone()
	}
	evs := make([]evaluate.Evaluation, len(evaluations))
	for i, ev := range evaluations {
		evs[i] = ev.Clone()
	}
	return own(tier, generatedAtMs, ms, evs)
}

// own builds a Snapshot that takes ownership of measurements and
// evaluations without copying them: the caller must never write them
// again, and may share them only with other Snapshots, which never do.
// LoadGeneration uses it for slices it has just decoded.
func own(tier int, generatedAtMs int64, measurements []evaluate.PrefilterMeasurement, evaluations []evaluate.Evaluation) *Snapshot {
	s := &Snapshot{
		tier:          tier,
		generatedAtMs: generatedAtMs,
		measurements:  measurements,
		evaluations:   evaluations,
		byID:          make(map[int64]int, len(evaluations)),
		measuredByID:  make(map[int64]int, len(measurements)),
		admissions:    &admissions{byFloor: map[float64]*admission{}},
	}
	for i, m := range measurements {
		s.measuredByID[m.ID] = i
	}
	for i, ev := range evaluations {
		s.byID[ev.Item.ID] = i
	}
	return s
}

// withGeneration is s stamped with the generation Store published it
// under. The copy shares s's slices and map, which is safe only because
// nothing ever writes them, and its admissions, which hold the same
// measurements.
func (s *Snapshot) withGeneration(gen uint64) *Snapshot {
	c := *s
	c.generation = gen
	return &c
}

// Tier is the trade-horizon tier, in minutes, this Snapshot was scored at.
func (s *Snapshot) Tier() int { return s.tier }

// GeneratedAtMs is when this Snapshot's scores were computed, in Unix
// milliseconds. It is the score time, not any caller's request time.
func (s *Snapshot) GeneratedAtMs() int64 { return s.generatedAtMs }

// LatestObservedAtMs is the newest market trade time behind this
// Snapshot's scores, in Unix milliseconds: how current the wiki's data was,
// as opposed to when it was scored. Zero when no scored item reported one.
func (s *Snapshot) LatestObservedAtMs() int64 { return s.latestObservedAtMs }

// Generation is the Store generation this Snapshot was published under;
// every tier published by one tick shares it. Zero for a Snapshot that has
// not been published.
func (s *Snapshot) Generation() uint64 { return s.generation }

// Len is the number of evaluated items.
func (s *Snapshot) Len() int { return len(s.evaluations) }

// Measurements returns a deep copy of the retained Prefilter measurements,
// in mapping order.
func (s *Snapshot) Measurements() []evaluate.PrefilterMeasurement {
	out := make([]evaluate.PrefilterMeasurement, len(s.measurements))
	for i, m := range s.measurements {
		out[i] = m.Clone()
	}
	return out
}

// Evaluations returns a deep copy of every global-profile Evaluation, in
// measurement order.
func (s *Snapshot) Evaluations() []evaluate.Evaluation {
	out := make([]evaluate.Evaluation, len(s.evaluations))
	for i, ev := range s.evaluations {
		out[i] = ev.Clone()
	}
	return out
}

// Evaluation returns a deep copy of one item's global-profile Evaluation.
func (s *Snapshot) Evaluation(itemID int64) (evaluate.Evaluation, bool) {
	i, ok := s.byID[itemID]
	if !ok {
		return evaluate.Evaluation{}, false
	}
	return s.evaluations[i].Clone(), true
}

// Item returns a deep copy of one item's global-profile Evaluation and its
// retained Prefilter measurement, the two halves a single-item read needs to
// apply a Personal profile (evaluate.ApplyPersonalProfile). It reports false
// for an item the Snapshot does not hold both for -- one outside the global
// Prefilter -- and nothing else about the Snapshot changes either way.
func (s *Snapshot) Item(itemID int64) (evaluate.Evaluation, evaluate.PrefilterMeasurement, bool) {
	i, ok := s.byID[itemID]
	if !ok {
		return evaluate.Evaluation{}, evaluate.PrefilterMeasurement{}, false
	}
	j, ok := s.measuredByID[itemID]
	if !ok {
		return evaluate.Evaluation{}, evaluate.PrefilterMeasurement{}, false
	}
	return s.evaluations[i].Clone(), s.measurements[j].Clone(), true
}

// ForProfile is the evaluated set p admits, as a request-owned deep copy:
// evaluate.AdmitPrefilter re-applies p's admission checks to the retained
// measurements and ranks and truncates the survivors exactly as the
// Prefilter would, and evaluate.ApplyProfile re-runs p's min_profit check
// on each survivor's Evaluation. The result is in Prefilter order and is
// what the Prefilter and Evaluate would have produced under p from the
// same fetch, with no refetch and no model pass.
func (s *Snapshot) ForProfile(p evaluate.Profile) []evaluate.Evaluation {
	out := s.forProfile(p)
	for i, ev := range out {
		out[i] = ev.Clone()
	}
	return out
}

// forProfile is ForProfile without the copy: each Evaluation still shares
// its Quote, Fill ladders and optional facts with the Snapshot, and only
// the check table ApplyProfile rewrites is the caller's own. A caller may
// read the result but must copy whatever it hands on before anything can
// write to it.
func (s *Snapshot) forProfile(p evaluate.Profile) []evaluate.Evaluation {
	admitted := s.admissions.at(s.measurements, p.MinNetMargin()).Admit(p)
	out := make([]evaluate.Evaluation, 0, len(admitted))
	for _, item := range admitted {
		i, ok := s.byID[item.ID]
		if !ok {
			continue
		}
		out = append(out, evaluate.ApplyProfile(s.evaluations[i], p))
	}
	return out
}
