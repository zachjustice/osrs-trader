package store

import (
	"database/sql"
	"math/rand"
	"path/filepath"
	"reflect"
	"testing"
)

// seedDenseMarket writes hours of interleaved buckets for items 1..items,
// leaving some buckets, sides and whole hours empty, starting at hour 3600.
func seedDenseMarket(t *testing.T, s *Store, rng *rand.Rand, hours, items int) {
	t.Helper()
	opt := func(v int64) *int64 {
		if rng.Intn(6) == 0 {
			return nil
		}
		return p(v)
	}
	for ts := int64(3600); ts < 3600*int64(hours+1); ts += BucketSeconds {
		if (ts/3600)%5 == 0 {
			continue // an hour the collector missed entirely
		}
		window := map[int64]Row{}
		for id := int64(1); id <= int64(items); id++ {
			if rng.Intn(4) == 0 {
				continue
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
}

// assertMatchesRaw holds the market-wide HourlyMetrics read, which serves
// complete hours from the hourly rollup, to the raw five_minute rollup over
// the same inclusive window.
func assertMatchesRaw(t *testing.T, s *Store, start, end int64, bidQ float64) {
	t.Helper()
	got, err := s.HourlyMetrics(start, end, nil, bidQ)
	if err != nil {
		t.Fatalf("HourlyMetrics(%d, %d): %v", start, end, err)
	}
	want, err := s.rawHourlyMetrics(start, end, nil, bidQ)
	if err != nil {
		t.Fatalf("rawHourlyMetrics(%d, %d): %v", start, end, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("window [%d, %d] bidQ %g: rolled-up read differs from the raw rollup\n got: %#v\nwant: %#v", start, end, bidQ, got, want)
	}
}

// TestHourlyMetricsRollupMatchesRawOverUnalignedWindows covers the scheduler's
// window shape: a start and end anywhere inside an hour, so the first and last
// hours are partial and come from five_minute while the rest come from the
// rollup, including hours with no rows at all.
func TestHourlyMetricsRollupMatchesRawOverUnalignedWindows(t *testing.T) {
	s := newTestStore(t)
	rng := rand.New(rand.NewSource(465))
	const hours = 12
	seedDenseMarket(t, s, rng, hours, 7)
	windows := [][2]int64{
		{3600, 3600*(hours+1) - 1}, // aligned: every hour complete
		{3600 + 1200, 3600*hours + 2100},
		{3600*3 + 299, 3600*3 + 3000}, // inside one hour: no complete hour
		{3600*2 + 600, 3600*4 + 600},  // one complete hour between partial ends
		{0, 3600 * (hours + 2)},       // reaches past the data on both sides
	}
	for i := 0; i < 20; i++ {
		start := 3600 + rng.Int63n(3600*hours)
		windows = append(windows, [2]int64{start, start + rng.Int63n(3600*6)})
	}
	for _, w := range windows {
		assertMatchesRaw(t, s, w[0], w[1], cacheTestBidQ)
	}
	// A second pass reads the hours the first one rolled up.
	for _, w := range windows {
		assertMatchesRaw(t, s, w[0], w[1], cacheTestBidQ)
	}
}

// TestHourlyMetricsRollupFollowsEveryWriteToFiveMinute changes rolled-up hours
// through InsertWindow and through plain SQL, as the e2e harness and older
// collectors write, and expects the next read to reflect each change.
func TestHourlyMetricsRollupFollowsEveryWriteToFiveMinute(t *testing.T) {
	s := newTestStore(t)
	rng := rand.New(rand.NewSource(4650))
	const hours = 6
	seedDenseMarket(t, s, rng, hours, 5)
	start, end := int64(3600+900), int64(3600*hours+1800)
	assertMatchesRaw(t, s, start, end, cacheTestBidQ)

	// A late window heals a bucket and adds one the hour was missing.
	if _, err := s.InsertWindow(3600*2+600, map[int64]Row{
		1: {AvgHighPrice: p(5000), AvgLowPrice: p(4000), HighPriceVolume: 40, LowPriceVolume: 30},
		9: {AvgLowPrice: p(77), LowPriceVolume: 2},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}
	assertMatchesRaw(t, s, start, end, cacheTestBidQ)

	// A backfill into an hour that had no rows when it was rolled up.
	if _, err := s.InsertWindow(3600*5+300, map[int64]Row{
		2: {AvgHighPrice: p(120), AvgLowPrice: p(110), HighPriceVolume: 3, LowPriceVolume: 4},
	}); err != nil {
		t.Fatalf("InsertWindow: %v", err)
	}
	assertMatchesRaw(t, s, start, end, cacheTestBidQ)

	for _, stmt := range []string{
		`UPDATE five_minute SET high_price_volume = high_price_volume + 7 WHERE ts = 3600*3 + 900`,
		`UPDATE five_minute SET ts = 3600*5 + 1500 WHERE ts = 3600*3 + 1200 AND item_id = 1`,
		`DELETE FROM five_minute WHERE ts = 3600*6 + 300`,
		`INSERT OR REPLACE INTO five_minute VALUES (3600*2 + 0, 3, 999, 888, 9, 9)`,
	} {
		if _, err := s.db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
		assertMatchesRaw(t, s, start, end, cacheTestBidQ)
	}
}

// TestHourlyMetricsRollupKeepsEachQuantile asks for the same hours at two
// quantiles in turn; neither may be served the other's intra-hour prices.
func TestHourlyMetricsRollupKeepsEachQuantile(t *testing.T) {
	s := newTestStore(t)
	seedDenseMarket(t, s, rand.New(rand.NewSource(46500)), 5, 4)
	start, end := int64(3600+60), int64(3600*5+60)
	for _, q := range []float64{cacheTestBidQ, 0.1, cacheTestBidQ} {
		assertMatchesRaw(t, s, start, end, q)
	}
}

// The write happens after the first rollup and before HourlyMetrics reads it.
// A collector's trigger clears the marker but leaves the old hourly rows.
func TestHourlyMetricsRetriesHourChangedAfterRollup(t *testing.T) {
	s := newTestStore(t)
	for _, ts := range []int64{3600, 3900} {
		if _, err := s.InsertWindow(ts, map[int64]Row{
			1: {AvgHighPrice: p(100), AvgLowPrice: p(90), HighPriceVolume: 2, LowPriceVolume: 2},
		}); err != nil {
			t.Fatal(err)
		}
	}
	changed := false
	got, err := s.hourlyMetrics(3600, 7199, nil, cacheTestBidQ, func(first, last int64, q float64) error {
		if err := s.rollUp(first, last, q); err != nil {
			return err
		}
		if !changed {
			changed = true
			_, err := s.db.Exec(`UPDATE five_minute SET avg_low_price = 50 WHERE ts = 3900 AND item_id = 1`)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want, err := s.rawHourlyMetrics(3600, 7199, nil, cacheTestBidQ)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("hour changed after rollup: got %#v, want %#v", got, want)
	}
}

func TestHourlyMetricsRetriesQuantileChangedAfterRollup(t *testing.T) {
	s := newTestStore(t)
	for ts, price := range map[int64]int64{3600: 90, 3900: 150} {
		if _, err := s.InsertWindow(ts, map[int64]Row{
			1: {AvgHighPrice: p(price + 10), AvgLowPrice: p(price), HighPriceVolume: 2, LowPriceVolume: 2},
		}); err != nil {
			t.Fatal(err)
		}
	}
	changed := false
	got, err := s.hourlyMetrics(3600, 7199, nil, cacheTestBidQ, func(first, last int64, q float64) error {
		if err := s.rollUp(first, last, q); err != nil {
			return err
		}
		if !changed {
			changed = true
			return s.rollUp(first, last, 0.9)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want, err := s.rawHourlyMetrics(3600, 7199, nil, cacheTestBidQ)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("quantile changed after rollup: got %#v, want %#v", got, want)
	}
}

// TestHourlyMetricsRollupOnMarketDBWrittenBeforeIt opens a market.db whose
// five_minute rows were written before the rollup existed, as every
// production market.db was, and expects its first read to be complete.
func TestHourlyMetricsRollupOnMarketDBWrittenBeforeIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "market.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE five_minute (
		ts INTEGER NOT NULL, item_id INTEGER NOT NULL,
		avg_high_price INTEGER, avg_low_price INTEGER,
		high_price_volume INTEGER NOT NULL DEFAULT 0, low_price_volume INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (ts, item_id)) WITHOUT ROWID`); err != nil {
		t.Fatal(err)
	}
	for ts := int64(3600); ts < 3600*4; ts += BucketSeconds {
		if _, err := db.Exec(`INSERT INTO five_minute VALUES (?, 1, ?, ?, 2, 3)`, ts, 100+ts%7, 90+ts%5); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	got, err := s.HourlyMetrics(3600+600, 3600*4-1, nil, cacheTestBidQ)
	if err != nil {
		t.Fatalf("HourlyMetrics: %v", err)
	}
	if len(got[1]) != 3 {
		t.Fatalf("item 1 history = %d hours, want 3 (one partial, two complete)", len(got[1]))
	}
	assertMatchesRaw(t, s, 3600+600, 3600*4-1, cacheTestBidQ)
}
