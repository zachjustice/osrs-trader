package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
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
	token := client.csrfToken()
	form := url.Values{"request_id": {created.RequestID}, "gorilla.csrf.Token": {token}}
	rr := client.do(http.MethodPost, "/api/auth/authorize/deny", []byte(form.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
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

func decisionPOST(client *authClient, path, requestID string) *httptest.ResponseRecorder {
	token := client.csrfToken()
	return client.do(http.MethodPost, path, []byte(`{"request_id":"`+requestID+`"}`),
		map[string]string{"X-CSRF-Token": token, "Content-Type": "application/json"})
}
