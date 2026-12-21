package web

// observations_upload_test.go is the POST /api/offer-observations:
// the strict batch grammar, per-event results in input order after commit,
// lost-response retries, and the whole-request failures that carry no
// acknowledgement. internal/journal's offer_observations_test.go pins the
// ledger rules (identifier conflicts, continuation, isolation, failure
// injection) underneath.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

func observationJSON(eventID, uuid string, seq, filled int64, state, kind string, overrides ...map[string]any) map[string]any {
	o := map[string]any{
		"event_id": eventID, "offer_uuid": uuid, "offer_seq": seq, "observed_at_ms": 1_000 + seq,
		"qty_filled": filled, "state": state, "kind": kind,
	}
	for _, m := range overrides {
		for k, v := range m {
			o[k] = v
		}
	}
	return o
}

func observationBatchBody(batchID string, parents []map[string]any, observations ...map[string]any) string {
	if parents == nil {
		parents = []map[string]any{}
	}
	if observations == nil {
		observations = []map[string]any{}
	}
	b, err := json.Marshal(map[string]any{
		"batch_id": batchID, "sent_at_ms": 5_000, "offers": parents, "observations": observations,
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func postObservationsAsPlugin(s *Server, token, body string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, bearerChar(token, "/offer-observations"), []byte(body), token))
	return rr
}

func mustPostObservations(t *testing.T, s *Server, token, body string) observationBatchResponse {
	t.Helper()
	rr := postObservationsAsPlugin(s, token, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("observation batch = %d: %s", rr.Code, rr.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil || len(raw) != 5 {
		t.Fatalf("response %s (%v), want exactly five members", rr.Body.String(), err)
	}
	if want, _ := json.Marshal(strings.TrimPrefix(bearerChar(token, ""), "/api/characters/")); string(raw["character_id"]) != string(want) {
		t.Fatalf("character_id = %s, want the path's %s", raw["character_id"], want)
	}
	for _, field := range []string{"acknowledged_event_ids", "unresolved_events", "rejected_events"} {
		if !strings.HasPrefix(string(raw[field]), "[") {
			t.Fatalf("%s = %s, want an array", field, raw[field])
		}
	}
	return decode[observationBatchResponse](t, rr.Body.Bytes())
}

func eventIDs(results []eventResult) []string {
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = r.EventID
	}
	return out
}

func TestObservationBatchRejectsMalformedEnvelopesWithNoWrites(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "a1a1a1a1-1111-4111-8111-111111111111", "obs-validation@example.com")

	good := parentJSON("p1", "BUYING", 0)
	event := observationJSON("e1", "p1", 0, 0, "BUYING", "posted")
	valid := observationBatchBody("b", []map[string]any{good}, event)
	manyParents := make([]map[string]any, 1001)
	for i := range manyParents {
		manyParents[i] = parentJSON("m"+strconv.Itoa(i), "BUYING", 0)
	}
	manyEvents := make([]map[string]any, 5001)
	for i := range manyEvents {
		manyEvents[i] = observationJSON("e"+strconv.Itoa(i), "p1", int64(i), 0, "BUYING", "snapshot")
	}
	cases := map[string]struct {
		body   string
		status int
	}{
		"shipped Parent without origin": {strings.Replace(valid, `"origin":"posted",`, "", 1), 422},
		"bare array":                    {`[]`, 422},
		"empty object":                  {`{}`, 422},
		"missing batch_id":              {`{"sent_at_ms":1,"offers":[],"observations":[]}`, 422},
		"empty batch_id":                {strings.Replace(valid, `"batch_id":"b"`, `"batch_id":""`, 1), 422},
		"long batch_id":                 {observationBatchBody(strings.Repeat("b", 129), nil), 422},
		"missing sent_at_ms":            {`{"batch_id":"b","offers":[],"observations":[]}`, 422},
		"negative sent_at_ms":           {strings.Replace(valid, `"sent_at_ms":5000`, `"sent_at_ms":-1`, 1), 422},
		"unsafe sent_at_ms":             {strings.Replace(valid, `"sent_at_ms":5000`, `"sent_at_ms":9007199254740992`, 1), 422},
		"null offers":                   {`{"batch_id":"b","sent_at_ms":1,"offers":null,"observations":[]}`, 422},
		"observations not array":        {`{"batch_id":"b","sent_at_ms":1,"offers":[],"observations":{}}`, 422},
		"owner field":                   {`{"batch_id":"b","sent_at_ms":1,"offers":[],"observations":[],"user_id":"x"}`, 422},
		"device field":                  {`{"batch_id":"b","sent_at_ms":1,"offers":[],"observations":[],"device_id":"x"}`, 422},
		"duplicate member":              {`{"batch_id":"b","batch_id":"c","sent_at_ms":1,"offers":[],"observations":[]}`, 422},
		"trailing value":                {valid + `{}`, 422},
		"malformed Parent":              {observationBatchBody("b", []map[string]any{good, parentJSON("p2", "BUYING", 101)}, event), 422},
		"1001 Parents":                  {observationBatchBody("b", manyParents), 422},
		"5001 Observations":             {observationBatchBody("b", []map[string]any{good}, manyEvents...), 422},
		"over 1 MiB":                    {observationBatchBody(strings.Repeat("b", 1<<20), nil), 413},
	}
	for name, c := range cases {
		resetUploadBudgets(s)
		rr := postObservationsAsPlugin(s, token, c.body)
		if rr.Code != c.status {
			t.Errorf("%s: status = %d, want %d: %.200s", name, rr.Code, c.status, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), "acknowledged_event_ids") {
			t.Errorf("%s: failed request carried acknowledgements: %s", name, rr.Body.String())
		}
	}
	resetUploadBudgets(s)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, bearerChar(token, "/offer-observations?user_id=x"), []byte(valid), token))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query string: status = %d, want 422", rr.Code)
	}
	if rows := uploadedRows(t, client); len(rows) != 0 {
		t.Fatalf("rejected batches wrote %v", rows)
	}
}

