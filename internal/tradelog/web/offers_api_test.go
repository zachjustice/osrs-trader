package web

// offers_api_test.go covers issue #31 (T4)'s owned Offer ledger through
// SecureHandler -- the real entry point, with real cookie-backed sessions
// (authClient, see auth_test.go) rather than an injected Principal.
//
// That is deliberate and a change from how this package tested personal
// handlers before: until #31 these routes were denied by the policy layer,
// so the only way to reach them was the raw, policy-free Handler(). Now
// that a verified caller genuinely reaches them, the interesting failures
// -- a pending Account, a revoked session, a CSRF token from someone else's
// cookie jar, one Account's UUID mutated from another's session -- only
// exist on the SecureHandler path. web_test.go and portfolio_test.go keep
// exercising the same handlers through Handler() for the narrower question
// of what the handler does once a caller is known.

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// -- fixtures ---------------------------------------------------------------

// ledgerOwners are the two Accounts every case below uses. They hold
// OVERLAPPING offer UUIDs and item ids at different prices, spends,
// histories and overrides, which is what makes each assertion falsifiable:
// a query that lost its owner predicate returns the same row SHAPE with the
// other operator's numbers in it.
const (
	ledgerOwnerA = auth.UserID("a1a1a1a1-a1a1-4a1a-8a1a-a1a1a1a1a1a1")
	ledgerOwnerB = auth.UserID("b2b2b2b2-b2b2-4b2b-8b2b-b2b2b2b2b2b2")
)

// putCSRF performs a CSRF-protected PUT through SecureHandler, fetching a
// fresh token first (the same shape postCSRF/deleteCSRF already have).
func (c *authClient) putCSRF(path string, body []byte) *httptest.ResponseRecorder {
	c.t.Helper()
	token := c.csrfToken()
	return c.do(http.MethodPut, path, body, map[string]string{"X-CSRF-Token": token})
}

// ledgerServer builds a SecureHandler-ready server holding both Accounts'
// credentials and their overlapping Portfolios, and returns a logged-in
// client for each.
//
// The test server's seeded Account is testOwnerID -- a THIRD Account that
// holds nothing. Any handler that reached for it instead of the caller's
// Principal would serve both clients an empty ledger, so these tests would
// fail loudly rather than pass by coincidence.
func ledgerServer(t *testing.T) (*Server, *authClient, *authClient) {
	t.Helper()
	s := secureTestServer(t)
	seedCredential(t, s.journalPath, ledgerOwnerA, "ledger-a@example.com", authTestPassword, "active", true)
	seedCredential(t, s.journalPath, ledgerOwnerB, "ledger-b@example.com", authTestPassword, "active", true)
	seedLedgerFixtures(t, s)
	return s, loginAs(t, s, "ledger-a@example.com"), loginAs(t, s, "ledger-b@example.com")
}

