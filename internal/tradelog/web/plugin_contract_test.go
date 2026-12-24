package web

// plugin_contract_test.go is the server half of the RuneLite wire contract:
// the golden bodies under runelite-plugin/src/test/resources/contract are
// exactly what the plugin's FlipApiClientTest sends and accepts, and here the
// strict authenticated decoders must accept every request and the response
// types must encode every response, so a change to either side alone fails.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/tradelog/matching"
)

func pluginContractFixture(t *testing.T, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "runelite-plugin", "src", "test", "resources", "contract", name))
	if err != nil {
		t.Fatalf("read contract fixture: %v", err)
	}
	return string(body)
}

func contractRequest(body string) (*httptest.ResponseRecorder, *http.Request) {
	return httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
}

func assertSameJSON(t *testing.T, name string, got any) {
	t.Helper()
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var want, have any
	if err := json.Unmarshal([]byte(pluginContractFixture(t, name)), &want); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := json.Unmarshal(encoded, &have); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, have) {
		t.Errorf("%s: server encodes\n%s\nwant the plugin's fixture", name, encoded)
	}
}

// contractCharacter is the detected Character every Portfolio fixture is
// served for: the one character-detection-response.json assigns.
const contractCharacter = "3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93"

func contractParent() journal.ParentRecord {
	slot, spent := int64(2), int64(15)
	return journal.ParentRecord{Origin: "adopted", OfferRecord: journal.OfferRecord{
		UUID: "offer-1", ItemID: 554, ItemName: "Fire rune", IsBuy: true, Price: 5,
		QtyFilled: 3, QtyTotal: 10, Slot: &slot, State: "BUYING", Spent: &spent,
	}}
}

func TestPluginContractOfferUploadRequestDecodes(t *testing.T) {
	w, r := contractRequest(pluginContractFixture(t, "offer-upload-request.json"))
	parents, ok := decodeOfferUpload(w, r)
	if !ok {
		t.Fatalf("strict decoder refused the plugin's body: %d %s", w.Code, w.Body)
	}
	want := contractParent()
	want.Spent = nil
	if len(parents) != 1 || !reflect.DeepEqual(parents[0], want) {
		t.Errorf("parents = %+v, want [%+v]", parents, want)
	}
}

func TestPluginContractObservationBatchRequestDecodes(t *testing.T) {
	w, r := contractRequest(pluginContractFixture(t, "observation-batch-request.json"))
	batchID, parents, records, pending, ok := decodeObservationBatch(w, r)
	if !ok {
		t.Fatalf("strict decoder refused the plugin's body: %d %s", w.Code, w.Body)
	}
	if batchID != "batch-1" || len(parents) != 1 || len(records) != 3 || len(pending) != 3 {
		t.Fatalf("decoded batch=%q parents=%d records=%d pending=%d", batchID, len(parents), len(records), len(pending))
	}
	for _, p := range pending {
		if p.rejected != "" {
			t.Errorf("event %s rejected by the grammar: %s", p.eventID, p.rejected)
		}
	}
	if !records[1].QtyFilledAbsent || records[1].Kind != "departed" {
		t.Errorf("departed observation = %+v, want qty_filled absent", records[1])
	}
}

func TestPluginContractResponsesEncode(t *testing.T) {
	assertSameJSON(t, "offer-upload-response.json", offerUploadResponse{CharacterID: contractCharacter, Accepted: 1, Unresolved: 0})
	assertSameJSON(t, "observation-batch-response.json", observationBatchResponse{
		CharacterID:          contractCharacter,
		BatchID:              "batch-1",
		AcknowledgedEventIDs: []string{"event-1", "event-2"},
		UnresolvedEvents:     []eventResult{{EventID: "event-2", Reason: journal.UnresolvedAmbiguousDuplicate}},
		RejectedEvents:       []eventResult{{EventID: "event-3", Reason: "event_id already used with different content"}},
	})
	slots := slotsResponse{CharacterID: contractCharacter, Slots: make([]slotOccupancyJSON, 8)}
	for i := range slots.Slots {
		slots.Slots[i] = slotOccupancyJSON{Slot: i, Offers: []journal.ParentRecord{}}
	}
	slots.Slots[2].Offers = []journal.ParentRecord{contractParent()}
	assertSameJSON(t, "slots-response.json", slots)
}

