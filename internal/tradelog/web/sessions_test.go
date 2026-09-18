package web

import (
	"net/http"
	"testing"
	"time"
)

// TestSessionManagerIsConfiguredToApiMdsFixedBounds pins the one fact this
// package is actually responsible for regarding session lifetime: that
// NewServer wires scs.SessionManager with api.md step 03's exact 24h idle /
// 30d absolute bounds, HashTokenInStore, and the documented __Host- cookie
// attributes. The arithmetic that COMBINES IdleTimeout and Lifetime into an
// effective per-Commit expiry (min(absolute deadline, now+idle), never
// extending the absolute bound) is github.com/alexedwards/scs/v2's own,
// already covered by its own upstream test suite -- this package trusts
// that reviewed, pinned dependency rather than re-deriving its arithmetic
// under a second, hand-rolled test clock (plans/userlogin/README.md: "Use
// its session lifecycle ... instead of creating a custom session
// protocol"). What IS this package's own responsibility, and what this
// test pins, is that the configuration hook is actually set correctly.
func TestSessionManagerIsConfiguredToApiMdsFixedBounds(t *testing.T) {
	s := newTestServer(t, nil, nil)

	if s.sessions.IdleTimeout != sessionIdleTimeout {
		t.Errorf("IdleTimeout = %v, want %v", s.sessions.IdleTimeout, sessionIdleTimeout)
	}
	if s.sessions.IdleTimeout != 24*time.Hour {
		t.Errorf("IdleTimeout = %v, want exactly 24h per api.md step 03", s.sessions.IdleTimeout)
	}
	if s.sessions.Lifetime != sessionAbsoluteLifetime {
		t.Errorf("Lifetime = %v, want %v", s.sessions.Lifetime, sessionAbsoluteLifetime)
	}
	if s.sessions.Lifetime != 30*24*time.Hour {
		t.Errorf("Lifetime = %v, want exactly 30d per api.md step 03", s.sessions.Lifetime)
	}
	if !s.sessions.HashTokenInStore {
		t.Error("HashTokenInStore = false, want true (schema.md: hash every presented token before lookup/write)")
	}
	if s.sessions.Cookie.Name != browserSessionCookieName {
		t.Errorf("Cookie.Name = %q, want %q", s.sessions.Cookie.Name, browserSessionCookieName)
	}
	if s.sessions.Cookie.Domain != "" {
		t.Errorf("Cookie.Domain = %q, want empty (required for __Host-)", s.sessions.Cookie.Domain)
	}
	if s.sessions.Cookie.Path != "/" {
		t.Errorf("Cookie.Path = %q, want /", s.sessions.Cookie.Path)
	}
	if !s.sessions.Cookie.Secure || !s.sessions.Cookie.HttpOnly {
		t.Errorf("Cookie = %+v, want Secure and HttpOnly", s.sessions.Cookie)
	}
	if s.sessions.Cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("Cookie.SameSite = %v, want Lax", s.sessions.Cookie.SameSite)
	}
}