func TestLedgerSuccessesRefreshIdleExpiryWithoutExtendingAbsoluteDeadline(t *testing.T) {
	for _, route := range []struct {
		name   string
		method string
		path   string
		body   []byte
	}{
		{"offers", http.MethodGet, charPath(ledgerOwnerA, "/offers"), nil},
		{"last buy", http.MethodGet, charPath(ledgerOwnerA, "/last-buy/1"), nil},
		{"override", http.MethodPut, charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`)},
	} {
		t.Run(route.name, func(t *testing.T) {
			s, client, _ := ledgerServer(t)
			headers := map[string]string(nil)
			if route.method == http.MethodPut {
				headers = map[string]string{"X-CSRF-Token": client.csrfToken()}
			}

			cookie, ok := client.sessionCookie()
			if !ok {
				t.Fatal("no Browser session cookie after login")
			}
			db := openJournalFile(t, s.journalPath)
			tokenHash := sessionTokenHash(cookie.Value)
			var data []byte
			if err := db.QueryRow(`SELECT data FROM browser_sessions WHERE token_hash = ?`, tokenHash).Scan(&data); err != nil {
				t.Fatalf("read Browser session data: %v", err)
			}
			_, values, err := s.sessions.Codec.Decode(data)
			if err != nil {
				t.Fatalf("decode Browser session data: %v", err)
			}

			// Put the session five minutes from its current idle expiry, with
			// an absolute deadline one hour away. A successful ledger request
			// must refresh the idle expiry, but SCS must clamp it to this
			// encoded absolute deadline rather than adding another 24 hours.
			absoluteDeadline := time.Now().Add(time.Hour).UTC().Truncate(time.Millisecond)
			data, err = s.sessions.Codec.Encode(absoluteDeadline, values)
			if err != nil {
				t.Fatalf("encode Browser session data: %v", err)
			}
			staleLastSeen := time.Now().Add(-5 * time.Minute).UnixMilli()
			nearIdleExpiry := time.Now().Add(5 * time.Minute).UnixMilli()
			if _, err := db.Exec(
				`UPDATE browser_sessions SET data = ?, last_seen_at_ms = ?, expires_at_ms = ? WHERE token_hash = ?`,
				data, staleLastSeen, nearIdleExpiry, tokenHash,
			); err != nil {
				t.Fatalf("shorten Browser session idle expiry: %v", err)
			}

			rr := client.do(route.method, route.path, route.body, headers)
			if rr.Code != http.StatusOK {
				t.Fatalf("%s %s = %d, want 200: %s", route.method, route.path, rr.Code, rr.Body.String())
			}

			var gotLastSeen, gotExpiry int64
			if err := db.QueryRow(
				`SELECT last_seen_at_ms, expires_at_ms FROM browser_sessions WHERE token_hash = ?`, tokenHash,
			).Scan(&gotLastSeen, &gotExpiry); err != nil {
				t.Fatalf("read refreshed Browser session: %v", err)
			}
			if gotLastSeen <= staleLastSeen {
				t.Errorf("last_seen_at_ms = %d, want later than stale value %d", gotLastSeen, staleLastSeen)
			}
			if gotExpiry != absoluteDeadline.UnixMilli() {
				t.Errorf("expires_at_ms = %d, want absolute deadline %d", gotExpiry, absoluteDeadline.UnixMilli())
			}

			var refreshedCookie *http.Cookie
			for _, candidate := range rr.Result().Cookies() {
				if candidate.Name == browserSessionCookieName {
					refreshedCookie = candidate
					break
				}
			}
			if refreshedCookie == nil {
				t.Fatalf("successful ledger response did not refresh %s", browserSessionCookieName)
			}
			if refreshedCookie.Expires.Before(absoluteDeadline) || refreshedCookie.Expires.After(absoluteDeadline.Add(time.Second)) {
				t.Errorf("cookie expiry = %v, want absolute deadline %v rounded up by at most one second", refreshedCookie.Expires, absoluteDeadline)
			}
		})
	}
}

func loginAs(t *testing.T, s *Server, email string) *authClient {
	t.Helper()
	c := newAuthClient(t, s)
	if rr := c.postCSRF("/api/auth/login", loginBody(email, authTestPassword)); rr.Code != http.StatusOK {
		t.Fatalf("login %s = %d: %s", email, rr.Code, rr.Body.String())
	}
	if err := openJournalFile(t, s.journalPath).QueryRow(
		`SELECT user_id FROM users WHERE email_key = ?`, strings.ToLower(email)).Scan(&c.owner); err != nil {
		t.Fatalf("resolve the Account %s signed in to: %v", email, err)
	}
	return c
}

// seedLedgerFixtures writes both Portfolios. Both hold "shared-1" for item
// 1 and "shared-2" for item 2; A additionally holds "a-only", which is the
// foreign-only UUID B's probes must not be able to distinguish from one
// that never existed.
//
// The spent column is varied on purpose -- a real observation below
// price*qty_filled, an explicit zero, and an unset (null) pre-v2 row -- so
// a handler that derived it instead of passing the stored value through
// would disagree with at least one row.
func seedLedgerFixtures(t *testing.T, s *Server) {
	t.Helper()
	seedOffersFor(t, s, ledgerOwnerA,
		journal.OfferRecord{
			UUID: "shared-1", ItemID: 1, ItemName: "Fire rune", IsBuy: true,
			Price: 100, QtyFilled: 10, QtyTotal: 10, Slot: i64(3), State: "BOUGHT",
			CompletedAtMs: i64(1_700_000_002_000), PostedAtMs: i64(1_700_000_001_000),
			Spent: i64(950),
		},
		journal.OfferRecord{
			UUID: "shared-2", ItemID: 2, ItemName: "Nature rune", IsBuy: false,
			Price: 300, QtyFilled: 0, QtyTotal: 4, State: "SELLING",
			PostedAtMs: i64(1_700_000_003_000), Spent: i64(0),
		},
		journal.OfferRecord{
			UUID: "a-only", ItemID: 1, ItemName: "Fire rune", IsBuy: true,
			Price: 111, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT",
			CompletedAtMs: i64(1_700_000_000_500),
		},
	)
	seedOffersFor(t, s, ledgerOwnerB,
		journal.OfferRecord{
			UUID: "shared-1", ItemID: 1, ItemName: "Fire rune", IsBuy: true,
			Price: 9_000, QtyFilled: 10, QtyTotal: 10, Slot: i64(7), State: "BOUGHT",
			CompletedAtMs: i64(1_700_000_009_000), PostedAtMs: i64(1_700_000_008_000),
			Spent: i64(90_000),
		},
		journal.OfferRecord{
			UUID: "shared-2", ItemID: 2, ItemName: "Nature rune", IsBuy: false,
			Price: 4_000, QtyFilled: 4, QtyTotal: 4, State: "SOLD",
			CompletedAtMs: i64(1_700_000_010_000), PostedAtMs: i64(1_700_000_007_000),
			Spent: i64(16_000),
		},
	)
}

// ledgerRows decodes GET /api/offers as raw maps, so the assertions below
// can check the EXACT key set -- a typed struct would silently tolerate an
// extra field (an ownership leak) or a renamed one. The rows are owner's
// Character's, and the body must name that Character.
func ledgerRows(t *testing.T, c *authClient, owner auth.UserID) []map[string]any {
	t.Helper()
	rr := c.do(http.MethodGet, charPath(owner, "/offers"), nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/offers = %d: %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /api/offers Cache-Control = %q, want no-store", got)
	}
	if got := rr.Header().Get("Vary"); got != "Cookie, Authorization" {
		t.Errorf("GET /api/offers Vary = %q, want %q", got, "Cookie, Authorization")
	}
	body := decode[characterOffersBody](t, rr.Body.Bytes())
	if body.CharacterID != characterOf(owner) {
		t.Errorf("GET offers character_id = %q, want the path's %q", body.CharacterID, characterOf(owner))
	}
	return body.Offers
}

// characterOffersBody is GET offers' envelope with its rows as raw maps.
type characterOffersBody struct {
	CharacterID string           `json:"character_id"`
	Offers      []map[string]any `json:"offers"`
}

func rowByUUID(rows []map[string]any, uuid string) map[string]any {
	for _, row := range rows {
		if row["uuid"] == uuid {
			return row
		}
	}
	return nil
}

// -- authorization ----------------------------------------------------------

// ledgerRoutes is every route this slice restored, with a body for the one
// that takes one. Used by the authorization cases, which must hold
// identically for reads and the write.
var ledgerRoutes = []struct {
	name, method, path string
	body               []byte
}{
	{"list offers", http.MethodGet, charPath(ledgerOwnerA, "/offers"), nil},
	{"last buy", http.MethodGet, charPath(ledgerOwnerA, "/last-buy/1"), nil},
	{"set override", http.MethodPut, charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`)},
}

