package e2e

// Issue #97: reauthorizing an EXISTING Linked device through loopback PKCE,
// driven end to end against the compiled `flip web` binary over real HTTPS.
// Issues #89-#96 already proved the fresh-device happy path, the foreign/
// unknown-hint refusal at approval (cli_web_authorize_decision_test.go), the
// "none"/"reauthorization" preview states for an UNREVOKED device
// (cli_web_authorize_preview_test.go), and that a lifecycle revocation's own
// recovery path re-links a device (cli_web_plugin_lifecycle_revocation_test.go).
// What this file adds is the returning-installation story those left open:
// a device that accumulated historical session churn and was explicitly
// revoked, previewed as "revoked" rather than merely "reauthorization",
// restored by an explicit approval that preserves its identity, exchanged
// for exactly one new usable session while every older credential and code
// stays dead, all without rewriting a single row of Portfolio evidence --
// plus the active-session-capacity accounting a reused hint is and is not
// exempt from.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// deviceIDSet is the caller's Linked-device roster as a sorted id list, so an
// assertion can name the exact rows that must survive an authorization rather
// than only their count -- a replacement device row would keep the count.
func deviceIDSet(devices e2eDevicesResponse) []string {
	ids := make([]string, 0, len(devices.Devices))
	for _, d := range devices.Devices {
		ids = append(ids, d.ID)
	}
	slices.Sort(ids)
	return ids
}

func sortedPair(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

// seededSessionSnapshot renders the two historical plugin_sessions rows this
// suite seeds directly (reauth-expired-session, reauth-revoked-session) via
// SQLite's own quote() representation, so a before/after comparison catches
// any change reauthorization makes to them -- including an owner or device
// reassignment, or clearing revoked_at_ms back to NULL, which record equality
// alone (a fixed row count) would not.
func seededSessionSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT quote(session_id) || '|' || quote(user_id) || '|' || quote(device_id) || '|' || quote(scope) || '|' || quote(created_at_ms) || '|' || quote(last_seen_at_ms) || '|' || quote(expires_at_ms) || '|' || quote(revoked_at_ms) || '|' || quote(revoke_reason)
		FROM plugin_sessions WHERE session_id IN ('reauth-expired-session', 'reauth-revoked-session') ORDER BY session_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 {
		t.Fatalf("seeded historical sessions = %d rows, want exactly 2", len(lines))
	}
	return strings.Join(lines, "\n")
}

// reauthorizationAuthorizeQuery gives each half of this returning-device
// scenario its own PKCE binding and device label. The normal bearer helper
// intentionally uses the RFC vector; this test must prove a returned code is
// bound to the returning installation's NEW challenge instead.
func reauthorizationAuthorizeQuery(t *testing.T, redirectURI, deviceID, verifier, deviceName string) string {
	t.Helper()
	query, err := url.ParseQuery(pluginBearerAuthorizeQuery(redirectURI, pluginBearerRequest{deviceID: deviceID}))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(verifier))
	query.Set("code_challenge", base64.RawURLEncoding.EncodeToString(digest[:]))
	query.Set("device_name", deviceName)
	return query.Encode()
}

// reauthEvidenceTables is the Portfolio state a reauthorization must never
// rewrite or relabel, however many devices, sessions, or codes it touches.
var reauthEvidenceTables = []string{"ge_offers", "ge_offer_observations", "decisions", "flip_overrides"}

