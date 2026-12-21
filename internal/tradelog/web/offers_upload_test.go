package web

// offers_upload_test.go is POST /api/offers: the strict
// normalized Parent grammar, the monotonic merge across Linked devices and
// Accounts, the shared upload budgets, and the refusal of the removed
// pre-login array shape.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/ratelimit"
)

// parentJSON is one valid normalized Parent; overrides replace or add fields.
func parentJSON(uuid, state string, filled int64, overrides ...map[string]any) map[string]any {
	p := map[string]any{
		"uuid": uuid, "origin": "posted", "item_id": 561, "item_name": "Nature rune",
		"is_buy": true, "price": 145, "qty_filled": filled, "qty_total": 100,
		"slot": nil, "state": state, "completed_at_ms": nil, "posted_at_ms": nil,
	}
	for _, o := range overrides {
		for k, v := range o {
			p[k] = v
		}
	}
	return p
}

func parentUploadBody(parents ...map[string]any) string {
	if parents == nil {
		parents = []map[string]any{}
	}
	b, err := json.Marshal(map[string]any{"offers": parents})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func resetUploadBudgets(s *Server) {
	s.limits.uploadDevice = ratelimit.NewRegistry(uploadDeviceLimiterConfig)
	s.limits.uploadAccount = ratelimit.NewRegistry(uploadAccountLimiterConfig)
}

func uploadAsPlugin(s *Server, token, body string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, bearerChar(token, "/offers"), []byte(body), token))
	return rr
}

type uploadCounts struct {
	Accepted   int `json:"accepted"`
	Unresolved int `json:"unresolved"`
}

func mustUpload(t *testing.T, s *Server, token string, parents ...map[string]any) uploadCounts {
	t.Helper()
	rr := uploadAsPlugin(s, token, parentUploadBody(parents...))
	if rr.Code != http.StatusOK {
		t.Fatalf("upload = %d: %s", rr.Code, rr.Body.String())
	}
	return decode[uploadCounts](t, rr.Body.Bytes())
}

// uploadFixture is one verified Account with two Linked devices.
func uploadFixture(t *testing.T, s *Server, owner auth.UserID, email string) (client *authClient, tokenA, tokenB string) {
	t.Helper()
	seedCredential(t, s.journalPath, owner, email, authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, owner)
	client = loginAs(t, s, email)
	return client, issuePluginBearer(t, s, client, ""), issuePluginBearer(t, s, client, "")
}

func uploadedRows(t *testing.T, c *authClient) map[string]map[string]any {
	t.Helper()
	rows := decode[characterOffersBody](t, c.do(http.MethodGet, c.char("/offers"), nil, nil).Body.Bytes()).Offers
	out := map[string]map[string]any{}
	for _, r := range rows {
		delete(r, "imported_at_ms")
		out[r["uuid"].(string)] = r
	}
	return out
}

