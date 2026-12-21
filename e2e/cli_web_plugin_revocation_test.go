package e2e

// Revoking Plugin access from the Browser and the Plugin, driven
// end to end against the compiled `flip web` binary over real HTTPS.
// internal/tradelog/web's own httptest suite (plugin_revocation_test.go)
// already pins the handler logic in detail -- merged session shape, owner
// scoping, 404 indistinguishability, CSRF requirements, device cascade. What
// only a compiled-process test can prove is that a real bearer credential
// minted through the actual loopback PKCE flow (never hand-seeded) can log
// itself out with no CSRF token at all, and that a Browser session managing
// that same Account's sessions/devices sees and revokes it through the real
// route registry and canonical-origin boundary, against a process with no
// server-wide owner to fall back to.

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

func pluginLogout(t *testing.T, proc *harness.WebProcess, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/auth/logout", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("POST /api/auth/logout (bearer): %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

func meAsPluginE2E(t *testing.T, proc *harness.WebProcess, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatalf("GET /api/me (bearer): %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

// pluginDeviceIDFromMe reads the Linked device id a Plugin caller's
// GET /api/me reports, failing rather than returning "" so a silently
// absent id can never make a device-identity assertion vacuous.
func pluginDeviceIDFromMe(t *testing.T, body string) string {
	t.Helper()
	var me struct {
		AuthKind string  `json:"auth_kind"`
		DeviceID *string `json:"device_id"`
	}
	if err := json.Unmarshal([]byte(body), &me); err != nil {
		t.Fatalf("decode /api/me %s: %v", body, err)
	}
	if me.AuthKind != "plugin" || me.DeviceID == nil || *me.DeviceID == "" {
		t.Fatalf("/api/me = %s, want auth_kind plugin and a non-empty device_id", body)
	}
	return *me.DeviceID
}

type e2eDevice struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	CreatedAtMs  int64  `json:"created_at_ms"`
	LastSeenAtMs *int64 `json:"last_seen_at_ms"`
	RevokedAtMs  *int64 `json:"revoked_at_ms"`
}

type e2eDevicesResponse struct {
	Devices []e2eDevice `json:"devices"`
}

func e2eListDevices(t *testing.T, client *http.Client, baseURL string) (int, e2eDevicesResponse) {
	t.Helper()
	resp, err := client.Get(baseURL + "/api/devices")
	if err != nil {
		t.Fatalf("GET /api/devices: %v", err)
	}
	body := readAndClose(t, resp)
	var decoded e2eDevicesResponse
	if resp.StatusCode == http.StatusOK {
		if err := json.Unmarshal([]byte(body), &decoded); err != nil {
			t.Fatalf("decode GET /api/devices: %v; body=%s", err, body)
		}
	}
	return resp.StatusCode, decoded
}

func e2eDeleteDevice(t *testing.T, client *http.Client, baseURL, id string) *http.Response {
	t.Helper()
	token := e2eCSRFToken(t, client, baseURL)
	req, err := http.NewRequest(http.MethodDelete, baseURL+"/api/devices/"+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-CSRF-Token", token)
	req.Header.Set("Referer", baseURL+"/")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("DELETE /api/devices/%s: %v", id, err)
	}
	return resp
}

// TestWebPluginLogoutEndsItsOwnSessionWithNoCSRF is the bearer half of
// revocation: a real Plugin credential minted through the loopback PKCE
// flow can log itself out with no CSRF token at all, and the same token
// immediately stops authenticating, including after restarting the compiled
// process against the same journal.
func TestWebPluginLogoutEndsItsOwnSessionWithNoCSRF(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	token := issuePluginBearer(t, proc, previewMailA, "")

	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusOK {
		t.Fatalf("GET /api/me before logout = %d: %s", status, body)
	}
	status, body := pluginLogout(t, proc, token)
	if status != http.StatusNoContent {
		t.Fatalf("plugin logout = %d, want 204: %s", status, body)
	}
	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/me after plugin logout = %d, want 401: %s", status, body)
	}
	proc.Stop()
	proc = w.StartWeb(t, nil)
	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/me after restart following plugin logout = %d, want 401: %s", status, body)
	}
}

