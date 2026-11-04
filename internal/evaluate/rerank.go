package evaluate

import "slices"

// Capacity reasons a research live allocation records: the Personal
// constraints that made a candidate's plan smaller than its proposal, or
// left it out. They say why this Character cannot take the whole Quote,
// never whether the Quote is good; that is a check's rejection, and an
// item a check rejected never reaches allocation. Production's Quote names
// the same constraints in capacity_reasons; there the Buy limit is an
// estimate, here the replay's own ledger.
const (
	CapacitySlots    = "slots"
	CapacityGold     = "gold"
	CapacityBuyLimit = "buy_limit"
)

// Allocation is one Personal context's live allocation together with its
// Capacity account.
type Allocation struct {
	// Picks are in the order they were made.
	Picks []Pick
	// Capacity names, by item, every Capacity reason that changed an
	// eligible candidate's plan, in the order slots, gold, buy_limit: for a
	// Pick, why it is smaller than its proposal, or under
	// feasible-alternatives why its Best or the alternative placed did not
	// fit whole; for a candidate never picked, every constraint that left
	// its Best out when the walk ended. An item absent here was picked
	// whole. Nil on the control, which keeps no
	// such account.
	Capacity map[int64][]string
	// Alternative is, by item, the 1-based rank in its Evaluation's
	// Alternatives.Retained of the alternative each Pick placed. Nil unless
	// the Evaluations keep alternatives (feasible-alternatives).
	Alternative map[int64]int
}

// AllocatePersonalExperiment is AllocatePersonal under exp. Every arm but
// live-rerank and feasible-alternatives allocates exactly as the control
// does.
func AllocatePersonalExperiment(exp Experiment, evals []Evaluation, profile Profile, c PersonalContext) Allocation {
	d, ok := lookupExperiment(exp.name)
	if !ok || !d.rerankLive {
		return Allocation{Picks: AllocatePersonal(evals, profile, c)}
	}
	var o evalOpts
	d.apply(&o, exp.params)
	return allocateReranked(eligible(evals, c), profile, c.Gold, c.Slots, c.RecentBuys, o.alternatives)
}

// allocateReranked is the live-rerank experiment's walk. AllocateLive ranks
// every candidate once, against the whole balance, and then shrinks each
// pick in that order to what is left, so a candidate an earlier pick cut
// down keeps its original place. Here every pick is the best Score among
// the remaining candidates at the size each can still take — the gold left,
// its remaining Buy limit — with each capped Quote re-read at that size
// (CapQuoteToBudget, Quote.resized). The price grid and each item's
// proposal are Evaluate's and never move; only the quantity does.
//
// Ties keep input order, as AllocateLive's stable sort does.
//
// With alternatives (feasible-alternatives) a candidate is every Retained
// alternative of an item rather than its Best alone, each capped the same
// way, and each item offers the one it prefers (see the loop): a pick
// places at most one alternative of one item and removes the item, so no
// item gets two Offers, and the gold, Slots and Buy limit it consumes are
// gone for every later pick. This is a greedy walk over a bounded set, not
// a search: it is not globally optimal, since a pick that scores best now
// can spend the gold two later picks would have used better together.
func allocateReranked(evals []Evaluation, profile Profile, gold int64, slots int, recentBuys map[int64]int64, alternatives bool) Allocation {
	out := Allocation{Capacity: map[int64][]string{}}
	limitOf := func(ev Evaluation) int64 {
		if recentBuys == nil {
			return ev.Item.Limit
		}
		return RemainingBuyLimit(ev.Item.Limit, recentBuys[ev.Item.ID])
	}
	proposals := func(ev Evaluation) []Quote {
		if alternatives {
			return retainedQuotes(ev)
		}
		return []Quote{*ev.Best}
	}
	remaining := append([]Evaluation(nil), evals...)
	for slots > 0 && len(remaining) > 0 {
		best, bestAt, bestAlt := (*Quote)(nil), -1, 0
		for i, ev := range remaining {
			lim := limitOf(ev)
			// The item's own choice first: a lower-ranked alternative
			// displaces a higher-ranked one only by more than the size
			// search's band, as a larger size displaces a smaller one there,
			// so a cap cannot trade the search's choice for noise.
			var own *Quote
			ownAlt := 0
			for k, prop := range proposals(ev) {
				q := CapQuoteToBudget(ev, prop, gold, profile, &lim)
				if q != nil && (own == nil || q.Score() > requiredGain(own.Score())) {
					own, ownAlt = q, k
				}
			}
			if own != nil && (best == nil || own.Score() > best.Score()) {
				best, bestAt, bestAlt = own, i, ownAlt
			}
		}
		if best == nil {
			break
		}
		ev := remaining[bestAt]
		// The item's Best is what a placed plan is smaller than or traded
		// away from, and the alternative placed may have been capped too.
		reasons := mergeReasons(capacityReasons(*ev.Best, gold, limitOf(ev), false),
			capacityReasons(proposals(ev)[bestAlt], gold, limitOf(ev), false))
		if len(reasons) > 0 {
			out.Capacity[ev.Item.ID] = reasons
		}
		if alternatives {
			if out.Alternative == nil {
				out.Alternative = map[int64]int{}
			}
			out.Alternative[ev.Item.ID] = bestAlt + 1
		}
		out.Picks = append(out.Picks, Pick{Eval: ev, Quote: *best})
		gold -= int64(best.Buy) * int64(best.Qty)
		slots--
		remaining = append(remaining[:bestAt], remaining[bestAt+1:]...)
	}
	for _, ev := range remaining {
		out.Capacity[ev.Item.ID] = capacityReasons(*ev.Best, gold, limitOf(ev), slots <= 0)
	}
	return out
}

// retainedQuotes are the plans live allocation may place for ev under
// feasible-alternatives: its Retained alternatives, best first, or its
// Best alone when it keeps none.
func retainedQuotes(ev Evaluation) []Quote {
	if set := ev.Alternatives; set != nil && len(set.Retained) > 0 {
		out := make([]Quote, len(set.Retained))
		for i, a := range set.Retained {
			out[i] = a.Quote
		}
		return out
	}
	return []Quote{*ev.Best}
}

// mergeReasons is the union of two Capacity accounts, in the order slots,
// gold, buy_limit.
func mergeReasons(a, b []string) []string {
	var out []string
	for _, r := range []string{CapacitySlots, CapacityGold, CapacityBuyLimit} {
		if slices.Contains(a, r) || slices.Contains(b, r) {
			out = append(out, r)
		}
	}
	return out
}

// capacityReasons names what binds proposal against gold, a remaining Buy
// limit and, when noSlot, no free Slot. The two caps are applied in
// CapQuoteToBudget's order, so gold is named only when it binds below
// what the Buy limit already left: a cap that changed nothing is not a
// reason.
func capacityReasons(proposal Quote, gold, limit int64, noSlot bool) []string {
	var out []string
	if noSlot {
		out = append(out, CapacitySlots)
	}
	qty := int64(proposal.Qty)
	limited := limit < qty
	if limited {
		qty = max(limit, 0)
	}
	if int64(proposal.Buy)*qty > gold {
		out = append(out, CapacityGold)
	}
	if limited {
		out = append(out, CapacityBuyLimit)
	}
	return out
}
