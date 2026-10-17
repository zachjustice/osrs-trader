package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// Exercise the same live context through both public personal advice routes.
func TestPersonalAdviceUsesCompleteClientOffers(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	seedOffersFor(t, f.s, recOwnerA, offerRecord("stale-open", true, 1000, 0, "BUYING", i64(1), recFree, "free"))
	live := `[{"slot":1,"item_id":102,"is_buy":true},{"slot":2,"item_id":102,"is_buy":false}]`
	// recFree is 101; the stale unfilled journal offer cannot exclude it.
	got := decodeRecs(t, postRecs(f.a, `{"gold":1000000000,"slots":6,"active_offers":`+live+`}`))
	if got.RemainingSlots != 6 || got.OpenOffers != 2 || !slices.Contains(recItemIDs(got), recFree) || slices.Contains(recItemIDs(got), int64(102)) {
		t.Fatalf("live offers ignored: %+v", got)
	}
	for _, id := range []int64{recFree, 102} {
		q := decodeQuote(t, getQuote(f.a, id, "horizon=30&gold=1000000000&slots=6&active_offers="+url.QueryEscape(live)))
		if slices.Contains(q.CapacityReasons, "open_offer") != (id == 102) {
			t.Fatalf("wrong active-offer capacity reason: %+v", q)
		}
		if q.OpenOffers != 2 || q.RemainingSlots != 6 || q.Qty == nil || (id == 102 && *q.Qty != 0) || (id == recFree && *q.Qty == 0) {
			t.Fatalf("quote disagrees: %+v", q)
		}
	}
}

func TestPersonalAdviceRequiresExplicitActiveOffers(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	for _, raw := range []string{"", "null", `{}`, `[{"slot":0,"item_id":1}]`, `[{"slot":0,"item_id":1,"is_buy":true},{"slot":0,"item_id":2,"is_buy":false}]`, `[{"slot":8,"item_id":1,"is_buy":true}]`} {
		field, query := "", ""
		if raw != "" {
			field = `,"active_offers":` + raw
			query = "&active_offers=" + url.QueryEscape(raw)
		}
		if rr := postRecs(f.a, `{"gold":1,"slots":1`+field+`}`); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("recommendations accepts %q: %d", raw, rr.Code)
		}
		if rr := getQuote(f.a, recFree, "horizon=30&gold=1&slots=1"+query); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("quote accepts %q: %d", raw, rr.Code)
		}
	}
}

// Free Slots and active Offers come from one game-state read, so together
// they never claim more than the Grand Exchange's eight Slots.
func TestPersonalAdviceRejectsMoreSlotsThanExist(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	live := `[{"slot":1,"item_id":102,"is_buy":true},{"slot":2,"item_id":103,"is_buy":false}]`
	if rr := postRecs(f.a, `{"gold":1,"slots":7,"active_offers":`+live+`}`); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("recommendations accepts 7 free Slots beside 2 active Offers: %d", rr.Code)
	}
	if rr := getQuote(f.a, recFree, "horizon=30&gold=1&slots=7&active_offers="+url.QueryEscape(live)); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("quote accepts 7 free Slots beside 2 active Offers: %d", rr.Code)
	}
}

func TestSharedHoldingsIgnoreEarlierUnrelatedSales(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	seedOffersFor(t, f.s, recOwnerA,
		offerRecord("old-sale", false, 1100, 20, "SOLD", i64(1000), recFree, "free"),
		offerRecord("new-partial-buy", true, 1000, 8, "CANCELLED_BUY", i64(2000), recFree, "free"),
		offerRecord("partial-sale", false, 1100, 3, "SOLD", i64(3000), recFree, "free"),
	)
	body := `{"gold":1000000000,"slots":8,"active_offers":[]}`
	held := decodeRecs(t, postRecs(f.a, body))
	if slices.Contains(recItemIDs(held), recFree) {
		t.Fatal("partial holdings were cancelled by unrelated earlier sales")
	}
	q := decodeQuote(t, getQuote(f.a, recFree, "horizon=30&gold=1000000000&slots=8&active_offers=[]"))
	if q.Qty == nil || *q.Qty != 0 || q.FullQty == nil || !slices.Contains(q.CapacityReasons, "held_item") {
		t.Fatalf("held quote lost its market proposal: %+v", q)
	}
	seedOffersFor(t, f.s, recOwnerA, offerRecord("remaining-sale", false, 1100, 5, "SOLD", i64(4000), recFree, "free"))
	cleared := decodeRecs(t, postRecs(f.a, body))
	if !slices.Contains(recItemIDs(cleared), recFree) {
		t.Fatal("selling remainder did not clear holding")
	}
	if b := decodeRecs(t, postRecs(f.b, fmt.Sprintf(`{"gold":1000000000,"slots":8,"active_offers":[],"horizon_minutes":30}`))); !slices.Contains(recItemIDs(b), recFree) {
		t.Fatal("holdings leaked to another account")
	}
}

