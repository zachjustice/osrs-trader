package backtest

import (
	"sync"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

// comparisonInputs lives for one Compare call on one pinned snapshot.
// Market rows are immutable. Each replay supplies its own metadata and
// admission order, and owns the Portfolio, trades and outcome evidence.
type comparisonInputs struct {
	history    marketHistory
	admissions admissionCache
}

type marketHistory struct {
	mu       sync.Mutex
	coverage *store.CoverageSummary
	items    map[int64]itemHistory
	rows     int
}

type itemHistory struct {
	first, last  int64
	five, hourly []series.Row
}

func (s *comparisonInputs) coverage(st *store.Store) (store.CoverageSummary, error) {
	if s == nil {
		return st.DerivedCoverageSummary(0)
	}
	h := &s.history
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.coverage == nil {
		c, err := st.DerivedCoverageSummary(0)
		if err != nil {
			return c, err
		}
		h.coverage = &c
	}
	return *h.coverage, nil
}

// Each series.Row holds a timestamp and four pointers to at most four
// float64 values. Allow 80 bytes per retained row (including hourly rows),
// roughly 2 GiB on a 64-bit machine. Larger loads still replay normally.
const maxHistoryRows = 25_000_000

func (s *comparisonInputs) histories(st *store.Store, ids []int64, first, last int64) (map[int64]itemHistory, error) {
	var h *marketHistory
	if s != nil {
		h = &s.history
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.items == nil {
			h.items = make(map[int64]itemHistory)
		}
	}
	out := make(map[int64]itemHistory, len(ids))
	missing := make([]int64, 0, len(ids))
	for _, id := range ids {
		if h != nil {
			if it, ok := h.items[id]; ok && it.first == first && it.last >= last {
				// An earlier block can use a prefix of the full comparison.
				// The final partial hour is never available to a Decision.
				five := sliceInclusive(it.five, first, last)
				if len(five) > 0 {
					hourly := sliceCompletedHours(it.hourly, last)
					out[id] = itemHistory{first, last, five[:len(five):len(five)], hourly[:len(hourly):len(hourly)]}
				}
				continue
			}
		}
		missing = append(missing, id)
	}
	if len(missing) == 0 {
		return out, nil
	}
	points, err := st.LoadAllSeries(missing, &first, &last)
	if err != nil {
		return nil, err
	}
	for id, pts := range points {
		five := toSeriesRows(pts)
		it := itemHistory{first, last, five, aggregate1h(five)}
		out[id] = it
		if h != nil {
			old := h.items[id]
			rows := h.rows - len(old.five) - len(old.hourly) + len(it.five) + len(it.hourly)
			if rows <= maxHistoryRows {
				h.items[id] = it
				h.rows = rows
			}
		}
	}
	return out, nil
}
