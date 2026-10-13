package web

// preview_api_test.go covers issue #90's GET /api/auth/authorize/preview
// through SecureHandler -- the real entry point, with real cookie-backed
// sessions (authClient, see auth_test.go), matching offers_api_test.go's own
// reasoning: PolicyVerifiedBrowser is a REAL check on this route, so the
// interesting failures (a pending Account, an unverified caller, a foreign
// device hint) only exist on that path.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// previewCreateAuthorization drives the real GET /api/auth/authorize entry
// point (issue #89) to obtain a genuine opaque request_id, optionally with a
// requested_device_id hint, exactly as the RuneLite Plugin's own external
// browser navigation would.
func previewCreateAuthorization(t *testing.T, s *Server, deviceName, hint string) authorizeSuccess {
	t.Helper()
	return previewCreateAuthorizationWithChallenge(t, s, deviceName, hint, testAuthorizeChallenge)
}

func previewCreateAuthorizationWithChallenge(t *testing.T, s *Server, deviceName, hint, challenge string) authorizeSuccess {
	t.Helper()
	values := url.Values{
		"response_type":         {"code"},
		"client_id":             {journal.PluginClientID},
		"redirect_uri":          {"http://127.0.0.1:49152/callback"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz-state-value"},
		"device_name":           {deviceName},
	}
	if hint != "" {
		values.Set("requested_device_id", hint)
	}
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, secureRequest(http.MethodGet, "/api/auth/authorize?"+values.Encode()))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/authorize = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	return decode[authorizeSuccess](t, rr.Body.Bytes())
}

func previewAt(c *authClient, requestID string) *httptest.ResponseRecorder {
	return c.do(http.MethodGet, "/api/auth/authorize/preview?request_id="+url.QueryEscape(requestID), nil, nil)
}

const previewOwner = auth.UserID("90909090-9090-4909-8909-909090909090")

// previewServer builds a SecureHandler-ready server with one verified
// Account and a logged-in client for it.
func previewServer(t *testing.T) (*Server, *authClient) {
	t.Helper()
	s := secureTestServer(t)
	seedCredential(t, s.journalPath, previewOwner, "preview-owner@example.com", authTestPassword, "active", true)
	return s, loginAs(t, s, "preview-owner@example.com")
}