// TestOwnedLedgerRefusesEverySessionThatIsNotVerifiedAndActive walks the
// four ways a caller can fail the Verified Browser gate. All of them must
// refuse BEFORE any personal resource is parsed, so none of them can reveal
// whether the named item or Offer exists.
func TestOwnedLedgerRefusesEverySessionThatIsNotVerifiedAndActive(t *testing.T) {
	s, a, _ := ledgerServer(t)

	pendingID := auth.UserID("c3c3c3c3-c3c3-4c3c-8c3c-c3c3c3c3c3c3")
	seedCredential(t, s.journalPath, pendingID, "ledger-pending@example.com", authTestPassword, "pending", false)
	seedCharacter(t, s.journalPath, pendingID)
	pending := loginAs(t, s, "ledger-pending@example.com")

	revoked := loginAs(t, s, "ledger-a@example.com")
	if rr := revoked.postCSRF("/api/auth/logout", nil); rr.Code != http.StatusNoContent {
		t.Fatalf("logout = %d: %s", rr.Code, rr.Body.String())
	}

	// A live, verified session whose Account is disabled after the fact.
	// Eligibility is reloaded per request, so the NEXT request is refused
	// without anyone touching the session row.
	disabled := loginAs(t, s, "ledger-a@example.com")

	for _, route := range ledgerRoutes {
		t.Run(route.name, func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				client     *authClient
				before     func()
				wantStatus int
				wantCode   string
			}{
				{"no session", newAuthClient(t, s), nil, http.StatusUnauthorized, "authentication_required"},
				{"logged out session", revoked, nil, http.StatusUnauthorized, "authentication_required"},
				{"pending account", pending, nil, http.StatusForbidden, "email_verification_required"},
				{"disabled account", disabled, func() {
					setAccountStatus(t, s.journalPath, ledgerOwnerA, "disabled")
				}, http.StatusUnauthorized, "authentication_required"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if tc.before != nil {
						tc.before()
						t.Cleanup(func() { setAccountStatus(t, s.journalPath, ledgerOwnerA, "active") })
					}
					var rr *httptest.ResponseRecorder
					if route.method == http.MethodPut {
						rr = tc.client.putCSRF(route.path, route.body)
					} else {
						rr = tc.client.do(route.method, route.path, nil, nil)
					}
					if rr.Code != tc.wantStatus {
						t.Fatalf("%s %s = %d, want %d: %s", route.method, route.path, rr.Code, tc.wantStatus, rr.Body.String())
					}
					if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != tc.wantCode {
						t.Errorf("code = %q, want %q", got, tc.wantCode)
					}
					if got := rr.Header().Get("Cache-Control"); got != "no-store" {
						t.Errorf("failure Cache-Control = %q, want no-store", got)
					}
					if got := rr.Header().Get("Vary"); got != "Cookie, Authorization" {
						t.Errorf("failure Vary = %q, want %q", got, "Cookie, Authorization")
					}
				})
			}
		})
	}

	// The refusals above wrote nothing: A's shared-1 still carries no override.
	if row := rowByUUID(ledgerRows(t, a, ledgerOwnerA), "shared-1"); row["override"] != nil {
		t.Errorf("a refused request set an override: %v", row["override"])
	}
}

// TestVerifyingAnAccountUpgradesAccessOnTheNextRequest is api.md step 03's
// "Successful verification upgrades access on the next request by reading
// current account status": the same session, unchanged and never
// re-established, goes from 403 to 200.
func TestVerifyingAnAccountUpgradesAccessOnTheNextRequest(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("d4d4d4d4-d4d4-4d4d-8d4d-d4d4d4d4d4d4")
	seedCredential(t, s.journalPath, userID, "upgrade@example.com", authTestPassword, "pending", false)
	seedOffersFor(t, s, userID, offerRecord("mine-1", true, 100, 10, "BOUGHT", i64(1_000), 1, "Fire rune"))
	c := loginAs(t, s, "upgrade@example.com")

	if rr := c.do(http.MethodGet, charPath(userID, "/offers"), nil, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("pending GET /api/offers = %d, want 403: %s", rr.Code, rr.Body.String())
	}

	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(
		`UPDATE users SET status = 'active', email_verified_at_ms = 1700000000000 WHERE user_id = ?`,
		string(userID),
	); err != nil {
		t.Fatalf("verify account: %v", err)
	}

	rows := ledgerRows(t, c, userID)
	if len(rows) != 1 || rows[0]["uuid"] != "mine-1" {
		t.Errorf("after verification GET /api/offers = %+v, want the Account's own one row", rows)
	}
}