// The recommendation, Quote and Decision contracts:
// the same fixtures the Plugin's FlipApiClientTest and PluginDtoContractTest
// hold its DTOs to.

func TestPluginContractRecommendationRequestDecodes(t *testing.T) {
	s := newTestServer(t, nil, nil)
	horizon := 240
	if !slices.Contains(s.horizonTiers(), horizon) {
		t.Skipf("the default test configuration has no %d-minute tier", horizon)
	}
	req, detail, ok := s.decodeRecommendationRequest([]byte(pluginContractFixture(t, "recommendation-request.json")))
	if !ok {
		t.Fatalf("strict decoder refused the plugin's body: %s", detail)
	}
	if !req.compare || req.gold != 1_000_000 || req.slots != 3 || !slices.Equal(req.skip, []int64{561}) ||
		!slices.Equal(req.activeOffers, []activeOffer{{Slot: 2, ItemID: 554, IsBuy: true}}) || req.horizon == nil || *req.horizon != horizon {
		t.Errorf("decoded %+v", req)
	}
}

func TestPluginContractDecisionRequestDecodes(t *testing.T) {
	d, detail, ok := decodeDecisionRequest([]byte(pluginContractFixture(t, "decision-request.json")))
	if !ok {
		t.Fatalf("strict decoder refused the plugin's body: %s", detail)
	}
	if d.DecisionID == nil || *d.DecisionID != "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55" || d.RecommendationID != 42 || d.ItemID != 555 ||
		d.Action != "accept" || d.Buy != 4 || d.Sell != 7 || d.Qty != 12_000 || d.NetUnit != 2.5 {
		t.Errorf("decoded %+v", d)
	}
}

