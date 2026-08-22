package evaluate

import (
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
)

// nearCertain is an Estimate whose LCB is extremely close to 1.0 (but not
// exactly, since WilsonLowerBound(1, n, z) < 1 for any finite n) -- used so
// CapQuoteToBudget/Allocate test cases can reason about EProfit/CycleProfit
// with simple round numbers instead of fighting Wilson-bound arithmetic.
var nearCertain = estimators.Estimate{P: 1.0, NEff: 1e12}

func passingEval(id, limit int64, best Quote) Evaluation {
	return Evaluation{
		Item:   ItemMeta{ID: id, Name: "test item", Limit: limit},
		Checks: []Check{{Name: "coverage", Passed: true}},
		Best:   &best,
	}
}

func rejectedEval(id, limit int64, best Quote) Evaluation {
	return Evaluation{
		Item:   ItemMeta{ID: id, Name: "rejected item", Limit: limit},
		Checks: []Check{{Name: "min_profit", Passed: false}},
		Best:   &best,
	}
}

func TestCapQuoteToBudgetRoundingBoundaries(t *testing.T) {
	cfg := &config.Config{MinProfitPerSlot: 0}
	base := Quote{
		Buy: 100, Sell: 110, NetUnit: 10, Qty: 20, FullFlow: 1000,
		PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, SlotHours: 1,
	}
	ev := passingEval(1, 1000, base)

	t.Run("fits_as_is_returns_unchanged_copy", func(t *testing.T) {
		out := CapQuoteToBudget(ev, base, 10_000, cfg, nil)
		if out == nil {
			t.Fatal("got nil, want a fitting quote")
		}
		if out.Qty != base.Qty || out.Buy != base.Buy {
			t.Errorf("got %+v, want unchanged %+v", *out, base)
		}
	})

	t.Run("budget_floors_toward_zero_not_away", func(t *testing.T) {
		// budget=999, buy=100 -> Python's 999 // 100 == 9 (floor), and Go's
		// int64 truncating division agrees here since both operands are
		// non-negative (see CapQuoteToBudget's doc comment).
		out := CapQuoteToBudget(ev, base, 999, cfg, nil)
		if out == nil {
			t.Fatal("got nil, want qty=9")
		}
		if out.Qty != 9 {
			t.Errorf("Qty: got %d want 9", out.Qty)
		}
	})

	t.Run("budget_exact_multiple_no_remainder_loss", func(t *testing.T) {
		out := CapQuoteToBudget(ev, base, 1000, cfg, nil) // 1000/100 == 10 exactly
		if out == nil || out.Qty != 10 {
			t.Fatalf("got %+v, want qty=10", out)
		}
	})

	t.Run("budget_just_below_one_unit_returns_nil", func(t *testing.T) {
		// 99 // 100 == 0 -> qty < 1 -> nil (doesn't fit at all).
		out := CapQuoteToBudget(ev, base, 99, cfg, nil)
		if out != nil {
			t.Errorf("got %+v, want nil", *out)
		}
	})

	t.Run("limit_below_one_returns_nil", func(t *testing.T) {
		zero := int64(0)
		out := CapQuoteToBudget(ev, base, 10_000, cfg, &zero)
		if out != nil {
			t.Errorf("got %+v, want nil (limit < 1)", *out)
		}
	})

	t.Run("limit_caps_qty_down", func(t *testing.T) {
		five := int64(5)
		out := CapQuoteToBudget(ev, base, 10_000, cfg, &five)
		if out == nil || out.Qty != 5 {
			t.Fatalf("got %+v, want qty=5", out)
		}
	})

	t.Run("scaled_down_quote_rechecked_against_cycle_profit_floor", func(t *testing.T) {
		// CycleProfit(limit) = min(limit, FullFlow) * NetUnit * LCB*LCB, and
		// FullFlow is untouched by scaling -- only a LIMIT-driven scale-down
		// (not a budget-driven one) can actually change it, since budget
		// scaling only ever touches Qty. A tiny limit forces
		// min(limit=1, FullFlow=1000) = 1, collapsing cycle profit to
		// ~1*10*LCB*LCB ~= 10, which fails a 9000 floor.
		strict := &config.Config{MinProfitPerSlot: 9000}
		one := int64(1)
		out := CapQuoteToBudget(ev, base, 10_000, strict, &one)
		if out != nil {
			t.Errorf("got %+v, want nil (limit=1 collapses cycle profit below the 9000 floor)", *out)
		}
		// The same strict floor does NOT reject a quote that never needed
		// scaling at all (capped stays false, so the recheck never runs) --
		// proving the recheck is keyed on whether scaling happened, not
		// on the floor alone.
		outFull := CapQuoteToBudget(ev, base, 10_000, strict, nil)
		if outFull == nil {
			t.Error("got nil, want the full (uncapped) quote through untouched")
		}
	})
}

