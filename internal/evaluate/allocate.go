package evaluate

import (
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
)

// Pick pairs an Evaluation with the Quote Allocate/AllocateLive chose for
// it — the item->quote linkage is part of the return, so callers never
// re-pair by identity or value.
type Pick struct {
	Eval  Evaluation
	Quote Quote
}

// RemainingBuyLimit is the purchasable quantity left in the rolling GE
// window. Compare before subtracting so even a count larger than the JSON
// safe-integer limit cannot underflow or produce a negative capacity.
func RemainingBuyLimit(limit, bought int64) int64 {
	if limit <= 0 || bought >= limit {
		return 0
	}
	if bought <= 0 {
		return limit
	}
	return limit - bought
}

// CapQuoteToBudget caps quote down to fit budget gold AND limit units if
// needed, re-checking the per-cycle min_profit_per_slot floor
// (Quote.CycleProfit, evaluated against limit) after any cap — that floor
// judges the item's cycle capacity, not the capped qty, so it must be
// re-derived from the capped copy, not the input.
//
// "Caps" and not "scales": the capped copy's Score() is RE-DERIVED from
// the new Qty, not scaled from the old one. It used to be safe to think of
// this as scaling, because expected profit was exactly linear in Qty and
// the slot cost did not depend on Qty at all, so halving Qty halved the
// score. Neither holds now. A smaller order buys a LARGER fraction of what
// it asked for (Quote.Units reads the fill ladder, which saturates) and
// fills FASTER (Quote.SlotHours reads the fill time at that size), so a
// capped quote's gp/slot-hour is generally HIGHER than a proportional
// scaling would predict. Nothing here has to do the re-derivation by hand
// — Units() and SlotHours() are methods over the stored inputs, and the
// only requirement is that no caller cache a score across a Qty change.
// TestCapQuoteToBudgetRederivesScore pins that. One input is still fixed
// at the uncapped size on the control: FillH, so a capped copy is charged
// the larger order's buy-leg time. Under the live-rerank experiment the
// quote carries its curves and the cap re-reads it (Quote.resized).
//
// limit nil means "use ev.Item.Limit" (the item's full static buy limit) —
// a no-op for existing callers, since quote.Qty is already <=
// ev.Item.Limit by construction (SizeQty caps it upstream in Evaluate).
// Live callers pass the operator's REMAINING buy-limit capacity (full
// limit minus units already bought in the trailing 4h window), so a
// suggestion never exceeds what the GE will actually still let them buy.
//
// Returns a scaled COPY of quote (never mutates the input) if it needs
// scaling and the scaled-down quote still clears the cycle-profit floor.
// Returns nil if it doesn't fit at all (scales to qty < 1) or the
// scaled-down quote fails the recheck. Returns a copy of quote unchanged
// if it already fits both budget and limit.
//
// Shared by Allocate (per-row cap vs the full budget) and AllocateLive
// (per-row cap vs a running live balance) — one cap-then-recheck rule, not
// two copies of it.
func CapQuoteToBudget(ev Evaluation, quote Quote, budget int64, profile Profile, limit *int64) *Quote {
	lim := ev.Item.Limit
	if limit != nil {
		lim = *limit
	}
	qty := int64(quote.Qty)
	capped := false

	if qty > lim {
		if lim < 1 {
			return nil
		}
		qty = lim
		capped = true
	}
	if int64(quote.Buy)*qty > budget {
		var newQty int64
		if quote.Buy > 0 {
			// budget and quote.Buy are both non-negative here, so Go's
			// truncating integer division is equivalent to floor division.
			newQty = budget / int64(quote.Buy)
		}
		if newQty < 1 {
			return nil
		}
		qty = newQty
		capped = true
	}
	out := quote
	if capped {
		out = quote.resized(int(qty))
		if !MinProfitCheck(out, lim, profile).Passed {
			return nil
		}
	}
	return &out
}

