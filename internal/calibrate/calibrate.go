// Package calibrate compares the fill model's capture-rate assumption with
// the operator's own GE offers. Raw RuneLite cumulative observations narrow
// the realized quantity at an arbitrary horizon to a literal interval. Legacy
// offers and observation gaps retain wider censoring bounds. The package
// reports that uncertainty instead of selecting a strategy constant from a
// completion-selected subset and calling it ground truth.
//
// Alongside the estimator cohorts, each leg's Strata place every counted
// Offer exactly once by Offer origin and outcome, so the Offers the sweep
// cannot use stay in the reported population. Passive or marketable status
// comes only from an Offer's own placement evidence and is otherwise unknown;
// suggested prices come only from the Offer's linked accepted Decision; money
// is production matched-lot money (tradelog/matching) under the Portfolio's
// overrides. Every read goes through the owner's journal.Portfolio.
//
// Estimates keep censoring bounds (identification) apart from sampling
// uncertainty, which resamples item-day and weekly clusters rather than
// Offers. Repeated served polls of one Market snapshot are one Exposure
// (grade.ServedExposure) while each Decision stays distinct, every estimate
// names the semantics and tiers it holds, and an interval from too few
// clusters or mostly failed resamples is reported unsupported, not printed.
package calibrate

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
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
)

type SweepPoint struct {
	C    float64
	MAE  float64
	Bias float64
}

// BiasBoundPoint is the population bias interval at one candidate rate.
// Low uses each offer's largest quantity allowed at the horizon; High uses its
// smallest. Both are valid without inventing a fill path between observations.
type BiasBoundPoint struct {
	C    float64
	Low  float64
	High float64
}

type Interval struct {
	Low  float64
	High float64
}

// CohortCounts preserves the legacy parent-row lifecycle split. Its
// CompletedWithin cohort is a diagnostic survivor cohort, not an unbiased
// population sample.
type CohortCounts struct {
	CompletedWithin int
	CancelledWithin int
	CompletedAfter  int
	CancelledAfter  int
	StillOpen       int
}

// HorizonCohorts describes the population selected from reconstructed horizon
// quantities. ObservationGaps overlaps Exact/Bounded: equal cumulative values
// can prove an exact quantity across a client-observation gap even though the
// gap itself must remain visible.
type HorizonCohorts struct {
	Exact              int
	Bounded            int
	ObservationGaps    int
	EarlyCancellations int
	LegacyOffers       int
}

// LegacyDiagnostic preserves the former completed-within-window report for
// historical comparison. It is intentionally separate from the reconstructed
// exact cohort used for the main sweep.
type LegacyDiagnostic struct {
	N        int
	NItems   int
	Spearman float64
	Sweep    []SweepPoint
	rate     *float64
	rateCI   *Interval
}

type LegResult struct {
	Selection *SelectionCounts
	// N, Spearman, Sweep, and endpoint masses describe offers whose horizon
	// quantity is exact. NItems and NClusters describe every selected exact or
	// bounded horizon outcome.
	N          int
	NItems     int
	NClusters  int
	Spearman   float64
	Sweep      []SweepPoint
	FracAtOne  float64
	FracAtZero float64

	Cohorts  CohortCounts
	Horizon  HorizonCohorts
	Discards map[string]int
	Legacy   LegacyDiagnostic

	// Strata report every counted Offer on the leg by origin and outcome,
	// including those the estimator cohorts cannot use; see Stratum.
	Strata []Stratum

	// NCensored retains the legacy censored-population count for JSON and
	// Go-call compatibility. Horizon.Bounded is the reconstructed cohort.
	NCensored int
	Censored  *CensoredSensitivity

	// Bounds combine reconstructed exact and bounded horizon outcomes. Early
	// cancellations are excluded because the operator removed the offer before
	// the fixed exposure window ended.
	BoundsN int
	Bounds  []BiasBoundPoint

	// Estimates separate censoring bounds from clustered sampling
	// uncertainty over the same selected Offers: first the pooled leg, whose
	// Contexts label every semantics and tier it pools, then one per context.
	Estimates []Estimate

	rate       *float64
	rateCI     *Interval
	rateBounds *Interval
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
	// Evidence counts the raw observations and intervals left out of every
	// reconstruction because they were unresolved, duplicates, spanned
	// Linked devices, or regressed in time (journal.TimingObservations), plus
	// the Offers whose device-backed series had no posted row to anchor the
	// horizon on its own clock (Unanchored, see seriesPostedAtMillis).
	Evidence journal.TimingExclusions
	Buy      LegResult
	Sell     LegResult
}

