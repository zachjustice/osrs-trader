package e2e

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func decisionFixture(t *testing.T) *harness.Workdir {
	t.Helper()
	w := seedPreviewWorkdir(t)
	return w
}

func createDecisionRequest(t *testing.T, proc *harness.WebProcess, extra string) string {
	t.Helper()
	query := authorizeQuery("http://127.0.0.1:49152/callback") + extra
	status, body := authorizeAt(t, proc.Client, proc.BaseURL, query)
	if status != http.StatusOK {
		t.Fatalf("create = %d: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	return created.RequestID
}

func decisionBody(requestID string) []byte {
	b, _ := json.Marshal(map[string]string{"request_id": requestID})
	return b
}

func loginDecisionClient(t *testing.T, proc *harness.WebProcess, email string) *http.Client {
	t.Helper()
	client := independentWebClient(t)
	resp := e2eLoginClient(t, client, proc.BaseURL, email, loginFixturePassword)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	return client
}

func TestWebPluginDecisionTwoAccountsDenialAndRestart(t *testing.T) {
	t.Parallel()
	w := decisionFixture(t)
	proc := w.StartWeb(t, nil)
	requestID := createDecisionRequest(t, proc, "")
	proc.Stop()
	proc = w.StartWeb(t, nil)
	client := loginDecisionClient(t, proc, previewMailB)
	resp := e2ePostJSON(t, client, proc.BaseURL, "/api/auth/authorize/deny", decisionBody(requestID))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("denial = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	u, err := url.Parse(resp.Header.Get("Location"))
	readAndClose(t, resp)
	if err != nil || u.Host != "127.0.0.1:49152" || len(u.Query()) != 2 || u.Query().Get("error") != "access_denied" || u.Query().Get("state") != "e2e-state-value" {
		t.Fatalf("denial Location = %q: %v", resp.Header.Get("Location"), err)
	}
	row := readPendingAuthorization(t, w, requestID)
	if row.Status != "denied" || row.UserID != nil || row.DeviceID != nil {
		t.Fatalf("denied row = %+v", row)
	}
	other := loginDecisionClient(t, proc, previewMailA)
	resp = e2ePostJSON(t, other, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(requestID))
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Location") != "" {
		t.Fatalf("approval after denial = %d, Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	readAndClose(t, resp)
}

// TestWebPluginDecisionNativeFormRequiresReviewByCurrentSession reviews two
// requests, one reauthorizing an existing device, then signs the same
// browser in to the other Account and back to the first. Neither later
// session can approve, deny or change the device with the earlier review;
// once the current session reviews again, the ordinary forms decide.
func TestWebPluginDecisionNativeFormRequiresReviewByCurrentSession(t *testing.T) {
	t.Parallel()
	w := decisionFixture(t)
	const deviceA = "7d5d39c7-50fa-4c09-92f9-f15c53bb9333"
	seedPreviewDevice(t, w, deviceA, previewOwnerA)
	proc := w.StartWeb(t, nil)
	fresh := createDecisionRequest(t, proc, "")
	reauth := createDecisionRequest(t, proc, "&requested_device_id="+deviceA)
	browser := loginDecisionClient(t, proc, previewMailA)
	staleFresh := reviewAt(t, browser, proc.BaseURL, fresh)
	staleReauth := reviewAt(t, browser, proc.BaseURL, reauth)

	for _, email := range []string{previewMailB, previewMailA} {
		resp := e2eLoginClient(t, browser, proc.BaseURL, email, loginFixturePassword)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", email, resp.StatusCode, readAndClose(t, resp))
		}
		readAndClose(t, resp)
		for _, stale := range []struct{ decision, handle, review string }{
			{"approve", fresh, staleFresh},
			{"deny", fresh, staleFresh},
			{"approve", reauth, staleReauth},
			{"deny", reauth, staleReauth},
		} {
			resp := reviewedFormDecision(t, browser, proc.BaseURL, stale.decision, stale.handle, stale.review)
			body := readAndClose(t, resp)
			if resp.StatusCode != http.StatusConflict || resp.Header.Get("Location") != "" || !strings.Contains(body, `"code":"authorization_review_required"`) {
				t.Fatalf("%s: stale %s = %d, Location %q: %s", email, stale.decision, resp.StatusCode, resp.Header.Get("Location"), body)
			}
		}
		for _, handle := range []string{fresh, reauth} {
			if row := readPendingAuthorization(t, w, handle); row.Status != "pending" || row.UserID != nil || row.DeviceID != nil {
				t.Fatalf("%s: after stale decisions the request is %+v", email, row)
			}
		}
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var devices int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil || devices != 1 {
		t.Fatalf("devices after stale decisions = %d, %v", devices, err)
	}

	resp := pageFormDecision(t, browser, proc.BaseURL, "approve", reauth)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reviewed approval = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	if row := readPendingAuthorization(t, w, reauth); row.UserID == nil || *row.UserID != previewOwnerA || row.DeviceID == nil || *row.DeviceID != deviceA {
		t.Fatalf("reviewed reauthorization binding = %+v", row)
	}
	resp = pageFormDecision(t, browser, proc.BaseURL, "deny", fresh)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reviewed denial = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	if row := readPendingAuthorization(t, w, fresh); row.Status != "denied" {
		t.Fatalf("reviewed denial status = %s", row.Status)
	}
}

func TestWebPluginDecisionOversizedFormIsRejectedBeforeCSRF(t *testing.T) {
	t.Parallel()
	w := decisionFixture(t)
	proc := w.StartWeb(t, nil)
	requestID := createDecisionRequest(t, proc, "")
	client := loginDecisionClient(t, proc, previewMailA)
	form := url.Values{
		"request_id":         {requestID},
		"gorilla.csrf.Token": {e2eCSRFToken(t, client, proc.BaseURL)},
		"padding":            {strings.Repeat("x", 512)},
	}
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/authorize/approve", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", proc.BaseURL+"/authorize")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || resp.Header.Get("Location") != "" {
		t.Fatalf("oversized form = %d, Location %q: %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	if !strings.Contains(body, `"code":"payload_too_large"`) {
		t.Fatalf("oversized form response = %s", body)
	}
	if row := readPendingAuthorization(t, w, requestID); row.Status != "pending" {
		t.Fatalf("oversized form changed authorization status to %s", row.Status)
	}
}

func TestWebPluginDecisionForeignAndUnknownHintsAreIndistinguishable(t *testing.T) {
	t.Parallel()
	w := decisionFixture(t)
	const deviceA = "7d5d39c7-50fa-4c09-92f9-f15c53bb9111"
	const unknown = "7d5d39c7-50fa-4c09-92f9-f15c53bb9222"
	seedPreviewDevice(t, w, deviceA, previewOwnerA)
	proc := w.StartWeb(t, nil)
	foreignRequest := createDecisionRequest(t, proc, "&requested_device_id="+deviceA)
	unknownRequest := createDecisionRequest(t, proc, "&requested_device_id="+unknown)
	b := loginDecisionClient(t, proc, previewMailB)
	var refusal string
	for _, requestID := range []string{foreignRequest, unknownRequest} {
		resp := e2ePostJSON(t, b, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(requestID))
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Location") != "" {
			t.Fatalf("hint refusal = %d, Location %q", resp.StatusCode, resp.Header.Get("Location"))
		}
		if refusal != "" && body != refusal {
			t.Fatalf("foreign and unknown responses differ: %q vs %q", refusal, body)
		}
		refusal = body
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var devices int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil || devices != 1 {
		t.Fatalf("devices after refusals = %d, %v", devices, err)
	}
	a := loginDecisionClient(t, proc, previewMailA)
	resp := e2ePostJSON(t, a, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(foreignRequest))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("own hint approval = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	row := readPendingAuthorization(t, w, foreignRequest)
	if row.UserID == nil || *row.UserID != previewOwnerA || row.DeviceID == nil || *row.DeviceID != deviceA {
		t.Fatalf("own hint binding = %+v", row)
	}
}

func TestWebPluginDecisionApprovalCodeBindingAndHostileRedirect(t *testing.T) {
	t.Parallel()
	w := decisionFixture(t)
	proc := w.StartWeb(t, nil)
	client := loginDecisionClient(t, proc, previewMailA)
	hostile := createDecisionRequest(t, proc, "")
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE plugin_authorizations SET redirect_uri = 'http://attacker.example/callback' WHERE request_id = ?`, hostile); err != nil {
		t.Fatal(err)
	}
	resp := e2ePostJSON(t, client, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(hostile))
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Location") != "" {
		t.Fatalf("hostile redirect = %d, Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	readAndClose(t, resp)
	if row := readPendingAuthorization(t, w, hostile); row.Status != "pending" {
		t.Fatalf("hostile request status = %s", row.Status)
	}

	requestID := createDecisionRequest(t, proc, "")
	resp = e2ePostJSON(t, client, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(requestID))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approval = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	u, err := url.Parse(resp.Header.Get("Location"))
	readAndClose(t, resp)
	if err != nil || u.Host != "127.0.0.1:49152" || len(u.Query()) != 2 || u.Query().Get("state") != "e2e-state-value" || u.Query().Get("code") == "" {
		t.Fatalf("approval Location = %q: %v", resp.Header.Get("Location"), err)
	}
	var codeHash, owner, device, status string
	var expires int64
	if err := db.QueryRow(`SELECT code_hash, user_id, device_id, status, code_expires_at_ms FROM plugin_authorizations WHERE request_id = ?`, requestID).Scan(&codeHash, &owner, &device, &status, &expires); err != nil {
		t.Fatal(err)
	}
	if owner != previewOwnerA || device == "" || status != "approved" || expires != 120000 || codeHash == u.Query().Get("code") {
		t.Fatalf("stored approval binding = owner %q device %q status %q expiry %d", owner, device, status, expires)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_sessions`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("sessions = %d, %v", count, err)
	}
	var eventType, outcome, metadata string
	if err := db.QueryRow(`SELECT event_type, outcome, metadata_json FROM security_events
		WHERE request_id = ?`, requestID).Scan(&eventType, &outcome, &metadata); err != nil {
		t.Fatal(err)
	}
	if eventType != "plugin.authorization_decision" || outcome != "approved" || !strings.Contains(metadata, requestID) || !strings.Contains(metadata, device) || strings.Contains(metadata, "e2e-state-value") || strings.Contains(metadata, "RuneLite e2e") || strings.Contains(metadata, u.Query().Get("code")) {
		t.Fatalf("unsafe audit event: type %q outcome %q metadata %q", eventType, outcome, metadata)
	}
}

func TestWebPluginDecisionRollsBackOnAuditFailureAndExactExpiry(t *testing.T) {
	t.Parallel()
	w := decisionFixture(t)
	proc := w.StartWeb(t, nil)
	client := loginDecisionClient(t, proc, previewMailA)
	requestID := createDecisionRequest(t, proc, "")
	justBefore := createDecisionRequest(t, proc, "")
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`CREATE TRIGGER fail_plugin_decision BEFORE INSERT ON security_events
		WHEN NEW.event_type = 'plugin.authorization_decision' BEGIN SELECT RAISE(FAIL, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	resp := e2ePostJSON(t, client, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(requestID))
	if resp.StatusCode != http.StatusInternalServerError || resp.Header.Get("Location") != "" {
		t.Fatalf("failed write = %d, Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	readAndClose(t, resp)
	if row := readPendingAuthorization(t, w, requestID); row.Status != "pending" {
		t.Fatalf("status after rollback = %s", row.Status)
	}
	var devices int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil || devices != 0 {
		t.Fatalf("devices after rollback = %d, %v", devices, err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_plugin_decision`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE plugin_authorizations SET request_expires_at_ms = 1000 WHERE request_id = ?`, requestID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE plugin_authorizations SET request_expires_at_ms = 1001 WHERE request_id = ?`, justBefore); err != nil {
		t.Fatal(err)
	}
	proc.Stop()
	proc = w.StartWeb(t, map[string]string{"FLIP_NOW": "1"})
	client = loginDecisionClient(t, proc, previewMailA)
	resp = e2ePostJSON(t, client, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(requestID))
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Location") != "" {
		t.Fatalf("exact expiry = %d, Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	readAndClose(t, resp)
	resp = e2ePostJSON(t, client, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(justBefore))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("one ms before expiry = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
}

func TestWebPluginDecisionConcurrentActionsHaveOneWinner(t *testing.T) {
	t.Parallel()
	w := decisionFixture(t)
	proc := w.StartWeb(t, nil)
	requestID := createDecisionRequest(t, proc, "")
	clients := []*http.Client{
		loginDecisionClient(t, proc, previewMailA),
		loginDecisionClient(t, proc, previewMailB),
		loginDecisionClient(t, proc, previewMailA),
	}
	paths := []string{"approve", "deny", "approve"}
	var wg sync.WaitGroup
	statuses := make([]int, len(paths))
	locations := make([]string, len(paths))
	for i := range paths {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp := e2ePostJSON(t, clients[i], proc.BaseURL, "/api/auth/authorize/"+paths[i], decisionBody(requestID))
			statuses[i], locations[i] = resp.StatusCode, resp.Header.Get("Location")
			resp.Body.Close()
		}()
	}
	wg.Wait()
	winners := 0
	for i, status := range statuses {
		if status == http.StatusSeeOther {
			winners++
		} else if status != http.StatusNotFound || locations[i] != "" {
			t.Fatalf("result %d = %d, Location %q", i, status, locations[i])
		}
	}
	if winners != 1 {
		t.Fatalf("winner count = %d: %v", winners, statuses)
	}
	row := readPendingAuthorization(t, w, requestID)
	if row.Status != "approved" && row.Status != "denied" {
		t.Fatalf("status = %s", row.Status)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var devices, events int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM security_events WHERE event_type = 'plugin.authorization_decision'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 || (row.Status == "approved" && devices != 1) || (row.Status == "denied" && devices != 0) {
		t.Fatalf("status %s, devices %d, events %d", row.Status, devices, events)
	}
	for _, location := range locations {
		if strings.Contains(location, previewOwnerA) || strings.Contains(location, previewOwnerB) {
			t.Fatal("owner leaked in redirect")
		}
	}
}
