package evaluate

import (
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/preferences"
)

// nearCertain is an Estimate whose LCB is extremely close to 1.0 (but not
// exactly, since WilsonLowerBound(1, n, z) < 1 for any finite n) -- used so
// CapQuoteToBudget/Allocate test cases can reason about EProfit/CycleProfit
// with simple round numbers instead of fighting Wilson-bound arithmetic.
var nearCertain = estimators.Estimate{P: 1.0, NEff: 1e12}

// abundantFill is a fill ladder deep enough to supply any order these
// tests place, so Units() is exactly Qty and CycleProfit is exactly
// min(limit, FullFlow). The saturation the ladder exists to model is
// tested against the canonical simulator in internal/estimators; here it
// would only obscure the allocation arithmetic under test.
//
// A Quote needs one of these on BOTH legs. Leaving SellFill zero does not
// mean "assume it sells" — it means "no conditioning start ever sold", so
// the whole position marks out and every quote prices as a loss. That is
// the intended conservative reading of no evidence, and it is why these
// tests set both ladders explicitly rather than relying on a zero value.
func abundantFill() estimators.FillLadder {
	c := make([]float64, estimators.FillLadderPoints)
	for i := range c {
		c[i] = 1e9
	}
	return estimators.FillLadder{Captured: c}
}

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
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
	}
	ev := passingEval(1, 1000, base)

	t.Run("fits_as_is_returns_unchanged_copy", func(t *testing.T) {
		out := CapQuoteToBudget(ev, base, 10_000, ConfigProfile(cfg), nil)
		if out == nil {
			t.Fatal("got nil, want a fitting quote")
		}
		if out.Qty != base.Qty || out.Buy != base.Buy {
			t.Errorf("got %+v, want unchanged %+v", *out, base)
		}
	})

	t.Run("budget_floors_toward_zero_not_away", func(t *testing.T) {
		// budget=999, buy=100 -> floor(999/100) == 9, and Go's int64
		// truncating division agrees here since both operands are
		// non-negative (see CapQuoteToBudget's doc comment).
		out := CapQuoteToBudget(ev, base, 999, ConfigProfile(cfg), nil)
		if out == nil {
			t.Fatal("got nil, want qty=9")
		}
		if out.Qty != 9 {
			t.Errorf("Qty: got %d want 9", out.Qty)
		}
	})

	t.Run("budget_exact_multiple_no_remainder_loss", func(t *testing.T) {
		out := CapQuoteToBudget(ev, base, 1000, ConfigProfile(cfg), nil) // 1000/100 == 10 exactly
		if out == nil || out.Qty != 10 {
			t.Fatalf("got %+v, want qty=10", out)
		}
	})

	t.Run("budget_just_below_one_unit_returns_nil", func(t *testing.T) {
		// 99 // 100 == 0 -> qty < 1 -> nil (doesn't fit at all).
		out := CapQuoteToBudget(ev, base, 99, ConfigProfile(cfg), nil)
		if out != nil {
			t.Errorf("got %+v, want nil", *out)
		}
	})

	t.Run("limit_below_one_returns_nil", func(t *testing.T) {
		zero := int64(0)
		out := CapQuoteToBudget(ev, base, 10_000, ConfigProfile(cfg), &zero)
		if out != nil {
			t.Errorf("got %+v, want nil (limit < 1)", *out)
		}
	})

	t.Run("limit_caps_qty_down", func(t *testing.T) {
		five := int64(5)
		out := CapQuoteToBudget(ev, base, 10_000, ConfigProfile(cfg), &five)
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
		out := CapQuoteToBudget(ev, base, 10_000, ConfigProfile(strict), &one)
		if out != nil {
			t.Errorf("got %+v, want nil (limit=1 collapses cycle profit below the 9000 floor)", *out)
		}
		// The same strict floor does NOT reject a quote that never needed
		// scaling at all (capped stays false, so the recheck never runs) --
		// proving the recheck is keyed on whether scaling happened, not
		// on the floor alone.
		outFull := CapQuoteToBudget(ev, base, 10_000, ConfigProfile(strict), nil)
		if outFull == nil {
			t.Error("got nil, want the full (uncapped) quote through untouched")
		}
	})
}

