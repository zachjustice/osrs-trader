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
//   - Sell fills are CAUSAL: a bucket's ask capacity may only clear units
//     whose BuyFill timestamp is at or before that bucket's own timestamp.
//     Capacity that arrives with no unsold inventory to apply it to is
//     discarded, not banked for a later buy fill. When one bucket index
//     falls in both the buy and sell windows (the buy window can outlast
//     the first buy touch that opens the sell window), that bucket's own
//     buy fill is applied before its sell capacity — an optimistic
//     convention, since a five-minute aggregate row carries no intrabucket
//     ordering.
//   - BuyCompleteTS/SellCompleteTS mark the bucket timestamp the filled
//     quantity first reached its target (qty for the buy leg, Bought for
//     the sell leg) — full-fill events, distinct from BuyTouchTS/
//     SellTouchTS's first-touch timestamps. Both are nil when qty is nil,
//     or when that leg never fully fills inside its window. A resource
//     accounting caller (a portfolio) frees a slot or reserved gold at the
//     completion timestamp, not the touch timestamp.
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
	var buyCompleteTS *int64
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
					ts := s.Start + int64(i)*s.BucketS
					buyFills = append(buyFills, BuyFill{Timestamp: ts, Quantity: newBought - lastBought})
					lastBought = newBought
					if newBought == *qty {
						buyCompleteTS = &ts
					}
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
	var sellFills []SellFill
	var sellCompleteTS *int64
	if qty == nil {
		for i := sellLo; i <= sellHi; i++ {
			if i >= 0 && i < n && askVol[i] >= 1 && !math.IsNaN(askP[i]) && askP[i] >= float64(sell) {
				idx := i
				sellTouchIdx = &idx
				break
			}
		}
	} else {
		// Causal inventory: a bucket's ask capacity may only sell units
		// whose BuyFill is dated at or before that bucket's own timestamp.
		// acc is the running participation*askVol capacity stream; prevFloor
		// is how much of it has already been converted to whole-unit
		// capacity chunks. A chunk that arrives with no unsold inventory to
		// apply it to is discarded outright (never banked for a later
		// bucket) — only acc's own sub-unit remainder survives, via the
		// float itself. available tracks cumulative units bought at or
		// before the CURRENT bucket, so a bucket that is both a buy-window
		// and a sell-window bucket sees that bucket's own buy fill before
		// its sell capacity is applied (optimistic same-bucket ordering;
		// five-minute rows carry no intrabucket sequencing).
		acc := 0.0
		prevFloor := 0
		available := 0
		fillIdx := 0
		for i := sellLo; i <= sellHi; i++ {
			if i < 0 || i >= n {
				continue
			}
			ts := s.Start + int64(i)*s.BucketS
			for fillIdx < len(buyFills) && buyFills[fillIdx].Timestamp <= ts {
				available += buyFills[fillIdx].Quantity
				fillIdx++
			}
			if askVol[i] >= 1 && !math.IsNaN(askP[i]) && askP[i] >= float64(sell) {
				if sellTouchIdx == nil {
					idx := i
					sellTouchIdx = &idx
				}
				acc += participation * askVol[i]
				newCapacity := int(acc) - prevFloor
				prevFloor = int(acc)
				if newCapacity > 0 {
					room := available - sold
					if room < 0 {
						room = 0
					}
					if newCapacity > room {
						newCapacity = room
					}
					if newCapacity > 0 {
						sellFills = append(sellFills, SellFill{Timestamp: ts, Quantity: newCapacity})
						sold += newCapacity
					}
				}
				if sold >= bought {
					sellCompleteTS = &ts
					break
				}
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
		NPresent: present, NExpected: nExpected, Bought: bought, Sold: sold, ExitBid: exitBid,
		BuyFills: buyFills, SellFills: sellFills, BuyCompleteTS: buyCompleteTS, SellCompleteTS: sellCompleteTS}
}

// RealizedSlotHours is how long a trade actually tied up a slot: the buy
// leg until the ORDER filled (or the whole horizon if it did not), then the
// sell leg until the POSITION sold (or the whole sell window if it did
// not). It is a MEASUREMENT of what happened, never a prediction — nothing
// here is the modelled Quote.SlotHours, and the two must not be swapped.
// The evidence for charging the deadline rather than the first trade is
// written up once, on panel.realizedSlotHours
// (internal/experiment/panel/validate.go:84); do not re-derive it here.
//
// buyTouched is carried separately from buyComplete because the two rows
// differ in whether a sell leg is charged AT ALL: a buy that never touched
// frees its slot at the horizon and has no position to sell, while a buy
// that touched but did not complete still holds its slot through the sell
// window for the partial position it did acquire. Collapsing the two into
// one flag drops the sell leg for exactly the depth failure
// plans/sell-leg-fill.md exists to price. See the table in
// plans/sweep-slot-accounting.md.
//
// "Complete" means the filled fraction reached 1, not that the price was
// touched. SimulateFlip reports a first touch and a quantity, not the
// moment that quantity was reached, so a completed leg is still charged at
// its FIRST touch and this stays a LOWER bound on true occupancy. The one
// row that over-charges is the middle one: a touched-but-incomplete buy
// pays horizonH + sellWindowH, while SimulateFlip's own clock closes that
// trade's sell window at buyTouch + sellWindowH. The excess is
// horizonH - tBuyH — additive per trade and independent of the sell window,
// so it cannot manufacture a sell-window-monotonic penalty. Both biases are
// the same in every arm, which is what a sweep needs; read the result as a
// comparison between arms on one stick, not as a level.
//
// The two legs abut with no gap and no overlap because SimulateFlip opens
// the sell window at the first buy touch (see the sellLo/sellHi comment
// above), so buyLeg + sellLeg is one contiguous charge measured from t0.
func RealizedSlotHours(buyTouched, buyComplete bool, tBuyH float64,
	sellComplete bool, holdH float64, horizonH, sellWindowH float64) float64 {
	buyLeg := horizonH
	if buyTouched && buyComplete {
		buyLeg = tBuyH
	}
	if !buyTouched {
		// A buy that never fills frees its slot at the horizon; there is
		// no sell leg to charge for at all.
		return buyLeg
	}
	sellLeg := sellWindowH
	if sellComplete {
		sellLeg = holdH
	}
	return buyLeg + sellLeg
}

// RealizedSlotHours derives the facts RealizedSlotHours needs from a
// simulated outcome and the order it was simulated for. qty is the ordered
// quantity — SimulateFlip reads *qty but never writes it, so the caller's
// value is still the right denominator after the call.
//
// The completion tests are deliberately guarded on a positive denominator:
// with qty == 0 the buy fill FRACTION is undefined and the leg is charged
// the whole horizon, and with Bought == 0 the sell fill fraction is
// undefined and the leg is charged the whole sell window. That is the same
// undefined-is-not-complete handling panel gets from its NaN fractions, and
// keeping it identical is what lets panel.realizedSlotHours become a
// pass-through over this function without moving a number.
func (o Outcome) RealizedSlotHours(t0 float64, qty int,
	horizonH, sellWindowH float64) float64 {
	buyTouched := o.BuyTouchTS != nil
	tBuyH := math.NaN()
	if buyTouched {
		tBuyH = float64(*o.BuyTouchTS-int64(t0)) / 3600.0
	}
	buyComplete := qty > 0 && o.Bought >= qty
	// HoldH is nil unless both sides touched; Bought > 0 && Sold >= Bought
	// already implies Sold > 0 and so a sell touch, but check it anyway so
	// a hand-built Outcome can never leak a NaN hold into the sum.
	sellComplete := o.HoldH != nil && o.Bought > 0 && o.Sold >= o.Bought
	holdH := math.NaN()
	if sellComplete {
		holdH = *o.HoldH
	}
	return RealizedSlotHours(buyTouched, buyComplete, tBuyH, sellComplete, holdH,
		horizonH, sellWindowH)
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
