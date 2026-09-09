// Package calibrate compares the fill model's capture-rate assumption with
// the operator's own GE offers. It is deliberately diagnostic: journal.db
// stores only an offer's latest/final quantity, not its quantity at an
// arbitrary horizon boundary, so long-lived offers are interval-censored.
// The package reports that uncertainty instead of selecting a strategy
// constant from a completion-selected subset and calling it ground truth.
package calibrate

import (
	"fmt"
	"math/rand"
	"sort"
	"strings"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/store"
	"github.com/zachjustice/osrs-trader/internal/tradelog/offers"
)

// CandidateRates is the diagnostic grid printed for each cohort. The lower
// points are intentional: complete-coverage sensitivity checks on the live
// ledger have put crossings below the old sweep's 0.10 lower edge.
var CandidateRates = []float64{0.02, 0.05, 0.075, 0.10, 0.125, 0.15, 0.175, 0.20, 0.22, 0.25, 0.30, 0.40, 0.50, 0.60, 0.80, 1.00}

// Calibration needs every bucket in the fixed window. Accepting a partially
// observed window while leaving touched volume unscaled makes missing market
// data look like weak flow and pushes the fitted capture rate upward.
const MinBucketCoverage = 1.0

const bootstrapReplicates = 1000

const (
	ReasonMissingPostedAt = "missing_posted_at"
	ReasonInvalidQty      = "invalid_qty_total"
	ReasonNoMarketData    = "no_market_data_for_item"
	ReasonOutsideCoverage = "posted_outside_market_coverage"
	// Keep the original machine-readable reason for JSON consumers even
	// though the policy is now stricter: every bucket must be present.
	ReasonInsufficientCoverage = "insufficient_bucket_coverage"
	ReasonZeroTouchedVolume    = "zero_touched_volume"
	ReasonAfterEndTS           = "window_exceeds_end_ts"
)

type SweepPoint struct {
	C    float64
	MAE  float64
	Bias float64
}

// BiasBoundPoint is the population bias interval at one candidate rate.
// Low assumes every censored offer had already reached its latest/final
// recorded fill fraction at the horizon; High assumes it had filled nothing.
// Both are valid without inventing a fill path between post and completion.
type BiasBoundPoint struct {
	C    float64
	Low  float64
	High float64
}

type Interval struct {
	Low  float64
	High float64
}

// CohortCounts makes the selection problem visible. N/CompletedWithin is a
// diagnostic survivor cohort, not an unbiased population sample.
type CohortCounts struct {
	CompletedWithin int
	CancelledWithin int
	CompletedAfter  int
	CancelledAfter  int
	StillOpen       int
}

type LegResult struct {
	// Legacy headline fields now describe only completed_within_window.
	N          int
	NItems     int
	Spearman   float64
	Sweep      []SweepPoint
	FracAtOne  float64
	FracAtZero float64

	Cohorts  CohortCounts
	Discards map[string]int

	// NCensored is CompletedAfter+StillOpen, retained for JSON compatibility.
	NCensored int
	Censored  *CensoredSensitivity

	// Bounds combine completed-within exact outcomes with all censored
	// outcomes. Early cancellations are excluded because the operator removed
	// the offer before the fixed exposure window ended.
	BoundsN int
	Bounds  []BiasBoundPoint

	rate   *float64
	rateCI *Interval
}

// CensoredSensitivity is the old linear-fill-in-time projection, retained
// only as an explicitly assumption-dependent view of terminal offers that
// outlived the window. It is never folded into the diagnostic survivor sweep
// or bounds.
type CensoredSensitivity struct {
	N        int
	Spearman float64
	Sweep    []SweepPoint
}

type Result struct {
	// HorizonHours remains the buy horizon as a compatibility alias.
	HorizonHours     float64
	BuyHorizonHours  float64
	SellHorizonHours float64
	Buy              LegResult
	Sell             LegResult
}

type observation struct {
	itemID    int64
	day       int64
	touchedV  float64
	qtyTotal  float64
	qtyFilled float64
}

const millisecondsPerSecond int64 = 1000