// TestObservationBatchReportsEveryEventInInputOrder mixes trusted,
// unresolved and malformed events: each event_id gets exactly one result,
// in input order, and the retained ones are acknowledged.
func TestObservationBatchReportsEveryEventInInputOrder(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "a2a2a2a2-2222-4222-8222-222222222222", "obs-mixed@example.com")
	mustUpload(t, s, token, parentJSON("done", "CANCELLED_BUY", 30))
	resetUploadBudgets(s)

	body := observationBatchBody("batch-7", []map[string]any{parentJSON("p1", "BUYING", 0)},
		observationJSON("ok-0", "p1", 0, 0, "BUYING", "posted"),
		observationJSON("bad-kind", "p1", 1, 0, "BUYING", "collected"),
		observationJSON("contradicts", "done", 0, 100, "BOUGHT", "terminal"),
		observationJSON("short-bought", "p1", 7, 40, "BOUGHT", "terminal"),
		observationJSON("extra-field", "p1", 2, 5, "BUYING", "fill_change", map[string]any{"device_id": "x"}),
		observationJSON("orphan", "nowhere", 0, 1, "BUYING", "fill_change"),
		observationJSON("open-terminal", "p1", 3, 5, "BUYING", "terminal"),
		observationJSON("fill-sold", "p1", 4, 5, "SOLD", "fill_change"),
		observationJSON("unsafe", "p1", 5, 5, "BUYING", "fill_change", map[string]any{"observed_at_ms": int64(1) << 60}),
		observationJSON("ok-0", "p1", 9, 99, "BUYING", "fill_change"), // suppressed duplicate
		observationJSON("ok-1", "p1", 6, 50, "BUYING", "fill_change", map[string]any{"spent": 7250}),
		map[string]any{"offer_uuid": "p1"},
	)
	got := mustPostObservations(t, s, token, body)
	if got.BatchID != "batch-7" {
		t.Errorf("batch_id = %q", got.BatchID)
	}
	if want := []string{"ok-0", "contradicts", "ok-1"}; !jsonEqual(got.AcknowledgedEventIDs, want) {
		t.Errorf("acknowledged = %v, want %v", got.AcknowledgedEventIDs, want)
	}
	if len(got.UnresolvedEvents) != 1 || got.UnresolvedEvents[0] != (eventResult{"contradicts", journal.UnresolvedInconsistentProgress}) {
		t.Errorf("unresolved = %+v", got.UnresolvedEvents)
	}
	if want := []string{"bad-kind", "short-bought", "extra-field", "orphan", "open-terminal", "fill-sold", "unsafe", ""}; !jsonEqual(eventIDs(got.RejectedEvents), want) {
		t.Errorf("rejected = %+v, want %v", got.RejectedEvents, want)
	}
	for _, r := range got.RejectedEvents {
		if r.Reason == "" {
			t.Errorf("rejection %+v has no reason", r)
		}
	}
	row := uploadedRows(t, client)["p1"]
	if row["qty_filled"] != float64(50) || row["spent"] != float64(7250) {
		t.Errorf("trusted progress did not merge: %v", row)
	}
	if row := uploadedRows(t, client)["done"]; row["state"] != "CANCELLED_BUY" {
		t.Errorf("unresolved evidence changed its Offer: %v", row)
	}
}

