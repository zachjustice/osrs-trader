package estimators

import (
	"math"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// flatSeries builds a raw 1h-bucket series from bid levels, every bucket
// carrying volume 1 on both sides and an ask far above any level a bid-side
// test asks about.
func flatSeries(start int64, bids []float64) series.MarketSeries {
	n := len(bids)
	ask := make([]float64, n)
	vol := make([]float64, n)
	for i := range ask {
		ask[i] = 1e9
		vol[i] = 1
	}
	return series.New(start, 3600, bids, ask, vol, vol)
}

// TestTouchStatsWaitUniform pins the DATING of a touch on a series where
// every hit has the same wait, so the answer is that wait whatever the
// recency weights are: bid dips to 5 on every odd bucket, window = 1
// bucket, so every start that hits does so exactly one bucket later.
func TestTouchStatsWaitUniform(t *testing.T) {
	s := flatSeries(0, []float64{10, 5, 10, 5, 10, 5, 10, 5})
	got, err := TouchStats(s, series.Bid, 5, NewWindow(1.0), float64(7*3600))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.WaitH == nil {
		t.Fatal("wait_h: got nil, want 1.0")
	}
	assertAlmostEqual(t, "wait_h", *got.WaitH, 1.0, 1e-9)
	if got.Est.P <= 0 || got.Est.P >= 1 {
		t.Errorf("p: got %v, want a fraction strictly between 0 and 1", got.Est.P)
	}
}

// TestTouchStatsWaitNilWhenNoTouch pins the nil contract: no censor-safe
// start touches, so there is no wait to report and P is 0.
func TestTouchStatsWaitNilWhenNoTouch(t *testing.T) {
	s := flatSeries(0, []float64{10, 10, 10, 10, 10, 10})
	got, err := TouchStats(s, series.Bid, 5, NewWindow(2.0), float64(5*3600))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Est.P != 0 {
		t.Errorf("p: got %v want 0", got.Est.P)
	}
	if got.WaitH != nil {
		t.Errorf("wait_h: got %v want nil", *got.WaitH)
	}
}

// TestTouchStatsWaitBruteForce cross-checks the O(1) nextTouch dating
// against a naive per-start rescan of the same forward window, on a series
// whose hits have several DIFFERENT waits. It also pins the invariants a
// slot-cost model relies on: every reported wait is a positive number of
// hours no greater than the window, and WaitH is nil exactly when P is 0.
func TestTouchStatsWaitBruteForce(t *testing.T) {
	bids := []float64{10, 10, 5, 10, 10, 10, 5, 10, 10, 5, 10, 10, 10, 10}
	const windowH = 3.0
	s := flatSeries(0, bids)
	now := float64(int64(len(bids)-1) * 3600)

	got, err := TouchStats(s, series.Bid, 5, NewWindow(windowH), now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Naive reference: for each censor-safe start k, rescan k+1..k+w for the
	// first bucket at or below the level.
	w := windowBuckets(windowH, s.BucketS)
	lo, hi := 0, len(bids)-1-w
	var waits, weights, startTs []float64
	for k := lo; k <= hi; k++ {
		startTs = append(startTs, float64(k*3600))
	}
	wStarts := decay(startTs, now, windowH)
	for k := lo; k <= hi; k++ {
		for j := k + 1; j <= k+w; j++ {
			if bids[j] <= 5 {
				waits = append(waits, float64(j-k))
				weights = append(weights, wStarts[k-lo])
				break
			}
		}
	}
	if len(waits) < 3 {
		t.Fatalf("fixture is too easy: only %d hits", len(waits))
	}
	want := weightedMedian(waits, weights)

	if got.WaitH == nil {
		t.Fatalf("wait_h: got nil, want %v", want)
	}
	assertAlmostEqual(t, "wait_h", *got.WaitH, want, 1e-9)
	if *got.WaitH <= 0 || *got.WaitH > windowH+1e-9 {
		t.Errorf("wait_h %v outside (0, %v]", *got.WaitH, windowH)
	}

	// TouchWithin must see exactly the same estimate: one body, one start
	// population.
	est, err := TouchWithin(s, series.Bid, 5, NewWindow(windowH), now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if math.Abs(est.P-got.Est.P) > 1e-12 || math.Abs(est.NEff-got.Est.NEff) > 1e-12 {
		t.Errorf("TouchWithin %v != TouchStats %v", est, got.Est)
	}
}

func TestRelativeTouchStatsRecentresOnSpot(t *testing.T) {
	// The fixed level 100 occurred early, so the absolute estimator calls it
	// fillable. The latest bid is 110: a 100 bid now needs a 9% fall. No
	// historical one-hour forward move of that size occurred, so the relative
	// estimator must not inherit the early regime's apparent certainty.
	s := flatSeries(0, []float64{100, 100, 100, 110, 110, 110})
	abs, err := TouchStats(s, series.Bid, 100, NewWindow(1), float64(5*3600))
	if err != nil {
		t.Fatalf("absolute estimator: %v", err)
	}
	rel, err := RelativeTouchStats(s, series.Bid, 100, NewWindow(1), float64(5*3600))
	if err != nil {
		t.Fatalf("relative estimator: %v", err)
	}
	if abs.Est.P <= 0 {
		t.Fatalf("absolute p: got %v, want early 100-price touches", abs.Est.P)
	}
	if rel.Est.P != 0 {
		t.Errorf("relative p: got %v, want 0 for an unobserved 9%% fall", rel.Est.P)
	}
	if rel.WaitH != nil {
		t.Errorf("relative wait: got %v, want nil", *rel.WaitH)
	}
}