func TestLiveOffersArePartOfRecommendationIdentity(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const key = "26602660-2660-4660-8660-266026602660"
	body := `{"gold":1000000000,"slots":6,"active_offers":[{"slot":1,"item_id":102,"is_buy":true},{"slot":2,"item_id":103,"is_buy":false}]}`
	first := postRecsKeyed(f.a, key, body)
	decodeRecs(t, first)
	reordered := strings.Replace(body, `[{"slot":1,"item_id":102,"is_buy":true},{"slot":2,"item_id":103,"is_buy":false}]`, `[{"slot":2,"item_id":103,"is_buy":false},{"slot":1,"item_id":102,"is_buy":true}]`, 1)
	if retry := postRecsKeyed(f.a, key, reordered); retry.Code != http.StatusOK || retry.Body.String() != first.Body.String() {
		t.Fatal("snapshot order changed identity")
	}
	for _, changed := range []string{strings.Replace(body, `"slot":1`, `"slot":0`, 1), strings.Replace(body, `"is_buy":true`, `"is_buy":false`, 1), strings.Replace(body, `"item_id":102`, `"item_id":104`, 1)} {
		if rr := postRecsKeyed(f.a, key, changed); rr.Code != http.StatusConflict {
			t.Fatalf("changed live input = %d, want409", rr.Code)
		}
	}
	seedOffersFor(t, f.s, recOwnerA, offerRecord("new-stock", true, 1000, 8, "BOUGHT", i64(4000), recFree, "free"))
	if retry := postRecsKeyed(f.a, key, body); retry.Body.String() != first.Body.String() {
		t.Fatal("history changed request identity")
	}
}

func TestRecommendationSavesEffectivePersonalContext(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	seedOffersFor(t, f.s, recOwnerA, offerRecord("held", true, 1000, 8, "BOUGHT", i64(nowMS()), recFree, "free"))
	got := decodeRecs(t, postRecs(f.a, `{"gold":1000000,"slots":7,"active_offers":[{"slot":2,"item_id":102,"is_buy":false}],"skip":[103]}`))
	owner, err := openJournal(t, f.s.journalPath).ForUser(recOwnerA)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := mustTestPortfolio(t, owner).GetRecommendation(got.RecommendationID)
	if err != nil || saved == nil {
		t.Fatalf("saved recommendation: %v %v", saved, err)
	}
	encoded, err := json.Marshal(saved.Config["personal_context"])
	if err != nil {
		t.Fatal(err)
	}
	var context struct {
		Active  []activeOffer   `json:"active_offers"`
		Holding map[int64]int64 `json:"holding_quantities"`
		Recent  map[int64]int64 `json:"recent_buys_estimate"`
		Skip    []int64         `json:"skip"`
	}
	if err := json.Unmarshal(encoded, &context); err != nil {
		t.Fatal(err)
	}
	if len(context.Active) != 1 || context.Active[0] != (activeOffer{Slot: 2, ItemID: 102, IsBuy: false}) || context.Holding[recFree] != 8 || context.Recent[recFree] != 8 || !slices.Equal(context.Skip, []int64{103}) {
		t.Fatalf("saved context missing effective inputs: %s", encoded)
	}
}
