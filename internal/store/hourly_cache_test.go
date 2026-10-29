package store

import (
	"math/rand"
	"reflect"
	"testing"
)

const cacheTestBidQ = 0.3

// populateHourlyCacheFixture creates complete and sparse item-hours, empty
// sides, and rows exactly on both cache boundaries. It deliberately does not
// create every five-minute bucket: an observed item-hour still has exactly one
// rollup, while an unobserved item-hour remains absent.
func populateHourlyCacheFixture(t *testing.T, s *Store) {
	t.Helper()
	rows := map[int64]map[int64]Row{
		0: {
			1: {AvgHighPrice: p(1), AvgLowPrice: p(1), HighPriceVolume: 1000, LowPriceVolume: 1000},
		},
		3600: {
			1: {AvgHighPrice: p(100), AvgLowPrice: p(90), HighPriceVolume: 2, LowPriceVolume: 3},
			2: {AvgHighPrice: p(210), HighPriceVolume: 4},
			4: {},
		},
		3900: {
			1: {AvgHighPrice: p(110), AvgLowPrice: p(80), HighPriceVolume: 3, LowPriceVolume: 1},
		},
		7200: {
			1: {AvgLowPrice: p(85), LowPriceVolume: 7},
			3: {AvgHighPrice: p(310), AvgLowPrice: p(300), HighPriceVolume: 5, LowPriceVolume: 6},
		},
		10800: {
			2: {AvgLowPrice: p(190), LowPriceVolume: 8},
		},
		14400: {
			1: {AvgHighPrice: p(120), AvgLowPrice: p(100), HighPriceVolume: 11, LowPriceVolume: 12},
			3: {AvgHighPrice: p(320), HighPriceVolume: 9},
		},
		18000: {
			1: {AvgHighPrice: p(999999), AvgLowPrice: p(1), HighPriceVolume: 999, LowPriceVolume: 999},
		},
	}
	for ts, data := range rows {
		if _, err := s.InsertWindow(ts, data); err != nil {
			t.Fatalf("InsertWindow(%d): %v", ts, err)
		}
	}
}

func TestHourlyCacheSliceMatchesHourlyMetrics(t *testing.T) {
	s := newTestStore(t)
	populateHourlyCacheFixture(t, s)

	cache, err := s.LoadHourlyCache(3600, 18000, cacheTestBidQ)
	if err != nil {
		t.Fatalf("LoadHourlyCache: %v", err)
	}

	tests := []struct {
		name       string
		start, end int64
		itemIDs    []int64
	}{
		{name: "full range all items", start: 3600, end: 18000},
		{name: "middle sparse range", start: 7200, end: 14400},
		{name: "single first hour", start: 3600, end: 7200},
		{name: "single final hour", start: 14400, end: 18000},
		{name: "selected items", start: 3600, end: 18000, itemIDs: []int64{3, 1}},
		{name: "unknown item", start: 3600, end: 18000, itemIDs: []int64{999}},
		{name: "non-nil empty selection", start: 3600, end: 18000, itemIDs: []int64{}},
		{name: "empty range", start: 10800, end: 10800},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := cache.Slice(tt.start, tt.end, tt.itemIDs, cacheTestBidQ)
			if err != nil {
				t.Fatalf("Slice: %v", err)
			}
			want, err := s.HourlyMetrics(tt.start, tt.end-1, tt.itemIDs, cacheTestBidQ)
			if tt.start == tt.end {
				want = map[int64][]HourlyMetric{}
				err = nil
			}
			if err != nil {
				t.Fatalf("HourlyMetrics: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("cache mismatch\n got: %#v\nwant: %#v", got, want)
			}
		})
	}
}

