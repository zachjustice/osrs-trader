package calibrate

import (
	"math/rand"
	"sort"
)

// Uncertainty. Two different things make a capture-rate estimate imprecise
// and they are reported apart. Censoring bounds are identification: the
// zero-bias rates the literal horizon quantities allow on this exact sample;
// more Offers of the same kind never narrow them. Sampling uncertainty is how
// far that interval would move on another draw of the market, and the
// independent draws are clusters, not Offers: Offers on one item and day share
// its market, repeated polls of one Market snapshot are one Exposure, and
// neighbouring snapshots and days share regimes, so a bootstrap over Offers or
// Flips would look far more precise than the evidence is.

// Sampling cluster schemes, smallest first.
const (
	ClusterItemDay   = "item_day"
	ClusterTimeBlock = "time_block"
)

// timeBlockDays groups every item's Offers into UTC calendar blocks for the
// coarser scheme. A week spans the multi-day price regimes and operator
// sessions that make neighbouring days dependent.
const timeBlockDays = 7

// MinBootstrapClusters is the fewest clusters a resampled interval is
// reported from. With fewer, the percentile bootstrap redraws the same
// handful of clusters and its interval mostly measures that handful.
const MinBootstrapClusters = 10

// Reasons an estimate's sampling interval is unsupported.
const (
	UnsupportedTooFewClusters  = "too_few_clusters"
	UnsupportedFailedResamples = "too_many_failed_resamples"
)

// Estimate is one labelled aggregate of a leg's selected (exact or bounded)
// Offers. Contexts names the semantics and tier of every Offer it holds, with
// counts: a per-context estimate holds one, the Pooled leg-wide estimate lists
// every context it pools.
type Estimate struct {
	Pooled   bool
	Contexts []RecommendationContext

	Offers  int
	Exact   int
	Bounded int
	// Exposures and Decisions count the linked Offers' distinct Exposures and
	// accepted Decisions; Unlinked Offers have neither.
	Exposures int
	Decisions int
	Unlinked  int

	// Censoring is the identification interval; nil when no capture rate in
	// [0,1] is allowed.
	Censoring *Interval
	// Sampling holds one clustered bootstrap per scheme.
	Sampling []ClusterBootstrap
}

// ClusterBootstrap resamples whole clusters with replacement and recomputes
// the censoring bounds. Failed counts every replicate without an interval;
// NoRoot is the part of Failed whose bias never crossed zero in [0,1]. Lower
// and Upper are 95% percentile intervals of the bounds' two endpoints, and are
// nil whenever Unsupported names why no interval is reported.
type ClusterBootstrap struct {
	Scheme      string
	Clusters    int
	Replicates  int
	Failed      int
	NoRoot      int
	Unsupported string
	Lower       *Interval
	Upper       *Interval
}

// sampledOffer is one selected Offer as the estimates see it. atMs places it
// in time for clustering: its Exposure's observation time when linked, so
// every Offer on one Exposure shares its clusters, else its posted time.
type sampledOffer struct {
	bound boundedObservation
	exact bool
	link  *suggestionLink
	atMs  int64
}

func (s sampledOffer) context() RecommendationContext {
	if s.link == nil {
		return RecommendationContext{}
	}
	return s.link.context
}

type clusterKey struct{ itemID, block int64 }

func clusterOf(scheme string, s sampledOffer) clusterKey {
	day := s.atMs / millisecondsPerSecond / 86400
	if scheme == ClusterTimeBlock {
		return clusterKey{block: day / timeBlockDays}
	}
	return clusterKey{itemID: s.bound.itemID, block: day}
}

// buildEstimates returns the pooled estimate followed by one per context.
func buildEstimates(offers []sampledOffer) []Estimate {
	byContext := map[RecommendationContext][]sampledOffer{}
	for _, s := range offers {
		byContext[s.context()] = append(byContext[s.context()], s)
	}
	pooled := estimate(offers)
	pooled.Pooled = true
	out := []Estimate{pooled}
	for _, c := range pooled.Contexts {
		c.Offers = 0
		out = append(out, estimate(byContext[c]))
	}
	return out
}

func estimate(offers []sampledOffer) Estimate {
	e := Estimate{Offers: len(offers)}
	contexts := map[RecommendationContext]int{}
	exposures, decisions := map[ExposureKey]struct{}{}, map[int64]struct{}{}
	bounds := make([]boundedObservation, len(offers))
	for i, s := range offers {
		bounds[i] = s.bound
		contexts[s.context()]++
		if s.exact {
			e.Exact++
		} else {
			e.Bounded++
		}
		if s.link == nil {
			e.Unlinked++
			continue
		}
		exposures[s.link.exposure] = struct{}{}
		decisions[s.link.decision] = struct{}{}
	}
	e.Contexts = sortedContexts(contexts)
	e.Exposures, e.Decisions = len(exposures), len(decisions)
	e.Censoring = zeroBiasInterval(bounds)
	for _, scheme := range []string{ClusterItemDay, ClusterTimeBlock} {
		e.Sampling = append(e.Sampling, clusterBootstrap(offers, scheme))
	}
	return e
}

func clusterBootstrap(offers []sampledOffer, scheme string) ClusterBootstrap {
	clusters := map[clusterKey][]boundedObservation{}
	for _, s := range offers {
		k := clusterOf(scheme, s)
		clusters[k] = append(clusters[k], s.bound)
	}
	b := ClusterBootstrap{Scheme: scheme, Clusters: len(clusters)}
	if b.Clusters < MinBootstrapClusters {
		b.Unsupported = UnsupportedTooFewClusters
		return b
	}
	keys := make([]clusterKey, 0, len(clusters))
	for k := range clusters {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].itemID != keys[j].itemID {
			return keys[i].itemID < keys[j].itemID
		}
		return keys[i].block < keys[j].block
	})
	rng := rand.New(rand.NewSource(1))
	lows := make([]float64, 0, bootstrapReplicates)
	highs := make([]float64, 0, bootstrapReplicates)
	for range bootstrapReplicates {
		var sample []boundedObservation
		for range keys {
			sample = append(sample, clusters[keys[rng.Intn(len(keys))]]...)
		}
		b.Replicates++
		interval, noRoot := identifiedInterval(sample)
		if interval == nil {
			b.Failed++
			if noRoot {
				b.NoRoot++
			}
			continue
		}
		lows = append(lows, interval.Low)
		highs = append(highs, interval.High)
	}
	if len(lows) < bootstrapReplicates/2 {
		b.Unsupported = UnsupportedFailedResamples
		return b
	}
	b.Lower, b.Upper = percentileInterval(lows), percentileInterval(highs)
	return b
}

// identifiedInterval is zeroBiasInterval, also reporting whether a missing
// interval is a missing root rather than a degenerate sample.
func identifiedInterval(obs []boundedObservation) (*Interval, bool) {
	if interval := zeroBiasInterval(obs); interval != nil {
		return interval, false
	}
	if len(obs) == 0 {
		return nil, false
	}
	low0, _ := boundedBiasAt(obs, 0)
	_, high1 := boundedBiasAt(obs, 1)
	return nil, low0 > 0 || high1 < 0
}

func percentileInterval(values []float64) *Interval {
	sort.Float64s(values)
	return &Interval{
		Low:  values[int(0.025*float64(len(values)-1))],
		High: values[int(0.975*float64(len(values)-1))],
	}
}
