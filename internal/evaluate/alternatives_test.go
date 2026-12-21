package evaluate

import (
	"math"
	"math/rand"
	"reflect"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/series"
)

var feasibleAlts = func() Experiment {
	e, err := NewExperiment("feasible-alternatives", nil)
	if err != nil {
		panic(err)
	}
	return e
}()

const altNow = 1_700_000_000.0

// altMarket is a week of a mean-reverting two-sided market around 1,100 gp
// with a 6-8% spread, so the price grid prices five distinct plans and
// every market check passes.
func altMarket(seed int64) series.MarketSeries {
	const n = 7 * 24 * 12
	rng := rand.New(rand.NewSource(seed))
	bid, ask := make([]float64, n), make([]float64, n)
	bidVol, askVol := make([]float64, n), make([]float64, n)
	const mid = 1100.0
	price := mid
	for i := range n {
		price += (mid - price) * 0.05
		price += rng.NormFloat64() * mid * 0.004
		half := mid * (0.03 + 0.01*rng.Float64())
		bid[i], ask[i] = math.Round(price-half), math.Round(price+half)
		bidVol[i], askVol[i] = float64(200+rng.Intn(400)), float64(200+rng.Intn(400))
	}
	return series.New(int64(altNow)-n*300, 300, bid, ask, bidVol, askVol)
}

// altFixture: altMarket(1) for an item with a 100 Buy limit, a 1h buy
// window and a 4h sell window. Its plans' cycle profits rise as the price
// widens while their Scores fall:
//
//	q=0.5  buy 1,052 sell 1,129  qty 100  cycle 2,922.7  1,979 gp/slot-hr
//	q=0.4  buy 1,049 sell 1,132  qty  94  cycle 3,126.7  1,777
//	q=0.3  buy 1,047 sell 1,135  qty  94  cycle 3,375.7  1,718
//
// so a min_profit floor of 3,000 fails the best plan, the largest order,
// and passes the next two.
func altFixture(floor int64) (ItemMeta, series.MarketSeries, *config.Config) {
	cfg := config.Default()
	cfg.HorizonHours, cfg.SellWindowHours, cfg.MinProfitPerSlot = 1, 4, floor
	return ItemMeta{ID: 2, Name: "alt", Limit: 100}, altMarket(1), &cfg
}

func failing(cs []Check) []string {
	var out []string
	for _, c := range cs {
		if !c.Passed {
			out = append(out, c.Name)
		}
	}
	return out
}