// floorMillisToBucketSeconds aligns an exact Unix-millisecond timestamp down
// to the five-minute grid and returns the bucket timestamp in Unix seconds.
func floorMillisToBucketSeconds(tsMS int64) int64 {
	bucketMillis := store.BucketSeconds * millisecondsPerSecond
	return (tsMS - tsMS%bucketMillis) / millisecondsPerSecond
}

// ceilMillisToBucketSeconds preserves an exact boundary; any positive
// subsecond offset advances to the next complete bucket.
func ceilMillisToBucketSeconds(tsMS int64) int64 {
	floored := floorMillisToBucketSeconds(tsMS)
	if floored*millisecondsPerSecond == tsMS {
		return floored
	}
	return floored + store.BucketSeconds
}

// calibrationWindow returns the half-open range of complete aggregate
// buckets wholly contained in the offer's exact exposure window. An offer
// posted on a bucket boundary includes that bucket; partial buckets at either
// edge are excluded because their within-bucket trade timing is unknown.
func calibrationWindow(postedAtMS, horizonSeconds int64) (start, end int64) {
	start = ceilMillisToBucketSeconds(postedAtMS)
	end = floorMillisToBucketSeconds(postedAtMS + horizonSeconds*millisecondsPerSecond)
	return start, end
}

// touchedVolume sums target-item volume only over calibrationWindow's
// complete, half-open bucket range. It does not prorate either partial edge.
func touchedVolume(pts []store.SeriesPoint, windowStart, windowEnd int64, price float64, isBuy bool) float64 {
	var v float64
	for _, p := range pts {
		if p.Timestamp < windowStart || p.Timestamp >= windowEnd {
			continue
		}
		if isBuy {
			if p.AvgLowPrice != nil && float64(*p.AvgLowPrice) <= price {
				v += float64(p.LowPriceVolume)
			}
		} else if p.AvgHighPrice != nil && float64(*p.AvgHighPrice) >= price {
			v += float64(p.HighPriceVolume)
		}
	}
	return v
}

func bucketCoverage(covered map[int64]struct{}, windowStart, windowEnd int64) (present, expected int) {
	expected = int((windowEnd - windowStart) / store.BucketSeconds)
	if expected <= 0 {
		return 0, 0
	}
	for ts := windowStart; ts < windowEnd; ts += store.BucketSeconds {
		if _, ok := covered[ts]; ok {
			present++
		}
	}
	return present, expected
}

// marketCoverage separates collection presence from one item's activity.
// covered contains globally collected timestamps; firstTS/lastTS bound the
// globally covered range even when the target item did not trade there.
type marketCoverage struct {
	covered         map[int64]struct{}
	firstTS, lastTS *int64
}

type cohortKind int

const (
	cohortDiscard cohortKind = iota
	cohortCompletedWithin
	cohortCancelledWithin
	cohortCompletedAfter
	cohortCancelledAfter
	cohortStillOpen
)

type classified struct {
	reason      string
	kind        cohortKind
	obs         observation
	lifetimeSec float64
	hasLifetime bool

	// Compatibility helper retained for package-level tests.
	censored bool
}

