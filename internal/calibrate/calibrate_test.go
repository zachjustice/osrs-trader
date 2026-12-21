package calibrate

import (
	"context"
	"database/sql"
	"math"
	"math/rand"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

func almostEqual(a, b, eps float64) bool {
	return math.Abs(a-b) <= eps
}

// -- Spearman -----------------------------------------------------------

// TestSpearmanHandComputed pins the rank-correlation implementation against
// a hand-worked example with a tie, computed independently of the code
// under test: x has a genuine tie at rank (2,3), and the expected value
// below was derived by the textbook formula (average ranks, then Pearson on
// the ranks) rather than by running this function and copying its output --
// a fixture pinned against itself would validate nothing.
//
// x = [1, 2, 2, 4]  -> ranks [1, 2.5, 2.5, 4]
// y = [1, 3, 2, 4]  -> ranks [1, 3,   2,   4]
// Pearson on those two rank vectors: mean_rx=2.5, mean_ry=2.5
//
//	dx = [-1.5, 0, 0, 1.5], dy = [-1.5, 0.5, -0.5, 1.5]
//	cov = 1.5*1.5 + 0 + 0 + 1.5*1.5 = 4.5
//	var(rx) = 1.5^2*2 = 4.5, var(ry) = 1.5^2+0.5^2+0.5^2+1.5^2 = 5.0
//	r = 4.5 / sqrt(4.5*5.0) = 4.5 / sqrt(22.5) = 4.5 / 4.7434... = 0.94868...
func TestSpearmanHandComputed(t *testing.T) {
	x := []float64{1, 2, 2, 4}
	y := []float64{1, 3, 2, 4}
	want := 4.5 / math.Sqrt(4.5*5.0)
	got := Spearman(x, y)
	if !almostEqual(got, want, 1e-9) {
		t.Errorf("Spearman = %v, want %v", got, want)
	}
}

func TestSpearmanPerfectMonotone(t *testing.T) {
	x := []float64{1, 2, 3, 4, 5}
	y := []float64{10, 20, 30, 40, 50}
	if got := Spearman(x, y); !almostEqual(got, 1.0, 1e-9) {
		t.Errorf("Spearman = %v, want 1.0", got)
	}
	// Reversing y should give perfect negative correlation.
	yRev := []float64{50, 40, 30, 20, 10}
	if got := Spearman(x, yRev); !almostEqual(got, -1.0, 1e-9) {
		t.Errorf("Spearman(reversed) = %v, want -1.0", got)
	}
}

func TestSpearmanDegenerateInputs(t *testing.T) {
	if got := Spearman([]float64{1}, []float64{1}); got != 0 {
		t.Errorf("single point: got %v, want 0", got)
	}
	if got := Spearman([]float64{1, 2}, []float64{1}); got != 0 {
		t.Errorf("mismatched lengths: got %v, want 0", got)
	}
	if got := Spearman([]float64{5, 5, 5}, []float64{1, 2, 3}); got != 0 {
		t.Errorf("zero-variance x: got %v, want 0", got)
	}
}

// -- calibration window alignment ---------------------------------------

// TestFloorMillisToBucketSecondsFloorsDownNotNearest confirms flooring, not
// rounding: a window endpoint mid-bucket must fall back to the start of its
// own bucket so the trailing partial bucket is excluded from evidence.
func TestFloorMillisToBucketSecondsFloorsDownNotNearest(t *testing.T) {
	cases := []struct {
		tsMS int64
		want int64
	}{
		{1785972300 * 1000, 1785972300}, // already on the grid
		{1785972301 * 1000, 1785972300}, // 1s past a boundary floors back to it
		{1785972599 * 1000, 1785972300}, // 1s before the next boundary still floors back
		{1785972600 * 1000, 1785972600}, // exactly the next boundary
	}
	for _, c := range cases {
		if got := floorMillisToBucketSeconds(c.tsMS); got != c.want {
			t.Errorf("floorMillisToBucketSeconds(%d) = %d, want %d", c.tsMS, got, c.want)
		}
	}
}

func TestCeilMillisToBucketSecondsPreservesExactBoundary(t *testing.T) {
	cases := []struct {
		tsMS int64
		want int64
	}{
		{1785972300 * 1000, 1785972300},   // exact boundary stays on that boundary
		{1785972300*1000 + 1, 1785972600}, // a 1ms partial bucket is skipped
		{1785972301 * 1000, 1785972600},   // a whole-second offset is also skipped
		{1785972599 * 1000, 1785972600},   // 1s before the next boundary
		{1785972600 * 1000, 1785972600},   // exact next boundary stays there
	}
	for _, c := range cases {
		if got := ceilMillisToBucketSeconds(c.tsMS); got != c.want {
			t.Errorf("ceilMillisToBucketSeconds(%d) = %d, want %d", c.tsMS, got, c.want)
		}
	}
}

// TestCalibrationWindowExcludesPartialPostingBucket proves that calibration
// uses only complete buckets after an off-boundary post. The posting bucket's
// much larger touched volume is not evidence available during the offer's
// full exposure, while the next complete bucket is.
func TestCalibrationWindowExcludesPartialPostingBucket(t *testing.T) {
	bucketStart := int64(1785972300)       // on the grid
	postedMS := (bucketStart + 240) * 1000 // one minute before the next boundary
	horizonSeconds := int64(360)           // retains exactly the next complete bucket

	windowStart, windowEnd := calibrationWindow(postedMS, horizonSeconds)
	if windowStart != bucketStart+store.BucketSeconds {
		t.Fatalf("windowStart = %d, want %d", windowStart, bucketStart+store.BucketSeconds)
	}

	price := 100.0
	pts := []store.SeriesPoint{
		{Timestamp: bucketStart, AvgLowPrice: ptrI(95), LowPriceVolume: 500},
		{Timestamp: bucketStart + store.BucketSeconds, AvgLowPrice: ptrI(95), LowPriceVolume: 7},
	}
	present, expected := bucketCoverage(coverageFromSeries(pts).covered, windowStart, windowEnd)
	if present != 1 || expected != 1 {
		t.Fatalf("bucketCoverage = %d/%d, want literal retained range 1/1", present, expected)
	}
	v := touchedVolume(pts, windowStart, windowEnd, price, true)
	if v != 7 {
		t.Errorf("touchedVolume = %v, want 7 from only the later complete bucket", v)
	}
}

// TestCalibrationWindowExcludesSubsecondPostingBucket covers the precision
// edge that whole-second timestamps cannot expose: one millisecond after an
// exact boundary makes the posting bucket partial and therefore unusable.
func TestCalibrationWindowExcludesSubsecondPostingBucket(t *testing.T) {
	bucketStart := int64(1785972300)
	postedMS := bucketStart*1000 + 1

	windowStart, windowEnd := calibrationWindow(postedMS, 600)
	if windowStart != bucketStart+store.BucketSeconds || windowEnd != bucketStart+2*store.BucketSeconds {
		t.Fatalf("calibrationWindow = [%d, %d), want [%d, %d)",
			windowStart, windowEnd, bucketStart+store.BucketSeconds, bucketStart+2*store.BucketSeconds)
	}
	pts := []store.SeriesPoint{
		{Timestamp: bucketStart, AvgLowPrice: ptrI(95), LowPriceVolume: 500},
		{Timestamp: bucketStart + store.BucketSeconds, AvgLowPrice: ptrI(95), LowPriceVolume: 7},
	}
	completed := bucketStart + 100
	o := mkOffer(1, true, 100, 1, 1, bucketStart, &completed)
	postedAtMS := *o.PostedAtMs + 1
	o.PostedAtMs = &postedAtMS
	got := classifyOffer(o, pts, coverageFromSeries(pts), 600)
	if got.reason != "" || got.obs.touchedV != 7 {
		t.Fatalf("classifyOffer = reason %q, touched volume %v; want no discard and 7 with the 1ms-partial posting bucket excluded",
			got.reason, got.obs.touchedV)
	}
}

func TestHorizonMillisPreservesFractionalSeconds(t *testing.T) {
	got, err := horizonMillis(1.5 / 3600)
	if err != nil {
		t.Fatalf("horizonMillis: %v", err)
	}
	if got != 1500 {
		t.Fatalf("horizonMillis(1.5s) = %d, want 1500ms", got)
	}
	if _, err := horizonMillis(0.0005 / 3600); err == nil {
		t.Fatal("sub-millisecond horizon unexpectedly accepted")
	}
}

func ptrI(v int64) *int64 { return &v }

// -- classifyOffer: clean vs. censored split -----------------------------

func mkOffer(itemID int64, isBuy bool, price, qtyFilled, qtyTotal int64, postedS int64, completedS *int64) journal.Offer {
	postedMs := postedS * 1000
	rec := journal.OfferRecord{
		ItemID: itemID, IsBuy: isBuy, Price: price,
		QtyFilled: qtyFilled, QtyTotal: qtyTotal, PostedAtMs: &postedMs,
	}
	if completedS != nil {
		cMs := *completedS * 1000
		rec.CompletedAtMs = &cMs
	}
	return journal.Offer{OfferRecord: rec}
}

func seriesFullyPresent(start, end int64, low, high int64, lowVol, highVol int64) []store.SeriesPoint {
	var out []store.SeriesPoint
	for ts := start; ts < end; ts += store.BucketSeconds {
		out = append(out, store.SeriesPoint{
			Timestamp: ts, AvgLowPrice: ptrI(low), AvgHighPrice: ptrI(high),
			LowPriceVolume: lowVol, HighPriceVolume: highVol,
		})
	}
	return out
}

func coverageFromSeries(pts []store.SeriesPoint) marketCoverage {
	c := marketCoverage{covered: make(map[int64]struct{}, len(pts))}
	for _, p := range pts {
		c.covered[p.Timestamp] = struct{}{}
		if c.firstTS == nil || p.Timestamp < *c.firstTS {
			first := p.Timestamp
			c.firstTS = &first
		}
		if c.lastTS == nil || p.Timestamp > *c.lastTS {
			last := p.Timestamp
			c.lastTS = &last
		}
	}
	return c
}

func TestClassifyOfferCleanVsCensored(t *testing.T) {
	const horizonSeconds = 3600 // 1h window
	posted := int64(1785972300)
	pts := seriesFullyPresent(posted-3600, posted+2*horizonSeconds, 90, 110, 1000, 1000)
	coverage := coverageFromSeries(pts)

	t.Run("clean: completed inside the window", func(t *testing.T) {
		completed := posted + 1800 // 30m in, inside the 1h window
		o := mkOffer(1, true, 100, 50, 100, posted, &completed)
		c := classifyOffer(o, pts, coverage, horizonSeconds)
		if c.reason != "" {
			t.Fatalf("unexpected discard reason %q", c.reason)
		}
		if c.censored {
			t.Errorf("expected clean, got censored")
		}
	})

	t.Run("separate: cancelled before the horizon", func(t *testing.T) {
		completed := posted + 1800
		o := mkOffer(1, true, 100, 50, 100, posted, &completed)
		o.State = "CANCELLED_BUY"
		c := classifyOffer(o, pts, coverage, horizonSeconds)
		if c.reason != "" || c.kind != cohortCancelledWithin || c.censored {
			t.Fatalf("got reason=%q kind=%v censored=%v, want early-cancel cohort", c.reason, c.kind, c.censored)
		}
	})

	t.Run("censored: lifetime exceeds the window", func(t *testing.T) {
		completed := posted + 2*horizonSeconds // 2h, outran the 1h window
		o := mkOffer(1, true, 100, 50, 100, posted, &completed)
		c := classifyOffer(o, pts, coverage, horizonSeconds)
		if c.reason != "" {
			t.Fatalf("unexpected discard reason %q", c.reason)
		}
		if !c.censored {
			t.Errorf("expected censored (lifetime > window)")
		}
		if !c.hasLifetime {
			t.Errorf("expected hasLifetime true when CompletedAtMs is present")
		}
	})

	t.Run("censored: cancellation after the window stays distinct", func(t *testing.T) {
		completed := posted + 2*horizonSeconds
		o := mkOffer(1, true, 100, 50, 100, posted, &completed)
		o.State = "CANCELLED_BUY"
		c := classifyOffer(o, pts, coverage, horizonSeconds)
		if c.reason != "" || c.kind != cohortCancelledAfter || !c.censored {
			t.Fatalf("got reason=%q kind=%v censored=%v, want late-cancel cohort", c.reason, c.kind, c.censored)
		}
	})

	t.Run("censored: still open, no completed timestamp", func(t *testing.T) {
		o := mkOffer(1, true, 100, 50, 100, posted, nil)
		c := classifyOffer(o, pts, coverage, horizonSeconds)
		if c.reason != "" {
			t.Fatalf("unexpected discard reason %q", c.reason)
		}
		if !c.censored {
			t.Errorf("expected censored (still open)")
		}
		if c.hasLifetime {
			t.Errorf("expected hasLifetime false with no CompletedAtMs -- no time info to project from")
		}
	})
}

func TestClassifyOfferUsesExactMillisecondLifecycleBoundary(t *testing.T) {
	const horizonMS = int64(5 * 60 * 1000)
	posted := int64(1785972300)
	completedMS := posted*1000 + horizonMS + 1
	o := mkOffer(1, true, 100, 50, 100, posted, nil)
	o.CompletedAtMs = &completedMS
	pts := seriesFullyPresent(posted, posted+store.BucketSeconds, 90, 110, 1000, 1000)

	got := classifyOfferMillis(o, pts, coverageFromSeries(pts), horizonMS)
	if got.reason != "" || got.kind != cohortCompletedAfter || !got.censored {
		t.Fatalf("completion 1ms after horizon classified as reason=%q kind=%v censored=%v, want completed-after", got.reason, got.kind, got.censored)
	}
	if !almostEqual(got.lifetimeSec, 300.001, 1e-12) {
		t.Fatalf("lifetimeSec = %.9f, want 300.001", got.lifetimeSec)
	}
}

// TestZeroTouchedVolumeDiscarded pins the property the task explicitly
// calls out: an offer whose window never crosses the offer's own price
// (V == 0) must be DISCARDED, not scored as pred=0. Scoring it as zero
// would silently fold a touch-probability failure (the price was never hit
// at all) into a capture-rate measurement, which is a different question
// this instrument isn't answering.
func TestZeroTouchedVolumeDiscarded(t *testing.T) {
	const horizonSeconds = 3600
	posted := int64(1785972300)
	completed := posted + 100
	// Every bucket's avg_low_price sits ABOVE the buy offer's price, so it
	// never crosses -- V must come out to 0.
	pts := seriesFullyPresent(posted, posted+horizonSeconds, 500, 500, 1000, 1000)
	o := mkOffer(1, true, 100, 10, 100, posted, &completed)

	c := classifyOffer(o, pts, coverageFromSeries(pts), horizonSeconds)
	if c.reason != ReasonZeroTouchedVolume {
		t.Fatalf("reason = %q, want %q", c.reason, ReasonZeroTouchedVolume)
	}
}

func TestClassifyOfferDiscardReasons(t *testing.T) {
	const horizonSeconds = 3600
	posted := int64(1785972300)
	completed := posted + 100
	fullPts := seriesFullyPresent(posted-3600, posted+2*horizonSeconds, 90, 110, 1000, 1000)
	fullCoverage := coverageFromSeries(fullPts)

	t.Run("missing posted_at", func(t *testing.T) {
		o := mkOffer(1, true, 100, 10, 100, posted, &completed)
		o.PostedAtMs = nil
		c := classifyOffer(o, fullPts, fullCoverage, horizonSeconds)
		if c.reason != ReasonMissingPostedAt {
			t.Errorf("reason = %q, want %q", c.reason, ReasonMissingPostedAt)
		}
	})

	t.Run("invalid qty_total", func(t *testing.T) {
		o := mkOffer(1, true, 100, 10, 0, posted, &completed)
		c := classifyOffer(o, fullPts, fullCoverage, horizonSeconds)
		if c.reason != ReasonInvalidQty {
			t.Errorf("reason = %q, want %q", c.reason, ReasonInvalidQty)
		}
	})

	t.Run("no market data at all", func(t *testing.T) {
		o := mkOffer(1, true, 100, 10, 100, posted, &completed)
		c := classifyOffer(o, nil, marketCoverage{covered: map[int64]struct{}{}}, horizonSeconds)
		if c.reason != ReasonNoMarketData {
			t.Errorf("reason = %q, want %q", c.reason, ReasonNoMarketData)
		}
	})

	t.Run("posted outside coverage", func(t *testing.T) {
		o := mkOffer(1, true, 100, 10, 100, posted, &completed)
		// Series only covers a range well before the offer was posted.
		farPts := seriesFullyPresent(posted-100000, posted-90000, 90, 110, 1000, 1000)
		c := classifyOffer(o, farPts, coverageFromSeries(farPts), horizonSeconds)
		if c.reason != ReasonOutsideCoverage {
			t.Errorf("reason = %q, want %q", c.reason, ReasonOutsideCoverage)
		}
	})

	t.Run("insufficient bucket coverage inside the window", func(t *testing.T) {
		o := mkOffer(1, true, 100, 10, 100, posted, &completed)
		// Series brackets the offer (posted is within [min,max]) but has
		// almost no rows actually inside the offer's own window.
		sparse := []store.SeriesPoint{
			{Timestamp: posted - 3600, AvgLowPrice: ptrI(90), LowPriceVolume: 1000},
			{Timestamp: posted + 2*horizonSeconds, AvgLowPrice: ptrI(90), LowPriceVolume: 1000},
		}
		c := classifyOffer(o, sparse, coverageFromSeries(sparse), horizonSeconds)
		if c.reason != ReasonInsufficientCoverage {
			t.Errorf("reason = %q, want %q", c.reason, ReasonInsufficientCoverage)
		}
	})

	t.Run("half coverage is still incomplete", func(t *testing.T) {
		o := mkOffer(1, true, 100, 10, 100, posted, &completed)
		var half []store.SeriesPoint
		for ts := posted; ts < posted+horizonSeconds/2; ts += store.BucketSeconds {
			half = append(half, store.SeriesPoint{Timestamp: ts, AvgLowPrice: ptrI(90), LowPriceVolume: 1000})
		}
		// Bracket posted_at so this reaches the in-window completeness check.
		half = append(half, store.SeriesPoint{Timestamp: posted + 2*horizonSeconds, AvgLowPrice: ptrI(90), LowPriceVolume: 1000})
		c := classifyOffer(o, half, coverageFromSeries(half), horizonSeconds)
		if c.reason != ReasonInsufficientCoverage {
			t.Errorf("reason = %q, want %q (calibration requires every bucket)", c.reason, ReasonInsufficientCoverage)
		}
	})
}

func TestSelectionDeadlineIncludesPartialBucketsOnlyInElapsedTime(t *testing.T) {
	const base int64 = 1_700_001_600
	start, end := base+30, base+630
	s := Selection{StartTS: &start, EndTS: &end}
	o := mkOffer(1, true, 100, 10, 100, start, nil)
	var counts SelectionCounts
	if !s.include(o, 600_000, RecommendationContext{}, &counts) {
		t.Fatal("exact deadline excluded")
	}
	// The first and last buckets are partial. Only the middle one contributes.
	pts := seriesFullyPresent(base, base+900, 90, 110, 100, 100)
	got := classifyOfferMillis(o, pts, coverageFromSeries(pts), 600_000)
	if got.obs.touchedV != 100 {
		t.Fatalf("touched volume = %v, want one complete bucket", got)
	}
	if s.include(o, 600_001, RecommendationContext{}, &counts) || counts.AfterEnd != 1 {
		t.Fatal("deadline one millisecond late must be excluded")
	}
}

// TestRunUsesGlobalCoverageAndItemOnlyTouchedVolume is the integration
// regression for collection coverage and item activity being separate facts.
// Every bucket is globally covered by item 2, while item 1 is absent from one
// bucket. The offer must remain eligible, and its calibration volume must be
// the literal 11*10=110 target-item units rather than item 2's much larger
// volume.
func TestRunUsesGlobalCoverageAndItemOnlyTouchedVolume(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.DBPath = filepath.Join(dir, "market.db")
	cfg.JournalPath = filepath.Join(dir, "journal.db")

	const (
		base       = int64(1_700_001_600)
		targetItem = int64(1)
		otherItem  = int64(2)
	)
	marketStore, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatalf("open market store: %v", err)
	}
	for i := 0; i < 12; i++ {
		rows := map[int64]store.Row{
			otherItem: {AvgLowPrice: ptrI(90), LowPriceVolume: 10_000},
		}
		if i != 5 {
			rows[targetItem] = store.Row{AvgLowPrice: ptrI(90), LowPriceVolume: 10}
		}
		if _, err := marketStore.InsertWindow(base+int64(i)*store.BucketSeconds, rows); err != nil {
			t.Fatalf("insert market window %d: %v", i, err)
		}
	}
	if err := marketStore.Close(); err != nil {
		t.Fatalf("close market store: %v", err)
	}

	j, owner := newOwnedJournal(t, cfg.JournalPath)
	postedMs := base * 1000
	completedMs := postedMs + 10*60*1000
	offers := mustTestPortfolio(t, owner).Offers()
	seedOffers(t, offers, []journal.OfferRecord{{
		UUID: "global-coverage", ItemID: targetItem, ItemName: "Target", IsBuy: true,
		Price: 100, QtyFilled: 100, QtyTotal: 100, State: "BOUGHT",
		PostedAtMs: &postedMs, CompletedAtMs: &completedMs,
	}}, base*1000)
	if err := j.Close(); err != nil {
		t.Fatalf("close journal: %v", err)
	}

	got, err := Run(&cfg, testPortfolioOwner(testOwnerID), 1, 1, Selection{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got.Buy.N != 1 || got.Buy.Cohorts.CompletedWithin != 1 {
		t.Fatalf("buy cohort = N %d, counts %+v; want one completed offer", got.Buy.N, got.Buy.Cohorts)
	}
	if got.Buy.Discards[ReasonInsufficientCoverage] != 0 {
		t.Fatalf("insufficient-coverage discards = %d, want 0: %+v", got.Buy.Discards[ReasonInsufficientCoverage], got.Buy.Discards)
	}

	// Hand oracle: touched V=110, qty=100, realized=100/100, so at
	// c=100/110 predicted=min(1, c*110/100)=1 and population bias is zero.
	rate, ok := got.Buy.ZeroBiasRate()
	if !ok || !almostEqual(rate, 100.0/110, 1e-12) {
		t.Fatalf("zero-bias rate = %v, %v; want 100/110 from literal target volume 110", rate, ok)
	}
}

func TestRunDoesNotReconstructDiscardedObservedParents(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.DBPath = filepath.Join(dir, "market.db")
	cfg.JournalPath = filepath.Join(dir, "journal.db")
	marketStore, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := marketStore.Close(); err != nil {
		t.Fatal(err)
	}

	j, owner := newOwnedJournal(t, cfg.JournalPath)
	postedMS := int64(1_700_001_600_000)
	parents := []journal.OfferRecord{
		{UUID: "missing-posted", ItemID: 1, IsBuy: true, QtyTotal: 10, State: "BUYING"},
	}
	observations := []journal.ObservationRecord{
		{EventID: "missing-posted-0", OfferUUID: "missing-posted", OfferSeq: 0, ObservedAtMs: postedMS, QtyFilled: 0, State: "BUYING", Kind: "posted"},
	}
	if _, err := mustTestPortfolio(t, owner).Offers().UpsertObservationBatch(parents, observations, postedMS); err != nil {
		t.Fatalf("seed observed discarded parents: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := Run(&cfg, testPortfolioOwner(testOwnerID), 1, 1, Selection{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got.Buy.Discards[ReasonMissingPostedAt] != 1 {
		t.Fatalf("discards = %+v, want one missing-posted", got.Buy.Discards)
	}
	if got.Buy.BoundsN != 0 || got.Buy.Horizon.LegacyOffers != 0 {
		t.Fatalf("discarded observed parents entered horizon cohorts: %+v bounds=%d", got.Buy.Horizon, got.Buy.BoundsN)
	}
}

// TestRunIsolatesOverlappingOfferUUIDAcrossAccounts proves that Run for one
// Account never reads another Account's offer, even when both journaled an
// offer under the exact same client-supplied uuid. ge_offers' primary key
// is (user_id, uuid) precisely so two Accounts can legitimately share a
// uuid string; a query that forgot the user_id half of that key would
// silently blend them.
func TestRunIsolatesOverlappingOfferUUIDAcrossAccounts(t *testing.T) {
	const otherAccount = auth.UserID("88888888-8888-4888-8888-888888888888")

	dir := t.TempDir()
	cfg := config.Default()
	cfg.DBPath = filepath.Join(dir, "market.db")
	cfg.JournalPath = filepath.Join(dir, "journal.db")
	marketStore, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	base := int64(1_700_001_600)
	for i := 0; i < 12; i++ {
		if _, err := marketStore.InsertWindow(base+int64(i)*store.BucketSeconds, map[int64]store.Row{
			1: {AvgLowPrice: ptrI(90), LowPriceVolume: 10},
		}); err != nil {
			t.Fatalf("insert market window %d: %v", i, err)
		}
	}
	if err := marketStore.Close(); err != nil {
		t.Fatal(err)
	}

	j, owner := newOwnedJournal(t, cfg.JournalPath)
	db, err := sql.Open("sqlite", cfg.JournalPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open journal file: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		 VALUES (?, 'other@example.com', 'other@example.com', 'Other', 'active', 'user', 1, 1, 1)`, string(otherAccount),
	); err != nil {
		t.Fatalf("seed other account: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	seedCalibrateCharacter(t, cfg.JournalPath, otherAccount)
	other, err := j.ForUser(otherAccount)
	if err != nil {
		t.Fatalf("ForUser(other): %v", err)
	}

	postedMs := int64(1_700_001_600_000)
	completedMs := postedMs + 10*60*1000
	seedOffers(t, mustTestPortfolio(t, owner).Offers(), []journal.OfferRecord{{
		UUID: "shared-uuid", ItemID: 1, ItemName: "Ours", IsBuy: true,
		Price: 100, QtyFilled: 100, QtyTotal: 100, State: "BOUGHT",
		PostedAtMs: &postedMs, CompletedAtMs: &completedMs,
	}}, postedMs)
	// The SAME uuid, for a DIFFERENT Account, with a wildly different
	// qty_filled: if this leaked into our cohort it would change both N and
	// the discard/cohort counts below.
	seedOffers(t, mustTestPortfolio(t, other).Offers(), []journal.OfferRecord{{
		UUID: "shared-uuid", ItemID: 1, ItemName: "Theirs", IsBuy: true,
		Price: 100, QtyFilled: 1000, QtyTotal: 1000, State: "BOUGHT",
		PostedAtMs: &postedMs, CompletedAtMs: &completedMs,
	}}, postedMs)
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := Run(&cfg, testPortfolioOwner(testOwnerID), 1, 1, Selection{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got.Buy.N != 1 || got.Buy.Cohorts.CompletedWithin != 1 {
		t.Fatalf("buy cohort = N %d, counts %+v; want exactly our own offer, not the other Account's", got.Buy.N, got.Buy.Cohorts)
	}
}

// -- sweepLeg / buildLegResult sanity ------------------------------------

func TestSweepLegMAEAndBiasAtExactCapture(t *testing.T) {
	// Construct an observation where real is exactly c0*V/qty_total for a
	// known c0; at c=c0 MAE and Bias should both be ~0, and bias should
	// flip sign on either side of it for this single-point case.
	obs := []observation{
		{itemID: 1, touchedV: 1000, qtyTotal: 200, qtyFilled: 100}, // real=0.5, V/qty=5 -> pred=c*5
	}
	sweep, _ := sweepLeg(obs)
	// c=0.10 -> pred = 0.5 exactly (5*0.10=0.5) -> zero MAE/bias.
	var at010 *SweepPoint
	for i := range sweep {
		if almostEqual(sweep[i].C, 0.10, 1e-9) {
			at010 = &sweep[i]
		}
	}
	if at010 == nil {
		t.Fatalf("expected c=0.10 in CandidateRates sweep")
	}
	if !almostEqual(at010.MAE, 0, 1e-9) || !almostEqual(at010.Bias, 0, 1e-9) {
		t.Errorf("at exact-capture c: MAE=%v bias=%v, want both 0", at010.MAE, at010.Bias)
	}
	// A larger c should over-predict (positive bias).
	var at050 *SweepPoint
	for i := range sweep {
		if almostEqual(sweep[i].C, 0.50, 1e-9) {
			at050 = &sweep[i]
		}
	}
	if at050 == nil {
		t.Fatalf("expected c=0.50 in CandidateRates sweep")
	}
	if at050.Bias <= 0 {
		t.Errorf("expected positive bias at c=0.50 (over-predicts), got %v", at050.Bias)
	}
}

func TestSweepLegPredClampedAtOne(t *testing.T) {
	// touchedV huge relative to qtyTotal, so even a modest c blows pred past
	// 1 -- MAE must reflect the clamp, not runaway values > 1.
	obs := []observation{
		{itemID: 1, touchedV: 100000, qtyTotal: 10, qtyFilled: 10}, // real = 1.0
	}
	sweep, _ := sweepLeg(obs)
	for _, s := range sweep {
		if s.MAE > 1 || s.MAE < 0 {
			t.Errorf("c=%v: MAE=%v out of [0,1] -- pred must be clamped to 1", s.C, s.MAE)
		}
	}
}

func TestZeroBiasRateUsesActualClampBreakpoints(t *testing.T) {
	obs := []observation{
		{itemID: 1, day: 1, touchedV: 1000, qtyTotal: 200, qtyFilled: 100},
		{itemID: 2, day: 1, touchedV: 100, qtyTotal: 100, qtyFilled: 25},
	}
	rate, ok := zeroBiasRate(obs)
	if !ok {
		t.Fatal("zeroBiasRate did not bracket a root")
	}
	if got := biasAt(obs, rate); math.Abs(got) > 1e-12 {
		t.Fatalf("bias at exact root = %v, want 0", got)
	}
	// Two item-day clusters are too few to resample.
	if ci := bootstrapCI(obs); ci != nil {
		t.Fatalf("bootstrap CI from 2 clusters = %v, want unsupported", ci)
	}
	for day := int64(2); day <= MinBootstrapClusters; day++ {
		o := obs[day%2]
		o.day = day
		obs = append(obs, o)
	}
	// The deterministic item-day bootstrap must reproduce byte-for-byte.
	a, b := bootstrapCI(obs), bootstrapCI(obs)
	if a == nil || b == nil || *a != *b {
		t.Fatalf("bootstrap CI not deterministic: a=%v b=%v", a, b)
	}
}

func TestBiasBoundsContainEveryCensoredHorizonOutcome(t *testing.T) {
	completed := []observation{{itemID: 1, touchedV: 100, qtyTotal: 100, qtyFilled: 100}}
	censored := []observation{{itemID: 2, touchedV: 100, qtyTotal: 100, qtyFilled: 60}}
	bounds := biasBounds(completed, censored)
	var at020 *BiasBoundPoint
	for i := range bounds {
		if almostEqual(bounds[i].C, 0.20, 1e-9) {
			at020 = &bounds[i]
		}
	}
	if at020 == nil {
		t.Fatal("missing c=0.20 bound")
	}
	// Exact completed diff=-0.8. Censored diff ranges from -0.4
	// (all latest fill happened by horizon) to +0.2 (nothing had).
	if !almostEqual(at020.Low, -0.6, 1e-9) || !almostEqual(at020.High, -0.3, 1e-9) {
		t.Fatalf("bounds = [%v,%v], want [-0.6,-0.3]", at020.Low, at020.High)
	}
}

func observationRow(ts, qty int64, kind, state string) journal.Observation {
	return journal.Observation{ObservationRecord: journal.ObservationRecord{
		ObservedAtMs: ts, QtyFilled: qty, Kind: kind, State: state,
	}}
}

func observedOffer(postedMS, completedMS, filled, total int64, state string) journal.Offer {
	return journal.Offer{OfferRecord: journal.OfferRecord{
		UUID: "observed", ItemID: 42, IsBuy: true, QtyFilled: filled, QtyTotal: total,
		PostedAtMs: &postedMS, CompletedAtMs: &completedMS, State: state,
	}}
}

func TestReconstructObservedHorizonBounds(t *testing.T) {
	const (
		posted  = int64(1_700_001_600_000)
		horizon = int64(10 * 60 * 1000)
	)
	completed := posted + 30*60*1000

	t.Run("equal observations are exact partial quantity", func(t *testing.T) {
		o := observedOffer(posted, completed, 40, 100, "BUYING")
		got := reconstructObservedHorizon(o, []journal.Observation{
			observationRow(posted+5*60*1000+1, 40, "snapshot", "BUYING"),
			observationRow(posted+10*60*1000+1, 40, "snapshot", "BUYING"),
		}, posted, horizon)
		if !got.exact || got.bound.qtyLow != 40 || got.bound.qtyHigh != 40 || got.gap {
			t.Fatalf("outcome = %+v, want exact [40,40] without a gap", got)
		}
	})

	t.Run("different observations preserve literal interval", func(t *testing.T) {
		o := observedOffer(posted, completed, 75, 100, "BOUGHT")
		got := reconstructObservedHorizon(o, []journal.Observation{
			observationRow(posted+5*60*1000, 25, "snapshot", "BUYING"),
			observationRow(posted+10*60*1000+1, 60, "fill_change", "BUYING"),
		}, posted, horizon)
		if got.exact || got.bound.qtyLow != 25 || got.bound.qtyHigh != 60 || got.gap {
			t.Fatalf("outcome = %+v, want bounded [25,60] without a gap", got)
		}
	})

	t.Run("equal observations across missing buckets stay exact but expose the gap", func(t *testing.T) {
		o := observedOffer(posted, completed, 40, 100, "BUYING")
		got := reconstructObservedHorizon(o, []journal.Observation{
			observationRow(posted+5*60*1000, 40, "snapshot", "BUYING"),
			observationRow(posted+20*60*1000, 40, "snapshot", "BUYING"),
		}, posted, horizon)
		if !got.exact || !got.gap || got.bound.qtyLow != 40 || got.bound.qtyHigh != 40 {
			t.Fatalf("outcome = %+v, want exact [40,40] with a visible observation gap", got)
		}
	})

	for _, tc := range []struct {
		name string
		qty  int64
	}{
		{"zero remains exact", 0},
		{"full remains exact", 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := observedOffer(posted, completed, tc.qty, 100, "BUYING")
			got := reconstructObservedHorizon(o, []journal.Observation{
				observationRow(posted+5*60*1000, tc.qty, "snapshot", "BUYING"),
				observationRow(posted+10*60*1000+1, tc.qty, "snapshot", "BUYING"),
			}, posted, horizon)
			if !got.exact || int64(got.bound.qtyLow) != tc.qty || int64(got.bound.qtyHigh) != tc.qty {
				t.Fatalf("outcome = %+v, want exact quantity %d", got, tc.qty)
			}
		})
	}
}

func TestReconstructObservedHorizonTerminalAndGapRules(t *testing.T) {
	const (
		posted  = int64(1_700_001_600_000)
		horizon = int64(10 * 60 * 1000)
	)

	t.Run("terminal observed before boundary is exact", func(t *testing.T) {
		completed := posted + 8*60*1000
		o := observedOffer(posted, completed, 100, 100, "BOUGHT")
		got := reconstructObservedHorizon(o, []journal.Observation{
			observationRow(posted, 0, "posted", "BUYING"),
			observationRow(completed, 100, "terminal", "BOUGHT"),
		}, posted, horizon)
		if !got.exact || got.bound.qtyLow != 100 || got.bound.qtyHigh != 100 {
			t.Fatalf("outcome = %+v, want exact terminal quantity", got)
		}
	})

	t.Run("terminal first observed after offline gap stays bounded", func(t *testing.T) {
		completed := posted + 30*60*1000
		o := observedOffer(posted, completed, 100, 100, "BOUGHT")
		got := reconstructObservedHorizon(o, []journal.Observation{
			observationRow(posted+5*60*1000, 20, "snapshot", "BUYING"),
			observationRow(completed, 100, "terminal", "BOUGHT"),
		}, posted, horizon)
		if got.exact || !got.gap || got.bound.qtyLow != 20 || got.bound.qtyHigh != 100 {
			t.Fatalf("outcome = %+v, want gap-preserving [20,100]", got)
		}
	})

	t.Run("late terminal does not become horizon quantity", func(t *testing.T) {
		completed := posted + 11*60*1000
		o := observedOffer(posted, completed, 100, 100, "BOUGHT")
		got := reconstructObservedHorizon(o, []journal.Observation{
			observationRow(posted+5*60*1000, 10, "snapshot", "BUYING"),
			observationRow(completed, 100, "terminal", "BOUGHT"),
		}, posted, horizon)
		if got.exact || got.bound.qtyLow != 10 || got.bound.qtyHigh != 100 {
			t.Fatalf("outcome = %+v, want literal late-terminal bound [10,100]", got)
		}
	})

	t.Run("gap is visible and not converted to zero fill", func(t *testing.T) {
		completed := posted + 30*60*1000
		o := observedOffer(posted, completed, 70, 100, "BUYING")
		got := reconstructObservedHorizon(o, []journal.Observation{
			observationRow(posted, 5, "fill_change", "BUYING"),
			observationRow(posted+20*60*1000, 70, "snapshot", "BUYING"),
		}, posted, horizon)
		if !got.gap || got.exact || got.bound.qtyLow != 5 || got.bound.qtyHigh != 70 {
			t.Fatalf("outcome = %+v, want visible gap with [5,70]", got)
		}
	})

	t.Run("early cancellation is excluded", func(t *testing.T) {
		completed := posted + 9*60*1000
		o := observedOffer(posted, completed, 30, 100, "CANCELLED_BUY")
		got := reconstructObservedHorizon(o, []journal.Observation{
			observationRow(posted, 0, "posted", "BUYING"),
			observationRow(completed, 30, "terminal", "CANCELLED_BUY"),
		}, posted, horizon)
		if !got.earlyCancellation {
			t.Fatalf("outcome = %+v, want early cancellation", got)
		}
	})
}

func TestSeriesPostedAtUsesTheSeriesOwnClock(t *testing.T) {
	const posted = int64(1_700_001_600_000)
	o := observedOffer(posted, posted+30*60*1000, 40, 100, "BUYING")
	device := func(row journal.Observation) journal.Observation {
		id := "device-a"
		row.DeviceID = &id
		return row
	}

	// The Parent's posted_at is another device's earlier report; A's own
	// posted row five minutes later anchors A's series.
	got, ok := seriesPostedAtMillis(o, []journal.Observation{
		device(observationRow(posted+5*60*1000, 0, "posted", "BUYING")),
		device(observationRow(posted+16*60*1000, 40, "fill_change", "BUYING")),
	})
	if !ok || got != posted+5*60*1000 {
		t.Fatalf("device series anchor = %d, %v; want its own posted row", got, ok)
	}
	if got, ok := seriesPostedAtMillis(o, []journal.Observation{
		observationRow(posted+5*60*1000, 20, "snapshot", "BUYING"),
	}); !ok || got != posted {
		t.Fatalf("imported series anchor = %d, %v; want the Parent's history-file posted_at", got, ok)
	}
	if _, ok := seriesPostedAtMillis(o, []journal.Observation{
		device(observationRow(posted+5*60*1000, 20, "snapshot", "BUYING")),
	}); ok {
		t.Fatal("a device series without a posted row must have no anchor")
	}
	if _, ok := seriesPostedAtMillis(o, nil); ok {
		t.Fatal("an Offer with no rows must have no anchor")
	}
}

func TestLegacyHorizonRetainsWideCensoringBounds(t *testing.T) {
	c := classified{kind: cohortCompletedAfter, obs: observation{itemID: 42, qtyTotal: 100, qtyFilled: 60}}
	got := reconstructLegacyHorizon(c)
	if !got.legacy || got.exact || got.gap || got.bound.qtyLow != 0 || got.bound.qtyHigh != 60 {
		t.Fatalf("legacy outcome = %+v, want unchanged [0,60] censoring bound", got)
	}
}

func TestDerivedFiveMinuteFillSeriesUsesUTCHalfOpenBuckets(t *testing.T) {
	const base = int64(1_700_001_600_000)
	rows := []journal.Observation{
		observationRow(base+60_000, 0, "posted", "BUYING"),
		observationRow(base+299_999, 10, "fill_change", "BUYING"),
		observationRow(base+300_001, 25, "fill_change", "BUYING"),
		observationRow(base+900_001, 40, "snapshot", "BUYING"),
	}
	got := deriveFiveMinuteFillSeries(rows)
	if len(got) != 4 {
		t.Fatalf("buckets = %+v, want four fixed UTC buckets", got)
	}
	if got[0].StartMS != base || got[0].Qty != 10 || got[0].Unknown {
		t.Errorf("first half-open bucket = %+v, want known qty 10", got[0])
	}
	if got[1].StartMS != base+300_000 || got[1].Qty != 15 || !got[1].Unknown {
		t.Errorf("second half-open bucket = %+v, want observed qty 15 plus unknown later-gap quantity", got[1])
	}
	if !got[1].Unknown || !got[2].Unknown || !got[3].Unknown {
		t.Errorf("fill change across missing snapshots was assigned instead of left unknown: %+v", got)
	}
	if got[1].ObservationGap || !got[2].ObservationGap || got[3].ObservationGap {
		t.Errorf("derived observation gap = %+v, want only the missing interior bucket marked", got)
	}
}

func TestItemDayBootstrapSamplesWholeClusters(t *testing.T) {
	obs := []observation{
		{itemID: 1, day: 10}, {itemID: 1, day: 10},
		{itemID: 2, day: 10}, {itemID: 2, day: 10}, {itemID: 2, day: 10},
		{itemID: 1, day: 11},
	}
	blocks, keys := observationBlocks(obs)
	sample := sampleObservationBlocks(blocks, keys, rand.New(rand.NewSource(7)))
	if len(sample) != 7 {
		t.Fatalf("sample contains %d rows, want deterministic whole-block total 7", len(sample))
	}
	counts := map[blockKey]int{}
	for _, o := range sample {
		counts[blockKey{o.itemID, o.day}]++
	}
	for key, count := range counts {
		if count%len(blocks[key]) != 0 {
			t.Fatalf("cluster %v split: sampled %d rows from blocks of %d", key, count, len(blocks[key]))
		}
	}
}

func TestZeroBiasIntervalUsesLiteralQuantityBounds(t *testing.T) {
	obs := []boundedObservation{{
		observation: observation{touchedV: 100, qtyTotal: 100}, qtyLow: 20, qtyHigh: 60,
	}}
	got := zeroBiasInterval(obs)
	if got == nil || !almostEqual(got.Low, 0.2, 1e-12) || !almostEqual(got.High, 0.6, 1e-12) {
		t.Fatalf("zero-bias interval = %+v, want [0.2,0.6]", got)
	}
}

// testOwnerID is the Account these journal-backed tests seed offers under:
// fill calibration measures one Portfolio's realized behaviour, so the
// repository it reads through carries an owner like every other.
const testOwnerID = auth.UserID("55555555-5555-4555-8555-555555555555")

// newOwnedJournal opens a journal at path and seeds testOwnerID, returning
// the pool owner and that Account's repository. The caller closes the
// journal.
func newOwnedJournal(t *testing.T, path string) (*journal.Journal, *journal.UserJournal) {
	t.Helper()
	j, err := journal.Open(path)
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	seedAccount(t, path, testOwnerID)
	seedCalibrateCharacter(t, path, testOwnerID)
	u, err := j.ForUser(testOwnerID)
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	return j, u
}

// seedOffers writes records through the Offer History File import, which
// validates each one as an upload does; a record it refuses fails the test.
func seedOffers(t *testing.T, offers *journal.Offers, records []journal.OfferRecord, nowMs int64) {
	t.Helper()
	result, err := offers.MergeImported(context.Background(), records, nowMs)
	if err != nil {
		t.Fatalf("seed offers: %v", err)
	}
	if result.Unresolved != 0 {
		t.Fatalf("seed offers: unresolved %q", result.Reasons)
	}
}

func mustTestPortfolio(t *testing.T, u *journal.UserJournal) *journal.Portfolio {
	t.Helper()
	pf, err := u.SelectCharacter(context.Background(), "--character", "")
	if err != nil {
		t.Fatal(err)
	}
	return pf
}

func testPortfolioOwner(owner auth.UserID) journal.PortfolioOwner {
	return journal.PortfolioOwner{UserID: owner, CharacterID: string(owner) + "-main"}
}

func seedCalibrateCharacter(t *testing.T, path string, owner auth.UserID) {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, display_name, membership, linked_at_ms)
		VALUES (?, ?, 1, 'Fixture', 'unknown', 1)`, string(owner)+"-main", string(owner)); err != nil {
		t.Fatal(err)
	}
}

// seedAccount inserts one `users` row through a test-owned connection to the
// journal file. internal/journal creates the schema and owns the pool the
// code under test uses, but hands out no raw handle, so a test that wants to
// write a row no repository writes opens its own connection.
//
// _foreign_keys=on is not optional: SQLite defaults the pragma OFF per
// connection, so rows seeded through a bare connection would be accepted even
// when they name an owner that does not exist, and the assertions below would
// run against data the real code could never have produced.
func seedAccount(t *testing.T, journalPath string, userID auth.UserID) {
	t.Helper()
	db, err := sql.Open("sqlite", journalPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open journal file: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		 VALUES (?, 'owner@example.com', 'owner@example.com', 'Owner', 'active', 'user', 1, 1, 1)`, string(userID),
	); err != nil {
		t.Fatalf("seed account: %v", err)
	}
}

// TestBoundarySnapshotsLetTheAuditRecoverWatchedWaits: the Plugin's
// five-minute boundary snapshots, read back from a journal, make a horizon
// between two equal observations exact without a gap. Across a hop or logout
// the unwatched buckets stay a visible gap, and a quantity that changed there
// is only bounded. The series match the Plugin's OfferTrackerTest examples.
func TestBoundarySnapshotsLetTheAuditRecoverWatchedWaits(t *testing.T) {
	_, u := newOwnedJournal(t, filepath.Join(t.TempDir(), "journal.db"))
	offers := mustTestPortfolio(t, u).Offers()
	const boundary = int64(1_800_000_000_000)
	type point struct {
		kind       string
		at, filled int64
	}
	series := map[string][]point{
		// A fill recorded in a period stands in for its snapshot; one boundary further.
		"watched": {{"posted", 290_000, 0}, {"snapshot", 293_000, 0}, {"fill_change", 300_600, 3},
			{"snapshot", 600_000, 3}, {"snapshot", 900_600, 3}},
		// A hop across two boundaries, filling 0 or 3 meanwhile.
		"hop": {{"posted", 60_000, 0}, {"fill_change", 100_000, 2}, {"snapshot", 610_000, 2},
			{"snapshot", 900_600, 2}},
		"hop-fill": {{"posted", 60_000, 0}, {"fill_change", 100_000, 2}, {"fill_change", 610_000, 5},
			{"snapshot", 900_600, 5}},
		// A logout gap, resumed from the login's reconciliation.
		"logout": {{"posted", 60_000, 0}, {"fill_change", 100_000, 2}, {"snapshot", 1_000_000, 6},
			{"snapshot", 1_200_000, 6}},
	}
	slot := int64(0)
	for uuid, points := range series {
		posted := boundary + points[0].at
		last := points[len(points)-1].filled
		spent := 5 * last
		parent := journal.OfferRecord{UUID: uuid, ItemID: 554, ItemName: "Fire rune", IsBuy: true, Price: 5,
			QtyFilled: last, QtyTotal: 10, Slot: &slot, State: "BUYING", PostedAtMs: &posted, Spent: &spent}
		var rows []journal.ObservationRecord
		for i, p := range points {
			spent := 5 * p.filled
			rows = append(rows, journal.ObservationRecord{EventID: uuid + "-" + strconv.Itoa(i), OfferUUID: uuid,
				OfferSeq: int64(i), ObservedAtMs: boundary + p.at, QtyFilled: p.filled, Spent: &spent,
				State: "BUYING", Kind: p.kind})
		}
		if _, err := offers.UpsertObservationBatch([]journal.OfferRecord{parent}, rows, 1); err != nil {
			t.Fatal(err)
		}
	}
	all, err := offers.AllOffers()
	if err != nil {
		t.Fatal(err)
	}
	byOffer, err := offers.AllObservationsByOffer()
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		low, high  float64
		exact, gap bool
	}
	// Each horizon ends inside the watched wait or the unwatched one.
	horizonEnd := map[string]int64{"watched": 750_000, "hop": 400_000, "hop-fill": 400_000, "logout": 500_000}
	want := map[string]result{
		"watched":  {3, 3, true, false},
		"hop":      {2, 2, true, true},
		"hop-fill": {2, 5, false, true},
		"logout":   {2, 6, false, true},
	}
	got := map[string]result{}
	for _, o := range all {
		posted := boundary + series[o.UUID][0].at
		outcome, anchored := horizonOutcomeFor(o, byOffer[o.UUID], boundary+horizonEnd[o.UUID]-posted)
		if !anchored {
			t.Fatalf("%s: series not anchored on its posted row", o.UUID)
		}
		got[o.UUID] = result{outcome.bound.qtyLow, outcome.bound.qtyHigh, outcome.exact, outcome.gap}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("horizon outcomes = %+v, want %+v", got, want)
	}
}