// TestWebSessionsAndDevicesListMixedKindsAndSupportOwnerScopedRevocation is
// the Browser half: two Accounts, each with a live Browser session and a
// real Plugin bearer credential, on the SAME running process. Each
// Account's own session and device lists show exactly its own entries, a
// foreign or missing id is refused the same 404 from either list, and
// revoking a session (Plugin) or a device (Plugin's Linked device) through
// the real routes takes effect on the credential's very next bearer request.
func TestWebSessionsAndDevicesListMixedKindsAndSupportOwnerScopedRevocation(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)
	tokenA := issuePluginBearer(t, proc, previewMailA, "")
	tokenB := issuePluginBearer(t, proc, previewMailB, "")

	clientA := independentWebClient(t)
	if resp := e2eLoginClient(t, clientA, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login A = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	clientB := independentWebClient(t)
	if resp := e2eLoginClient(t, clientB, proc.BaseURL, previewMailB, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login B = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}

	_, sessionsA, _ := e2eListSessions(t, clientA, proc.BaseURL)
	var pluginSessionA string
	for _, session := range sessionsA.Sessions {
		if session.Kind == "plugin" {
			pluginSessionA = session.ID
		}
	}
	if pluginSessionA == "" {
		t.Fatalf("A's sessions = %+v, want a plugin entry", sessionsA.Sessions)
	}

	statusDevicesA, devicesA := e2eListDevices(t, clientA, proc.BaseURL)
	if statusDevicesA != http.StatusOK || len(devicesA.Devices) != 1 {
		t.Fatalf("A's devices = %d %+v, want exactly one", statusDevicesA, devicesA.Devices)
	}
	_, devicesB := e2eListDevices(t, clientB, proc.BaseURL)
	if len(devicesB.Devices) != 1 {
		t.Fatalf("B's devices = %+v, want exactly one", devicesB.Devices)
	}
	foreignDeviceID := devicesB.Devices[0].ID

	// A foreign device id from A's session is indistinguishable from a
	// missing one.
	var deviceFailures []string
	for _, id := range []string{foreignDeviceID, "missing-device-id"} {
		resp := e2eDeleteDevice(t, clientA, proc.BaseURL, id)
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("delete device %q from A = %d, want 404: %s", id, resp.StatusCode, body)
		}
		deviceFailures = append(deviceFailures, body)
	}
	if deviceFailures[0] != deviceFailures[1] {
		t.Errorf("foreign and missing device responses differ: %q vs %q", deviceFailures[0], deviceFailures[1])
	}
	if status, body := meAsPluginE2E(t, proc, tokenB); status != http.StatusOK {
		t.Errorf("B's bearer after A's failed device deletes = %d: %s", status, body)
	}

	// A revokes its OWN plugin session by id.
	resp := e2eDeleteSession(t, clientA, proc.BaseURL, pluginSessionA)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete A's plugin session = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	readAndClose(t, resp)
	if status, body := meAsPluginE2E(t, proc, tokenA); status != http.StatusUnauthorized {
		t.Fatalf("A's bearer after session delete = %d, want 401: %s", status, body)
	}
	// The Linked device survives a session-only revocation.
	_, devicesAAfter := e2eListDevices(t, clientA, proc.BaseURL)
	if len(devicesAAfter.Devices) != 1 || devicesAAfter.Devices[0].RevokedAtMs != nil {
		t.Errorf("A's devices after session delete = %+v, want the device untouched", devicesAAfter.Devices)
	}

	// B revokes its device outright: the cascade must end its bearer too.
	ownedDeviceResp := e2eDeleteDevice(t, clientB, proc.BaseURL, devicesB.Devices[0].ID)
	if ownedDeviceResp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete B's own device = %d: %s", ownedDeviceResp.StatusCode, readAndClose(t, ownedDeviceResp))
	}
	readAndClose(t, ownedDeviceResp)
	if status, body := meAsPluginE2E(t, proc, tokenB); status != http.StatusUnauthorized {
		t.Fatalf("B's bearer after device revoke = %d, want 401: %s", status, body)
	}
	// The device row itself is retained as a tombstone, not deleted.
	statusAfter, devicesBAfter := e2eListDevices(t, clientB, proc.BaseURL)
	if statusAfter != http.StatusOK || len(devicesBAfter.Devices) != 1 || devicesBAfter.Devices[0].RevokedAtMs == nil {
		t.Fatalf("B's devices after revoke = %d %+v, want the device retained as revoked", statusAfter, devicesBAfter.Devices)
	}
	revokedAt := *devicesBAfter.Devices[0].RevokedAtMs
	proc.Stop()
	proc = w.StartWeb(t, nil)
	if status, body := meAsPluginE2E(t, proc, tokenB); status != http.StatusUnauthorized {
		t.Fatalf("B's bearer after restart following device revoke = %d, want 401: %s", status, body)
	}
	clientBAfterRestart := independentWebClient(t)
	login := e2eLoginClient(t, clientBAfterRestart, proc.BaseURL, previewMailB, loginFixturePassword)
	if login.StatusCode != http.StatusOK {
		t.Fatalf("B login after restart = %d: %s", login.StatusCode, readAndClose(t, login))
	}
	readAndClose(t, login)
	statusAfter, devicesBAfter = e2eListDevices(t, clientBAfterRestart, proc.BaseURL)
	if statusAfter != http.StatusOK || len(devicesBAfter.Devices) != 1 ||
		devicesBAfter.Devices[0].ID != foreignDeviceID || devicesBAfter.Devices[0].RevokedAtMs == nil ||
		*devicesBAfter.Devices[0].RevokedAtMs != revokedAt {
		t.Fatalf("B's devices after restart = %d %+v, want retained tombstone for %s at %d", statusAfter, devicesBAfter.Devices, foreignDeviceID, revokedAt)
	}
}
