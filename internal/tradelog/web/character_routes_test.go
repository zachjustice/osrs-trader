package web

// character_routes_test.go pins how every Portfolio route under
// /api/characters/{character_id} resolves its target: the Principal, then
// its Account, then a Character that Account owns, and only then the
// request's query, path records and body. Both Accounts hold the same Offer
// UUID and item ids, so a route that resolved the wrong Portfolio would answer
// with the other Account's numbers.

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// characterRoute is one Portfolio route as a suffix of
// /api/characters/{character_id}. plugin routes take only a Plugin bearer;
// the rest are reached with the Browser session.
type characterRoute struct {
	name, method, suffix string
	plugin               bool
}

var characterRoutes = []characterRoute{
	{"recommendations", http.MethodPost, "/recommendations", false},
	{"quote", http.MethodGet, "/quote/101", false},
	{"decisions", http.MethodPost, "/decisions", false},
	{"offers", http.MethodGet, "/offers", false},
	{"offer upload", http.MethodPost, "/offers", true},
	{"observation upload", http.MethodPost, "/offer-observations", true},
	{"slots", http.MethodGet, "/slots", true},
	{"last buy", http.MethodGet, "/last-buy/101", false},
	{"flips", http.MethodGet, "/flips", false},
	{"override", http.MethodPut, "/overrides/shared", false},
	{"timeseries", http.MethodGet, "/timeseries", false},
	{"history", http.MethodGet, "/history", false},
	{"top items", http.MethodGet, "/top-items", false},
}

// characterRouteFixture is newRecFixture with a published Market Snapshot,
// one shared Offer UUID in each Account, and a Plugin bearer for A.
type characterRouteFixture struct {
	*recFixture
	tokenA string
}

func newCharacterRouteFixture(t *testing.T) *characterRouteFixture {
	t.Helper()
	f := newRecFixture(t)
	f.tick(t)
	seedOffersFor(t, f.s, recOwnerA, offerRecord("shared", true, 100, 10, "BOUGHT", i64(1_000_000), recFree, "free"))
	seedOffersFor(t, f.s, recOwnerB, offerRecord("shared", true, 900, 10, "BOUGHT", i64(1_000_000), recFree, "free"))
	return &characterRouteFixture{recFixture: f, tokenA: issuePluginBearer(t, f.s, f.a, "")}
}

// send calls route as Account A against characterID with query (including its
// "?") and body, carrying whatever credential, CSRF token and headers the
// route requires of a well-formed request.
func (f *characterRouteFixture) send(t *testing.T, route characterRoute, characterID, query string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	path := "/api/characters/" + characterID + route.suffix + query
	if route.plugin {
		req := pluginRequest(route.method, path, body, f.tokenA)
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		f.s.SecureHandler().ServeHTTP(rr, req)
		return rr
	}
	headers := map[string]string{"Content-Type": "application/json"}
	if route.method != http.MethodGet {
		headers["X-CSRF-Token"] = csrfFor(t, f.a)
	}
	if route.suffix == "/recommendations" {
		headers[idempotencyKeyHeader] = uuid.NewString()
	}
	return f.a.do(route.method, path, body, headers)
}

// TestCharacterRoutesAnswerOneNotFoundForAnyCharacterTheAccountDoesNotOwn
// sends each route a query and body it would refuse. Under A's own Character
// the route refuses them; under an unknown id, B's Character or a malformed id
// it answers the same 404 byte for byte, so the Character was resolved before
// anything else in the request was read and cannot be probed.
func TestCharacterRoutesAnswerOneNotFoundForAnyCharacterTheAccountDoesNotOwn(t *testing.T) {
	f := newCharacterRouteFixture(t)
	const junkQuery = "?bogus=1"
	for _, route := range characterRoutes {
		t.Run(route.name, func(t *testing.T) {
			var junkBody []byte
			if route.method != http.MethodGet {
				junkBody = []byte(`{"bogus":true}`)
			}
			if rr := f.send(t, route, characterOf(recOwnerA), junkQuery, junkBody); rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("own Character with a refused request = %d, want 422: %s", rr.Code, rr.Body.String())
			}

			var first string
			for _, id := range []string{uuid.NewString(), characterOf(recOwnerB), "not-a-character"} {
				rr := f.send(t, route, id, junkQuery, junkBody)
				if rr.Code != http.StatusNotFound {
					t.Fatalf("Character %q = %d, want 404: %s", id, rr.Code, rr.Body.String())
				}
				if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "not_found" {
					t.Errorf("Character %q code = %q, want not_found", id, code)
				}
				if strings.Contains(rr.Body.String(), id) {
					t.Errorf("Character %q: the 404 echoes the probed id: %s", id, rr.Body.String())
				}
				if first == "" {
					first = rr.Body.String()
				} else if rr.Body.String() != first {
					t.Errorf("Character %q body %q differs from %q -- the pair is an ownership oracle", id, rr.Body.String(), first)
				}
			}
		})
	}

	// None of the refused writes reached B's Portfolio.
	b := openJournal(t, f.s.journalPath)
	scoped, err := b.ForUser(recOwnerB)
	if err != nil {
		t.Fatal(err)
	}
	if overrides, err := scoped.Portfolio().Overrides().AllOverrides(); err != nil || len(overrides) != 0 {
		t.Errorf("B's overrides = %v (%v), want none", overrides, err)
	}
	if n := countRows(t, f.s.journalPath, "recommendations"); n != 0 {
		t.Errorf("%d Recommendations saved by refused requests, want 0", n)
	}
}

