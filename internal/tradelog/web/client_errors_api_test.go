package web

// client_errors_api_test.go covers POST /api/client-errors through
// SecureHandler: what reaches the relay is the decoded Report alone, every
// credential and sensitive value a browser could attach is refused or left
// behind, and the answer never depends on the provider.
// internal/errorreport pins the grammar and the outgoing event;
// e2e/cli_web_client_errors_test.go drives a compiled process to a fake
// provider.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/errorreport"
)

type recordedReports struct {
	mu      sync.Mutex
	reports []errorreport.Report
}

func (r *recordedReports) Submit(report errorreport.Report) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reports = append(r.reports, report)
	return true
}

func clientErrorServer(t *testing.T) (*Server, *recordedReports) {
	t.Helper()
	s := secureTestServer(t)
	reports := &recordedReports{}
	s.errorReports = reports
	return s, reports
}

const clientErrorBody = `{"kind":"unhandled-rejection","route":"/authorize","type":"ApiError",` +
	`"frames":[{"file":"index-Bx1a.js","line":1,"column":2048}]}`

func postClientError(s *Server, body string, headers map[string]string) *httptest.ResponseRecorder {
	return postClientErrorTo(s, "/api/client-errors", body, headers)
}

func postClientErrorTo(s *Server, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := secureRequest(http.MethodPost, target)
	req.Body = io.NopCloser(strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	return rr
}

func TestClientErrorRelaysOnlyTheDecodedReport(t *testing.T) {
	s, reports := clientErrorServer(t)
	const canary = "canary-282-sensitive"
	rr := postClientError(s, clientErrorBody, map[string]string{
		"Referer":         "https://example.com/authorize?request_id=" + canary,
		"User-Agent":      "Mozilla/5.0 " + canary,
		"X-CSRF-Token":    canary,
		"Origin":          "https://example.com",
		"X-Forwarded-For": "203.0.113.9",
	})
	if rr.Code != http.StatusAccepted || rr.Body.Len() != 0 {
		t.Fatalf("POST /api/client-errors = %d %q, want an empty 202", rr.Code, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" || len(rr.Result().Cookies()) != 0 {
		t.Errorf("response headers = %v", rr.Header())
	}
	if len(reports.reports) != 1 {
		t.Fatalf("relayed %d reports, want 1", len(reports.reports))
	}
	got := reports.reports[0]
	want := errorreport.Report{Kind: errorreport.KindUnhandledRejection, Route: "/authorize", Type: "ApiError",
		Frames: []errorreport.Frame{{File: "index-Bx1a.js", Line: 1, Column: 2048}}}
	encoded, _ := json.Marshal(got)
	wantEncoded, _ := json.Marshal(want)
	if string(encoded) != string(wantEncoded) {
		t.Errorf("relayed %s, want %s", encoded, wantEncoded)
	}
	if strings.Contains(string(encoded), canary) || strings.Contains(string(encoded), "203.0.113.9") {
		t.Errorf("relayed report carries request data: %s", encoded)
	}
}

func TestClientErrorRefusesCredentialsAndUnlistedValues(t *testing.T) {
	const canary = "canary-282-sensitive"
	for name, tc := range map[string]struct {
		body    string
		headers map[string]string
		status  int
	}{
		"session cookie": {clientErrorBody, map[string]string{"Cookie": "session=" + canary}, http.StatusBadRequest},
		"bearer":         {clientErrorBody, map[string]string{"Authorization": "Bearer " + canary}, http.StatusBadRequest},
		"message":        {`{"kind":"render","route":"/login","type":"Error","frames":[],"message":"` + canary + `"}`, nil, http.StatusUnprocessableEntity},
		"breadcrumbs":    {`{"kind":"render","route":"/login","type":"Error","frames":[],"breadcrumbs":["` + canary + `"]}`, nil, http.StatusUnprocessableEntity},
		"storage":        {`{"kind":"render","route":"/login","type":"Error","frames":[],"storage":{"flip.authorizationRequests":"` + canary + `"}}`, nil, http.StatusUnprocessableEntity},
		"route query":    {`{"kind":"render","route":"/history?item=` + canary + `","type":"Error","frames":[]}`, nil, http.StatusUnprocessableEntity},
		"route path":     {`{"kind":"render","route":"/` + canary + `","type":"Error","frames":[]}`, nil, http.StatusUnprocessableEntity},
		"text body":      {clientErrorBody, map[string]string{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		"oversized":      {`{"kind":"render","route":"/login","type":"Error","frames":[],"pad":"` + strings.Repeat("x", errorreport.MaxBodyBytes) + `"}`, nil, http.StatusRequestEntityTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			s, reports := clientErrorServer(t)
			rr := postClientError(s, tc.body, tc.headers)
			if rr.Code != tc.status {
				t.Errorf("status = %d, want %d: %s", rr.Code, tc.status, rr.Body.String())
			}
			if strings.Contains(rr.Body.String(), canary) {
				t.Errorf("refusal repeats the canary: %s", rr.Body.String())
			}
			if len(reports.reports) != 0 {
				t.Errorf("relayed %v", reports.reports)
			}
		})
	}

	s, reports := clientErrorServer(t)
	if rr := postClientErrorTo(s, "/api/client-errors?token="+canary, clientErrorBody, nil); rr.Code != http.StatusUnprocessableEntity || len(reports.reports) != 0 {
		t.Errorf("query = %d with %d relayed, want 422 and none", rr.Code, len(reports.reports))
	}
}

func TestClientErrorRoutesAreTheRegisteredPages(t *testing.T) {
	s, reports := clientErrorServer(t)
	routes := []string{unmatchedRoute}
	for pattern := range s.policies {
		path, ok := strings.CutPrefix(pattern, "GET ")
		if !ok || strings.HasPrefix(path, "/api/") || strings.HasPrefix(path, "/assets/") ||
			strings.HasPrefix(path, "/swagger/") || path == "/favicon.svg" || path == healthPath {
			continue
		}
		if path == "/{$}" {
			path = "/"
		}
		routes = append(routes, path)
	}
	for _, route := range routes {
		s.limits = newLimiters(nil)
		body := `{"kind":"render","route":"` + route + `","type":"Error","frames":[]}`
		if rr := postClientError(s, body, nil); rr.Code != http.StatusAccepted {
			t.Errorf("route %q = %d, want 202", route, rr.Code)
		}
	}
	if len(reports.reports) != len(routes) {
		t.Errorf("relayed %d of %d page routes", len(reports.reports), len(routes))
	}
	for _, route := range []string{"/swagger/", "/api/me", "/assets/shell.js", healthPath, "/login/", ""} {
		s.limits = newLimiters(nil)
		body := `{"kind":"render","route":"` + route + `","type":"Error","frames":[]}`
		if rr := postClientError(s, body, nil); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("route %q = %d, want 422", route, rr.Code)
		}
	}
}

func TestClientErrorWithoutReportingValidatesAndDiscards(t *testing.T) {
	s := secureTestServer(t)
	if rr := postClientError(s, clientErrorBody, nil); rr.Code != http.StatusAccepted {
		t.Errorf("valid report = %d, want 202", rr.Code)
	}
	if rr := postClientError(s, `{"kind":"render"}`, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("invalid report = %d, want 422", rr.Code)
	}
}

func TestClientErrorHasItsOwnAddressBudget(t *testing.T) {
	s, reports := clientErrorServer(t)
	for i := range clientErrorLimiterConfig.Burst {
		if rr := postClientError(s, clientErrorBody, nil); rr.Code != http.StatusAccepted {
			t.Fatalf("report %d = %d, want 202", i+1, rr.Code)
		}
	}
	rr := postClientError(s, clientErrorBody, nil)
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Errorf("report past the burst = %d Retry-After %q, want 429 with Retry-After", rr.Code, rr.Header().Get("Retry-After"))
	}
	if len(reports.reports) != clientErrorLimiterConfig.Burst {
		t.Errorf("relayed %d, want %d", len(reports.reports), clientErrorLimiterConfig.Burst)
	}
}

func TestAssetRouteDoesNotServeSourceMaps(t *testing.T) {
	s := securePageTestServer(t)
	if err := os.WriteFile(filepath.Join(s.webDist, "assets", "shell.js.map"), []byte(`{"sources":["src/main.tsx"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/assets/shell.js.map", "/assets/shell.js.MAP", "/assets/shell.js.Map"} {
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, path))
		if rr.Code != http.StatusNotFound || strings.Contains(rr.Body.String(), "src/main.tsx") {
			t.Errorf("GET %s = %d %q, want 404", path, rr.Code, rr.Body.String())
		}
	}
}
