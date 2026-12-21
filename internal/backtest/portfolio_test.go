package backtest

import "testing"

// TestPortfolioBuyReservationBlocksSecondCycle holds a 10 x 100 gp buy of
// item 1 open in one Slot while a 1 gp buy of item 2 is attempted. Only the
// starting cash and Slots vary, so each refusal has exactly one cause: a
// case that ran out of both at once could not tell a missing check apart.
func TestPortfolioBuyReservationBlocksSecondCycle(t *testing.T) {
	const limit = 50
	cases := []struct {
		name      string
		cash      int64
		slots     int
		wantOpen  bool
		freeCash  int64 // after the first buy reserves 1000 gp
		freeSlots int
	}{
		{name: "cash alone runs out", cash: 1000, slots: 2, freeCash: 0, freeSlots: 1},
		{name: "Slots alone run out", cash: 1001, slots: 1, freeCash: 1, freeSlots: 0},
		{name: "both suffice", cash: 1001, slots: 2, wantOpen: true, freeCash: 1, freeSlots: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := NewPortfolio(tc.cash, tc.slots)

			b1, ok := p.OpenBuy(1, 10, 100, 0, 5400)
			if !ok || b1 == nil || b1.SlotID != 0 {
				t.Fatalf("cycle 1 buy: got ok=%v b1=%+v, want slot 0", ok, b1)
			}
			if got := p.FreeCash(); got != tc.freeCash {
				t.Fatalf("FreeCash after cycle 1 = %d, want %d", got, tc.freeCash)
			}
			if got := p.FreeSlots(); got != tc.freeSlots {
				t.Fatalf("FreeSlots after cycle 1 = %d, want %d", got, tc.freeSlots)
			}

			b2, ok2 := p.OpenBuy(2, 1, 1, 1000, 6400)
			if tc.wantOpen {
				if !ok2 || b2 == nil || b2.SlotID != 1 || b2.ItemID != 2 || b2.Reserved != 1 {
					t.Fatalf("cycle 2 buy: got ok=%v b2=%+v, want item 2 in slot 1 reserving 1 gp", ok2, b2)
				}
				if got := p.FreeCash(); got != 0 {
					t.Fatalf("FreeCash after cycle 2 = %d, want 0", got)
				}
				if got := p.FreeSlots(); got != 0 {
					t.Fatalf("FreeSlots after cycle 2 = %d, want 0", got)
				}
			} else {
				if ok2 || b2 != nil {
					t.Fatalf("cycle 2 buy: got ok=%v b2=%+v, want refusal", ok2, b2)
				}
				if got := p.FreeCash(); got != tc.freeCash {
					t.Fatalf("FreeCash after refusal = %d, want %d (unchanged)", got, tc.freeCash)
				}
				if got := p.FreeSlots(); got != tc.freeSlots {
					t.Fatalf("FreeSlots after refusal = %d, want %d (unchanged)", got, tc.freeSlots)
				}
				if got := len(p.OpenBuyOffers()); got != 1 {
					t.Fatalf("open buy offers after refusal = %d, want 1", got)
				}
			}

			if !p.ApplyBuyFill(b1.Ref(), 2000, 10) {
				t.Fatalf("cycle 1 buy fill: want success")
			}
			if got, want := p.RemainingBuyLimit(1, limit, 2000), int64(limit-10); got != want {
				t.Fatalf("item 1 remaining limit = %d, want %d", got, want)
			}
			if got, want := p.RemainingBuyLimit(2, limit, 2000), int64(limit); got != want {
				t.Fatalf("item 2 remaining limit = %d, want %d (no item 2 fill)", got, want)
			}
		})
	}
}

