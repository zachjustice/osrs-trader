// Package series ports flip/series.py: a dense, regular-grid representation
// of one Grand Exchange item's price history, plus Hampel outlier cleaning.
//
// The Python module's predecessor carried *sparse* per-side arrays (only
// buckets that actually traded), and every windowed estimator re-derived a
// regular grid from the observed min/max timestamp on the fly. This package
// reifies that grid once: a MarketSeries is a dense slice where index i is
// the bucket at start + i*bucketS, and NaN marks a bucket with no trades.
// Censor safety then becomes plain index arithmetic on the dense grid, and
// the rolling-window estimators built on top of this package can walk a
// slice directly instead of re-deriving bucket boundaries per call.
//
// The grid is per item, bounded by that item's own first/last observed
// timestamp — never the global collection span. Most items are sparse; a
// global grid would change which start points are censor-safe and therefore
// change the resulting estimates. Keep grids per item when composing series
// from multiple items.
//
// NaN is load-bearing throughout this package: it means "no trade in this
// bucket", not "value unknown, fill it in". Every exported function that
// touches price data must preserve NaN buckets rather than interpolate or
// drop them, because downstream estimators rely on NaN to identify which
// buckets to exclude from a window.
//
// Immutability: MarketSeries keeps its backing slices unexported. The
// Python version enforces "the raw series is never mutated" by marking the
// underlying numpy arrays read-only; Go slices have no such flag, so this
// package upholds the same invariant a different way — New and the
// From* constructors copy their input slices on the way in, and every
// accessor (Bid, Ask, BidVol, AskVol, Ts, Mid) copies its result on the way
// out. A caller can freely mutate what an accessor returns without
// affecting the MarketSeries or any other slice derived from it. This costs
// an allocation per accessor call; callers doing tight per-bucket loops
// should call the accessor once and reuse the returned slice rather than
// calling it inside the loop.
package series

import (
	"fmt"
	"math"
	"sort"
)

// Side is which side of the order book: Bid is the low side you buy into,
// Ask is the high side you sell into. Unlike a bare string, only the two
// declared values are valid — Coverage rejects anything else instead of
// silently treating it as Bid.
type Side string

const (
	Bid Side = "bid"
	Ask Side = "ask"
)

func (s Side) valid() bool {
	return s == Bid || s == Ask
}

// Hampel cleaning constants. These were operator knobs on an earlier
// version of the tool's Config; per the project's "Config surface" rule
// they are fixed code constants here, not YAML-tunable, and their values
// must match the Python reference exactly so cleaned output agrees.
const (
	// HampelWindow is the window size, in buckets, for the rolling Hampel
	// filter (12 buckets ~= 1h of 5m data).
	HampelWindow = 12
	// HampelK is the outlier threshold in scaled-MAD units.
	HampelK = 3.0
	// MADScale is the normal-consistency scaling constant for MAD-based
	// outlier detection (1.4826, the standard factor that makes MAD a
	// consistent estimator of the standard deviation for normal data).
	// Exported because estimators built on this package need the same
	// single-source constant the Python's estimators.py imports from
	// series.py.
	MADScale = 1.4826
)

// Row is one bucket of wiki-API timeseries data, keyed by Timestamp (unix
// seconds, bucket-aligned). It is the shape shared by the OSRS Wiki API's
// timeseries response and by the local market-cache rows read back out of
// storage — both From* constructors below accept it. A nil price pointer
// means the API reported no trade on that side for the bucket (the API
// sends a JSON null); a nil volume pointer is treated as zero.
type Row struct {
	Timestamp       int64
	AvgLowPrice     *float64
	AvgHighPrice    *float64
	LowPriceVolume  *float64
	HighPriceVolume *float64
}

// MarketSeries is a dense regular grid for one item. A NaN price means no
// trade in that bucket.
//
// Start is the unix timestamp of bucket 0. BucketS is the grid spacing in
// seconds (300 for 5-minute data, 3600 for hourly) — the series carries its
// own granularity rather than requiring the caller to track it separately.
// Bid is the cleaned-or-raw average low price (what you buy into) per
// bucket, NaN where nothing traded. Ask is the average high price (what you
// sell into). BidVol/AskVol are the per-bucket traded volume on each side,
// 0 where nothing traded.
//
// The four slices are unexported; see the package doc comment for how
// immutability is upheld without Go's lack of a read-only slice type.
type MarketSeries struct {
	Start   int64
	BucketS int64

	bid    []float64
	ask    []float64
	bidVol []float64
	askVol []float64
}