// TestObservationBatchLostResponseRetry: resubmitting the same events --
// even under a new batch_id -- returns the same per-event results and stores
// nothing twice. A changed payload under a used event_id is rejected.
func TestObservationBatchLostResponseRetry(t *testing.T) {
	s := secureTestServer(t)
	client, token, other := uploadFixture(t, s, "a3a3a3a3-3333-4333-8333-333333333333", "obs-retry@example.com")
	parents := []map[string]any{parentJSON("p1", "BUYING", 0)}
	events := []map[string]any{
		observationJSON("e0", "p1", 0, 0, "BUYING", "posted"),
		observationJSON("e1", "p1", 1, 50, "BUYING", "fill_change"),
		observationJSON("e2", "p1", 2, 50, "BUYING", "snapshot"),
	}
	first := mustPostObservations(t, s, token, observationBatchBody("first", parents, events...))
	retry := mustPostObservations(t, s, token, observationBatchBody("second", parents, events...))
	if retry.BatchID != "second" {
		t.Errorf("retry batch_id = %q, want its own echoed", retry.BatchID)
	}
	first.BatchID, retry.BatchID = "", ""
	if !jsonEqual(first, retry) || len(first.AcknowledgedEventIDs) != 3 {
		t.Fatalf("retry = %+v, want the same results as %+v", retry, first)
	}

	changed := observationJSON("e1", "p1", 1, 60, "BUYING", "fill_change")
	got := mustPostObservations(t, s, token, observationBatchBody("third", nil, changed))
	if len(got.AcknowledgedEventIDs) != 0 || !jsonEqual(eventIDs(got.RejectedEvents), []string{"e1"}) {
		t.Errorf("changed payload under used event_id = %+v, want rejected", got)
	}
	got = mustPostObservations(t, s, other, observationBatchBody("elsewhere", nil, events[1]))
	if len(got.AcknowledgedEventIDs) != 0 || !jsonEqual(eventIDs(got.RejectedEvents), []string{"e1"}) {
		t.Errorf("used event_id from another device = %+v, want rejected", got)
	}

	owner, err := openJournal(t, s.journalPath).ForUser("a3a3a3a3-3333-4333-8333-333333333333")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := mustTestPortfolio(t, owner).Offers().ObservationsForOffer("p1")
	if err != nil || len(rows) != 3 || rows[1].QtyFilled != 50 {
		t.Fatalf("ledger = %+v (%v), want three rows, e1 still 50", rows, err)
	}
	if row := uploadedRows(t, client)["p1"]; row["qty_filled"] != float64(50) {
		t.Errorf("repeated cumulative 50 = %v, want 50 not additive", row)
	}
}