// TestFeasibleAlternativesOffersASmallerPlanWhenTheLargestFailsAQuoteCheck:
// the control chooses the highest-Score plan, the largest order, and only
// then finds it fails min_profit, so it rejects the item. The experiment
// runs the Quote checks on every plan first, keeps that one as infeasible,
// and chooses the best plan that passes -- a smaller order, which live
// allocation then offers.
func TestFeasibleAlternativesOffersASmallerPlanWhenTheLargestFailsAQuoteCheck(t *testing.T) {
	item, s5m, cfg := altFixture(3000)
	control := Evaluate(item, s5m, s5m.To1h(), nil, cfg, altNow)
	if r := control.Rejected(); r == nil || *r != CheckMinProfit || control.Best.Qty != 100 || control.Best.Buy != 1052 {
		t.Fatalf("control: rejected %v best %+v, want min_profit on the 100-unit plan at 1,052", derefStr(r), control.Best)
	}

	got := EvaluateExperiment(feasibleAlts, item, s5m, s5m.To1h(), nil, cfg, altNow)
	if r := got.Rejected(); r != nil {
		t.Fatalf("experiment rejected at %s; a feasible alternative exists", *r)
	}
	b, set := got.Best, got.Alternatives
	if set == nil || len(set.Retained) < 2 {
		t.Fatalf("alternatives = %+v, want a chosen plan and a runner-up", set)
	}
	if b.Buy != 1049 || b.Sell != 1132 || b.Qty != 94 || b.Qty >= control.Best.Qty {
		t.Errorf("chose buy %d sell %d qty %d, want the 94 units at 1,049 -> 1,132", b.Buy, b.Sell, b.Qty)
	}
	if !reflect.DeepEqual(*b, set.Retained[0].Quote) {
		t.Error("Best is not the first retained alternative")
	}
	if !reflect.DeepEqual(got.Checks[len(got.Checks)-len(set.Retained[0].Checks):], set.Retained[0].Checks) {
		t.Error("the check table does not end with the chosen alternative's own Quote checks")
	}
	for i, a := range set.Retained {
		if f := failing(a.Checks); f != nil {
			t.Errorf("retained alternative %d fails %v", i+1, f)
		}
		if i > 0 && a.Quote.Score() > set.Retained[i-1].Quote.Score() {
			t.Errorf("retained alternative %d outscores %d", i+1, i)
		}
	}
	rejectedTop := false
	for _, a := range set.Infeasible {
		if a.Quote.Buy == control.Best.Buy && a.Quote.Sell == control.Best.Sell && a.Quote.Qty == control.Best.Qty {
			rejectedTop = reflect.DeepEqual(failing(a.Checks), []string{CheckMinProfit})
		}
	}
	if !rejectedTop {
		t.Errorf("the control's plan is not recorded as failing min_profit alone: %+v", set.Infeasible)
	}

	c := PersonalContext{Gold: 10_000_000, Slots: 2}
	if picks := AllocatePersonal([]Evaluation{control}, ConfigProfile(cfg), c); len(picks) != 0 {
		t.Errorf("the control offers %v", pickedIDs(picks))
	}
	alloc := AllocatePersonalExperiment(feasibleAlts, []Evaluation{got}, ConfigProfile(cfg), c)
	if len(alloc.Picks) != 1 || alloc.Picks[0].Quote.Qty != 94 || alloc.Alternative[item.ID] != 1 || alloc.Capacity[item.ID] != nil {
		t.Errorf("allocation = %+v, want the 94 units, alternative 1, no Capacity reason", alloc)
	}
}

// TestFeasibleAlternativesKeepsAFeasibleControlChoice: where the control's
// plan passes every check, the experiment chooses that same plan with the
// same checks; it changes only what the control would have rejected. With
// nothing feasible it rejects the control's plan by the same first check.
func TestFeasibleAlternativesKeepsAFeasibleControlChoice(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	compared := 0
	for _, c := range cases {
		item := ItemMeta{ID: c.Input.Item.ID, Name: c.Input.Item.Name, Limit: c.Input.Item.Limit, Members: c.Input.Item.Members}
		s5m, s1h, lat, cfg := c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), c.toLatest(), c.toConfig()
		want := Evaluate(item, s5m, s1h, lat, cfg, c.Input.Now)
		got := withoutCurves(t, EvaluateExperiment(feasibleAlts, item, s5m, s1h, lat, cfg, c.Input.Now))
		got.Alternatives = nil
		if got.Best != nil {
			got.Best.curves = nil
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: experiment's evaluation differs from the control's beyond its alternatives", c.Name)
		}
		compared++
	}
	item, _, cfg := altFixture(0)
	for seed := int64(2); seed <= 5; seed++ {
		s5m := altMarket(seed)
		want := Evaluate(item, s5m, s5m.To1h(), nil, cfg, altNow)
		got := EvaluateExperiment(feasibleAlts, item, s5m, s5m.To1h(), nil, cfg, altNow)
		if want.Rejected() != nil || got.Rejected() != nil {
			t.Fatalf("seed %d: control rejected %v, experiment %v", seed, derefStr(want.Rejected()), derefStr(got.Rejected()))
		}
		bare := got.Best.Clone()
		bare.curves = nil
		if !reflect.DeepEqual(bare, *want.Best) || !reflect.DeepEqual(got.Checks, want.Checks) {
			t.Errorf("seed %d: experiment chose %+v, control %+v", seed, bare, *want.Best)
		}
		compared++
	}
	if compared == 0 {
		t.Fatal("nothing compared")
	}
}