func copyF64(a []float64) []float64 {
	out := make([]float64, len(a))
	copy(out, a)
	return out
}

// New builds a MarketSeries from caller-owned slices, copying them so the
// MarketSeries is independent of what the caller does with its slices
// afterward. All four slices must have equal length or New panics — this
// mirrors the Python dataclass, which never receives mismatched arrays from
// any constructor in this package.
func New(start, bucketS int64, bid, ask, bidVol, askVol []float64) MarketSeries {
	n := len(bid)
	if len(ask) != n || len(bidVol) != n || len(askVol) != n {
		panic("series.New: bid/ask/bidVol/askVol must have equal length")
	}
	return MarketSeries{
		Start:   start,
		BucketS: bucketS,
		bid:     copyF64(bid),
		ask:     copyF64(ask),
		bidVol:  copyF64(bidVol),
		askVol:  copyF64(askVol),
	}
}

func emptySeries(start, bucketS int64) MarketSeries {
	return MarketSeries{Start: start, BucketS: bucketS,
		bid: []float64{}, ask: []float64{}, bidVol: []float64{}, askVol: []float64{}}
}

// -- construction -------------------------------------------------------

// applyRows fills the dense bid/ask/bidVol/askVol slices from Row data,
// given the grid's start and bucket size. Shared by FromAPI and FromDB —
// both build the grid identically once start/end/n are known; they differ
// only in how start/end are derived.
func applyRows(rows []Row, start, bucketS int64, n int64) (bid, ask, bidVol, askVol []float64) {
	bid = make([]float64, n)
	ask = make([]float64, n)
	bidVol = make([]float64, n)
	askVol = make([]float64, n)
	for i := range bid {
		bid[i] = math.NaN()
		ask[i] = math.NaN()
	}
	for _, r := range rows {
		i := floorDivInt64(r.Timestamp-start, bucketS)
		if i < 0 || i >= n {
			continue
		}
		if r.AvgLowPrice != nil {
			bid[i] = *r.AvgLowPrice
			if r.LowPriceVolume != nil {
				bidVol[i] = *r.LowPriceVolume
			}
		}
		if r.AvgHighPrice != nil {
			ask[i] = *r.AvgHighPrice
			if r.HighPriceVolume != nil {
				askVol[i] = *r.HighPriceVolume
			}
		}
	}
	return
}

// FromAPI builds a dense grid from wiki-API timeseries rows. The ONLY place
// avgHighPrice/avgLowPrice is spelled for series data is the caller that
// decodes the API response into Row. The grid runs from the first to the
// last row's timestamp (rows are sorted by Timestamp first, so input order
// does not matter); interior gaps become NaN buckets. A row whose price is
// nil (the API sends null on a side with no trades) leaves that side NaN
// with 0 volume.
func FromAPI(rows []Row, bucketS int64) MarketSeries {
	if len(rows) == 0 {
		return emptySeries(0, bucketS)
	}
	sorted := make([]Row, len(rows))
	copy(sorted, rows)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Timestamp < sorted[j].Timestamp })

	start := sorted[0].Timestamp
	end := sorted[len(sorted)-1].Timestamp
	n := floorDivInt64(end-start, bucketS) + 1
	bid, ask, bidVol, askVol := applyRows(sorted, start, bucketS, n)
	return MarketSeries{Start: start, BucketS: bucketS, bid: bid, ask: ask, bidVol: bidVol, askVol: askVol}
}

// FromDB builds a dense grid from market-cache rows (the local SQLite
// store), bounded by an explicit [start, end] in unix seconds rather than
// derived from the rows themselves. Callers pass the item's own first/last
// observed timestamp — the grid is per item, never the global collection
// span (see the package doc comment). start/end are floored onto the
// bucket grid before use. If the floored end precedes the floored start,
// FromDB returns an empty series anchored at the floored start.
func FromDB(rows []Row, start, end, bucketS int64) MarketSeries {
	start = start - floorMod(start, bucketS)
	end = end - floorMod(end, bucketS)
	if end < start {
		return emptySeries(start, bucketS)
	}
	n := floorDivInt64(end-start, bucketS) + 1
	bid, ask, bidVol, askVol := applyRows(rows, start, bucketS, n)
	return MarketSeries{Start: start, BucketS: bucketS, bid: bid, ask: ask, bidVol: bidVol, askVol: askVol}
}

