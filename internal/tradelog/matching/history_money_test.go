package matching

import "testing"

func TestMatchOffersPreservesExactSpentAcrossSplitLots(t *testing.T) {
	ms := int64(100)
	spentBuy, spentSellOne, spentSellTwo := int64(11), int64(5), int64(12)
	result := MatchOffers([]OfferRow{
		{UUID: "buy", ItemID: 1, IsBuy: true, Price: 4, QtyFilled: 3, State: "BOUGHT", CompletedAtMs: &ms, Spent: &spentBuy},
		{UUID: "sell-one", ItemID: 1, Price: 6, QtyFilled: 1, State: "SOLD", CompletedAtMs: &ms, Spent: &spentSellOne},
		{UUID: "sell-two", ItemID: 1, Price: 6, QtyFilled: 2, State: "SOLD", CompletedAtMs: &ms, Spent: &spentSellTwo},
	}, nil, nil, TaxRules{})
	if len(result.Lots) != 2 || result.Lots[0].BuyCost() != 3 || result.Lots[1].BuyCost() != 8 || result.Lots[0].Profit()+result.Lots[1].Profit() != 6 {
		t.Fatalf("exact lot money = %+v", result.Lots)
	}
}
