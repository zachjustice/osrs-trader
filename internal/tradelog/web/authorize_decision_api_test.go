package web

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
)

func TestBrowserDecisionsRequireVerifiedSession(t *testing.T) {
	s, _ := previewServer(t)
	created := previewCreateAuthorization(t, s, "RuneLite", "")
	const pendingID = auth.UserID("92929292-9292-4929-8929-929292929292")
	seedCredential(t, s.journalPath, pendingID, "decision-pending@example.com", authTestPassword, "pending", false)
	for _, decision := range []string{"approve", "deny"} {
		path := "/api/auth/authorize/" + decision
		anonymous := newAuthClient(t, s)
		if rr := decisionPOST(anonymous, path, created.RequestID); rr.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s = %d", decision, rr.Code)
		}
		pending := loginAs(t, s, "decision-pending@example.com")
		if rr := decisionPOST(pending, path, created.RequestID); rr.Code != http.StatusForbidden {
			t.Fatalf("pending %s = %d", decision, rr.Code)
		}
	}
	if got := pendingAuthorizationRow(t, s, created.RequestID); got.Status != "pending" {
		t.Fatalf("status after refused decisions = %s", got.Status)
	}
}

func TestBrowserApprovalRequiresPOSTAndCSRFAndRedirectsAfterCommit(t *testing.T) {
	s, client := previewServer(t)
	created := previewCreateAuthorization(t, s, "RuneLite laptop", "")
	path := "/api/auth/authorize/approve"
	if rr := client.do(http.MethodGet, path+"?request_id="+url.QueryEscape(created.RequestID), nil, nil); rr.Code == http.StatusSeeOther {
		t.Fatalf("GET approval = %d", rr.Code)
	}
	if rr := client.do(http.MethodPost, path, []byte(`{"request_id":"`+created.RequestID+`"}`), nil); rr.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF = %d", rr.Code)
	}
	rr := decisionPOST(client, path, created.RequestID)
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("approval = %d: %s", rr.Code, rr.Body.String())
	}
	location, err := url.Parse(rr.Header().Get("Location"))
	if err != nil || location.Scheme != "http" || location.Host != "127.0.0.1:49152" || location.Path != "/callback" {
		t.Fatalf("location = %q: %v", rr.Header().Get("Location"), err)
	}
	if values := location.Query(); len(values) != 2 || values.Get("code") == "" || values.Get("state") != "xyz-state-value" {
		t.Fatalf("redirect query = %v", location.RawQuery)
	}
	if rr := decisionPOST(client, path, created.RequestID); rr.Code != http.StatusNotFound {
		t.Fatalf("repeated approval = %d", rr.Code)
	}
}