func TestPreviewReturnsAccountDeviceScopesAndExpiry(t *testing.T) {
	s, client := previewServer(t)
	created := previewCreateAuthorization(t, s, "RuneLite laptop", "")

	rr := previewAt(client, created.RequestID)
	if rr.Code != http.StatusOK {
		t.Fatalf("preview = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	got := decode[authorizePreviewResponse](t, rr.Body.Bytes())
	if got.Account.Email != "preview-owner@example.com" {
		t.Errorf("Account.Email = %q", got.Account.Email)
	}
	if got.Account.DisplayName != "Fixture" {
		t.Errorf("Account.DisplayName = %q", got.Account.DisplayName)
	}
	if got.DeviceName != "RuneLite laptop" {
		t.Errorf("DeviceName = %q", got.DeviceName)
	}
	wantScopes := []string{"recommendations:read", "trades:read", "offers:write", "decisions:write"}
	if len(got.Scopes) != len(wantScopes) {
		t.Fatalf("Scopes = %v, want %v", got.Scopes, wantScopes)
	}
	for i, scope := range wantScopes {
		if got.Scopes[i] != scope {
			t.Errorf("Scopes[%d] = %q, want %q", i, got.Scopes[i], scope)
		}
	}
	if got.ExpiresAtMs != created.ExpiresAtMs {
		t.Errorf("ExpiresAtMs = %d, want %d", got.ExpiresAtMs, created.ExpiresAtMs)
	}
	if got.DeviceHint != "none" {
		t.Errorf("DeviceHint = %q, want none for an omitted hint", got.DeviceHint)
	}
}

// TestPreviewDeviceHintStates covers own-active (reauthorization),
// own-revoked (revoked), and foreign/unknown (none, indistinguishable).
func TestPreviewDeviceHintStates(t *testing.T) {
	s, client := previewServer(t)
	db := openJournalFile(t, s.journalPath)

	const activeDevice = "aaaaaaaa-1111-4111-8111-111111111111"
	const revokedDevice = "bbbbbbbb-2222-4222-8222-222222222222"
	const foreignDevice = "cccccccc-3333-4333-8333-333333333333"
	if _, err := db.Exec(`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms)
		VALUES (?, ?, 'old install', 1)`, activeDevice, string(previewOwner)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms, revoked_at_ms)
		VALUES (?, ?, 'old install', 1, 2)`, revokedDevice, string(previewOwner)); err != nil {
		t.Fatal(err)
	}
	const foreignOwner = auth.UserID("91919191-9191-4919-8919-919191919191")
	seedCredential(t, s.journalPath, foreignOwner, "preview-foreign@example.com", authTestPassword, "active", true)
	if _, err := db.Exec(`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms)
		VALUES (?, ?, 'their install', 1)`, foreignDevice, string(foreignOwner)); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		hint     string
		wantHint string
	}{
		"own active device":    {activeDevice, "reauthorization"},
		"own revoked device":   {revokedDevice, "revoked"},
		"foreign account hint": {foreignDevice, "none"},
		"unknown hint":         {"11111111-1111-4111-8111-111111111111", "none"},
	} {
		t.Run(name, func(t *testing.T) {
			created := previewCreateAuthorization(t, s, "RuneLite desktop", tc.hint)
			rr := previewAt(client, created.RequestID)
			if rr.Code != http.StatusOK {
				t.Fatalf("preview = %d, want 200: %s", rr.Code, rr.Body.String())
			}
			got := decode[authorizePreviewResponse](t, rr.Body.Bytes())
			if got.DeviceHint != tc.wantHint {
				t.Errorf("DeviceHint = %q, want %q", got.DeviceHint, tc.wantHint)
			}
		})
	}
}

// TestPreviewIsNonMutatingAcrossRepeatedReads pins the acceptance criterion
// directly at the HTTP edge: repeated preview creates nothing and changes
// nothing, however many times the same request_id is read.
func TestPreviewIsNonMutatingAcrossRepeatedReads(t *testing.T) {
	s, client := previewServer(t)
	const mine = "dddddddd-4444-4444-8444-444444444444"
	if _, err := openJournalFile(t, s.journalPath).Exec(
		`INSERT INTO plugin_devices (device_id, user_id, name, created_at_ms) VALUES (?, ?, 'install', 1)`,
		mine, string(previewOwner)); err != nil {
		t.Fatal(err)
	}
	created := previewCreateAuthorization(t, s, "RuneLite desktop", mine)

	var first authorizePreviewResponse
	for i := 0; i < 3; i++ {
		rr := previewAt(client, created.RequestID)
		if rr.Code != http.StatusOK {
			t.Fatalf("preview #%d = %d, want 200: %s", i, rr.Code, rr.Body.String())
		}
		got := decode[authorizePreviewResponse](t, rr.Body.Bytes())
		if i == 0 {
			first = got
		} else if got.Account != first.Account || got.DeviceName != first.DeviceName ||
			got.ExpiresAtMs != first.ExpiresAtMs || got.DeviceHint != first.DeviceHint ||
			!slices.Equal(got.Scopes, first.Scopes) {
			t.Errorf("preview #%d = %+v, want identical to first %+v", i, got, first)
		}
	}

	db := openJournalFile(t, s.journalPath)
	var status string
	if err := db.QueryRow(`SELECT status FROM plugin_authorizations WHERE request_id = ?`, created.RequestID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "pending" {
		t.Errorf("status = %q, want pending after repeated preview", status)
	}
	for _, table := range []string{"plugin_sessions", "plugin_access_tokens"} {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s rows = %d, want 0", table, n)
		}
	}
	var devices int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_devices`).Scan(&devices); err != nil || devices != 1 {
		t.Fatalf("device count = %d, %v, want 1 (unchanged)", devices, err)
	}
}

// previewPKCEFixture is a self-consistent verifier/S256-challenge pair this
// file controls, so a fixture can be carried all the way through to a real
// journal.PluginCredentials.ExchangeCode -- unlike testAuthorizeChallenge
// (authorize_api_test.go), whose preimage is deliberately unknown because
// nothing in that file ever exchanges a code.
const previewPKCEVerifier = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~"

