package e2e

// Departures and Slot occupancy, driven against the compiled
// `flip web` binary over HTTPS with real Plugin bearer credentials. The
// grammar and ledger rules are pinned underneath in internal/tradelog/web's
// slots_test.go and internal/journal's offer_observations_test.go; this file
// pins the crash-and-return flow only the whole process can show: one Linked
// device queues its evidence and dies, another reports the slot empty, and the
// first delivers late.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

type e2eSlots struct {
	Slots []struct {
		Slot   int              `json:"slot"`
		Offers []map[string]any `json:"offers"`
	} `json:"slots"`
}

func getSlotsAsPlugin(t *testing.T, proc *harness.WebProcess, token, query string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+scopedPortfolioPath(t, token, http.MethodGet, "/api/slots"+query), nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("GET /api/slots: %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

func mustGetSlots(t *testing.T, proc *harness.WebProcess, token string) e2eSlots {
	t.Helper()
	status, raw := getSlotsAsPlugin(t, proc, token, "")
	if status != http.StatusOK {
		t.Fatalf("GET /api/slots = %d: %s", status, raw)
	}
	var got e2eSlots
	if err := json.Unmarshal([]byte(raw), &got); err != nil || len(got.Slots) != 8 {
		t.Fatalf("slots = %s (%v), want exactly eight entries", raw, err)
	}
	for i, s := range got.Slots {
		if s.Slot != i || s.Offers == nil {
			t.Fatalf("entry %d = %+v in %s, want slot %d with a non-null offers array", i, s, raw, i)
		}
	}
	return got
}

func slotUUIDs(got e2eSlots, slot int) []string {
	out := []string{}
	for _, o := range got.Slots[slot].Offers {
		out = append(out, o["uuid"].(string))
	}
	return out
}

// e2eOfferFacts reads the stored departure fact, which no route serves.
func e2eOfferFacts(t *testing.T, journalPath, owner, uuid string) (departed int, state string, filled int64) {
	t.Helper()
	db := harness.OpenJournalDBAsIs(t, journalPath)
	if err := db.QueryRow(`SELECT departed, state, qty_filled FROM ge_offers WHERE user_id = ? AND uuid = ?`,
		owner, uuid).Scan(&departed, &state, &filled); err != nil {
		t.Fatalf("read offer %s: %v", uuid, err)
	}
	return departed, state, filled
}

// TestWebCrashAndReturnFinalizesAnOfferAnotherDeviceSawDepart: device A posts
// an open buy, then observes it fill, terminate and depart without uploading
// any of it. Device B finds the slot empty, reports the departure and trades
// in the freed slot. A then delivers its queue: the Offer ends terminal, fully
// filled, departed, and counted exactly once.
func TestWebCrashAndReturnFinalizesAnOfferAnotherDeviceSawDepart(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	browser := signedInBrowser(t, proc, previewMailA)
	devices := linkDevices(t, proc, browser, previewMailA, 2)
	a, b := devices[0], devices[1]

	// Every slot is empty to begin with.
	empty := mustGetSlots(t, proc, a)
	for i := range empty.Slots {
		if len(empty.Slots[i].Offers) != 0 {
			t.Fatalf("fresh Account slot %d = %v", i, empty.Slots[i].Offers)
		}
	}

	// A uploads the open buy, then crashes holding fill, terminal and
	// departure evidence it never sent.
	mustUploadParents(t, proc, a, e2eParent("flip-1", "BUYING", 0, map[string]any{"slot": 2, "posted_at_ms": 100}))
	if got := mustGetSlots(t, proc, b); len(got.Slots[2].Offers) != 1 || slotUUIDs(got, 2)[0] != "flip-1" {
		t.Fatalf("slot 2 = %v, want A's open buy", slotUUIDs(got, 2))
	}
	queued := e2eObservationBatch("a-queue",
		[]map[string]any{e2eParent("flip-1", "BOUGHT", 100, map[string]any{
			"slot": 2, "posted_at_ms": 100, "completed_at_ms": 600, "spent": 14500})},
		e2eObservation("a-0", "flip-1", 0, 100, 0, "BUYING", "posted"),
		e2eObservation("a-1", "flip-1", 1, 400, 100, "BUYING", "fill_change", map[string]any{"spent": 14500}),
		e2eObservation("a-2", "flip-1", 2, 600, 100, "BOUGHT", "terminal", map[string]any{"spent": 14500}),
		e2eObservation("a-3", "flip-1", 3, 700, 100, "BOUGHT", "departed", map[string]any{"spent": 14500}),
	)

	// B finds the slot empty: it reports the departure with no cumulative
	// fields, and trades into the freed slot.
	report := e2eObservationBatch("b-report", []map[string]any{
		e2eParent("flip-2", "BUYING", 0, map[string]any{"slot": 2, "posted_at_ms": 800, "origin": "posted"}),
	},
		map[string]any{"event_id": "b-0", "offer_uuid": "flip-1", "offer_seq": 0, "observed_at_ms": 750,
			"state": "BUYING", "kind": "departed"},
		e2eObservation("b-1", "flip-2", 0, 800, 0, "BUYING", "posted"),
	)
	ack, raw := mustPostObservationBatch(t, proc, b, report)
	if !sameStrings(ack.AcknowledgedEventIDs, []string{"b-0", "b-1"}) || len(ack.UnresolvedEvents) != 0 || len(ack.RejectedEvents) != 0 {
		t.Fatalf("B's report = %s", raw)
	}
	got := mustGetSlots(t, proc, a)
	if u := slotUUIDs(got, 2); len(u) != 1 || u[0] != "flip-2" {
		t.Fatalf("slot 2 after B's report = %v, want only the new Offer", u)
	}
	departed, state, filled := e2eOfferFacts(t, w.JournalPath(), previewOwnerA, "flip-1")
	if departed != 1 || state != "BUYING" || filled != 0 {
		t.Fatalf("after departure alone flip-1 = departed %d, %s, filled %d; want departed with progress unchanged", departed, state, filled)
	}

	// A returns and delivers its queue; the departure it saw is the second
	// one recorded and changes nothing.
	ack, raw = mustPostObservationBatch(t, proc, a, queued)
	if !sameStrings(ack.AcknowledgedEventIDs, []string{"a-0", "a-1", "a-2", "a-3"}) || len(ack.UnresolvedEvents) != 0 || len(ack.RejectedEvents) != 0 {
		t.Fatalf("A's delivery = %s", raw)
	}
	departed, state, filled = e2eOfferFacts(t, w.JournalPath(), previewOwnerA, "flip-1")
	if departed != 1 || state != "BOUGHT" || filled != 100 {
		t.Fatalf("flip-1 = departed %d, %s, filled %d; want terminal, fully filled, departed", departed, state, filled)
	}
	rows := browserLedger(t, proc, browser)
	count := 0
	for _, r := range rows {
		if r["uuid"] == "flip-1" {
			count++
			if r["state"] != "BOUGHT" || r["qty_filled"] != float64(100) || r["spent"] != float64(14500) || r["completed_at_ms"] != float64(600) {
				t.Errorf("flip-1 = %v", r)
			}
		}
	}
	if count != 1 || len(rows) != 2 {
		t.Fatalf("ledger has %d flip-1 rows among %d, want the Offer counted once", count, len(rows))
	}
	got = mustGetSlots(t, proc, b)
	if u := slotUUIDs(got, 2); len(u) != 1 || u[0] != "flip-2" {
		t.Fatalf("slot 2 after A's delivery = %v, want still only the new Offer", u)
	}

	// Replaying the queue (a lost response) and a further stale open Parent
	// cannot return the Offer to its slot.
	if _, again := mustPostObservationBatch(t, proc, a, queued); again != raw {
		t.Fatalf("replay differs:\n first=%s\n again=%s", raw, again)
	}
	mustUploadParents(t, proc, b, e2eParent("flip-1", "BUYING", 0, map[string]any{"slot": 2}))
	if departed, state, filled := e2eOfferFacts(t, w.JournalPath(), previewOwnerA, "flip-1"); departed != 1 || state != "BOUGHT" || filled != 100 {
		t.Fatalf("stale Parent changed flip-1: departed %d, %s, %d", departed, state, filled)
	}
	if u := slotUUIDs(mustGetSlots(t, proc, a), 2); len(u) != 1 || u[0] != "flip-2" {
		t.Fatalf("slot 2 after stale Parent = %v", u)
	}
}

// TestWebSlotsShowsMissingDepartureAndIsAccountScoped: a terminal Offer
// that nobody collected still occupies its slot, a second Offer in the same
// slot means a departure is missing, and another Account's Offers never
// appear. The route accepts nothing but a trades:read bearer with no query.
func TestWebSlotsShowsMissingDepartureAndIsAccountScoped(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	browserA := signedInBrowser(t, proc, previewMailA)
	browserB := signedInBrowser(t, proc, previewMailB)
	a := linkDevices(t, proc, browserA, previewMailA, 1)[0]
	b := linkDevices(t, proc, browserB, previewMailB, 1)[0]

	mustUploadParents(t, proc, a,
		e2eParent("done", "BOUGHT", 100, map[string]any{"slot": 5, "completed_at_ms": 50}),
		e2eParent("next", "BUYING", 0, map[string]any{"slot": 5, "posted_at_ms": 60}),
		e2eParent("float", "BUYING", 0),
	)
	mustUploadParents(t, proc, b, e2eParent("other", "BUYING", 0, map[string]any{"slot": 5}))

	got := mustGetSlots(t, proc, a)
	if u := slotUUIDs(got, 5); len(u) != 2 || !(u[0] == "done" && u[1] == "next" || u[0] == "next" && u[1] == "done") {
		t.Fatalf("slot 5 = %v, want the uncollected and the new Offer, none of B's", u)
	}
	for i := range got.Slots {
		if i != 5 && len(got.Slots[i].Offers) != 0 {
			t.Errorf("slot %d = %v, want empty", i, got.Slots[i].Offers)
		}
	}
	if u := slotUUIDs(mustGetSlots(t, proc, b), 5); len(u) != 1 || u[0] != "other" {
		t.Errorf("Account B slot 5 = %v", u)
	}

	if status, _ := getSlotsAsPlugin(t, proc, "", ""); status != http.StatusUnauthorized {
		t.Errorf("anonymous GET /api/slots = %d, want 401", status)
	}
	if status, body := getSlotsAsPlugin(t, proc, a, "?user_id="+previewOwnerB); status != http.StatusUnprocessableEntity ||
		strings.Contains(body, "other") {
		t.Errorf("query naming an owner = %d: %s, want 422", status, body)
	}
	if resp, err := browserA.Get(proc.BaseURL + "/api/slots"); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, resp); resp.StatusCode == http.StatusOK {
		t.Errorf("a Browser session read /api/slots: %s", body)
	}
}