func TestOfferUploadRejectsMalformedBodiesWithNoWrites(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "11111111-1111-4111-8111-111111111111", "upload-validation@example.com")

	good := parentJSON("v1", "BUYING", 0)
	without := func(field string) map[string]any {
		p := parentJSON("v1", "BUYING", 0)
		delete(p, field)
		return p
	}
	many := make([]map[string]any, 1001)
	for i := range many {
		many[i] = parentJSON("m"+strconv.Itoa(i), "BUYING", 0)
	}
	cases := map[string]struct {
		body   string
		status int
	}{
		"legacy shipped array":     {`[{"id":561,"name":"Nature rune","offer":{"uuid":"v1","b":true,"p":145,"cQIT":100,"tQIT":100,"st":"BOUGHT","t":1}}]`, 422},
		"bare array":               {`[]`, 422},
		"empty object":             {`{}`, 422},
		"null offers":              {`{"offers":null}`, 422},
		"offers not array":         {`{"offers":{}}`, 422},
		"extra envelope field":     {`{"offers":[],"batch_id":"x"}`, 422},
		"owner in envelope":        {`{"offers":[],"user_id":"someone"}`, 422},
		"duplicate envelope field": {`{"offers":[],"offers":[]}`, 422},
		"trailing value":           {parentUploadBody() + `{}`, 422},
		"owner in parent":          {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"user_id": "x"})), 422},
		"device in parent":         {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"device_id": "x"})), 422},
		"alias field":              {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"cQIT": 1})), 422},
		"abbreviated parent":       {`{"offers":[{"uuid":"v1","b":true}]}`, 422},
		"missing uuid":             {parentUploadBody(without("uuid")), 422},
		"missing origin":           {parentUploadBody(without("origin")), 422},
		"missing slot":             {parentUploadBody(without("slot")), 422},
		"missing posted":           {parentUploadBody(without("posted_at_ms")), 422},
		"bad origin":               {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"origin": "magic"})), 422},
		"bad state":                {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"state": "WHAT"})), 422},
		"buy with sell state":      {parentUploadBody(parentJSON("v1", "SOLD", 0)), 422},
		"sell with buy state":      {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"is_buy": false})), 422},
		"empty uuid":               {parentUploadBody(parentJSON("", "BUYING", 0)), 422},
		"negative price":           {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"price": -1})), 422},
		"fractional price":         {strings.Replace(parentUploadBody(good), `"price":145`, `"price":145.5`, 1), 422},
		"string quantity":          {strings.Replace(parentUploadBody(good), `"qty_total":100`, `"qty_total":"100"`, 1), 422},
		"null item id":             {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"item_id": nil})), 422},
		"fill over total":          {parentUploadBody(parentJSON("v1", "BUYING", 101)), 422},
		"short-filled BOUGHT":      {parentUploadBody(parentJSON("v1", "BOUGHT", 99)), 422},
		"open with completion":     {parentUploadBody(parentJSON("v1", "BUYING", 5, map[string]any{"completed_at_ms": 2000})), 422},
		"negative fill":            {parentUploadBody(parentJSON("v1", "BUYING", -1)), 422},
		"slot out of range":        {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"slot": 8})), 422},
		"negative spent":           {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"spent": -5})), 422},
		"negative posted":          {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"posted_at_ms": -5})), 422},
		"valid then invalid":       {parentUploadBody(good, parentJSON("v2", "BUYING", 999)), 422},
		"unsafe integer":           {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"posted_at_ms": int64(1) << 53})), 422},
		"long uuid":                {parentUploadBody(parentJSON(strings.Repeat("u", 129), "BUYING", 0)), 422},
		"long item name":           {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"item_name": strings.Repeat("n", 257)})), 422},
		"1001 parents":             {parentUploadBody(many...), 422},
		"over 1 MiB":               {parentUploadBody(parentJSON("v1", "BUYING", 0, map[string]any{"item_name": strings.Repeat("x", 1<<20)})), 413},
	}
	for name, c := range cases {
		resetUploadBudgets(s) // validation, not budget, is under test here
		rr := uploadAsPlugin(s, token, c.body)
		if rr.Code != c.status {
			t.Errorf("%s: status = %d, want %d: %.200s", name, rr.Code, c.status, rr.Body.String())
		}
	}

	resetUploadBudgets(s)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, bearerChar(token, "/offers?user_id=x"), []byte(parentUploadBody(good)), token))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query string: status = %d, want 422", rr.Code)
	}
	if rows := uploadedRows(t, client); len(rows) != 0 {
		t.Fatalf("rejected uploads wrote %v", rows)
	}
}

