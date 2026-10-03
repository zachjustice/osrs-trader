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
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/journal"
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
	assertSameJSON(t, "offer-upload-response.json", offerUploadResponse{Accepted: 1, Unresolved: 0})
	assertSameJSON(t, "observation-batch-response.json", observationBatchResponse{
		BatchID:              "batch-1",
		AcknowledgedEventIDs: []string{"event-1", "event-2"},
		UnresolvedEvents:     []eventResult{{EventID: "event-2", Reason: journal.UnresolvedAmbiguousDuplicate}},
		RejectedEvents:       []eventResult{{EventID: "event-3", Reason: "event_id already used with different content"}},
	})
	slots := slotsResponse{Slots: make([]slotOccupancyJSON, 8)}
	for i := range slots.Slots {
		slots.Slots[i] = slotOccupancyJSON{Slot: i, Offers: []journal.ParentRecord{}}
	}
	slots.Slots[2].Offers = []journal.ParentRecord{contractParent()}
	assertSameJSON(t, "slots-response.json", slots)
}
