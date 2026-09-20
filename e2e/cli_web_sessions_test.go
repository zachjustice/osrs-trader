package e2e

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

type e2eSession struct {
	ID           string  `json:"id"`
	Kind         string  `json:"kind"`
	DeviceID     *string `json:"device_id"`
	Label        string  `json:"label"`
	CreatedAtMs  int64   `json:"created_at_ms"`
	LastSeenAtMs *int64  `json:"last_seen_at_ms"`
	ExpiresAtMs  int64   `json:"expires_at_ms"`
	Current      bool    `json:"current"`
}

type e2eSessionsResponse struct {
	Sessions []e2eSession `json:"sessions"`
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func independentWebClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
		Jar:       jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func e2eLoginClient(t *testing.T, client *http.Client, baseURL, email, password string) *http.Response {
	t.Helper()
	token := e2eCSRFToken(t, client, baseURL)
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/auth/login", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	req.Header.Set("Referer", baseURL+"/login")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /api/auth/login: %v", err)
	}
	return resp
}

func e2eCSRFToken(t *testing.T, client *http.Client, baseURL string) string {
	t.Helper()
	resp, err := client.Get(baseURL + "/api/auth/csrf")
	if err != nil {
		t.Fatalf("GET /api/auth/csrf: %v", err)
	}
	defer resp.Body.Close()
	var body struct {
		Token string `json:"csrf_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body.Token
}

func e2eDeleteSession(t *testing.T, client *http.Client, baseURL, id string) *http.Response {
	t.Helper()
	token := e2eCSRFToken(t, client, baseURL)
	req, err := http.NewRequest(http.MethodDelete, baseURL+"/api/sessions/"+id, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-CSRF-Token", token)
	req.Header.Set("Referer", baseURL+"/")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("DELETE /api/sessions/%s: %v", id, err)
	}
	return resp
}

func e2eListSessions(t *testing.T, client *http.Client, baseURL string) (*http.Response, e2eSessionsResponse, map[string]any) {
	t.Helper()
	resp, err := client.Get(baseURL + "/api/sessions")
	if err != nil {
		t.Fatalf("GET /api/sessions: %v", err)
	}
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		resp.Body.Close()
		t.Fatalf("decode GET /api/sessions: %v", err)
	}
	resp.Body.Close()
	b, _ := json.Marshal(raw)
	var decoded e2eSessionsResponse
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	return resp, decoded, raw
}

func TestWebSessionAPIListsAndRevokesOnlyThePendingCallerSessions(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "e1000000-0000-4000-8000-000000000001", "sessions-pending@example.com", "pending", false)
	seedLoginFixture(t, w, "e1000000-0000-4000-8000-000000000002", "sessions-foreign@example.com", "active", true)
	proc := w.StartWeb(t, nil)
	other := independentWebClient(t)
	foreign := independentWebClient(t)

	for _, fixture := range []struct {
		client *http.Client
		email  string
	}{
		{proc.Client, "sessions-pending@example.com"},
		{other, "sessions-pending@example.com"},
		{foreign, "sessions-foreign@example.com"},
	} {
		resp := e2eLoginClient(t, fixture.client, proc.BaseURL, fixture.email, loginFixturePassword)
		body := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", fixture.email, resp.StatusCode, body)
		}
	}

	resp, listed, raw := e2eListSessions(t, proc.Client, proc.BaseURL)
	if resp.StatusCode != http.StatusOK || len(listed.Sessions) != 2 || len(raw) != 1 {
		t.Fatalf("pending GET /api/sessions = %d %+v raw=%#v", resp.StatusCode, listed, raw)
	}
	rawSessions, ok := raw["sessions"].([]any)
	if !ok || len(rawSessions) != 2 {
		t.Fatalf("raw sessions = %#v", raw["sessions"])
	}
	for _, value := range rawSessions {
		session, ok := value.(map[string]any)
		if !ok || len(session) != 8 {
			t.Fatalf("raw session shape = %#v, want exactly 8 fields", value)
		}
		for _, key := range []string{"id", "kind", "device_id", "label", "created_at_ms", "last_seen_at_ms", "expires_at_ms", "current"} {
			if _, ok := session[key]; !ok {
				t.Errorf("raw session is missing %s: %#v", key, session)
			}
		}
	}
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Vary") != "Cookie, Authorization" {
		t.Errorf("cache headers = %q / %q", resp.Header.Get("Cache-Control"), resp.Header.Get("Vary"))
	}
	currentCount := 0
	otherID := ""
	for _, session := range listed.Sessions {
		if session.ID == "" || session.Kind != "browser" || session.DeviceID != nil || session.Label != "Browser" || session.LastSeenAtMs == nil {
			t.Errorf("unsafe/incomplete session response: %+v", session)
		}
		if session.Current {
			currentCount++
		} else {
			otherID = session.ID
		}
	}
	if currentCount != 1 || otherID == "" {
		t.Fatalf("current markers = %+v", listed.Sessions)
	}

	deleteResp := e2eDeleteSession(t, proc.Client, proc.BaseURL, otherID)
	if body := readAndClose(t, deleteResp); deleteResp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete same-owner session = %d: %s", deleteResp.StatusCode, body)
	}
	if me, err := other.Get(proc.BaseURL + "/api/me"); err != nil {
		t.Fatal(err)
	} else if body := readAndClose(t, me); me.StatusCode != http.StatusUnauthorized {
		t.Errorf("revoked cookie = %d, want 401: %s", me.StatusCode, body)
	}

	_, foreignList, _ := e2eListSessions(t, foreign, proc.BaseURL)
	if len(foreignList.Sessions) != 1 {
		t.Fatalf("foreign list = %+v", foreignList)
	}
	var errorsSeen []string
	for _, id := range []string{foreignList.Sessions[0].ID, "missing-session-id"} {
		failure := e2eDeleteSession(t, proc.Client, proc.BaseURL, id)
		body := readAndClose(t, failure)
		if failure.StatusCode != http.StatusNotFound {
			t.Errorf("delete %q = %d, want 404: %s", id, failure.StatusCode, body)
		}
		errorsSeen = append(errorsSeen, body)
	}
	if errorsSeen[0] != errorsSeen[1] {
		t.Errorf("foreign/missing errors differ: %q vs %q", errorsSeen[0], errorsSeen[1])
	}
}

func TestWebSessionAPIRevocationAndExpiryPersistAcrossRestart(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "e1000000-0000-4000-8000-000000000003", "sessions-restart@example.com", "active", true)
	proc := w.StartWeb(t, nil)
	valid := proc.Client
	revoked := independentWebClient(t)
	expired := independentWebClient(t)
	for _, client := range []*http.Client{valid, revoked, expired} {
		resp := e2eLoginClient(t, client, proc.BaseURL, "sessions-restart@example.com", loginFixturePassword)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login = %d: %s", resp.StatusCode, body)
		}
	}

	_, revokedView, _ := e2eListSessions(t, revoked, proc.BaseURL)
	var revokedID string
	for _, session := range revokedView.Sessions {
		if session.Current {
			revokedID = session.ID
		}
	}
	if revokedID == "" {
		t.Fatal("revoked client has no current session")
	}
	resp := e2eDeleteSession(t, valid, proc.BaseURL, revokedID)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("revoke = %d: %s", resp.StatusCode, body)
	}

	// Identify the remaining non-current row and expire it while the server is
	// stopped; the third client keeps the corresponding cookie in its jar.
	_, expiryView, _ := e2eListSessions(t, expired, proc.BaseURL)
	var expiryID string
	for _, session := range expiryView.Sessions {
		if session.Current {
			expiryID = session.ID
		}
	}
	if expiryID == "" {
		t.Fatal("expiry client has no current session")
	}
	proc.Stop()
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE browser_sessions SET expires_at_ms = 0 WHERE session_id = ?`, expiryID); err != nil {
		t.Fatal(err)
	}
	db.Close()

	restarted := w.StartWeb(t, nil)
	for name, fixture := range map[string]struct {
		client *http.Client
		want   int
	}{
		"valid":   {valid, http.StatusOK},
		"revoked": {revoked, http.StatusUnauthorized},
		"expired": {expired, http.StatusUnauthorized},
	} {
		response, err := fixture.client.Get(restarted.BaseURL + "/api/me")
		if err != nil {
			t.Fatalf("%s GET /api/me: %v", name, err)
		}
		body := readAndClose(t, response)
		if response.StatusCode != fixture.want {
			t.Errorf("%s after restart = %d, want %d: %s", name, response.StatusCode, fixture.want, body)
		}
	}
}

