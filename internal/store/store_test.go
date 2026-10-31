package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func p(v int64) *int64 { return &v }

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "market.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestInsertWindowAndLoadItemSeries(t *testing.T) {
	s := newTestStore(t)

	n, err := s.InsertWindow(1000, map[int64]Row{
		2: {AvgHighPrice: p(100), AvgLowPrice: p(90), HighPriceVolume: 5, LowPriceVolume: 3},
		3: {AvgLowPrice: p(80)},
	})
	if err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}
	if n != 2 {
		t.Errorf("InsertWindow: expected 2 rows inserted, got %d", n)
	}

	series, err := s.LoadItemSeries(2, nil, nil)
	if err != nil {
		t.Fatalf("LoadItemSeries: %v", err)
	}
	if len(series) != 1 || series[0].Timestamp != 1000 {
		t.Fatalf("unexpected series: %+v", series)
	}
}

// TestInsertWindowReplacesStalePartialRow pins the "INSERT OR REPLACE, not
// IGNORE" behavior: a re-collect over an existing (ts, item_id) heals a
// stale/partial row instead of keeping the old truncated values.
func TestInsertWindowReplacesStalePartialRow(t *testing.T) {
	s := newTestStore(t)

	if _, err := s.InsertWindow(1000, map[int64]Row{2: {AvgHighPrice: p(50), HighPriceVolume: 1}}); err != nil {
		t.Fatalf("first InsertWindow: %v", err)
	}
	if _, err := s.InsertWindow(1000, map[int64]Row{2: {AvgHighPrice: p(100), AvgLowPrice: p(90), HighPriceVolume: 5, LowPriceVolume: 3}}); err != nil {
		t.Fatalf("second InsertWindow: %v", err)
	}

	series, err := s.LoadItemSeries(2, nil, nil)
	if err != nil {
		t.Fatalf("LoadItemSeries: %v", err)
	}
	if len(series) != 1 {
		t.Fatalf("expected the row to be replaced in place, got %d rows: %+v", len(series), series)
	}
	if *series[0].AvgHighPrice != 100 || series[0].HighPriceVolume != 5 {
		t.Errorf("expected the healed row, got %+v", series[0])
	}
}

