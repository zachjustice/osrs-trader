package e2e

import (
	"net/http"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// The compiled server accepts the Plugin's in-place pre-expiry rotation and
// another after a long sleep, while each replaced bearer loses authority and
// the verified Linked device and one session family stay the same.
func TestWebPluginRenewsBeforeExpiryAndAfterSleepWithoutBrowser(t *testing.T) {
	t.Parallel()
	w := seedPreviewPortfolioWorkdir(t)
	clock := harness.NewMutableClock(t, w, 0)
	proc := w.StartWeb(t, map[string]string{"FLIP_NOW": clock.EnvValue()})
	connected := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	status, me := meAsPluginE2E(t, proc, connected.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("initial /api/me = %d: %s", status, me)
	}
	device := pluginDeviceIDFromMe(t, me)

	clock.Set(t, 60*60-60) // the Plugin's one-minute renewal window
	beforeExpiry := mustRefreshPlugin(t, proc, connected.RefreshToken)
	status, me = meAsPluginE2E(t, proc, beforeExpiry.AccessToken)
	if status != http.StatusOK || pluginDeviceIDFromMe(t, me) != device {
		t.Fatalf("pre-expiry /api/me = %d: %s", status, me)
	}
	if status, body := pluginGet(t, proc, beforeExpiry.AccessToken, "/api/flips"); status != http.StatusOK {
		t.Fatalf("personal read after pre-expiry rotation = %d: %s", status, body)
	}

	clock.Set(t, 25*60*60) // scheduled work did not run while the computer slept
	if status, _ := meAsPluginE2E(t, proc, beforeExpiry.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("bearer held through sleep = %d, want 401", status)
	}
	afterSleep := mustRefreshPlugin(t, proc, beforeExpiry.RefreshToken)
	status, me = meAsPluginE2E(t, proc, afterSleep.AccessToken)
	if status != http.StatusOK || pluginDeviceIDFromMe(t, me) != device {
		t.Fatalf("after-sleep /api/me = %d: %s", status, me)
	}
	if status, body := pluginGet(t, proc, afterSleep.AccessToken, "/api/flips"); status != http.StatusOK {
		t.Fatalf("personal read after sleep = %d: %s", status, body)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions`); n != 1 {
		t.Errorf("Plugin sessions = %d, want one family", n)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM security_events WHERE event_type = 'plugin.token_refresh' AND outcome = 'rotated'`); n != 2 {
		t.Errorf("rotations = %d, want two", n)
	}
}