func TestWebDeletingCurrentSessionExpiresCookieImmediately(t *testing.T) {
	w := harness.NewWorkdir(t)
	seedLoginFixture(t, w, "e1000000-0000-4000-8000-000000000004", "sessions-current@example.com", "active", true)
	proc := w.StartWeb(t, nil)
	login := e2eLoginClient(t, proc.Client, proc.BaseURL, "sessions-current@example.com", loginFixturePassword)
	readAndClose(t, login)
	var oldCookie *http.Cookie
	for _, cookie := range proc.Client.Jar.Cookies(mustParseURL(t, proc.BaseURL)) {
		if cookie.Name == "__Host-flip_session" {
			copy := *cookie
			oldCookie = &copy
		}
	}
	if oldCookie == nil {
		t.Fatal("no Browser cookie after login")
	}
	_, list, _ := e2eListSessions(t, proc.Client, proc.BaseURL)
	response := e2eDeleteSession(t, proc.Client, proc.BaseURL, list.Sessions[0].ID)
	if body := readAndClose(t, response); response.StatusCode != http.StatusNoContent {
		t.Fatalf("delete current = %d: %s", response.StatusCode, body)
	}
	var expired bool
	for _, cookie := range response.Cookies() {
		if cookie.Name == "__Host-flip_session" && (cookie.MaxAge < 0 || cookie.Expires.Before(time.Now())) {
			expired = true
		}
	}
	if !expired {
		t.Fatalf("current deletion did not expire cookie: %v", response.Header["Set-Cookie"])
	}
	me, err := proc.Client.Get(proc.BaseURL + "/api/me")
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, me); me.StatusCode != http.StatusUnauthorized {
		t.Errorf("request after current deletion = %d, want 401: %s", me.StatusCode, body)
	}
	request, err := http.NewRequest(http.MethodGet, proc.BaseURL+"/api/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(oldCookie)
	request.Header.Set("Referer", proc.BaseURL+"/")
	responseWithOldCookie, err := independentWebClient(t).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, responseWithOldCookie); responseWithOldCookie.StatusCode != http.StatusUnauthorized {
		t.Errorf("copied revoked cookie = %d, want immediate 401: %s", responseWithOldCookie.StatusCode, body)
	}
}