func TestAllocateOrdersByScoreAndAppliesGoldCapFirst(t *testing.T) {
	cfg := &config.Config{AvailableGold: 1000, MinProfitPerSlot: 0}

	// Item A: high full-limit score but only affordable at a small qty given
	// the shared budget -- demoted below B once the gold cap applies.
	evA := passingEval(1, 1_000_000, Quote{
		Buy: 500, Sell: 600, NetUnit: 100, Qty: 1_000_000, FullFlow: 1_000_000,
		PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, SlotHours: 1,
	})
	// Item B: cheap and fully affordable within the budget.
	evB := passingEval(2, 1_000_000, Quote{
		Buy: 10, Sell: 20, NetUnit: 10, Qty: 1_000_000, FullFlow: 1_000_000,
		PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, SlotHours: 1,
	})
	// Item C fails its own checks -> must never appear in the output.
	evC := rejectedEval(3, 100, Quote{Buy: 1, Sell: 2, NetUnit: 1, Qty: 100, FullFlow: 100,
		PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, SlotHours: 1})
	// Item D has no Best at all (evaluate() never found a positive-net quote).
	evD := Evaluation{Item: ItemMeta{ID: 4, Limit: 100}, Checks: []Check{{Name: "positive_net", Passed: false}}}

	picks := Allocate([]Evaluation{evA, evB, evC, evD}, cfg, nil)

	if len(picks) != 2 {
		t.Fatalf("got %d picks, want 2 (rejected/no-Best items must be excluded): %+v", len(picks), picks)
	}
	// B: budget=1000, buy=10 -> qty=100, EProfit ~ 10*100 = 1000, SlotHours=1 -> Score ~1000.
	// A: budget=1000, buy=500 -> qty=2,  EProfit ~ 100*2 = 200,  SlotHours=1 -> Score ~200.
	if picks[0].Eval.Item.ID != 2 {
		t.Errorf("picks[0]: got item %d, want item 2 (B ranks above A once gold-capped)", picks[0].Eval.Item.ID)
	}
	if picks[1].Eval.Item.ID != 1 {
		t.Errorf("picks[1]: got item %d, want item 1", picks[1].Eval.Item.ID)
	}
	if picks[0].Quote.Score() <= picks[1].Quote.Score() {
		t.Errorf("picks not sorted descending by Score: %v then %v", picks[0].Quote.Score(), picks[1].Quote.Score())
	}
}

func TestAllocateLiveZeroGoldAndZeroSlots(t *testing.T) {
	cfg := &config.Config{AvailableGold: 50_000_000, MinProfitPerSlot: 0}
	ev := passingEval(1, 1000, Quote{
		Buy: 100, Sell: 110, NetUnit: 10, Qty: 100, FullFlow: 1000,
		PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, SlotHours: 1,
	})

	t.Run("zero_remaining_gold_picks_nothing", func(t *testing.T) {
		picks := AllocateLive([]Evaluation{ev}, cfg, 0, 8, nil)
		if len(picks) != 0 {
			t.Errorf("got %d picks, want 0", len(picks))
		}
	})

	t.Run("zero_remaining_slots_picks_nothing", func(t *testing.T) {
		picks := AllocateLive([]Evaluation{ev}, cfg, 1_000_000, 0, nil)
		if len(picks) != 0 {
			t.Errorf("got %d picks, want 0", len(picks))
		}
	})

	t.Run("stops_once_slots_exhausted_even_with_gold_left", func(t *testing.T) {
		ev2 := passingEval(2, 1000, Quote{
			Buy: 100, Sell: 110, NetUnit: 10, Qty: 100, FullFlow: 1000,
			PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, SlotHours: 1,
		})
		picks := AllocateLive([]Evaluation{ev, ev2}, cfg, 1_000_000, 1, nil)
		if len(picks) != 1 {
			t.Fatalf("got %d picks, want exactly 1 (remainingSlots=1)", len(picks))
		}
	})

	t.Run("recent_buys_caps_remaining_limit_to_zero", func(t *testing.T) {
		recentBuys := map[int64]int64{1: 1000} // already bought the full limit
		picks := AllocateLive([]Evaluation{ev}, cfg, 1_000_000, 8, recentBuys)
		if len(picks) != 0 {
			t.Errorf("got %d picks, want 0 (limit-recentBuys == 0 -> CapQuoteToBudget returns nil)", len(picks))
		}
	})

	t.Run("cfg_is_never_mutated", func(t *testing.T) {
		before := cfg.AvailableGold
		AllocateLive([]Evaluation{ev}, cfg, 1, 8, nil)
		if cfg.AvailableGold != before {
			t.Errorf("cfg.AvailableGold mutated: got %d want %d", cfg.AvailableGold, before)
		}
	})
}
