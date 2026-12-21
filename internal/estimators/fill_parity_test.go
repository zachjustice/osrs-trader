package estimators

import (
	"math"
	"math/rand"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// This file is the parity gate the package doc demands of anything that
// answers "did this order fill". FillCurve does not walk buckets on its
// own terms: it answers the same question SimulateFlip answers, in closed
// form, and this test holds the two together START BY START rather than
// comparing two aggregates and hoping a disagreement cancelled out inside
// them.

// randomSeries builds a synthetic raw 5m series with holes on both sides,
// so the touch predicate's "a bucket with no trade is not a touch" rule is
// exercised rather than assumed.
func randomSeries(rng *rand.Rand, n int) series.MarketSeries {
	bid := make([]float64, n)
	ask := make([]float64, n)
	bidVol := make([]float64, n)
	askVol := make([]float64, n)
	level := 100.0
	for i := 0; i < n; i++ {
		level += rng.NormFloat64() * 2
		switch {
		case rng.Float64() < 0.15: // no trade on either side
			bid[i], ask[i] = math.NaN(), math.NaN()
		case rng.Float64() < 0.15: // ask only
			bid[i] = math.NaN()
			ask[i] = level + 3
			askVol[i] = float64(rng.Intn(400) + 1)
		default:
			bid[i] = level
			ask[i] = level + 3
			bidVol[i] = float64(rng.Intn(400) + 1)
			askVol[i] = float64(rng.Intn(400) + 1)
		}
	}
	return series.New(1_700_000_000, 300, bid, ask, bidVol, askVol)
}

// naiveFill is SimulateFlip's accumulation, written out longhand for one
// start. It exists ONLY in this test: it is the brute-force reference the
// closed form is checked against, the same technique TestTouchWithin and
// TestRoundTrip use.
func naiveFill(s series.MarketSeries, k, w, qty int, level, rate float64) (bought int, fillOff int) {
	bid, bidVol := s.Bid(), s.BidVol()
	acc := 0.0
	fillOff = -1
	for d := 1; d <= w; d++ {
		i := k + d
		if i >= s.Len() {
			break
		}
		if bidVol[i] >= 1 && !math.IsNaN(bid[i]) && bid[i] <= level {
			acc += rate * bidVol[i]
			if fillOff == -1 && acc >= float64(qty) {
				fillOff = d
			}
		}
	}
	bought = int(acc)
	if bought > qty {
		bought = qty
	}
	return bought, fillOff
}

// TestFillCurveMatchesSimulateFlip is the pin. For every censor-safe start
// of a randomized series it compares three things against the canonical
// walker and its longhand twin: whether the price was touched at all, how
// many units the order acquired, and when it completed.
//
// The quantity is asserted to within ONE unit, deliberately and not as
// slack for a bug. SimulateFlip sums separately-rounded rate*volume
// products left to right; FillCurve multiplies one exact integer volume
// difference once. The two are the same quantity computed in two
// associativity orders, so they can straddle an integer boundary in the
// final floor and nowhere else. Asserting exact equality would be
// asserting something float64 arithmetic does not provide.
func TestFillCurveMatchesSimulateFlip(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	const (
		windowH = 2.0
		rate    = 0.15
	)
	for trial := 0; trial < 25; trial++ {
		s := randomSeries(rng, 120)
		level := 90.0 + rng.Float64()*30
		buy := int(level)
		for _, qty := range []int{1, 5, 50, 500, 5000} {
			curve, err := NewFillCurve(s, series.Bid, float64(buy), NewWindow(windowH), float64(s.End()), rate)
			if err != nil {
				t.Fatal(err)
			}
			g := curve.grid
			if g.empty {
				continue
			}
			w := g.w
			for j, hit := range g.hit {
				k := g.lo + j

				// 1. The touch itself, against SimulateFlip.
				o := SimulateFlip(s, buy, buy+1_000_000, float64(s.Start+int64(k)*s.BucketS),
					windowH, windowH, &qty, rate)
				if gotTouched := o.BuyTouchTS != nil; gotTouched != hit {
					t.Fatalf("trial %d qty %d start %d: touched = %v, SimulateFlip says %v",
						trial, qty, k, hit, gotTouched)
				}
				if !hit {
					continue
				}

				// 2. The quantity, against SimulateFlip and the longhand walk.
				wantBought, wantOff := naiveFill(s, k, w, qty, float64(buy), rate)
				if wantBought != o.Bought {
					t.Fatalf("trial %d qty %d start %d: longhand bought %d, SimulateFlip %d",
						trial, qty, k, wantBought, o.Bought)
				}
				gotBought, gotT, gotComplete := curve.atStart(k, float64(qty), float64(w)*g.bucketH)
				if math.Abs(gotBought-float64(wantBought)) > 1 {
					t.Fatalf("trial %d qty %d start %d: bought %v, want %d (tolerance 1 unit)",
						trial, qty, k, gotBought, wantBought)
				}
				if gotBought > float64(qty) {
					t.Fatalf("trial %d qty %d start %d: bought %v exceeds the order size",
						trial, qty, k, gotBought)
				}

				// 3. The completion time, against the longhand walk. The
				// same one-unit boundary can move the completion by one
				// bucket, so a disagreement is only a failure when the two
				// also disagree about the quantity by a full unit.
				wantComplete := wantOff != -1
				if gotComplete != wantComplete {
					if math.Abs(gotBought-float64(wantBought)) < 1 && gotBought >= float64(qty)-1 {
						continue // straddling the boundary; the quantity check above bounds it
					}
					t.Fatalf("trial %d qty %d start %d: complete = %v, want %v",
						trial, qty, k, gotComplete, wantComplete)
				}
				if wantComplete {
					wantT := float64(wantOff) * g.bucketH
					if math.Abs(gotT-wantT) > g.bucketH+1e-9 {
						t.Fatalf("trial %d qty %d start %d: fill time %v, want %v",
							trial, qty, k, gotT, wantT)
					}
				}
			}
		}
	}
}

// TestFillCurveDegradesToTouchStats pins the boundary case that keeps the
// new estimator continuous with the old one: an order small enough to
// clear in its first touching bucket completes exactly when the price is
// first touched, so FillH must be TouchStats' WaitH.
//
// Without this, phase 4 could quietly re-time every fast item while
// looking correct on the slow ones it was written for.
func TestFillCurveDegradesToTouchStats(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	for trial := 0; trial < 10; trial++ {
		s := randomSeries(rng, 120)
		buy := int(90 + rng.Float64()*30)
		// A capture rate of 1.0 with an order of one unit fills in any
		// bucket that trades at all, so the fill IS the touch.
		curve, err := NewFillCurve(s, series.Bid, float64(buy), NewWindow(2.0), float64(s.End()), 1.0)
		if err != nil {
			t.Fatal(err)
		}
		touch := curve.Touch()
		fill := curve.At(1)
		if touch.WaitH == nil {
			if fill.FillH != nil {
				t.Fatalf("trial %d: no touch wait but a fill time %v", trial, *fill.FillH)
			}
			continue
		}
		if fill.FillH == nil {
			t.Fatalf("trial %d: touch wait %v but no fill time", trial, *touch.WaitH)
		}
		if math.Abs(*fill.FillH-*touch.WaitH) > 1e-12 {
			t.Errorf("trial %d: fill time %v != touch wait %v", trial, *fill.FillH, *touch.WaitH)
		}
		if fill.EBought > 1 {
			t.Errorf("trial %d: bought %v units against an order of 1", trial, fill.EBought)
		}
	}
}

// TestFillCurveSaturates is the property phase 3 exists for: expected
// units bought is concave and flattens, so profit stops being linear in
// order size. Without saturation, gp/slot-hour climbs without bound in the
// order size and phase 5 has nothing to search for. (With it, the score
// rises and then goes flat rather than peaking, because the slot cost
// saturates as well — see evaluate.SizeSearchMinGain.)
func TestFillCurveSaturates(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	s := randomSeries(rng, 200)
	curve, err := NewFillCurve(s, series.Bid, 100, NewWindow(2.0), float64(s.End()), 0.15)
	if err != nil {
		t.Fatal(err)
	}
	qtys := []int{1, 10, 100, 1_000, 10_000, 100_000}
	// Concavity is checked on the MARGINAL rate — units gained per extra
	// unit ordered — because the grid is geometric and raw gains over
	// unequal steps are not comparable.
	prevQ, prev := 0, 0.0
	prevRate := math.Inf(1)
	for _, q := range qtys {
		got := curve.At(q).EBought
		if got > float64(q) {
			t.Fatalf("qty %d: bought %v exceeds the order", q, got)
		}
		if got < prev {
			t.Fatalf("qty %d: bought %v fell below the smaller order's %v", q, got, prev)
		}
		rate := (got - prev) / float64(q-prevQ)
		if rate > prevRate+1e-9 {
			t.Errorf("qty %d: marginal rate %v exceeded the previous step's %v — not concave",
				q, rate, prevRate)
		}
		prevQ, prev, prevRate = q, got, rate
	}
	// And the top of the curve is a real ceiling, not just a slow climb.
	if huge := curve.At(1_000_000).EBought; huge > 100_000 {
		t.Errorf("an order of a million units expects %v — the flow is not bounding it", huge)
	}
}

// TestLadderTracksTheCurve pins the discretization. FillLadder is what a
// Quote actually carries and scores from, so if it drifted away from the
// curve it summarises, every downstream number would be measuring
// something no estimator ever computed.
//
// The tolerance is on the FRACTION of the order size, not on absolute
// units: the ladder is a 33-point quantile summary, so its error scales
// with the spread of the capture distribution, and a 2% band is the
// resolution 33 equal-probability bands can offer.
func TestLadderTracksTheCurve(t *testing.T) {
	rng := rand.New(rand.NewSource(23))
	for trial := 0; trial < 15; trial++ {
		s := randomSeries(rng, 250)
		buy := int(90 + rng.Float64()*30)
		curve, err := NewFillCurve(s, series.Bid, float64(buy), NewWindow(2.0), float64(s.End()), 0.15)
		if err != nil {
			t.Fatal(err)
		}
		ladder := curve.Ladder()
		if curve.grid.empty {
			continue
		}
		for _, qty := range []int{1, 7, 60, 400, 3_000, 40_000} {
			want := curve.At(qty).EBought
			got := ladder.Bought(float64(qty))
			if math.Abs(got-want) > 0.02*float64(qty)+1 {
				t.Errorf("trial %d qty %d: ladder %v, curve %v", trial, qty, got, want)
			}
			if got > float64(qty)+1e-9 {
				t.Errorf("trial %d qty %d: ladder %v exceeds the order", trial, qty, got)
			}
		}
		// The ceiling is the ladder's own mean, and no order can beat it.
		cap := ladder.Capacity()
		if huge := ladder.Bought(1e12); math.Abs(huge-cap) > 1e-9 {
			t.Errorf("trial %d: unbounded order buys %v, capacity says %v", trial, huge, cap)
		}
	}
}

// TestLadderIsConcave pins the property the sizing search depends on. It
// is asserted on the ladder, not the curve, because the ladder is what the
// objective actually calls.
func TestLadderIsConcave(t *testing.T) {
	rng := rand.New(rand.NewSource(29))
	s := randomSeries(rng, 250)
	curve, err := NewFillCurve(s, series.Bid, 100, NewWindow(2.0), float64(s.End()), 0.15)
	if err != nil {
		t.Fatal(err)
	}
	l := curve.Ladder()
	prevQ, prev, prevRate := 0.0, 0.0, math.Inf(1)
	for q := 1.0; q < 1e6; q *= 1.7 {
		got := l.Bought(q)
		if got > q+1e-9 {
			t.Fatalf("qty %v: bought %v exceeds the order", q, got)
		}
		if got < prev-1e-9 {
			t.Fatalf("qty %v: bought %v fell below %v", q, got, prev)
		}
		rate := (got - prev) / (q - prevQ)
		if rate > prevRate+1e-9 {
			t.Errorf("qty %v: marginal rate %v exceeded %v — not concave", q, rate, prevRate)
		}
		prevQ, prev, prevRate = q, got, rate
	}
}

// TestEmptyLadderBuysNothing pins the conservative reading of "no
// evidence". A quote built where no start ever touched the price must
// score zero units, never fall back to the quantity that was asked for.
func TestEmptyLadderBuysNothing(t *testing.T) {
	var l FillLadder
	for _, q := range []float64{0, 1, 1_000, 1e9} {
		if got := l.Bought(q); got != 0 {
			t.Errorf("empty ladder at qty %v bought %v, want 0", q, got)
		}
	}
	if got := l.Capacity(); got != 0 {
		t.Errorf("empty ladder capacity %v, want 0", got)
	}
}