func TestHourlyCacheRandomAlignedSlicesMatchHourlyMetrics(t *testing.T) {
	s := newTestStore(t)
	populateHourlyCacheFixture(t, s)
	cache, err := s.LoadHourlyCache(3600, 18000, cacheTestBidQ)
	if err != nil {
		t.Fatalf("LoadHourlyCache: %v", err)
	}

	rng := rand.New(rand.NewSource(781230))
	selections := [][]int64{nil, {}, {1}, {2}, {3}, {4}, {1, 3}, {4, 2, 999}}
	for i := 0; i < 250; i++ {
		left := rng.Intn(5)
		right := left + rng.Intn(5-left)
		start := int64(left+1) * 3600
		end := int64(right+1) * 3600
		itemIDs := selections[rng.Intn(len(selections))]

		got, err := cache.Slice(start, end, itemIDs, cacheTestBidQ)
		if err != nil {
			t.Fatalf("iteration %d Slice([%d,%d), %v): %v", i, start, end, itemIDs, err)
		}
		var want map[int64][]HourlyMetric
		if start == end {
			want = map[int64][]HourlyMetric{}
		} else {
			want, err = s.HourlyMetrics(start, end-1, itemIDs, cacheTestBidQ)
			if err != nil {
				t.Fatalf("iteration %d HourlyMetrics: %v", i, err)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("iteration %d cache mismatch for [%d,%d), ids=%v\n got: %#v\nwant: %#v", i, start, end, itemIDs, got, want)
		}
	}
}

func TestHourlyCacheBoundaryRowsAndSideVolumes(t *testing.T) {
	s := newTestStore(t)
	populateHourlyCacheFixture(t, s)
	cache, err := s.LoadHourlyCache(3600, 18000, cacheTestBidQ)
	if err != nil {
		t.Fatalf("LoadHourlyCache: %v", err)
	}

	got, err := cache.Slice(3600, 7200, []int64{1, 2, 4}, cacheTestBidQ)
	if err != nil {
		t.Fatalf("Slice: %v", err)
	}
	if len(got[1]) != 1 {
		t.Fatalf("expected one item 1 metric, got %#v", got[1])
	}
	h := got[1][0]
	if h.TS != 3600 || h.AskVolume != 5 || h.BidVolume != 4 || h.Volume != 9 {
		t.Errorf("unexpected item 1 metric identity/volumes: %+v", h)
	}
	if h.AskVWAP == nil || *h.AskVWAP != 106 || h.BidVWAP == nil || *h.BidVWAP != 87.5 {
		t.Errorf("unexpected item 1 VWAPs: %+v", h)
	}
	if len(got[2]) != 1 || got[2][0].AskVolume != 4 || got[2][0].BidVolume != 0 || got[2][0].BidVWAP != nil {
		t.Errorf("empty bid side was not preserved: %#v", got[2])
	}
	if len(got[4]) != 1 || got[4][0].AskVolume != 0 || got[4][0].BidVolume != 0 || got[4][0].Volume != 0 {
		t.Errorf("zero-volume observed hour was not preserved: %#v", got[4])
	}

	final, err := cache.Slice(14400, 18000, []int64{1}, cacheTestBidQ)
	if err != nil {
		t.Fatalf("final Slice: %v", err)
	}
	if len(final[1]) != 1 || final[1][0].TS != 14400 || final[1][0].AskVolume != 11 {
		t.Fatalf("row at end boundary leaked into cache: %#v", final[1])
	}
}

func TestHourlyCacheEmptyStoreAndEmptyLoadRange(t *testing.T) {
	s := newTestStore(t)
	for _, bounds := range [][2]int64{{0, 7200}, {3600, 3600}} {
		cache, err := s.LoadHourlyCache(bounds[0], bounds[1], cacheTestBidQ)
		if err != nil {
			t.Fatalf("LoadHourlyCache(%v): %v", bounds, err)
		}
		got, err := cache.Slice(bounds[0], bounds[1], nil, cacheTestBidQ)
		if err != nil {
			t.Fatalf("Slice(%v): %v", bounds, err)
		}
		if len(got) != 0 {
			t.Fatalf("expected empty slice for bounds %v, got %#v", bounds, got)
		}
	}
}

func TestLoadHourlyCacheRejectsInvalidBounds(t *testing.T) {
	s := newTestStore(t)
	tests := []struct {
		name       string
		start, end int64
	}{
		{name: "unaligned start", start: 1, end: 3600},
		{name: "unaligned end", start: 0, end: 3599},
		{name: "reversed", start: 7200, end: 3600},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := s.LoadHourlyCache(tt.start, tt.end, cacheTestBidQ); err == nil {
				t.Fatalf("LoadHourlyCache(%d, %d) unexpectedly succeeded", tt.start, tt.end)
			}
		})
	}
}