func setAccountStatus(t *testing.T, journalPath string, userID auth.UserID, status string) {
	t.Helper()
	db := openJournalFile(t, journalPath)
	if _, err := db.Exec(`UPDATE users SET status = ? WHERE user_id = ?`, status, string(userID)); err != nil {
		t.Fatalf("set %s status=%s: %v", userID, status, err)
	}
}

// -- GET /api/offers --------------------------------------------------------

// wantOfferKeys is api.md step 03's Offer type, exactly. Sorted, because
// the assertion compares the whole set: a new field, a dropped field, an
// abbreviated plugin alias ("b", "cQIT"), an old seconds-granularity
// timestamp name, or an ownership column all fail here.
var wantOfferKeys = []string{
	"completed_at_ms", "imported_at_ms", "is_buy", "item_id", "item_name",
	"override", "posted_at_ms", "price", "qty_filled", "qty_total", "slot",
	"spent", "state", "uuid",
}

func TestOfferListReturnsExactlyTheCallersOwnRows(t *testing.T) {
	_, a, b := ledgerServer(t)

	for _, tc := range []struct {
		name      string
		client    *authClient
		owner     auth.UserID
		wantUUIDs []string
		// wantPrice/wantSpent are keyed by uuid. Both Accounts hold
		// shared-1 and shared-2; only their numbers differ.
		wantPrice map[string]float64
		wantSpent map[string]any
	}{
		{
			"owner A", a, ledgerOwnerA, []string{"a-only", "shared-1", "shared-2"},
			map[string]float64{"shared-1": 100, "shared-2": 300, "a-only": 111},
			map[string]any{"shared-1": float64(950), "shared-2": float64(0), "a-only": nil},
		},
		{
			"owner B", b, ledgerOwnerB, []string{"shared-1", "shared-2"},
			map[string]float64{"shared-1": 9_000, "shared-2": 4_000},
			map[string]any{"shared-1": float64(90_000), "shared-2": float64(16_000)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := ledgerRows(t, tc.client, tc.owner)
			gotUUIDs := make([]string, 0, len(rows))
			for _, row := range rows {
				gotUUIDs = append(gotUUIDs, row["uuid"].(string))
			}
			slices.Sort(gotUUIDs)
			if !slices.Equal(gotUUIDs, tc.wantUUIDs) {
				t.Fatalf("uuids = %v, want exactly %v", gotUUIDs, tc.wantUUIDs)
			}
			for _, row := range rows {
				uuid := row["uuid"].(string)
				gotKeys := make([]string, 0, len(row))
				for key := range row {
					gotKeys = append(gotKeys, key)
				}
				slices.Sort(gotKeys)
				if !slices.Equal(gotKeys, wantOfferKeys) {
					t.Errorf("%s keys = %v, want exactly %v", uuid, gotKeys, wantOfferKeys)
				}
				if row["price"] != tc.wantPrice[uuid] {
					t.Errorf("%s price = %v, want its own %v", uuid, row["price"], tc.wantPrice[uuid])
				}
				// Stored spent, verbatim: an explicit 0 stays 0 and an
				// unset column stays null, neither derived from
				// price*qty_filled nor omitted from the object.
				if row["spent"] != tc.wantSpent[uuid] {
					t.Errorf("%s spent = %#v, want the stored %#v", uuid, row["spent"], tc.wantSpent[uuid])
				}
				if _, present := row["spent"]; !present {
					t.Errorf("%s omits spent entirely; a null field must still be present", uuid)
				}
			}
		})
	}

	// Millisecond timestamps, at their full magnitude: a seconds-granularity
	// value (or one divided down on the way out) is three orders of
	// magnitude smaller and fails this.
	row := rowByUUID(ledgerRows(t, a, ledgerOwnerA), "shared-1")
	for key, want := range map[string]float64{
		"completed_at_ms": 1_700_000_002_000,
		"posted_at_ms":    1_700_000_001_000,
		"imported_at_ms":  1_000_000,
	} {
		if row[key] != want {
			t.Errorf("%s = %v, want %v (Unix milliseconds)", key, row[key], want)
		}
	}
	if row["slot"] != float64(3) || row["is_buy"] != true || row["state"] != "BOUGHT" {
		t.Errorf("shared-1 = %#v, want slot 3, is_buy true, state BOUGHT", row)
	}

	// Null columns are present as null, not omitted: a-only has no slot and
	// no posted_at_ms.
	aOnly := rowByUUID(ledgerRows(t, a, ledgerOwnerA), "a-only")
	for _, key := range []string{"slot", "posted_at_ms", "spent", "override"} {
		value, present := aOnly[key]
		if !present || value != nil {
			t.Errorf("a-only[%q] = %#v (present=%v), want present and null", key, value, present)
		}
	}
}