func TestScopedWritesResolveCharacterBeforeOversizedBody(t *testing.T) {
	f := newCharacterRouteFixture(t)
	for _, route := range []struct {
		name, suffix string
		limit        int
	}{
		{"decisions", "/decisions", maxDecisionsBodyBytes},
		{"recommendations", "/recommendations", maxRecommendationsBodyBytes},
	} {
		for _, credential := range []string{"browser", "plugin"} {
			for _, chunked := range []bool{false, true} {
				name := route.name + "/" + credential + "/known-length"
				if chunked {
					name = route.name + "/" + credential + "/chunked"
				}
				t.Run(name, func(t *testing.T) {
					body := strings.Repeat("x", route.limit+1)
					send := func(characterID string) *httptest.ResponseRecorder {
						req := httptest.NewRequest(http.MethodPost, "/api/characters/"+characterID+route.suffix, strings.NewReader(body))
						if chunked {
							req.ContentLength = -1
							req.TransferEncoding = []string{"chunked"}
						}
						req.Host = "example.com"
						req.TLS = &tls.ConnectionState{}
						req.Header.Set("Referer", "https://example.com/")
						req.Header.Set("Content-Type", "application/json")
						if credential == "plugin" {
							req.Header.Set("Authorization", "Bearer "+f.tokenA)
						} else {
							req.Header.Set("X-CSRF-Token", csrfFor(t, f.a))
							for _, cookie := range f.a.cookies {
								req.AddCookie(cookie)
							}
						}
						rr := httptest.NewRecorder()
						f.s.SecureHandler().ServeHTTP(rr, req)
						return rr
					}

					if rr := send(characterOf(recOwnerA)); rr.Code != http.StatusRequestEntityTooLarge {
						t.Fatalf("owned Character = %d, want 413: %s", rr.Code, rr.Body.String())
					}
					var notFound string
					for _, id := range []string{uuid.NewString(), characterOf(recOwnerB)} {
						rr := send(id)
						if rr.Code != http.StatusNotFound {
							t.Fatalf("Character %q = %d, want 404: %s", id, rr.Code, rr.Body.String())
						}
						if code := decode[errorBody](t, rr.Body.Bytes()).Code; code != "not_found" {
							t.Errorf("Character %q code = %q, want not_found", id, code)
						}
						if notFound == "" {
							notFound = rr.Body.String()
						} else if rr.Body.String() != notFound {
							t.Errorf("unknown and foreign Character responses differ: %q vs %q", notFound, rr.Body.String())
						}
					}
				})
			}
		}
	}
}

