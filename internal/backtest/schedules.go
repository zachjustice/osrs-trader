package backtest

import "sync"

// The snapshot, ordered mapping, membership, margin and base blacklist
// are fixed for one comparison. Neither the pricing experiment nor the
// trading horizon changes admission. Concentration changes the blacklist
// (Prefilter) or the volume ranking BEFORE the cut.
type scheduleKey struct {
	mode        UniverseMode
	first, last int64
	topN        int
	exclude     int64
}

type admissionCache struct {
	mu      sync.Mutex
	entries map[scheduleKey]*historicalAdmission
	bytes   int
}

// Limit retained schedules separately from the history budget. Charge
// capacities, including spare storage for exported rows. The estimate
// allows for per-epoch map entries and per-item metadata.
const scheduleBudget = 384 << 20

func (a *historicalAdmission) retainedBytes() int {
	size := 256 + len(a.byEpoch)*256 + len(a.meta)*128 + cap(a.union)*8
	for epoch, ids := range a.byEpoch {
		size += 8*(cap(ids)+cap(a.ranking[epoch])) + 192*cap(a.decisions[epoch])
	}
	return size
}

// An export can serve a plain replay, but the opposite direction needs
// a fresh build for the ranks and rejections. Do not keep a large audit
// alive when only the compact schedule fits.
func (s *comparisonInputs) schedule(key scheduleKey, exclude []int64, export bool, build func() (*historicalAdmission, error)) (*historicalAdmission, error) {
	if s == nil || len(exclude) > 1 {
		return build()
	}
	if len(exclude) == 1 {
		key.exclude = exclude[0]
	}
	c := &s.admissions
	c.mu.Lock()
	defer c.mu.Unlock()
	prev := c.entries[key]
	if prev != nil && (!export || prev.decisions != nil || prev.ranking != nil) {
		return prev, nil
	}
	a, err := build()
	if err != nil {
		return nil, err
	}
	remaining := scheduleBudget - c.bytes
	if prev != nil {
		remaining += prev.retainedBytes()
	}
	keep := *a
	size := keep.retainedBytes()
	if size > remaining && export {
		keep.decisions = nil
		keep.ranking = nil
		size = keep.retainedBytes()
	}
	if size <= remaining {
		if c.entries == nil {
			c.entries = make(map[scheduleKey]*historicalAdmission)
		}
		c.entries[key] = &keep
		c.bytes = scheduleBudget - remaining + size
	}
	return a, nil
}