// classifyOffer requires global collection coverage for every complete bucket
// in the calibration window, then measures touches from the target item's rows.
// A window containing no complete bucket is insufficiently covered.
func classifyOffer(o offers.OfferRow, pts []store.SeriesPoint, coverage marketCoverage, horizonSeconds int64, endTS *int64) classified {
	if o.PostedAtMs == nil {
		return classified{reason: ReasonMissingPostedAt}
	}
	if o.QtyTotal <= 0 {
		return classified{reason: ReasonInvalidQty}
	}
	postedTS := *o.PostedAtMs / millisecondsPerSecond
	windowStart, windowEnd := calibrationWindow(*o.PostedAtMs, horizonSeconds)
	if endTS != nil && windowEnd > *endTS {
		return classified{reason: ReasonAfterEndTS}
	}
	if coverage.firstTS == nil || coverage.lastTS == nil {
		return classified{reason: ReasonNoMarketData}
	}
	if postedTS < *coverage.firstTS || postedTS > *coverage.lastTS {
		return classified{reason: ReasonOutsideCoverage}
	}
	present, expected := bucketCoverage(coverage.covered, windowStart, windowEnd)
	if expected == 0 || float64(present)/float64(expected) < MinBucketCoverage {
		return classified{reason: ReasonInsufficientCoverage}
	}
	v := touchedVolume(pts, windowStart, windowEnd, float64(o.Price), o.IsBuy)
	if v <= 0 {
		return classified{reason: ReasonZeroTouchedVolume}
	}
	obs := observation{
		itemID: o.ItemID, day: postedTS / 86400, touchedV: v,
		qtyTotal: float64(o.QtyTotal), qtyFilled: float64(o.QtyFilled),
	}
	if o.CompletedAtMs == nil {
		return classified{kind: cohortStillOpen, obs: obs, censored: true}
	}
	completedTS := *o.CompletedAtMs / 1000
	lifetimeSec := float64(completedTS - postedTS)
	if lifetimeSec > float64(horizonSeconds) {
		if strings.HasPrefix(o.State, "CANCELLED_") {
			return classified{kind: cohortCancelledAfter, obs: obs, lifetimeSec: lifetimeSec, hasLifetime: lifetimeSec > 0, censored: true}
		}
		return classified{kind: cohortCompletedAfter, obs: obs, lifetimeSec: lifetimeSec, hasLifetime: lifetimeSec > 0, censored: true}
	}
	if strings.HasPrefix(o.State, "CANCELLED_") {
		return classified{kind: cohortCancelledWithin, obs: obs, lifetimeSec: lifetimeSec, hasLifetime: lifetimeSec > 0}
	}
	return classified{kind: cohortCompletedWithin, obs: obs, lifetimeSec: lifetimeSec, hasLifetime: lifetimeSec > 0}
}

func prediction(o observation, c float64) float64 {
	p := c * o.touchedV / o.qtyTotal
	if p > 1 {
		return 1
	}
	if p < 0 {
		return 0
	}
	return p
}

func realized(o observation) float64 {
	r := o.qtyFilled / o.qtyTotal
	if r < 0 {
		return 0
	}
	if r > 1 {
		return 1
	}
	return r
}

func biasAt(obs []observation, c float64) float64 {
	var sum float64
	for _, o := range obs {
		sum += prediction(o, c) - realized(o)
	}
	return safeDiv(sum, float64(len(obs)))
}

func sweepLeg(obs []observation) ([]SweepPoint, float64) {
	sweep := make([]SweepPoint, len(CandidateRates))
	for i, c := range CandidateRates {
		var sumAbs, sumSigned float64
		for _, o := range obs {
			diff := prediction(o, c) - realized(o)
			sumAbs += absF(diff)
			sumSigned += diff
		}
		n := float64(len(obs))
		sweep[i] = SweepPoint{C: c, MAE: safeDiv(sumAbs, n), Bias: safeDiv(sumSigned, n)}
	}
	ratio := make([]float64, len(obs))
	real := make([]float64, len(obs))
	for i, o := range obs {
		ratio[i] = o.touchedV / o.qtyTotal
		real[i] = realized(o)
	}
	return sweep, Spearman(ratio, real)
}

// zeroBiasRate solves the actual monotone, piecewise-linear bias function.
// It does not interpolate across a sparse display grid containing unknown
// clamp breakpoints.
func zeroBiasRate(obs []observation) (float64, bool) {
	if len(obs) == 0 || biasAt(obs, 0) > 0 || biasAt(obs, 1) < 0 {
		return 0, false
	}
	lo, hi := 0.0, 1.0
	for i := 0; i < 64; i++ {
		mid := (lo + hi) / 2
		if biasAt(obs, mid) < 0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return (lo + hi) / 2, true
}

type blockKey struct{ itemID, day int64 }

func bootstrapCI(obs []observation) *Interval {
	blocks := make(map[blockKey][]observation)
	for _, o := range obs {
		k := blockKey{o.itemID, o.day}
		blocks[k] = append(blocks[k], o)
	}
	if len(blocks) < 2 {
		return nil
	}
	keys := make([]blockKey, 0, len(blocks))
	for k := range blocks {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].itemID == keys[j].itemID {
			return keys[i].day < keys[j].day
		}
		return keys[i].itemID < keys[j].itemID
	})
	rng := rand.New(rand.NewSource(1))
	rates := make([]float64, 0, bootstrapReplicates)
	for i := 0; i < bootstrapReplicates; i++ {
		var sample []observation
		for range keys {
			k := keys[rng.Intn(len(keys))]
			sample = append(sample, blocks[k]...)
		}
		if r, ok := zeroBiasRate(sample); ok {
			rates = append(rates, r)
		}
	}
	if len(rates) < bootstrapReplicates/2 {
		return nil
	}
	sort.Float64s(rates)
	lo := rates[int(0.025*float64(len(rates)-1))]
	hi := rates[int(0.975*float64(len(rates)-1))]
	return &Interval{Low: lo, High: hi}
}

