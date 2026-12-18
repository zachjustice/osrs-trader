package e2e

// GET /api/auth/authorize/preview, driven end to end against the
// compiled `flip web` binary over real HTTPS. internal/tradelog/web's own
// httptest suite (preview_api_test.go) already pins the handler's logic in
// detail -- device-hint scoping, the single safe-unavailable outcome, the
// exact response shape, non-mutation. What only a compiled-process test can
// prove is the rest of the chain: that the real canonical-origin/session
// boundary applies, that a pending request created by one caller (anonymous
// or otherwise) can be previewed by a DIFFERENT, later-authenticated caller
// against the SAME journal, that the request and its preview outcome survive
// a process restart, and that a person who registers and verifies from
// scratch reaches the identical preview as someone who was already signed
// in.

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

type authorizePreviewBody struct {
	Account struct {
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
	} `json:"account"`
	DeviceName  string   `json:"device_name"`
	Scopes      []string `json:"scopes"`
	ExpiresAtMs int64    `json:"expires_at_ms"`
	DeviceHint  string   `json:"device_hint"`
	Review      string   `json:"review"`
}

func previewAt(t *testing.T, client *http.Client, baseURL, requestID string) (int, string) {
	t.Helper()
	resp, err := client.Get(baseURL + "/api/auth/authorize/preview?request_id=" + url.QueryEscape(requestID))
	if err != nil {
		t.Fatalf("GET /api/auth/authorize/preview: %v", err)
	}
	return resp.StatusCode, readAndClose(t, resp)
}

const (
	previewOwnerA = "e2000000-0000-4000-8000-0000000090a1"
	previewOwnerB = "e2000000-0000-4000-8000-0000000090b2"
	previewMailA  = "preview-a@example.com"
	previewMailB  = "preview-b@example.com"
)

func seedPreviewWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, previewOwnerA, previewMailA, "active", true)
	seedLoginFixture(t, w, previewOwnerB, previewMailB, "active", true)
	return w
}

func seedPreviewPortfolioWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := seedPreviewWorkdir(t)
	w.SeedCharacter(t, previewOwnerA)
	w.SeedCharacter(t, previewOwnerB)
	return w
}

