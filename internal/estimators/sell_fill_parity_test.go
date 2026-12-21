package estimators

import (
	"math"
	"math/rand"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// This file is the sell leg's half of the parity gate fill_parity_test.go
// holds the buy leg to. SellFillCurve does not walk buckets on its own
// terms: it answers, in closed form, the question SimulateFlip answers when
// it accumulates the sell side, and these tests hold the two together START
// BY START.
//
// It also pins the thing that makes the sell leg's four answers — p_sell,
// hold_h, E[sold], t_sell — answers about ONE set of historical moments:
// TestSellFillCurveSharesRoundTripConditioning.

// naiveSell is SimulateFlip's sell-side accumulation, written out longhand
// for one conditioning start. Test-only, the brute-force reference.
func naiveSell(s series.MarketSeries, k, w, units int, level, rate float64) (sold int, fillOff int) {
	ask, askVol := s.Ask(), s.AskVol()
	acc := 0.0
	fillOff = -1
	for d := 1; d <= w; d++ {
		i := k + d
		if i >= s.Len() {
			break
		}
		if askVol[i] >= 1 && !math.IsNaN(ask[i]) && ask[i] >= level {
			acc += rate * askVol[i]
			if fillOff == -1 && acc >= float64(units) {
				fillOff = d
			}
		}
	}
	sold = int(acc)
	if sold > units {
		sold = units
	}
	return sold, fillOff
}

// TestSellFillCurveMatchesSimulateFlip is the pin. For every conditioning
// start of a randomized series it compares whether the sell price was
// touched, how many units the position shed, and when it cleared.
//
// The quantity is asserted to within ONE unit for the reason
// TestFillCurveMatchesSimulateFlip documents: a left-to-right sum of
// separately-rounded products and a single rounded product of an exact sum
// are the same quantity in two associativity orders, and can straddle an
// integer boundary in the final floor.
func TestSellFillCurveMatchesSimulateFlip(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	const (
		windowH = 2.0
		rate    = 0.15
	)
	checked := 0
	for trial := 0; trial < 25; trial++ {
		s := randomSeries(rng, 120)
		level := 90.0 + rng.Float64()*30
		sell := int(level) + 3
		// A buy price above every bid makes EVERY censor-safe bucket a
		// conditioning start, so the sweep covers the whole series rather
		// than whichever subset a particular buy level happens to admit.
		buy := 1_000_000
		for _, units := range []int{1, 5, 50, 500, 5000} {
			c := NewSellFillCurve(s, buy, sell, NewWindow(windowH), float64(s.End()), rate)
			if c.cond.empty {
				continue
			}
			w := c.cond.w
			for _, k := range c.cond.idx {
				wantSold, wantOff := naiveSell(s, k, w, units, float64(sell), rate)
				gotHit := c.hit(k)
				if wantHit := wantSold > 0 || wantOff >= 0 || askTouched(s, k, w, float64(sell)); gotHit != wantHit {
					t.Fatalf("trial %d start %d: hit got %v want %v", trial, k, gotHit, wantHit)
				}
				if !gotHit {
					continue
				}
				checked++

				gotSold, gotT, gotComplete := c.atStart(k, float64(units), float64(w)*c.cond.bucketH)
				if d := math.Abs(gotSold - float64(wantSold)); d > 1 {
					t.Fatalf("trial %d start %d units %d: sold got %.0f want %d",
						trial, k, units, gotSold, wantSold)
				}
				if (wantOff >= 0) != gotComplete {
					t.Fatalf("trial %d start %d units %d: complete got %v want %v",
						trial, k, units, gotComplete, wantOff >= 0)
				}
				if gotComplete {
					if want := float64(wantOff) * c.cond.bucketH; math.Abs(gotT-want) > 1e-9 {
						t.Fatalf("trial %d start %d units %d: t got %.4f want %.4f",
							trial, k, units, gotT, want)
					}
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no conditioning start was ever exercised")
	}
	t.Logf("compared %d (start, size) pairs against SimulateFlip", checked)
}

// askTouched is the longhand of the sell-touch event: any bucket in
// k+1..k+w with an ask trade at or above level.
func askTouched(s series.MarketSeries, k, w int, level float64) bool {
	ask, askVol := s.Ask(), s.AskVol()
	for d := 1; d <= w; d++ {
		i := k + d
		if i < s.Len() && askVol[i] >= 1 && !math.IsNaN(ask[i]) && ask[i] >= level {
			return true
		}
	}
	return false
}

// TestSellFillCurveSharesRoundTripConditioning is the "one population"
// guarantee, asserted rather than assumed.
//
// RoundTrip answers p_sell and hold_h; SellFillCurve answers E[sold] and
// t_sell. If those came from different sets of historical moments the sell
// leg would be averaging two different markets — the exact drift the buy
// leg's startGrid was built to prevent. Here the two share a builder, and
// this test pins that they do: the conditioning count RoundTrip reports and
// the population the curve walks must be the same size, and every start the
// curve calls a hit must be one RoundTrip counted as a success.
func TestSellFillCurveSharesRoundTripConditioning(t *testing.T) {
	rng := rand.New(rand.NewSource(23))
	const windowH = 2.0
	for trial := 0; trial < 20; trial++ {
		s := randomSeries(rng, 120)
		level := 90.0 + rng.Float64()*30
		buy, sell := int(level), int(level)+3
		now := float64(s.End())

		rt := RoundTrip(s, buy, sell, NewWindow(windowH), NewWindow(windowH), now)
		c := NewSellFillCurve(s, buy, sell, NewWindow(windowH), now, 0.15)

		if got := len(c.cond.idx); got != rt.NConditioning {
			t.Fatalf("trial %d: conditioning size got %d want %d", trial, got, rt.NConditioning)
		}
		if rt.NConditioning == 0 {
			continue
		}
		// The weighted hit fraction over the shared population must
		// reproduce RoundTrip's own point estimate exactly.
		var num, den float64
		for j, k := range c.cond.idx {
			den += c.cond.weights[j]
			if c.hit(k) {
				num += c.cond.weights[j]
			}
		}
		if math.Abs(num/den-rt.Est.P) > 1e-12 {
			t.Fatalf("trial %d: p_sell over the shared population got %.15f want %.15f",
				trial, num/den, rt.Est.P)
		}
	}
}

// TestSellFillCurveSaturates pins the concavity the money model rests on:
// each extra unit held is sold less often than the one before, because more
// of the population is already exhausted. Compared as a MARGINAL RATE, since
// the sizes step geometrically.
func TestSellFillCurveSaturates(t *testing.T) {
	rng := rand.New(rand.NewSource(31))
	s := randomSeries(rng, 200)
	c := NewSellFillCurve(s, 1_000_000, 95, NewWindow(2.0), float64(s.End()), 0.15)
	if c.cond.empty {
		t.Fatal("empty conditioning population")
	}
	prev, prevUnits := 0.0, 0
	prevRate := math.Inf(1)
	for _, units := range []int{1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024} {
		got := c.At(units).EBought
		if got < prev-1e-9 {
			t.Fatalf("units %d: E[sold] fell, %.4f -> %.4f", units, prev, got)
		}
		if got > float64(units)+1e-9 {
			t.Fatalf("units %d: E[sold] %.4f exceeds the position", units, got)
		}
		rate := (got - prev) / float64(units-prevUnits)
		if rate > prevRate+1e-9 {
			t.Fatalf("units %d: marginal sell rate rose, %.6f -> %.6f", units, prevRate, rate)
		}
		prev, prevUnits, prevRate = got, units, rate
	}
}

// TestSellFillCurveDegradesToHold pins the claim that makes this change
// attributable to depth alone: at a position small enough to clear in the
// first touching bucket, t_sell IS RoundTrip's hold_h. Anything the change
// moves at that size would be moving for some other reason.
func TestSellFillCurveDegradesToHold(t *testing.T) {
	rng := rand.New(rand.NewSource(37))
	const windowH = 2.0
	compared := 0
	for trial := 0; trial < 20; trial++ {
		s := randomSeries(rng, 120)
		level := 90.0 + rng.Float64()*30
		buy, sell := int(level), int(level)+3
		now := float64(s.End())

		rt := RoundTrip(s, buy, sell, NewWindow(windowH), NewWindow(windowH), now)
		c := NewSellFillCurve(s, buy, sell, NewWindow(windowH), now, 0.15)
		got := c.At(1)
		if rt.HoldH == nil || got.FillH == nil {
			if (rt.HoldH == nil) != (got.FillH == nil) {
				t.Fatalf("trial %d: one of hold_h/t_sell is nil and the other is not", trial)
			}
			continue
		}
		compared++
		if math.Abs(*got.FillH-*rt.HoldH) > 1e-9 {
			t.Fatalf("trial %d: t_sell(1) %.6f != hold_h %.6f", trial, *got.FillH, *rt.HoldH)
		}
	}
	if compared == 0 {
		t.Fatal("never compared a defined hold")
	}
}

// TestEmptySellLadderSellsNothing pins the conservative reading of no
// evidence. A position whose sell price no conditioning start ever touched
// must sell zero, not everything — "nothing is known about what clears"
// must never score as "it all clears".
func TestEmptySellLadderSellsNothing(t *testing.T) {
	rng := rand.New(rand.NewSource(41))
	s := randomSeries(rng, 120)
	c := NewSellFillCurve(s, 1_000_000, 10_000_000, NewWindow(2.0), float64(s.End()), 0.15)
	if l := c.Ladder(); len(l.Captured) != 0 {
		t.Fatalf("ladder should be empty, got %v", l.Captured)
	}
	if got := c.Ladder().Bought(1000); got != 0 {
		t.Fatalf("empty ladder sold %.2f", got)
	}
	if got := c.At(1000); got.EBought != 0 || got.FillH != nil {
		t.Fatalf("empty curve answered %+v", got)
	}
}
