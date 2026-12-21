package backtest

import (
	"reflect"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

// The initial Personal context, against production's personal
// Recommendation. One fixture -- the db_real_fixture market, one decision
// and one context -- drives both: the replay from its first decision, and
// snapshot.Recommend from the same decision's Evaluations with the same
// Character state, as the recommendations handler builds it.

// personalDecision is a db_real_fixture decision at which many items quote,
// with outcomes counted through both windows.
const (
	personalDecision = int64(1787222700)
	personalCutoff   = personalDecision + 9*3600
)

// The context's subjects, each an item the decision allocates without one.
const (
	personalHeldItem    = int64(565)   // held: 10 units
	personalOpenItem    = int64(562)   // in an Active Offer
	personalLimitedItem = int64(12934) // 10,000 of its 30,000 limit bought an hour ago
)

func personalFixture(t *testing.T) ([]itemSeries, *config.Config) {
	t.Helper()
	var cases []replayCoreCase
	loadFixture(t, "replay_core_parity.json", &cases)
	c := cases[0]
	if c.Name != "db_real_fixture" {
		t.Fatalf("first parity case is %q, want db_real_fixture", c.Name)
	}
	cfg := &config.Config{
		AvailableGold: c.Cfg.AvailableGold, NSlots: c.Cfg.NSlots, Members: c.Cfg.Members,
		HorizonHours: c.Cfg.HorizonHours, SellWindowHours: c.Cfg.SellWindowHours,
		MinProfitPerSlot: c.Cfg.MinProfitPerSlot, MinNetMargin: c.Cfg.MinNetMargin,
	}
	items := make([]itemSeries, len(c.Items))
	for i, it := range c.Items {
		b5 := make([]series.Row, len(it.Buckets5m))
		for j, r := range it.Buckets5m {
			b5[j] = r.toRow()
		}
		items[i] = itemSeries{Meta: evaluate.ItemMeta{ID: it.ID, Name: it.Name, Limit: it.Limit, Members: it.Members}, Buckets5m: b5}
	}
	return items, cfg
}

const personalContextJSON = `{
	"gold": 40000000, "slots": 6,
	"active_offers": [{"item_id": 562, "is_buy": false}],
	"holdings": [{"item_id": 565, "units": 10}],
	"recent_buys": [{"item_id": 12934, "ts": 1787219100, "units": 10000}]
}`

// personalReplay replays the fixture's one decision from ctx (nil: the
// configured gold and Slots), exporting the decision.
func personalReplay(t *testing.T, items []itemSeries, cfg *config.Config, ctx *PersonalContext) *Result {
	t.Helper()
	grid, err := controlledGrid(Schedule{Decisions: []int64{personalDecision}, CutoffTS: personalCutoff},
		personalDecision-int64(evaluate.LookbackHours*3600), personalCutoff, nil)
	if err != nil {
		t.Fatal(err)
	}
	admitted := func(int64) []DecisionItem {
		rows := make([]DecisionItem, len(items))
		for i, it := range items {
			rows[i] = DecisionItem{ItemID: it.Meta.ID, Admission: AdmissionAdmitted}
		}
		return rows
	}
	res, _, err := replayOnGridPortfolio(items, cfg, grid, true, "", evaluate.Experiment{}, true, nil, nil, len(items),
		&dbEvidence{admissionAt: admitted, personal: ctx})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Decisions) != 1 {
		t.Fatalf("%d decisions exported, want 1", len(res.Decisions))
	}
	return res
}

// orders is a decision's allocated items and their order quantities, and
// its ineligible items and why.
func orders(d DecisionRecord) (allocated map[int64]int, ineligible map[int64]string) {
	allocated, ineligible = map[int64]int{}, map[int64]string{}
	for _, row := range d.Items {
		switch row.Allocation {
		case "allocated":
			allocated[row.ItemID] = row.Outcome.Qty
		case AllocationIneligible:
			ineligible[row.ItemID] = row.AllocationReason
		}
	}
	return allocated, ineligible
}