func TestOfferUploadMergesAcrossDevicesAndKeepsAccountsApart(t *testing.T) {
	s := secureTestServer(t)
	clientA, a1, a2 := uploadFixture(t, s, "22222222-2222-4222-8222-222222222222", "upload-a@example.com")
	clientB, b1, _ := uploadFixture(t, s, "33333333-3333-4333-8333-333333333333", "upload-b@example.com")

	// The same uuid on two Accounts is two Offers.
	mustUpload(t, s, a1, parentJSON("shared", "BUYING", 10))
	mustUpload(t, s, b1, parentJSON("shared", "BUYING", 70, map[string]any{"price": 200}))

	// Account A: device 2 advances what device 1 established.
	if got := mustUpload(t, s, a2, parentJSON("shared", "BUYING", 40, map[string]any{"spent": 5800, "slot": 2})); got != (uploadCounts{Accepted: 1}) {
		t.Fatalf("advance counts = %+v", got)
	}
	// Device 1 later delivers a stale view: accepted, no effect.
	if got := mustUpload(t, s, a1, parentJSON("shared", "BUYING", 20)); got != (uploadCounts{Accepted: 1}) {
		t.Fatalf("stale counts = %+v", got)
	}
	// Contradictory identity and contradictory terminal are reported, not applied.
	mustUpload(t, s, a1, parentJSON("shared", "BOUGHT", 100, map[string]any{"completed_at_ms": 900, "slot": 2}))
	if got := mustUpload(t, s, a2,
		parentJSON("shared", "BUYING", 100, map[string]any{"price": 999}),
		parentJSON("shared", "CANCELLED_BUY", 100),
		parentJSON("shared", "BUYING", 55),
	); got != (uploadCounts{Accepted: 1, Unresolved: 2}) {
		t.Fatalf("contradiction counts = %+v", got)
	}

	rowA := uploadedRows(t, clientA)["shared"]
	if rowA["state"] != "BOUGHT" || rowA["qty_filled"] != float64(100) || rowA["price"] != float64(145) ||
		rowA["completed_at_ms"] != float64(900) || rowA["slot"] != float64(2) || rowA["spent"] != float64(5800) {
		t.Errorf("Account A offer = %v", rowA)
	}
	rowB := uploadedRows(t, clientB)["shared"]
	if rowB["qty_filled"] != float64(70) || rowB["price"] != float64(200) || rowB["state"] != "BUYING" {
		t.Errorf("Account B offer = %v, want untouched by Account A's uploads", rowB)
	}
}

func TestOfferUploadResultIsIndependentOfDeliveryOrder(t *testing.T) {
	s := secureTestServer(t)
	clientA, a1, a2 := uploadFixture(t, s, "44444444-4444-4444-8444-444444444444", "order-a@example.com")
	clientB, b1, b2 := uploadFixture(t, s, "55555555-5555-4555-8555-555555555555", "order-b@example.com")

	posted := parentJSON("o", "BUYING", 0, map[string]any{"posted_at_ms": 100, "slot": 1})
	mid := parentJSON("o", "BUYING", 30, map[string]any{"spent": 4350})
	done := parentJSON("o", "BOUGHT", 100, map[string]any{"spent": 14500, "completed_at_ms": 900})

	mustUpload(t, s, a1, posted)
	mustUpload(t, s, a2, mid)
	mustUpload(t, s, a1, done)

	mustUpload(t, s, b2, done)
	mustUpload(t, s, b1, mid)
	mustUpload(t, s, b2, posted)

	rowsA, rowsB := uploadedRows(t, clientA), uploadedRows(t, clientB)
	if a, b := rowsA["o"], rowsB["o"]; len(a) == 0 || !jsonEqual(a, b) {
		t.Fatalf("order changed the Offer:\n A=%v\n B=%v", a, b)
	}
	if rowsA["o"]["state"] != "BOUGHT" || rowsA["o"]["posted_at_ms"] != float64(100) {
		t.Errorf("merged offer = %v", rowsA["o"])
	}
}