// TestPortfolioTerminalRoundTripReleasesForNextCycle is the plan's
// complementary test: same one-slot setup, but the first round trip goes
// terminal (buy fully fills and closes, sell fully fills and closes)
// before cycle two. The slot and resulting cash must be available again,
// and the second candidate must be selected.
func TestPortfolioTerminalRoundTripReleasesForNextCycle(t *testing.T) {
	p := NewPortfolio(1000, 1)

	b1, ok := p.OpenBuy(1, 10, 100, 0, 5400)
	if !ok {
		t.Fatalf("cycle 1 buy: want success")
	}
	if !p.ApplyBuyFill(b1.Ref(), 1000, 10) {
		t.Fatalf("buy fill: want success")
	}
	if !p.FinishBuy(b1.Ref(), 1000) {
		t.Fatalf("FinishBuy: want success")
	}
	itemID, filled, ok := p.CollectBuy(b1.Ref())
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
	if !p.ApplySellFill(s.Ref(), 2000, 10) {
		t.Fatalf("sell fill: want success")
	}
	if got, want := p.FreeCash(), int64(0); got != want {
		t.Fatalf("FreeCash after sell fill = %d, want %d (the proceeds wait in the Offer)", got, want)
	}
	if gp, _, departed, ok := p.CollectSell(s.Ref()); !ok || departed || gp != 1500 {
		t.Fatalf("CollectSell on the active sell = (%d, departed %v, ok %v), want 1500 gp without Departure", gp, departed, ok)
	}
	if got, want := p.FreeCash(), int64(1500); got != want {
		t.Fatalf("FreeCash after collecting = %d, want %d (10 * 150)", got, want)
	}
	if !p.FinishSell(s.Ref(), 2000) {
		t.Fatalf("FinishSell: want success")
	}
	if gp, unsold, departed, ok := p.CollectSell(s.Ref()); !ok || !departed || gp != 0 || unsold != 0 {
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
		buy, ok := p.OpenBuy(1, 10, 100, 0, 5400)
		if !ok {
			t.Fatalf("buy: want success")
		}
		if !p.ApplyBuyFill(buy.Ref(), 1000, 4) {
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
		if !p.ApplyBuyFill(buy.Ref(), 1000, 4) {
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
	})
}

// TestPortfolioRefusesAStaleOfferAfterSlotReuse: a reference to an Offer
// that has departed does not reach the Offer now in its slot.
func TestPortfolioRefusesAStaleOfferAfterSlotReuse(t *testing.T) {
	p := NewPortfolio(2000, 1)
	b1, _ := p.OpenBuy(1, 10, 100, 0, 1800)
	stale := b1.Ref()
	p.FinishBuy(stale, 300)
	if _, _, ok := p.CollectBuy(stale); !ok {
		t.Fatal("CollectBuy refused a terminal buy")
	}
	b2, ok := p.OpenBuy(2, 5, 100, 600, 2400)
	if !ok || b2.SlotID != stale.SlotID {
		t.Fatalf("OpenBuy = %+v, %v; want slot %d reused", b2, ok, stale.SlotID)
	}
	if p.ApplyBuyFill(stale, 900, 1) || p.FinishBuy(stale, 900) {
		t.Error("a stale reference changed the slot's current buy")
	}
	if _, _, ok := p.CollectBuy(stale); ok {
		t.Error("a stale reference collected the slot's current buy")
	}
	if got := p.OpenBuyOffers(); len(got) != 1 || got[0].Filled != 0 || got[0].Terminal {
		t.Errorf("current buy = %+v, want untouched", got)
	}

	p.FinishBuy(b2.Ref(), 900)
	p.CollectBuy(b2.Ref())
	s1, _ := p.OpenSell(2, 5, 110, 2, 900, 2700)
	staleSell := s1.Ref()
	p.FinishSell(staleSell, 1200)
	p.CollectSell(staleSell)
	s2, _ := p.OpenSell(2, 5, 110, 2, 1200, 3000)
	if s2.SlotID != staleSell.SlotID {
		t.Fatalf("OpenSell took slot %d, want %d", s2.SlotID, staleSell.SlotID)
	}
	if p.ApplySellFill(staleSell, 1500, 1) || p.FinishSell(staleSell, 1500) {
		t.Error("a stale reference changed the slot's current sell")
	}
	if _, _, _, ok := p.CollectSell(staleSell); ok {
		t.Error("a stale reference collected the slot's current sell")
	}
	if got := p.OpenSellOffers(); len(got) != 1 || got[0].Filled != 0 || got[0].Terminal {
		t.Errorf("current sell = %+v, want untouched", got)
	}
}