// productionRecommend is the personal Recommendation for ctx at the
// fixture's decision: the decision's Evaluations in a Snapshot whose
// measurements admit every item, and the Character state the
// recommendations handler hands snapshot.Recommend -- Active Offer items,
// unsold units by item and the units bought in the trailing four hours.
func productionRecommend(t *testing.T, items []itemSeries, cfg *config.Config, ctx PersonalContext) map[int64]int {
	t.Helper()
	var evals []evaluate.Evaluation
	var measurements []evaluate.PrefilterMeasurement
	for i := range items {
		ev, ok := evaluateAt(&items[i], personalDecision, cfg, evaluate.Experiment{})
		if !ok {
			continue
		}
		evals = append(evals, ev)
		low, high := 1000.0, 1500.0
		measurements = append(measurements, evaluate.PrefilterMeasurement{
			ID: ev.Item.ID, Name: ev.Item.Name, Limit: ev.Item.Limit, Members: ev.Item.Members, PrefilterPath: "1h",
			Hours: []evaluate.HourMeasurement{evaluate.MeasureHour(&high, &low, 100_000)},
		})
	}
	live := evaluate.PersonalContext{Gold: ctx.Gold, Slots: ctx.Slots,
		ActiveOffers: map[int64]struct{}{}, Holdings: map[int64]int64{}, RecentBuys: map[int64]int64{}}
	for _, o := range ctx.ActiveOffers {
		live.ActiveOffers[o.ItemID] = struct{}{}
	}
	for _, h := range ctx.Holdings {
		live.Holdings[h.ItemID] += h.Units
	}
	since := personalDecision - int64(evaluate.BuyLimitWindowHours*3600)
	for _, b := range ctx.RecentBuys {
		if b.TS >= since {
			live.RecentBuys[b.ItemID] += b.Units
		}
	}
	snap := snapshot.New(0, 0, measurements, evals)
	got := map[int64]int{}
	for _, p := range snap.Recommend(snapshot.Live{Profile: evaluate.ConfigProfile(cfg), Personal: live}) {
		got[p.Eval.Item.ID] = p.Quote.Qty
	}
	return got
}

// TestReplayEligibilityMatchesProductionRecommendation: with an initial
// Holding, Active Offer and recent buy, the replay's first decision allocates
// exactly the items and quantities production recommends for the same
// Personal context, and names why each excluded item was excluded.
func TestReplayEligibilityMatchesProductionRecommendation(t *testing.T) {
	items, cfg := personalFixture(t)
	ctx, err := ParsePersonalContext([]byte(personalContextJSON))
	if err != nil {
		t.Fatal(err)
	}

	// Without the context the decision allocates every subject, so each
	// exclusion below is the context's doing.
	free, _ := orders(personalReplay(t, items, cfg, nil).Decisions[0])
	for _, id := range []int64{personalHeldItem, personalOpenItem, personalLimitedItem} {
		if free[id] == 0 {
			t.Fatalf("item %d is not allocated without a context (allocated %v), so the fixture proves nothing", id, free)
		}
	}
	if free[personalLimitedItem] <= 20_000 {
		t.Fatalf("item %d orders %d without a context, so the 20,000 its limit leaves would not bind", personalLimitedItem, free[personalLimitedItem])
	}

	res := personalReplay(t, items, cfg, ctx)
	allocated, ineligible := orders(res.Decisions[0])
	want := productionRecommend(t, items, cfg, *ctx)
	if len(want) == 0 {
		t.Fatal("production recommends nothing for the context, so there is nothing to compare")
	}
	if !reflect.DeepEqual(allocated, want) {
		t.Errorf("replay allocated %v, production recommends %v for the same context", allocated, want)
	}
	if wantIneligible := map[int64]string{
		personalHeldItem: evaluate.IneligibleHeldItem, personalOpenItem: evaluate.IneligibleOpenOffer,
	}; !reflect.DeepEqual(ineligible, wantIneligible) {
		t.Errorf("ineligible = %v, want %v", ineligible, wantIneligible)
	}
	if got := allocated[personalLimitedItem]; got != 30_000-10_000 {
		t.Errorf("item %d ordered %d, want the 20,000 its Buy limit still allows", personalLimitedItem, got)
	}
	if !reflect.DeepEqual(res.Personal, ctx) {
		t.Errorf("Result.Personal = %+v, want the initial context %+v", res.Personal, ctx)
	}
}