// TestObservationBatchWholeRequestFailuresCarryNoAcknowledgement: scope,
// authentication and revocation failures fail the whole request.
func TestObservationBatchWholeRequestFailuresCarryNoAcknowledgement(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "a4a4a4a4-4444-4444-8444-444444444444", "obs-auth@example.com")
	readOnly := issuePluginBearer(t, s, client, "trades:read")
	body := observationBatchBody("b", []map[string]any{parentJSON("p1", "BUYING", 0)},
		observationJSON("e0", "p1", 0, 0, "BUYING", "posted"))

	if rr := postObservationsAsPlugin(s, readOnly, body); rr.Code != http.StatusForbidden || strings.Contains(rr.Body.String(), "acknowledged") {
		t.Fatalf("trades:read = %d: %s", rr.Code, rr.Body.String())
	}
	if rr := postObservationsAsPlugin(s, "", body); rr.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", rr.Code)
	}
	// Revoking the Linked device stops its uploads.
	me := decode[map[string]any](t, func() []byte {
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, "/api/me", nil, token))
		return rr.Body.Bytes()
	}())
	if _, err := openJournalFile(t, s.journalPath).Exec(`UPDATE plugin_devices SET revoked_at_ms = 1 WHERE device_id = ?`, me["device_id"]); err != nil {
		t.Fatal(err)
	}
	if rr := postObservationsAsPlugin(s, token, body); rr.Code != http.StatusUnauthorized || strings.Contains(rr.Body.String(), "acknowledged") {
		t.Fatalf("revoked device = %d: %s", rr.Code, rr.Body.String())
	}
	if rows := uploadedRows(t, client); len(rows) != 0 {
		t.Fatalf("failed requests wrote %v", rows)
	}
}

// TestObservationBatchKeepsAnUnchangedPlacementCheck: the Plugin's
// placement check, a zero-fill snapshot three seconds after posting, is stored
// in order under the same Offer on either side, survives a retried batch once,
// and adds no fill or Offer. The example matches OfferTrackerTest's.
func TestObservationBatchKeepsAnUnchangedPlacementCheck(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "a7a7a7a7-7777-4777-8777-777777777777", "obs-placement@example.com")
	at := func(ms int64) map[string]any { return map[string]any{"observed_at_ms": ms} }
	owner, err := openJournal(t, s.journalPath).ForUser("a7a7a7a7-7777-4777-8777-777777777777")
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []struct {
		uuid, state string
		isBuy       bool
	}{{"rest-buy", "BUYING", true}, {"rest-sell", "SELLING", false}} {
		parent := func(filled int64) []map[string]any {
			return []map[string]any{parentJSON(side.uuid, side.state, filled, map[string]any{
				"posted_at_ms": 10_000, "slot": 0, "is_buy": side.isBuy, "item_id": 554, "item_name": "Fire rune",
				"price": 5, "qty_total": 10,
			})}
		}
		first := observationBatchBody("placement", parent(0),
			observationJSON(side.uuid+"-0", side.uuid, 0, 0, side.state, "posted", at(10_000)),
			observationJSON(side.uuid+"-1", side.uuid, 1, 0, side.state, "snapshot", at(13_000)))
		got := mustPostObservations(t, s, token, first)
		retry := mustPostObservations(t, s, token, first)
		want := []string{side.uuid + "-0", side.uuid + "-1"}
		if !jsonEqual(got.AcknowledgedEventIDs, want) || !jsonEqual(retry.AcknowledgedEventIDs, want) {
			t.Fatalf("%s: acknowledged %v then %v, want %v each time", side.uuid, got.AcknowledgedEventIDs, retry.AcknowledgedEventIDs, want)
		}
		mustPostObservations(t, s, token, observationBatchBody("fill", parent(4),
			observationJSON(side.uuid+"-2", side.uuid, 2, 4, side.state, "fill_change", at(60_000))))

		rows, err := mustTestPortfolio(t, owner).Offers().ObservationsForOffer(side.uuid)
		if err != nil {
			t.Fatal(err)
		}
		var series []string
		for _, r := range rows {
			series = append(series, r.Kind+"@"+strconv.FormatInt(r.ObservedAtMs, 10)+"="+strconv.FormatInt(r.QtyFilled, 10))
		}
		if want := []string{"posted@10000=0", "snapshot@13000=0", "fill_change@60000=4"}; !jsonEqual(series, want) {
			t.Fatalf("%s: ledger = %v, want %v", side.uuid, series, want)
		}
	}
	offers := uploadedRows(t, client)
	if len(offers) != 2 || offers["rest-buy"]["qty_filled"] != float64(4) || offers["rest-sell"]["qty_filled"] != float64(4) {
		t.Errorf("offers = %v, want the two Offers at 4 filled", offers)
	}
}

