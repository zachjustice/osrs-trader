package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

func TestRunCommandRemoved(t *testing.T) {
	w := harness.NewWorkdir(t)
	result := w.RunRaw(t, "", 0, "run", "--live")
	if result.ExitCode == 0 || !strings.Contains(result.Stderr, "unknown command") {
		t.Fatalf("removed run command: exit=%d stderr=%q", result.ExitCode, result.Stderr)
	}
}

// This drives the compiled localhost server with the currently shipped
// Plugin's recommendation and observation shapes, plus an existing history
// file. The server must keep this path working until the authenticated Plugin
// cutover is ready.
func TestLocalPluginStillReadsHistoryAndAcknowledgesObservations(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, marketFixtureConfig())
	w.SeedDefaultOwner(t)
	total := int64(100)
	w.WriteTrades(t, harness.PluginJSON([]harness.TradeOffers{{
		ItemID: 561, Name: "Nature rune",
		Offers: []map[string]any{harness.PluginOffer("from-file", true, 145, 0, "BUYING", nil,
			harness.PluginOfferOpts{TQIT: &total})},
	}}))
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := w.StartLocalWeb(t, fw.BaseURL(), marketFixtureNow, harness.DefaultOwnerID)

	var shortlist struct {
		RunID          *int64            `json:"run_id"`
		GeneratedAt    *float64          `json:"generated_at"`
		Items          []json.RawMessage `json:"items"`
		RemainingGold  *int64            `json:"remaining_gold"`
		RemainingSlots *int              `json:"remaining_slots"`
		OpenOffers     *int              `json:"open_offers"`
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec, err := proc.Client.Get(proc.BaseURL + "/api/recommendations?gold=1000000&horizon=480")
		if err != nil {
			t.Fatal(err)
		}
		if rec.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(rec.Body)
			rec.Body.Close()
			t.Fatalf("legacy recommendations = %d: %s", rec.StatusCode, body)
		}
		err = json.NewDecoder(rec.Body).Decode(&shortlist)
		rec.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(shortlist.Items) > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if shortlist.RunID == nil || shortlist.GeneratedAt == nil || len(shortlist.Items) == 0 ||
		shortlist.RemainingGold == nil || shortlist.OpenOffers == nil || *shortlist.OpenOffers != 1 ||
		shortlist.RemainingSlots == nil || *shortlist.RemainingSlots != 7 {
		t.Fatalf("history file or Plugin shortlist contract missing from local recommendations: %+v", shortlist)
	}
	var item map[string]json.RawMessage
	if err := json.Unmarshal(shortlist.Items[0], &item); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"item_id", "name", "buy", "sell", "qty", "net_unit", "e_profit", "score", "insta_buy", "insta_sell", "last_buy_price", "last_sell_price", "full_qty", "remaining_buy_limit"} {
		if _, ok := item[field]; !ok {
			t.Fatalf("Plugin shortlist item missing %q: %s", field, shortlist.Items[0])
		}
	}
	for _, field := range []string{"item_id", "buy", "sell", "qty", "net_unit", "e_profit", "score", "full_qty", "remaining_buy_limit"} {
		if bytes.Equal(item[field], []byte("null")) {
			t.Fatalf("Plugin shortlist item has null %q: %s", field, shortlist.Items[0])
		}
		var number float64
		if err := json.Unmarshal(item[field], &number); err != nil {
			t.Fatalf("Plugin shortlist item %q is not numeric: %v", field, err)
		}
	}
	var name string
	if err := json.Unmarshal(item["name"], &name); err != nil || name == "" {
		t.Fatalf("Plugin shortlist item name = %q, error=%v", name, err)
	}

	batch := []byte(`{"batch_id":"legacy-batch","sent_at_ms":5000,"offers":[{"uuid":"from-plugin","item_id":554,"item_name":"Fire rune","is_buy":true,"price":6,"qty_filled":0,"qty_total":50,"slot":1,"state":"BUYING","posted_at_ms":1000}],"observations":[{"event_id":"legacy-event","offer_uuid":"from-plugin","offer_seq":0,"observed_at_ms":1000,"qty_filled":0,"state":"BUYING","kind":"posted"}]}`)
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := proc.Client.Post(proc.BaseURL+"/api/offer-observations", "application/json", bytes.NewReader(batch))
		if err != nil {
			t.Fatal(err)
		}
		var ack struct {
			BatchID              string            `json:"batch_id"`
			AcknowledgedEventIDs []string          `json:"acknowledged_event_ids"`
			RejectedEvents       []json.RawMessage `json:"rejected_events"`
		}
		decodeErr := json.NewDecoder(resp.Body).Decode(&ack)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || decodeErr != nil || ack.BatchID != "legacy-batch" ||
			len(ack.AcknowledgedEventIDs) != 1 || ack.AcknowledgedEventIDs[0] != "legacy-event" || ack.RejectedEvents == nil || len(ack.RejectedEvents) != 0 {
			t.Fatalf("legacy batch attempt %d: status=%d ack=%+v decode=%v", attempt+1, resp.StatusCode, ack, decodeErr)
		}
	}

	resp, err := proc.Client.Get(proc.BaseURL + "/api/offers")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var offers []struct {
		UUID string `json:"uuid"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&offers); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("read local offers: status=%d decode=%v", resp.StatusCode, err)
	}
	if len(offers) != 2 {
		t.Fatalf("local Portfolio after retry has %d offers, want 2: %+v", len(offers), offers)
	}
}
