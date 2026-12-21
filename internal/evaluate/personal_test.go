package evaluate

import (
	"reflect"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
)

func personalQuote() Quote {
	return Quote{
		Buy: 100, Sell: 110, NetUnit: 10, Qty: 20, FullFlow: 1000,
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain,
		RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
	}
}

func pickedIDs(picks []Pick) []int64 {
	out := []int64{}
	for _, p := range picks {
		out = append(out, p.Eval.Item.ID)
	}
	return out
}

// TestAllocatePersonalExcludesHeldOpenAndSkippedItems: an item held, in an
// Active Offer or skipped never gets a Suggestion, whatever is left, and the
// reason names which applied.
func TestAllocatePersonalExcludesHeldOpenAndSkippedItems(t *testing.T) {
	evals := []Evaluation{
		passingEval(1, 1000, personalQuote()),
		passingEval(2, 1000, personalQuote()),
		passingEval(3, 1000, personalQuote()),
		passingEval(4, 1000, personalQuote()),
		rejectedEval(5, 1000, personalQuote()),
	}
	c := PersonalContext{
		Gold: 1_000_000, Slots: 8,
		Holdings:     map[int64]int64{1: 3},
		ActiveOffers: map[int64]struct{}{2: {}},
		Skip:         map[int64]struct{}{3: {}},
	}
	if got := pickedIDs(AllocatePersonal(evals, GlobalAdmissionProfile(), c)); !reflect.DeepEqual(got, []int64{4}) {
		t.Errorf("picks = %v, want only the eligible, unrejected item 4", got)
	}
	for id, want := range map[int64]string{1: IneligibleHeldItem, 2: IneligibleOpenOffer, 3: IneligibleSkipped, 4: ""} {
		if got := c.Ineligible(id); got != want {
			t.Errorf("Ineligible(%d) = %q, want %q", id, got, want)
		}
	}
	both := PersonalContext{Holdings: map[int64]int64{7: 1}, ActiveOffers: map[int64]struct{}{7: {}}}
	if got := both.Ineligible(7); got != IneligibleHeldItem {
		t.Errorf("held item in an Active Offer: Ineligible = %q, want %q first", got, IneligibleHeldItem)
	}

	c.Holdings, c.ActiveOffers, c.Skip = nil, nil, nil
	c.Slots = 0
	if got := AllocatePersonal(evals, GlobalAdmissionProfile(), c); len(got) != 0 {
		t.Errorf("zero free Slots: picks = %v, want none", pickedIDs(got))
	}
}

// TestAllocatePersonalCapsByRecentBuys: units bought in the trailing window
// shrink the order to what the Buy limit still allows.
func TestAllocatePersonalCapsByRecentBuys(t *testing.T) {
	evals := []Evaluation{passingEval(1, 25, personalQuote())}
	c := PersonalContext{Gold: 1_000_000, Slots: 1, RecentBuys: map[int64]int64{1: 18}}
	picks := AllocatePersonal(evals, GlobalAdmissionProfile(), c)
	if len(picks) != 1 || picks[0].Quote.Qty != 25-18 {
		t.Fatalf("picks = %+v, want one order of %d units", picks, 25-18)
	}
	c.RecentBuys[1] = 25
	if picks := AllocatePersonal(evals, GlobalAdmissionProfile(), c); len(picks) != 0 {
		t.Errorf("an exhausted Buy limit still picked %+v", picks)
	}
}