// TestObservationBatchKeepsUnchangedBoundarySnapshots: the Plugin's
// five-minute boundary snapshots, zero and partly filled, arrive in one
// ordinary batch, are stored in order under their Offer on either side, survive
// a retried batch once and add no fill or Offer. The example matches the
// Plugin's EvidenceDeliveryTest.
func TestObservationBatchKeepsUnchangedBoundarySnapshots(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "b8b8b8b8-8888-4888-8888-888888888888", "obs-boundary@example.com")
	at := func(ms int64) map[string]any { return map[string]any{"observed_at_ms": ms} }
	owner, err := openJournal(t, s.journalPath).ForUser("b8b8b8b8-8888-4888-8888-888888888888")
	if err != nil {
		t.Fatal(err)
	}
	const boundary = int64(1_800_000_000_000)
	for _, side := range []struct {
		uuid, state string
		isBuy       bool
		filled      int64
	}{{"boundary-buy", "BUYING", true, 3}, {"boundary-sell", "SELLING", false, 0}} {
		body := observationBatchBody("boundaries", []map[string]any{parentJSON(side.uuid, side.state, side.filled,
			map[string]any{"posted_at_ms": boundary - 100_000, "slot": 0, "is_buy": side.isBuy, "item_id": 554,
				"item_name": "Fire rune", "price": 5, "qty_total": 10})},
			observationJSON(side.uuid+"-0", side.uuid, 0, side.filled, side.state, "posted", at(boundary-100_000)),
			observationJSON(side.uuid+"-1", side.uuid, 1, side.filled, side.state, "snapshot", at(boundary+600)),
			observationJSON(side.uuid+"-2", side.uuid, 2, side.filled, side.state, "snapshot", at(boundary+300_000)))
		got := mustPostObservations(t, s, token, body)
		retry := mustPostObservations(t, s, token, body)
		want := []string{side.uuid + "-0", side.uuid + "-1", side.uuid + "-2"}
		if !jsonEqual(got.AcknowledgedEventIDs, want) || !jsonEqual(retry.AcknowledgedEventIDs, want) {
			t.Fatalf("%s: acknowledged %v then %v, want %v each time", side.uuid, got.AcknowledgedEventIDs, retry.AcknowledgedEventIDs, want)
		}
		rows, err := mustTestPortfolio(t, owner).Offers().ObservationsForOffer(side.uuid)
		if err != nil {
			t.Fatal(err)
		}
		var series []string
		for _, r := range rows {
			series = append(series, r.Kind+"@"+strconv.FormatInt(r.ObservedAtMs-boundary, 10)+"="+strconv.FormatInt(r.QtyFilled, 10))
		}
		f := strconv.FormatInt(side.filled, 10)
		if want := []string{"posted@-100000=" + f, "snapshot@600=" + f, "snapshot@300000=" + f}; !jsonEqual(series, want) {
			t.Fatalf("%s: ledger = %v, want %v", side.uuid, series, want)
		}
	}
	offers := uploadedRows(t, client)
	if len(offers) != 2 || offers["boundary-buy"]["qty_filled"] != float64(3) || offers["boundary-sell"]["qty_filled"] != float64(0) {
		t.Errorf("offers = %v, want the two Offers at 3 and 0 filled", offers)
	}
}