// TestCharacterRoutesNameTheCharacterTheyAnswerFor holds every response that
// carries Portfolio data or acknowledges an upload to the Character its path
// named, and to that Character's own numbers.
func TestCharacterRoutesNameTheCharacterTheyAnswerFor(t *testing.T) {
	f := newCharacterRouteFixture(t)
	own := characterOf(recOwnerA)
	rec := decodeRecs(t, f.send(t, characterRoutes[0], own, "", []byte(`{"active_offers":[],"gold":5000000,"slots":3}`)))
	if len(rec.Items) == 0 {
		t.Fatal("fixture Recommendation returned no items")
	}
	valid := map[string]struct {
		query string
		body  string
	}{
		"recommendations":    {"", `{"active_offers":[],"gold":5000000,"slots":3}`},
		"quote":              {"?horizon=30&gold=1000000&slots=1&active_offers=[]", ""},
		"decisions":          {"", decisionJSON("named-1", rec.RecommendationID, rec.Items[0], "skip")},
		"offers":             {"", ""},
		"offer upload":       {"", parentUploadBody(parentJSON("uploaded", "BUYING", 0))},
		"observation upload": {"", `{"batch_id":"b","sent_at_ms":1,"offers":[],"observations":[]}`},
		"slots":              {"", ""},
		"last buy":           {"", ""},
		"flips":              {"", ""},
		"override":           {"", `{"override":"not_flip"}`},
		"timeseries":         {"?tz=UTC", ""},
		"history":            {"", ""},
		"top items":          {"", ""},
	}
	for _, route := range characterRoutes {
		t.Run(route.name, func(t *testing.T) {
			req := valid[route.name]
			var body []byte
			if req.body != "" {
				body = []byte(req.body)
			}
			rr := f.send(t, route, own, req.query, body)
			if rr.Code != http.StatusOK {
				t.Fatalf("= %d, want 200: %s", rr.Code, rr.Body.String())
			}
			var got struct {
				CharacterID *string `json:"character_id"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || got.CharacterID == nil || *got.CharacterID != own {
				t.Errorf("character_id = %v (%v), want the path's %s: %s", got.CharacterID, err, own, rr.Body.String())
			}
		})
	}

	// The last buy is A's 100, not B's 900 on the same item and UUID.
	lastBuy := decode[lastBuyResponse](t, f.send(t, characterRoutes[7], own, "", nil).Body.Bytes())
	if lastBuy.LastBuyPrice == nil || *lastBuy.LastBuyPrice != 100 {
		t.Errorf("last buy = %v, want A's own 100", lastBuy.LastBuyPrice)
	}
}

// TestNoBodyMemberSelectsAnotherCharacter: a write naming a Character in its
// body is refused by its closed grammar, so only the path ever selects one.
func TestNoBodyMemberSelectsAnotherCharacter(t *testing.T) {
	f := newCharacterRouteFixture(t)
	foreign := `"character_id":"` + characterOf(recOwnerB) + `"`
	for _, tc := range []struct {
		route characterRoute
		body  string
	}{
		{characterRoutes[0], `{"active_offers":[],"gold":5000000,"slots":3,` + foreign + `}`},
		{characterRoutes[4], `{"offers":[],` + foreign + `}`},
		{characterRoutes[5], `{"batch_id":"b","sent_at_ms":1,"offers":[],"observations":[],` + foreign + `}`},
		{characterRoutes[9], `{"override":"not_flip",` + foreign + `}`},
	} {
		if rr := f.send(t, tc.route, characterOf(recOwnerA), "", []byte(tc.body)); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s with a body Character = %d, want 422: %s", tc.route.name, rr.Code, rr.Body.String())
		}
	}
}

// TestUnscopedPortfolioRoutesKeepServingTheAccount covers the aliases the
// current Plugin build still calls: same Portfolio, the shapes they always
// had, and no character_id.
func TestUnscopedPortfolioRoutesKeepServingTheAccount(t *testing.T) {
	f := newCharacterRouteFixture(t)
	scoped := decode[characterOffersBody](t, f.send(t, characterRoutes[3], characterOf(recOwnerA), "", nil).Body.Bytes()).Offers
	rr := f.a.do(http.MethodGet, "/api/offers", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/offers = %d: %s", rr.Code, rr.Body.String())
	}
	unscoped := decode[[]map[string]any](t, rr.Body.Bytes())
	uuids := func(rows []map[string]any) []string {
		var out []string
		for _, row := range rows {
			out = append(out, row["uuid"].(string))
		}
		slices.Sort(out)
		return out
	}
	if !slices.Equal(uuids(unscoped), uuids(scoped)) || len(unscoped) != 1 {
		t.Errorf("unscoped offers = %v, want the Character's %v", uuids(unscoped), uuids(scoped))
	}

	upload := httptest.NewRecorder()
	req := pluginRequest(http.MethodPost, "/api/offers", []byte(parentUploadBody(parentJSON("legacy", "BUYING", 0))), f.tokenA)
	req.Header.Set("Content-Type", "application/json")
	f.s.SecureHandler().ServeHTTP(upload, req)
	if upload.Code != http.StatusOK || upload.Body.String() != `{"accepted":1,"unresolved":0}`+"\n" {
		t.Errorf("POST /api/offers = %d %q, want the unnamed acknowledgement", upload.Code, upload.Body.String())
	}
	lastBuy := f.a.do(http.MethodGet, "/api/last-buy/101", nil, nil)
	if lastBuy.Code != http.StatusOK || strings.Contains(lastBuy.Body.String(), "character_id") {
		t.Errorf("GET /api/last-buy/101 = %d %s, want 200 without character_id", lastBuy.Code, lastBuy.Body.String())
	}
}
