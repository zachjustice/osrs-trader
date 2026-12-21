package web

// slots_test.go is GET /api/slots and the `departed`
// Observation kind through the real route policy: the eight-entry shape,
// the trades:read scope, the no-query/no-body rule, Account isolation, and a
// departure's effect on occupancy.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

type slotsBody struct {
	Slots []struct {
		Slot   int              `json:"slot"`
		Offers []map[string]any `json:"offers"`
	} `json:"slots"`
}

func getSlots(s *Server, token, query string, body []byte) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, bearerChar(token, "/slots")+query, body, token))
	return rr
}

func mustGetSlots(t *testing.T, s *Server, token string) slotsBody {
	t.Helper()
	rr := getSlots(s, token, "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/slots = %d: %s", rr.Code, rr.Body.String())
	}
	got := decode[slotsBody](t, rr.Body.Bytes())
	if len(got.Slots) != 8 {
		t.Fatalf("slots = %s, want exactly eight entries", rr.Body.String())
	}
	for i, e := range got.Slots {
		if e.Slot != i || e.Offers == nil {
			t.Fatalf("entry %d = %+v, want slot %d with a non-null offers array", i, e, i)
		}
	}
	return got
}

func occupantUUIDs(t *testing.T, got slotsBody, slot int) []string {
	t.Helper()
	out := []string{}
	for _, o := range got.Slots[slot].Offers {
		out = append(out, o["uuid"].(string))
	}
	return out
}

func TestSlotsReadsOccupancyForTheCallersAccount(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "b1b1b1b1-1111-4111-8111-111111111111", "slots-a@example.com")
	_, otherToken, _ := uploadFixture(t, s, "b2b2b2b2-2222-4222-8222-222222222222", "slots-b@example.com")
	readOnly := issuePluginBearer(t, s, client, "trades:read")

	empty := mustGetSlots(t, s, readOnly)
	for i := range empty.Slots {
		if len(empty.Slots[i].Offers) != 0 {
			t.Fatalf("fresh Account slot %d = %v", i, empty.Slots[i].Offers)
		}
	}

	at := func(uuid, state string, filled, slot int64) map[string]any {
		return parentJSON(uuid, state, filled, map[string]any{"slot": slot})
	}
	mustUpload(t, s, token,
		at("open", "BUYING", 5, 0),
		at("uncollected", "BOUGHT", 100, 4),
		at("left", "BOUGHT", 100, 6),
		parentJSON("slotless", "BUYING", 0),
	)
	mustUpload(t, s, otherToken, at("foreign", "BUYING", 0, 0))
	resetUploadBudgets(s)
	mustPostObservations(t, s, token, observationBatchBody("b", nil,
		observationJSON("gone", "left", 0, 0, "BOUGHT", "departed", map[string]any{"qty_filled": nil})))

	got := mustGetSlots(t, s, readOnly)
	if u := occupantUUIDs(t, got, 0); len(u) != 1 || u[0] != "open" {
		t.Errorf("slot 0 = %v, want only the caller's open Offer", u)
	}
	if u := occupantUUIDs(t, got, 4); len(u) != 1 || u[0] != "uncollected" {
		t.Errorf("slot 4 = %v, want the terminal-but-uncollected Offer", u)
	}
	if u := occupantUUIDs(t, got, 6); len(u) != 0 {
		t.Errorf("slot 6 = %v, want empty after departure", u)
	}
	parent := got.Slots[0].Offers[0]
	for _, field := range []string{"uuid", "origin", "item_id", "item_name", "is_buy", "price", "qty_filled",
		"qty_total", "slot", "state", "completed_at_ms", "posted_at_ms"} {
		if _, ok := parent[field]; !ok {
			t.Errorf("occupant is missing Parent field %s: %v", field, parent)
		}
	}
	if _, leaked := parent["user_id"]; leaked || parent["origin"] != "posted" || parent["slot"] != float64(0) {
		t.Errorf("occupant = %v", parent)
	}
}

