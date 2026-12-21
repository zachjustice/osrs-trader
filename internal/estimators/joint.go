package estimators

import (
	"bytes"
	"encoding/gob"
	"math"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// JointPaths prices a buy-then-sell flip on PAIRED historical execution
// paths. Each path is one censor-safe historical start; its buy leg and its
// sell leg are walked on the same stretch of history, one after the other,
// so whatever the buy leg acquired and whenever it closed is what the sell
// leg starts from.
//
// FillCurve and SellFillCurve answer each leg over its own population and
// leave the caller to combine them: the buy leg's units and time are
// conditional on a buy touch, the sell leg's on a bid touch at the buy price
// (RoundTrip's conditioning), and a caller that multiplies the two is
// multiplying answers about different historical moments. Here one path
// carries both legs:
//
//   - The buy offer for qty units is placed at the start and walks
//     (start, start+buy window]. It closes when the order completes, or at
//     the deadline holding whatever it acquired.
//   - The sell offer is placed at that close for exactly the units bought
//     and walks (close, close+sell window]. It closes when the position is
//     sold, or at the deadline with the rest left over as a Holding.
//   - A path that bought nothing places no sell offer and so occupies a slot
//     for the buy leg alone.
//
// That is the zero-delay revisit policy a portfolio replay uses (a buy's
// close places its sell at once), and the walk is the canonical one stated
// in closed form over exact-integer volume prefix sums, as FillCurve's is.
// TestJointPathsMatchSimulateLegs holds it against SimulateBuyLeg and
// SimulateSellLeg path by path; it is not a second fill walker.
//
// The path population does not depend on the order size: a path needs a
// whole buy window and a whole sell window of history after its start
// whatever the order, so changing qty changes what happens on each path and
// never which paths exist.
type JointPaths struct {
	// bidCum/askCum are running totals of the volume that traded at or
	// through the buy and sell levels: bidCum[i+1]-bidCum[k+1] is the buy
	// side's touched volume over buckets k+1..i. Volumes are integers, so
	// every difference is exact.
	bidCum, askCum []float64
	// starts are the path start indices, ascending; ts their unix
	// timestamps and weights their recency weights.
	starts  []int
	ts      []float64
	weights []float64
	// wb/ws are the buy and sell windows in whole buckets.
	wb, ws  int
	bucketH float64
	// buyRate/sellRate are the shares of each side's touched volume the two
	// offers win, BuyQueueShare and SellQueueShare on live callers.
	buyRate, sellRate float64
}

// JointOutcome is one path's execution at one order size.
type JointOutcome struct {
	// Weight is the path's recency weight.
	Weight float64
	// Bought is the units the buy offer acquired; Sold the units the sell
	// offer cleared of them. Bought-Sold is the Holding the path ends with.
	Bought, Sold int
	// BuyH is the hours the buy offer occupied its slot: until the order
	// completed, else the whole buy window. SellH is the same for the sell
	// offer, and is zero when nothing was bought, because then no sell offer
	// was ever placed.
	BuyH, SellH float64
	// SellTouched reports whether the ask traded at the sell price at all
	// inside the sell offer's window. A Holding on a touched path failed on
	// depth; on an untouched one, on price.
	SellTouched bool
}

// JointSupport is the evidence the path set rests on, independent of the
// order size.
type JointSupport struct {
	// Paths is the number of censor-safe paths.
	Paths int
	// NEff is their overlap-capped effective sample size, the same cap the
	// touch probabilities use with the whole path (buy window plus sell
	// window) as the overlap window: paths that share most of their history
	// are not independent evidence about the flip.
	NEff float64
	// SpanH is the hours between the first and last path start.
	SpanH float64
	// BucketH is the series' bucket in hours; BuyWindowH and SellWindowH are
	// the windows actually walked, in whole buckets of it.
	BucketH, BuyWindowH, SellWindowH float64
}

// NewJointPaths builds the path set for one (buy, sell) plan on s, which
// must be a RAW series on the paths' own grid. Recency weights use the sum
// of the two legs' half-lives, so the shipped coupling (half-life equals
// window on each leg) weights a path by its own length. An unusable input
// yields an empty set, which answers every order size with no paths.
func NewJointPaths(s series.MarketSeries, buy, sell int, buyWin, sellWin Window, now, buyRate, sellRate float64) *JointPaths {
	p := &JointPaths{
		wb:      windowBuckets(buyWin.H, s.BucketS),
		ws:      windowBuckets(sellWin.H, s.BucketS),
		bucketH: float64(s.BucketS) / 3600.0,
		buyRate: buyRate, sellRate: sellRate,
	}
	n := s.Len()
	if n == 0 {
		return p
	}
	bid, bidVol := maskUntraded(s.Bid(), s.BidVol())
	ask, askVol := maskUntraded(s.Ask(), s.AskVol())
	firstBid, lastBid := observedSpan(bid)
	_, lastAsk := observedSpan(ask)
	if firstBid < 0 || lastAsk < 0 {
		return p
	}
	// The buy leg keeps startGrid's bound (the bid side's own span), and the
	// sell leg needs ask history through the latest moment it can close: a
	// buy that runs to its deadline followed by a whole sell window.
	hi := min(lastBid-p.wb, lastAsk-p.wb-p.ws)
	if hi < firstBid {
		return p
	}

	p.bidCum = make([]float64, n+1)
	p.askCum = make([]float64, n+1)
	for i := range n {
		b, a := 0.0, 0.0
		if bid[i] <= float64(buy) { // NaN compares false: no trade, no touch
			b = bidVol[i]
		}
		if ask[i] >= float64(sell) {
			a = askVol[i]
		}
		p.bidCum[i+1] = p.bidCum[i] + b
		p.askCum[i+1] = p.askCum[i] + a
	}
	for k := firstBid; k <= hi; k++ {
		p.starts = append(p.starts, k)
		p.ts = append(p.ts, float64(s.Start+int64(k)*s.BucketS))
	}
	p.weights = decay(p.ts, now, buyWin.HalfLifeH+sellWin.HalfLifeH)
	return p
}

func observedSpan(prices []float64) (first, last int) {
	first, last = -1, -1
	for i, v := range prices {
		if !math.IsNaN(v) {
			if first == -1 {
				first = i
			}
			last = i
		}
	}
	return first, last
}

// Support reports the path set's evidence.
func (p *JointPaths) Support() JointSupport {
	if p == nil {
		return JointSupport{}
	}
	pathH := float64(p.wb+p.ws) * p.bucketH
	out := JointSupport{
		Paths:   len(p.starts),
		BucketH: p.bucketH, BuyWindowH: float64(p.wb) * p.bucketH, SellWindowH: float64(p.ws) * p.bucketH,
	}
	if len(p.starts) > 0 {
		out.SpanH = spanHoursOf(p.ts)
		out.NEff = overlapCapped(p.weights, out.SpanH, pathH)
	}
	return out
}

// Outcomes walks every path for an order of qty units, in start order. An
// order of no units has no paths to walk.
func (p *JointPaths) Outcomes(qty int) []JointOutcome {
	if p == nil || qty <= 0 || len(p.starts) == 0 {
		return nil
	}
	out := make([]JointOutcome, len(p.starts))
	for j, k := range p.starts {
		out[j] = p.atPath(k, qty)
		out[j].Weight = p.weights[j]
	}
	return out
}

// atPath is one path's kernel. Separated so the parity test can hold it
// against the canonical legs path by path.
func (p *JointPaths) atPath(k, qty int) JointOutcome {
	need := float64(qty)
	base := p.bidCum[k+1]
	bought := math.Floor(p.buyRate * (p.bidCum[k+p.wb+1] - base))
	if bought > need {
		bought = need
	}
	// The buy closes at the first bucket whose accumulated capture reaches
	// the order, or at its deadline.
	closeIdx, buyH := k+p.wb, float64(p.wb)*p.bucketH
	if off := sort.Search(p.wb, func(d int) bool {
		return p.buyRate*(p.bidCum[k+d+2]-base) >= need
	}); off < p.wb {
		closeIdx, buyH = k+off+1, float64(off+1)*p.bucketH
	}
	out := JointOutcome{Bought: int(bought), BuyH: buyH}
	if out.Bought == 0 {
		return out
	}

	sbase := p.askCum[closeIdx+1]
	touched := p.askCum[closeIdx+p.ws+1] - sbase
	sold := math.Floor(p.sellRate * touched)
	if sold > bought {
		sold = bought
	}
	out.Sold, out.SellTouched, out.SellH = int(sold), touched > 0, float64(p.ws)*p.bucketH
	if off := sort.Search(p.ws, func(d int) bool {
		return p.sellRate*(p.askCum[closeIdx+d+2]-sbase) >= bought
	}); off < p.ws {
		out.SellH = float64(off+1) * p.bucketH
	}
	return out
}

// Clone returns a copy of p that shares no memory with it. A nil set stays
// nil.
func (p *JointPaths) Clone() *JointPaths {
	if p == nil {
		return nil
	}
	c := *p
	c.bidCum = cloneFloats(p.bidCum)
	c.askCum = cloneFloats(p.askCum)
	c.ts = cloneFloats(p.ts)
	c.weights = cloneFloats(p.weights)
	if p.starts != nil {
		c.starts = append([]int(nil), p.starts...)
	}
	return &c
}

// jointPathsWire is JointPaths' gob form. The experiment panel gob-encodes
// whole Quotes, and gob refuses a type with no exported fields even when
// the pointer to it is nil, so the set states its own encoding rather than
// exporting state no caller should write.
type jointPathsWire struct {
	BidCum, AskCum             []float64
	Starts                     []int
	Ts, Weights                []float64
	Wb, Ws                     int
	BucketH, BuyRate, SellRate float64
}

// GobEncode implements gob.GobEncoder.
func (p *JointPaths) GobEncode() ([]byte, error) {
	var b bytes.Buffer
	err := gob.NewEncoder(&b).Encode(jointPathsWire{
		BidCum: p.bidCum, AskCum: p.askCum, Starts: p.starts, Ts: p.ts, Weights: p.weights,
		Wb: p.wb, Ws: p.ws, BucketH: p.bucketH, BuyRate: p.buyRate, SellRate: p.sellRate,
	})
	return b.Bytes(), err
}

// GobDecode implements gob.GobDecoder.
func (p *JointPaths) GobDecode(data []byte) error {
	var w jointPathsWire
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&w); err != nil {
		return err
	}
	*p = JointPaths{
		bidCum: w.BidCum, askCum: w.AskCum, starts: w.Starts, ts: w.Ts, weights: w.Weights,
		wb: w.Wb, ws: w.Ws, bucketH: w.BucketH, buyRate: w.BuyRate, sellRate: w.SellRate,
	}
	return nil
}

func cloneFloats(v []float64) []float64 {
	if v == nil {
		return nil
	}
	return append([]float64(nil), v...)
}