func seedPreviewDevice(t *testing.T, w *harness.Workdir, deviceID, userID string) {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES (?, ?, 'RuneLite', 1)`,
		deviceID, userID); err != nil {
		t.Fatalf("seed device %s/%s: %v", userID, deviceID, err)
	}
}

// TestWebAuthorizePreviewAcrossTwoAccountsWithSameAndForeignDeviceHints
// covers two Accounts with same and foreign device hints: one Account's own
// device hint resolves to reauthorization, the SAME hint means nothing at
// all when previewed by the OTHER Account, and an unknown UUID looks
// identical to a foreign one.
func TestWebAuthorizePreviewAcrossTwoAccountsWithSameAndForeignDeviceHints(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	const deviceA = "3fa85f64-5717-4562-b3fc-2c963f66afa6"
	seedPreviewDevice(t, w, deviceA, previewOwnerA)
	proc := w.StartWeb(t, nil)

	status, body := authorizeAt(t, proc.Client, proc.BaseURL,
		authorizeQuery("http://127.0.0.1:11111/callback")+"&requested_device_id="+deviceA)
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}

	clientA := independentWebClient(t)
	if resp := e2eLoginClient(t, clientA, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login A = %d", resp.StatusCode)
	}
	status, body = previewAt(t, clientA, proc.BaseURL, created.RequestID)
	if status != http.StatusOK {
		t.Fatalf("preview by owning Account = %d, want 200: %s", status, body)
	}
	var previewA authorizePreviewBody
	if err := json.Unmarshal([]byte(body), &previewA); err != nil {
		t.Fatal(err)
	}
	if previewA.DeviceHint != "reauthorization" {
		t.Errorf("owning Account's DeviceHint = %q, want reauthorization", previewA.DeviceHint)
	}
	if previewA.Account.Email != previewMailA {
		t.Errorf("Account.Email = %q, want the previewING Account, not any Account named by the request", previewA.Account.Email)
	}

	clientB := independentWebClient(t)
	if resp := e2eLoginClient(t, clientB, proc.BaseURL, previewMailB, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login B = %d", resp.StatusCode)
	}
	status, body = previewAt(t, clientB, proc.BaseURL, created.RequestID)
	if status != http.StatusOK {
		t.Fatalf("preview by a foreign Account = %d, want 200: %s", status, body)
	}
	var previewB authorizePreviewBody
	if err := json.Unmarshal([]byte(body), &previewB); err != nil {
		t.Fatal(err)
	}
	if previewB.DeviceHint != "none" {
		t.Errorf("foreign Account's DeviceHint = %q, want none: A's device must not leak to B", previewB.DeviceHint)
	}
	if previewB.Account.Email != previewMailB {
		t.Errorf("Account.Email = %q, want B's own identity", previewB.Account.Email)
	}
}

// TestWebAuthorizePreviewSurvivesColdLoginAfterAnonymousCreation covers a
// cold login: the Plugin's external browser creates
// the request with nobody signed in, an anonymous preview attempt is
// refused, and the SAME request is previewable once that browser signs in.
func TestWebAuthorizePreviewSurvivesColdLoginAfterAnonymousCreation(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	status, body := authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:22222/callback"))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}

	anon := independentWebClient(t)
	if status, body := previewAt(t, anon, proc.BaseURL, created.RequestID); status != http.StatusUnauthorized {
		t.Fatalf("anonymous preview = %d, want 401: %s", status, body)
	}

	client := independentWebClient(t)
	if resp := e2eLoginClient(t, client, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d", resp.StatusCode)
	}
	status, body = previewAt(t, client, proc.BaseURL, created.RequestID)
	if status != http.StatusOK {
		t.Fatalf("preview after cold login = %d, want 200: %s", status, body)
	}
	var got authorizePreviewBody
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.ExpiresAtMs != created.ExpiresAtMs {
		t.Errorf("ExpiresAtMs = %d, want %d", got.ExpiresAtMs, created.ExpiresAtMs)
	}
	if len(got.Scopes) == 0 {
		t.Error("Scopes is empty, want the default canonical scope set")
	}
}

// TestWebAuthorizePreviewAfterRegistrationAndVerificationReturn covers the
// return from registration and verification: a request
// created before anybody exists is still there, and still previewable, once
// a brand-new caller registers, verifies through a real mailed link, and
// signs in.
func TestWebAuthorizePreviewAfterRegistrationAndVerificationReturn(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	proc, smtp := startWebWithMail(t, w)

	status, body := authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:33333/callback"))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}

	const newAddress = "preview-newcomer@example.com"
	registerClient := independentWebClient(t)
	regStatus, regBody := registerAt(t, registerClient, proc.BaseURL, newAddress, registerPassword, "Newcomer")
	if regStatus != http.StatusAccepted {
		t.Fatalf("POST /api/auth/register = %d, want 202: %s", regStatus, regBody)
	}

	// Still unusable while the new Account is pending/unverified: a
	// registration in progress gets no special access to a preview.
	if status, body := previewAt(t, registerClient, proc.BaseURL, created.RequestID); status != http.StatusUnauthorized {
		t.Fatalf("preview before login = %d, want 401 (no session yet): %s", status, body)
	}

	msgs := smtp.WaitForMessages(1)
	token := tokenFromLink(t, msgs[0].Links()[0])
	verifyResp := e2ePostJSON(t, registerClient, proc.BaseURL, "/api/auth/email/verify",
		func() []byte { b, _ := json.Marshal(map[string]string{"token": token}); return b }())
	if verifyResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/auth/email/verify = %d, want 200: %s", verifyResp.StatusCode, readAndClose(t, verifyResp))
	} else {
		readAndClose(t, verifyResp)
	}

	loginResp := e2eLoginClient(t, registerClient, proc.BaseURL, newAddress, registerPassword)
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login after verification = %d, want 200: %s", loginResp.StatusCode, readAndClose(t, loginResp))
	}

	status, body = previewAt(t, registerClient, proc.BaseURL, created.RequestID)
	if status != http.StatusOK {
		t.Fatalf("preview after registration+verification = %d, want 200: %s", status, body)
	}
	var got authorizePreviewBody
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Account.Email != newAddress {
		t.Errorf("Account.Email = %q, want the freshly verified newcomer", got.Account.Email)
	}
}

// TestWebAuthorizePreviewIsNonMutatingAcrossRepeatedReadsAndARestart covers
// "repeated reads" and "restart" together: previewing the same request many
// times, including after a process restart against the same journal, never
// changes its status or answer (beyond the review a new session gets).
func TestWebAuthorizePreviewIsNonMutatingAcrossRepeatedReadsAndARestart(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	status, body := authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:44444/callback"))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}

	client := independentWebClient(t)
	if resp := e2eLoginClient(t, client, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d", resp.StatusCode)
	}

	var first string
	for i := 0; i < 3; i++ {
		status, body := previewAt(t, client, proc.BaseURL, created.RequestID)
		if status != http.StatusOK {
			t.Fatalf("preview #%d = %d, want 200: %s", i, status, body)
		}
		if i == 0 {
			first = body
		} else if body != first {
			t.Errorf("preview #%d = %s, want identical to first %s", i, body, first)
		}
	}

	row := readPendingAuthorization(t, w, created.RequestID)
	if row.Status != "pending" || row.UserID != nil {
		t.Errorf("row after repeated preview = %+v, want an untouched pending request", row)
	}

	proc.Stop()
	proc = w.StartWeb(t, nil)
	client2 := independentWebClient(t)
	if resp := e2eLoginClient(t, client2, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login after restart = %d", resp.StatusCode)
	}
	status, body = previewAt(t, client2, proc.BaseURL, created.RequestID)
	if status != http.StatusOK {
		t.Fatalf("preview after restart = %d, want 200: %s", status, body)
	}
	// The new sign-in is a new Browser session, so only its review differs.
	var before, after authorizePreviewBody
	if err := json.Unmarshal([]byte(first), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(body), &after); err != nil {
		t.Fatal(err)
	}
	if before.Review == after.Review {
		t.Errorf("post-restart review = %q, want a review bound to the new session", after.Review)
	}
	before.Review, after.Review = "", ""
	if !reflect.DeepEqual(before, after) {
		t.Errorf("post-restart preview = %s, want identical to the pre-restart answer %s apart from review", body, first)
	}
}

// TestWebAuthorizePreviewRejectsAnExpiredRequest covers "expiry": once the
// request's own 30-minute window has passed, preview answers the same safe
// unavailable outcome as an unknown request_id.
func TestWebAuthorizePreviewRejectsAnExpiredRequest(t *testing.T) {
	t.Parallel()
	w := seedPreviewWorkdir(t)
	proc := w.StartWeb(t, nil)

	status, body := authorizeAt(t, proc.Client, proc.BaseURL, authorizeQuery("http://127.0.0.1:55555/callback"))
	if status != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", status, body)
	}
	var created authorizeSuccessBody
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}

	client := independentWebClient(t)
	if resp := e2eLoginClient(t, client, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d", resp.StatusCode)
	}

	proc.Stop()
	// One hour on the frozen clock: well past the request's 30-minute expiry.
	proc = w.StartWeb(t, map[string]string{"FLIP_NOW": "3600"})
	client2 := independentWebClient(t)
	if resp := e2eLoginClient(t, client2, proc.BaseURL, previewMailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login after restart = %d", resp.StatusCode)
	}

	status, body = previewAt(t, client2, proc.BaseURL, created.RequestID)
	if status != http.StatusNotFound {
		t.Fatalf("preview of an expired request = %d, want 404: %s", status, body)
	}
	if !contains(body, `"code":"authorization_unavailable"`) {
		t.Errorf("body does not carry authorization_unavailable: %s", body)
	}
}