// literalEconomics is one alternative's coordinates, cycle profit equal to
// profit and Score their ratio unless a case says otherwise.
func literalEconomics(profit float64, capital int64, slotH, residual float64) economics {
	return economics{profit: profit, capital: capital, slotH: slotH, residual: residual, cycle: profit, score: profit / slotH}
}

// TestDominancePruningKeepsEveryNonDominatedAlternative: on a literal set,
// pruning removes exactly the alternatives another is no worse than on
// profit, capital, Slot time and residual Holding and strictly better on
// one, and keeps every other -- including exact ties and those only the
// cycle-profit and Score guards protect.
func TestDominancePruningKeepsEveryNonDominatedAlternative(t *testing.T) {
	es := []economics{
		literalEconomics(100, 1000, 2, 50), // 0 a
		literalEconomics(120, 1500, 2, 60), // 1 more profit for more capital: kept
		literalEconomics(90, 1000, 2, 50),  // 2 a with less profit: pruned by 0 and 3
		literalEconomics(100, 1000, 2, 50), // 3 a's exact tie: neither prunes the other
		literalEconomics(80, 500, 3, 10),   // 4 less capital and risk, slower: kept
		literalEconomics(80, 600, 3, 10),   // 5 4 with more capital: pruned by 4
		literalEconomics(130, 2000, 1, 70), // 6 the most profit and fastest: kept
		// 7: worse than 1 on all four, but a higher cycle profit, so a floor
		// that removed 1 would leave it: kept.
		{profit: 110, capital: 1600, slotH: 2.5, residual: 65, cycle: 125, score: 44},
		// 8 and 9: 9 is no worse on the four and faster, but with a loss a
		// shorter Slot time is the lower Score, so 8 is kept.
		literalEconomics(-10, 100, 10, 5), // 8
		literalEconomics(-10, 100, 5, 5),  // 9
		literalEconomics(80, 500, 3, 12),  // 10 4 with more risk: pruned by 4
	}
	got := nonDominated(es)
	if want := []int{0, 1, 3, 4, 6, 7, 8, 9}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kept %v, want %v", got, want)
	}
	// Every alternative nothing beats on the four coordinates is kept, and
	// every pruned one has a dominator that was kept.
	kept := map[int]bool{}
	for _, i := range got {
		kept[i] = true
	}
	four := func(a, b economics) bool {
		return a.profit >= b.profit && a.capital <= b.capital && a.slotH <= b.slotH && a.residual <= b.residual &&
			(a.profit > b.profit || a.capital < b.capital || a.slotH < b.slotH || a.residual < b.residual)
	}
	for i := range es {
		beaten, byKept := false, false
		for j := range es {
			if j != i && four(es[j], es[i]) {
				beaten = true
				byKept = byKept || (kept[j] && dominates(es[j], es[i]))
			}
		}
		if !beaten && !kept[i] {
			t.Errorf("alternative %d is non-dominated and was pruned", i)
		}
		if !kept[i] && !byKept {
			t.Errorf("alternative %d was pruned with no retained dominator", i)
		}
	}
}

