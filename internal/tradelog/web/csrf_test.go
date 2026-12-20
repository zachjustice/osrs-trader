package web

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCSRFTokenEndpoint pins GET /api/auth/csrf's exact documented
// contract: a 200 with a nonempty csrf_token, and a Set-Cookie for the
// separately named, secure/HttpOnly/SameSite=Lax CSRF cookie -- never a
// browser session.
func TestCSRFTokenEndpoint(t *testing.T) {
	s := secureTestServer(t)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/auth/csrf"))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
	}

	body := decode[csrfTokenResponse](t, rr.Body.Bytes())
	if body.CSRFToken == "" {
		t.Error("csrf_token is empty")
	}

	var cookie *http.Cookie
	for _, c := range rr.Result().Cookies() {
		if c.Name == csrfCookieName {
			cookie = c
			break
		}
	}
	if cookie == nil {
		t.Fatalf("no %s cookie set; headers: %v", csrfCookieName, rr.Header())
	}
	if !cookie.Secure {
		t.Error("csrf cookie is not Secure")
	}
	if !cookie.HttpOnly {
		t.Error("csrf cookie is not HttpOnly")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("csrf cookie SameSite = %v, want Lax", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Errorf("csrf cookie Path = %q, want \"/\"", cookie.Path)
	}
	if cookie.Domain != "" {
		t.Errorf("csrf cookie Domain = %q, want empty (required for a __Host- cookie)", cookie.Domain)
	}
	if !strings.HasPrefix(cookie.Name, "__Host-") {
		t.Errorf("csrf cookie name = %q, want a __Host- prefix", cookie.Name)
	}

	for _, c := range rr.Result().Cookies() {
		if c.Name == browserSessionCookieName {
			t.Errorf("GET /api/auth/csrf set the browser session cookie; it must only establish pre-authentication CSRF state")
		}
	}
}

func TestCSRFTokenEndpointRejectsQuery(t *testing.T) {
	s := secureTestServer(t)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/auth/csrf?foo=bar"))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("status = %d, want 422 for an unexpected query parameter", rr.Code)
	}
}

func TestCSRFTokenEndpointRejectsBody(t *testing.T) {
	s := secureTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/auth/csrf", newBodyReader([]byte(`{"x":1}`)))
	req.Host = "example.com"
	req.TLS = &tls.ConnectionState{}
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("status = %d, want 422 for an unexpected request body", rr.Code)
	}
}

func TestCSRFTokenEndpointReachableThroughRawHandlerToo(t *testing.T) {
	s := newTestServer(t, nil, nil)
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/auth/csrf", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

func TestCSRFMutationChecksOriginAndSignedCookie(t *testing.T) {
	s := secureTestServer(t)
	client := newAuthClient(t, s)
	first := client.csrfToken()
	second := client.csrfToken()
	if first == second {
		t.Fatal("responses reused a CSRF mask")
	}
	cookie := client.cookies[csrfCookieName].Value
	other := newAuthClient(t, s).csrfToken()
	handler := s.csrf(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		name, origin, referer, site, token, cookie string
		want                                       int
	}{
		{"earlier tab", "https://example.com", "", "same-origin", first, cookie, 204},
		{"referer fallback", "", "https://example.com/authorize", "", second, cookie, 204},
		{"same host plaintext", "http://example.com", "https://example.com/", "", first, cookie, 403},
		{"plaintext referer", "", "http://example.com/", "", first, cookie, 403},
		{"opaque origin", "null", "https://example.com/", "same-origin", first, cookie, 403},
		{"missing origin and referer", "", "", "", first, cookie, 403},
		{"cross-site fetch", "https://example.com", "", "cross-site", first, cookie, 403},
		{"different browser", "https://example.com", "", "", other, cookie, 403},
		{"modified cookie", "https://example.com", "", "", first, "bad" + cookie, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/", nil)
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Referer", tc.referer)
			req.Header.Set("Sec-Fetch-Site", tc.site)
			req.Header.Set("X-CSRF-Token", tc.token)
			req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: tc.cookie})
			rr := httptest.NewRecorder()
			handler.ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}
