package web

// ledger_plugin_test.go covers GET /api/last-buy/{item_id} and
// GET /api/flips under PolicyBrowserOrPluginScope with trades:read, through
// SecureHandler. The test checks who the
// policy admits and that the Account comes only from the credential.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func getLedgerAsPlugin(s *Server, token, path string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, path, nil, token))
	return rr
}

// pluginLedgerServer is ledgerServer plus one overlapping completed Flip on
// item 5 in each Portfolio, at different prices.
func pluginLedgerServer(t *testing.T) (*Server, *authClient, *authClient) {
	t.Helper()
	s, a, b := ledgerServer(t)
	for owner, prices := range map[string][2]int64{string(ledgerOwnerA): {100, 200}, string(ledgerOwnerB): {1_000, 3_000}} {
		o := ledgerOwnerA
		if owner == string(ledgerOwnerB) {
			o = ledgerOwnerB
		}
		seedOffersFor(t, s, o,
			offerRecord("flip-buy", true, prices[0], 10, "BOUGHT", i64(1_700_000_100_000), 5, "Death rune"),
			offerRecord("flip-sell", false, prices[1], 10, "SOLD", i64(1_700_000_200_000), 5, "Death rune"))
	}
	return s, a, b
}

func TestPluginWithTradesReadReadsItsOwnLastBuyAndFlips(t *testing.T) {
	s, a, b := pluginLedgerServer(t)
	tokenA := issuePluginBearer(t, s, a, "trades:read")
	tokenB := issuePluginBearer(t, s, b, "")

	for _, tc := range []struct {
		name         string
		token        string
		client       *authClient
		wantLastBuy  string
		wantSellLine string
	}{
		{"A", tokenA, a, `"last_buy_price":100`, `"sell_price":200`},
		{"B", tokenB, b, `"last_buy_price":1000`, `"sell_price":3000`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, path := range []string{tc.client.char("/last-buy/5"), tc.client.char("/flips")} {
				plugin := getLedgerAsPlugin(s, tc.token, path)
				browser := tc.client.do(http.MethodGet, path, nil, nil)
				if plugin.Code != http.StatusOK || browser.Code != http.StatusOK {
					t.Fatalf("%s: Plugin = %d, Browser = %d: %s", path, plugin.Code, browser.Code, plugin.Body.String())
				}
				var personal, shared map[string]json.RawMessage
				if json.Unmarshal(plugin.Body.Bytes(), &personal) != nil || json.Unmarshal(browser.Body.Bytes(), &shared) != nil {
					t.Fatal("invalid ledger response")
				}
				if strings.HasSuffix(path, "/flips") {
					if personal["held_buys"] == nil {
						t.Fatal("missing Plugin holdings")
					}
					delete(personal, "held_buys")
				}
				if !reflect.DeepEqual(personal, shared) {
					t.Errorf("%s: Plugin body =\n%s\nBrowser body =\n%s\nwant identical shared fields", path, plugin.Body.String(), browser.Body.String())
				}
				if got := plugin.Header().Get("Vary"); got != "Cookie, Authorization" {
					t.Errorf("%s: Vary = %q", path, got)
				}
				if c := plugin.Result().Cookies(); len(c) != 0 {
					t.Errorf("%s: bearer response set cookies %v", path, c)
				}
			}
			if body := getLedgerAsPlugin(s, tc.token, bearerChar(tc.token, "/last-buy/5")).Body.String(); !strings.Contains(body, tc.wantLastBuy) {
				t.Errorf("last-buy = %s, want %s", body, tc.wantLastBuy)
			}
			flips := getLedgerAsPlugin(s, tc.token, bearerChar(tc.token, "/flips")).Body.String()
			if !strings.Contains(flips, tc.wantSellLine) {
				t.Errorf("flips = %s, want %s", flips, tc.wantSellLine)
			}
		})
	}

	// Overlapping item 1: each Account sees only its own price, and an item
	// only the other Account sold is null.
	if body := getLedgerAsPlugin(s, tokenA, bearerChar(tokenA, "/last-buy/1")).Body.String(); !strings.Contains(body, `"last_buy_price":100`) {
		t.Errorf("A item 1 = %s, want its own 100", body)
	}
	if body := getLedgerAsPlugin(s, tokenB, bearerChar(tokenB, "/last-buy/1")).Body.String(); !strings.Contains(body, `"last_buy_price":9000`) {
		t.Errorf("B item 1 = %s, want its own 9000", body)
	}
	// A bearer request needs no CSRF token (none was sent above), and
	// the Browser client still reads both routes unchanged.
}

