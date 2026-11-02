package backtest

import "testing"

// TestPortfolioBuyReservationBlocksSecondCycle is the plan's first
// independent test: one slot, enough gold for one order. At cycle one a
// buy is opened that stays open past cycle two. At cycle two, another
// otherwise-valid candidate must be refused, and cash/free-slot counts
// must stay reserved exactly as cycle one left them.
func TestPortfolioBuyReservationBlocksSecondCycle(t *testing.T) {
	p := NewPortfolio(1000, 1)

	b1, ok := p.OpenBuy(1, 10, 100, 0, 5400) // 10 * 100 = 1000, the whole budget
	if !ok || b1 == nil {
		t.Fatalf("cycle 1 buy: got ok=%v b1=%v, want a successful open", ok, b1)
	}
	if got, want := p.FreeSlots(), 0; got != want {
		t.Fatalf("FreeSlots after cycle 1 = %d, want %d", got, want)
	}
	if got, want := p.FreeCash(), int64(0); got != want {
		t.Fatalf("FreeCash after cycle 1 = %d, want %d", got, want)
	}

	// Cycle two: a trivially cheap candidate (qty=1, price=1) still must be
	// refused -- the block is the slot, not the cash.
	b2, ok2 := p.OpenBuy(2, 1, 1, 1000, 6400)
	if ok2 || b2 != nil {
		t.Fatalf("cycle 2 buy: got ok=%v b2=%v, want refusal (no free slot)", ok2, b2)
	}
	if got, want := p.FreeSlots(), 0; got != want {
		t.Fatalf("FreeSlots after cycle 2 attempt = %d, want %d (unchanged)", got, want)
	}
	if got, want := p.FreeCash(), int64(0); got != want {
		t.Fatalf("FreeCash after cycle 2 attempt = %d, want %d (unchanged)", got, want)
	}
	if p.buys[0] == nil || p.buys[0].ItemID != 1 || p.buys[0].Reserved != 1000 {
		t.Fatalf("cycle 1 buy offer must remain untouched, got %+v", p.buys[0])
	}
}

// TestPortfolioTerminalRoundTripReleasesForNextCycle is the plan's
// complementary test: same one-slot setup, but the first round trip goes
// terminal (buy fully fills and closes, sell fully fills and closes)
// before cycle two. The slot and resulting cash must be available again,
// and the second candidate must be selected.
func TestPortfolioTerminalRoundTripReleasesForNextCycle(t *testing.T) {
	p := NewPortfolio(1000, 1)

	if _, ok := p.OpenBuy(1, 10, 100, 0, 5400); !ok {
		t.Fatalf("cycle 1 buy: want success")
	}
	if !p.ApplyBuyFill(0, 1000, 10) {
		t.Fatalf("buy fill: want success")
	}
	if !p.FinishBuy(0, 1000) {
		t.Fatalf("FinishBuy: want success")
	}
	itemID, filled, ok := p.CollectBuy(0)
	if !ok || itemID != 1 || filled != 10 {
		t.Fatalf("CollectBuy = (%d, %d, %v), want (1, 10, true)", itemID, filled, ok)
	}
	if got, want := p.FreeSlots(), 1; got != want {
		t.Fatalf("FreeSlots after CollectBuy = %d, want %d (unspent reservation was 0)", got, want)
	}
	if got, want := p.FreeCash(), int64(0); got != want {
		t.Fatalf("FreeCash after CollectBuy = %d, want %d (fully spent, nothing to release)", got, want)
	}

	s, ok := p.OpenSell(itemID, filled, 150, 0, 1000, 4600)
	if !ok || s == nil || s.SlotID != 0 {
		t.Fatalf("OpenSell = (%+v, %v), want the freed slot 0", s, ok)
	}
	if !p.ApplySellFill(0, 2000, 10) {
		t.Fatalf("sell fill: want success")
	}
	if got, want := p.FreeCash(), int64(0); got != want {
		t.Fatalf("FreeCash after sell fill = %d, want %d (the proceeds wait in the Offer)", got, want)
	}
	if gp, _, departed, ok := p.CollectSell(0); !ok || departed || gp != 1500 {
		t.Fatalf("CollectSell on the active sell = (%d, departed %v, ok %v), want 1500 gp without Departure", gp, departed, ok)
	}
	if got, want := p.FreeCash(), int64(1500); got != want {
		t.Fatalf("FreeCash after collecting = %d, want %d (10 * 150)", got, want)
	}
	if !p.FinishSell(0, 2000) {
		t.Fatalf("FinishSell: want success")
	}
	if gp, unsold, departed, ok := p.CollectSell(0); !ok || !departed || gp != 0 || unsold != 0 {
		t.Fatalf("CollectSell = (%d gp, %d unsold, departed %v, ok %v), want (0, 0, true, true)", gp, unsold, departed, ok)
	}

	if got, want := p.FreeSlots(), 1; got != want {
		t.Fatalf("FreeSlots before cycle 2 = %d, want %d", got, want)
	}
	if got, want := p.FreeCash(), int64(1500); got != want {
		t.Fatalf("FreeCash before cycle 2 = %d, want %d", got, want)
	}

	b2, ok2 := p.OpenBuy(2, 5, 200, 3000, 8400) // 5 * 200 = 1000 <= 1500 free
	if !ok2 || b2 == nil {
		t.Fatalf("cycle 2 buy: got ok=%v b2=%v, want a successful open", ok2, b2)
	}
}

