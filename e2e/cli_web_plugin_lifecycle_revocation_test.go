package e2e

// Issue #96: every Account lifecycle change that closes Browser access must
// close Plugin access too, in the same transaction. The registry itself
// (internal/journal/revocation.go) and its atomicity are pinned at the unit
// level (internal/journal/plugin_credentials_test.go's
// TestEveryRevokingTransitionEndsALivePluginSession and
// TestAForcedPluginRevokerFailureRollsBackTheWholeChange). What only a
// compiled-process test can prove is the whole chain: a real Plugin bearer
// minted through the actual loopback PKCE flow, against a real running `flip
// web`, stops authenticating the instant one of the three lifecycle changes
// that exist today -- password reset, password change, confirmed email
// change -- commits, and stays stopped across a restart. The mail-free
// transition additionally proves the recovery half: the installation
// identity outlives the revocation, so a new explicit Browser authorization
// against that same Linked device mints a working credential again.

import (
	"net/http"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	pluginLifecycleUser  = "e2000000-0000-4000-8000-0000000096a1"
	pluginLifecycleMail  = "plugin-lifecycle@example.com"
	pluginLifecycleOther = "plugin-lifecycle-fresh@example.com"
)

// TestWebPasswordChangeEndsALivePluginBearer covers the transition needing
// no mail at all: PUT /api/me/password. It also pins the recovery half of
// issue #96's acceptance criterion -- "access requires a new explicit
// Browser authorization" -- which is testable today: the Linked device row
// deliberately survives a lifecycle revocation (issue #95's durable
// installation identity), so a fresh authorize -> approve -> token chain
// must mint a WORKING bearer while the revoked one stays dead. Without that
// assertion, a lifecycle revoker that over-reached and cascaded into
// plugin_devices would turn a revocation into a permanent installation
// lockout with a green suite.
func TestWebPasswordChangeEndsALivePluginBearer(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, pluginLifecycleUser, pluginLifecycleMail, "active", true)
	proc := w.StartWeb(t, nil)

	token := issuePluginBearer(t, proc, pluginLifecycleMail, "")
	status, body := meAsPluginE2E(t, proc, token)
	if status != http.StatusOK {
		t.Fatalf("GET /api/me before password change = %d: %s", status, body)
	}
	device := pluginDeviceIDFromMe(t, body)

	caller := independentWebClient(t)
	if resp := e2eLoginClient(t, caller, proc.BaseURL, pluginLifecycleMail, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	const replacement = "a plugin-lifecycle replacement password"
	resp := e2ePutJSON(t, caller, proc.BaseURL, "/api/me/password", passwordChangeBody(loginFixturePassword, replacement))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("password change = %d, want 204: %s", resp.StatusCode, body)
	}

	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/me (bearer) after password change = %d, want 401: %s", status, body)
	}
	proc.Stop()
	proc = w.StartWeb(t, nil)
	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/me (bearer) after restart following password change = %d, want 401: %s", status, body)
	}

	// A new explicit Browser authorization, under the replacement password
	// and naming the SAME installation, restores Plugin access without
	// reviving the revoked credential. The hint is what gives this teeth: a
	// revoker that had cascaded into plugin_devices would leave the hint
	// unresolvable and Approve would answer ErrInvalidDeviceHint, whereas an
	// unhinted re-authorization would simply link a new device and pass.
	fresh := issuePluginBearerAs(t, proc, pluginBearerRequest{
		email: pluginLifecycleMail, password: replacement, deviceID: device,
	})
	status, body = meAsPluginE2E(t, proc, fresh)
	if status != http.StatusOK {
		t.Fatalf("GET /api/me (re-authorized bearer) = %d, want 200: a revocation locked the installation out: %s", status, body)
	}
	if got := pluginDeviceIDFromMe(t, body); got != device {
		t.Errorf("re-authorized device_id = %s, want the surviving %s", got, device)
	}
	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/me (revoked bearer) after re-authorization = %d, want 401: %s", status, body)
	}
}

// TestWebPasswordResetEndsALivePluginBearer covers the mail-proven reset.
func TestWebPasswordResetEndsALivePluginBearer(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, pluginLifecycleUser, pluginLifecycleMail, "active", true)
	proc, smtp := startWebWithMail(t, w)

	token := issuePluginBearer(t, proc, pluginLifecycleMail, "")
	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusOK {
		t.Fatalf("GET /api/me before password reset = %d: %s", status, body)
	}

	public := independentWebClient(t)
	resp := e2ePostJSON(t, public, proc.BaseURL, "/api/auth/password/reset-request", resetRequestBody(pluginLifecycleMail))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/auth/password/reset-request = %d, want 202: %s", resp.StatusCode, body)
	}
	msgs := smtp.WaitForMessages(1)
	links := msgs[0].Links()
	if len(links) != 1 {
		t.Fatalf("message carries %d links, want 1: %s", len(links), msgs[0].Data)
	}
	resetToken := tokenFromLink(t, links[0])

	redeemResp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/password/reset",
		resetBody(resetToken, "a plugin-lifecycle reset replacement"))
	if body := readAndClose(t, redeemResp); redeemResp.StatusCode != http.StatusNoContent {
		t.Fatalf("reset = %d, want 204: %s", redeemResp.StatusCode, body)
	}

	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/me (bearer) after password reset = %d, want 401: %s", status, body)
	}
	proc.Stop()
	proc = w.StartWeb(t, smtp.MailEnv(mailOrigin))
	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/me (bearer) after restart following password reset = %d, want 401: %s", status, body)
	}
}

// TestWebConfirmedEmailChangeEndsALivePluginBearer covers the mail-proven
// email change: the identity itself moves, and the Plugin bearer minted
// under the old identity must not survive it.
func TestWebConfirmedEmailChangeEndsALivePluginBearer(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, pluginLifecycleUser, pluginLifecycleMail, "active", true)
	proc, smtp := startWebWithMail(t, w)

	token := issuePluginBearer(t, proc, pluginLifecycleMail, "")
	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusOK {
		t.Fatalf("GET /api/me before email change = %d: %s", status, body)
	}

	caller := independentWebClient(t)
	if resp := e2eLoginClient(t, caller, proc.BaseURL, pluginLifecycleMail, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	resp := e2ePostJSON(t, caller, proc.BaseURL, "/api/me/email",
		emailChangeRequestBody(pluginLifecycleOther, loginFixturePassword))
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /api/me/email = %d, want 202: %s", resp.StatusCode, body)
	}
	msgs := smtp.WaitForMessages(1)
	links := msgs[0].Links()
	if len(links) != 1 {
		t.Fatalf("message carries %d links, want 1: %s", len(links), msgs[0].Data)
	}
	confirmToken := tokenFromLink(t, links[0])

	confirmResp := e2ePostJSON(t, independentWebClient(t), proc.BaseURL, "/api/auth/email/change-confirm",
		emailChangeConfirmBody(confirmToken))
	if body := readAndClose(t, confirmResp); confirmResp.StatusCode != http.StatusNoContent {
		t.Fatalf("confirm = %d, want 204: %s", confirmResp.StatusCode, body)
	}

	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/me (bearer) after confirmed email change = %d, want 401: %s", status, body)
	}
	proc.Stop()
	proc = w.StartWeb(t, smtp.MailEnv(mailOrigin))
	if status, body := meAsPluginE2E(t, proc, token); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/me (bearer) after restart following confirmed email change = %d, want 401: %s", status, body)
	}
}