// -- shape / indexing -----------------------------------------------------

// Len returns the number of buckets in the grid.
func (s MarketSeries) Len() int { return len(s.bid) }

// End is the unix timestamp of the last bucket (equals Start for a
// length-1 series). Meaningless for an empty series — callers must check
// Len() first, same as the Python.
func (s MarketSeries) End() int64 {
	return s.Start + int64(s.Len()-1)*s.BucketS
}

// IndexOf returns the grid index of the bucket containing ts, floored onto
// the grid. Values below Start clamp to 0; values above the end clamp to
// the last index. Returns 0 for an empty series.
func (s MarketSeries) IndexOf(ts float64) int {
	if s.Len() == 0 {
		return 0
	}
	i := int(math.Floor((ts - float64(s.Start)) / float64(s.BucketS)))
	if i < 0 {
		return 0
	}
	if i > s.Len()-1 {
		return s.Len() - 1
	}
	return i
}

// Ts returns the timestamp of every bucket on the dense grid.
func (s MarketSeries) Ts() []int64 {
	out := make([]int64, s.Len())
	for i := range out {
		out[i] = s.Start + int64(i)*s.BucketS
	}
	return out
}

// Bid returns a copy of the per-bucket bid (buy-into) price array.
func (s MarketSeries) Bid() []float64 { return copyF64(s.bid) }

// Ask returns a copy of the per-bucket ask (sell-into) price array.
func (s MarketSeries) Ask() []float64 { return copyF64(s.ask) }

// BidVol returns a copy of the per-bucket bid-side volume array.
func (s MarketSeries) BidVol() []float64 { return copyF64(s.bidVol) }

// AskVol returns a copy of the per-bucket ask-side volume array.
func (s MarketSeries) AskVol() []float64 { return copyF64(s.askVol) }

// -- derived views ----------------------------------------------------------

// Mid returns the per-bucket mid price where BOTH sides traded; NaN
// otherwise. This matches the reference implementation's cleaned-mid
// semantics: the mid exists only in buckets where the (cleaned) bid and ask
// both have a price.
func (s MarketSeries) Mid() []float64 {
	out := make([]float64, s.Len())
	for i := range out {
		out[i] = (s.bid[i] + s.ask[i]) / 2.0
	}
	return out
}

// Coverage returns the fraction of the grid's buckets that have a non-NaN
// price on side. Returns an error if side is neither Bid nor Ask — an
// unrecognized side is rejected, not defaulted to Bid.
func (s MarketSeries) Coverage(side Side) (float64, error) {
	var arr []float64
	switch side {
	case Bid:
		arr = s.bid
	case Ask:
		arr = s.ask
	default:
		return 0, fmt.Errorf("series: unknown side: %q", side)
	}
	if len(arr) == 0 {
		return 0.0, nil
	}
	n := 0
	for _, v := range arr {
		if !math.IsNaN(v) {
			n++
		}
	}
	return float64(n) / float64(len(arr)), nil
}

// RecencyWeights returns an exponential recency weight per bucket, 1.0 at
// now and halving every halfLifeH hours further back. halfLifeH <= 0
// returns uniform weights of 1.0 (matches the reference's decay_weights
// semantics, evaluated on the dense grid).
func (s MarketSeries) RecencyWeights(halfLifeH, now float64) []float64 {
	n := s.Len()
	out := make([]float64, n)
	if halfLifeH <= 0 {
		for i := range out {
			out[i] = 1.0
		}
		return out
	}
	for i := 0; i < n; i++ {
		ageH := (now - float64(s.Start+int64(i)*s.BucketS)) / 3600.0
		if ageH < 0 {
			ageH = 0
		}
		out[i] = math.Pow(0.5, ageH/halfLifeH)
	}
	return out
}

// -- transforms ---------------------------------------------------------