func biasBounds(completed, censored []observation) []BiasBoundPoint {
	n := float64(len(completed) + len(censored))
	if n == 0 {
		return nil
	}
	out := make([]BiasBoundPoint, len(CandidateRates))
	for i, c := range CandidateRates {
		var low, high float64
		for _, o := range completed {
			d := prediction(o, c) - realized(o)
			low += d
			high += d
		}
		for _, o := range censored {
			p := prediction(o, c)
			low += p - realized(o)
			high += p
		}
		out[i] = BiasBoundPoint{C: c, Low: low / n, High: high / n}
	}
	return out
}

type legAccumulator struct {
	completed        []observation
	censored         []observation
	censoredWithLife []observation
	lifetimes        []float64
	items            map[int64]struct{}
	discards         map[string]int
	cohorts          CohortCounts
}

func newLegAccumulator() *legAccumulator {
	return &legAccumulator{items: map[int64]struct{}{}, discards: map[string]int{}}
}

func (a *legAccumulator) add(c classified) {
	if c.reason != "" {
		a.discards[c.reason]++
		return
	}
	switch c.kind {
	case cohortCompletedWithin:
		a.completed = append(a.completed, c.obs)
		a.items[c.obs.itemID] = struct{}{}
		a.cohorts.CompletedWithin++
	case cohortCancelledWithin:
		a.cohorts.CancelledWithin++
	case cohortCompletedAfter:
		a.censored = append(a.censored, c.obs)
		a.censoredWithLife = append(a.censoredWithLife, c.obs)
		a.lifetimes = append(a.lifetimes, c.lifetimeSec)
		a.cohorts.CompletedAfter++
	case cohortCancelledAfter:
		a.censored = append(a.censored, c.obs)
		a.censoredWithLife = append(a.censoredWithLife, c.obs)
		a.lifetimes = append(a.lifetimes, c.lifetimeSec)
		a.cohorts.CancelledAfter++
	case cohortStillOpen:
		a.censored = append(a.censored, c.obs)
		a.cohorts.StillOpen++
	}
}

