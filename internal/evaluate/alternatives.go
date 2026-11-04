package evaluate

import "sort"

// AlternativeSet is the feasible-alternatives experiment's record of every
// price/size plan an item could be offered at, nil on every other arm.
//
// Every plan the price grid priced, at the size its search chose, and the
// same plan at the item's Buy limit are judged by the check table's Quote
// checks (quoteChecks) before anything is chosen. A plan that fails one is
// Infeasible; a feasible plan another feasible one dominates (dominates) is
// Dominated; the rest are Retained, best Score first, and the Evaluation's
// Best is Retained[0]. With nothing Retained, Best is the control's own
// highest-Score plan and the item is rejected by name, as on the control.
//
// The gold boundary, and the Buy limit a Character has left, are Personal,
// so a shared evaluation cannot hold them: live allocation reaches them by
// capping each Retained alternative (CapQuoteToBudget), re-reading the fill
// curves it already carries at the capped size. No market fitting reruns.
type AlternativeSet struct {
	// Priced is every plan quoteAt priced, at its searched size, in the
	// grid's order: what selection reads, kept so ApplyProfile can select
	// again under another profile without fitting anything.
	Priced     []Quote
	Retained   []Alternative
	Dominated  []Alternative
	Infeasible []Alternative
}

// Alternative is one price/size plan with its own Quote checks.
type Alternative struct {
	Quote  Quote
	Checks []Check
}

// Capital is the gold the alternative commits when placed whole.
func (a Alternative) Capital() int64 { return int64(a.Quote.Buy) * int64(a.Quote.Qty) }

// ResidualHolding is the alternative's residual-Holding risk: the cost, in
// gp, of the units it expects to have bought and still hold when the sell
// window closes.
func (a Alternative) ResidualHolding() float64 { return a.Quote.StuckUnits() * float64(a.Quote.Buy) }

// economics are the coordinates dominance compares: four the ticket names
// (profit, capital, Slot time, residual Holding) and two guards.
type economics struct {
	profit, slotH, residual float64
	capital                 int64
	// cycle is the min_profit check's cycle profit at the item's Buy limit.
	// A dominator must be no worse on it, so a Personal floor that removes
	// a dominator removes everything it dominated too: filtering by a
	// profile and pruning commute, and ApplyProfile's re-selection equals
	// an evaluation under that profile.
	cycle float64
	// score is the ranking objective. With non-negative profit the four
	// coordinates already imply it; with a negative one a shorter Slot
	// time lowers the Score, and the guard keeps the higher-Score plan.
	score float64
}

func economicsOf(q Quote, limit int64) economics {
	a := Alternative{Quote: q}
	return economics{
		profit: q.EProfit(), slotH: q.SlotHours(), residual: a.ResidualHolding(),
		capital: a.Capital(), cycle: q.CycleProfit(limit), score: q.Score(),
	}
}

// dominates reports whether a may prune b: no worse on every coordinate
// and strictly better on at least one of the four economic ones. Equal
// economics never prune, so two plans that differ only in price both stay.
func dominates(a, b economics) bool {
	if a.profit < b.profit || a.capital > b.capital || a.slotH > b.slotH || a.residual > b.residual ||
		a.cycle < b.cycle || a.score < b.score {
		return false
	}
	return a.profit > b.profit || a.capital < b.capital || a.slotH < b.slotH || a.residual < b.residual
}

// nonDominated is the indices of es no other element dominates, in order.
// Dominance is a strict partial order, so every pruned element has a
// retained dominator.
func nonDominated(es []economics) []int {
	var keep []int
	for i := range es {
		dominated := false
		for j := range es {
			if j != i && dominates(es[j], es[i]) {
				dominated = true
				break
			}
		}
		if !dominated {
			keep = append(keep, i)
		}
	}
	return keep
}