func TestPluginContractPersonalResponsesEncode(t *testing.T) {
	int64p := func(v int64) *int64 { return &v }
	float64p := func(v float64) *float64 { return &v }
	stringp := func(v string) *string { return &v }
	const user = "f0000000-0000-4000-8000-0000000166a1"

	assertSameJSON(t, "recommendation-response.json", recommendationResponse{
		AccessDecision: mustSucceed[access.Contract](t)(access.Decide(access.Input{Assignment: access.AssignmentFree})).AccessDecision,
		Allowance:      allowanceOf(&journal.FreeUsage{Uses: 3, WindowEndMs: int64p(1_787_359_402_000)}),
		CharacterID:    contractCharacter, UserID: user, RecommendationID: 42, ScoreGeneratedAtMs: 1_787_273_002_000, RequestedAtMs: 1_787_273_010_123,
		HorizonMinutes: 240,
		Items: []recommendationItem{
			{ItemID: 555, Name: "Water rune", Buy: 4, Sell: 7, Qty: 12_000, NetUnit: 2.5, EProfit: 29_500.5, Score: 1250.75, SlotHours: float64p(2.2), ExpectedBought: float64p(11900.1), ExpectedSold: float64p(11850.2),
				InstaBuy: int64p(6), InstaSell: int64p(4), LastBuyPrice: int64p(4), LastSellPrice: int64p(7),
				FullQty: 20_000, RemainingBuyLimit: 12_000},
			{ItemID: 557, Name: "Earth rune", Buy: 3, Sell: 6, Qty: 8_000, NetUnit: 2.25, EProfit: 17_000.5, Score: 900.5, SlotHours: float64p(1.5), ExpectedBought: float64p(7900.3), ExpectedSold: float64p(7820.2),
				FullQty: 8_000, RemainingBuyLimit: 3_000_000_000},
		},
		SellGuidance:  []sellGuidance{},
		RemainingGold: 904_000, RemainingSlots: 1, OpenOffers: 4,
	})
	exhausted := mustSucceed[access.Contract](t)(access.Decide(access.Input{Assignment: access.AssignmentFree,
		Allowance: allowanceOf(&journal.FreeUsage{Uses: 101, WindowEndMs: int64p(1_787_359_402_000)})}))
	assertSameJSON(t, "recommendation-response-exhausted.json", recommendationResponse{
		AccessDecision: exhausted.AccessDecision, Allowance: exhausted.Allowance,
		CharacterID: contractCharacter, UserID: user, RecommendationID: 43, ScoreGeneratedAtMs: 1_787_273_002_000, RequestedAtMs: 1_787_273_010_123,
		HorizonMinutes: 240, Items: []recommendationItem{},
		SellGuidance: []sellGuidance{
			{ItemID: 555, Name: "Water rune", Units: 12_000, Sell: int64p(7)},
			{ItemID: 561, Name: "Nature rune", ActiveBuyOffers: 1},
		},
		RemainingGold: 904_000, RemainingSlots: 1, OpenOffers: 4,
	})
	spent := mustSucceed[access.Contract](t)(access.Decide(access.Input{Assignment: access.AssignmentFree,
		Allowance: allowanceOf(&journal.FreeUsage{Uses: 100, WindowEndMs: int64p(1_787_359_402_000)})}))
	assertSameJSON(t, "quote-response-exhausted.json", quoteResponse{CapacityReasons: []capacityReason{},
		AccessDecision: spent.AccessDecision, Allowance: spent.Allowance,
		CharacterID: contractCharacter, UserID: user, ScoreGeneratedAtMs: 1_787_273_002_000, ItemID: 555, Name: "Water rune",
		Sell: int64p(7), InstaSell: int64p(4), LastBuyPrice: int64p(4), LastSellPrice: int64p(7),
		RemainingGold: 1_000_000, RemainingSlots: 3,
		SellGuidance: &sellGuidance{ItemID: 555, Name: "Water rune", Units: 12_000, Sell: int64p(7)},
	})
	assertSameJSON(t, "quote-response.json", quoteResponse{CapacityReasons: []capacityReason{},
		AccessDecision: mustSucceed[access.Contract](t)(access.Decide(access.Input{Assignment: access.AssignmentFree})).AccessDecision,
		Allowance:      allowanceOf(&journal.FreeUsage{Uses: 3, WindowEndMs: int64p(1_787_359_402_000)}),
		CharacterID:    contractCharacter, UserID: user, ScoreGeneratedAtMs: 1_787_273_002_000, ItemID: 555, Name: "Water rune",
		Buy: int64p(4), Sell: int64p(7), Qty: int64p(12_000), NetUnit: float64p(2.5), EProfit: float64p(29_500.5),
		Score: float64p(1250.75), FullQty: int64p(20_000), LiveCapped: true,
		InstaBuy: int64p(6), InstaSell: int64p(4), LastBuyPrice: int64p(4), LastSellPrice: int64p(7),
		RemainingGold: 1_000_000, RemainingSlots: 3, OpenOffers: 0, RemainingBuyLimit: 12_000,
	})
	assertSameJSON(t, "quote-response-full.json", quoteResponse{CapacityReasons: []capacityReason{},
		AccessDecision: mustSucceed[access.Contract](t)(access.Decide(access.Input{Assignment: access.AssignmentFree})).AccessDecision,
		Allowance:      allowanceOf(&journal.FreeUsage{Uses: 3, WindowEndMs: int64p(1_787_359_402_000)}),
		CharacterID:    contractCharacter, UserID: user, ScoreGeneratedAtMs: 1_787_273_002_000, ItemID: 557, Name: "Earth rune",
		Buy: int64p(3), Sell: int64p(6), Qty: int64p(8_000), NetUnit: float64p(2.25), EProfit: float64p(17_000.5),
		Score: float64p(900.5), FullQty: int64p(8_000),
		InstaBuy: int64p(5), InstaSell: int64p(3),
		RemainingGold: 1_000_000, RemainingSlots: 3, RemainingBuyLimit: 10_000,
	})
	assertSameJSON(t, "quote-response-capped-zero.json", quoteResponse{
		CapacityReasons: []capacityReason{reasonSlots, reasonBuyLimitEstimate},
		AccessDecision:  mustSucceed[access.Contract](t)(access.Decide(access.Input{Assignment: access.AssignmentFree})).AccessDecision,
		Allowance:       allowanceOf(&journal.FreeUsage{Uses: 3, WindowEndMs: int64p(1_787_359_402_000)}),
		CharacterID:     contractCharacter, UserID: user, ScoreGeneratedAtMs: 1_787_273_002_000, ItemID: 555, Name: "Water rune",
		Buy: int64p(4), Sell: int64p(7), Qty: int64p(0), NetUnit: float64p(2.5), EProfit: float64p(0),
		Score: float64p(0), FullQty: int64p(20_000), LiveCapped: true,
		InstaBuy: int64p(6), InstaSell: int64p(4), LastBuyPrice: int64p(4), LastSellPrice: int64p(7),
		RemainingGold: 1_000_000, RemainingSlots: 0, RemainingBuyLimit: 12_000,
	})
	assertSameJSON(t, "quote-response-no-plan.json", quoteResponse{CapacityReasons: []capacityReason{},
		AccessDecision: mustSucceed[access.Contract](t)(access.Decide(access.Input{Assignment: access.AssignmentFree})).AccessDecision,
		CharacterID:    contractCharacter, UserID: user, ScoreGeneratedAtMs: 1_787_273_002_000, ItemID: 11212, Name: "Dragon arrow",
		Rejected: stringp("history too sparse"), RemainingGold: 1_000_000, RemainingSlots: 3, RemainingBuyLimit: 11_000,
	})
	assertSameJSON(t, "last-buy-response.json", lastBuyResponse{CharacterID: contractCharacter, ItemID: 554, LastBuyPrice: int64p(4)})
	assertSameJSON(t, "last-buy-response-never-bought.json", lastBuyResponse{CharacterID: contractCharacter, ItemID: 561})
	buyPosted, buyDone := int64(1_787_273_000_000), int64(1_787_273_100_000)
	assertSameJSON(t, "flips-response.json", flipsResponse{CharacterID: contractCharacter, HeldBuys: &[]heldBuy{{ItemID: 554, Name: "Fire rune", Bought: 1600, Remaining: 600, Cost: int64p(2400), BoughtAtMs: &buyDone}}, SummaryResult: matching.Summarize([]matching.MatchedLot{
		{ItemID: 554, ItemName: "Fire rune", Qty: 1000, BuyPrice: 4, SellPrice: 7, BuyPostedAtMs: &buyPosted,
			BuyCompletedAtMs: &buyDone, SellCompletedAtMs: 1_787_276_600_000, BuyUUID: "buy-1", SellUUID: "sell-1"},
		{ItemID: 561, ItemName: "Nature rune", Qty: 10, BuyPrice: 100, SellPrice: 110,
			SellCompletedAtMs: 1_787_276_700_000, BuyUUID: "buy-2", SellUUID: "sell-2"},
	})})
	assertSameJSON(t, "decision-response.json", decisionResponse{CharacterID: contractCharacter, Recorded: true})
	assertSameJSON(t, "error-response.json", errorBody{
		Detail: "This Idempotency-Key already answered a different request; use a new key for new inputs.",
		Code:   "idempotency_key_reused",
	})
}

