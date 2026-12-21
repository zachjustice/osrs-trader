package evaluate

import (
	"bytes"
	"encoding/gob"
	"math"
	"reflect"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// constCurves are real fill curves over a market where every 5-minute
// bucket trades perBucket units at both the bid and the ask, and the order
// wins all of it. Every start then fills or sells qty units in
// ceil(qty/perBucket) buckets, so a hand calculation can follow how an
// order's buy-leg time moves with its size.
func constCurves(t *testing.T, buy, sell int, perBucket float64) *fillCurves {
	t.Helper()
	const n = 600
	s := constSeries(n, float64(buy), float64(sell), perBucket)
	now := float64(nowFor(n))
	win := estimators.NewWindow(24)
	curve, err := estimators.NewFillCurve(s, series.Bid, float64(buy), win, now, 1)
	if err != nil {
		t.Fatal(err)
	}
	return &fillCurves{buy: curve, sell: estimators.NewSellFillCurve(s, buy, sell, win, now, 1)}
}

// rerankQuote is a quote whose every unit fills and sells: its EProfit is
// qty*net and its SlotHours its fill time plus a fixed 2h hold, up to the
// Wilson bound of a near-certain estimate (a relative 1e-11). Its proposal
// fills in qty/perBucket buckets; with curves the cap re-reads that.
func rerankQuote(t *testing.T, buy, net, qty int, perBucket float64, curves bool) Quote {
	t.Helper()
	hold := 2.0
	fillH := math.Ceil(float64(qty)/perBucket) / 12
	q := Quote{
		Buy: buy, Sell: buy + net, NetUnit: float64(net), Qty: qty, FullFlow: 1e6,
		Fill: abundantFill(), SellFill: abundantFill(), PBuy: nearCertain,
		RT:       estimators.RoundTripResult{Est: nearCertain, HoldH: &hold},
		HorizonH: 24, SellWindowH: 24, FillH: &fillH,
	}
	if curves {
		q.curves = constCurves(t, buy, buy+net, perBucket)
	}
	return q
}

func closeRel(got, want float64) bool { return math.Abs(got-want) <= 1e-6*math.Max(1, math.Abs(want)) }

var liveRerank = func() Experiment {
	e, err := NewExperiment("live-rerank", nil)
	if err != nil {
		panic(err)
	}
	return e
}()

// rerankFixture: 300,000 gold and two Slots. Against the full balance all
// three fit whole and rank X > Y > Z:
//
//	X: 240 @ 1,000, net 60, 10/bucket: 14,400 gp over 2h+2h = 3,600 gp/slot-hr
//	Y: 240 @ 1,000, net 50, 10/bucket: 12,000 gp over 2h+2h = 3,000 gp/slot-hr
//	Z: 600 @   100, net  9, 25/bucket:  5,400 gp over 2h+2h = 1,350 gp/slot-hr
//
// X takes 240,000, leaving 60,000. Y then fits only 60 units: 3,000 gp
// over 0.5h+2h = 1,200 gp/slot-hr once its time is re-read at 60 units, or
// 3,000 over the uncapped 2h+2h = 750 on the control. Z still fits whole at
// 1,350, so reranking prefers Z, while the control keeps walking its
// original order to Y.
func rerankFixture(t *testing.T, curves bool) []Evaluation {
	return []Evaluation{
		passingEval(1, 1000, rerankQuote(t, 1000, 60, 240, 10, curves)),
		passingEval(2, 1000, rerankQuote(t, 1000, 50, 240, 10, curves)),
		passingEval(3, 1000, rerankQuote(t, 100, 9, 600, 25, curves)),
	}
}

// TestLiveRerankChangesThePickAfterTheFirstAllocation: the experiment's
// second pick is Z, the control's is Y at its capped size.
func TestLiveRerankChangesThePickAfterTheFirstAllocation(t *testing.T) {
	c := PersonalContext{Gold: 300_000, Slots: 2}
	profile := GlobalAdmissionProfile()

	control := AllocatePersonalExperiment(Experiment{}, rerankFixture(t, false), profile, c)
	if got := pickedIDs(control.Picks); !reflect.DeepEqual(got, []int64{1, 2}) {
		t.Fatalf("control picks = %v, want X then Y [1 2]", got)
	}
	if got := control.Picks[1].Quote.Qty; got != 60 {
		t.Errorf("control's Y qty = %d, want 60", got)
	}
	if control.Capacity != nil {
		t.Errorf("control recorded Capacity reasons %v; it records none", control.Capacity)
	}
	if !reflect.DeepEqual(control.Picks, AllocatePersonal(rerankFixture(t, false), profile, c)) {
		t.Error("the control arm is not AllocatePersonal")
	}

	got := AllocatePersonalExperiment(liveRerank, rerankFixture(t, true), profile, c)
	if ids := pickedIDs(got.Picks); !reflect.DeepEqual(ids, []int64{1, 3}) {
		t.Fatalf("live-rerank picks = %v, want X then Z [1 3]", ids)
	}
	for i, want := range []struct {
		qty           int
		profit, slotH float64
		score         float64
	}{{240, 14_400, 4, 3_600}, {600, 5_400, 4, 1_350}} {
		q := got.Picks[i].Quote
		if q.Qty != want.qty || !closeRel(q.EProfit(), want.profit) || !closeRel(q.SlotHours(), want.slotH) || !closeRel(q.Score(), want.score) {
			t.Errorf("pick %d: qty %d profit %v slot %v score %v, want %+v", i, q.Qty, q.EProfit(), q.SlotHours(), q.Score(), want)
		}
	}
	// X and Z take both Slots and all 300,000 gold, so Y is left out for
	// both, and for nothing about the market.
	if want := map[int64][]string{2: {CapacitySlots, CapacityGold}}; !reflect.DeepEqual(got.Capacity, want) {
		t.Errorf("Capacity = %v, want %v", got.Capacity, want)
	}
}

// TestLiveRerankChargesACappedQuoteItsFeasibleSize: with only X and Y, Y is
// capped to 60 units and charged 60 units' fill time and profit, not 240's.
func TestLiveRerankChargesACappedQuoteItsFeasibleSize(t *testing.T) {
	c := PersonalContext{Gold: 300_000, Slots: 2}
	evals := rerankFixture(t, true)[:2]
	got := AllocatePersonalExperiment(liveRerank, evals, GlobalAdmissionProfile(), c)
	if ids := pickedIDs(got.Picks); !reflect.DeepEqual(ids, []int64{1, 2}) {
		t.Fatalf("picks = %v, want [1 2]", ids)
	}
	y := got.Picks[1].Quote
	if y.Qty != 60 || y.FillH == nil || !closeRel(*y.FillH, 0.5) || !closeRel(y.EProfit(), 3_000) ||
		!closeRel(y.SlotHours(), 2.5) || !closeRel(y.Score(), 1_200) {
		t.Errorf("capped Y: qty %d fill_h %v profit %v slot %v score %v, want 60, 0.5h, 3,000, 2.5h, 1,200",
			y.Qty, y.FillH, y.EProfit(), y.SlotHours(), y.Score())
	}
	if y.SellH == nil || !closeRel(*y.SellH, 0.5) {
		t.Errorf("capped Y's sell_h = %v, want the 60 units' 0.5h", y.SellH)
	}
	if want := map[int64][]string{2: {CapacityGold}}; !reflect.DeepEqual(got.Capacity, want) {
		t.Errorf("Capacity = %v, want %v", got.Capacity, want)
	}
	if *evals[1].Best.FillH != 2 || evals[1].Best.Qty != 240 {
		t.Error("allocation changed the Evaluation's own proposal")
	}

	control := AllocatePersonal(rerankFixture(t, false)[:2], GlobalAdmissionProfile(), c)
	if cy := control[1].Quote; cy.Qty != 60 || !closeRel(cy.SlotHours(), 4) || !closeRel(cy.Score(), 750) {
		t.Errorf("control Y: qty %d slot %v score %v, want 60 still charged 240 units' 4h, 750", cy.Qty, cy.SlotHours(), cy.Score())
	}
}

// TestLiveRerankNamesEachCapacityReason: Slots, gold and the remaining Buy
// limit each name the candidates they changed, and an ineligible or
// rejected item is never a Capacity reason.
func TestLiveRerankNamesEachCapacityReason(t *testing.T) {
	profile := GlobalAdmissionProfile()
	evals := append(rerankFixture(t, true), rejectedEval(9, 1000, rerankQuote(t, 1, 1000, 10, 10, true)))

	oneSlot := AllocatePersonalExperiment(liveRerank, evals, profile, PersonalContext{Gold: 1_000_000, Slots: 1})
	if ids := pickedIDs(oneSlot.Picks); !reflect.DeepEqual(ids, []int64{1}) {
		t.Fatalf("one Slot picks = %v, want [1]", ids)
	}
	if want := map[int64][]string{2: {CapacitySlots}, 3: {CapacitySlots}}; !reflect.DeepEqual(oneSlot.Capacity, want) {
		t.Errorf("one Slot Capacity = %v, want %v", oneSlot.Capacity, want)
	}

	// X has already bought 190 of a 200 Buy limit, so only 10 remain: 600 gp
	// over 1/12h+2h = 288 gp/slot-hr. It drops behind Y and Z, and after
	// their 300,000 the last 10,000 buys exactly its 10 units.
	limited := []Evaluation{
		passingEval(1, 200, rerankQuote(t, 1000, 60, 200, 10, true)),
		rerankFixture(t, true)[1], rerankFixture(t, true)[2],
	}
	c := PersonalContext{Gold: 310_000, Slots: 3, RecentBuys: map[int64]int64{1: 190}}
	got := AllocatePersonalExperiment(liveRerank, limited, profile, c)
	if ids := pickedIDs(got.Picks); !reflect.DeepEqual(ids, []int64{2, 3, 1}) {
		t.Fatalf("picks = %v, want [2 3 1]", ids)
	}
	if x := got.Picks[2].Quote; x.Qty != 10 || !closeRel(x.Score(), 288) {
		t.Errorf("X: qty %d score %v, want 10 at 288", x.Qty, x.Score())
	}
	// Only the Buy limit changed X; the gold fit it exactly.
	if want := map[int64][]string{1: {CapacityBuyLimit}}; !reflect.DeepEqual(got.Capacity, want) {
		t.Errorf("Capacity = %v, want %v", got.Capacity, want)
	}

	ineligible := AllocatePersonalExperiment(liveRerank, evals, profile,
		PersonalContext{Gold: 0, Slots: 2, Holdings: map[int64]int64{1: 1}})
	if len(ineligible.Picks) != 0 {
		t.Errorf("zero gold picked %v", pickedIDs(ineligible.Picks))
	}
	if want := map[int64][]string{2: {CapacityGold}, 3: {CapacityGold}}; !reflect.DeepEqual(ineligible.Capacity, want) {
		t.Errorf("zero gold Capacity = %v, want %v: the held and rejected items are not Capacity", ineligible.Capacity, want)
	}
}

// TestLiveRerankRespectsGoldSlotsAndBuyLimitsJointly: over a spread of
// contexts, the picks never spend more than the gold, never outnumber the
// Slots, never exceed an item's remaining Buy limit, and never repeat an
// item.
func TestLiveRerankRespectsGoldSlotsAndBuyLimitsJointly(t *testing.T) {
	evals := []Evaluation{
		passingEval(1, 300, rerankQuote(t, 1000, 60, 240, 10, true)),
		passingEval(2, 250, rerankQuote(t, 1000, 50, 240, 10, true)),
		passingEval(3, 800, rerankQuote(t, 100, 9, 600, 25, true)),
		passingEval(4, 40, rerankQuote(t, 5000, 400, 40, 1, true)),
		passingEval(5, 10_000, rerankQuote(t, 10, 2, 5000, 200, true)),
	}
	recent := map[int64]int64{1: 250, 2: 0, 4: 35, 5: 9_990}
	for _, gold := range []int64{0, 999, 50_000, 123_456, 250_000, 1_000_000} {
		for slots := 0; slots <= 6; slots++ {
			c := PersonalContext{Gold: gold, Slots: slots, RecentBuys: recent}
			got := AllocatePersonalExperiment(liveRerank, evals, GlobalAdmissionProfile(), c)
			if len(got.Picks) > slots {
				t.Errorf("gold %d slots %d: %d picks", gold, slots, len(got.Picks))
			}
			spent, seen := int64(0), map[int64]bool{}
			for _, p := range got.Picks {
				id := p.Eval.Item.ID
				if seen[id] {
					t.Errorf("gold %d slots %d: item %d picked twice", gold, slots, id)
				}
				seen[id] = true
				if left := RemainingBuyLimit(p.Eval.Item.Limit, recent[id]); int64(p.Quote.Qty) > left || p.Quote.Qty < 1 {
					t.Errorf("gold %d slots %d: item %d qty %d, %d of its Buy limit left", gold, slots, id, p.Quote.Qty, left)
				}
				spent += int64(p.Quote.Buy) * int64(p.Quote.Qty)
			}
			if spent > gold {
				t.Errorf("gold %d slots %d: spent %d", gold, slots, spent)
			}
			for _, ev := range evals {
				if !seen[ev.Item.ID] && len(got.Capacity[ev.Item.ID]) == 0 {
					t.Errorf("gold %d slots %d: item %d neither picked nor given a Capacity reason", gold, slots, ev.Item.ID)
				}
			}
		}
	}
}

// TestLiveRerankKeepsTheControlsProposal: under live-rerank Evaluate prices
// the same grid and proposes the same Quote as the control, adding only
// the curves, and those re-read the search's own fill facts at its size.
// Smaller sizes fill no slower.
func TestLiveRerankKeepsTheControlsProposal(t *testing.T) {
	var cases []evaluateFixtureCase
	loadFixture(t, "evaluate_cases.json", &cases)
	resizedOne := false
	for _, c := range cases {
		item := ItemMeta{ID: c.Input.Item.ID, Name: c.Input.Item.Name, Limit: c.Input.Item.Limit, Members: c.Input.Item.Members}
		s5m, s1h, lat, cfg := c.Input.S5m.toSeries(), c.Input.S1h.toSeries(), c.toLatest(), c.toConfig()
		want := Evaluate(item, s5m, s1h, lat, cfg, c.Input.Now)
		got := EvaluateExperiment(liveRerank, item, s5m, s1h, lat, cfg, c.Input.Now)
		if got.Best == nil {
			if want.Best != nil {
				t.Errorf("%s: live-rerank lost the control's Quote", c.Name)
			}
			continue
		}
		if got.Best.curves == nil {
			t.Fatalf("%s: live-rerank Quote carries no curves", c.Name)
		}
		if same := got.Best.resized(got.Best.Qty); !reflect.DeepEqual(same, *got.Best) {
			t.Errorf("%s: re-reading the proposal at its own size moved it:\n got %+v\nwant %+v", c.Name, same, *got.Best)
		}
		// The experiment panel gob-encodes whole Quotes; the curves stay
		// behind and the decoded Quote is the control's.
		var buf bytes.Buffer
		var decoded Quote
		if err := gob.NewEncoder(&buf).Encode(*got.Best); err != nil {
			t.Fatalf("%s: a live-rerank Quote does not gob-encode: %v", c.Name, err)
		}
		if err := gob.NewDecoder(&buf).Decode(&decoded); err != nil || decoded.curves != nil || decoded.Qty != want.Best.Qty {
			t.Errorf("%s: gob round trip: err %v, curves %v, qty %d", c.Name, err, decoded.curves, decoded.Qty)
		}
		bare := got.Clone()
		bare.Best.curves = nil
		if !reflect.DeepEqual(bare, want) {
			t.Errorf("%s: live-rerank's Evaluation differs from the control's beyond its curves", c.Name)
		}
		if b := got.Best; b.Qty > 1 && b.FillH != nil {
			half := b.resized(b.Qty / 2)
			if half.FillH == nil || *half.FillH > *b.FillH || half.SlotHours() > b.SlotHours() {
				t.Errorf("%s: half the order (%d) is charged %v slot-hours, more than the whole's %v",
					c.Name, half.Qty, half.SlotHours(), b.SlotHours())
			}
			resizedOne = true
		}
	}
	if !resizedOne {
		t.Fatal("no fixture case has a resizable Quote")
	}
}