func jsonEqual(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// fixturePosting is the shared contract fixture's Parent restated as a
// freshly posted Offer: its own identity, posting time and Slot, nothing filled.
func fixturePosting(t *testing.T, uuid string, slot any) map[string]any {
	t.Helper()
	var body struct{ Offers []map[string]any }
	if err := json.Unmarshal([]byte(pluginContractFixture(t, "offer-upload-request.json")), &body); err != nil || len(body.Offers) != 1 {
		t.Fatalf("contract fixture: %v %v", err, body.Offers)
	}
	p := body.Offers[0]
	p["uuid"], p["origin"], p["slot"], p["qty_filled"], p["posted_at_ms"] = uuid, "posted", slot, 0, 1765432100123
	return p
}

func TestOfferUploadStoresAZeroFillInSlotZeroAndRefusesAnUnknownQuantity(t *testing.T) {
	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "12121212-1212-4212-8212-121212121212", "zero-slot@example.com")

	if got := mustUpload(t, s, token, fixturePosting(t, "posted-slot-zero", 0)); got != (uploadCounts{Accepted: 1}) {
		t.Fatalf("slot zero counts = %+v", got)
	}
	// A Slot the plugin genuinely does not know stays a valid null.
	if got := mustUpload(t, s, token, fixturePosting(t, "posted-slot-unknown", nil)); got != (uploadCounts{Accepted: 1}) {
		t.Fatalf("unknown slot counts = %+v", got)
	}
	rows := uploadedRows(t, client)
	want := func(uuid string, slot any) map[string]any {
		return map[string]any{
			"uuid": uuid, "item_id": float64(554), "item_name": "Fire rune", "is_buy": true, "price": float64(5),
			"qty_filled": float64(0), "qty_total": float64(10), "slot": slot, "state": "BUYING",
			"completed_at_ms": nil, "posted_at_ms": float64(1765432100123), "spent": nil, "override": nil,
		}
	}
	for uuid, slot := range map[string]any{"posted-slot-zero": float64(0), "posted-slot-unknown": nil} {
		if !reflect.DeepEqual(rows[uuid], want(uuid, slot)) {
			t.Errorf("stored %s = %v, want %v", uuid, rows[uuid], want(uuid, slot))
		}
	}

	// Zero fills and an unknown fill count differ; neither quantity may be guessed.
	for _, field := range []string{"qty_filled", "qty_total"} {
		missing := fixturePosting(t, "missing-"+field, 0)
		delete(missing, field)
		null := fixturePosting(t, "null-"+field, 0)
		null[field] = nil
		for _, p := range []map[string]any{missing, null} {
			resetUploadBudgets(s)
			if rr := uploadAsPlugin(s, token, parentUploadBody(p)); rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("%s: status = %d, want 422: %s", p["uuid"], rr.Code, rr.Body.String())
			}
		}
	}
	if rows := uploadedRows(t, client); len(rows) != 2 {
		t.Errorf("refused quantities wrote rows: %v", rows)
	}
}

func TestOfferUploadRequiresOffersWriteScope(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("66666666-6666-4666-8666-666666666666")
	seedCredential(t, s.journalPath, owner, "scope@example.com", authTestPassword, "active", true)
	client := loginAs(t, s, "scope@example.com")
	readOnly := issuePluginBearer(t, s, client, "trades:read")
	if rr := uploadAsPlugin(s, readOnly, parentUploadBody()); rr.Code != http.StatusForbidden {
		t.Fatalf("trades:read upload = %d, want 403: %s", rr.Code, rr.Body.String())
	}
	if rr := uploadAsPlugin(s, "", parentUploadBody()); rr.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous upload = %d, want 401", rr.Code)
	}
}

func TestOfferUploadRefusesTheRemovedLegacyShape(t *testing.T) {
	legacy := `[{"id":561,"name":"Nature rune","offer":{"uuid":"legacy-1","b":true,"p":145,"cQIT":100,"tQIT":100,"st":"BOUGHT","t":1000000}}]`

	s := secureTestServer(t)
	client, token, _ := uploadFixture(t, s, "77777777-0000-4000-8000-777777777777", "legacy-reject@example.com")
	if rr := uploadAsPlugin(s, token, legacy); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("authenticated legacy upload = %d, want 422: %s", rr.Code, rr.Body.String())
	}
	if rows := uploadedRows(t, client); len(rows) != 0 {
		t.Fatalf("legacy shape wrote %v", rows)
	}

	// With no Plugin Principal the raw handler refuses rather than falling back
	// to any other reader, whatever the body.
	for _, path := range []string{client.char("/offers"), client.char("/offer-observations")} {
		rr := httptest.NewRecorder()
		s.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, path, strings.NewReader(legacy)))
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("POST %s with no Plugin Principal = %d, want 401: %s", path, rr.Code, rr.Body.String())
		}
	}
}

