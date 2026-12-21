package e2e

// POST /api/offer-observations durably acknowledges Offer
// Observation batches, driven against the compiled `flip web` binary over
// HTTPS with real Plugin bearer credentials. internal/journal's
// offer_observations_test.go pins the ledger rules under real SQLite failure
// injection and racing connections, and internal/tradelog/web's
// observations_upload_test.go the grammar; this file pins what only the
// compiled process can: per-event results of a mixed batch, a retry after a
// lost response (also across a restart), two Linked devices delivering one
// Offer in either order with their own sequences, Account isolation under
// equal identifiers, and revocation.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func e2eObservation(eventID, uuid string, seq, observedAt, filled int64, state, kind string, extra ...map[string]any) map[string]any {
	o := map[string]any{
		"event_id": eventID, "offer_uuid": uuid, "offer_seq": seq, "observed_at_ms": observedAt,
		"qty_filled": filled, "state": state, "kind": kind,
	}
	for _, m := range extra {
		for k, v := range m {
			o[k] = v
		}
	}
	return o
}

func e2eObservationBatch(batchID string, parents []map[string]any, observations ...map[string]any) string {
	if parents == nil {
		parents = []map[string]any{}
	}
	if observations == nil {
		observations = []map[string]any{}
	}
	b, err := json.Marshal(map[string]any{
		"batch_id": batchID, "sent_at_ms": 9_000, "offers": parents, "observations": observations,
	})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func postObservationBatchAsPlugin(t *testing.T, proc *harness.WebProcess, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+scopedPortfolioPath(t, token, http.MethodPost, "/api/offer-observations"), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("POST /api/offer-observations: %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

type e2eEventResult struct {
	EventID string `json:"event_id"`
	Reason  string `json:"reason"`
}

type e2eBatchAck struct {
	BatchID              string           `json:"batch_id"`
	AcknowledgedEventIDs []string         `json:"acknowledged_event_ids"`
	UnresolvedEvents     []e2eEventResult `json:"unresolved_events"`
	RejectedEvents       []e2eEventResult `json:"rejected_events"`
}

func mustPostObservationBatch(t *testing.T, proc *harness.WebProcess, token, body string) (e2eBatchAck, string) {
	t.Helper()
	status, raw := postObservationBatchAsPlugin(t, proc, token, body)
	if status != http.StatusOK {
		t.Fatalf("observation batch = %d: %s", status, raw)
	}
	var ack e2eBatchAck
	if err := json.Unmarshal([]byte(raw), &ack); err != nil || ack.AcknowledgedEventIDs == nil ||
		ack.UnresolvedEvents == nil || ack.RejectedEvents == nil {
		t.Fatalf("acknowledgement %s (%v), want every array present", raw, err)
	}
	return ack, raw
}

func resultIDs(results []e2eEventResult) []string {
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = r.EventID
	}
	return out
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// pluginDeviceID is the Linked device a bearer token belongs to.
func pluginDeviceID(t *testing.T, proc *harness.WebProcess, token string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		DeviceID string `json:"device_id"`
	}
	if err := json.Unmarshal([]byte(readAndClose(t, resp)), &me); err != nil || me.DeviceID == "" {
		t.Fatalf("GET /api/me device_id = %q (%v)", me.DeviceID, err)
	}
	return me.DeviceID
}

// e2eLedgerRow is one stored observation, read straight from the journal:
// the API exposes no raw ledger read, and retention is the durable fact
// under test.
type e2eLedgerRow struct {
	EventID, Device, Reason string
	Seq, Filled             int64
}

func e2eLedger(t *testing.T, journalPath, owner string) map[string]e2eLedgerRow {
	t.Helper()
	db := harness.OpenJournalDBAsIs(t, journalPath)
	rows, err := db.Query(`SELECT event_id, COALESCE(device_id, ''), COALESCE(unresolved_reason, ''),
		offer_seq, COALESCE(qty_filled, -1) FROM ge_offer_observations WHERE user_id = ?`, owner)
	if err != nil {
		t.Fatalf("read ledger: %v", err)
	}
	defer rows.Close()
	out := map[string]e2eLedgerRow{}
	for rows.Next() {
		var r e2eLedgerRow
		if err := rows.Scan(&r.EventID, &r.Device, &r.Reason, &r.Seq, &r.Filled); err != nil {
			t.Fatal(err)
		}
		out[r.EventID] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestWebObservationBatchMixedResultsAndLostResponseRetry sends valid,
// unresolved and malformed events together, then replays the identical batch
// as a Plugin whose response was lost would -- before and after a restart --
// and expects byte-identical acknowledgements and one ledger row per event.
func TestWebObservationBatchMixedResultsAndLostResponseRetry(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	browser := signedInBrowser(t, proc, previewMailA)
	devices := linkDevices(t, proc, browser, previewMailA, 2)
	token, other := devices[0], devices[1]
	mustUploadParents(t, proc, token, e2eParent("done", "CANCELLED_BUY", 30))

	body := e2eObservationBatch("outbox-1", []map[string]any{e2eParent("p1", "BUYING", 0, map[string]any{"slot": 3})},
		e2eObservation("ok-0", "p1", 0, 100, 0, "BUYING", "posted"),
		e2eObservation("bad-kind", "p1", 1, 110, 0, "BUYING", "collected"),
		e2eObservation("contradicts", "done", 0, 120, 100, "BOUGHT", "terminal"),
		e2eObservation("orphan", "nowhere", 0, 130, 1, "BUYING", "fill_change"),
		e2eObservation("ok-1", "p1", 1, 140, 50, "BUYING", "fill_change", map[string]any{"spent": 7250}),
		e2eObservation("ok-2", "p1", 2, 150, 50, "BUYING", "snapshot", map[string]any{"spent": 7250}),
	)
	ack, first := mustPostObservationBatch(t, proc, token, body)
	if ack.BatchID != "outbox-1" ||
		!sameStrings(ack.AcknowledgedEventIDs, []string{"ok-0", "contradicts", "ok-1", "ok-2"}) ||
		len(ack.UnresolvedEvents) != 1 || ack.UnresolvedEvents[0] != (e2eEventResult{"contradicts", "inconsistent_progress"}) ||
		!sameStrings(resultIDs(ack.RejectedEvents), []string{"bad-kind", "orphan"}) {
		t.Fatalf("mixed batch acknowledgement = %s", first)
	}

	// The response was lost: the Plugin replays the batch unchanged.
	if _, retry := mustPostObservationBatch(t, proc, token, body); retry != first {
		t.Fatalf("retry acknowledgement differs:\n first=%s\n retry=%s", first, retry)
	}
	ledger := e2eLedger(t, w.JournalPath(), previewOwnerA)
	if len(ledger) != 4 || ledger["contradicts"].Reason != "inconsistent_progress" || ledger["ok-1"].Filled != 50 {
		t.Fatalf("ledger after retry = %+v, want one row per retained event", ledger)
	}
	// Two cumulative observations of 50 are 50, not 100.
	if row := e2eOfferByUUID(browserLedger(t, proc, browser), "p1"); row["qty_filled"] != float64(50) || row["spent"] != float64(7250) {
		t.Fatalf("p1 = %v, want 50 filled", row)
	}
	if row := e2eOfferByUUID(browserLedger(t, proc, browser), "done"); row["state"] != "CANCELLED_BUY" {
		t.Fatalf("unresolved evidence changed its Offer: %v", row)
	}

	// Changed content, or another device, under a used event_id is refused.
	changed := e2eObservationBatch("outbox-2", nil, e2eObservation("ok-1", "p1", 1, 140, 60, "BUYING", "fill_change"))
	if got, raw := mustPostObservationBatch(t, proc, token, changed); len(got.AcknowledgedEventIDs) != 0 ||
		!sameStrings(resultIDs(got.RejectedEvents), []string{"ok-1"}) {
		t.Fatalf("changed payload = %s, want rejected", raw)
	}
	elsewhere := e2eObservationBatch("outbox-3", nil, e2eObservation("ok-1", "p1", 1, 140, 50, "BUYING", "fill_change", map[string]any{"spent": 7250}))
	if got, raw := mustPostObservationBatch(t, proc, other, elsewhere); len(got.AcknowledgedEventIDs) != 0 ||
		!sameStrings(resultIDs(got.RejectedEvents), []string{"ok-1"}) {
		t.Fatalf("used event from another device = %s, want rejected", raw)
	}

	// The acknowledgement is durable: after a restart the same replay is
	// still answered from the stored rows.
	proc.Stop()
	proc = w.StartWeb(t, nil)
	if _, retry := mustPostObservationBatch(t, proc, token, body); retry != first {
		t.Fatalf("retry after restart differs:\n first=%s\n retry=%s", first, retry)
	}
	if after := e2eLedger(t, w.JournalPath(), previewOwnerA); len(after) != 4 || after["ok-1"] != ledger["ok-1"] {
		t.Fatalf("ledger after restart = %+v, want %+v", after, ledger)
	}
}

// TestWebObservationBatchTwoDevicesEitherOrderAcrossAccounts: device 1
// posts an Offer and observes it half fill; device 2 continues the same
// Offer with its own sequences from 0 through its completion. Account A
// receives the two batches in that order, Account B in reverse, with every
// UUID, event ID and sequence equal across the two Accounts.
func TestWebObservationBatchTwoDevicesEitherOrderAcrossAccounts(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	browserA := signedInBrowser(t, proc, previewMailA)
	browserB := signedInBrowser(t, proc, previewMailB)
	devicesA := linkDevices(t, proc, browserA, previewMailA, 2)
	devicesB := linkDevices(t, proc, browserB, previewMailB, 2)

	posted := e2eObservationBatch("first-device", []map[string]any{
		e2eParent("flip-1", "BUYING", 50, map[string]any{"slot": 1, "posted_at_ms": 100, "spent": 7250}),
	},
		e2eObservation("d1-0", "flip-1", 0, 100, 0, "BUYING", "posted"),
		e2eObservation("d1-1", "flip-1", 1, 200, 50, "BUYING", "fill_change", map[string]any{"spent": 7250}),
	)
	continued := e2eObservationBatch("second-device", []map[string]any{
		e2eParent("flip-1", "BOUGHT", 100, map[string]any{"slot": 1, "spent": 14500, "completed_at_ms": 900}),
	},
		e2eObservation("d2-0", "flip-1", 0, 300, 50, "BUYING", "snapshot", map[string]any{"spent": 7250}),
		e2eObservation("d2-1", "flip-1", 1, 400, 100, "BOUGHT", "terminal", map[string]any{"spent": 14500}),
	)
	deliver := func(token, body string, want ...string) {
		t.Helper()
		ack, raw := mustPostObservationBatch(t, proc, token, body)
		if !sameStrings(ack.AcknowledgedEventIDs, want) || len(ack.UnresolvedEvents) != 0 || len(ack.RejectedEvents) != 0 {
			t.Fatalf("delivery = %s, want %v acknowledged", raw, want)
		}
	}
	deliver(devicesA[0], posted, "d1-0", "d1-1")
	deliver(devicesA[1], continued, "d2-0", "d2-1")
	deliver(devicesB[1], continued, "d2-0", "d2-1")
	deliver(devicesB[0], posted, "d1-0", "d1-1")

	mergedA := e2eMergedOffer(t, proc, browserA, "flip-1")
	if mergedB := e2eMergedOffer(t, proc, browserB, "flip-1"); mergedA != mergedB {
		t.Fatalf("delivery order changed the Offer:\n A=%s\n B=%s", mergedA, mergedB)
	}
	for _, field := range []string{`"state":"BOUGHT"`, `"qty_filled":100`, `"spent":14500`, `"slot":1`, `"posted_at_ms":100`, `"completed_at_ms":900`} {
		if !strings.Contains(mergedA, field) {
			t.Errorf("merged Offer %s lacks %s", mergedA, field)
		}
	}

	// The latest writer is the device whose submission last ADVANCED the
	// Offer: in A the continuing device's completion; in B, delivered in
	// reverse, the first device's late Parent still supplies the first
	// posted_at_ms, so it advanced the Offer last.
	for owner, c := range map[string]struct {
		tokens []string
		latest int
	}{previewOwnerA: {devicesA, 1}, previewOwnerB: {devicesB, 0}} {
		tokens := c.tokens
		first, second := pluginDeviceID(t, proc, tokens[0]), pluginDeviceID(t, proc, tokens[1])
		ledger := e2eLedger(t, w.JournalPath(), owner)
		got := make([]string, 0, len(ledger))
		for _, r := range ledger {
			device := map[string]string{first: "first", second: "second"}[r.Device]
			got = append(got, fmt.Sprintf("%s@%s#%d%s", r.EventID, device, r.Seq, r.Reason))
		}
		sort.Strings(got)
		if want := []string{"d1-0@first#0", "d1-1@first#1", "d2-0@second#0", "d2-1@second#1"}; !sameStrings(got, want) {
			t.Errorf("Account %s ledger = %v, want %v", owner, got, want)
		}
		db := harness.OpenJournalDBAsIs(t, w.JournalPath())
		var latest string
		if err := db.QueryRow(`SELECT device_id FROM ge_offers WHERE user_id = ? AND uuid = 'flip-1'`, owner).Scan(&latest); err != nil {
			t.Fatal(err)
		}
		if want := []string{first, second}[c.latest]; latest != want {
			t.Errorf("Account %s latest writer = %s, want %s", owner, latest, want)
		}
	}

	// Revoking a device stops its uploads with no acknowledgement and keeps
	// everything it already delivered.
	revokedDevice := pluginDeviceID(t, proc, devicesA[0])
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 1 WHERE user_id = ? AND device_id = ?`,
		previewOwnerA, revokedDevice); err != nil {
		t.Fatal(err)
	}
	late := e2eObservationBatch("late", nil, e2eObservation("d1-2", "flip-1", 2, 500, 100, "BOUGHT", "terminal"))
	if status, raw := postObservationBatchAsPlugin(t, proc, devicesA[0], late); status != http.StatusUnauthorized ||
		strings.Contains(raw, "acknowledged_event_ids") {
		t.Fatalf("revoked device = %d: %s", status, raw)
	}
	if ledger := e2eLedger(t, w.JournalPath(), previewOwnerA); len(ledger) != 4 || ledger["d1-1"].Device != revokedDevice {
		t.Fatalf("ledger after revocation = %+v, want the revoked device's evidence retained", ledger)
	}
}

func TestWebObservationBatchRefusesTheShippedFormat(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")
	if status, body := postObservationBatchAsPlugin(t, proc, token, shippedObservationBatch); status != http.StatusUnprocessableEntity {
		t.Fatalf("shipped batch on the authenticated route = %d, want 422: %s", status, body)
	}
	if rows := getOffersAsBrowser(t, proc, previewMailA); len(rows) != 0 {
		t.Fatalf("ledger = %+v, want empty", rows)
	}
}
