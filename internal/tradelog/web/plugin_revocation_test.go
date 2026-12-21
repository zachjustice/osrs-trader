package web

// plugin_revocation_test.go is the Plugin/Browser-visible-and-
// revocable half: a Plugin bearer can end its own session through
// POST /api/auth/logout with no CSRF; a Browser caller can see and revoke
// Plugin sessions and Linked devices through GET/DELETE /api/sessions and
// GET/DELETE /api/devices; and a device revocation cascades to every
// session/credential minted for it while keeping the device row itself.
// Every bearer credential here is minted through the real
// authorize -> approve -> exchange chain (plugin_bearer_test.go's helpers),
// never hand-seeded.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func meAsPlugin(s *Server, token string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, "/api/me", nil, token))
	return rr
}

func logoutAsPlugin(s *Server, token string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, "/api/auth/logout", nil, token))
	return rr
}

// TestPluginLogoutRevokesOnlyItsOwnSessionWithNoCSRFRequired pins the
// bearer half: a Plugin logout takes no CSRF token (a bearer request
// carries no cookie to protect), ends its own session so the same token
// immediately stops authenticating, and never touches the Linked device or
// any other session.
func TestPluginLogoutRevokesOnlyItsOwnSessionWithNoCSRFRequired(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("70707070-7070-4707-8707-707070707070")
	seedCredential(t, s.journalPath, owner, "plugin-logout@example.com", authTestPassword, "active", true)
	client := loginAs(t, s, "plugin-logout@example.com")
	token := issuePluginBearer(t, s, client, "")

	if rr := meAsPlugin(s, token); rr.Code != http.StatusOK {
		t.Fatalf("GET /api/me before logout = %d: %s", rr.Code, rr.Body.String())
	}

	rr := logoutAsPlugin(s, token)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("plugin logout (no CSRF token presented) = %d, want 204: %s", rr.Code, rr.Body.String())
	}

	if rr := meAsPlugin(s, token); rr.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/me after plugin logout = %d, want 401", rr.Code)
	}

	// The Browser session that approved this credential is untouched.
	if rr := client.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusOK {
		t.Errorf("Browser session after plugin logout = %d, want 200 (untouched)", rr.Code)
	}
	// The Linked device is untouched: a fresh device list still shows it live.
	devices := decode[devicesResponse](t, client.do(http.MethodGet, "/api/devices", nil, nil).Body.Bytes())
	if len(devices.Devices) != 1 || devices.Devices[0].RevokedAtMs != nil {
		t.Errorf("devices after plugin logout = %+v, want one live device", devices.Devices)
	}
}

// TestPluginLogoutRejectsQueryAndBody mirrors the Browser logout route's own
// strictness (auth_test.go) for the bearer branch.
func TestPluginLogoutRejectsQueryAndBody(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("71717171-7171-4717-8717-717171717171")
	seedCredential(t, s.journalPath, owner, "plugin-logout-strict@example.com", authTestPassword, "active", true)
	token := issuePluginBearer(t, s, loginAs(t, s, "plugin-logout-strict@example.com"), "")

	rr := httptest.NewRecorder()
	req := pluginRequest(http.MethodPost, "/api/auth/logout?x=1", nil, token)
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query status = %d, want 422", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = pluginRequest(http.MethodPost, "/api/auth/logout", []byte(`{}`), token)
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("body status = %d, want 422", rr.Code)
	}

	// Neither malformed attempt revoked the still-usable credential.
	if rr := meAsPlugin(s, token); rr.Code != http.StatusOK {
		t.Errorf("GET /api/me after rejected logout attempts = %d, want 200", rr.Code)
	}
}

// TestSessionListIncludesLivePluginSessionWithDeviceLabel pins GET
// /api/sessions' merged shape: a Browser caller sees its own live Plugin
// session, carrying the Linked device's id and display name, never marked
// current (no bearer credential authorized this request).
func TestSessionListIncludesLivePluginSessionWithDeviceLabel(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("72727272-7272-4727-8727-727272727272")
	seedCredential(t, s.journalPath, owner, "mixed-sessions@example.com", authTestPassword, "active", true)
	client := loginAs(t, s, "mixed-sessions@example.com")
	issuePluginBearer(t, s, client, "")

	list := decode[sessionsResponse](t, client.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes())
	var pluginEntry *sessionJSON
	for i := range list.Sessions {
		if list.Sessions[i].Kind == "plugin" {
			pluginEntry = &list.Sessions[i]
		}
	}
	if pluginEntry == nil {
		t.Fatalf("sessions = %+v, want a plugin entry", list.Sessions)
	}
	if pluginEntry.DeviceID == nil || *pluginEntry.DeviceID == "" {
		t.Errorf("plugin entry device_id = %v, want a Linked device id", pluginEntry.DeviceID)
	}
	if pluginEntry.Label != "RuneLite" {
		t.Errorf("plugin entry label = %q, want the device name RuneLite", pluginEntry.Label)
	}
	if pluginEntry.Current {
		t.Error("plugin entry marked current on a Browser-authenticated list request")
	}
}