// TestProfilesFilterAlternativesWithoutRefitting: a Market
// Snapshot scored under the global profile keeps every plan; one
// Portfolio's 3,000 floor moves its Best to the plan that clears it,
// exactly what an evaluation under that floor chooses, and reads the curves
// the shared evaluation built rather than fitting new ones. That request
// leaves the shared evaluation as it was, so another Portfolio's lenient
// profile still sees the shared Best.
func TestProfilesFilterAlternativesWithoutRefitting(t *testing.T) {
	item, s5m, cfg := altFixture(0)
	o := defaultOpts(cfg)
	o.profile, o.liveCurves, o.alternatives = GlobalAdmissionProfile(), true, true
	shared := evaluate(item, s5m, s5m.To1h(), nil, cfg, altNow, o)
	before := shared.Clone()
	if shared.Rejected() != nil || shared.Best.Buy != 1052 {
		t.Fatalf("shared Best = %+v rejected %v, want the 1,052 plan", shared.Best, derefStr(shared.Rejected()))
	}

	strict, lenient := newProfile(true, nil, 0, 3000), newProfile(true, nil, 0, 100)
	a := ApplyProfile(shared, strict)
	if a.Rejected() != nil || a.Best.Buy != 1049 || a.Best.Qty != 94 {
		t.Errorf("strict Portfolio: Best %+v rejected %v, want 94 at 1,049", a.Best, derefStr(a.Rejected()))
	}
	so := o
	so.profile = strict
	if want := withoutCurves(t, evaluate(item, s5m, s5m.To1h(), nil, cfg, altNow, so)); !reflect.DeepEqual(withoutCurves(t, a), want) {
		t.Error("filtering the shared alternatives differs from evaluating under the strict profile")
	}
	refit := true
	for _, p := range shared.Alternatives.Priced {
		if p.Buy == a.Best.Buy && p.Sell == a.Best.Sell {
			refit = p.curves != a.Best.curves
		}
	}
	if refit {
		t.Error("the strict Portfolio's Best does not read the shared evaluation's own curves")
	}

	if !reflect.DeepEqual(shared, before) {
		t.Fatal("one Portfolio's profile changed the shared evaluation")
	}
	b := ApplyProfile(shared, lenient)
	if !reflect.DeepEqual(b, ApplyProfile(before, lenient)) || b.Best.Buy != 1052 || b.Rejected() != nil {
		t.Errorf("lenient Portfolio after the strict one: Best %+v rejected %v, want the shared 1,052 plan", b.Best, derefStr(b.Rejected()))
	}

	// A floor no plan clears rejects the item at min_profit on the control's
	// own plan, as an evaluation under it does.
	none := ApplyProfile(shared, newProfile(true, nil, 0, 1_000_000))
	if r := none.Rejected(); r == nil || *r != CheckMinProfit || none.Best.Buy != 1052 || len(none.Alternatives.Retained) != 0 {
		t.Errorf("unreachable floor: rejected %v Best %+v", derefStr(r), none.Best)
	}
}

// altQuote is rerankQuote with a chosen sell-leg hold: qty units at buy,
// every unit filling at perBucket a bucket and selling, so EProfit is
// qty*net and SlotHours the fill time plus holdH.
func altQuote(t *testing.T, buy, net, qty int, perBucket, holdH float64) Quote {
	t.Helper()
	q := rerankQuote(t, buy, net, qty, perBucket, true)
	q.RT.HoldH = &holdH
	return q
}

// altEval is an item whose shared evaluation priced quotes, through the
// experiment's own selection.
func altEval(t *testing.T, id, limit int64, quotes ...Quote) Evaluation {
	t.Helper()
	item := ItemMeta{ID: id, Name: "alt", Limit: limit}
	set := feasibleAlternatives(item, quotes, nil, GlobalAdmissionProfile())
	if len(set.Retained) != len(quotes) {
		t.Fatalf("item %d: %d of %d alternatives retained", id, len(set.Retained), len(quotes))
	}
	best := set.Retained[0].Quote
	return Evaluation{Item: item, Checks: []Check{{Name: "coverage", Passed: true}}, Best: &best, Alternatives: set}
}

