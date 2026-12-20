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

	"github.com/zachjustice/osrs-trader/internal/access"
	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/tradelog/matching"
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
	if req.gold != 1_000_000 || req.slots != 3 || !slices.Equal(req.skip, []int64{561}) ||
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
			{ItemID: 555, Name: "Water rune", Buy: 4, Sell: 7, Qty: 12_000, NetUnit: 2.5, EProfit: 29_500.5, Score: 1250.75,
				InstaBuy: int64p(6), InstaSell: int64p(4), LastBuyPrice: int64p(4), LastSellPrice: int64p(7),
				FullQty: 20_000, RemainingBuyLimit: 12_000},
			{ItemID: 557, Name: "Earth rune", Buy: 3, Sell: 6, Qty: 8_000, NetUnit: 2.25, EProfit: 17_000.5, Score: 900.5,
				FullQty: 8_000, RemainingBuyLimit: 3_000_000_000},
		},
		SellGuidance:  []sellGuidance{},
		RemainingGold: 904_000, RemainingSlots: 1, OpenOffers: 4,
	})
	exhausted := mustSucceed[access.Contract](t)(access.Decide(access.Input{Assignment: access.AssignmentFree,
		Allowance: allowanceOf(&journal.FreeUsage{Uses: 11, WindowEndMs: int64p(1_787_359_402_000)})}))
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
		Allowance: allowanceOf(&journal.FreeUsage{Uses: 10, WindowEndMs: int64p(1_787_359_402_000)})}))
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
	assertSameJSON(t, "quote-response-no-plan.json", quoteResponse{CapacityReasons: []capacityReason{},
		AccessDecision: mustSucceed[access.Contract](t)(access.Decide(access.Input{Assignment: access.AssignmentFree})).AccessDecision,
		CharacterID:    contractCharacter, UserID: user, ScoreGeneratedAtMs: 1_787_273_002_000, ItemID: 11212, Name: "Dragon arrow",
		Rejected: stringp("history too sparse"), RemainingGold: 1_000_000, RemainingSlots: 3, RemainingBuyLimit: 11_000,
	})
	assertSameJSON(t, "last-buy-response.json", lastBuyResponse{CharacterID: contractCharacter, ItemID: 554, LastBuyPrice: int64p(4)})
	assertSameJSON(t, "last-buy-response-never-bought.json", lastBuyResponse{CharacterID: contractCharacter, ItemID: 561})
	buyPosted, buyDone := int64(1_787_273_000_000), int64(1_787_273_100_000)
	assertSameJSON(t, "flips-response.json", flipsResponse{CharacterID: contractCharacter, SummaryResult: matching.Summarize([]matching.MatchedLot{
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