func TestPluginContractCharacterDetectionRequestDecodes(t *testing.T) {
	d, code, detail := decodeCharacterDetection([]byte(pluginContractFixture(t, "character-detection-request.json")))
	if detail != "" {
		t.Fatalf("strict decoder refused the plugin's body: %s %s", code, detail)
	}
	want, err := journal.ParseAccountHash("7364519283746501928")
	if err != nil {
		t.Fatal(err)
	}
	if d.AccountHash != want || d.DisplayName != "Zezima" || d.Membership != journal.MembershipMember {
		t.Errorf("decoded %+v", d)
	}
}

func TestPluginContractCharacterDetectionResponsesEncode(t *testing.T) {
	observed := int64(1_787_273_010_000)
	assertSameJSON(t, "character-detection-response.json", mustSucceed[characterDetectionResponse](t)(toCharacterDetectionResponse(journal.CharacterDetectionResult{
		Outcome: journal.DetectionAssigned,
		Character: &journal.Character{
			CharacterID: "3d0c8a2e-5b1f-4c7a-9e2d-8f6b4a1c0e93", DisplayName: "Zezima", Primary: true,
			LinkedAtMs: 1_787_273_000_000, Membership: journal.MembershipMember, MembershipObservedAtMs: &observed,
			Access: journal.AccessActive, SlotKind: journal.SlotFree, FreeUsage: &journal.FreeUsage{}, SlotCapacity: 1,
		},
	})))
	assertSameJSON(t, "character-detection-response-inactive.json", mustSucceed[characterDetectionResponse](t)(toCharacterDetectionResponse(journal.CharacterDetectionResult{
		Outcome: journal.DetectionInactive,
		Character: &journal.Character{
			CharacterID: "8a4e2c6f-0d3b-4f1e-a5c7-2b9d6e8f1a04", LinkedAtMs: 1_787_273_000_000,
			Membership: journal.MembershipUnknown, Access: journal.AccessNoCapacity, SlotCapacity: 1,
		},
	})))
	deadline := int64(1_789_865_000_000)
	assertSameJSON(t, "character-detection-response-cooldown.json", mustSucceed[characterDetectionResponse](t)(toCharacterDetectionResponse(journal.CharacterDetectionResult{
		Outcome: journal.DetectionInactive,
		Character: &journal.Character{
			CharacterID: "5c7e1a9d-3f2b-4d8e-b6a0-9e4c2f7d1b35", DisplayName: "Alt Operator", LinkedAtMs: 1_787_273_000_000,
			Membership: journal.MembershipF2P, MembershipObservedAtMs: &observed,
			Access: journal.AccessCooldown, ReassignmentDeadlineMs: &deadline, SlotCapacity: 3,
		},
	})))
	assertSameJSON(t, "character-inactive-response.json", characterInactiveBody{
		Detail: "This Character needs an assignment to receive advice.", Code: "character_inactive",
		Character: mustSucceed[*characterJSON](t)(toCharacterJSON(journal.Character{
			CharacterID: "5c7e1a9d-3f2b-4d8e-b6a0-9e4c2f7d1b35", DisplayName: "Alt Operator", LinkedAtMs: 1_787_273_000_000,
			Membership: journal.MembershipF2P, MembershipObservedAtMs: &observed,
			Access: journal.AccessNoCapacity, SlotCapacity: 3, Payment: journal.PaymentPending,
		})),
	})
	assertSameJSON(t, "billing-context-response.json", billingContextResponse{CharacterID: "5c7e1a9d-3f2b-4d8e-b6a0-9e4c2f7d1b35",
		WebsitePath: billingContextWebsitePath + "6f3b2a10-4c8e-4d2f-9a7b-1e5c3d8f0a44",
	})
	assertSameJSON(t, "character-detection-response-confirmation.json", mustSucceed[characterDetectionResponse](t)(toCharacterDetectionResponse(journal.CharacterDetectionResult{
		Outcome:          journal.DetectionConfirmationNeeded,
		ConnectionHandle: auth.ConnectionHandle("BwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyAhIiMkJSY"),
	})))
}