// altAllocationFixture: 150,000 gold and two Slots, and item 1 has bought
// 120 of its 240 Buy limit.
//
//	item 1  A1: 240 @ 1,000, net 60, 10/bucket, hold 2h:    14,400 over 2h+2h    = 3,600 gp/slot-hr
//	        A2: 240 @ 1,000, net 30, 10/bucket, hold 0.25h:  7,200 over 2h+0.25h = 3,200
//	item 2  B:  600 @   100, net  9, 25/bucket, hold 2h:     5,400 over 2h+2h    = 1,350
//	item 3  C:   50 @ 1,000, net 40, 10/bucket, hold 1h:     2,000 over 5/12h+1h = 1,412
//
// The Buy limit caps item 1 to 120 units, 1h of fill: A1 makes 7,200 over
// 3h = 2,400 and A2 3,600 over 1.25h = 2,880, so the experiment's first
// pick is A2, the runner-up. The 30,000 gold left caps B to 300 units
// (2,700 over 1h+2h = 900) and C to 30 (1,200 over 0.25h+1h = 960), so C
// takes the second Slot.
//
// The control ranks against the whole balance and keeps each capped
// Quote's uncapped fill time: A1 at 120 units is 7,200 over 4h = 1,800,
// above C's 1,412 and B's 1,350, so it places A1 and then C.
func altAllocationFixture(t *testing.T) ([]Evaluation, PersonalContext) {
	return []Evaluation{
			altEval(t, 1, 240, altQuote(t, 1000, 60, 240, 10, 2), altQuote(t, 1000, 30, 240, 10, 0.25)),
			altEval(t, 2, 600, altQuote(t, 100, 9, 600, 25, 2)),
			altEval(t, 3, 50, altQuote(t, 1000, 40, 50, 10, 1)),
		},
		PersonalContext{Gold: 150_000, Slots: 2, RecentBuys: map[int64]int64{1: 120}}
}

// TestFeasibleAlternativesLiveAllocationPicksAnotherAlternativeUnderGold:
// the hand-computed picks above, with the gold, Slots and Buy limit each
// binding, and the Evaluations untouched by allocation.
func TestFeasibleAlternativesLiveAllocationPicksAnotherAlternativeUnderGold(t *testing.T) {
	evals, c := altAllocationFixture(t)
	before := make([]Evaluation, len(evals))
	for i, ev := range evals {
		before[i] = ev.Clone()
	}
	profile := GlobalAdmissionProfile()

	control := AllocatePersonal(evals, profile, c)
	if ids := pickedIDs(control); !reflect.DeepEqual(ids, []int64{1, 3}) || control[0].Quote.Sell != 1060 || control[0].Quote.Qty != 120 {
		t.Fatalf("control picks %v (%+v), want A1 at 120 then C", ids, control)
	}

	got := AllocatePersonalExperiment(feasibleAlts, evals, profile, c)
	if ids := pickedIDs(got.Picks); !reflect.DeepEqual(ids, []int64{1, 3}) {
		t.Fatalf("picks = %v, want [1 3]", ids)
	}
	for i, want := range []struct {
		sell, qty                  int
		profit, slotH, score, cost float64
	}{{1030, 120, 3_600, 1.25, 2_880, 120_000}, {1040, 30, 1_200, 1.25, 960, 30_000}} {
		q := got.Picks[i].Quote
		if q.Sell != want.sell || q.Qty != want.qty || !closeRel(q.EProfit(), want.profit) ||
			!closeRel(q.SlotHours(), want.slotH) || !closeRel(q.Score(), want.score) || float64(q.Buy*q.Qty) != want.cost {
			t.Errorf("pick %d: sell %d qty %d profit %v slot %v score %v, want %+v",
				i+1, q.Sell, q.Qty, q.EProfit(), q.SlotHours(), q.Score(), want)
		}
	}
	if want := map[int64]int{1: 2, 3: 1}; !reflect.DeepEqual(got.Alternative, want) {
		t.Errorf("alternatives placed = %v, want %v", got.Alternative, want)
	}
	want := map[int64][]string{1: {CapacityBuyLimit}, 2: {CapacitySlots, CapacityGold}, 3: {CapacityGold}}
	if !reflect.DeepEqual(got.Capacity, want) {
		t.Errorf("Capacity = %v, want %v", got.Capacity, want)
	}
	if rr := AllocatePersonalExperiment(liveRerank, evals, profile, c); rr.Picks[0].Quote.Sell != 1060 || rr.Alternative != nil {
		t.Errorf("live-rerank placed sell %d alternatives %v; it places each item's Best only", rr.Picks[0].Quote.Sell, rr.Alternative)
	}
	if !reflect.DeepEqual(evals, before) {
		t.Error("allocation changed the shared Evaluations")
	}
	if again := AllocatePersonalExperiment(feasibleAlts, evals, profile, c); !reflect.DeepEqual(again, got) {
		t.Error("the same experiment and inputs allocated differently")
	}
}