func TestAllocationUsesPersonalProfitFloorAfterCap(t *testing.T) {
	base := Quote{
		Buy: 100, Sell: 110, NetUnit: 10, Qty: 20, FullFlow: 1000,
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain,
		RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
	}
	global := passingEval(1, 1000, base)
	global.Checks = []Check{MinProfitCheck(base, global.Item.Limit, GlobalAdmissionProfile())}
	remaining := int64(1)
	for _, tc := range []struct {
		name            string
		deploymentFloor int64
		personalFloor   int64
		wantCappedPick  bool
	}{
		{"personal floor admits cap", 9000, 5, true},
		{"personal floor rejects cap", 0, 9000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{AvailableGold: 10_000, MinProfitPerSlot: tc.deploymentFloor}
			prefs := preferences.FallbackTemplate()
			prefs.MinProfitPerSlot = tc.personalFloor
			profile, err := PersonalProfile(prefs)
			if err != nil {
				t.Fatal(err)
			}
			ev := ApplyProfile(global, profile)
			if ev.Rejected() != nil {
				t.Fatalf("uncapped personal evaluation rejected: %v", *ev.Rejected())
			}
			if got := CapQuoteToBudget(ev, base, cfg.AvailableGold, profile, &remaining); (got != nil) != tc.wantCappedPick {
				t.Errorf("direct cap: got %+v, want accepted=%v", got, tc.wantCappedPick)
			}
			recentBuys := map[int64]int64{ev.Item.ID: ev.Item.Limit - remaining}
			if got := Allocate([]Evaluation{ev}, cfg, profile, recentBuys); (len(got) == 1) != tc.wantCappedPick {
				t.Errorf("browse picks: got %d, want accepted=%v", len(got), tc.wantCappedPick)
			}
			if got := AllocateLive([]Evaluation{ev}, cfg, profile, cfg.AvailableGold, 1, recentBuys); (len(got) == 1) != tc.wantCappedPick {
				t.Errorf("live picks: got %d, want accepted=%v", len(got), tc.wantCappedPick)
			}
		})
	}
}

func TestAllocateOrdersByScoreAndAppliesGoldCapFirst(t *testing.T) {
	cfg := &config.Config{AvailableGold: 1000, MinProfitPerSlot: 0}

	// Item A: high full-limit score but only affordable at a small qty given
	// the shared budget -- demoted below B once the gold cap applies.
	evA := passingEval(1, 1_000_000, Quote{
		Buy: 500, Sell: 600, NetUnit: 100, Qty: 1_000_000, FullFlow: 1_000_000,
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
	})
	// Item B: cheap and fully affordable within the budget.
	evB := passingEval(2, 1_000_000, Quote{
		Buy: 10, Sell: 20, NetUnit: 10, Qty: 1_000_000, FullFlow: 1_000_000,
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
	})
	// Item C fails its own checks -> must never appear in the output.
	evC := rejectedEval(3, 100, Quote{Buy: 1, Sell: 2, NetUnit: 1, Qty: 100, FullFlow: 100,
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5})
	// Item D has no Best at all (evaluate() never found a positive-net quote).
	evD := Evaluation{Item: ItemMeta{ID: 4, Limit: 100}, Checks: []Check{{Name: "positive_net", Passed: false}}}

	picks := Allocate([]Evaluation{evA, evB, evC, evD}, cfg, ConfigProfile(cfg), nil)

	if len(picks) != 2 {
		t.Fatalf("got %d picks, want 2 (rejected/no-Best items must be excluded): %+v", len(picks), picks)
	}
	// B: budget=1000, buy=10 -> qty=100, EProfit ~ 10*100 = 1000, slot hours=1 -> Score ~1000.
	// A: budget=1000, buy=500 -> qty=2,  EProfit ~ 100*2 = 200,  slot hours=1 -> Score ~200.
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
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
	})

	t.Run("zero_remaining_gold_picks_nothing", func(t *testing.T) {
		picks := AllocateLive([]Evaluation{ev}, cfg, ConfigProfile(cfg), 0, 8, nil)
		if len(picks) != 0 {
			t.Errorf("got %d picks, want 0", len(picks))
		}
	})

	t.Run("zero_remaining_slots_picks_nothing", func(t *testing.T) {
		picks := AllocateLive([]Evaluation{ev}, cfg, ConfigProfile(cfg), 1_000_000, 0, nil)
		if len(picks) != 0 {
			t.Errorf("got %d picks, want 0", len(picks))
		}
	})

	t.Run("stops_once_slots_exhausted_even_with_gold_left", func(t *testing.T) {
		ev2 := passingEval(2, 1000, Quote{
			Buy: 100, Sell: 110, NetUnit: 10, Qty: 100, FullFlow: 1000,
			Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
		})
		picks := AllocateLive([]Evaluation{ev, ev2}, cfg, ConfigProfile(cfg), 1_000_000, 1, nil)
		if len(picks) != 1 {
			t.Fatalf("got %d picks, want exactly 1 (remainingSlots=1)", len(picks))
		}
	})

	t.Run("recent_buys_caps_remaining_limit_to_zero", func(t *testing.T) {
		recentBuys := map[int64]int64{1: 1000} // already bought the full limit
		picks := AllocateLive([]Evaluation{ev}, cfg, ConfigProfile(cfg), 1_000_000, 8, recentBuys)
		if len(picks) != 0 {
			t.Errorf("got %d picks, want 0 (limit-recentBuys == 0 -> CapQuoteToBudget returns nil)", len(picks))
		}
	})

	t.Run("cfg_is_never_mutated", func(t *testing.T) {
		before := cfg.AvailableGold
		AllocateLive([]Evaluation{ev}, cfg, ConfigProfile(cfg), 1, 8, nil)
		if cfg.AvailableGold != before {
			t.Errorf("cfg.AvailableGold mutated: got %d want %d", cfg.AvailableGold, before)
		}
	})
}