func TestBrowserDenialUsesNativeFormAndNeverCreatesDevice(t *testing.T) {
	s, client := previewServer(t)
	created := previewCreateAuthorization(t, s, "Untrusted label", "")
	rr := nativeDecision(client, "deny", created.RequestID, reviewOf(t, client, created.RequestID))
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("denial = %d: %s", rr.Code, rr.Body.String())
	}
	u, err := url.Parse(rr.Header().Get("Location"))
	if err != nil || u.Host != "127.0.0.1:49152" || len(u.Query()) != 2 || u.Query().Get("error") != "access_denied" || u.Query().Get("state") != "xyz-state-value" {
		t.Fatalf("denial location = %q: %v", rr.Header().Get("Location"), err)
	}
	if strings.Contains(rr.Header().Get("Location"), "Untrusted") {
		t.Fatal("label leaked")
	}
	if rr := decisionPOST(client, "/api/auth/authorize/approve", created.RequestID); rr.Code != http.StatusNotFound {
		t.Fatalf("approval after denial = %d", rr.Code)
	}
	db := openJournalFile(t, s.journalPath)
	var devices int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_devices WHERE user_id = ?`, string(previewOwner)).Scan(&devices); err != nil || devices != 0 {
		t.Fatalf("devices = %d, %v", devices, err)
	}
}

// TestNativeDecisionsRequireReviewByCurrentSession previews in one Browser
// session, then establishes another in the same browser (same Account, then
// a different Account). The earlier review decides nothing -- approval,
// denial, or a reauthorization that would restore a device -- until the
// current session previews again.
func TestNativeDecisionsRequireReviewByCurrentSession(t *testing.T) {
	s, client := previewServer(t)
	const otherOwner = auth.UserID("93939393-9393-4939-8939-939393939393")
	seedCredential(t, s.journalPath, otherOwner, "review-other@example.com", authTestPassword, "active", true)
	const device = "dddddddd-4444-4444-8444-444444444444"
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms, revoked_at_ms)
		VALUES (?, ?, 'old install', 1, 2)`, device, string(previewOwner)); err != nil {
		t.Fatal(err)
	}
	fresh := previewCreateAuthorization(t, s, "RuneLite", "")
	reauth := previewCreateAuthorization(t, s, "RuneLite", device)
	staleFresh := reviewOf(t, client, fresh.RequestID)
	staleReauth := reviewOf(t, client, reauth.RequestID)

	for _, email := range []string{"preview-owner@example.com", "review-other@example.com"} {
		if rr := client.postCSRF("/api/auth/login", loginBody(email, authTestPassword)); rr.Code != http.StatusOK {
			t.Fatalf("login %s = %d: %s", email, rr.Code, rr.Body.String())
		}
		for _, attempt := range []struct{ decision, requestID, review string }{
			{"approve", fresh.RequestID, staleFresh},
			{"deny", fresh.RequestID, staleFresh},
			{"approve", reauth.RequestID, staleReauth},
			{"approve", fresh.RequestID, staleReauth},
		} {
			rr := nativeDecision(client, attempt.decision, attempt.requestID, attempt.review)
			if rr.Code != http.StatusConflict || rr.Header().Get("Location") != "" ||
				!strings.Contains(rr.Body.String(), `"code":"authorization_review_required"`) {
				t.Fatalf("%s: stale %s = %d, Location %q: %s", email, attempt.decision, rr.Code, rr.Header().Get("Location"), rr.Body.String())
			}
		}
		for _, requestID := range []string{fresh.RequestID, reauth.RequestID} {
			if got := pendingAuthorizationRow(t, s, requestID); got.Status != "pending" {
				t.Fatalf("%s: status after stale decisions = %s", email, got.Status)
			}
		}
		var revoked sql.NullInt64
		if err := db.QueryRow(`SELECT revoked_at_ms FROM plugin_devices WHERE device_id = ?`, device).Scan(&revoked); err != nil || !revoked.Valid {
			t.Fatalf("%s: device changed by a stale review: %v, %v", email, revoked, err)
		}
	}

	rr := nativeDecision(client, "approve", fresh.RequestID, reviewOf(t, client, fresh.RequestID))
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("approval after fresh review = %d: %s", rr.Code, rr.Body.String())
	}
	rr = nativeDecision(client, "deny", reauth.RequestID, reviewOf(t, client, reauth.RequestID))
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("denial after fresh review = %d: %s", rr.Code, rr.Body.String())
	}
}

func TestNativeDecisionsRequireExactlyOneReview(t *testing.T) {
	s, client := previewServer(t)
	created := previewCreateAuthorization(t, s, "RuneLite", "")
	review := reviewOf(t, client, created.RequestID)
	for name, form := range map[string]url.Values{
		"missing":   {"request_id": {created.RequestID}},
		"duplicate": {"request_id": {created.RequestID}, "review": {review, review}},
	} {
		form.Set("gorilla.csrf.Token", client.csrfToken())
		rr := client.do(http.MethodPost, "/api/auth/authorize/approve", []byte(form.Encode()),
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s review = %d: %s", name, rr.Code, rr.Body.String())
		}
	}
	if got := pendingAuthorizationRow(t, s, created.RequestID); got.Status != "pending" {
		t.Fatalf("status = %s", got.Status)
	}
}

func reviewOf(t *testing.T, client *authClient, requestID string) string {
	t.Helper()
	rr := previewAt(client, requestID)
	if rr.Code != http.StatusOK {
		t.Fatalf("preview = %d: %s", rr.Code, rr.Body.String())
	}
	review := decode[authorizePreviewResponse](t, rr.Body.Bytes()).Review
	if review == "" {
		t.Fatal("preview carried no review")
	}
	return review
}

func nativeDecision(client *authClient, decision, requestID, review string) *httptest.ResponseRecorder {
	form := url.Values{"request_id": {requestID}, "review": {review}, "gorilla.csrf.Token": {client.csrfToken()}}
	return client.do(http.MethodPost, "/api/auth/authorize/"+decision, []byte(form.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
}

func decisionPOST(client *authClient, path, requestID string) *httptest.ResponseRecorder {
	token := client.csrfToken()
	return client.do(http.MethodPost, path, []byte(`{"request_id":"`+requestID+`"}`),
		map[string]string{"X-CSRF-Token": token, "Content-Type": "application/json"})
}