// Allocate ranks passing items by gp/slot-hour, sizing each independently
// against the FULL cfg.AvailableGold.
//
// This is a *browse leaderboard*, not a joint slot allocation: every row
// is sized against the full available gold as if it were the only trade,
// so one item's capital is never subtracted from another's. The operator
// reads the ranked list and picks which rows to actually run. Consequences
// vs a greedy joint allocator: no cross-item budget deduction (rows are
// never dropped because an earlier, pricier pick "spent" the gold); no
// slot cap or category diversification cap (the caller truncates to a
// shortlist size); the only gold constraint is per-item — a single row
// can't cost more than AvailableGold, so Qty is scaled down via
// CapQuoteToBudget when the full participation-sized order won't fit.
//
// recentBuys (item id -> units already bought in the trailing 4h window)
// may be nil — the browse leaderboard's own hypothetical "if this were
// your only trade" view, sized to the item's FULL buy limit regardless of
// what was actually bought recently, same as it already ignores current
// gold/slots. Live callers (AllocateLive) pass real recent-purchase data
// so each row's buy-limit cap reflects what's ACTUALLY still purchasable.
//
// The returned Picks are ordered by Quote.Score() descending, using a
// STABLE sort: nothing in this package's callers relies on tie order beyond
// "whatever the input order was", so sort.Stable alone (no extra
// tie-break) is correct.
func Allocate(evals []Evaluation, cfg *config.Config, profile Profile, recentBuys map[int64]int64) []Pick {
	budget := cfg.AvailableGold
	var picked []Pick
	var scores []float64

	// Apply the per-item gold cap FIRST, then rank — so the leaderboard is
	// ordered by the gp/slot-hour actually realizable with the available
	// gold, not by the (larger) full-buy-limit score. An expensive item
	// only partly affordable is correctly demoted below a cheaper one that
	// can be fully deployed into. The capped quote's Score() is recomputed
	// from its own Qty rather than scaled from the uncapped one — see
	// CapQuoteToBudget on why that distinction now matters.
	for _, ev := range evals {
		if ev.Rejected() != nil || ev.Best == nil {
			continue
		}
		var limit *int64
		if recentBuys != nil {
			l := RemainingBuyLimit(ev.Item.Limit, recentBuys[ev.Item.ID])
			limit = &l
		}
		out := CapQuoteToBudget(ev, *ev.Best, budget, profile, limit)
		if out == nil {
			continue
		}
		picked = append(picked, Pick{Eval: ev, Quote: *out})
		scores = append(scores, out.Score())
	}

	sort.Stable(picksByScore{picks: picked, scores: scores})
	return picked
}

// picksByScore ranks Picks by scores, each capped Quote's Score() worked
// out once, so the sort reads stored values instead of re-deriving both
// sides' scores from their fill ladders on every comparison. It exists only
// for Allocate's sort, so no score outlives a later Qty change (AllocateLive
// re-caps a row to its running balance and scores the result afresh).
type picksByScore struct {
	picks  []Pick
	scores []float64
}

func (s picksByScore) Len() int           { return len(s.picks) }
func (s picksByScore) Less(i, j int) bool { return s.scores[i] > s.scores[j] }
func (s picksByScore) Swap(i, j int) {
	s.picks[i], s.picks[j] = s.picks[j], s.picks[i]
	s.scores[i], s.scores[j] = s.scores[j], s.scores[i]
}

// AllocateLive is session mode: a real shopping list sized to fit TOGETHER
// in what's actually left right now, for a workflow of walking down the
// list placing trades one at a time.
//
// Allocate (the historical CLI output) is deliberately a *browse*
// leaderboard: every row sized independently against the full budget, with
// no cross-item deduction, because a joint allocator that depletes gold
// across rows starves out good-but-not-top-ranked items from view. That
// failure mode is exactly the DESIRED behaviour here: the operator is
// actively spending real gold and filling real slots as they go, so row 5
// should reflect what's actually still affordable after rows 1-4, not a
// hypothetical fresh budget.
//
// remainingGold/remainingSlots are the caller's LIVE numbers (e.g.
// cfg.AvailableGold/cfg.NSlots minus gold and slots already tied up in
// open GE offers) — resolved once, before scoring/ranking, so the whole
// shortlist reflects real capacity "from the beginning" rather than a
// post-hoc filter. cfg itself (and hence Allocate's browse-mode ranking of
// other callers) is never mutated: AllocateLive builds its own copy with
// AvailableGold overridden for the ranking pass only, and passes the
// ORIGINAL cfg to CapQuoteToBudget in its own walk-down loop.
// recentBuys additionally caps each row to the buy-limit capacity actually
// still available, passed straight through to Allocate so an item mostly
// already bought is correctly demoted, not just capped after the fact.
//
// AllocateLive ranks by the achievable score against
// remainingGold/recentBuys (Allocate's own per-item cap-then-rank logic,
// against the live budget instead of the full one), then walks that
// ranking top-down, deducting each pick's capital from a running gold
// balance and one slot from a running slot count, re-capping/dropping a
// row if it no longer fits what's left after earlier picks. Stops once
// slots or gold run out.
func AllocateLive(evals []Evaluation, cfg *config.Config, profile Profile, remainingGold int64, remainingSlots int, recentBuys map[int64]int64) []Pick {
	liveCfg := *cfg
	liveCfg.AvailableGold = remainingGold
	ranked := Allocate(evals, &liveCfg, profile, recentBuys)

	var picked []Pick
	gold := remainingGold
	slots := remainingSlots
	for _, r := range ranked {
		if slots <= 0 || gold <= 0 {
			break
		}
		var limit *int64
		if recentBuys != nil {
			l := RemainingBuyLimit(r.Eval.Item.Limit, recentBuys[r.Eval.Item.ID])
			limit = &l
		}
		out := CapQuoteToBudget(r.Eval, r.Quote, gold, profile, limit)
		if out == nil {
			continue
		}
		picked = append(picked, Pick{Eval: r.Eval, Quote: *out})
		gold -= int64(out.Buy) * int64(out.Qty)
		slots--
	}
	return picked
}
