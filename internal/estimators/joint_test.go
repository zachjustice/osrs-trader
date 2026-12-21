package estimators

import (
	"bytes"
	"encoding/gob"
	"math"
	"math/rand"
	"reflect"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// jointFixture is eight 5m buckets, buy 100 / sell 110, two-bucket windows
// on each leg and a 0.5 capture rate on both, so every path below is
// computed by hand:
//
//	i  bid  bidVol  ask  askVol   bid<=100 vol  ask>=110 vol
//	0  100  2       110  2        2             2
//	1   99  4       105  2        4             0
//	2  101  10      112  2        0             2
//	3  NaN  0       105  3        0             0
//	4  100  2       111  4        2             4
//	5  100  2       110  2        2             2
//	6  104  1       108  4        0             0
//	7  103  1       109  1        0             0
//
// The last bid and ask are both at 7, so paths start at 0..min(7-2, 7-4).
func jointFixture() series.MarketSeries {
	nan := math.NaN()
	return series.New(1_700_000_000, 300,
		[]float64{100, 99, 101, nan, 100, 100, 104, 103},
		[]float64{110, 105, 112, 105, 111, 110, 108, 109},
		[]float64{2, 4, 10, 0, 2, 2, 1, 1},
		[]float64{2, 2, 2, 3, 4, 2, 4, 1})
}

// uniform weights the paths equally, so the expectations below are plain
// means.
var jointWin = Window{H: 10.0 / 60, HalfLifeH: 0}

func TestJointPathsHandComputed(t *testing.T) {
	s := jointFixture()
	p := NewJointPaths(s, 100, 110, jointWin, jointWin, float64(s.End()), 0.5, 0.5)
	b := 1.0 / 12 // one bucket, hours

	// qty 2:
	//   path 0: buys 2 at bucket 1 (complete), sells 1 of 2 over 2..3, the
	//           rest held on a touched ask (partial sell).
	//   path 1: no bid touch in 2..3: no buy, so no sell offer at all.
	//   path 2: buys 1 of 2 by its deadline at 4 (partial buy), sells it at 5.
	//   path 3: buys 2 at bucket 5, the ask never reaches 110 in 6..7: the
	//           whole position is a stranded Holding.
	want := []JointOutcome{
		{Weight: 1, Bought: 2, Sold: 1, BuyH: b, SellH: 2 * b, SellTouched: true},
		{Weight: 1, Bought: 0, Sold: 0, BuyH: 2 * b, SellH: 0},
		{Weight: 1, Bought: 1, Sold: 1, BuyH: 2 * b, SellH: b, SellTouched: true},
		{Weight: 1, Bought: 2, Sold: 0, BuyH: 2 * b, SellH: 2 * b},
	}
	if got := p.Outcomes(2); !reflect.DeepEqual(got, want) {
		t.Errorf("Outcomes(2)\n got %+v\nwant %+v", got, want)
	}

	// qty 1 completes sooner on every path that buys, so its sell offer
	// opens on different history: path 3 now closes at 4 and sells at 5.
	want1 := []JointOutcome{
		{Weight: 1, Bought: 1, Sold: 1, BuyH: b, SellH: b, SellTouched: true},
		{Weight: 1, Bought: 0, Sold: 0, BuyH: 2 * b, SellH: 0},
		{Weight: 1, Bought: 1, Sold: 1, BuyH: 2 * b, SellH: b, SellTouched: true},
		{Weight: 1, Bought: 1, Sold: 1, BuyH: b, SellH: b, SellTouched: true},
	}
	if got := p.Outcomes(1); !reflect.DeepEqual(got, want1) {
		t.Errorf("Outcomes(1)\n got %+v\nwant %+v", got, want1)
	}

	// Four uniform paths spanning three buckets, against a four-bucket path
	// window: the overlap cap (0.25h / (1/3)h) binds below Kish's 4.
	wantSupport := JointSupport{Paths: 4, NEff: 0.75, SpanH: 0.25, BucketH: b, BuyWindowH: 2 * b, SellWindowH: 2 * b}
	got := p.Support()
	if got.Paths != wantSupport.Paths || math.Abs(got.NEff-wantSupport.NEff) > 1e-12 ||
		math.Abs(got.SpanH-wantSupport.SpanH) > 1e-12 || got.BucketH != b ||
		math.Abs(got.BuyWindowH-2*b) > 1e-12 || math.Abs(got.SellWindowH-2*b) > 1e-12 {
		t.Errorf("Support = %+v, want %+v", got, wantSupport)
	}
}

func TestJointPathsWithoutEvidence(t *testing.T) {
	s := jointFixture()
	p := NewJointPaths(s, 100, 110, jointWin, jointWin, float64(s.End()), 0.5, 0.5)
	if p.Outcomes(0) != nil {
		t.Error("an order of no units walked paths")
	}
	// Windows longer than the series leave no censor-safe path.
	long := NewWindow(1)
	if got := NewJointPaths(s, 100, 110, long, long, float64(s.End()), 0.5, 0.5); got.Outcomes(5) != nil || got.Support().Paths != 0 {
		t.Errorf("windows past the series produced paths: %+v", got.Support())
	}
	var none *JointPaths
	if none.Outcomes(1) != nil || none.Support() != (JointSupport{}) || none.Clone() != nil {
		t.Error("a nil path set reported evidence")
	}
}

func TestJointPathsCloneSharesNoMemory(t *testing.T) {
	s := jointFixture()
	p := NewJointPaths(s, 100, 110, jointWin, jointWin, float64(s.End()), 0.5, 0.5)
	c := p.Clone()
	if !reflect.DeepEqual(c, p) {
		t.Fatal("Clone changed the path set")
	}
	c.bidCum[1], c.weights[0], c.starts[0] = -1, -1, -1
	if !reflect.DeepEqual(p.Outcomes(2), NewJointPaths(s, 100, 110, jointWin, jointWin, float64(s.End()), 0.5, 0.5).Outcomes(2)) {
		t.Error("writing through the clone moved the original")
	}
}

// TestJointPathsGobRoundTrip: the experiment panel gob-encodes Quotes, so a
// path set must survive the trip and answer exactly as before it.
func TestJointPathsGobRoundTrip(t *testing.T) {
	s := jointFixture()
	type holder struct{ P, None *JointPaths }
	in := holder{P: NewJointPaths(s, 100, 110, jointWin, jointWin, float64(s.End()), 0.5, 0.5)}
	var b bytes.Buffer
	if err := gob.NewEncoder(&b).Encode(in); err != nil {
		t.Fatal(err)
	}
	var out holder
	if err := gob.NewDecoder(&b).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.None != nil || !reflect.DeepEqual(out.P.Outcomes(2), in.P.Outcomes(2)) || out.P.Support() != in.P.Support() {
		t.Errorf("round trip changed the path set: %+v", out)
	}
}

// TestJointPathsMatchSimulateLegs holds every path of a randomized series
// against the canonical legs: SimulateBuyLeg from the path's start, then
// SimulateSellLeg placed at that buy's close (its CompleteTS, else its
// deadline) on the buy's own fill ledger. Capture rates of a quarter and a
// half keep every product of an integer volume exact, so the closed form
// and the walk must agree unit for unit rather than to within one.
func TestJointPathsMatchSimulateLegs(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	const (
		buyH, sellH       = 1.0, 1.5
		buyRate, sellRate = 0.25, 0.5
		buyBuckets        = 12
	)
	var noBuy, partialSell, stranded, cleared int
	for range 20 {
		s := randomSeries(rng, 150)
		buy := int(95 + rng.Float64()*10)
		sell := buy + 2 + rng.Intn(4)
		p := NewJointPaths(s, buy, sell, NewWindow(buyH), NewWindow(sellH), float64(s.End()), buyRate, sellRate)
		if len(p.starts) == 0 {
			t.Fatal("no paths")
		}
		for _, qty := range []int{1, 7, 60, 400} {
			for j, got := range p.Outcomes(qty) {
				k := p.starts[j]
				placed := s.Start + int64(k)*s.BucketS
				bl := SimulateBuyLeg(s, buy, float64(placed), buyH, qty, buyRate, nil)
				closeTS := placed + buyBuckets*s.BucketS
				if bl.CompleteTS != nil {
					closeTS = *bl.CompleteTS
				}
				want := JointOutcome{Weight: got.Weight, Bought: bl.Bought, BuyH: float64(closeTS-placed) / 3600}
				if bl.Bought > 0 {
					sl := SimulateSellLeg(s, sell, float64(closeTS), sellH, bl.Fills, sellRate, nil)
					want.Sold, want.SellTouched, want.SellH = sl.Sold, sl.TouchTS != nil, sellH
					if sl.CompleteTS != nil {
						want.SellH = float64(*sl.CompleteTS-closeTS) / 3600
					}
				}
				if got.Bought != want.Bought || got.Sold != want.Sold || got.SellTouched != want.SellTouched ||
					math.Abs(got.BuyH-want.BuyH) > 1e-9 || math.Abs(got.SellH-want.SellH) > 1e-9 {
					t.Fatalf("qty %d path %d:\n got %+v\nwant %+v", qty, k, got, want)
				}
				switch {
				case got.Bought == 0:
					noBuy++
				case got.Sold == got.Bought:
					cleared++
				case got.Sold > 0:
					partialSell++
				default:
					stranded++
				}
			}
		}
	}
	if noBuy == 0 || partialSell == 0 || stranded == 0 || cleared == 0 {
		t.Errorf("the randomized paths miss a branch: no-buy %d, partial sell %d, stranded %d, cleared %d",
			noBuy, partialSell, stranded, cleared)
	}
}
