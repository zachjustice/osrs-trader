package evaluate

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
	// Pick, why it is smaller than its proposal; for a candidate never
	// picked, every constraint that left it out when the walk ended. An
	// item absent here was picked whole. Nil on the control, which keeps no
	// such account.
	Capacity map[int64][]string
}

// AllocatePersonalExperiment is AllocatePersonal under exp. Every arm but
// live-rerank allocates exactly as the control does.
func AllocatePersonalExperiment(exp Experiment, evals []Evaluation, profile Profile, c PersonalContext) Allocation {
	if d, ok := lookupExperiment(exp.name); !ok || !d.rerankLive {
		return Allocation{Picks: AllocatePersonal(evals, profile, c)}
	}
	return allocateReranked(eligible(evals, c), profile, c.Gold, c.Slots, c.RecentBuys)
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
func allocateReranked(evals []Evaluation, profile Profile, gold int64, slots int, recentBuys map[int64]int64) Allocation {
	out := Allocation{Capacity: map[int64][]string{}}
	limitOf := func(ev Evaluation) int64 {
		if recentBuys == nil {
			return ev.Item.Limit
		}
		return RemainingBuyLimit(ev.Item.Limit, recentBuys[ev.Item.ID])
	}
	remaining := append([]Evaluation(nil), evals...)
	for slots > 0 && len(remaining) > 0 {
		best, bestAt := (*Quote)(nil), -1
		for i, ev := range remaining {
			lim := limitOf(ev)
			q := CapQuoteToBudget(ev, *ev.Best, gold, profile, &lim)
			if q != nil && (best == nil || q.Score() > best.Score()) {
				best, bestAt = q, i
			}
		}
		if best == nil {
			break
		}
		ev := remaining[bestAt]
		if reasons := capacityReasons(*ev.Best, gold, limitOf(ev), false); len(reasons) > 0 {
			out.Capacity[ev.Item.ID] = reasons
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