// TestFeasibleAlternativesRespectsGoldSlotsAndBuyLimitsJointly: over a
// spread of contexts, the picks never spend more than the gold, outnumber
// the Slots, exceed an item's remaining Buy limit or place two
// alternatives of one item, and every eligible item not picked has a
// Capacity reason.
func TestFeasibleAlternativesRespectsGoldSlotsAndBuyLimitsJointly(t *testing.T) {
	evals := []Evaluation{
		altEval(t, 1, 240, altQuote(t, 1000, 60, 240, 10, 2), altQuote(t, 1000, 30, 240, 10, 0.25)),
		altEval(t, 2, 600, altQuote(t, 100, 9, 600, 25, 2), altQuote(t, 95, 4, 600, 25, 0.5)),
		altEval(t, 3, 50, altQuote(t, 1000, 40, 50, 10, 1)),
		altEval(t, 4, 40, altQuote(t, 5000, 400, 40, 1, 2), altQuote(t, 4900, 250, 40, 1, 0.5)),
	}
	recent := map[int64]int64{1: 200, 4: 30}
	for _, gold := range []int64{0, 999, 50_000, 123_456, 250_000, 1_000_000} {
		for slots := 0; slots <= 5; slots++ {
			got := AllocatePersonalExperiment(feasibleAlts, evals, GlobalAdmissionProfile(), PersonalContext{Gold: gold, Slots: slots, RecentBuys: recent})
			if len(got.Picks) > slots {
				t.Errorf("gold %d slots %d: %d picks", gold, slots, len(got.Picks))
			}
			spent, seen := int64(0), map[int64]bool{}
			for _, p := range got.Picks {
				id := p.Eval.Item.ID
				if seen[id] {
					t.Errorf("gold %d slots %d: item %d placed twice", gold, slots, id)
				}
				seen[id] = true
				if left := RemainingBuyLimit(p.Eval.Item.Limit, recent[id]); int64(p.Quote.Qty) > left || p.Quote.Qty < 1 {
					t.Errorf("gold %d slots %d: item %d qty %d with %d of its Buy limit left", gold, slots, id, p.Quote.Qty, left)
				}
				if k := got.Alternative[id]; k < 1 || k > len(p.Eval.Alternatives.Retained) ||
					p.Eval.Alternatives.Retained[k-1].Quote.Sell != p.Quote.Sell {
					t.Errorf("gold %d slots %d: item %d placed alternative %d at sell %d", gold, slots, id, k, p.Quote.Sell)
				}
				spent += int64(p.Quote.Buy) * int64(p.Quote.Qty)
			}
			if spent > gold {
				t.Errorf("gold %d slots %d: spent %d", gold, slots, spent)
			}
			for _, ev := range evals {
				if !seen[ev.Item.ID] && len(got.Capacity[ev.Item.ID]) == 0 {
					t.Errorf("gold %d slots %d: item %d neither placed nor given a Capacity reason", gold, slots, ev.Item.ID)
				}
			}
		}
	}
}

// TestBrowseStaysIndependentPerItemUnderAlternatives: browse allocation
// (Allocate, ADR-0009) sizes each item alone against the whole gold, so
// every row is the row that item gets when it is the only one listed.
func TestBrowseStaysIndependentPerItemUnderAlternatives(t *testing.T) {
	evals, _ := altAllocationFixture(t)
	cfg := &config.Config{AvailableGold: 150_000}
	rows := Allocate(evals, cfg, GlobalAdmissionProfile(), nil)
	if len(rows) != len(evals) {
		t.Fatalf("%d browse rows for %d items", len(rows), len(evals))
	}
	for _, row := range rows {
		var alone Evaluation
		for _, ev := range evals {
			if ev.Item.ID == row.Eval.Item.ID {
				alone = ev
			}
		}
		if got := Allocate([]Evaluation{alone}, cfg, GlobalAdmissionProfile(), nil); len(got) != 1 || !reflect.DeepEqual(got[0], row) {
			t.Errorf("item %d: browse row %+v depends on the other items; alone it is %+v", row.Eval.Item.ID, row.Quote, got)
		}
	}
}