func TestOfferListIsEmptyArrayForAnAccountWithNoOffers(t *testing.T) {
	s := secureTestServer(t)
	userID := auth.UserID("e5e5e5e5-e5e5-4e5e-8e5e-e5e5e5e5e5e5")
	seedCredential(t, s.journalPath, userID, "empty@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, userID)
	c := loginAs(t, s, "empty@example.com")

	rr := c.do(http.MethodGet, charPath(userID, "/offers"), nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/offers = %d: %s", rr.Code, rr.Body.String())
	}
	// Compared as raw text: `null` decodes into a nil Go slice just as
	// happily as `[]` does, so only the bytes can tell them apart.
	want := `{"character_id":"` + characterOf(userID) + `","offers":[]}` + "\n"
	if got := rr.Body.String(); got != want {
		t.Errorf("empty ledger body = %q, want %q", got, want)
	}
}

func TestOfferListRejectsQueryAndBody(t *testing.T) {
	_, a, _ := ledgerServer(t)
	for _, tc := range []struct {
		name, path string
		body       []byte
	}{
		{"query parameter", charPath(ledgerOwnerA, "/offers?user_id=") + string(ledgerOwnerB), nil},
		{"unlisted filter", charPath(ledgerOwnerA, "/offers?item=1"), nil},
		{"request body", charPath(ledgerOwnerA, "/offers"), []byte(`{"user_id":"someone-else"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := a.do(http.MethodGet, tc.path, tc.body, nil)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("GET %s = %d, want 422: %s", tc.path, rr.Code, rr.Body.String())
			}
		})
	}
}

// -- GET /api/last-buy/{item_id} --------------------------------------------

func TestLastBuyPriceIsThisPortfoliosOwn(t *testing.T) {
	_, a, b := ledgerServer(t)

	for _, tc := range []struct {
		name   string
		client *authClient
		owner  auth.UserID
		itemID int
		want   any
	}{
		// Item 1: A last paid 100 (its a-only buy is older), B paid 9000.
		{"A item 1", a, ledgerOwnerA, 1, float64(100)},
		{"B item 1", b, ledgerOwnerB, 1, float64(9_000)},
		// Item 2: only ever SOLD in both Portfolios, so neither has a buy.
		{"A item 2", a, ledgerOwnerA, 2, nil},
		{"B item 2", b, ledgerOwnerB, 2, nil},
		// An item nobody in this journal ever touched.
		{"A unknown item", a, ledgerOwnerA, 99_999, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := tc.client.do(http.MethodGet, charPath(tc.owner, "/last-buy/"+strconv.Itoa(tc.itemID)), nil, nil)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rr.Code, rr.Body.String())
			}
			got := decode[map[string]any](t, rr.Body.Bytes())
			gotKeys := make([]string, 0, len(got))
			for key := range got {
				gotKeys = append(gotKeys, key)
			}
			slices.Sort(gotKeys)
			if !slices.Equal(gotKeys, []string{"character_id", "item_id", "last_buy_price"}) {
				t.Errorf("keys = %v, want exactly [character_id item_id last_buy_price]", gotKeys)
			}
			if got["character_id"] != characterOf(tc.owner) {
				t.Errorf("character_id = %v, want the path's %s", got["character_id"], characterOf(tc.owner))
			}
			if got["item_id"] != float64(tc.itemID) {
				t.Errorf("item_id = %v, want the echoed %d", got["item_id"], tc.itemID)
			}
			if got["last_buy_price"] != tc.want {
				t.Errorf("last_buy_price = %#v, want %#v", got["last_buy_price"], tc.want)
			}
		})
	}
}

// TestLastBuyPriceIsNullNotAnotherAccountsNumber is the sharpest form of
// the previous case: an Account that has never bought item 3 gets null even
// though the other Account bought it minutes ago at a real price.
func TestLastBuyPriceIsNullNotAnotherAccountsNumber(t *testing.T) {
	server, a, b := ledgerServer(t)
	seedOffersFor(t, server, ledgerOwnerB,
		offerRecord("b-item-3", true, 777, 5, "BOUGHT", i64(1_700_000_020_000), 3, "Death rune"))

	if got := decode[map[string]any](t, b.do(http.MethodGet, charPath(ledgerOwnerB, "/last-buy/3"), nil, nil).Body.Bytes()); got["last_buy_price"] != float64(777) {
		t.Fatalf("B last_buy_price for item 3 = %v, want 777", got["last_buy_price"])
	}
	got := decode[map[string]any](t, a.do(http.MethodGet, charPath(ledgerOwnerA, "/last-buy/3"), nil, nil).Body.Bytes())
	if got["last_buy_price"] != nil {
		t.Errorf("A last_buy_price for item 3 = %v, want null -- 777 is B's number", got["last_buy_price"])
	}
}

func TestLastBuyRejectsInvalidPathQueryAndBody(t *testing.T) {
	_, a, _ := ledgerServer(t)
	for _, tc := range []struct {
		name, path string
		body       []byte
	}{
		{"non-integer", charPath(ledgerOwnerA, "/last-buy/abc"), nil},
		{"zero", charPath(ledgerOwnerA, "/last-buy/0"), nil},
		{"negative", charPath(ledgerOwnerA, "/last-buy/-1"), nil},
		{"fractional", charPath(ledgerOwnerA, "/last-buy/1.5"), nil},
		{"query parameter", charPath(ledgerOwnerA, "/last-buy/1?user_id=") + string(ledgerOwnerB), nil},
		{"request body", charPath(ledgerOwnerA, "/last-buy/1"), []byte(`{"user_id":"someone-else"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := a.do(http.MethodGet, tc.path, tc.body, nil)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("GET %s = %d, want 422: %s", tc.path, rr.Code, rr.Body.String())
			}
		})
	}
}

// -- PUT /api/overrides/{uuid} ----------------------------------------------

// TestOverrideMutatesOnlyTheCallersOwnOffer is the write half of the
// ownership boundary, on the UUID both Accounts hold. Setting it from A's
// session must be invisible from B's -- and B setting the OTHER value on
// the same UUID must not disturb A's.
func TestOverrideMutatesOnlyTheCallersOwnOffer(t *testing.T) {
	_, a, b := ledgerServer(t)

	rr := a.putCSRF(charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("A set override = %d: %s", rr.Code, rr.Body.String())
	}
	got := decode[map[string]any](t, rr.Body.Bytes())
	gotKeys := make([]string, 0, len(got))
	for key := range got {
		gotKeys = append(gotKeys, key)
	}
	slices.Sort(gotKeys)
	if !slices.Equal(gotKeys, []string{"character_id", "override", "uuid"}) {
		t.Errorf("response keys = %v, want exactly [character_id override uuid]", gotKeys)
	}
	if got["character_id"] != characterOf(ledgerOwnerA) || got["uuid"] != "shared-1" || got["override"] != "not_flip" {
		t.Errorf("response = %#v, want the target uuid and accepted override", got)
	}

	if rr := b.putCSRF(charPath(ledgerOwnerB, "/overrides/shared-1"), []byte(`{"override":"force_flip"}`)); rr.Code != http.StatusOK {
		t.Fatalf("B set override on the same uuid = %d: %s", rr.Code, rr.Body.String())
	}

	// Each Account reads back its own value, and only on its own row.
	for _, tc := range []struct {
		name         string
		client       *authClient
		owner        auth.UserID
		wantShared1  any
		wantOtherNil string
	}{
		{"A", a, ledgerOwnerA, "not_flip", "shared-2"},
		{"B", b, ledgerOwnerB, "force_flip", "shared-2"},
	} {
		rows := ledgerRows(t, tc.client, tc.owner)
		if row := rowByUUID(rows, "shared-1"); row["override"] != tc.wantShared1 {
			t.Errorf("%s: shared-1 override = %#v, want %#v", tc.name, row["override"], tc.wantShared1)
		}
		if row := rowByUUID(rows, tc.wantOtherNil); row["override"] != nil {
			t.Errorf("%s: %s override = %#v, want null", tc.name, tc.wantOtherNil, row["override"])
		}
	}

	// Clearing is equally private: A clears, B still reads force_flip.
	if rr := a.putCSRF(charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":null}`)); rr.Code != http.StatusOK {
		t.Fatalf("A clear override = %d: %s", rr.Code, rr.Body.String())
	} else if got := decode[map[string]any](t, rr.Body.Bytes()); got["override"] != nil {
		t.Errorf("clear response override = %#v, want null", got["override"])
	}
	if row := rowByUUID(ledgerRows(t, a, ledgerOwnerA), "shared-1"); row["override"] != nil {
		t.Errorf("A shared-1 override after clear = %#v, want null", row["override"])
	}
	if row := rowByUUID(ledgerRows(t, b, ledgerOwnerB), "shared-1"); row["override"] != "force_flip" {
		t.Errorf("B shared-1 override = %#v, want its own force_flip after A cleared hers", row["override"])
	}
}

// TestOverridePersistsAcrossRestart proves the mutation is durable in
// journal.db rather than in a server's memory: a brand-new Server over the
// SAME file, with its own connection pool, reads the value back.
func TestOverridePersistsAcrossRestart(t *testing.T) {
	s, a, _ := ledgerServer(t)
	if rr := a.putCSRF(charPath(ledgerOwnerA, "/overrides/shared-2"), []byte(`{"override":"force_flip"}`)); rr.Code != http.StatusOK {
		t.Fatalf("set override = %d: %s", rr.Code, rr.Body.String())
	}

	restarted := mustNewServer(t, Config{JournalPath: s.journalPath})
	rr := httptest.NewRecorder()
	restarted.Handler().ServeHTTP(rr, ownedRequest(http.MethodGet, charPath(ledgerOwnerA, "/offers"), nil, ledgerOwnerA))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET offers after restart = %d: %s", rr.Code, rr.Body.String())
	}
	if row := rowByUUID(decode[characterOffersBody](t, rr.Body.Bytes()).Offers, "shared-2"); row["override"] != "force_flip" {
		t.Errorf("override after restart = %#v, want the persisted force_flip", row["override"])
	}
}

