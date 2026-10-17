package e2e

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// TestWebRecommendationsUseOnlyTheCallerPortfolio exercises two Portfolios
// against one published Market Snapshot. Their recent buys, acquired stock,
// live Offers, detached history, occupied Slots and last prices disagree.
func TestWebRecommendationsUseOnlyTheCallerPortfolio(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	db := harness.OpenJournalDB(t, w.JournalPath())
	// Both Accounts use the same market and Personal preferences so every
	// difference below must come from their own Portfolio.
	if _, err := db.Exec(`UPDATE user_preferences SET default_horizon_minutes=480, members=1,
		blacklist_ids_json='[]', min_profit_per_slot=0, min_net_margin=0 WHERE user_id=?`, recUserB); err != nil {
		t.Fatal(err)
	}
	db.Close()
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	b := loggedInClient(t, proc, recEmailB)
	initial := waitForSnapshot(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000000,"slots":8}`)
	if !slices.Contains(initial.ids(), recWater) {
		t.Fatalf("fixture has no Water rune: %v", initial.ids())
	}
	var buy int64
	for _, item := range initial.Items {
		if item.ItemID == recWater {
			buy = item.Buy
		}
	}
	// An independent gold cap gives the expected final quote at each exact
	// quantity, including its recomputed profit and score.
	wantFive := mustRecommend(t, a, proc.BaseURL, fmt.Sprintf(
		`{"active_offers":[],"gold":%d,"slots":1,"skip":[%d,%d,%d]}`, 5*buy, recEarth, recArrow, recScales))
	wantTen := mustRecommend(t, b, proc.BaseURL, fmt.Sprintf(
		`{"active_offers":[],"gold":%d,"slots":1,"skip":[%d,%d,%d]}`, 10*buy, recEarth, recArrow, recScales))
	if len(wantFive.Items) != 1 || wantFive.Items[0].Qty != 5 || len(wantTen.Items) != 1 || wantTen.Items[0].Qty != 10 {
		t.Fatalf("gold cap fixtures: five=%+v ten=%+v", wantFive.Items, wantTen.Items)
	}

	old := recScoreMs - 5*60*60*1000
	recent := recScoreMs - 60*1000
	completed := recScoreMs - 30*1000
	w.SeedOffers(t, []harness.GEOffer{
		{Owner: recUserA, UUID: "a-water-buy", ItemID: recWater, ItemName: "Water rune", IsBuy: true,
			Price: 71, QtyFilled: 49_995, QtyTotal: 49_995, State: "BOUGHT", Slot: intPtr(0),
			PostedAtMs: &recent, CompletedAtMs: &completed, ImportedAtMs: recent},
		{Owner: recUserA, UUID: "a-water-sell", ItemID: recWater, ItemName: "Water rune",
			Price: 91, QtyFilled: 49_995, QtyTotal: 49_995, State: "SOLD", Slot: intPtr(0),
			PostedAtMs: &recent, CompletedAtMs: &completed, ImportedAtMs: recent},
		{Owner: recUserA, UUID: "a-held-earth", ItemID: recEarth, ItemName: "Earth rune", IsBuy: true,
			Price: 13, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT", Slot: intPtr(1),
			PostedAtMs: &old, CompletedAtMs: &old, ImportedAtMs: old},
		{Owner: recUserA, UUID: "a-open-arrow", ItemID: recArrow, ItemName: "Rune arrow", IsBuy: true,
			Price: 100, QtyTotal: 10, State: "BUYING", Slot: intPtr(3), PostedAtMs: &recent, ImportedAtMs: recent},
		{Owner: recUserA, UUID: "a-uncollected", ItemID: 99001, ItemName: "Uncollected",
			Price: 1, QtyTotal: 1, State: "SOLD", Slot: intPtr(4), CompletedAtMs: &old, ImportedAtMs: old},
		// Two non-departed records in one physical Slot mean missing
		// departure evidence, not two occupied Slots.
		{Owner: recUserA, UUID: "a-overlap", ItemID: 99006, ItemName: "Older uncollected",
			Price: 1, QtyTotal: 1, State: "SOLD", Slot: intPtr(4), CompletedAtMs: &old, ImportedAtMs: old},
		{Owner: recUserA, UUID: "a-detached", ItemID: 99002, ItemName: "Detached",
			Price: 1, QtyTotal: 1, State: "SELLING", Slot: intPtr(5), PostedAtMs: &old, ImportedAtMs: old},
		{Owner: recUserB, UUID: "b-water-buy", ItemID: recWater, ItemName: "Water rune", IsBuy: true,
			Price: 171, QtyFilled: 49_990, QtyTotal: 49_990, State: "BOUGHT", Slot: intPtr(0),
			PostedAtMs: &recent, CompletedAtMs: &completed, ImportedAtMs: recent},
		{Owner: recUserB, UUID: "b-water-sell", ItemID: recWater, ItemName: "Water rune",
			Price: 191, QtyFilled: 49_990, QtyTotal: 49_990, State: "SOLD", Slot: intPtr(0),
			PostedAtMs: &recent, CompletedAtMs: &completed, ImportedAtMs: recent},
		{Owner: recUserB, UUID: "b-held-arrow", ItemID: recArrow, ItemName: "Rune arrow", IsBuy: true,
			Price: 23, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT", Slot: intPtr(1),
			PostedAtMs: &old, CompletedAtMs: &old, ImportedAtMs: old},
		{Owner: recUserB, UUID: "b-open-earth", ItemID: recEarth, ItemName: "Earth rune",
			Price: 33, QtyTotal: 10, State: "SELLING", Slot: intPtr(3), PostedAtMs: &recent, ImportedAtMs: recent},
		{Owner: recUserB, UUID: "b-uncollected-1", ItemID: 99003, ItemName: "Uncollected",
			Price: 1, QtyTotal: 1, State: "SOLD", Slot: intPtr(4), CompletedAtMs: &old, ImportedAtMs: old},
		{Owner: recUserB, UUID: "b-uncollected-2", ItemID: 99004, ItemName: "Uncollected",
			Price: 1, QtyTotal: 1, State: "BOUGHT", Slot: intPtr(6), CompletedAtMs: &old, ImportedAtMs: old},
		{Owner: recUserB, UUID: "b-detached", ItemID: 99005, ItemName: "Detached",
			Price: 1, QtyTotal: 1, State: "BUYING", Slot: intPtr(7), PostedAtMs: &old, ImportedAtMs: old},
	})
	db = harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE ge_offers SET departed=1 WHERE uuid IN
		('a-water-buy','a-water-sell','a-held-earth','a-detached',
		 'b-water-buy','b-water-sell','b-held-arrow','b-detached')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Earth and Arrow are server-known holdings for A and B respectively.
	// The request holding set independently removes Scales.
	bodyA := fmt.Sprintf(`{"active_offers":[],"gold":1000000000,"slots":7,"holding":[%d]}`, recScales)
	bodyA = strings.Replace(bodyA, `"active_offers":[]`, fmt.Sprintf(`"active_offers":[{"slot":3,"item_id":%d,"is_buy":true}]`, recArrow), 1)
	bodyB := strings.Replace(bodyA, fmt.Sprint(recArrow), fmt.Sprint(recEarth), 1)
	bodyB = strings.Replace(bodyB, `"slot":3`, `"slot":1`, 1)
	bodyB = strings.Replace(bodyB, `"slots":7`, `"slots":2`, 1)
	check := func(name string, got e2eRecommendation, owner string, slots, qty, limit, lastBuy, lastSell int64, want e2eRecommendationItem) {
		t.Helper()
		if got.UserID != owner || got.RemainingSlots != int(slots) || got.OpenOffers != 1 || !slices.Equal(got.ids(), []int64{recWater}) {
			t.Errorf("%s context/items = %+v", name, got)
			return
		}
		item := got.Items[0]
		if item.Qty != qty || item.RemainingBuyLimit != limit || item.LastBuyPrice == nil ||
			*item.LastBuyPrice != lastBuy || item.LastSellPrice == nil || *item.LastSellPrice != lastSell {
			t.Errorf("%s Water = %+v", name, item)
		}
		if item.EProfit != want.EProfit || item.Score != want.Score {
			t.Errorf("%s capped profit/score = %g/%g, want %g/%g", name,
				item.EProfit, item.Score, want.EProfit, want.Score)
		}
	}
	check("A", mustRecommend(t, a, proc.BaseURL, bodyA), recUserA, 7, 5, 5, 71, 91, wantFive.Items[0])
	check("B", mustRecommend(t, b, proc.BaseURL, bodyB), recUserB, 2, 10, 10, 171, 191, wantTen.Items[0])
	withDuplicate := mustRecommend(t, a, proc.BaseURL, fmt.Sprintf(
		`{"active_offers":[{"slot":3,"item_id":892,"is_buy":true}],"gold":1000000000,"slots":7,"holding":[%d,%d]}`, recEarth, recScales))
	if !slices.Equal(withDuplicate.ids(), []int64{recWater}) {
		t.Errorf("duplicate server/request holding changed items: %v", withDuplicate.ids())
	}
	// A plausible net-free claim is used as sent, never reduced by occupancy.
	plausible := mustRecommend(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000000,"slots":2}`)
	if plausible.RemainingSlots != 2 {
		t.Errorf("plausible free Slots = %d, want 2", plausible.RemainingSlots)
	}
	// Interleaving and concurrent requests must never mix the two Portfolios.
	var wg sync.WaitGroup
	got := make([]e2eRecommendation, 4)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				got[i] = mustRecommend(t, a, proc.BaseURL, bodyA)
			} else {
				got[i] = mustRecommend(t, b, proc.BaseURL, bodyB)
			}
		}(i)
	}
	wg.Wait()
	for i, answer := range got {
		want := mustRecommend(t, a, proc.BaseURL, bodyA)
		if i%2 == 1 {
			want = mustRecommend(t, b, proc.BaseURL, bodyB)
		}
		if !reflect.DeepEqual(answer.withoutIdentity(), want.withoutIdentity()) {
			t.Errorf("concurrent answer %d differs from its own Account: %+v", i, answer)
		}
	}
	// All eight physical Slots now have occupants, so even a claim of eight
	// free Slots is capped to zero. The prior request proved occupied Slots
	// were not subtracted from an already plausible claim.
	var remaining []harness.GEOffer
	for _, slot := range []int{0, 1, 2, 5, 6, 7} {
		remaining = append(remaining, harness.GEOffer{
			Owner: recUserA, UUID: fmt.Sprintf("a-uncollected-%d", slot), ItemID: 99100 + slot,
			ItemName: "Uncollected", Price: 1, QtyTotal: 1, State: "SOLD", Slot: intPtr(slot),
			CompletedAtMs: &old, ImportedAtMs: old,
		})
	}
	w.SeedOffers(t, remaining)
	full := mustRecommend(t, a, proc.BaseURL, bodyA)
	if full.RemainingSlots != 7 || len(full.Items) != 1 || full.OpenOffers != 1 {
		t.Errorf("fully occupied Portfolio = %+v, want the client’s seven free Slots and one active Offer", full)
	}
}