type observation struct {
	itemID    int64
	day       int64
	touchedV  float64
	qtyTotal  float64
	qtyFilled float64
}

type boundedObservation struct {
	observation
	qtyLow  float64
	qtyHigh float64
}

type horizonOutcome struct {
	bound             boundedObservation
	exact             bool
	gap               bool
	earlyCancellation bool
	legacy            bool
}

// derivedFillBucket is an observed five-minute fill total. StartMS is aligned
// to the same fixed UTC half-open grid as market data. Unknown is set when a
// cumulative increase spans a missing RuneLite snapshot boundary; the change
// is never spread across the unseen buckets.
type derivedFillBucket struct {
	StartMS        int64
	Qty            int64
	Unknown        bool
	ObservationGap bool
}

const millisecondsPerSecond int64 = 1000

const observationBucketMillis = store.BucketSeconds * millisecondsPerSecond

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
func calibrationWindowMillis(postedAtMS, horizonMS int64) (start, end int64) {
	start = ceilMillisToBucketSeconds(postedAtMS)
	end = floorMillisToBucketSeconds(postedAtMS + horizonMS)
	return start, end
}

// calibrationWindow retains the whole-second helper used by package tests and
// older callers. Runtime calibration uses calibrationWindowMillis so raw
// observation boundaries keep their millisecond precision.
func calibrationWindow(postedAtMS, horizonSeconds int64) (start, end int64) {
	return calibrationWindowMillis(postedAtMS, horizonSeconds*millisecondsPerSecond)
}

func observationBucketStart(tsMS int64) int64 {
	return tsMS - tsMS%observationBucketMillis
}

func cancelledState(state string) bool {
	return strings.HasPrefix(state, "CANCELLED_")
}

// observationGap reports whether the client failed to supply the boundary
// snapshots that should bracket an arbitrary horizon. Observations need not be
// stamped exactly on the UTC edge: the plugin records the first real game tick
// after it (PartitionedOfferEvidence.PERIOD_MS). What matters is that their
// UTC five-minute bucket indices are no more than one apart.
func observationGap(before, after *journal.Observation, series []derivedFillBucket) bool {
	if before == nil || after == nil {
		return true
	}
	first := observationBucketStart(before.ObservedAtMs)
	last := observationBucketStart(after.ObservedAtMs)
	for _, bucket := range series {
		if bucket.StartMS < first || bucket.StartMS > last {
			continue
		}
		if bucket.ObservationGap {
			return true
		}
	}
	return false
}

// seriesPostedAtMillis returns the posted time on rows' own clock, the anchor
// of the horizon boundary every row is compared against. The Parent's
// posted_at_ms is the earliest any device reported (journal.MergeParents), so
// for a device-backed series it may come from another Linked device's clock,
// and comparing against it would be an interval spanning devices. The series'
// own posted row is therefore the anchor; without one, only an imported
// series shares the Parent's (history-file) clock. A device-backed series with
// no posted row has no same-clock anchor and reports false.
func seriesPostedAtMillis(o journal.Offer, rows []journal.Observation) (int64, bool) {
	for _, row := range rows {
		if row.Kind == "posted" {
			return row.ObservedAtMs, true
		}
	}
	if len(rows) > 0 && rows[0].DeviceID == nil {
		return *o.PostedAtMs, true
	}
	return 0, false
}