// Slice returns the sub-series covering buckets whose timestamp is in
// [t0, t1] (inclusive), preserving the grid origin of the retained
// buckets. If the range does not overlap the series (or the series is
// empty), Slice returns an empty series anchored at t0 (matching the
// reference's behaviour of returning `self` unchanged when len==0 — here
// that degenerates to an empty series since Go has no shared-identity
// early return to preserve).
func (s MarketSeries) Slice(t0, t1 int64) MarketSeries {
	if s.Len() == 0 {
		return s
	}
	i0 := int(math.Ceil(float64(t0-s.Start) / float64(s.BucketS)))
	if i0 < 0 {
		i0 = 0
	}
	i1 := floorDivInt64(t1-s.Start, s.BucketS)
	if i1 > int64(s.Len()-1) {
		i1 = int64(s.Len() - 1)
	}
	if i1 < int64(i0) {
		return emptySeries(t0, s.BucketS)
	}
	newStart := s.Start + int64(i0)*s.BucketS
	return MarketSeries{
		Start:   newStart,
		BucketS: s.BucketS,
		bid:     copyF64(s.bid[i0 : i1+1]),
		ask:     copyF64(s.ask[i0 : i1+1]),
		bidVol:  copyF64(s.bidVol[i0 : i1+1]),
		askVol:  copyF64(s.askVol[i0 : i1+1]),
	}
}

// Clean returns a copy of the series with Hampel outliers replaced by NaN,
// per side. For ESTIMATION only: the raw series (used for fill scoring) is
// never mutated by Clean, and Clean itself returns a new MarketSeries
// rather than modifying the receiver.
//
// A rejected bucket is set to NaN with 0 volume on the affected side, so it
// drops out of level/OU/drift estimation exactly as the reference
// implementation's cleaned arrays drop it.
func (s MarketSeries) Clean() MarketSeries {
	if s.Len() == 0 {
		return s
	}
	bmask := hampelSide(s.bid, HampelWindow, HampelK)
	amask := hampelSide(s.ask, HampelWindow, HampelK)
	bid := make([]float64, s.Len())
	ask := make([]float64, s.Len())
	bidVol := make([]float64, s.Len())
	askVol := make([]float64, s.Len())
	for i := 0; i < s.Len(); i++ {
		if bmask[i] {
			bid[i] = s.bid[i]
			bidVol[i] = s.bidVol[i]
		} else {
			bid[i] = math.NaN()
			bidVol[i] = 0.0
		}
		if amask[i] {
			ask[i] = s.ask[i]
			askVol[i] = s.askVol[i]
		} else {
			ask[i] = math.NaN()
			askVol[i] = 0.0
		}
	}
	return MarketSeries{Start: s.Start, BucketS: s.BucketS, bid: bid, ask: ask, bidVol: bidVol, askVol: askVol}
}

// To1h returns a VWAP rollup of the series to a dense 1-hour grid. It does
// NO cleaning — compose Series.To1h().Clean() where cleaned hourly data is
// wanted.
//
// Each hourly bucket's price is the volume-weighted average of the 5m
// buckets that fall inside it. An hour with priced buckets but zero total
// volume on a side falls back to a plain mean of the priced buckets
// (VWAPHour's "mean" fallback) rather than being left NaN. Volume is
// summed. An hour with no priced buckets on a side is left NaN/0. The grid
// runs from the hour containing Start to the hour containing the last
// bucket.
//
// If the series is already hourly (BucketS == 3600), To1h returns it
// unchanged.
func (s MarketSeries) To1h() MarketSeries {
	if s.Len() == 0 {
		return emptySeries(s.Start, 3600)
	}
	if s.BucketS == 3600 {
		return s
	}
	hourStart := s.Start - floorMod(s.Start, 3600)
	ts := s.Ts()
	hourIdx := make([]int64, len(ts))
	maxHour := int64(0)
	for i, t := range ts {
		h := floorDivInt64(t-hourStart, 3600)
		hourIdx[i] = h
		if h > maxHour {
			maxHour = h
		}
	}
	nHours := int(maxHour) + 1

	rollup := func(price, vol []float64) (outPrice, outVol []float64) {
		outPrice = make([]float64, nHours)
		outVol = make([]float64, nHours)
		for i := range outPrice {
			outPrice[i] = math.NaN()
		}
		for h := 0; h < nHours; h++ {
			var prices, vols []float64
			for i, p := range price {
				if int(hourIdx[i]) == h && !math.IsNaN(p) {
					prices = append(prices, p)
					vols = append(vols, vol[i])
				}
			}
			if len(prices) == 0 {
				continue
			}
			px, ok, v := VWAPHour(prices, vols, true)
			outVol[h] = v
			if ok {
				outPrice[h] = px
			}
		}
		return
	}

	bid, bidVol := rollup(s.bid, s.bidVol)
	ask, askVol := rollup(s.ask, s.askVol)
	return MarketSeries{Start: hourStart, BucketS: 3600, bid: bid, ask: ask, bidVol: bidVol, askVol: askVol}
}