func TestLoadAllSeriesFiltersByItemIDsAndRange(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.InsertWindow(1000, map[int64]Row{
		2: {AvgHighPrice: p(100), HighPriceVolume: 1},
		3: {AvgHighPrice: p(200), HighPriceVolume: 1},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}
	if _, err := s.InsertWindow(1300, map[int64]Row{
		2: {AvgHighPrice: p(110), HighPriceVolume: 1},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}

	all, err := s.LoadAllSeries(nil, nil, nil)
	if err != nil {
		t.Fatalf("LoadAllSeries: %v", err)
	}
	if len(all) != 2 || len(all[2]) != 2 || len(all[3]) != 1 {
		t.Fatalf("unexpected LoadAllSeries(nil): %+v", all)
	}

	filtered, err := s.LoadAllSeries([]int64{2}, nil, nil)
	if err != nil {
		t.Fatalf("LoadAllSeries filtered: %v", err)
	}
	if len(filtered) != 1 || len(filtered[2]) != 2 {
		t.Fatalf("unexpected filtered LoadAllSeries: %+v", filtered)
	}

	start := int64(1300)
	ranged, err := s.LoadAllSeries(nil, &start, nil)
	if err != nil {
		t.Fatalf("LoadAllSeries ranged: %v", err)
	}
	if len(ranged) != 1 || len(ranged[2]) != 1 || ranged[2][0].Timestamp != 1300 {
		t.Fatalf("unexpected ranged LoadAllSeries: %+v", ranged)
	}
}

func TestHourlyMetrics(t *testing.T) {
	s := newTestStore(t)
	// Two 5-minute buckets in the same hour (ts=3600, ts=3900), item 2 trades
	// both sides in one bucket and only the sell side in the other.
	if _, err := s.InsertWindow(3600, map[int64]Row{
		2: {AvgHighPrice: p(100), AvgLowPrice: p(90), HighPriceVolume: 2, LowPriceVolume: 2},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}
	if _, err := s.InsertWindow(3900, map[int64]Row{
		2: {AvgHighPrice: p(110), HighPriceVolume: 3},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}

	metrics, err := s.HourlyMetrics(3600, 3900, nil, 0.3)
	if err != nil {
		t.Fatalf("HourlyMetrics: %v", err)
	}
	hours := metrics[2]
	if len(hours) != 1 {
		t.Fatalf("expected one rolled-up hour, got %d: %+v", len(hours), hours)
	}
	h := hours[0]
	if h.TS != 3600 {
		t.Errorf("expected TS=3600, got %d", h.TS)
	}
	// ask_vwap = (100*2 + 110*3) / (2+3) = 500/5 = 106
	if h.AskVWAP == nil || *h.AskVWAP != 106 {
		t.Errorf("expected AskVWAP=106, got %v", h.AskVWAP)
	}
	// bid_vwap = 90*2 / 2 = 90 (only one bucket traded the sell side)
	if h.BidVWAP == nil || *h.BidVWAP != 90 {
		t.Errorf("expected BidVWAP=90, got %v", h.BidVWAP)
	}
	// hv = 2+3 = 5, lv = 2+0 = 2, Volume = both sides summed = 7.
	if h.AskVolume != 5 || h.BidVolume != 2 {
		t.Errorf("expected side volumes ask=5 bid=2, got ask=%d bid=%d", h.AskVolume, h.BidVolume)
	}
	if h.Volume != 7 {
		t.Errorf("expected Volume=7 (both sides summed), got %d", h.Volume)
	}
	// ask_q at 1-0.3=0.7: cumulative weight over sorted [100(w2), 110(w3)]
	// is [0.4, 1.0]; first bucket >= 0.7 is the 110 bucket.
	if h.AskQ == nil || *h.AskQ != 110 {
		t.Errorf("expected AskQ=110, got %v", h.AskQ)
	}
	// bid_q at 0.3: only one observed bucket (90, w2), so any quantile
	// resolves to it.
	if h.BidQ == nil || *h.BidQ != 90 {
		t.Errorf("expected BidQ=90, got %v", h.BidQ)
	}
}

// TestHourlyMetricsForItemsMatchesWholeWindow pins the item-restricted read,
// which seeks each bucket instead of scanning the window, to the whole-window
// read: the same rollups for the requested items, including off-grid
// timestamps, rows on both inclusive bounds, and nothing from outside them.
func TestHourlyMetricsForItemsMatchesWholeWindow(t *testing.T) {
	s := newTestStore(t)
	windows := map[int64]map[int64]Row{
		3599: {1: {AvgHighPrice: p(1), HighPriceVolume: 1}},
		3600: {1: {AvgHighPrice: p(100), AvgLowPrice: p(90), HighPriceVolume: 2, LowPriceVolume: 3}, 2: {AvgHighPrice: p(200), HighPriceVolume: 1}},
		3601: {1: {AvgHighPrice: p(104), HighPriceVolume: 5}},
		4000: {2: {AvgLowPrice: p(190), LowPriceVolume: 4}},
		7200: {3: {AvgHighPrice: p(300), HighPriceVolume: 2}},
		7317: {1: {AvgLowPrice: p(95), LowPriceVolume: 6}, 3: {AvgLowPrice: p(280), LowPriceVolume: 1}},
		7500: {1: {AvgHighPrice: p(108), HighPriceVolume: 2}},
		7501: {1: {AvgHighPrice: p(999), HighPriceVolume: 999}},
	}
	for ts, data := range windows {
		if _, err := s.InsertWindow(ts, data); err != nil {
			t.Fatalf("InsertWindow(%d): %v", ts, err)
		}
	}
	all, err := s.HourlyMetrics(3600, 7500, nil, 0.3)
	if err != nil {
		t.Fatalf("HourlyMetrics(all): %v", err)
	}
	for _, ids := range [][]int64{{1}, {2}, {1, 3}, {4}, {}} {
		got, err := s.HourlyMetrics(3600, 7500, ids, 0.3)
		if err != nil {
			t.Fatalf("HourlyMetrics(%v): %v", ids, err)
		}
		want := map[int64][]HourlyMetric{}
		for _, id := range ids {
			if rows, ok := all[id]; ok {
				want[id] = rows
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("items %v:\n got: %#v\nwant: %#v", ids, got, want)
		}
	}
	if got := all[1]; len(got) != 2 || got[0].AskVolume != 7 || got[1].AskVolume != 2 {
		t.Fatalf("item 1's hours = %#v, want 3600 and 7200 without the out-of-window rows", got)
	}
}

// BenchmarkHourlyMetricsOneItem is the on-demand Quote's history read: one
// item over the Prefilter's 168 hours of a market with many items. Its cost
// should follow the window's buckets, not its rows.
func BenchmarkHourlyMetricsOneItem(b *testing.B) {
	s, err := Open(filepath.Join(b.TempDir(), "market.db"))
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer s.Close()
	const hours, items = 168, 1000
	window := make(map[int64]Row, items)
	for id := int64(1); id <= items; id++ {
		window[id] = Row{AvgHighPrice: p(100 + id), AvgLowPrice: p(90 + id), HighPriceVolume: 3, LowPriceVolume: 4}
	}
	for ts := int64(3600); ts < 3600*(hours+1); ts += BucketSeconds {
		if _, err := s.InsertWindow(ts, window); err != nil {
			b.Fatalf("InsertWindow(%d): %v", ts, err)
		}
	}
	b.ResetTimer()
	for b.Loop() {
		if _, err := s.HourlyMetrics(3600, 3600*(hours+1)-1, []int64{items / 2}, 0.3); err != nil {
			b.Fatal(err)
		}
	}
}

func TestHourlyMetricsNilSideWhenNoTrades(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.InsertWindow(3600, map[int64]Row{
		2: {AvgHighPrice: p(100), HighPriceVolume: 2},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}
	metrics, err := s.HourlyMetrics(3600, 3600, nil, 0.3)
	if err != nil {
		t.Fatalf("HourlyMetrics: %v", err)
	}
	h := metrics[2][0]
	if h.BidVWAP != nil {
		t.Errorf("expected a nil BidVWAP (no sell-side trades that hour), got %v", *h.BidVWAP)
	}
	if h.BidQ != nil {
		t.Errorf("expected a nil BidQ (no sell-side trades that hour), got %v", *h.BidQ)
	}
}

// TestScanBucketVolumes pins the three properties its caller
// (internal/backtest's sliding top-volume window) relies on and cannot check
// for itself: rows arrive ascending by ts then item ID, the [startTS, endTS]
// range is inclusive at both ends, and Volume is both sides summed --
// including the zero-volume buckets that still make an item PRESENT in a
// window.
func TestScanBucketVolumes(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.InsertWindow(1000, map[int64]Row{
		3: {HighPriceVolume: 100, LowPriceVolume: 50},
		2: {HighPriceVolume: 10, LowPriceVolume: 5},
		4: {HighPriceVolume: 0, LowPriceVolume: 0},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}
	if _, err := s.InsertWindow(1300, map[int64]Row{
		2: {HighPriceVolume: 7, LowPriceVolume: 0},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}
	if _, err := s.InsertWindow(1600, map[int64]Row{
		3: {HighPriceVolume: 1, LowPriceVolume: 1},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}

	var got []BucketVolume
	if err := s.ScanBucketVolumes(1000, 1300, func(bv BucketVolume) error {
		got = append(got, bv)
		return nil
	}); err != nil {
		t.Fatalf("ScanBucketVolumes: %v", err)
	}
	want := []BucketVolume{
		{TS: 1000, ItemID: 2, Volume: 15},
		{TS: 1000, ItemID: 3, Volume: 150},
		{TS: 1000, ItemID: 4, Volume: 0},
		{TS: 1300, ItemID: 2, Volume: 7},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("scanned %v, want %v (ts ASC, item_id ASC, endTS inclusive, 1600 excluded)", got, want)
	}

	// An error from fn stops the scan and is returned verbatim.
	sentinel := errors.New("stop here")
	seen := 0
	err := s.ScanBucketVolumes(1000, 1600, func(BucketVolume) error {
		seen++
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected the callback's own error, got %v", err)
	}
	if seen != 1 {
		t.Fatalf("callback ran %d times after returning an error, want 1", seen)
	}
}

func TestDerivedMissingWindows(t *testing.T) {
	s := newTestStore(t)
	// Present: 0, 600. Missing: 300 (a gap in the middle).
	if _, err := s.InsertWindow(0, map[int64]Row{1: {HighPriceVolume: 1}}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}
	if _, err := s.InsertWindow(600, map[int64]Row{1: {HighPriceVolume: 1}}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}

	missing, err := s.DerivedMissingWindows(0, 600, 0)
	if err != nil {
		t.Fatalf("DerivedMissingWindows: %v", err)
	}
	if len(missing) != 1 || missing[0] != 300 {
		t.Fatalf("expected [300], got %v", missing)
	}
}

func TestCoveredWindowsUsesGlobalRowCounts(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.InsertWindow(0, map[int64]Row{1: {HighPriceVolume: 1}}); err != nil {
		t.Fatalf("InsertWindow(0): %v", err)
	}
	if _, err := s.InsertWindow(300, map[int64]Row{
		1: {HighPriceVolume: 1},
		2: {LowPriceVolume: 1},
	}); err != nil {
		t.Fatalf("InsertWindow(300): %v", err)
	}
	if _, err := s.InsertWindow(600, map[int64]Row{2: {LowPriceVolume: 1}}); err != nil {
		t.Fatalf("InsertWindow(600): %v", err)
	}

	covered, err := s.CoveredWindows(1, 899, 2)
	if err != nil {
		t.Fatalf("CoveredWindows: %v", err)
	}
	if len(covered) != 1 {
		t.Fatalf("CoveredWindows = %v, want only timestamp 300", covered)
	}
	if _, ok := covered[300]; !ok {
		t.Fatalf("CoveredWindows = %v, want timestamp 300", covered)
	}
}

func TestCoveredWindowBoundsUsesCoveredTimestamps(t *testing.T) {
	s := newTestStore(t)
	for ts, rows := range map[int64]map[int64]Row{
		0:   {1: {HighPriceVolume: 1}},
		300: {1: {HighPriceVolume: 1}, 2: {LowPriceVolume: 1}},
		600: {2: {LowPriceVolume: 1}, 3: {HighPriceVolume: 1}},
		900: {3: {HighPriceVolume: 1}},
	} {
		if _, err := s.InsertWindow(ts, rows); err != nil {
			t.Fatalf("InsertWindow(%d): %v", ts, err)
		}
	}

	first, last, err := s.CoveredWindowBounds(2)
	if err != nil {
		t.Fatalf("CoveredWindowBounds: %v", err)
	}
	if first == nil || last == nil || *first != 300 || *last != 600 {
		t.Fatalf("CoveredWindowBounds = (%v, %v), want (300, 600)", first, last)
	}
}

func TestDerivedCoverageSummaryEmpty(t *testing.T) {
	s := newTestStore(t)
	cov, err := s.DerivedCoverageSummary(0)
	if err != nil {
		t.Fatalf("DerivedCoverageSummary: %v", err)
	}
	if cov.FirstTS != nil || cov.LastTS != nil || cov.WindowCount != 0 || cov.ExpectedWindowCount != 0 || cov.Coverage != 0 || cov.RowCount != 0 {
		t.Errorf("expected an all-zero summary on an empty table, got %+v", cov)
	}
}

func TestLatestCollectedTimestampAtOrBefore(t *testing.T) {
	s := newTestStore(t)
	got, err := s.LatestCollectedTimestampAtOrBefore(10_000)
	if err != nil {
		t.Fatalf("empty query: %v", err)
	}
	if got != nil {
		t.Fatalf("empty query = %d, want nil", *got)
	}
	for _, ts := range []int64{300, 900, 1800} {
		if _, err := s.InsertWindow(ts, map[int64]Row{1: {HighPriceVolume: 1}}); err != nil {
			t.Fatalf("InsertWindow(%d): %v", ts, err)
		}
	}
	tests := []struct {
		bound int64
		want  *int64
	}{
		{bound: 299, want: nil},
		{bound: 300, want: p(300)},
		{bound: 899, want: p(300)},
		{bound: 900, want: p(900)},
		{bound: 10_000, want: p(1800)},
	}
	for _, tt := range tests {
		got, err := s.LatestCollectedTimestampAtOrBefore(tt.bound)
		if err != nil {
			t.Fatalf("bound %d: %v", tt.bound, err)
		}
		if (got == nil) != (tt.want == nil) || got != nil && *got != *tt.want {
			t.Errorf("bound %d: got %v, want %v", tt.bound, got, tt.want)
		}
	}
}

// TestDerivedCoverageExcludesPhantomWindows pins the phantom-window
// exclusion described in the package doc comment: a window only counts as
// present if it has at least MinWindowRows rows -- an empty/degenerate
// window must not inflate window_count.
func TestDerivedCoverageSummary(t *testing.T) {
	s := newTestStore(t)
	// 3 consecutive buckets present (0, 300, 600); 3rd is skipped (900
	// missing) then one more present (1200) -- 4 present out of 5 expected.
	for _, ts := range []int64{0, 300, 600, 1200} {
		if _, err := s.InsertWindow(ts, map[int64]Row{1: {HighPriceVolume: 1}}); err != nil {
			t.Fatalf("InsertWindow(%d): %v", ts, err)
		}
	}
	cov, err := s.DerivedCoverageSummary(0)
	if err != nil {
		t.Fatalf("DerivedCoverageSummary: %v", err)
	}
	if cov.FirstTS == nil || *cov.FirstTS != 0 || cov.LastTS == nil || *cov.LastTS != 1200 {
		t.Fatalf("unexpected first/last ts: %+v", cov)
	}
	if cov.ExpectedWindowCount != 5 {
		t.Errorf("expected ExpectedWindowCount=5 ((1200-0)/300+1), got %d", cov.ExpectedWindowCount)
	}
	if cov.WindowCount != 4 {
		t.Errorf("expected WindowCount=4, got %d", cov.WindowCount)
	}
	if cov.RowCount != 4 {
		t.Errorf("expected RowCount=4 (one row per bucket, one item), got %d", cov.RowCount)
	}
	wantCoverage := 4.0 / 5.0
	if cov.Coverage != wantCoverage {
		t.Errorf("expected Coverage=%v, got %v", wantCoverage, cov.Coverage)
	}
}