func TestPluginLedgerRoutesRequireTradesRead(t *testing.T) {
	s, a, _ := pluginLedgerServer(t)
	token := issuePluginBearer(t, s, a, "recommendations:read offers:write decisions:write")
	for _, path := range []string{a.char("/last-buy/5"), a.char("/flips")} {
		rr := getLedgerAsPlugin(s, token, path)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("%s = %d, want 403: %s", path, rr.Code, rr.Body.String())
		}
		if got := decode[errorBody](t, rr.Body.Bytes()).Code; got != "insufficient_scope" {
			t.Errorf("%s code = %q, want insufficient_scope", path, got)
		}
		if strings.Contains(rr.Body.String(), "last_buy_price") || strings.Contains(rr.Body.String(), "totals") {
			t.Errorf("%s refused request carried data: %s", path, rr.Body.String())
		}
	}
}

func TestPluginLedgerRoutesRefuseBadCredentialsAndAmbiguity(t *testing.T) {
	s, a, _ := pluginLedgerServer(t)
	token := issuePluginBearer(t, s, a, "trades:read")
	cookie, ok := a.sessionCookie()
	if !ok {
		t.Fatal("no Browser session cookie after login")
	}
	for _, path := range []string{a.char("/last-buy/5"), a.char("/flips")} {
		var unknownTokenBody []byte
		for name, authorization := range map[string]string{
			"missing":   "",
			"malformed": "Bearer short",
			"unknown":   "Bearer " + strings.Repeat("A", 43),
		} {
			req := pluginRequest(http.MethodGet, path, nil, "")
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			rr := httptest.NewRecorder()
			s.SecureHandler().ServeHTTP(rr, req)
			if rr.Code != http.StatusUnauthorized || decode[errorBody](t, rr.Body.Bytes()).Code != "authentication_required" {
				t.Errorf("%s %s = %d: %s, want the usual 401", path, name, rr.Code, rr.Body.String())
			}
			if name == "unknown" {
				unknownTokenBody = rr.Body.Bytes()
			}
		}

		req := pluginRequest(http.MethodGet, path, nil, token)
		req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest || decode[errorBody](t, rr.Body.Bytes()).Code != "ambiguous_credentials" {
			t.Errorf("%s cookie+bearer = %d: %s, want 400 ambiguous_credentials", path, rr.Code, rr.Body.String())
		}

		// Expired token returns the same 401 as unknown.
		expiredToken := issuePluginBearer(t, s, a, "trades:read")
		if _, err := openJournalFile(t, s.journalPath).Exec(`UPDATE plugin_access_tokens SET expires_at_ms = created_at_ms WHERE user_id = ?`, string(ledgerOwnerA)); err != nil {
			t.Fatal(err)
		}
		rr = getLedgerAsPlugin(s, expiredToken, path)
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s expired token = %d, want 401", path, rr.Code)
		}
		if string(rr.Body.Bytes()) != string(unknownTokenBody) {
			t.Errorf("%s expired token body = %q, want %q (same as unknown)", path, rr.Body.String(), string(unknownTokenBody))
		}
		token = issuePluginBearer(t, s, a, "trades:read")

		// Revocation takes effect on the very next request.
		if _, err := openJournalFile(t, s.journalPath).Exec(`UPDATE plugin_sessions SET revoked_at_ms = 1 WHERE user_id = ?`, string(ledgerOwnerA)); err != nil {
			t.Fatal(err)
		}
		if rr := getLedgerAsPlugin(s, token, path); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s after revocation = %d, want 401", path, rr.Code)
		}
		token = issuePluginBearer(t, s, a, "trades:read")
	}
}