// VWAPHour computes the volume-weighted average price of one bucket group
// (e.g. one hour), plus its summed volume. Shared by MarketSeries.To1h and
// (in the reference implementation) the backtest's own hourly aggregation,
// so the rollup arithmetic lives in one place.
//
// prices/vols are the group's priced buckets (aligned, equal length; NaN
// prices must already be filtered out by the caller). When the group's
// total volume is 0, fallbackMean selects the behaviour:
//   - true: fall back to the plain mean of prices (hasPrice is true as long
//     as len(prices) > 0). This is what To1h uses: a priced-but-volume-less
//     hour still gets a price.
//   - false: return hasPrice = false (the caller should treat the hour as
//     having no price). This is what a backtest aggregator that wants to
//     drop zero-volume hours should pass.
//
// When total volume > 0, both policies agree — zero-volume buckets
// contribute nothing to a VWAP either way.
func VWAPHour(prices, vols []float64, fallbackMean bool) (price float64, hasPrice bool, vol float64) {
	var total float64
	for _, v := range vols {
		total += v
	}
	if total > 0.0 {
		var num float64
		for i, p := range prices {
			num += p * vols[i]
		}
		return num / total, true, total
	}
	if fallbackMean && len(prices) > 0 {
		var sum float64
		for _, p := range prices {
			sum += p
		}
		return sum / float64(len(prices)), true, 0.0
	}
	return 0, false, 0.0
}

// -- Hampel filter --------------------------------------------------------

// hampelSide computes the boolean survival mask over the dense array,
// NaN-aware: this is a rolling median/MAD outlier filter applied to the
// observed (non-NaN) subsequence only. NaN buckets carry no price and never
// participate in a window's median; a NaN bucket's mask entry is left true
// by construction (it was never a trade, so nothing to reject — callers
// combine this mask with math.IsNaN when deciding what to keep).
func hampelSide(values []float64, window int, k float64) []bool {
	mask := make([]bool, len(values))
	for i := range mask {
		mask[i] = true
	}
	obs := make([]int, 0, len(values))
	for i, v := range values {
		if !math.IsNaN(v) {
			obs = append(obs, i)
		}
	}
	if len(obs) == 0 {
		return mask
	}
	seq := make([]float64, len(obs))
	for j, idx := range obs {
		seq[j] = values[idx]
	}
	half := window / 2
	if half < 1 {
		half = 1
	}
	n := len(seq)
	for j := 0; j < n; j++ {
		lo := j - half
		if lo < 0 {
			lo = 0
		}
		hi := j + half + 1
		if hi > n {
			hi = n
		}
		win := seq[lo:hi]
		med := median(win)
		absDev := make([]float64, len(win))
		for i, v := range win {
			absDev[i] = math.Abs(v - med)
		}
		mad := median(absDev)
		var keep bool
		if mad == 0 {
			keep = seq[j] == med
		} else {
			keep = math.Abs(seq[j]-med) <= k*MADScale*mad
		}
		mask[obs[j]] = keep
	}
	return mask
}

// median returns the median of vals without mutating the input, matching
// numpy.median: for an even-length input it averages the two middle
// elements after sorting.
func median(vals []float64) float64 {
	n := len(vals)
	if n == 0 {
		return math.NaN()
	}
	sorted := make([]float64, n)
	copy(sorted, vals)
	sort.Float64s(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2.0
}

// -- integer floor helpers -------------------------------------------------
//
// Python's // and % floor toward negative infinity; Go's / and % truncate
// toward zero. All timestamps in this package are non-negative in practice,
// where the two agree, but these helpers make the port correct regardless,
// per the migration plan's warning about integer-division divergence.

func floorDivInt64(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

func floorMod(a, b int64) int64 {
	m := a % b
	if m != 0 && ((a < 0) != (b < 0)) {
		m += b
	}
	return m
}