// reconstructObservedHorizon derives the literal cumulative-quantity bounds
// around postedAtMS+horizon, postedAtMS being on rows' own clock (see
// seriesPostedAtMillis). A terminal cancellation strictly before the
// boundary is excluded for incomplete exposure. A non-cancelled terminal seen
// by the boundary proves the final quantity exactly. Later terminal rows are
// only upper bounds: they never acquire an invented completion time.
func reconstructObservedHorizon(o journal.Offer, rows []journal.Observation, postedAtMS, horizonMS int64) horizonOutcome {
	boundary := postedAtMS + horizonMS
	fillSeries := deriveFiveMinuteFillSeries(rows)
	var before, after *journal.Observation
	for i := range rows {
		row := &rows[i]
		if row.Kind == "terminal" && cancelledState(row.State) && row.ObservedAtMs < boundary {
			return horizonOutcome{earlyCancellation: true}
		}
		if row.Kind == "terminal" && !cancelledState(row.State) && row.ObservedAtMs <= boundary {
			obs := observationForOffer(o, row.QtyFilled)
			return horizonOutcome{bound: exactBound(obs), exact: true}
		}
		if row.ObservedAtMs == boundary {
			obs := observationForOffer(o, row.QtyFilled)
			return horizonOutcome{bound: exactBound(obs), exact: true}
		}
		if row.ObservedAtMs < boundary {
			before = row
			continue
		}
		if after == nil {
			after = row
		}
	}

	clampQty := func(qty int64) int64 {
		if qty < 0 {
			return 0
		}
		if qty > o.QtyTotal {
			return o.QtyTotal
		}
		return qty
	}
	low := int64(0)
	if before != nil {
		low = clampQty(before.QtyFilled)
	}
	high := clampQty(o.QtyFilled)
	if after != nil {
		high = clampQty(after.QtyFilled)
	}
	if high < low {
		high = low
	}
	obs := observationForOffer(o, low)
	bound := boundedObservation{observation: obs, qtyLow: float64(low), qtyHigh: float64(high)}
	return horizonOutcome{
		bound: bound,
		exact: low == high,
		gap:   observationGap(before, after, fillSeries),
	}
}

// horizonOutcomeFor reconstructs an Offer's horizon quantity from its own
// timing series, or from its lifecycle when that series has no same-clock
// anchor (anchored=false). The Offer must have a posted time and quantity.
func horizonOutcomeFor(o journal.Offer, rows []journal.Observation, horizonMS int64) (outcome horizonOutcome, anchored bool) {
	postedAtMS, anchored := seriesPostedAtMillis(o, rows)
	if !anchored {
		return reconstructLegacyHorizon(lifecycleMillis(o, horizonMS)), false
	}
	return reconstructObservedHorizon(o, rows, postedAtMS, horizonMS), true
}

func observationForOffer(o journal.Offer, qtyFilled int64) observation {
	postedTS := *o.PostedAtMs / millisecondsPerSecond
	return observation{
		itemID: o.ItemID, day: postedTS / 86400,
		qtyTotal: float64(o.QtyTotal), qtyFilled: float64(qtyFilled),
	}
}

func exactBound(o observation) boundedObservation {
	return boundedObservation{observation: o, qtyLow: o.qtyFilled, qtyHigh: o.qtyFilled}
}

func reconstructLegacyHorizon(c classified) horizonOutcome {
	switch c.kind {
	case cohortCancelledWithin:
		return horizonOutcome{earlyCancellation: true, legacy: true}
	case cohortCompletedWithin:
		return horizonOutcome{bound: exactBound(c.obs), exact: true, legacy: true}
	default:
		return horizonOutcome{
			bound:  boundedObservation{observation: c.obs, qtyLow: 0, qtyHigh: c.obs.qtyFilled},
			legacy: true,
		}
	}
}