// TestForeignAndMissingOverrideTargetsAreIndistinguishable is the membership
// oracle this slice must not have. "a-only" exists in journal.db but not in
// B's Portfolio; "never-existed" exists nowhere. Every probe B can make --
// valid body, malformed body, oversized body, bad override value -- must
// answer byte-identically for both.
func TestForeignAndMissingOverrideTargetsAreIndistinguishable(t *testing.T) {
	s, _, b := ledgerServer(t)

	for _, probe := range []struct {
		name string
		body []byte
	}{
		{"valid body", []byte(`{"override":"not_flip"}`)},
		{"clearing body", []byte(`{"override":null}`)},
		{"malformed JSON", []byte(`{"override":`)},
		{"unknown field", []byte(`{"user_id":"whoever"}`)},
		{"invalid value", []byte(`{"override":"bogus"}`)},
		{"oversized body", oversizedOverrideBody()},
	} {
		t.Run(probe.name, func(t *testing.T) {
			foreign := b.putCSRF(charPath(ledgerOwnerB, "/overrides/a-only"), probe.body)
			missing := b.putCSRF(charPath(ledgerOwnerB, "/overrides/never-existed"), probe.body)
			if foreign.Code != http.StatusNotFound || missing.Code != http.StatusNotFound {
				t.Fatalf("foreign = %d %s; missing = %d %s; want 404 for both",
					foreign.Code, foreign.Body.String(), missing.Code, missing.Body.String())
			}
			if foreign.Body.String() != missing.Body.String() {
				t.Errorf("foreign body %q differs from missing body %q -- the pair is a membership oracle",
					foreign.Body.String(), missing.Body.String())
			}
			if body := foreign.Body.String(); strings.Contains(body, "a-only") {
				t.Errorf("404 body echoes the probed uuid: %s", body)
			}
		})
	}

	// Nothing was written anywhere -- not against A's row, not as an
	// orphan row of B's own naming the uuid it was refused.
	db := openJournalFile(t, s.journalPath)
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM flip_overrides`).Scan(&count); err != nil {
		t.Fatalf("count overrides: %v", err)
	}
	if count != 0 {
		t.Errorf("refused probes wrote %d flip_overrides rows, want 0", count)
	}
}

// oversizedOverrideBody is a syntactically valid override object padded past
// maxOverrideBodyBytes, so the cap -- not the grammar -- is what refuses it.
func oversizedOverrideBody() []byte {
	var b bytes.Buffer
	b.WriteString(`{"override":"not_flip","pad":"`)
	b.Write(bytes.Repeat([]byte("x"), maxOverrideBodyBytes+1024))
	b.WriteString(`"}`)
	return b.Bytes()
}

// oversizedOverrideBodyTrailingWhitespace is a COMPLETE, otherwise valid
// override object followed by enough trailing whitespace to exceed
// maxOverrideBodyBytes. decodeOverrideBody's second Decode call -- the one
// checking for a stray value after the object -- is what reads that
// whitespace, so it is the one that must map http.MaxBytesError to 413
// rather than folding it into the "trailing JSON value" 422.
func oversizedOverrideBodyTrailingWhitespace() []byte {
	var b bytes.Buffer
	b.WriteString(`{"override":"not_flip"}`)
	b.Write(bytes.Repeat([]byte(" "), maxOverrideBodyBytes+1024))
	return b.Bytes()
}

// TestDecodeOverrideBodyTrailingWhitespaceOverCapIs413 unit-tests
// decodeOverrideBody directly against the same http.MaxBytesReader-capped
// body the handler installs, isolating the second Decode call (the
// trailing-value check) from routing, ownership and rate-limit concerns.
func TestDecodeOverrideBodyTrailingWhitespaceOverCapIs413(t *testing.T) {
	body := oversizedOverrideBodyTrailingWhitespace()
	req := httptest.NewRequest(http.MethodPut, charPath(testOwnerID, "/overrides/x"), bytes.NewReader(body))
	rr := httptest.NewRecorder()
	req.Body = http.MaxBytesReader(rr, req.Body, maxOverrideBodyBytes)

	_, status, detail := decodeOverrideBody(req)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413: %s", status, detail)
	}
}