// TestReplayZeroFreeSlotsPlacesNoOffer: a context with no free Slot places
// nothing at its decision, as production recommends nothing; its Active
// Offers, which never end, keep it that way.
func TestReplayZeroFreeSlotsPlacesNoOffer(t *testing.T) {
	items, cfg := personalFixture(t)
	ctx, err := ParsePersonalContext([]byte(`{"gold": 40000000, "slots": 0,
		"active_offers": [{"item_id": 2, "is_buy": true}, {"item_id": 3, "is_buy": false}]}`))
	if err != nil {
		t.Fatal(err)
	}
	res := personalReplay(t, items, cfg, ctx)
	if allocated, _ := orders(res.Decisions[0]); len(allocated) != 0 || len(res.Trace) != 0 {
		t.Errorf("zero free Slots allocated %v (trace %d lines), want nothing", allocated, len(res.Trace))
	}
	if want := productionRecommend(t, items, cfg, *ctx); len(want) != 0 {
		t.Errorf("production recommends %v with zero free Slots", want)
	}
}

// TestReplayRecentBuyExpiresAfterFourHours: an initial recent buy stops
// consuming the Buy limit four hours after it, on the replay's boundary
// (remainingBuyLimit): exactly four hours old, it no longer counts.
func TestReplayRecentBuyExpiresAfterFourHours(t *testing.T) {
	items, cfg := personalFixture(t)
	for _, c := range []struct {
		ago  int64
		want int
	}{{4*3600 - 300, 20_000}, {4 * 3600, 30_000}} {
		ctx := &PersonalContext{Gold: 40_000_000, Slots: 6,
			RecentBuys: []ContextBuy{{ItemID: personalLimitedItem, TS: personalDecision - c.ago, Units: 10_000}}}
		allocated, _ := orders(personalReplay(t, items, cfg, ctx).Decisions[0])
		if got := allocated[personalLimitedItem]; got != c.want {
			t.Errorf("a buy %ds before the decision: ordered %d, want %d", c.ago, got, c.want)
		}
	}
}

// TestReplayInitialContextStaysIneligible: an initial Holding or Active
// Offer is never the replay's to end, so its item stays ineligible at every
// later decision too, and nothing the replay reports counts its units.
func TestReplayInitialContextStaysIneligible(t *testing.T) {
	r := newReplayState(evCfg(2000, 2), evGrid())
	r.seedPersonal(&PersonalContext{Gold: 2000, Slots: 2,
		ActiveOffers: []ContextOffer{{ItemID: evItemA, IsBuy: true}},
		Holdings:     []ContextHolding{{ItemID: evItemB, Units: 4}}})
	for _, ts := range []int64{evT0, evT0 + evHalfHour, evT0 + 100*3600} {
		c := r.personalAt(ts, nil)
		if c.Ineligible(evItemA) != evaluate.IneligibleOpenOffer || c.Ineligible(evItemB) != evaluate.IneligibleHeldItem {
			t.Errorf("at %d: A %q, B %q, want open_offer and held_item", ts, c.Ineligible(evItemA), c.Ineligible(evItemB))
		}
		if c.Gold != 2000 || c.Slots != 2 {
			t.Errorf("at %d: gold %d slots %d, want the context's 2000 and 2", ts, c.Gold, c.Slots)
		}
	}
	if p := r.conservation(evT0, pointDecision); p.UnitsHeld != 0 || p.HoldingsCostGP != 0 {
		t.Errorf("conservation counts the initial Holding: %+v", p)
	}
}

