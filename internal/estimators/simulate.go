package estimators

import (
	"math"

	"github.com/zachjustice/osrs-trader/internal/series"
)

// SimulateFlip is THE fill event (package doc, Rule 2).
//
//   - t0 snaps to the grid via series.MarketSeries.IndexOf; windows convert
//     to whole buckets in BucketS integer arithmetic (no float-second
//     seams).
//   - qty == nil means touch-only (grade: one call at the run timestamp).
//   - With qty set, SimulateFlip also owns the quantity fill: accumulate
//     participation * volume per touched bucket on each side until filled.
//     buyTouchIdx is the FIRST touched bucket; the sell window opens THERE
//     even if the qty fill completes in a later bucket (matches the
//     reference).
//   - Touches are on RAW buckets with volume >= 1 (Rule 3).
//   - NPresent/NExpected count buckets over the event span
//     (t0, t0+buyWindow] ∪ (buyTouch, buyTouch+sellWindow]; span past the
//     grid counts as expected-but-absent.
//   - ExitBid is the last raw bid in the sell window (marks leftovers).
//
// Tax and P&L stay with the caller.
func SimulateFlip(s series.MarketSeries, buy, sell int, t0 float64, buyWindowH, sellWindowH float64, qty *int, participation float64) Outcome {
	n := s.Len()
	bw := windowBuckets(buyWindowH, s.BucketS)
	sw := windowBuckets(sellWindowH, s.BucketS)
	i0 := s.IndexOf(t0)
	buyLo, buyHi := i0+1, i0+bw

	bidP, bidVol := s.Bid(), s.BidVol()
	askP, askVol := s.Ask(), s.AskVol()

	var buyTouchIdx *int
	bought := 0
	var buyFills []BuyFill
	if qty == nil {
		for i := buyLo; i <= buyHi; i++ {
			if i >= 0 && i < n && bidVol[i] >= 1 && !math.IsNaN(bidP[i]) && bidP[i] <= float64(buy) {
				idx := i
				buyTouchIdx = &idx
				break
			}
		}
	} else {
		acc := 0.0
		lastBought := 0
		for i := buyLo; i <= buyHi; i++ {
			if i >= 0 && i < n && bidVol[i] >= 1 && !math.IsNaN(bidP[i]) && bidP[i] <= float64(buy) {
				if buyTouchIdx == nil {
					idx := i
					buyTouchIdx = &idx
				}
				acc += participation * bidVol[i]
				newBought := int(acc)
				if newBought > *qty {
					newBought = *qty
				}
				if newBought > lastBought {
					buyFills = append(buyFills, BuyFill{Timestamp: s.Start + int64(i)*s.BucketS, Quantity: newBought - lastBought})
					lastBought = newBought
				}
				if acc >= float64(*qty) {
					break
				}
			}
		}
		// Floor the accumulated participation*volume to whole units —
		// INTENTIONAL conservative partial-fill accounting (never
		// over-count). Parity-gated against the reference; do not switch
		// to rounding.
		if buyTouchIdx != nil {
			bought = int(acc)
			if bought > *qty {
				bought = *qty
			}
		}
	}

	if buyTouchIdx == nil {
		// Never bought. Event span is just the buy window.
		nExpected := bw
		present := presentCount(s, buyLo, buyHi)
		censored := buyHi >= n
		return Outcome{Censored: censored, NPresent: present, NExpected: nExpected}
	}

	// Sell window opens at the FIRST buy touch: (buyTouch, buyTouch+sell].
	sellLo, sellHi := *buyTouchIdx+1, *buyTouchIdx+sw
	buyTouchTs := s.Start + int64(*buyTouchIdx)*s.BucketS

	var sellTouchIdx *int
	sold := 0
	if qty == nil {
		for i := sellLo; i <= sellHi; i++ {
			if i >= 0 && i < n && askVol[i] >= 1 && !math.IsNaN(askP[i]) && askP[i] >= float64(sell) {
				idx := i
				sellTouchIdx = &idx
				break
			}
		}
	} else {
		acc := 0.0
		for i := sellLo; i <= sellHi; i++ {
			if i >= 0 && i < n && askVol[i] >= 1 && !math.IsNaN(askP[i]) && askP[i] >= float64(sell) {
				if sellTouchIdx == nil {
					idx := i
					sellTouchIdx = &idx
				}
				acc += participation * askVol[i]
				if acc >= float64(bought) {
					break
				}
			}
		}
		// Floor to whole units — intentional conservative fill accounting,
		// same rule as the buy side above.
		if sellTouchIdx != nil {
			sold = int(acc)
			if sold > bought {
				sold = bought
			}
		}
	}

	exitHi := sellHi
	if exitHi > n-1 {
		exitHi = n - 1
	}
	exitBid := lastRawBid(s, sellLo, exitHi)

	var sellTouchTs *int64
	var holdH *float64
	if sellTouchIdx != nil {
		ts := s.Start + int64(*sellTouchIdx)*s.BucketS
		sellTouchTs = &ts
		h := float64(ts-buyTouchTs) / 3600.0
		holdH = &h
	}

	nExpected := spanExpected(buyLo, buyHi, sellLo, sellHi)
	present := presentUnion(s, buyLo, buyHi, sellLo, sellHi)
	censored := sellHi >= n || buyHi >= n

	buyTouchTsCopy := buyTouchTs
	return Outcome{BuyTouchTS: &buyTouchTsCopy, SellTouchTS: sellTouchTs, HoldH: holdH, Censored: censored,
		NPresent: present, NExpected: nExpected, Bought: bought, Sold: sold, ExitBid: exitBid, BuyFills: buyFills}
}