// TestOverrideBodyGrammarIsExact walks every way the one-field body can be
// wrong. All of them are 422 against a target the caller genuinely owns --
// which is the only situation in which body validation runs at all.
func TestOverrideBodyGrammarIsExact(t *testing.T) {
	_, a, _ := ledgerServer(t)

	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"absent field", []byte(`{}`)},
		{"unknown field only", []byte(`{"flip":"not_flip"}`)},
		{"extra field alongside", []byte(`{"override":"not_flip","user_id":"someone-else"}`)},
		{"duplicate override field", []byte(`{"override":"not_flip","override":"force_flip"}`)},
		{"authority field", []byte(`{"override":"not_flip","owner":"someone-else"}`)},
		{"wrong value", []byte(`{"override":"bogus"}`)},
		{"wrong case", []byte(`{"override":"NOT_FLIP"}`)},
		{"numeric value", []byte(`{"override":1}`)},
		{"boolean value", []byte(`{"override":true}`)},
		{"object value", []byte(`{"override":{"value":"not_flip"}}`)},
		{"array value", []byte(`{"override":["not_flip"]}`)},
		{"array body", []byte(`[{"override":"not_flip"}]`)},
		{"bare string body", []byte(`"not_flip"`)},
		{"empty body", []byte(``)},
		{"trailing JSON value", []byte(`{"override":"not_flip"}{"override":"force_flip"}`)},
		{"malformed JSON", []byte(`{"override":`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := a.putCSRF(charPath(ledgerOwnerA, "/overrides/shared-1"), tc.body)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422: %s", rr.Code, rr.Body.String())
			}
			if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "invalid_fields" {
				t.Errorf("code = %q, want invalid_fields", got)
			}
		})
	}

	// None of them changed anything.
	if row := rowByUUID(ledgerRows(t, a, ledgerOwnerA), "shared-1"); row["override"] != nil {
		t.Errorf("an invalid body still set override = %#v", row["override"])
	}
}

