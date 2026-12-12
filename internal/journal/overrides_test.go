package journal

import "testing"

func TestOverrideQueriesAgainstSQLite(t *testing.T) {
	j := newTestJournal(t)
	u := newTestAccount(t, j, "operator")
	if err := portfolioOf(t, u).Offers().seedOffers([]OfferRecord{
		{UUID: "excluded", ItemID: 561, IsBuy: true, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT"},
		{UUID: "forced", ItemID: 554, IsBuy: true, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT"},
	}, 1); err != nil {
		t.Fatalf("seed offers: %v", err)
	}
	repository := portfolioOf(t, u).Overrides()
	notFlip, forceFlip := "not_flip", "force_flip"
	if err := repository.SetOverride("excluded", &notFlip, 2); err != nil {
		t.Fatalf("SetOverride not_flip: %v", err)
	}
	if err := repository.SetOverride("forced", &forceFlip, 3); err != nil {
		t.Fatalf("SetOverride force_flip: %v", err)
	}

	all, err := repository.AllOverrides()
	if err != nil || len(all) != 2 || all["excluded"] != notFlip || all["forced"] != forceFlip {
		t.Fatalf("AllOverrides = %+v, %v", all, err)
	}
	excluded, err := repository.NotFlipUUIDs()
	if err != nil || len(excluded) != 1 || !excluded["excluded"] {
		t.Fatalf("NotFlipUUIDs = %+v, %v", excluded, err)
	}
	if err := repository.SetOverride("excluded", nil, 4); err != nil {
		t.Fatalf("clear override: %v", err)
	}
	all, err = repository.AllOverrides()
	if err != nil || len(all) != 1 || all["forced"] != forceFlip {
		t.Fatalf("AllOverrides after clear = %+v, %v", all, err)
	}
	invalid := "invalid"
	if err := repository.SetOverride("forced", &invalid, 5); err == nil {
		t.Fatal("SetOverride accepted a value outside ValidOverrides")
	}
}