// deriveFiveMinuteFillSeries converts observed cumulative changes into fixed
// UTC half-open buckets. A change seen without a missing boundary is assigned
// wholly to the bucket where RuneLite observed it. If it spans a snapshot gap,
// every bucket it could belong to is unknown; no uniform interpolation is
// performed. ObservationGap remains set even when equal cumulative endpoints
// prove that the intervening fill total was zero.
func deriveFiveMinuteFillSeries(rows []journal.Observation) []derivedFillBucket {
	if len(rows) == 0 {
		return nil
	}
	first := observationBucketStart(rows[0].ObservedAtMs)
	last := observationBucketStart(rows[len(rows)-1].ObservedAtMs)
	buckets := make([]derivedFillBucket, 0, int((last-first)/observationBucketMillis)+1)
	byStart := map[int64]int{}
	for start := first; start <= last; start += observationBucketMillis {
		byStart[start] = len(buckets)
		buckets = append(buckets, derivedFillBucket{StartMS: start})
	}
	if rows[0].QtyFilled > 0 && rows[0].Kind != "posted" {
		buckets[0].Unknown = true
	}
	for i := 1; i < len(rows); i++ {
		prev, current := rows[i-1], rows[i]
		delta := current.QtyFilled - prev.QtyFilled
		prevStart := observationBucketStart(prev.ObservedAtMs)
		currentStart := observationBucketStart(current.ObservedAtMs)
		if currentStart-prevStart > observationBucketMillis {
			for start := prevStart; start <= currentStart; start += observationBucketMillis {
				bucket := &buckets[byStart[start]]
				if delta != 0 {
					bucket.Unknown = true
				}
			}
			for start := prevStart + observationBucketMillis; start < currentStart; start += observationBucketMillis {
				buckets[byStart[start]].ObservationGap = true
			}
			continue
		}
		if delta == 0 {
			continue
		}
		buckets[byStart[currentStart]].Qty += delta
	}
	return buckets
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
func classifyOfferMillis(o journal.Offer, pts []store.SeriesPoint, coverage marketCoverage, horizonMS int64) classified {
	if o.PostedAtMs == nil {
		return classified{reason: ReasonMissingPostedAt}
	}
	if o.QtyTotal <= 0 {
		return classified{reason: ReasonInvalidQty}
	}
	postedTS := *o.PostedAtMs / millisecondsPerSecond
	windowStart, windowEnd := calibrationWindowMillis(*o.PostedAtMs, horizonMS)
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
	c := lifecycleMillis(o, horizonMS)
	c.obs.touchedV = v
	return c
}

// lifecycleMillis places an Offer with a posted time and positive quantity in
// its parent-row lifecycle cohort, without any market measurement.
func lifecycleMillis(o journal.Offer, horizonMS int64) classified {
	obs := observation{
		itemID: o.ItemID, day: *o.PostedAtMs / millisecondsPerSecond / 86400,
		qtyTotal: float64(o.QtyTotal), qtyFilled: float64(o.QtyFilled),
	}
	if o.CompletedAtMs == nil {
		return classified{kind: cohortStillOpen, obs: obs, censored: true}
	}
	lifetimeMS := *o.CompletedAtMs - *o.PostedAtMs
	lifetimeSec := float64(lifetimeMS) / float64(millisecondsPerSecond)
	if lifetimeMS > horizonMS {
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

// classifyOffer retains the whole-second package seam while production keeps
// exact millisecond lifecycle boundaries through classifyOfferMillis.
func classifyOffer(o journal.Offer, pts []store.SeriesPoint, coverage marketCoverage, horizonSeconds int64) classified {
	return classifyOfferMillis(o, pts, coverage, horizonSeconds*millisecondsPerSecond)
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

func observationBlocks(obs []observation) (map[blockKey][]observation, []blockKey) {
	blocks := make(map[blockKey][]observation)
	for _, o := range obs {
		k := blockKey{o.itemID, o.day}
		blocks[k] = append(blocks[k], o)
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
	return blocks, keys
}

func sampleObservationBlocks(blocks map[blockKey][]observation, keys []blockKey, rng *rand.Rand) []observation {
	var sample []observation
	for range keys {
		k := keys[rng.Intn(len(keys))]
		sample = append(sample, blocks[k]...)
	}
	return sample
}

func bootstrapCI(obs []observation) *Interval {
	blocks, keys := observationBlocks(obs)
	if len(blocks) < MinBootstrapClusters {
		return nil
	}
	rng := rand.New(rand.NewSource(1))
	rates := make([]float64, 0, bootstrapReplicates)
	for i := 0; i < bootstrapReplicates; i++ {
		sample := sampleObservationBlocks(blocks, keys, rng)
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
	bounds := make([]boundedObservation, 0, len(completed)+len(censored))
	for _, o := range completed {
		bounds = append(bounds, exactBound(o))
	}
	for _, o := range censored {
		bounds = append(bounds, boundedObservation{observation: o, qtyLow: 0, qtyHigh: o.qtyFilled})
	}
	return boundedBiasBounds(bounds)
}

func boundedBiasAt(obs []boundedObservation, c float64) (low, high float64) {
	for _, o := range obs {
		p := prediction(o.observation, c)
		low += p - safeDiv(o.qtyHigh, o.qtyTotal)
		high += p - safeDiv(o.qtyLow, o.qtyTotal)
	}
	n := float64(len(obs))
	return safeDiv(low, n), safeDiv(high, n)
}

func boundedBiasBounds(obs []boundedObservation) []BiasBoundPoint {
	n := float64(len(obs))
	if n == 0 {
		return nil
	}
	out := make([]BiasBoundPoint, len(CandidateRates))
	for i, c := range CandidateRates {
		low, high := boundedBiasAt(obs, c)
		out[i] = BiasBoundPoint{C: c, Low: low, High: high}
	}
	return out
}

// zeroBiasInterval returns every capture rate in [0,1] whose predicted mean
// can equal a realized mean permitted by the literal quantity bounds.
func zeroBiasInterval(obs []boundedObservation) *Interval {
	if len(obs) == 0 {
		return nil
	}
	low0, high0 := boundedBiasAt(obs, 0)
	low1, high1 := boundedBiasAt(obs, 1)
	if low0 > 0 || high1 < 0 {
		return nil
	}
	root := func(useHigh bool) float64 {
		lo, hi := 0.0, 1.0
		for i := 0; i < 64; i++ {
			mid := (lo + hi) / 2
			low, high := boundedBiasAt(obs, mid)
			bias := low
			if useHigh {
				bias = high
			}
			if bias < 0 {
				lo = mid
			} else {
				hi = mid
			}
		}
		return (lo + hi) / 2
	}
	lower := 0.0
	if high0 < 0 {
		lower = root(true)
	}
	upper := 1.0
	if low1 > 0 {
		upper = root(false)
	}
	if lower > upper {
		return nil
	}
	return &Interval{Low: lower, High: upper}
}

type legAccumulator struct {
	completed        []observation
	censored         []observation
	censoredWithLife []observation
	lifetimes        []float64
	items            map[int64]struct{}
	discards         map[string]int
	cohorts          CohortCounts
	horizonExact     []observation
	horizonBounds    []boundedObservation
	horizonItems     map[int64]struct{}
	horizonClusters  map[blockKey]struct{}
	horizonCohorts   HorizonCohorts
	sampled          []sampledOffer
}

func newLegAccumulator() *legAccumulator {
	return &legAccumulator{
		items: map[int64]struct{}{}, discards: map[string]int{},
		horizonItems: map[int64]struct{}{}, horizonClusters: map[blockKey]struct{}{},
	}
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

// addHorizon adds a market-eligible Offer's horizon outcome. link is its
// linked accepted Decision, if any, and postedAtMs its posted time.
func (a *legAccumulator) addHorizon(c classified, outcome horizonOutcome, link *suggestionLink, postedAtMs int64) {
	if c.reason != "" {
		return
	}
	if outcome.legacy {
		a.horizonCohorts.LegacyOffers++
	}
	if outcome.earlyCancellation {
		a.horizonCohorts.EarlyCancellations++
		return
	}
	outcome.bound.touchedV = c.obs.touchedV
	a.horizonBounds = append(a.horizonBounds, outcome.bound)
	a.horizonItems[c.obs.itemID] = struct{}{}
	a.horizonClusters[blockKey{c.obs.itemID, c.obs.day}] = struct{}{}
	if outcome.gap {
		a.horizonCohorts.ObservationGaps++
	}
	sampled := sampledOffer{bound: outcome.bound, exact: outcome.exact, link: link, atMs: postedAtMs}
	if link != nil {
		sampled.atMs = link.exposureAtMs
	}
	a.sampled = append(a.sampled, sampled)
	if outcome.exact {
		a.horizonCohorts.Exact++
		exact := outcome.bound.observation
		exact.qtyFilled = outcome.bound.qtyLow
		a.horizonExact = append(a.horizonExact, exact)
		return
	}
	a.horizonCohorts.Bounded++
}

func horizonMillis(hours float64) (int64, error) {
	if math.IsNaN(hours) || math.IsInf(hours, 0) || hours <= 0 {
		return 0, fmt.Errorf("must be a finite positive number of hours")
	}
	millis := hours * 3600 * float64(millisecondsPerSecond)
	if math.IsInf(millis, 0) || millis >= float64(math.MaxInt64) {
		return 0, fmt.Errorf("is too large")
	}
	if millis < 1 {
		return 0, fmt.Errorf("must be at least one millisecond")
	}
	return int64(math.Round(millis)), nil
}

// Run measures one Character's realized fill behaviour. owner is required:
// fill calibration is built from that Character's own offers and
// observations, and a population blended across two Portfolios describes
// neither.
func Run(cfg *config.Config, owner journal.PortfolioOwner, buyHorizonHours, sellHorizonHours float64, selection Selection) (Result, error) {
	if err := selection.Validate(); err != nil {
		return Result{}, err
	}
	buyHorizonMS, err := horizonMillis(buyHorizonHours)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: buy horizon %v %w", buyHorizonHours, err)
	}
	sellHorizonMS, err := horizonMillis(sellHorizonHours)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: sell horizon %v %w", sellHorizonHours, err)
	}
	j, err := journal.Open(cfg.JournalPath)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: open journal at %s: %w", cfg.JournalPath, err)
	}
	defer j.Close()
	pf, err := j.PortfolioFor(context.Background(), owner)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: %w", err)
	}
	offers := pf.Offers()
	all, err := offers.AllOffers()
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load offers: %w", err)
	}
	overrides, err := pf.Overrides().AllOverrides()
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load overrides: %w", err)
	}
	decisions, err := pf.AllDecisions()
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load decisions: %w", err)
	}
	recommendations, err := pf.AllRecommendations()
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load recommendations: %w", err)
	}
	suggestions, err := pf.LoadSuggestions(nil, nil)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load suggestions: %w", err)
	}
	links := linkSuggestions(decisions, recommendations, suggestions)
	// Matching and repricing are Portfolio facts. A counterpart or replacement
	// outside the selection must not erase an actual sale or a reprice.
	money := observedMoneyByOffer(all, overrides)
	repriced := repricedOffers(all)
	var selectedIDs map[string]bool
	var buyCounts, sellCounts *SelectionCounts
	if selection != (Selection{}) {
		buyCounts, sellCounts = &SelectionCounts{}, &SelectionCounts{}
		selectedIDs = make(map[string]bool)
		selected := make([]journal.Offer, 0, len(all))
		for _, o := range all {
			h, counts := sellHorizonMS, sellCounts
			if o.IsBuy {
				h, counts = buyHorizonMS, buyCounts
			}
			if selection.include(o, h, links[o.UUID].context, counts) {
				selectedIDs[o.UUID] = true
				selected = append(selected, o)
			}
		}
		all = selected
	}
	timing, err := offers.TimingObservations(selectedIDs)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load offer observations: %w", err)
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: open market db at %s: %w", cfg.DBPath, err)
	}
	defer st.Close()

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
			h := sellHorizonMS
			if o.IsBuy {
				h = buyHorizonMS
			}
			windowStart, windowEnd := calibrationWindowMillis(*o.PostedAtMs, h)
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
	seriesByItem, err := st.LoadAllSeries(itemIDs, selection.StartTS, selection.EndTS)
	if err != nil {
		return Result{}, fmt.Errorf("calibrate: load market series: %w", err)
	}

	evidence := timing.Exclusions

	buy, sell := newLegAccumulator(), newLegAccumulator()
	buyStrata, sellStrata := strataAccumulator{}, strataAccumulator{}
	for _, o := range all {
		h := sellHorizonMS
		a, strata := sell, sellStrata
		if o.IsBuy {
			h = buyHorizonMS
			a, strata = buy, buyStrata
		}
		rows := timing.ByOffer[o.UUID]
		audit := offerAudit{
			offer: o, repriced: repriced[o.UUID], execution: executionStatus(o, rows), money: money[o.UUID],
		}
		if l, ok := links[o.UUID]; ok {
			audit.link = &l
		}
		classified := classifyOfferMillis(o, seriesByItem[o.ItemID], coverage, h)
		a.add(classified)
		if classified.reason != "" {
			audit.outcome = outcomeForReason(classified.reason)
			// Market data alone is what is missing or empty here; the
			// realized fill is still the Offer's own evidence.
			if audit.outcome == OutcomeCoverageGap || audit.outcome == OutcomeZeroEligibleFlow {
				outcome, _ := horizonOutcomeFor(o, rows, h)
				audit.horizon = &outcome
			}
			strata.add(audit)
			continue
		}
		outcome, anchored := horizonOutcomeFor(o, rows, h)
		if !anchored && len(rows) > 0 {
			evidence.Unanchored++
		}
		a.addHorizon(classified, outcome, audit.link, *o.PostedAtMs)
		audit.outcome, audit.horizon = outcomeForHorizon(outcome), &outcome
		strata.add(audit)
	}
	buyResult := buildLegResult(buy, float64(buyHorizonMS)/float64(millisecondsPerSecond))
	buyResult.Selection = buyCounts
	buyResult.Strata = buyStrata.build()
	sellResult := buildLegResult(sell, float64(sellHorizonMS)/float64(millisecondsPerSecond))
	sellResult.Selection = sellCounts
	sellResult.Strata = sellStrata.build()
	return Result{
		HorizonHours: buyHorizonHours, BuyHorizonHours: buyHorizonHours,
		SellHorizonHours: sellHorizonHours,
		Evidence:         evidence,
		Buy:              buyResult,
		Sell:             sellResult,
	}, nil
}