// TestWebReauthorizeRevokedDeviceRestoresIdentityPreservesEvidenceAndInvalidatesOldCredentials
// is the central proof: authorize a fresh device, accumulate expired and
// revoked Plugin sessions against it, revoke the device itself, then begin
// a brand new loopback authorization naming the remembered device id as an
// untrusted hint. The owning Account's preview must report "revoked", not
// merely "reauthorization"; explicit approval must preserve the device UUID,
// clear its revoked marker, and mint exactly one new usable session while
// the original bearer and every seeded historical session stay dead; and
// Offer, Observation, Decision, and Override rows already on the books must
// come out byte-identical.
func TestWebReauthorizeRevokedDeviceRestoresIdentityPreservesEvidenceAndInvalidatesOldCredentials(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)
	const oldVerifier = "old-approved-code-verifier-0123456789-ABCDEFGHIJKLM"
	const returningVerifier = "returning-device-verifier-0123456789-NOPQRSTUVWXYZ"
	const returningDeviceName = "RuneLite returning e2e"

	// A fresh device, linked the ordinary way.
	oldToken := issuePluginBearer(t, proc, previewMailA, "")
	status, body := meAsPluginE2E(t, proc, oldToken)
	if status != http.StatusOK {
		t.Fatalf("GET /api/me before reauthorization = %d: %s", status, body)
	}
	deviceID := pluginDeviceIDFromMe(t, body)

	// Portfolio evidence this installation already produced, before anything
	// is revoked or reauthorized.
	if status, body := pushOfferAsPlugin(t, proc, oldToken, "reauth-offer"); status != http.StatusOK {
		t.Fatalf("seed offer push = %d: %s", status, body)
	}
	if status, body := pushOfferObservationsAsPlugin(t, proc, oldToken, "reauth-batch", "reauth-observation-offer", "reauth-observation-event"); status != http.StatusOK {
		t.Fatalf("seed observation push = %d: %s", status, body)
	}

	browserA := followingWebClient(t)
	if resp := e2eLoginClient(t, browserA, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login A = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	_, devicesBeforeRevocation := e2eListDevices(t, browserA, proc.BaseURL)
	if len(devicesBeforeRevocation.Devices) != 1 {
		t.Fatalf("devices before revocation = %+v, want exactly the original identity", devicesBeforeRevocation.Devices)
	}
	originalDevice := devicesBeforeRevocation.Devices[0]
	if originalDevice.ID != deviceID {
		t.Fatalf("device before revocation = %+v, want id %s", originalDevice, deviceID)
	}
	if originalDevice.Name == returningDeviceName {
		t.Fatal("returning request must carry a distinct device name")
	}
	if resp := e2ePutJSON(t, browserA, proc.BaseURL, "/api/overrides/reauth-offer", []byte(`{"override":"force_flip"}`)); resp.StatusCode != http.StatusOK {
		t.Fatalf("seed override = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	w.SeedRecommendations(t, []harness.Recommendation{{
		Owner: previewOwnerA, RecommendationID: 9701, CreatedAtMs: 1_700_000_000_000, Source: "cli", Semantics: 1, ConfigJSON: map[string]any{},
	}})
	if _, err := db.Exec(`INSERT INTO decisions
		(user_id, character_id, device_id, decided_at_ms, recommendation_id, item_id, action, buy, sell, qty, net_unit, offer_uuid, decision_id)
		VALUES (?, ?, ?, 1700000001000, 9701, 561, 'accept', 100, 120, 5, 4.0, 'reauth-offer', 'reauth-decision-1')`,
		previewOwnerA, harness.CharacterOf(previewOwnerA), deviceID); err != nil {
		t.Fatalf("seed decision: %v", err)
	}

	// Keep an approved, unexchanged code from before revocation. It has its
	// own verifier/challenge, so the returning approval must explicitly close
	// it rather than accidentally proving only a reused PKCE binding works.
	oldCallback := startLoopbackCallback(t)
	status, body = authorizeAt(t, proc.Client, proc.BaseURL,
		reauthorizationAuthorizeQuery(t, oldCallback.RedirectURI, deviceID, oldVerifier, originalDevice.Name))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize for old code = %d: %s", status, body)
	}
	var oldCreated authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &oldCreated); err != nil {
		t.Fatal(err)
	}
	resp := e2ePostJSON(t, browserA, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(oldCreated.RequestID))
	captured := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK || captured != "captured" {
		t.Fatalf("old-code approval did not land on the loopback listener: %d %q", resp.StatusCode, captured)
	}
	oldCode := oldCallback.await(t).Get("code")
	if oldCode == "" {
		t.Fatal("old callback carried no code")
	}

	// Historical session churn accumulated by this installation before it
	// was ever revoked: one that expired on its own, one already revoked.
	const dummyScope = "recommendations:read trades:read offers:write decisions:write"
	if _, err := db.Exec(`INSERT INTO plugin_sessions (session_id, user_id, device_id, scope, created_at_ms, expires_at_ms, revoked_at_ms, revoke_reason)
		VALUES ('reauth-expired-session', ?, ?, ?, 0, 0, NULL, NULL)`, previewOwnerA, deviceID, dummyScope); err != nil {
		t.Fatalf("seed expired session: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_sessions (session_id, user_id, device_id, scope, created_at_ms, expires_at_ms, revoked_at_ms, revoke_reason)
		VALUES ('reauth-revoked-session', ?, ?, ?, 1, 999999999999, 5, 'test_seed')`, previewOwnerA, deviceID, dummyScope); err != nil {
		t.Fatalf("seed revoked session: %v", err)
	}
	var expiredBeforeRevocation int
	if err := db.QueryRow(`SELECT expires_at_ms <= 0 FROM plugin_sessions WHERE session_id = 'reauth-expired-session'`).Scan(&expiredBeforeRevocation); err != nil {
		t.Fatal(err)
	}
	if expiredBeforeRevocation != 1 {
		t.Fatalf("seeded historical session is not expired at FLIP_NOW=0")
	}

	before := harness.PersonalRowSnapshot(t, db, reauthEvidenceTables)

	// Revoke the device itself (the Browser-driven half of issue #95).
	if resp := e2eDeleteDevice(t, browserA, proc.BaseURL, deviceID); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke device = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	if status, body := meAsPluginE2E(t, proc, oldToken); status != http.StatusUnauthorized {
		t.Fatalf("old bearer after device revoke = %d, want 401: %s", status, body)
	}
	// The device revoke cascade closes every unrevoked session for the
	// device, historical churn included. Snapshot the two seeded rows AFTER
	// that cascade so the later comparison isolates what REAUTHORIZATION
	// itself does to them, not the device revoke it followed.
	historicalBefore := seededSessionSnapshot(t, db)

	// Make the returning request observably newer than the original device.
	// The Browser session stays live, while the process's clock makes an
	// accidental device-row replacement detectable through created_at_ms.
	proc.Stop()
	proc = w.StartWeb(t, map[string]string{"FLIP_NOW": "1"})

	// A new loopback authorization naming the remembered device id as an
	// untrusted hint -- the Plugin has no way to know whether the server
	// still trusts it.
	cb := startLoopbackCallback(t)
	query := reauthorizationAuthorizeQuery(t, cb.RedirectURI, deviceID, returningVerifier, returningDeviceName)
	status, body = authorizeAt(t, proc.Client, proc.BaseURL, query)
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}

	// The owning Account's preview reports the REVOKED state, distinct from
	// plain reauthorization of a live device.
	status, body = previewAt(t, browserA, proc.BaseURL, created.RequestID)
	if status != http.StatusOK {
		t.Fatalf("preview = %d: %s", status, body)
	}
	var preview authorizePreviewBody
	if err := json.Unmarshal([]byte(body), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.DeviceHint != "revoked" {
		t.Errorf("preview.DeviceHint = %q, want revoked", preview.DeviceHint)
	}
	if preview.Account.Email != previewMailA {
		t.Errorf("preview.Account.Email = %q, want %q", preview.Account.Email, previewMailA)
	}

	// Explicit approval: preserves the device UUID and clears its revoked
	// marker, then redirects to the NEW challenge/redirect's loopback
	// listener.
	resp = e2ePostJSON(t, browserA, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(created.RequestID))
	captured = readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK || captured != "captured" {
		t.Fatalf("approval did not land on the loopback listener: %d %q", resp.StatusCode, captured)
	}
	values := cb.await(t)
	newCode := values.Get("code")
	if newCode == "" {
		t.Fatalf("callback carried no code: %v", values)
	}

	_, devicesAfterApproval := e2eListDevices(t, browserA, proc.BaseURL)
	if len(devicesAfterApproval.Devices) != 1 {
		t.Fatalf("devices after reauthorization = %+v, want exactly the one restored identity", devicesAfterApproval.Devices)
	}
	if got := devicesAfterApproval.Devices[0]; got.ID != deviceID || got.RevokedAtMs != nil || got.Name != originalDevice.Name || got.CreatedAtMs != originalDevice.CreatedAtMs {
		t.Fatalf("restored device = %+v, want original id/name/creation (%s/%q/%d) and no revoked marker", got, deviceID, originalDevice.Name, originalDevice.CreatedAtMs)
	}

	// The pre-revocation code is now invalid even with its original verifier
	// and callback. This goes through the HTTPS token endpoint, not a direct
	// database assertion, so it proves the old grant can never be redeemed.
	plugin := independentWebClient(t)
	status, body, _ = exchangeToken(t, plugin, proc.BaseURL, tokenForm(oldCode, oldCallback.RedirectURI, oldVerifier))
	assertInvalidGrant(t, status, body)

	// Exchange: exactly one new usable session, with the returning
	// request's distinct verifier and its own loopback redirect.
	status, tokenBody, _ := exchangeToken(t, plugin, proc.BaseURL, tokenForm(newCode, cb.RedirectURI, returningVerifier))
	if status != http.StatusOK {
		t.Fatalf("exchange = %d: %s", status, tokenBody)
	}
	var issued tokenSuccessBody
	if err := json.Unmarshal([]byte(tokenBody), &issued); err != nil {
		t.Fatal(err)
	}
	if issued.AccessToken == "" || issued.AccessToken == oldToken {
		t.Errorf("access_token = %q, want a fresh credential distinct from the original", issued.AccessToken)
	}

	status, body = meAsPluginE2E(t, proc, issued.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("GET /api/me with the reauthorized bearer = %d: %s", status, body)
	}
	if got := pluginDeviceIDFromMe(t, body); got != deviceID {
		t.Errorf("reauthorized device_id = %s, want the surviving %s", got, deviceID)
	}

	// Every older credential remains dead.
	if status, body := meAsPluginE2E(t, proc, oldToken); status != http.StatusUnauthorized {
		t.Fatalf("original bearer after reauthorization = %d, want 401: %s", status, body)
	}
	var realActiveSessions int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_sessions
		WHERE device_id = ? AND revoked_at_ms IS NULL
		AND session_id NOT IN ('reauth-expired-session', 'reauth-revoked-session')`, deviceID).Scan(&realActiveSessions); err != nil {
		t.Fatal(err)
	}
	if realActiveSessions != 1 {
		t.Errorf("real active sessions for %s = %d, want exactly 1", deviceID, realActiveSessions)
	}
	// The two historical rows accumulated before the device was revoked are
	// exactly as the device-revoke cascade left them -- REAUTHORIZATION
	// itself rewrites neither.
	if got := seededSessionSnapshot(t, db); got != historicalBefore {
		t.Errorf("seeded historical sessions changed across reauthorization:\nbefore:\n%s\nafter:\n%s", historicalBefore, got)
	}
	var approvedUnexchanged int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_authorizations WHERE device_id = ? AND status = 'approved'`, deviceID).Scan(&approvedUnexchanged); err != nil {
		t.Fatal(err)
	}
	if approvedUnexchanged != 0 {
		t.Errorf("approved-but-unexchanged codes for %s = %d, want none left dangling", deviceID, approvedUnexchanged)
	}

	// Nothing about Portfolio evidence moved.
	after := harness.PersonalRowSnapshot(t, db, reauthEvidenceTables)
	if after != before {
		t.Errorf("Portfolio evidence changed across reauthorization:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// Audit events carry only the allowlisted identifiers -- no code, token,
	// verifier, state, redirect, or device-label text -- and the journal-wide
	// sweep confirms no plaintext credential reached disk at all.
	var decisionMetadata string
	if err := db.QueryRow(`SELECT metadata_json FROM security_events
		WHERE event_type = 'plugin.authorization_decision' AND request_id = ?`, created.RequestID).Scan(&decisionMetadata); err != nil {
		t.Fatal(err)
	}
	var exchangeMetadata string
	if err := db.QueryRow(`SELECT metadata_json FROM security_events
		WHERE event_type = 'plugin.token_exchange' AND request_id = ?`, created.RequestID).Scan(&exchangeMetadata); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{oldCode, newCode, issued.AccessToken, oldVerifier, returningVerifier, tokenTestState, oldCallback.RedirectURI, cb.RedirectURI, originalDevice.Name, returningDeviceName} {
		if strings.Contains(decisionMetadata, forbidden) {
			t.Errorf("decision audit metadata carries %q: %s", forbidden, decisionMetadata)
		}
		if strings.Contains(exchangeMetadata, forbidden) {
			t.Errorf("exchange audit metadata carries %q: %s", forbidden, exchangeMetadata)
		}
	}
	assertJournalHasNoPlaintext(t, db, oldCode, newCode, issued.AccessToken, oldVerifier, returningVerifier)
}

// TestWebReauthorizeForeignOrRandomHintNeverTouchesAnotherAccountsRevokedDevice
// extends issue #91's own foreign/unknown-hint refusal
// (TestWebPluginDecisionForeignAndUnknownHintsAreIndistinguishable) with the
// case that gives it teeth: the targeted device belongs to another Account
// AND is already revoked. A caller who does not own it must see the
// identical "none" preview and identical approval refusal a random UUID
// would produce, and the foreign device's revocation must survive the
// attempt untouched.
func TestWebReauthorizeForeignOrRandomHintNeverTouchesAnotherAccountsRevokedDevice(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	const deviceB = "3fa85f64-5717-4562-b3fc-2c963f66afb7"
	const unknown = "3fa85f64-5717-4562-b3fc-2c963f66afb8"
	seedPreviewDevice(t, w, deviceB, previewOwnerB)
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE plugin_devices SET revoked_at_ms = 1 WHERE device_id = ?`, deviceB); err != nil {
		t.Fatal(err)
	}
	proc := w.StartWeb(t, nil)

	foreignRequest := createDecisionRequest(t, proc, "&requested_device_id="+deviceB)
	unknownRequest := createDecisionRequest(t, proc, "&requested_device_id="+unknown)
	clientA := loginDecisionClient(t, proc, previewMailA)

	for _, requestID := range []string{foreignRequest, unknownRequest} {
		status, body := previewAt(t, clientA, proc.BaseURL, requestID)
		if status != http.StatusOK {
			t.Fatalf("preview %s = %d: %s", requestID, status, body)
		}
		var preview authorizePreviewBody
		if err := json.Unmarshal([]byte(body), &preview); err != nil {
			t.Fatal(err)
		}
		if preview.DeviceHint != "none" {
			t.Errorf("preview of %s DeviceHint = %q, want none: a foreign/unknown device must never surface as revoked or reauthorizable", requestID, preview.DeviceHint)
		}
	}

	var approvalBodies []string
	for _, requestID := range []string{foreignRequest, unknownRequest} {
		resp := e2ePostJSON(t, clientA, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(requestID))
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Location") != "" {
			t.Fatalf("approval of %s = %d, Location %q: %s", requestID, resp.StatusCode, resp.Header.Get("Location"), body)
		}
		approvalBodies = append(approvalBodies, body)
	}
	if approvalBodies[0] != approvalBodies[1] {
		t.Errorf("foreign and unknown approval refusals differ: %q vs %q", approvalBodies[0], approvalBodies[1])
	}

	// No replacement device for A, B's device is still exactly one row and
	// still revoked, and neither request bound an owner.
	_, devicesA := e2eListDevices(t, clientA, proc.BaseURL)
	if len(devicesA.Devices) != 0 {
		t.Errorf("A's devices = %+v, want none created by a refused hint", devicesA.Devices)
	}
	var deviceBCount int
	var deviceBRevoked *int64
	if err := db.QueryRow(`SELECT count(*), max(revoked_at_ms) FROM plugin_devices WHERE device_id = ?`, deviceB).Scan(&deviceBCount, &deviceBRevoked); err != nil {
		t.Fatal(err)
	}
	if deviceBCount != 1 || deviceBRevoked == nil || *deviceBRevoked != 1 {
		t.Errorf("B's device after refused foreign probes = count %d revoked_at_ms %v, want exactly one row still revoked at 1", deviceBCount, deviceBRevoked)
	}
	for _, requestID := range []string{foreignRequest, unknownRequest} {
		row := readPendingAuthorization(t, w, requestID)
		if row.Status != "pending" || row.UserID != nil || row.DeviceID != nil {
			t.Errorf("request %s after refusal = %+v, want an unbound pending request", requestID, row)
		}
	}
}