// TestReplaySimultaneousBuysShareFlow: two buys of one item placed at one
// decision draw on one bid-side ledger in placement order. Each bucket
// declares 0.10 * 150 = 15 units; the first buy takes the 10 it needs from
// the first bucket and the second the 5 left there, then 5 more from the
// second bucket, so together they never fill more than a bucket declares.
func TestReplaySimultaneousBuysShareFlow(t *testing.T) {
	a := evItem(evItemA, "A", []evBucket{{DT: 300, Bid: 100, BidVol: 150}, {DT: 600, Bid: 100, BidVol: 50}})
	r := newReplayState(evCfg(1_000_000, 2), evGridOneTick())
	for range 2 {
		if err := r.openTrade(evT0, &a, evQuote()); err != nil {
			t.Fatal(err)
		}
	}
	first, second := r.trades[0].buyFills, r.trades[1].buyFills
	if want := []estimators.BuyFill{{Timestamp: evT0 + 300, Quantity: 10}}; !reflect.DeepEqual(first, want) {
		t.Errorf("first buy fills %+v, want %+v: it was placed first", first, want)
	}
	if want := []estimators.BuyFill{{Timestamp: evT0 + 300, Quantity: 5}, {Timestamp: evT0 + 600, Quantity: 5}}; !reflect.DeepEqual(second, want) {
		t.Errorf("second buy fills %+v, want %+v: what the first left", second, want)
	}
}

// TestParsePersonalContextRejectsMalformedInput: every malformed context is
// refused with a message naming what is wrong, and a valid one comes back
// with every list present and recent buys in time order.
func TestParsePersonalContextRejectsMalformedInput(t *testing.T) {
	for _, c := range []struct{ raw, want string }{
		{`{"slots": 1}`, "gold and slots are required"},
		{`{"gold": 1}`, "gold and slots are required"},
		{`{"gold": -1, "slots": 1}`, "gold must not be negative"},
		{`{"gold": 1, "slots": 9}`, "Grand Exchange's 8 Slots"},
		{`{"gold": 1, "slots": 8, "active_offers": [{"item_id": 2, "is_buy": true}]}`, "Grand Exchange's 8 Slots"},
		{`{"gold": 1, "slots": 1, "active_offers": [{"item_id": 0, "is_buy": true}]}`, "active offer item_id must be positive"},
		{`{"gold": 1, "slots": 1, "holdings": [{"item_id": 2, "units": 0}]}`, "holding needs a positive item_id and units"},
		{`{"gold": 1, "slots": 1, "holdings": [{"item_id": 2, "units": 1}, {"item_id": 2, "units": 3}]}`, "item 2 is held twice"},
		{`{"gold": 1, "slots": 1, "recent_buys": [{"item_id": 2, "ts": 5, "units": -1}]}`, "recent buy needs a positive item_id and units"},
		{`{"gold": 1, "slots": 1, "cash": 3}`, `unknown field "cash"`},
		{`{"gold": 1, "slots": 1} {}`, "exactly one JSON object"},
	} {
		if _, err := ParsePersonalContext([]byte(c.raw)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one containing %q", c.raw, err, c.want)
		}
	}
	got, err := ParsePersonalContext([]byte(`{"gold": 5, "slots": 2, "recent_buys": [
		{"item_id": 2, "ts": 900, "units": 1}, {"item_id": 3, "ts": 300, "units": 2}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := &PersonalContext{Gold: 5, Slots: 2, ActiveOffers: []ContextOffer{}, Holdings: []ContextHolding{},
		RecentBuys: []ContextBuy{{ItemID: 3, TS: 300, Units: 2}, {ItemID: 2, TS: 900, Units: 1}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parsed %+v, want %+v", got, want)
	}
}

// TestReplayRefusesRecentBuyAfterFirstDecision: the context describes the
// Character before the replay, so a recent buy after its first decision is
// refused rather than counted.
func TestReplayRefusesRecentBuyAfterFirstDecision(t *testing.T) {
	items, cfg := personalFixture(t)
	grid, err := controlledGrid(Schedule{Decisions: []int64{personalDecision}, CutoffTS: personalCutoff},
		personalDecision-int64(evaluate.LookbackHours*3600), personalCutoff, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := &PersonalContext{Gold: 1, Slots: 1, RecentBuys: []ContextBuy{{ItemID: 2, TS: personalDecision + 1, Units: 1}}}
	_, _, err = replayOnGridPortfolio(items, cfg, grid, false, "", evaluate.Experiment{}, true, nil, nil, len(items),
		&dbEvidence{personal: ctx})
	if err == nil || !strings.Contains(err.Error(), "after the first decision") {
		t.Errorf("err = %v, want a recent buy after the first decision refused", err)
	}
}