func TestWebConcurrentLoginsCannotExceedSessionCapacity(t *testing.T) {
	w := harness.NewWorkdir(t)
	userID := "e1000000-0000-4000-8000-000000000005"
	seedLoginFixture(t, w, userID, "sessions-concurrent@example.com", "active", true)
	seedSessionCapacity(t, w, userID, maxActiveSessionsPerAccount-1)
	proc := w.StartWeb(t, nil)
	clients := []*http.Client{proc.Client, independentWebClient(t)}

	var wg sync.WaitGroup
	statuses := make([]int, len(clients))
	start := make(chan struct{})
	for i, client := range clients {
		wg.Add(1)
		go func(i int, client *http.Client) {
			defer wg.Done()
			<-start
			resp := e2eLoginClient(t, client, proc.BaseURL, "sessions-concurrent@example.com", loginFixturePassword)
			statuses[i] = resp.StatusCode
			readAndClose(t, resp)
		}(i, client)
	}
	close(start)
	wg.Wait()
	if !((statuses[0] == http.StatusOK && statuses[1] == http.StatusForbidden) ||
		(statuses[1] == http.StatusOK && statuses[0] == http.StatusForbidden)) {
		t.Fatalf("concurrent statuses = %v, want exactly one 200 and one 403", statuses)
	}
}