// TestSessionDeleteRevokesOwnedPluginSessionAndHidesForeignAndMissingIDs
// pins DELETE /api/sessions/{id}'s extension to Plugin sessions: an owned
// Plugin session is revocable the same way a Browser one is, a foreign
// Account's Plugin session and an unknown id answer the same 404, and the
// Linked device survives the revocation.
func TestSessionDeleteRevokesOwnedPluginSessionAndHidesForeignAndMissingIDs(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("73737373-7373-4737-8737-737373737373")
	const foreignOwner = auth.UserID("74747474-7474-4747-8747-747474747474")
	seedCredential(t, s.journalPath, owner, "plugin-delete-owner@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, foreignOwner, "plugin-delete-foreign@example.com", authTestPassword, "active", true)

	ownerClient := loginAs(t, s, "plugin-delete-owner@example.com")
	foreignClient := loginAs(t, s, "plugin-delete-foreign@example.com")
	ownerToken := issuePluginBearer(t, s, ownerClient, "")
	foreignToken := issuePluginBearer(t, s, foreignClient, "")

	ownerList := decode[sessionsResponse](t, ownerClient.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes())
	foreignList := decode[sessionsResponse](t, foreignClient.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes())
	var ownedPluginID, foreignPluginID string
	for _, session := range ownerList.Sessions {
		if session.Kind == "plugin" {
			ownedPluginID = session.ID
		}
	}
	for _, session := range foreignList.Sessions {
		if session.Kind == "plugin" {
			foreignPluginID = session.ID
		}
	}
	if ownedPluginID == "" || foreignPluginID == "" {
		t.Fatalf("missing plugin session ids: owner=%q foreign=%q", ownedPluginID, foreignPluginID)
	}

	var failureBodies []string
	for _, id := range []string{foreignPluginID, "missing-plugin-session-id"} {
		rr := ownerClient.deleteCSRF("/api/sessions/" + id)
		if rr.Code != http.StatusNotFound {
			t.Errorf("delete %q = %d, want 404: %s", id, rr.Code, rr.Body.String())
		}
		failureBodies = append(failureBodies, rr.Body.String())
	}
	if failureBodies[0] != failureBodies[1] {
		t.Errorf("foreign and missing plugin-session responses differ: %q vs %q", failureBodies[0], failureBodies[1])
	}
	if rr := meAsPlugin(s, foreignToken); rr.Code != http.StatusOK {
		t.Errorf("foreign plugin session affected by owner's failed deletes: status=%d", rr.Code)
	}

	if rr := ownerClient.deleteCSRF("/api/sessions/" + ownedPluginID); rr.Code != http.StatusNoContent {
		t.Fatalf("delete owned plugin session = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if rr := meAsPlugin(s, ownerToken); rr.Code != http.StatusUnauthorized {
		t.Errorf("owned plugin token after session delete = %d, want 401", rr.Code)
	}
	devices := decode[devicesResponse](t, ownerClient.do(http.MethodGet, "/api/devices", nil, nil).Body.Bytes())
	if len(devices.Devices) != 1 || devices.Devices[0].RevokedAtMs != nil {
		t.Errorf("devices after session delete = %+v, want the Linked device untouched", devices.Devices)
	}
}

// TestDevicesListIncludesRevokedAndRejectsForeignOrMissingIDs pins
// GET /api/devices' safe shape and DELETE /api/devices/{id}'s
// ownership/indistinguishability contract.
func TestDevicesListIncludesRevokedAndRejectsForeignOrMissingIDs(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("75757575-7575-4757-8757-757575757575")
	const foreignOwner = auth.UserID("76767676-7676-4767-8767-767676767676")
	seedCredential(t, s.journalPath, owner, "devices-owner@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, foreignOwner, "devices-foreign@example.com", authTestPassword, "active", true)
	ownerClient := loginAs(t, s, "devices-owner@example.com")
	foreignClient := loginAs(t, s, "devices-foreign@example.com")
	issuePluginBearer(t, s, ownerClient, "")
	foreignToken := issuePluginBearer(t, s, foreignClient, "")

	list := decode[devicesResponse](t, ownerClient.do(http.MethodGet, "/api/devices", nil, nil).Body.Bytes())
	if len(list.Devices) != 1 {
		t.Fatalf("devices = %+v, want exactly one owned device", list.Devices)
	}
	deviceID := list.Devices[0].ID
	if list.Devices[0].RevokedAtMs != nil {
		t.Fatalf("freshly approved device already revoked: %+v", list.Devices[0])
	}

	foreignList := decode[devicesResponse](t, foreignClient.do(http.MethodGet, "/api/devices", nil, nil).Body.Bytes())
	if len(foreignList.Devices) != 1 {
		t.Fatalf("foreign devices = %+v, want exactly one", foreignList.Devices)
	}
	foreignDeviceID := foreignList.Devices[0].ID

	var failureBodies []string
	for _, id := range []string{foreignDeviceID, "missing-device-id"} {
		rr := ownerClient.deleteCSRF("/api/devices/" + id)
		if rr.Code != http.StatusNotFound {
			t.Errorf("delete %q = %d, want 404: %s", id, rr.Code, rr.Body.String())
		}
		failureBodies = append(failureBodies, rr.Body.String())
	}
	if failureBodies[0] != failureBodies[1] {
		t.Errorf("foreign and missing device responses differ: %q vs %q", failureBodies[0], failureBodies[1])
	}
	if rr := meAsPlugin(s, foreignToken); rr.Code != http.StatusOK {
		t.Errorf("foreign device affected by owner's failed deletes: status=%d", rr.Code)
	}

	rr := ownerClient.deleteCSRF("/api/devices/" + deviceID)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("delete owned device = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	afterDelete := decode[devicesResponse](t, ownerClient.do(http.MethodGet, "/api/devices", nil, nil).Body.Bytes())
	if len(afterDelete.Devices) != 1 || afterDelete.Devices[0].ID != deviceID || afterDelete.Devices[0].RevokedAtMs == nil {
		t.Fatalf("device row after revocation = %+v, want retained as a tombstone", afterDelete.Devices)
	}
}

// TestDeviceDeleteCascadesToPluginSessionsAndRequiresCSRF pins the central
// distinction: revoking a device ends every Plugin session
// minted for it (the bearer stops authenticating on the very next request),
// while the device row itself is retained; and the mutation requires CSRF,
// unlike a bearer-authenticated Plugin logout.
func TestDeviceDeleteCascadesToPluginSessionsAndRequiresCSRF(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("77777770-7777-4777-8777-777777777770")
	seedCredential(t, s.journalPath, owner, "device-cascade@example.com", authTestPassword, "active", true)
	client := loginAs(t, s, "device-cascade@example.com")
	token := issuePluginBearer(t, s, client, "")

	list := decode[devicesResponse](t, client.do(http.MethodGet, "/api/devices", nil, nil).Body.Bytes())
	deviceID := list.Devices[0].ID

	// Missing CSRF token: refused, and the credential must remain usable.
	if rr := client.do(http.MethodDelete, "/api/devices/"+deviceID, nil, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("delete without CSRF = %d, want 403: %s", rr.Code, rr.Body.String())
	}
	if rr := meAsPlugin(s, token); rr.Code != http.StatusOK {
		t.Errorf("credential after CSRF-denied device delete = %d, want 200 (untouched)", rr.Code)
	}

	if rr := client.deleteCSRF("/api/devices/" + deviceID); rr.Code != http.StatusNoContent {
		t.Fatalf("delete owned device = %d, want 204: %s", rr.Code, rr.Body.String())
	}
	if rr := meAsPlugin(s, token); rr.Code != http.StatusUnauthorized {
		t.Errorf("plugin credential after device revoke = %d, want 401", rr.Code)
	}
	// The Browser session that revoked the device is untouched.
	if rr := client.do(http.MethodGet, "/api/me", nil, nil); rr.Code != http.StatusOK {
		t.Errorf("Browser session after device revoke = %d, want 200", rr.Code)
	}
}

// TestPluginBearerRequestsBoundLastSeenUpdatesOnTheDeviceAndSession pins
// that last-seen updates occur only after successful authenticated use: a
// real bearer request through SecureHandler visibly advances both the
// Plugin session's and the Linked device's last_seen_at_ms as observed
// through the ordinary read APIs.
func TestPluginBearerRequestsBoundLastSeenUpdatesOnTheDeviceAndSession(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("78787870-7878-4787-8787-787878787870")
	seedCredential(t, s.journalPath, owner, "last-seen@example.com", authTestPassword, "active", true)
	client := loginAs(t, s, "last-seen@example.com")
	token := issuePluginBearer(t, s, client, "")

	before := decode[devicesResponse](t, client.do(http.MethodGet, "/api/devices", nil, nil).Body.Bytes()).Devices[0]
	if before.LastSeenAtMs != nil {
		t.Fatalf("device last_seen_at_ms before any bearer use = %v, want nil", before.LastSeenAtMs)
	}

	if rr := meAsPlugin(s, token); rr.Code != http.StatusOK {
		t.Fatalf("GET /api/me as plugin = %d: %s", rr.Code, rr.Body.String())
	}

	after := decode[devicesResponse](t, client.do(http.MethodGet, "/api/devices", nil, nil).Body.Bytes()).Devices[0]
	if after.LastSeenAtMs == nil {
		t.Errorf("device last_seen_at_ms after a successful bearer request = nil, want a timestamp")
	}

	sessions := decode[sessionsResponse](t, client.do(http.MethodGet, "/api/sessions", nil, nil).Body.Bytes())
	for _, session := range sessions.Sessions {
		if session.Kind == "plugin" && session.LastSeenAtMs == nil {
			t.Errorf("plugin session last_seen_at_ms after a successful bearer request = nil, want a timestamp")
		}
	}
}

// TestPluginBearerRequestsAnswerWhileTheWriteLockIsHeld pins that a Plugin
// request never queues behind another writer for its last-seen touch: with
// the journal write lock held elsewhere, a request whose session and device
// were just touched and one whose touch is due both answer promptly, and the
// deferred touch lands on the first request after the lock frees.
func TestPluginBearerRequestsAnswerWhileTheWriteLockIsHeld(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("79797970-7979-4797-8797-797979797970")
	seedCredential(t, s.journalPath, owner, "last-seen-locked@example.com", authTestPassword, "active", true)
	client := loginAs(t, s, "last-seen-locked@example.com")
	token := issuePluginBearer(t, s, client, "")
	if rr := meAsPlugin(s, token); rr.Code != http.StatusOK {
		t.Fatalf("GET /api/me as plugin = %d: %s", rr.Code, rr.Body.String())
	}

	db := openJournalFile(t, s.journalPath)
	ctx := context.Background()
	lastSeen := func() (session, device int64) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT s.last_seen_at_ms, d.last_seen_at_ms
			FROM plugin_sessions s JOIN plugin_devices d ON d.user_id = s.user_id AND d.device_id = s.device_id
			WHERE s.user_id = ?`, string(owner)).Scan(&session, &device); err != nil {
			t.Fatalf("read last_seen_at_ms: %v", err)
		}
		return session, device
	}
	holder, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	holdLock := func() {
		t.Helper()
		if _, err := holder.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
	}
	releaseLock := func() {
		t.Helper()
		if _, err := holder.ExecContext(ctx, "ROLLBACK"); err != nil {
			t.Fatal(err)
		}
	}
	answersPromptly := func(label string) {
		t.Helper()
		start := time.Now()
		rr := meAsPlugin(s, token)
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("%s: request took %v with the write lock held, want no wait", label, elapsed)
		}
		if rr.Code != http.StatusOK {
			t.Errorf("%s: GET /api/me as plugin = %d: %s", label, rr.Code, rr.Body.String())
		}
	}

	holdLock()
	answersPromptly("fresh touch")
	releaseLock()

	// Age both rows past the throttle so the next request's touch is due.
	stale := time.Now().Add(-2 * time.Minute).UnixMilli()
	for _, table := range []string{"plugin_sessions", "plugin_devices"} {
		if _, err := db.ExecContext(ctx, `UPDATE `+table+` SET last_seen_at_ms = ? WHERE user_id = ?`, stale, string(owner)); err != nil {
			t.Fatal(err)
		}
	}
	holdLock()
	answersPromptly("due touch")
	releaseLock()
	if session, device := lastSeen(); session != stale || device != stale {
		t.Errorf("last_seen_at_ms after a touch under a held lock = %d/%d, want unchanged %d", session, device, stale)
	}

	if rr := meAsPlugin(s, token); rr.Code != http.StatusOK {
		t.Fatalf("GET /api/me as plugin after the lock frees = %d: %s", rr.Code, rr.Body.String())
	}
	if session, device := lastSeen(); session <= stale || device <= stale {
		t.Errorf("last_seen_at_ms once the lock frees = %d/%d, want later than %d", session, device, stale)
	}
}