func buildLegResult(a *legAccumulator, windowSeconds float64) LegResult {
	sweep, spearman := sweepLeg(a.horizonExact)
	atOne, atZero := endpointMass(a.horizonExact)
	legacySweep, legacySpearman := sweepLeg(a.completed)
	res := LegResult{
		N: len(a.horizonExact), NItems: len(a.horizonItems), NClusters: len(a.horizonClusters), Spearman: spearman,
		Sweep: sweep, FracAtOne: atOne, FracAtZero: atZero,
		Cohorts: a.cohorts, Horizon: a.horizonCohorts, Discards: a.discards,
		Legacy: LegacyDiagnostic{
			N: len(a.completed), NItems: len(a.items), Spearman: legacySpearman, Sweep: legacySweep,
		},
		NCensored: len(a.censored), BoundsN: len(a.horizonBounds),
		Bounds: boundedBiasBounds(a.horizonBounds), rateBounds: zeroBiasInterval(a.horizonBounds),
		Estimates: buildEstimates(a.sampled),
	}
	if r, ok := zeroBiasRate(a.horizonExact); ok {
		res.rate = &r
		res.rateCI = bootstrapCI(a.horizonExact)
	}
	if r, ok := zeroBiasRate(a.completed); ok {
		res.Legacy.rate = &r
		res.Legacy.rateCI = bootstrapCI(a.completed)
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

func (l LegResult) ZeroBiasRateBounds() (*Interval, bool) {
	return l.rateBounds, l.rateBounds != nil
}

func (l LegacyDiagnostic) ZeroBiasRate() (float64, bool) {
	if l.rate == nil {
		return 0, false
	}
	return *l.rate, true
}

func (l LegacyDiagnostic) ZeroBiasCI() (*Interval, bool) {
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
