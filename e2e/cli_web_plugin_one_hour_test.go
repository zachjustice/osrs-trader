package e2e

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// The compiled server keeps legacy clients usable while the persistent
// Plugin renews after its one-hour access expires, including across restart.
func TestWebPluginOneHourCapabilityAndLegacyCompatibility(t *testing.T) {
	w := seedPreviewWorkdir(t)
	clock := harness.NewMutableClock(t, w, 0)
	env := map[string]string{"FLIP_NOW": clock.EnvValue()}
	proc := w.StartWeb(t, env)
	legacy := connectPlugin(t, proc, pluginBearerRequest{email: previewMailA})
	modern := connectPlugin(t, proc, pluginBearerRequest{email: previewMailB, clientID: "flip-runelite-persistent"})
	if legacy.ExpiresIn != 12*60*60 || modern.ExpiresIn != 60*60 {
		t.Fatalf("access lifetimes legacy=%d, persistent=%d", legacy.ExpiresIn, modern.ExpiresIn)
	}
	proc.Stop()
	clock.Set(t, 60*60)
	proc = w.StartWeb(t, env)
	if status, _ := meAsPluginE2E(t, proc, modern.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("one-hour access at exact expiry = %d, want 401", status)
	}
	if status, _ := meAsPluginE2E(t, proc, legacy.AccessToken); status != http.StatusOK {
		t.Fatalf("legacy access after one hour = %d, want 200", status)
	}
	requestID := newE2ERefreshRequestID(t)
	form := refreshTokenForm(modern.RefreshToken, requestID)
	form.Set("client_id", "flip-runelite-persistent")
	status, body, _ := exchangeToken(t, independentWebClient(t), proc.BaseURL, form)
	if status != http.StatusOK {
		t.Fatalf("renew persistent family = %d: %s", status, body)
	}
	var renewed tokenSuccessBody
	if err := json.Unmarshal([]byte(body), &renewed); err != nil {
		t.Fatal(err)
	}
	if renewed.ExpiresIn != 60*60 {
		t.Fatalf("renewed lifetime = %d, want one hour", renewed.ExpiresIn)
	}
	if status, body := pluginGet(t, proc, renewed.AccessToken, "/api/flips"); status != http.StatusOK {
		t.Fatalf("personal traffic after renewal = %d: %s", status, body)
	}
	if n := journalCount(t, w, `SELECT count(*) FROM plugin_sessions`); n != 2 {
		t.Fatalf("refresh added a session: count=%d", n)
	}

	// Losing the first rotation's response and retrying its original
	// operation after its access has expired returns only the saved refresh
	// credential. It neither mints a new pair nor extends the family.
	clock.Set(t, 2*60*60)
	status, body, _ = exchangeToken(t, independentWebClient(t), proc.BaseURL, form)
	if status != http.StatusOK {
		t.Fatalf("recover expired access = %d: %s", status, body)
	}
	var recovered map[string]any
	if err := json.Unmarshal([]byte(body), &recovered); err != nil {
		t.Fatal(err)
	}
	if recovered["refresh_token"] != renewed.RefreshToken || recovered["access_token"] != nil || recovered["expires_in"] != nil {
		t.Fatalf("expired recovery advertised access or changed refresh: %v", recovered)
	}
	last := mustRefreshPlugin(t, proc, renewed.RefreshToken)
	if status, body := pluginGet(t, proc, last.AccessToken, "/api/flips"); status != http.StatusOK {
		t.Fatalf("personal traffic after access-less recovery = %d: %s", status, body)
	}
	// A different operation on the consumed predecessor revokes every
	// access credential in that family, including the most recent one.
	status, _, _ = exchangeToken(t, independentWebClient(t), proc.BaseURL,
		refreshTokenForm(modern.RefreshToken, newE2ERefreshRequestID(t)))
	if status != http.StatusBadRequest {
		t.Fatalf("mismatched reuse = %d, want 400", status)
	}
	if status, _ := meAsPluginE2E(t, proc, last.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("access after family revocation = %d, want 401", status)
	}
}