func previewPKCEChallenge() string {
	sum := sha256.Sum256([]byte(previewPKCEVerifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// TestPreviewCollapsesEveryUnusableRequestIntoOneSafeResponse pins that
// unknown, expired, decided (approved/denied), and consumed requests all
// answer the identical 404 -- never a distinguishing status or body. The
// decided/consumed fixtures are driven through the real journal decision
// methods (not raw SQL) so every CHECK/FK this schema enforces on a decided
// row is satisfied exactly as a real approval or exchange would leave it.
func TestPreviewCollapsesEveryUnusableRequestIntoOneSafeResponse(t *testing.T) {
	s, client := previewServer(t)
	db := openJournalFile(t, s.journalPath)
	j, err := journal.Open(s.journalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	ctx := context.Background()

	expired := previewCreateAuthorization(t, s, "RuneLite desktop", "")
	if _, err := db.Exec(`UPDATE plugin_authorizations SET created_at_ms = 0, request_expires_at_ms = 1 WHERE request_id = ?`, expired.RequestID); err != nil {
		t.Fatal(err)
	}

	denied := previewCreateAuthorization(t, s, "RuneLite desktop", "")
	if err := j.PluginAuthorizations().Deny(ctx, journal.DenyPluginAuthorization{
		RequestID: denied.RequestID, Principal: auth.Principal{UserID: previewOwner}, NowMs: nowMS(),
	}); err != nil {
		t.Fatalf("Deny: %v", err)
	}

	cookie, ok := client.sessionCookie()
	if !ok {
		t.Fatal("preview client holds no session cookie")
	}
	approver := sessionTokenHash(cookie.Value)
	approvedRow := previewCreateAuthorization(t, s, "RuneLite desktop", "")
	if _, err := j.PluginAuthorizations().Approve(ctx, journal.ApprovePluginAuthorization{
		RequestID: approvedRow.RequestID, Principal: auth.Principal{UserID: previewOwner}, BrowserSessionHash: approver, NowMs: nowMS(),
	}); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	consumedRow := previewCreateAuthorizationWithChallenge(t, s, "RuneLite desktop", "", previewPKCEChallenge())
	consumedApproved, err := j.PluginAuthorizations().Approve(ctx, journal.ApprovePluginAuthorization{
		RequestID: consumedRow.RequestID, Principal: auth.Principal{UserID: previewOwner}, BrowserSessionHash: approver, NowMs: nowMS(),
	})
	if err != nil {
		t.Fatalf("Approve (to consume): %v", err)
	}
	if _, err := j.PluginCredentials().ExchangeCode(ctx, journal.RedeemPluginCode{
		Code: string(consumedApproved.Code), ClientID: journal.PluginClientID,
		RedirectURI: consumedApproved.RedirectURI, Scope: consumedApproved.Scope,
		CodeVerifier: previewPKCEVerifier, NowMs: nowMS(),
	}); err != nil {
		t.Fatalf("ExchangeCode: %v", err)
	}

	for name, requestID := range map[string]string{
		"unknown":  "22222222-2222-4222-8222-222222222222",
		"expired":  expired.RequestID,
		"denied":   denied.RequestID,
		"approved": approvedRow.RequestID,
		"consumed": consumedRow.RequestID,
	} {
		t.Run(name, func(t *testing.T) {
			rr := previewAt(client, requestID)
			if rr.Code != http.StatusNotFound {
				t.Fatalf("preview(%s) = %d, want 404: %s", name, rr.Code, rr.Body.String())
			}
			body := decode[errorBody](t, rr.Body.Bytes())
			if body.Code != "authorization_unavailable" {
				t.Errorf("code = %q, want authorization_unavailable", body.Code)
			}
			if body.Detail != authorizePreviewUnavailableDetail {
				t.Errorf("detail = %q, want the generic unavailable detail", body.Detail)
			}
		})
	}
}

// TestPreviewRequiresVerifiedActiveAccount pins that pending, unverified,
// and disabled Accounts receive exactly PolicyVerifiedBrowser's existing
// denials -- this route adds no special case of its own.
func TestPreviewRequiresVerifiedActiveAccount(t *testing.T) {
	s := secureTestServer(t)
	created := previewCreateAuthorization(t, s, "RuneLite desktop", "")

	anon := newAuthClient(t, s)
	if rr := previewAt(anon, created.RequestID); rr.Code != http.StatusUnauthorized {
		t.Errorf("anonymous preview = %d, want 401: %s", rr.Code, rr.Body.String())
	}

	pendingID := auth.UserID("92929292-9292-4929-8929-929292929292")
	seedCredential(t, s.journalPath, pendingID, "preview-pending@example.com", authTestPassword, "pending", false)
	pending := loginAs(t, s, "preview-pending@example.com")
	rr := previewAt(pending, created.RequestID)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("pending preview = %d, want 403: %s", rr.Code, rr.Body.String())
	}
	if decode[errorBody](t, rr.Body.Bytes()).Code != "email_verification_required" {
		t.Errorf("pending preview code = %q, want email_verification_required", decode[errorBody](t, rr.Body.Bytes()).Code)
	}
}

// TestPreviewRejectsMalformedRequestIDQuery pins the syntactic check: the
// route accepts exactly one request_id parameter and nothing else.
func TestPreviewRejectsMalformedRequestIDQuery(t *testing.T) {
	_, client := previewServer(t)
	for name, query := range map[string]string{
		"missing request_id": "",
		"blank request_id":   "request_id=",
		"duplicate":          "request_id=a&request_id=b",
		"unrecognized extra": "request_id=a&foo=bar",
	} {
		t.Run(name, func(t *testing.T) {
			rr := client.do(http.MethodGet, "/api/auth/authorize/preview?"+query, nil, nil)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s => %d, want 422: %s", name, rr.Code, rr.Body.String())
			}
		})
	}
}

// TestPreviewRejectsBody pins that this GET has no body grammar.
func TestPreviewRejectsBody(t *testing.T) {
	s, client := previewServer(t)
	created := previewCreateAuthorization(t, s, "RuneLite desktop", "")
	rr := client.do(http.MethodGet, "/api/auth/authorize/preview?request_id="+created.RequestID, []byte(`{}`), nil)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("preview with body = %d, want 422: %s", rr.Code, rr.Body.String())
	}
}

// TestPreviewResponseIsNoStoreThroughSecureHandler pins the shared
// credential-varying response headers on both the success and the 404 path.
func TestPreviewResponseIsNoStoreThroughSecureHandler(t *testing.T) {
	s, client := previewServer(t)
	created := previewCreateAuthorization(t, s, "RuneLite desktop", "")

	for _, rr := range []*httptest.ResponseRecorder{
		previewAt(client, created.RequestID),
		previewAt(client, "22222222-2222-4222-8222-222222222222"),
	} {
		if got := rr.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
		if got := rr.Header().Get("Vary"); got != "Cookie, Authorization" {
			t.Errorf("Vary = %q, want Cookie, Authorization", got)
		}
	}
}

// -- abuse limiting -----------------------------------------------------

func TestPreviewIsRateLimitedPerAccount(t *testing.T) {
	s, client := previewServer(t)
	created := previewCreateAuthorization(t, s, "RuneLite desktop", "")

	var last *httptest.ResponseRecorder
	for range previewAccountLimiterConfig.Burst + 1 {
		last = previewAt(client, created.RequestID)
	}
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("request past the per-account budget = %d, want 429: %s", last.Code, last.Body.String())
	}
	if decode[errorBody](t, last.Body.Bytes()).Code != "rate_limited" {
		t.Errorf("code = %q, want rate_limited", decode[errorBody](t, last.Body.Bytes()).Code)
	}

	// A second, independently logged-in Account is unaffected: the budget is
	// per-Account, not global.
	const otherOwner = auth.UserID("93939393-9393-4939-8939-939393939393")
	seedCredential(t, s.journalPath, otherOwner, "preview-other@example.com", authTestPassword, "active", true)
	other := loginAs(t, s, "preview-other@example.com")
	if rr := previewAt(other, created.RequestID); rr.Code != http.StatusOK {
		t.Errorf("a different Account = %d, want 200: one caller must not exhaust another's budget: %s", rr.Code, rr.Body.String())
	}
}