func TestHourlyCacheSliceRejectsInvalidContract(t *testing.T) {
	s := newTestStore(t)
	cache, err := s.LoadHourlyCache(3600, 18000, cacheTestBidQ)
	if err != nil {
		t.Fatalf("LoadHourlyCache: %v", err)
	}
	tests := []struct {
		name       string
		start, end int64
		bidQ       float64
	}{
		{name: "unaligned start", start: 3601, end: 7200, bidQ: cacheTestBidQ},
		{name: "unaligned end", start: 3600, end: 7199, bidQ: cacheTestBidQ},
		{name: "reversed", start: 10800, end: 7200, bidQ: cacheTestBidQ},
		{name: "before cache", start: 0, end: 7200, bidQ: cacheTestBidQ},
		{name: "after cache", start: 14400, end: 21600, bidQ: cacheTestBidQ},
		{name: "bidQ mismatch", start: 3600, end: 7200, bidQ: 0.2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := cache.Slice(tt.start, tt.end, nil, tt.bidQ); err == nil {
				t.Fatalf("Slice(%d, %d, bidQ=%g) unexpectedly succeeded", tt.start, tt.end, tt.bidQ)
			}
		})
	}
}

func TestNilHourlyCacheSliceReturnsError(t *testing.T) {
	var cache *HourlyCache
	if _, err := cache.Slice(0, 0, nil, cacheTestBidQ); err == nil {
		t.Fatal("nil HourlyCache Slice unexpectedly succeeded")
	}
}

// TestHourlyMetricsInterleavedItemsMatchItemOrderedRollup holds the
// key-order rollup to the item-ordered one on a dense market: many items'
// buckets interleave within every five minutes, so each item's open hour must
// stay its own while the others' rows pass, and an hour's reused buffers
// must carry nothing into the next (#456).
func TestHourlyMetricsInterleavedItemsMatchItemOrderedRollup(t *testing.T) {
	s := newTestStore(t)
	rng := rand.New(rand.NewSource(456))
	opt := func(v int64) *int64 {
		if rng.Intn(6) == 0 {
			return nil
		}
		return p(v)
	}
	const hours, items = 6, 9
	for ts := int64(3600); ts < 3600*(hours+1); ts += 300 {
		window := map[int64]Row{}
		for id := int64(1); id <= items; id++ {
			if rng.Intn(4) == 0 {
				continue // a bucket the item did not trade in
			}
			window[id] = Row{
				AvgHighPrice: opt(100 + rng.Int63n(50)), AvgLowPrice: opt(80 + rng.Int63n(50)),
				HighPriceVolume: rng.Int63n(5), LowPriceVolume: rng.Int63n(5),
			}
		}
		if _, err := s.InsertWindow(ts, window); err != nil {
			t.Fatalf("InsertWindow(%d): %v", ts, err)
		}
	}
	cache, err := s.LoadHourlyCache(3600, 3600*(hours+1), cacheTestBidQ)
	if err != nil {
		t.Fatalf("LoadHourlyCache: %v", err)
	}
	for _, ids := range [][]int64{nil, {3}, {2, 7, 9}} {
		want, err := cache.Slice(3600, 3600*(hours+1), ids, cacheTestBidQ)
		if err != nil {
			t.Fatalf("Slice(%v): %v", ids, err)
		}
		got, err := s.HourlyMetrics(3600, 3600*(hours+1)-1, ids, cacheTestBidQ)
		if err != nil {
			t.Fatalf("HourlyMetrics(%v): %v", ids, err)
		}
		if len(want) == 0 || !reflect.DeepEqual(got, want) {
			t.Fatalf("items %v: key-order rollup differs from the item-ordered one\n got: %#v\nwant: %#v", ids, got, want)
		}
	}
}