func Run(cfg *config.Config, buyHorizonHours, sellHorizonHours float64, endTS *int64) (Result, error) {
	if buyHorizonHours <= 0 || sellHorizonHours <= 0 {
		return Result{}, fmt.Errorf("calibrate: buy and sell horizons must be positive, got buy=%v sell=%v", buyHorizonHours, sellHorizonHours)
	}
	j, err := journal.Open(cfg.JournalPath)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: open journal at %s: %w", cfg.JournalPath, err)
	}
	defer j.Close()
	os := offers.NewOfferStore(j)
	all, err := os.AllOffers()
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load offers: %w", err)
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: open market db at %s: %w", cfg.DBPath, err)
	}
	defer st.Close()

	buySeconds := int64(buyHorizonHours * 3600)
	sellSeconds := int64(sellHorizonHours * 3600)
	coverage := marketCoverage{covered: map[int64]struct{}{}}
	coverage.firstTS, coverage.lastTS, err = st.CoveredWindowBounds(0)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load market coverage bounds: %w", err)
	}
	if coverage.firstTS != nil {
		var coverageStart, coverageEnd int64
		haveRelevantWindow := false
		for _, o := range all {
			if o.PostedAtMs == nil || o.QtyTotal <= 0 {
				continue
			}
			h := sellSeconds
			if o.IsBuy {
				h = buySeconds
			}
			windowStart, windowEnd := calibrationWindow(*o.PostedAtMs, h)
			if endTS != nil && windowEnd > *endTS {
				continue
			}
			windowLast := windowEnd - store.BucketSeconds
			if windowLast < *coverage.firstTS || windowStart > *coverage.lastTS {
				continue
			}
			if windowStart < *coverage.firstTS {
				windowStart = *coverage.firstTS
			}
			if windowLast > *coverage.lastTS {
				windowLast = *coverage.lastTS
			}
			if !haveRelevantWindow || windowStart < coverageStart {
				coverageStart = windowStart
			}
			if !haveRelevantWindow || windowLast > coverageEnd {
				coverageEnd = windowLast
			}
			haveRelevantWindow = true
		}
		if haveRelevantWindow {
			coverage.covered, err = st.CoveredWindows(coverageStart, coverageEnd, 0)
			if err != nil {
				return Result{}, fmt.Errorf("calibrate: load covered market windows: %w", err)
			}
		}
	}

	// Read collection coverage before the item rows. InsertWindow commits a
	// complete timestamp atomically, so a concurrent commit after this point
	// can only leave the older, conservative coverage view; it cannot admit a
	// bucket whose target-item row was absent from the earlier series view.
	itemSet := map[int64]struct{}{}
	for _, o := range all {
		itemSet[o.ItemID] = struct{}{}
	}
	itemIDs := make([]int64, 0, len(itemSet))
	for id := range itemSet {
		itemIDs = append(itemIDs, id)
	}
	sort.Slice(itemIDs, func(i, j int) bool { return itemIDs[i] < itemIDs[j] })
	seriesByItem, err := st.LoadAllSeries(itemIDs, nil, endTS)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load market series: %w", err)
	}

	buy, sell := newLegAccumulator(), newLegAccumulator()
	for _, o := range all {
		h := sellSeconds
		a := sell
		if o.IsBuy {
			h = buySeconds
			a = buy
		}
		a.add(classifyOffer(o, seriesByItem[o.ItemID], coverage, h, endTS))
	}
	return Result{
		HorizonHours: buyHorizonHours, BuyHorizonHours: buyHorizonHours,
		SellHorizonHours: sellHorizonHours,
		Buy:              buildLegResult(buy, float64(buySeconds)),
		Sell:             buildLegResult(sell, float64(sellSeconds)),
	}, nil
}

func buildLegResult(a *legAccumulator, windowSeconds float64) LegResult {
	sweep, spearman := sweepLeg(a.completed)
	atOne, atZero := endpointMass(a.completed)
	res := LegResult{
		N: len(a.completed), NItems: len(a.items), Spearman: spearman,
		Sweep: sweep, FracAtOne: atOne, FracAtZero: atZero,
		Cohorts: a.cohorts, Discards: a.discards,
		NCensored: len(a.censored), BoundsN: len(a.completed) + len(a.censored),
		Bounds: biasBounds(a.completed, a.censored),
	}
	if r, ok := zeroBiasRate(a.completed); ok {
		res.rate = &r
		res.rateCI = bootstrapCI(a.completed)
	}
	if len(a.censoredWithLife) > 0 {
		proxied := make([]observation, len(a.censoredWithLife))
		for i, o := range a.censoredWithLife {
			frac := windowSeconds / a.lifetimes[i]
			if frac > 1 {
				frac = 1
			}
			proxied[i] = o
			proxied[i].qtyFilled = o.qtyFilled * frac
		}
		pSweep, pSpearman := sweepLeg(proxied)
		res.Censored = &CensoredSensitivity{N: len(proxied), Spearman: pSpearman, Sweep: pSweep}
	}
	return res
}

func endpointMass(obs []observation) (atOne, atZero float64) {
	if len(obs) == 0 {
		return 0, 0
	}
	var one, zero int
	for _, o := range obs {
		r := realized(o)
		if r >= 1 {
			one++
		} else if r <= 0 {
			zero++
		}
	}
	n := float64(len(obs))
	return float64(one) / n, float64(zero) / n
}

func (l LegResult) ZeroBiasRate() (float64, bool) {
	if l.rate == nil {
		return 0, false
	}
	return *l.rate, true
}

func (l LegResult) ZeroBiasCI() (*Interval, bool) {
	return l.rateCI, l.rateCI != nil
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func safeDiv(a, b float64) float64 {
	if b == 0 {
		return 0
	}
	return a / b
}