func TestAllocateLiveFallsThroughToARecappedLaterCandidate(t *testing.T) {
	cfg := &config.Config{AvailableGold: 1_500, MinProfitPerSlot: 0}
	first := passingEval(1, 1_000, Quote{
		Buy: 10, Sell: 21, NetUnit: 10, Qty: 100, FullFlow: 1_000,
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain,
		RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
	})
	later := passingEval(2, 1_000, Quote{
		Buy: 100, Sell: 102, NetUnit: 1, Qty: 100, FullFlow: 1_000,
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain,
		RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
	})

	picks := AllocateLive([]Evaluation{first, later}, cfg, ConfigProfile(cfg), 1_500, 2, nil)
	if len(picks) != 2 {
		t.Fatalf("got %d picks, want both candidates after fallthrough: %+v", len(picks), picks)
	}
	if picks[0].Eval.Item.ID != 1 || picks[0].Quote.Qty != 100 {
		t.Errorf("first pick = item %d qty %d, want item 1 qty 100", picks[0].Eval.Item.ID, picks[0].Quote.Qty)
	}
	if picks[1].Eval.Item.ID != 2 || picks[1].Quote.Qty != 5 {
		t.Errorf("later pick = item %d qty %d, want item 2 recapped to qty 5", picks[1].Eval.Item.ID, picks[1].Quote.Qty)
	}
	if spent := int64(picks[0].Quote.Buy*picks[0].Quote.Qty + picks[1].Quote.Buy*picks[1].Quote.Qty); spent != 1_500 {
		t.Errorf("selected capital=%d, want 1500", spent)
	}
}