func TestSlotsRequiresTradesReadAndTakesNoQueryOrBody(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "b3b3b3b3-3333-4333-8333-333333333333", "slots-scope@example.com")
	writeOnly := issuePluginBearer(t, s, client, "offers:write")
	readOnly := issuePluginBearer(t, s, client, "trades:read")

	if rr := getSlots(s, writeOnly, "", nil); rr.Code != http.StatusForbidden {
		t.Errorf("offers:write = %d, want 403", rr.Code)
	}
	if rr := getSlots(s, "", "", nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", rr.Code)
	}
	if rr := getSlots(s, "not-a-token", "", nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("bad token = %d, want 401", rr.Code)
	}
	if rr := getSlots(s, readOnly, "?user_id=x", nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query = %d, want 422", rr.Code)
	}
	if rr := getSlots(s, readOnly, "", []byte(`{}`)); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("body = %d, want 422", rr.Code)
	}
	if rr := getSlots(s, token, "", nil); rr.Code != http.StatusOK {
		t.Errorf("a full-scope credential = %d, want 200", rr.Code)
	}
	// A Browser session has no route here: the slot read is Plugin-only.
	if rr := client.do(http.MethodGet, client.char("/slots"), nil, nil); rr.Code == http.StatusOK {
		t.Errorf("Browser GET /api/slots = 200, want denied")
	}
	rr := httptest.NewRecorder()
	req := pluginRequest(http.MethodPost, bearerChar(readOnly, "/slots"), []byte(`{}`), readOnly)
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code == http.StatusOK {
		t.Errorf("POST /api/slots = 200")
	}
}

// TestDepartedObservationGrammar pins what a departure may and may not look
// like on the wire, and that it never changes progress.
func TestDepartedObservationGrammar(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, auth.UserID("b4b4b4b4-4444-4444-8444-444444444444"), "slots-grammar@example.com")
	mustUpload(t, s, token, parentJSON("p1", "BUYING", 40, map[string]any{"slot": 2}))
	resetUploadBudgets(s)

	got := mustPostObservations(t, s, token, observationBatchBody("b", nil,
		observationJSON("bare", "p1", 0, 0, "BUYING", "departed", map[string]any{"qty_filled": nil}),
		observationJSON("wrong-side", "p1", 1, 0, "SELLING", "departed", map[string]any{"qty_filled": nil}),
		observationJSON("bad-state", "p1", 2, 0, "EMPTY", "departed"),
		observationJSON("too-many", "p1", 3, 101, "BUYING", "departed"),
		observationJSON("negative", "p1", 4, -1, "BUYING", "departed"),
		observationJSON("full", "p1", 5, 99, "BUYING", "departed", map[string]any{"spent": 14000}),
		observationJSON("missing-for-snapshot", "p1", 6, 0, "BUYING", "snapshot", map[string]any{"qty_filled": nil}),
	))
	if want := []string{"bare", "full"}; !jsonEqual(got.AcknowledgedEventIDs, want) {
		t.Errorf("acknowledged = %v, want %v (rejected %+v)", got.AcknowledgedEventIDs, want, got.RejectedEvents)
	}
	if want := []string{"wrong-side", "bad-state", "too-many", "negative", "missing-for-snapshot"}; !jsonEqual(eventIDs(got.RejectedEvents), want) {
		t.Errorf("rejected = %+v, want %v", got.RejectedEvents, want)
	}
	row := uploadedRows(t, client)["p1"]
	if row["qty_filled"] != float64(40) || row["state"] != "BUYING" || row["slot"] != float64(2) {
		t.Errorf("departure changed progress: %v", row)
	}
	if !strings.Contains(getSlots(s, issuePluginBearer(t, s, client, "trades:read"), "", nil).Body.String(), `"slots"`) {
		t.Error("slot read failed")
	}
}