// feasibleAlternatives is selection: priced's plans and their Buy-limit
// boundaries, judged by the Quote checks under profile, pruned, ranked.
//
// A boundary is the plan re-read (Quote.resized) at item.Limit, the
// largest order one Buy-limit cycle allows, when that is above the size
// the search chose. The search's own band applies to it: a boundary that
// beats the searched size by no more than SizeSearchMinGain is the gain
// the search refuses to move for (ADR-0003), so it is not a candidate and
// cannot displace the searched size. Two candidates with the same prices and size are one
// plan, judged once, under the first one's provenance.
//
// Retained is ordered by Score, best first; ties keep candidate order, so
// a plan's searched size precedes its boundary and the grid's order is
// kept, as the control's strict-improvement argmax keeps it.
func feasibleAlternatives(item ItemMeta, priced []Quote, drift *float64, profile Profile) *AlternativeSet {
	set := &AlternativeSet{Priced: priced}
	var cands []Quote
	seen := map[[3]int]bool{}
	add := func(q Quote) {
		key := [3]int{q.Buy, q.Sell, q.Qty}
		if !seen[key] {
			seen[key] = true
			cands = append(cands, q)
		}
	}
	for _, q := range priced {
		add(q)
		if q.curves != nil && item.Limit > int64(q.Qty) {
			if b := q.resized(int(item.Limit)); !withinSearchBand(b.Score(), q.Score()) {
				add(b)
			}
		}
	}

	var feasible []Alternative
	for _, q := range cands {
		a := Alternative{Quote: q, Checks: quoteChecks(q, item, drift, profile)}
		ok := true
		for _, c := range a.Checks {
			ok = ok && c.Passed
		}
		if ok {
			feasible = append(feasible, a)
		} else {
			set.Infeasible = append(set.Infeasible, a)
		}
	}

	es := make([]economics, len(feasible))
	for i, a := range feasible {
		es[i] = economicsOf(a.Quote, item.Limit)
	}
	keep := nonDominated(es)
	kept := make(map[int]bool, len(keep))
	for _, i := range keep {
		kept[i] = true
		set.Retained = append(set.Retained, feasible[i])
	}
	for i, a := range feasible {
		if !kept[i] {
			set.Dominated = append(set.Dominated, a)
		}
	}
	sort.SliceStable(set.Retained, func(i, j int) bool {
		return set.Retained[i].Quote.Score() > set.Retained[j].Quote.Score()
	})
	return set
}

// withinSearchBand reports whether score beats incumbent by no more than
// the size search's band (requiredGain).
func withinSearchBand(score, incumbent float64) bool {
	return score > incumbent && score <= requiredGain(incumbent)
}

// topScore is the control's choice among priced: the first plan no later
// plan strictly beats on Score.
func topScore(priced []Quote) *Quote {
	var best *Quote
	for i := range priced {
		if best == nil || priced[i].Score() > best.Score() {
			best = &priced[i]
		}
	}
	return best
}

// reselect is ev selected again under p from its own priced plans: the
// alternatives p's floor leaves feasible, pruned and ranked as Evaluate
// would have under p, and the Quote checks of the chosen plan in place of
// the old ones. The market checks ahead of them are untouched, and nothing
// is fitted. ev is not modified.
func reselect(ev Evaluation, p Profile) Evaluation {
	priced := make([]Quote, len(ev.Alternatives.Priced))
	for i, q := range ev.Alternatives.Priced {
		priced[i] = q.Clone()
	}
	set := feasibleAlternatives(ev.Item, priced, ev.DriftPerHorizon, p)
	best := topScore(priced).Clone()
	if len(set.Retained) > 0 {
		best = set.Retained[0].Quote.Clone()
	}
	market := 0
	for market < len(ev.Checks) && ev.Checks[market].Name != "positive_net" {
		market++
	}
	checks := append(append([]Check{}, ev.Checks[:market]...), quoteChecks(best, ev.Item, ev.DriftPerHorizon, p)...)
	ev.Best, ev.Checks, ev.Alternatives = &best, checks, set
	return ev
}