// -- span/presence accounting ------------------------------------------

// presentCount counts buckets in [lo, hi] (clamped to the grid) with any
// trade (either side, vol >= 1). Slots past the grid are absent, not
// present.
func presentCount(s series.MarketSeries, lo, hi int) int {
	n := s.Len()
	loC, hiC := lo, hi
	if loC < 0 {
		loC = 0
	}
	if hiC > n-1 {
		hiC = n - 1
	}
	if hiC < loC {
		return 0
	}
	bidVol, askVol := s.BidVol(), s.AskVol()
	cnt := 0
	for i := loC; i <= hiC; i++ {
		if bidVol[i] >= 1 || askVol[i] >= 1 {
			cnt++
		}
	}
	return cnt
}

// spanExpected is the number of distinct bucket slots the event span
// covers (union of the two half-open windows). Slots past the grid are
// still expected-but-absent.
func spanExpected(buyLo, buyHi, sellLo, sellHi int) int {
	seen := make(map[int]struct{}, (buyHi-buyLo+1)+(sellHi-sellLo+1))
	for i := buyLo; i <= buyHi; i++ {
		seen[i] = struct{}{}
	}
	for i := sellLo; i <= sellHi; i++ {
		seen[i] = struct{}{}
	}
	return len(seen)
}

func presentUnion(s series.MarketSeries, buyLo, buyHi, sellLo, sellHi int) int {
	n := s.Len()
	seen := make(map[int]struct{})
	lo1, hi1 := clamp0(buyLo), clampMax(buyHi, n-1)
	for i := lo1; i <= hi1; i++ {
		seen[i] = struct{}{}
	}
	lo2, hi2 := clamp0(sellLo), clampMax(sellHi, n-1)
	for i := lo2; i <= hi2; i++ {
		seen[i] = struct{}{}
	}
	bidVol, askVol := s.BidVol(), s.AskVol()
	cnt := 0
	for i := range seen {
		if bidVol[i] >= 1 || askVol[i] >= 1 {
			cnt++
		}
	}
	return cnt
}

// lastRawBid returns the last RAW bid (vol >= 1) inside [lo, hi] (clamped
// to the grid), or nil if none.
func lastRawBid(s series.MarketSeries, lo, hi int) *float64 {
	n := s.Len()
	loC, hiC := clamp0(lo), clampMax(hi, n-1)
	bid, bidVol := s.Bid(), s.BidVol()
	for i := hiC; i >= loC; i-- {
		if i < 0 || i >= n {
			continue
		}
		if bidVol[i] >= 1 && !math.IsNaN(bid[i]) {
			v := bid[i]
			return &v
		}
	}
	return nil
}

func clamp0(x int) int {
	if x < 0 {
		return 0
	}
	return x
}

func clampMax(x, max int) int {
	if x > max {
		return max
	}
	return x
}