// TestFeasibleAlternativesReproduces: the same experiment over the same
// market evaluates identically, alternatives included.
func TestFeasibleAlternativesReproduces(t *testing.T) {
	item, s5m, cfg := altFixture(3000)
	a := EvaluateExperiment(feasibleAlts, item, s5m, s5m.To1h(), nil, cfg, altNow)
	b := EvaluateExperiment(feasibleAlts, item, altMarket(1), altMarket(1).To1h(), nil, cfg, altNow)
	if !reflect.DeepEqual(withoutCurves(t, a), withoutCurves(t, b)) {
		t.Error("two evaluations under one identity differ")
	}
	// Each alternative's curves still answer what the search read at its
	// own size, so a re-read in allocation starts from the same facts.
	for _, alt := range a.Alternatives.Retained {
		if same := alt.Quote.resized(alt.Quote.Qty); !reflect.DeepEqual(same, alt.Quote) {
			t.Errorf("re-reading alternative %d/%d at its own size moved it", alt.Quote.Buy, alt.Quote.Qty)
		}
	}
}

// TestFeasibleAlternativesWalkKeepsTheSearchBandWithinAnItem: with item 1
// capped to 120 units, A1 makes 2,400 gp/slot-hr; an A2 holding 0.48h
// makes 3,600 over 1.48h = 2,432, ahead by 1.35%, inside the size search's
// 2% band, so the walk keeps A1. Holding 0.25h (2,880, 20% ahead) it
// places A2.
func TestFeasibleAlternativesWalkKeepsTheSearchBandWithinAnItem(t *testing.T) {
	c := PersonalContext{Gold: 1_000_000, Slots: 1, RecentBuys: map[int64]int64{1: 120}}
	for _, tc := range []struct {
		holdH float64
		alt   int
		score float64
	}{{0.48, 1, 2_400}, {0.25, 2, 2_880}} {
		ev := altEval(t, 1, 240, altQuote(t, 1000, 60, 240, 10, 2), altQuote(t, 1000, 30, 240, 10, tc.holdH))
		got := AllocatePersonalExperiment(feasibleAlts, []Evaluation{ev}, GlobalAdmissionProfile(), c)
		if len(got.Picks) != 1 || got.Alternative[1] != tc.alt || !closeRel(got.Picks[0].Quote.Score(), tc.score) {
			t.Errorf("A2 holding %vh: placed alternative %d at %v, want %d at %v", tc.holdH, got.Alternative[1],
				got.Picks[0].Quote.Score(), tc.alt, tc.score)
		}
	}
}

// TestFeasibleAlternativesWalkPlacesBestWithoutAlternatives: an Evaluation
// that kept no alternative set, as the control's does not, is offered its
// Best as its only alternative rather than dropped or dereferenced.
func TestFeasibleAlternativesWalkPlacesBestWithoutAlternatives(t *testing.T) {
	ev := passingEval(1, 240, rerankQuote(t, 1000, 60, 240, 10, true))
	got := AllocatePersonalExperiment(feasibleAlts, []Evaluation{ev}, GlobalAdmissionProfile(), PersonalContext{Gold: 1_000_000, Slots: 1})
	if len(got.Picks) != 1 || got.Picks[0].Quote.Sell != ev.Best.Sell || got.Picks[0].Quote.Qty != 240 || got.Alternative[1] != 1 {
		t.Errorf("allocation = %+v, want the Best's 240 units as alternative 1", got)
	}
}