// TestCapQuoteToBudgetRederivesScore pins the invariant order sizing breaks
// on purpose.
//
// EProfit was exactly linear in Qty and SlotHours was Qty-independent, so
// a budget-capped quote's Score could be reasoned about as the uncapped
// one scaled down. It cannot any more: a smaller order buys a larger
// FRACTION of what it asked for and fills faster. This asserts the capped
// quote's score is what its own fields say it is, and that it is strictly
// better than the proportional scaling the old invariant would predict.
func TestCapQuoteToBudgetRederivesScore(t *testing.T) {
	cfg := &config.Config{MinProfitPerSlot: 0}

	// A fill ladder with real spread, so Units() saturates rather than
	// tracking Qty one-for-one: half the historical starts supply 200
	// units, half supply 20.
	captured := make([]float64, estimators.FillLadderPoints)
	for i := range captured {
		if i < len(captured)/2 {
			captured[i] = 20
		} else {
			captured[i] = 200
		}
	}
	fast, slow := 0.25, 1.5
	base := Quote{
		Buy: 100, Sell: 130, NetUnit: 25, Qty: 200,
		Fill: estimators.FillLadder{Captured: captured},
		// The BUY side is the saturating one under test here; the sell side
		// is deliberately abundant so it cannot be the binding constraint.
		SellFill: abundantFill(),
		PBuy:     nearCertain, RT: estimators.RoundTripResult{Est: nearCertain},
		HorizonH: 2, SellWindowH: 1,
		FillH: &slow,
	}
	ev := passingEval(1, 1000, base)

	// Budget for 20 units only.
	out := CapQuoteToBudget(ev, base, 2_000, ConfigProfile(cfg), nil)
	if out == nil {
		t.Fatal("got nil, want a capped quote")
	}
	if out.Qty != 20 {
		t.Fatalf("Qty: got %d want 20", out.Qty)
	}

	// The capped quote's Score is its own fields' arithmetic, not a cached
	// or scaled number.
	if got, want := out.Score(), out.EProfit()/out.SlotHours(); got != want {
		t.Errorf("Score %v is not EProfit/SlotHours %v", got, want)
	}
	// Units saturate: the full order expects less than its 200 units,
	// while the capped one expects all 20.
	if base.Units() >= float64(base.Qty) {
		t.Errorf("fixture is not saturating: 200 units expects %v", base.Units())
	}
	if out.Units() != 20 {
		t.Errorf("capped order expects %v of 20 units, want all of them", out.Units())
	}
	// And so the capped score beats the proportional scaling the old
	// invariant would have predicted.
	scaled := base.Score() * float64(out.Qty) / float64(base.Qty)
	if out.Score() <= scaled {
		t.Errorf("capped score %v did not beat the proportionally scaled %v — "+
			"the saturation the cap escapes is not showing up", out.Score(), scaled)
	}

	// The fill TIME is deliberately carried over unchanged from the larger
	// order, which over-charges the capped one's slot. Pin the direction
	// so a future change that starts re-deriving it is a visible decision
	// rather than a silent one.
	if out.FillH == nil || *out.FillH != slow {
		t.Errorf("capped quote's FillH = %v, want the original order's %v (conservative)", out.FillH, slow)
	}
	_ = fast
}

// Ranking scores each capped Quote once and sorts on that stored score; a
// stable sort is the only tie-break, so equal scores keep their input order
// through both Allocate and AllocateLive's walk over its ranking.
func TestAllocateKeepsInputOrderForTiedScores(t *testing.T) {
	cfg := &config.Config{AvailableGold: 1_000_000, MinProfitPerSlot: 0}
	quote := func(net float64) Quote {
		return Quote{
			Buy: 10, Sell: 10 + int(net), NetUnit: net, Qty: 100, FullFlow: 1000,
			Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain, RT: estimators.RoundTripResult{Est: nearCertain}, HorizonH: 0.5, SellWindowH: 0.5,
		}
	}
	// Enough ties that an unstable sort would reorder them: small inputs
	// fall back to insertion sort, which happens to be stable.
	var evals []Evaluation
	want := []int64{1000}
	for i := range int64(40) {
		id := (i*17)%40 + 1
		evals = append(evals, passingEval(id, 1000, quote(10)))
		want = append(want, id)
		if i == 20 {
			evals = append(evals, passingEval(1000, 1000, quote(20)))
		}
	}

	ids := func(picks []Pick) []int64 {
		out := make([]int64, len(picks))
		for i, p := range picks {
			out[i] = p.Eval.Item.ID
		}
		return out
	}
	check := func(name string, got []int64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: got %v, want %v (tied scores must keep input order)", name, got, want)
			}
		}
	}
	check("Allocate", ids(Allocate(evals, cfg, ConfigProfile(cfg), nil)))
	check("AllocateLive", ids(AllocateLive(evals, cfg, ConfigProfile(cfg), cfg.AvailableGold, len(evals), nil)))
}
