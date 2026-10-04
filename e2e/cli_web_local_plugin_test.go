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
// Plugin's recommendation and observation shapes. The server must keep this
// path working until the authenticated Plugin cutover is ready. Its open
// Offer comes from the journal; an Offer History File sitting in the
// server's HOME is never read.
func TestLocalPluginServesJournalOffersAndIgnoresHistoryFile(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, marketFixtureConfig())
	w.SeedDefaultOwner(t)
	seedLocalFixturePreferences(t, w)
	total := int64(100)
	w.SeedOffers(t, []harness.GEOffer{{
		Owner: harness.DefaultOwnerID, UUID: "from-journal", ItemID: 561, ItemName: "Nature rune",
		IsBuy: true, Price: 145, QtyFilled: 0, QtyTotal: total, State: "BUYING",
		ImportedAtMs: 1_000,
	}})
	// A second open Offer in the Offer History File must never be counted.
	w.WriteTrades(t, harness.PluginJSON([]harness.TradeOffers{{
		ItemID: 561, Name: "Nature rune",
		Offers: []map[string]any{harness.PluginOffer("from-file", true, 145, 0, "BUYING", nil,
			harness.PluginOfferOpts{TQIT: &total})},
	}}))
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := w.StartLocalWeb(t, fw.BaseURL(), marketFixtureNow, harness.DefaultOwnerID)

	var shortlist struct {
		RecommendationID *int64            `json:"run_id"`
		GeneratedAt      *float64          `json:"generated_at"`
		Items            []json.RawMessage `json:"items"`
		RemainingGold    *int64            `json:"remaining_gold"`
		RemainingSlots   *int              `json:"remaining_slots"`
		OpenOffers       *int              `json:"open_offers"`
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
	if shortlist.RecommendationID == nil || shortlist.GeneratedAt == nil || len(shortlist.Items) == 0 ||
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

// TestLocalPluginStillUploadsTheShippedOfferFormat is issue #120's
// compatibility gate: the loopback adapter keeps accepting the currently
// shipped Plugin Offer format on POST /api/offers, scoped to its configured
// Account, until the RuneLite login feature switches the Plugin over. The
// authenticated route refuses this same body (see
// TestWebOfferUploadRefusesTheShippedFormat).
func TestLocalPluginStillUploadsTheShippedOfferFormat(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, marketFixtureConfig())
	w.SeedDefaultOwner(t)
	seedLocalFixturePreferences(t, w)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := w.StartLocalWeb(t, fw.BaseURL(), marketFixtureNow, harness.DefaultOwnerID)

	shipped := `[{"id":561,"name":"Nature rune","offer":{"uuid":"shipped-1","b":true,"p":145,"cQIT":40,"tQIT":100,"st":"BUYING","t":1000000}}]`
	resp, err := proc.Client.Post(proc.BaseURL+"/api/offers", "application/json", strings.NewReader(shipped))
	if err != nil {
		t.Fatal(err)
	}
	var ack map[string]any
	decodeErr := json.NewDecoder(resp.Body).Decode(&ack)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || decodeErr != nil || ack["accepted"] != float64(1) {
		t.Fatalf("shipped upload: status=%d ack=%v decode=%v", resp.StatusCode, ack, decodeErr)
	}

	listed, err := proc.Client.Get(proc.BaseURL + "/api/offers")
	if err != nil {
		t.Fatal(err)
	}
	defer listed.Body.Close()
	var offers []struct {
		UUID      string `json:"uuid"`
		QtyFilled int64  `json:"qty_filled"`
	}
	if err := json.NewDecoder(listed.Body).Decode(&offers); err != nil || listed.StatusCode != http.StatusOK {
		t.Fatalf("read local offers: status=%d decode=%v", listed.StatusCode, err)
	}
	if len(offers) != 1 || offers[0].UUID != "shipped-1" || offers[0].QtyFilled != 40 {
		t.Fatalf("local Portfolio = %+v, want the shipped offer for the configured Account", offers)
	}
}

// shippedObservationBatch is the currently shipped Plugin's observation batch
// exactly as its Gson transport serializes it: abbreviated Parents with no
// origin, and null members omitted rather than sent as null.
const shippedObservationBatch = `{"batch_id":"shipped-1","sent_at_ms":5000,` +
	`"offers":[{"uuid":"shipped-offer","item_id":554,"item_name":"Fire rune","is_buy":true,"price":6,"qty_filled":20,"qty_total":100,"slot":1,"state":"BUYING","posted_at_ms":1000,"spent":120}],` +
	`"observations":[{"event_id":"shipped-e0","offer_uuid":"shipped-offer","offer_seq":0,"observed_at_ms":1000,"qty_filled":0,"state":"BUYING","kind":"posted"},` +
	`{"event_id":"shipped-e1","offer_uuid":"shipped-offer","offer_seq":1,"observed_at_ms":2000,"qty_filled":20,"spent":120,"state":"BUYING","kind":"fill_change"}]}`