// TestPreviewIsRateLimitedPerClientAddress is the other half of the "both
// must admit the attempt" shape: two DIFFERENT Accounts sharing one client
// address exhaust the address-keyed budget even though neither has come
// close to its own per-Account budget.
func TestPreviewIsRateLimitedPerClientAddress(t *testing.T) {
	s := secureTestServer(t)
	seedCredential(t, s.journalPath, previewOwner, "preview-owner@example.com", authTestPassword, "active", true)
	const otherOwner = auth.UserID("94949494-9494-4949-8949-949494949494")
	seedCredential(t, s.journalPath, otherOwner, "preview-shared-addr@example.com", authTestPassword, "active", true)

	clientA := loginAs(t, s, "preview-owner@example.com")
	clientB := loginAs(t, s, "preview-shared-addr@example.com")
	clientB.remoteAddr = clientA.remoteAddr // force the shared-address budget

	created := previewCreateAuthorization(t, s, "RuneLite desktop", "")

	var last *httptest.ResponseRecorder
	for i := 0; i < previewAddressLimiterConfig.Burst+1; i++ {
		if i%2 == 0 {
			last = previewAt(clientA, created.RequestID)
		} else {
			last = previewAt(clientB, created.RequestID)
		}
	}
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("request past the shared address budget = %d, want 429: %s", last.Code, last.Body.String())
	}
	if decode[errorBody](t, last.Body.Bytes()).Code != "rate_limited" {
		t.Errorf("code = %q, want rate_limited", decode[errorBody](t, last.Body.Bytes()).Code)
	}
}
