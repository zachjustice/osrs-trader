package estimators

import (
	"reflect"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/series"
)

// sharedFlowSeries is three 5m buckets from ts 0: the placement bucket, then
// two buckets trading 100 units on each side at 100 gp, so at a 0.10
// participation each bucket declares an allowance of 10 units a side.
func sharedFlowSeries() series.MarketSeries {
	return series.New(0, 300,
		[]float64{100, 100, 100}, []float64{100, 100, 100},
		[]float64{0, 100, 100}, []float64{0, 100, 100})
}

// TestSharedFlowCapsCompetingBuys: two 15-unit buys walked over one ledger
// together fill no more than each bucket's 10-unit allowance. The first walk
// is exactly what it is unshared: 10 units in the first bucket, the 5 it
// still needs in the second. The second walk gets only the 5 the first left
// in the second bucket.
func TestSharedFlowCapsCompetingBuys(t *testing.T) {
	s := sharedFlowSeries()
	alone := SimulateBuyLeg(s, 100, 0, 10.0/60, 15, 0.10, nil)
	flow := SharedFlow{}
	first := SimulateBuyLeg(s, 100, 0, 10.0/60, 15, 0.10, flow)
	second := SimulateBuyLeg(s, 100, 0, 10.0/60, 15, 0.10, flow)

	if !reflect.DeepEqual(first, alone) {
		t.Errorf("first walk on the shared ledger = %+v, want the unshared walk %+v", first, alone)
	}
	if want := []BuyFill{{Timestamp: 300, Quantity: 10}, {Timestamp: 600, Quantity: 5}}; !reflect.DeepEqual(first.Fills, want) {
		t.Errorf("first fills = %+v, want %+v", first.Fills, want)
	}
	if want := []BuyFill{{Timestamp: 600, Quantity: 5}}; !reflect.DeepEqual(second.Fills, want) || second.Bought != 5 || second.CompleteTS != nil {
		t.Errorf("second walk = %+v, want 5 units at 600 and no completion", second)
	}
	if second.TouchTS == nil || *second.TouchTS != 300 {
		t.Errorf("second touch = %v, want 300: a touch is the price's, not the flow's", second.TouchTS)
	}
	byBucket := map[int64]int{}
	for _, f := range append(append([]BuyFill{}, first.Fills...), second.Fills...) {
		byBucket[f.Timestamp] += f.Quantity
	}
	for ts, units := range byBucket {
		if units > 10 {
			t.Errorf("bucket %d filled %d units across both buys, over its allowance of 10", ts, units)
		}
	}
}

// TestSharedFlowCapsCompetingSells is the sell side, whose allowance is the
// ask flow: a 12-unit sell takes the first bucket and 2 of the second, and a
// competing sell gets the 8 left.
func TestSharedFlowCapsCompetingSells(t *testing.T) {
	s := sharedFlowSeries()
	inventory := []BuyFill{{Timestamp: 0, Quantity: 12}}
	flow := SharedFlow{}
	first := SimulateSellLeg(s, 100, 0, 10.0/60, inventory, 0.10, flow)
	second := SimulateSellLeg(s, 100, 0, 10.0/60, inventory, 0.10, flow)
	if want := []SellFill{{Timestamp: 300, Quantity: 10}, {Timestamp: 600, Quantity: 2}}; !reflect.DeepEqual(first.Fills, want) {
		t.Errorf("first sell fills = %+v, want %+v", first.Fills, want)
	}
	if want := []SellFill{{Timestamp: 600, Quantity: 8}}; !reflect.DeepEqual(second.Fills, want) || second.Sold != 8 {
		t.Errorf("second sell = %+v, want the 8 units the first left", second)
	}
	// The other side's flow is its own: a buy on the same buckets is untouched.
	if buy := SimulateBuyLeg(s, 100, 0, 10.0/60, 15, 0.10, SharedFlow{}); buy.Bought != 15 {
		t.Errorf("a buy on its own ledger bought %d, want 15", buy.Bought)
	}
}

// TestSharedFlowSellDrawsWhatItSells: a sell is credited only the flow it
// can use. With no inventory until the second bucket, the first sell takes
// nothing from the first bucket and draws its 10 units from the second, so
// a competing sell with inventory from the start fills from the first
// bucket, and the second bucket's allowance is never sold twice.
func TestSharedFlowSellDrawsWhatItSells(t *testing.T) {
	s := sharedFlowSeries()
	flow := SharedFlow{}
	late := SimulateSellLeg(s, 100, 0, 10.0/60, []BuyFill{{Timestamp: 600, Quantity: 10}}, 0.10, flow)
	early := SimulateSellLeg(s, 100, 0, 10.0/60, []BuyFill{{Timestamp: 0, Quantity: 10}}, 0.10, flow)
	if want := []SellFill{{Timestamp: 600, Quantity: 10}}; !reflect.DeepEqual(late.Fills, want) {
		t.Errorf("late-inventory sell fills = %+v, want %+v", late.Fills, want)
	}
	if want := []SellFill{{Timestamp: 300, Quantity: 10}}; !reflect.DeepEqual(early.Fills, want) {
		t.Errorf("competing sell fills = %+v, want %+v: the first bucket's flow was never used", early.Fills, want)
	}
}
