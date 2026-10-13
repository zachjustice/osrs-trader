package e2e

// Issue #234 (ADR 0012): several RuneLite processes of one installation share
// one saved connection. The Plugin's own tests run real JVMs against a
// scripted server (runelite-plugin CrossProcessConnectionTest); this test
// pins, against the compiled `flip web`, the server behavior those processes
// rely on: a second and third process join by refreshing the credential on
// disk without a Browser, a new family or a session slot; a peer's rotation
// leaves every earlier access credential usable; and an approval that lost
// the race to a newer connection is ended with its own access credential
// without touching the shared family.

import (
	"net/http"
	"testing"
)

func TestWebPluginClientsShareOneConnection(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	first := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	// Each later process starts from the refresh credential on disk and keeps
	// its own access credential in memory.
	second := mustRefreshPlugin(t, proc, first.RefreshToken)
	third := mustRefreshPlugin(t, proc, second.RefreshToken)
	for name, access := range map[string]string{"first": first.AccessToken, "second": second.AccessToken, "third": third.AccessToken} {
		if status, body := meAsPluginE2E(t, proc, access); status != http.StatusOK {
			t.Errorf("%s process's access after peer rotations = %d, want 200: %s", name, status, body)
		}
	}
	_, me := meAsPluginE2E(t, proc, first.AccessToken)
	device := pluginDeviceIDFromMe(t, me)
	_, me = meAsPluginE2E(t, proc, third.AccessToken)
	if got := pluginDeviceIDFromMe(t, me); got != device {
		t.Errorf("joined process bound device %s, want the shared %s", got, device)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ?`, previewOwnerA); n != 1 {
		t.Errorf("plugin_sessions = %d after two processes joined, want 1", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_devices WHERE user_id = ?`, previewOwnerA); n != 1 {
		t.Errorf("plugin_devices = %d after two processes joined, want 1", n)
	}

	// Another process's Connect was approved after the shared connection was
	// saved. It installs nothing and ends the session it created with that
	// session's own access credential.
	late := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	if status, body := pluginLogout(t, proc, late.AccessToken); status != http.StatusNoContent {
		t.Fatalf("ending the unused session = %d: %s", status, body)
	}
	if status, _ := meAsPluginE2E(t, proc, late.AccessToken); status != http.StatusUnauthorized {
		t.Errorf("unused session's access after ending it = %d, want 401", status)
	}
	status, body := refreshPlugin(t, proc, late.RefreshToken)
	assertInvalidGrant(t, status, body)
	for name, access := range map[string]string{"first": first.AccessToken, "third": third.AccessToken} {
		if status, body := meAsPluginE2E(t, proc, access); status != http.StatusOK {
			t.Errorf("%s process's access after the unused session ended = %d, want 200: %s", name, status, body)
		}
	}
	mustRefreshPlugin(t, proc, third.RefreshToken)
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE user_id = ? AND revoked_at_ms IS NULL`, previewOwnerA); n != 1 {
		t.Errorf("active plugin_sessions = %d, want only the shared one", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions WHERE revoke_reason IS NOT NULL`); n != 0 {
		t.Errorf("sessions revoked for reuse or reauthorization = %d, want 0", n)
	}
}
