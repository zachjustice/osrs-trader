package backtest

import (
	"sync"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
)

// One arm and replay kind on a fixed clock and pinned market snapshot.
// Allocation reads these values but caps, ranks and fills its own copies.
type scenarioEvaluations struct {
	mu      sync.Mutex
	entries map[decisionItemKey]evaluate.Evaluation
	plans   int
}

type decisionItemKey struct {
	item, decision int64
}

// Bound large price ladders and curves independently from cheap rejections.
// Retain the first entries instead of evicting on each identical scan.
const (
	maxScenarioCandidates = 100_000
	maxScenarioPlans      = 2_048
)

func (s *scenarioEvaluations) evaluate(it *itemSeries, t0 int64, cfg *config.Config, exp evaluate.Experiment) evaluate.Evaluation {
	if s == nil {
		ev, _ := evaluateAt(it, t0, cfg, exp)
		return ev
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := decisionItemKey{it.Meta.ID, t0}
	if ev, ok := s.entries[key]; ok {
		return ev
	}
	ev, _ := evaluateAt(it, t0, cfg, exp)
	if len(s.entries) >= maxScenarioCandidates {
		return ev
	}
	plans := 0
	if ev.Rejected() != nil || ev.Best == nil {
		// The decision records only the failed check or lack of a Quote.
		ev.Best, ev.Alternatives = nil, nil
	} else {
		plans = 1
		if alternatives := ev.Alternatives; alternatives != nil {
			plans += len(alternatives.Priced)
		}
	}
	if s.plans+plans <= maxScenarioPlans {
		if s.entries == nil {
			s.entries = make(map[decisionItemKey]evaluate.Evaluation)
		}
		s.entries[key] = ev
		s.plans += plans
	}
	return ev
}