// TestPortfolioPartialBuyConcurrentSellNeedsItsOwnSlot is the plan's
// partial-buy case for the physical-slot policy: with one slot, a partial
// buy fill cannot open a concurrent sell (there is no second slot for it
// to occupy); with two slots, it can, landing in the other free slot with
// the sell's own placement/deadline timestamps.
func TestPortfolioPartialBuyConcurrentSellNeedsItsOwnSlot(t *testing.T) {
	t.Run("one slot refuses the concurrent sell", func(t *testing.T) {
		p := NewPortfolio(1000, 1)
		if _, ok := p.OpenBuy(1, 10, 100, 0, 5400); !ok {
			t.Fatalf("buy: want success")
		}
		if !p.ApplyBuyFill(0, 1000, 4) {
			t.Fatalf("partial buy fill: want success")
		}

		s, ok := p.OpenSell(1, 4, 150, 0, 1000, 4600)
		if ok || s != nil {
			t.Fatalf("OpenSell with buy still holding the only slot: got (%+v, %v), want refusal", s, ok)
		}
		if got, want := p.FreeSlots(), 0; got != want {
			t.Fatalf("FreeSlots = %d, want %d (buy still open, sell refused)", got, want)
		}
		if got, want := len(p.sells), 0; got != want {
			t.Fatalf("open sell count = %d, want %d", got, want)
		}
	})

	t.Run("two slots allow the concurrent sell in the other slot", func(t *testing.T) {
		p := NewPortfolio(1000, 2)
		buy, ok := p.OpenBuy(1, 10, 100, 0, 5400)
		if !ok || buy.SlotID != 0 {
			t.Fatalf("buy: got (%+v, %v), want slot 0", buy, ok)
		}
		if !p.ApplyBuyFill(0, 1000, 4) {
			t.Fatalf("partial buy fill: want success")
		}

		s, ok := p.OpenSell(1, 4, 150, 0, 1000, 4600)
		if !ok || s == nil {
			t.Fatalf("OpenSell: got (%+v, %v), want success in the other free slot", s, ok)
		}
		if got, want := s.SlotID, 1; got != want {
			t.Fatalf("sell SlotID = %d, want %d (the buy still owns slot 0)", got, want)
		}
		if got, want := s.PlacedTS, int64(1000); got != want {
			t.Fatalf("sell PlacedTS = %d, want %d (the partial-fill time, not the buy's placement)", got, want)
		}
		if got, want := s.DeadlineTS, int64(4600); got != want {
			t.Fatalf("sell DeadlineTS = %d, want %d", got, want)
		}
		if got, want := p.FreeSlots(), 0; got != want {
			t.Fatalf("FreeSlots = %d, want %d (both slots now occupied)", got, want)
		}
		if p.buys[0] == nil {
			t.Fatalf("the original buy at slot 0 must still be open")
		}
		if got, want := len(p.buys)+len(p.sells), 2; got != want {
			t.Fatalf("open offer count = %d, want %d (one buy + one concurrent sell)", got, want)
		}
	})
}

// TestPortfolioOpenBuyRemainingCountsOnlyThatItemsOpenBuys: the unfilled
// remainder of every open buy for the item, none of another item's, and
// nothing once those buys close.
func TestPortfolioOpenBuyRemainingCountsOnlyThatItemsOpenBuys(t *testing.T) {
	p := NewPortfolio(1_000_000, 4)
	a, _ := p.OpenBuy(1, 10, 100, 0, 3600)
	b, _ := p.OpenBuy(1, 6, 100, 600, 4200)
	if _, ok := p.OpenBuy(2, 50, 100, 0, 3600); !ok {
		t.Fatal("opening the other item's buy failed")
	}
	p.ApplyBuyFill(a.SlotID, 300, 4)
	p.ApplyBuyFill(b.SlotID, 900, 1)

	if got, want := p.OpenBuyRemaining(1), int64((10-4)+(6-1)); got != want {
		t.Errorf("OpenBuyRemaining(1) = %d, want %d", got, want)
	}
	if got := p.OpenBuyRemaining(3); got != 0 {
		t.Errorf("OpenBuyRemaining of an item with no buys = %d, want 0", got)
	}

	p.FinishBuy(a.SlotID, 3600)
	if got, want := p.OpenBuyRemaining(1), int64(6-1); got != want {
		t.Errorf("after ending one buy, still uncollected, OpenBuyRemaining(1) = %d, want %d", got, want)
	}
	p.FinishBuy(b.SlotID, 4200)
	p.CollectBuy(b.SlotID)
	if got := p.OpenBuyRemaining(1); got != 0 {
		t.Errorf("after closing every buy, OpenBuyRemaining(1) = %d, want 0", got)
	}
	if got, want := p.OpenBuyRemaining(2), int64(50); got != want {
		t.Errorf("closing item 1's buys moved item 2's remainder to %d, want %d", got, want)
	}
}