// mustSucceed returns a constructor's value, failing the test on its error.
func mustSucceed[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// quoteVariantFixtures are the Quote fixtures, one per variant the server
// may encode.
var quoteVariantFixtures = []string{
	"quote-response-no-plan.json", "quote-response.json", "quote-response-capped-zero.json",
	"quote-response-full.json", "quote-response-exhausted.json",
}

func decodeQuoteFixture(t *testing.T, name string, edit func(map[string]any)) quoteResponse {
	t.Helper()
	var members map[string]any
	if err := json.Unmarshal([]byte(pluginContractFixture(t, name)), &members); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if edit != nil {
		edit(members)
	}
	raw, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	var q quoteResponse
	if err := json.Unmarshal(raw, &q); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return q
}

func TestPluginContractQuoteFixturesAreEachOneVariant(t *testing.T) {
	for _, name := range quoteVariantFixtures {
		q := decodeQuoteFixture(t, name, nil)
		if err := q.checkVariant(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A priced proposal the market or profile rejected is still a proposal.
	rejected := decodeQuoteFixture(t, "quote-response-full.json", func(m map[string]any) { m["rejected"] = "spread too thin" })
	if err := rejected.checkVariant(); err != nil {
		t.Errorf("priced-but-rejected proposal: %v", err)
	}
	// An exhausted Quote for an item with nothing to sell carries no prices.
	nothingToSell := decodeQuoteFixture(t, "quote-response-exhausted.json", func(m map[string]any) {
		m["sell"], m["insta_sell"], m["sell_guidance"] = nil, nil, nil
	})
	if err := nothingToSell.checkVariant(); err != nil {
		t.Errorf("exhausted Quote without guidance: %v", err)
	}
}

func TestPluginContractQuoteRejectsMixedVariants(t *testing.T) {
	guidance := map[string]any{"item_id": 555, "name": "Water rune", "units": 12000, "active_buy_offers": 0, "sell": 7}
	mixed := map[string]struct {
		fixture string
		edit    func(map[string]any)
	}{
		"live_capped without a proposal":      {"quote-response-no-plan.json", func(m map[string]any) { m["live_capped"] = true }},
		"buy price without a proposal":        {"quote-response-no-plan.json", func(m map[string]any) { m["buy"] = 4 }},
		"full_qty without a proposal":         {"quote-response-no-plan.json", func(m map[string]any) { m["full_qty"] = 20000 }},
		"proposal missing its qty":            {"quote-response.json", func(m map[string]any) { m["qty"] = nil }},
		"proposal missing its sell":           {"quote-response.json", func(m map[string]any) { m["sell"] = nil }},
		"capped proposal not live_capped":     {"quote-response.json", func(m map[string]any) { m["live_capped"] = false }},
		"full proposal live_capped":           {"quote-response-full.json", func(m map[string]any) { m["live_capped"] = true }},
		"qty above full_qty":                  {"quote-response-full.json", func(m map[string]any) { m["qty"], m["live_capped"] = 9000, true }},
		"negative qty":                        {"quote-response-capped-zero.json", func(m map[string]any) { m["qty"] = -1 }},
		"zero qty with a profit":              {"quote-response-capped-zero.json", func(m map[string]any) { m["e_profit"] = 1.5 }},
		"zero qty with a score":               {"quote-response-capped-zero.json", func(m map[string]any) { m["score"] = 2.5 }},
		"proposal with sell guidance":         {"quote-response.json", func(m map[string]any) { m["sell_guidance"] = guidance }},
		"no proposal with sell guidance":      {"quote-response-no-plan.json", func(m map[string]any) { m["sell_guidance"] = guidance }},
		"sell-only with a buy price":          {"quote-response-exhausted.json", func(m map[string]any) { m["buy"] = 4 }},
		"sell-only with a quantity":           {"quote-response-exhausted.json", func(m map[string]any) { m["qty"], m["full_qty"] = 0, 20000 }},
		"sell-only live_capped":               {"quote-response-exhausted.json", func(m map[string]any) { m["live_capped"] = true }},
		"sell-only with a rejection":          {"quote-response-exhausted.json", func(m map[string]any) { m["rejected"] = "history too sparse" }},
		"sell-only with insta_buy":            {"quote-response-exhausted.json", func(m map[string]any) { m["insta_buy"] = 6 }},
		"sell-only with a capacity reason":    {"quote-response-exhausted.json", func(m map[string]any) { m["capacity_reasons"] = []string{"slots"} }},
		"sell-only with a buy limit":          {"quote-response-exhausted.json", func(m map[string]any) { m["remaining_buy_limit"] = 12000 }},
		"sell-only priced without guidance":   {"quote-response-exhausted.json", func(m map[string]any) { m["sell_guidance"] = nil }},
		"sell-only guidance at another price": {"quote-response-exhausted.json", func(m map[string]any) { m["sell"] = 8 }},
	}
	for name, tc := range mixed {
		q := decodeQuoteFixture(t, tc.fixture, tc.edit)
		if err := q.checkVariant(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOutstandingPreservesRemainder(t *testing.T) {
	// 11 gp for three units allocates 3 to the first sale and 8 to the remaining two.
	spent := int64(11)
	rows := outstanding([]journal.HeldPurchase{
		{Buy: journal.Offer{OfferRecord: journal.OfferRecord{QtyFilled: 3, Price: 5, Spent: &spent}}, Remaining: 2},
		{Buy: journal.Offer{OfferRecord: journal.OfferRecord{QtyFilled: 1, Price: 100}}, Remaining: 1},
	})
	if rows[0].Cost == nil || *rows[0].Cost != 8 || rows[1].Cost != nil {
		t.Fatalf("outstanding costs: %v", rows)
	}
}