func TestOfferUploadsShareTheDeviceAndAccountBudgets(t *testing.T) {
	s := secureTestServer(t)
	_, token, other := uploadFixture(t, s, "88888888-8888-4888-8888-888888888888", "budget@example.com")

	// The per-device burst is shared with the observation route.
	for i := 0; i < 2; i++ {
		if rr := uploadAsPlugin(s, token, parentUploadBody()); rr.Code != http.StatusOK {
			t.Fatalf("upload %d = %d: %s", i, rr.Code, rr.Body.String())
		}
	}
	obs := `{"batch_id":"b","sent_at_ms":1,"offers":[],"observations":[]}`
	for i := 0; i < 2; i++ {
		rr := httptest.NewRecorder()
		s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, bearerChar(token, "/offer-observations"), []byte(obs), token))
		if rr.Code != http.StatusOK {
			t.Fatalf("observation upload %d = %d: %s", i, rr.Code, rr.Body.String())
		}
	}
	for i := 4; i < uploadDeviceLimiterConfig.Burst; i++ {
		if rr := uploadAsPlugin(s, token, parentUploadBody()); rr.Code != http.StatusOK {
			t.Fatalf("upload %d = %d: %s", i+1, rr.Code, rr.Body.String())
		}
	}
	rr := uploadAsPlugin(s, token, parentUploadBody())
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Fatalf("upload past burst = %d Retry-After=%q, want 429 with Retry-After", rr.Code, rr.Header().Get("Retry-After"))
	}
	rr = httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodPost, bearerChar(token, "/offer-observations"), []byte(obs), token))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("observation after exhausting the device budget = %d, want 429", rr.Code)
	}
	// Another device of the same Account has its own bucket.
	if rr := uploadAsPlugin(s, other, parentUploadBody()); rr.Code != http.StatusOK {
		t.Fatalf("second device = %d: %s", rr.Code, rr.Body.String())
	}
}

func TestOfferUploadAccountBudgetIsSharedAcrossDevices(t *testing.T) {
	s := secureTestServer(t)
	const owner = auth.UserID("99999999-9999-4999-8999-999999999999")
	seedCredential(t, s.journalPath, owner, "account-budget@example.com", authTestPassword, "active", true)
	seedCharacter(t, s.journalPath, owner)
	client := loginAs(t, s, "account-budget@example.com")

	// The production bucket refills one token a second, so a slow runner
	// could earn a 61st upload mid-test. Keep its burst and stop the refill
	// mattering: the test is about the burst being shared, not the rate.
	slowRefill := uploadAccountLimiterConfig
	slowRefill.Rate = rate.Every(time.Hour)
	s.limits.uploadAccount = ratelimit.NewRegistry(slowRefill)

	admitted, refused := 0, 0
	for d := 0; d < 17 && refused == 0; d++ {
		// Linking 17 devices from one address would trip the unrelated
		// per-address authorization budgets; only the upload budgets matter.
		s.limits.authorizeStart = ratelimit.NewRegistry(authorizeStartLimiterConfig)
		s.limits.tokenExchange = ratelimit.NewRegistry(tokenExchangeLimiterConfig)
		token := issuePluginBearer(t, s, client, "")
		for i := 0; i < 4; i++ {
			rr := uploadAsPlugin(s, token, parentUploadBody())
			switch rr.Code {
			case http.StatusOK:
				admitted++
			case http.StatusTooManyRequests:
				if rr.Header().Get("Retry-After") == "" {
					t.Fatal("429 without Retry-After")
				}
				refused++
			default:
				t.Fatalf("upload = %d: %s", rr.Code, rr.Body.String())
			}
			if refused > 0 {
				break
			}
		}
	}
	if refused == 0 || admitted != 60 {
		t.Fatalf("admitted %d uploads before the Account budget refused (refused=%d), want 60", admitted, refused)
	}
}