// TestWebReauthorizeOmittedHintCreatesDistinctDeviceAndReuseObeysSessionCap
// covers issue #97's capacity acceptance criterion: omitting the hint always
// creates a distinct Linked device, and reusing an owned hint does not grow
// the device roster -- but the resulting session is still subject to the
// same Account-wide active-session cap (browser + plugin sessions + approved,
// unexchanged codes) every other session creation obeys, with no partial
// state left behind by a refusal.
//
// The ticket calls that cap "the 20-device cap", which is loose phrasing for
// the ONE cap the contract actually fixes: "Limit session lists by a maximum
// 20 active browser/plugin families per account" (plans/userlogin/contracts/
// api.md step 03, enforced as journal.MaxActiveSessionsPerAccount). There is
// deliberately no Linked-device limit anywhere in the contract or the schema,
// and this ticket does not introduce one -- a Linked device is durable
// installation identity, not a revocable access period, and revoked device
// rows are retained on purpose (internal/journal/plugin_devices.go), so a
// roster count is not a capacity budget at all. "Reuse does not consume the
// cap" therefore has exactly two observable meanings, and both are asserted
// below: reuse never appends a device row to the roster, and reuse spends
// only the one family slot its own new session occupies -- which is why
// closing device1's own session is what frees room for its replacement.
func TestWebReauthorizeOmittedHintCreatesDistinctDeviceAndReuseObeysSessionCap(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	proc := w.StartWeb(t, nil)

	token1 := issuePluginBearer(t, proc, previewMailA, "")
	status1, body1 := meAsPluginE2E(t, proc, token1)
	if status1 != http.StatusOK {
		t.Fatalf("GET /api/me (token1) = %d: %s", status1, body1)
	}
	device1 := pluginDeviceIDFromMe(t, body1)

	token2 := issuePluginBearerAs(t, proc, pluginBearerRequest{email: previewMailA})
	status2, body2 := meAsPluginE2E(t, proc, token2)
	if status2 != http.StatusOK {
		t.Fatalf("GET /api/me (token2) = %d: %s", status2, body2)
	}
	device2 := pluginDeviceIDFromMe(t, body2)
	if device1 == device2 {
		t.Fatalf("two hintless authorizations linked the SAME device %s", device1)
	}

	clientA := followingWebClient(t)
	if resp := e2eLoginClient(t, clientA, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login A = %d", resp.StatusCode)
	} else {
		readAndClose(t, resp)
	}
	_, devices := e2eListDevices(t, clientA, proc.BaseURL)
	roster := deviceIDSet(devices)
	if want := []string{device1, device2}; !slices.Equal(roster, sortedPair(want)) {
		t.Fatalf("devices after two hintless authorizations = %v, want exactly the two distinct devices %v", roster, sortedPair(want))
	}

	// Fill the Account's active-session budget with churn tied to device2,
	// leaving device1's own real session as the only slot reauthorizing it
	// can free by closing itself. The baseline already includes every
	// Browser session issuePluginBearer's own approving login left behind,
	// so the dummy count is computed rather than assumed.
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	const dummyScope = "recommendations:read trades:read offers:write decisions:write"
	baseline := capacityComponentsTotal(t, db, previewOwnerA)
	// Two OVER the cap: even after reauthorization closes device1's own
	// session (freeing one slot), the count must still be AT the cap.
	dummiesNeeded := (maxActiveSessionsPerAccount + 2) - baseline
	if dummiesNeeded < 1 {
		t.Fatalf("baseline capacity usage = %d, already at or over the cap before seeding any dummy session", baseline)
	}
	for i := range dummiesNeeded {
		if _, err := db.Exec(`INSERT INTO plugin_sessions (session_id, user_id, device_id, scope, created_at_ms, expires_at_ms)
			VALUES (?, ?, ?, ?, 1, 999999999999)`, sessionSeedID(i), previewOwnerA, device2, dummyScope); err != nil {
			t.Fatalf("seed capacity session %d: %v", i, err)
		}
	}
	total := capacityComponentsTotal(t, db, previewOwnerA)
	if total != maxActiveSessionsPerAccount+2 {
		t.Fatalf("seeded active-session total = %d, want exactly %d", total, maxActiveSessionsPerAccount+2)
	}

	// A brand new, hintless authorization is refused outright: no session it
	// could free.
	cbFresh := startLoopbackCallback(t)
	freshQuery := pluginBearerAuthorizeQuery(cbFresh.RedirectURI, pluginBearerRequest{})
	status, body := authorizeAt(t, proc.Client, proc.BaseURL, freshQuery)
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d: %s", status, body)
	}
	var freshCreated authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &freshCreated); err != nil {
		t.Fatal(err)
	}
	resp := e2ePostJSON(t, clientA, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(freshCreated.RequestID))
	respBody := readAndClose(t, resp)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(respBody, "session_limit_reached") {
		t.Fatalf("hintless approval at capacity = %d: %s, want 409 session_limit_reached", resp.StatusCode, respBody)
	}

	// Reusing device1's own hint at 22 active: closing device1's own session
	// frees exactly one slot (to 21), which is still OVER the cap --
	// refused, atomically, so device1's original session survives untouched.
	cbReuse := startLoopbackCallback(t)
	reuseQuery := pluginBearerAuthorizeQuery(cbReuse.RedirectURI, pluginBearerRequest{deviceID: device1})
	status, body = authorizeAt(t, proc.Client, proc.BaseURL, reuseQuery)
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d: %s", status, body)
	}
	var reuseCreated authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &reuseCreated); err != nil {
		t.Fatal(err)
	}
	resp = e2ePostJSON(t, clientA, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(reuseCreated.RequestID))
	respBody = readAndClose(t, resp)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(respBody, "session_limit_reached") {
		t.Fatalf("hint-reuse approval at capacity = %d: %s, want 409 session_limit_reached", resp.StatusCode, respBody)
	}
	if status, body := meAsPluginE2E(t, proc, token1); status != http.StatusOK {
		t.Fatalf("device1's original bearer after a REFUSED reauthorization = %d, want still 200 (no partial commit): %s", status, body)
	}
	_, devicesAfterRefusal := e2eListDevices(t, clientA, proc.BaseURL)
	if got := deviceIDSet(devicesAfterRefusal); !slices.Equal(got, roster) {
		t.Errorf("device roster after refused reauthorization = %v, want the unchanged %v", got, roster)
	}

	// Free two dummy slots (to the cap) and retry the SAME hint reuse:
	// closing device1's own session now brings the count one UNDER the cap,
	// so it succeeds without growing the device roster.
	if _, err := db.Exec(`DELETE FROM plugin_sessions WHERE session_id IN (?, ?)`, sessionSeedID(0), sessionSeedID(1)); err != nil {
		t.Fatal(err)
	}
	if got := capacityComponentsTotal(t, db, previewOwnerA); got != maxActiveSessionsPerAccount {
		t.Fatalf("active-session total after freeing two slots = %d, want exactly %d", got, maxActiveSessionsPerAccount)
	}
	cbRetry := startLoopbackCallback(t)
	retryQuery := pluginBearerAuthorizeQuery(cbRetry.RedirectURI, pluginBearerRequest{deviceID: device1})
	status, body = authorizeAt(t, proc.Client, proc.BaseURL, retryQuery)
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d: %s", status, body)
	}
	var retryCreated authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &retryCreated); err != nil {
		t.Fatal(err)
	}
	resp = e2ePostJSON(t, clientA, proc.BaseURL, "/api/auth/authorize/approve", decisionBody(retryCreated.RequestID))
	captured := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK || captured != "captured" {
		t.Fatalf("hint-reuse approval under the cap = %d %q, want it to land on the loopback listener", resp.StatusCode, captured)
	}
	values := cbRetry.await(t)
	code := values.Get("code")
	if code == "" {
		t.Fatal("retry callback carried no code")
	}
	plugin := independentWebClient(t)
	exchangeStatus, exchangeBody, _ := exchangeToken(t, plugin, proc.BaseURL, tokenForm(code, cbRetry.RedirectURI, tokenTestVerifier))
	if exchangeStatus != http.StatusOK {
		t.Fatalf("exchange under the cap = %d: %s", exchangeStatus, exchangeBody)
	}
	var issued tokenSuccessBody
	if err := json.Unmarshal([]byte(exchangeBody), &issued); err != nil {
		t.Fatal(err)
	}
	if status, body := meAsPluginE2E(t, proc, issued.AccessToken); status != http.StatusOK {
		t.Fatalf("newly reauthorized bearer = %d: %s", status, body)
	} else if got := pluginDeviceIDFromMe(t, body); got != device1 {
		t.Errorf("reauthorized device_id = %s, want the reused %s", got, device1)
	}
	if status, body := meAsPluginE2E(t, proc, token1); status != http.StatusUnauthorized {
		t.Fatalf("device1's original bearer after a SUCCESSFUL reauthorization = %d, want 401: %s", status, body)
	}
	_, devicesAfterSuccess := e2eListDevices(t, clientA, proc.BaseURL)
	if got := deviceIDSet(devicesAfterSuccess); !slices.Equal(got, roster) {
		t.Errorf("device roster after successful reauthorization = %v, want the unchanged %v: reuse must never consume the cap by growing the roster, nor swap in a replacement row", got, roster)
	}
}

func sessionSeedID(i int) string {
	return "capacity-seed-session-" + string(rune('a'+i))
}

// capacityComponentsTotal mirrors internal/journal's countSessionCapacity
// exactly: live Browser sessions, live Plugin sessions, and approved-but-
// unexchanged codes, all summed for one owner. e2e cannot import that
// internal package (see cli_web_login_test.go's maxActiveSessionsPerAccount),
// so a test computes its own seeding relative to this rather than assuming
// a fixed baseline -- issuePluginBearer's own approving login leaves a
// Browser session behind too.
func capacityComponentsTotal(t *testing.T, db *sql.DB, owner string) int {
	t.Helper()
	var total int
	if err := db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM browser_sessions WHERE user_id = ? AND revoked_at_ms IS NULL) +
		(SELECT COUNT(*) FROM plugin_sessions WHERE user_id = ? AND revoked_at_ms IS NULL) +
		(SELECT COUNT(*) FROM plugin_authorizations WHERE user_id = ? AND status = 'approved')`,
		owner, owner, owner).Scan(&total); err != nil {
		t.Fatal(err)
	}
	return total
}