func TestOverrideRejectsQueryParametersAndOversizedBodies(t *testing.T) {
	_, a, _ := ledgerServer(t)

	rr := a.putCSRF(charPath(ledgerOwnerA, "/overrides/shared-1?user_id=")+string(ledgerOwnerB), []byte(`{"override":"not_flip"}`))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query parameter = %d, want 422: %s", rr.Code, rr.Body.String())
	}

	rr = a.putCSRF(charPath(ledgerOwnerA, "/overrides/shared-1"), oversizedOverrideBody())
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413: %s", rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "payload_too_large" {
		t.Errorf("code = %q, want payload_too_large", got)
	}
	if row := rowByUUID(ledgerRows(t, a, ledgerOwnerA), "shared-1"); row["override"] != nil {
		t.Errorf("a refused oversized body still wrote override = %#v", row["override"])
	}

	// A valid object followed by trailing whitespace that pushes the body
	// past the cap must still be 413, not the 422 "trailing JSON value"
	// grammar violation -- the cap, not the grammar, is why it's refused.
	rr = a.putCSRF(charPath(ledgerOwnerA, "/overrides/shared-1"), oversizedOverrideBodyTrailingWhitespace())
	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized trailing whitespace = %d, want 413: %s", rr.Code, rr.Body.String())
	}
	if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "payload_too_large" {
		t.Errorf("code = %q, want payload_too_large", got)
	}
	if row := rowByUUID(ledgerRows(t, a, ledgerOwnerA), "shared-1"); row["override"] != nil {
		t.Errorf("a refused oversized trailing whitespace still wrote override = %#v", row["override"])
	}
}

// TestOverrideRequiresCSRF covers the three ways a cross-site attempt can
// present itself: no token at all, a syntactically plausible but forged
// token, and a genuine token minted in an INDEPENDENT cookie jar (the
// attacker's own visit to /api/auth/csrf), replayed against this session.
func TestOverrideRequiresCSRF(t *testing.T) {
	s, a, _ := ledgerServer(t)

	t.Run("no token", func(t *testing.T) {
		rr := a.do(http.MethodPut, charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`), nil)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("forged token", func(t *testing.T) {
		rr := a.do(http.MethodPut, charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`),
			map[string]string{"X-CSRF-Token": "not-a-real-token"})
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("token from an independent cookie jar", func(t *testing.T) {
		attacker := newAuthClient(t, s)
		stolen := attacker.csrfToken()
		rr := a.do(http.MethodPut, charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`),
			map[string]string{"X-CSRF-Token": stolen})
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403: %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("hostile origin", func(t *testing.T) {
		token := a.csrfToken()
		rr := a.do(http.MethodPut, charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`),
			map[string]string{"X-CSRF-Token": token, "Origin": "https://attacker.example.net"})
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403: %s", rr.Code, rr.Body.String())
		}
	})

	// A legitimate same-origin flow still succeeds, and nothing above wrote.
	if row := rowByUUID(ledgerRows(t, a, ledgerOwnerA), "shared-1"); row["override"] != nil {
		t.Fatalf("a CSRF-refused request wrote override = %#v", row["override"])
	}
	if rr := a.putCSRF(charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`)); rr.Code != http.StatusOK {
		t.Fatalf("legitimate same-origin flow = %d: %s", rr.Code, rr.Body.String())
	}
}

// TestOverrideIsRateLimitedPerAccount pins that the shared authenticated
// mutation limiter (limits.go, 30/minute/Account) covers this write too,
// with the Retry-After api.md requires.
func TestOverrideIsRateLimitedPerAccount(t *testing.T) {
	_, a, b := ledgerServer(t)

	var last *httptest.ResponseRecorder
	for i := 0; i < accountLimiterConfig.Burst+1; i++ {
		last = a.putCSRF(charPath(ledgerOwnerA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`))
	}
	if last.Code != http.StatusTooManyRequests {
		t.Fatalf("request %d = %d, want 429: %s", accountLimiterConfig.Burst+1, last.Code, last.Body.String())
	}
	if got := decode[errorBody](t, last.Body.Bytes()).Code; got != "rate_limited" {
		t.Errorf("code = %q, want rate_limited", got)
	}
	if last.Header().Get("Retry-After") == "" {
		t.Error("429 response carries no Retry-After header")
	}

	// The limiter is keyed by Account, so the other operator is unaffected.
	if rr := b.putCSRF(charPath(ledgerOwnerB, "/overrides/shared-1"), []byte(`{"override":"force_flip"}`)); rr.Code != http.StatusOK {
		t.Errorf("B's write while A is limited = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}