// TestLocalPluginReplaysTheShippedObservationBatchAfterALostResponse is
// issue #121's compatibility gate: the loopback adapter keeps the shipped
// durable-outbox contract. The first response is lost, so the outbox
// redelivers those events beside a newer one under a new batch_id, and then
// redelivers that batch once more; every accepted event is acknowledged each
// time, and the journal holds each event and the Offer exactly once. The
// authenticated route refuses this same body (see
// TestWebObservationBatchRefusesTheShippedFormat).
func TestLocalPluginReplaysTheShippedObservationBatchAfterALostResponse(t *testing.T) {
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, marketFixtureConfig())
	w.SeedDefaultOwner(t)
	seedLocalFixturePreferences(t, w)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := w.StartLocalWeb(t, fw.BaseURL(), marketFixtureNow, harness.DefaultOwnerID)

	post := func(body string) (int, string) {
		t.Helper()
		resp, err := proc.Client.Post(proc.BaseURL+"/api/offer-observations", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readAndClose(t, resp)
	}
	// Committed, but the Plugin never sees this response.
	if status, body := post(shippedObservationBatch); status != http.StatusOK {
		t.Fatalf("first delivery = %d: %s", status, body)
	}

	redelivery := `{"batch_id":"shipped-2","sent_at_ms":9000,` +
		`"offers":[{"uuid":"shipped-offer","item_id":554,"item_name":"Fire rune","is_buy":true,"price":6,"qty_filled":100,"qty_total":100,"slot":1,"state":"BOUGHT","completed_at_ms":3000,"posted_at_ms":1000,"spent":600}],` +
		`"observations":[{"event_id":"shipped-e0","offer_uuid":"shipped-offer","offer_seq":0,"observed_at_ms":1000,"qty_filled":0,"state":"BUYING","kind":"posted"},` +
		`{"event_id":"shipped-e1","offer_uuid":"shipped-offer","offer_seq":1,"observed_at_ms":2000,"qty_filled":20,"spent":120,"state":"BUYING","kind":"fill_change"},` +
		`{"event_id":"shipped-e2","offer_uuid":"shipped-offer","offer_seq":2,"observed_at_ms":3000,"qty_filled":100,"spent":600,"state":"BOUGHT","kind":"terminal"}]}`
	for attempt := 1; attempt <= 2; attempt++ {
		status, body := post(redelivery)
		var ack struct {
			BatchID              string            `json:"batch_id"`
			AcknowledgedEventIDs []string          `json:"acknowledged_event_ids"`
			RejectedEvents       []json.RawMessage `json:"rejected_events"`
		}
		if err := json.Unmarshal([]byte(body), &ack); status != http.StatusOK || err != nil || ack.BatchID != "shipped-2" ||
			strings.Join(ack.AcknowledgedEventIDs, ",") != "shipped-e0,shipped-e1,shipped-e2" ||
			ack.RejectedEvents == nil || len(ack.RejectedEvents) != 0 {
			t.Fatalf("redelivery %d = %d: %s", attempt, status, body)
		}
	}

	db := harness.OpenJournalDBAsIs(t, w.JournalPath())
	var events, distinct, offers int
	if err := db.QueryRow(`SELECT count(*), count(DISTINCT event_id) FROM ge_offer_observations WHERE user_id = ?`,
		harness.DefaultOwnerID).Scan(&events, &distinct); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM ge_offers WHERE user_id = ?`, harness.DefaultOwnerID).Scan(&offers); err != nil {
		t.Fatal(err)
	}
	if events != 3 || distinct != 3 || offers != 1 {
		t.Fatalf("journal holds %d observations (%d distinct) and %d offers, want 3, 3 and 1", events, distinct, offers)
	}
	listed, err := proc.Client.Get(proc.BaseURL + "/api/offers")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		UUID      string `json:"uuid"`
		State     string `json:"state"`
		QtyFilled int64  `json:"qty_filled"`
	}
	if err := json.Unmarshal([]byte(readAndClose(t, listed)), &rows); err != nil ||
		len(rows) != 1 || rows[0].State != "BOUGHT" || rows[0].QtyFilled != 100 {
		t.Fatalf("local Portfolio = %+v (%v), want one BOUGHT Offer of 100", rows, err)
	}
}
