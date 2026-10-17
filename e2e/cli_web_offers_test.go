package e2e

// Issue #31 (T4): the owned Offer ledger -- GET /api/offers,
// GET /api/last-buy/{item_id} and PUT /api/overrides/{uuid} -- driven end
// to end against the compiled `flip web` binary over real HTTPS, by two
// separately authenticated Accounts on ONE shared journal.db.
//
// The fixture is built to be falsifiable rather than merely green. Both
// Accounts hold the SAME offer uuids for the SAME item ids at different
// prices, different stored `spent`, different fill histories and different
// overrides; one Account additionally holds a uuid the other has never
// seen. A query that lost its owner predicate, a handler that read the
// process's own configured owner, or a mutation that resolved its target
// before checking ownership would each return a plausibly-shaped response
// carrying somebody else's numbers -- and every assertion below would move.

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	ledgerUserA  = "f0000000-0000-4000-8000-0000000000a1"
	ledgerUserB  = "f0000000-0000-4000-8000-0000000000b2"
	ledgerEmailA = "ledger-a@example.com"
	ledgerEmailB = "ledger-b@example.com"
)

// wantOfferKeys is api.md step 03's Offer type, exactly. The assertions
// compare the WHOLE key set, so a new field, a dropped field, an
// abbreviated plugin alias, an old seconds-granularity timestamp name, or
// an ownership column all fail here.
var wantOfferKeys = []string{
	"completed_at_ms", "imported_at_ms", "is_buy", "item_id", "item_name",
	"override", "posted_at_ms", "price", "qty_filled", "qty_total", "slot",
	"spent", "state", "uuid",
}

// seedLedgerWorkdir creates both Accounts and their overlapping Portfolios
// in a fresh workdir, before any server starts.
func seedLedgerWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, ledgerUserA, ledgerEmailA, "active", true)
	seedLoginFixture(t, w, ledgerUserB, ledgerEmailB, "active", true)
	w.SeedCharacter(t, ledgerUserA)
	w.SeedCharacter(t, ledgerUserB)

	w.SeedOffers(t, []harness.GEOffer{
		// A: shared-1 filled below its typed price (spent 950 < 100*10),
		// shared-2 posted but unfilled with an explicit zero spend, and
		// a-only -- the uuid B must never be able to detect.
		{
			Owner: ledgerUserA, UUID: "shared-1", ItemID: 1, ItemName: "Fire rune", IsBuy: true,
			Price: 100, QtyFilled: 10, QtyTotal: 10, Slot: intPtr(3), State: "BOUGHT",
			CompletedAtMs: int64Ptr(1_700_000_002_000), PostedAtMs: int64Ptr(1_700_000_001_000),
			ImportedAtMs: 1_700_000_100_000, Spent: int64Ptr(950),
		},
		{
			Owner: ledgerUserA, UUID: "shared-2", ItemID: 2, ItemName: "Nature rune", IsBuy: false,
			Price: 300, QtyFilled: 0, QtyTotal: 4, State: "SELLING",
			PostedAtMs:   int64Ptr(1_700_000_003_000),
			ImportedAtMs: 1_700_000_100_000, Spent: int64Ptr(0),
		},
		{
			Owner: ledgerUserA, UUID: "a-only", ItemID: 1, ItemName: "Fire rune", IsBuy: true,
			Price: 111, QtyFilled: 1, QtyTotal: 1, State: "BOUGHT",
			CompletedAtMs: int64Ptr(1_700_000_000_500), ImportedAtMs: 1_700_000_100_000,
			// Spent deliberately nil: a pre-v2 row the plugin never sent
			// "sp" for. It must serialize as null, not as price*qty_filled.
		},
		// B: the same two uuids, an order of magnitude more expensive, and
		// item 3, which A has never traded at all.
		{
			Owner: ledgerUserB, UUID: "shared-1", ItemID: 1, ItemName: "Fire rune", IsBuy: true,
			Price: 9_000, QtyFilled: 10, QtyTotal: 10, Slot: intPtr(7), State: "BOUGHT",
			CompletedAtMs: int64Ptr(1_700_000_009_000), PostedAtMs: int64Ptr(1_700_000_008_000),
			ImportedAtMs: 1_700_000_100_000, Spent: int64Ptr(90_000),
		},
		{
			Owner: ledgerUserB, UUID: "shared-2", ItemID: 2, ItemName: "Nature rune", IsBuy: false,
			Price: 4_000, QtyFilled: 4, QtyTotal: 4, State: "SOLD",
			CompletedAtMs: int64Ptr(1_700_000_010_000), PostedAtMs: int64Ptr(1_700_000_007_000),
			ImportedAtMs: 1_700_000_100_000, Spent: int64Ptr(16_000),
		},
		{
			Owner: ledgerUserB, UUID: "b-item-3", ItemID: 3, ItemName: "Death rune", IsBuy: true,
			Price: 777, QtyFilled: 5, QtyTotal: 5, State: "BOUGHT",
			CompletedAtMs: int64Ptr(1_700_000_020_000), ImportedAtMs: 1_700_000_100_000,
		},
	})
	// A pre-existing override on the shared uuid, owned by B only.
	w.SeedOverrides(t, []harness.FlipOverride{
		{Owner: ledgerUserB, UUID: "shared-1", Override: "not_flip", UpdatedAt: 1_700_000_050_000},
	})
	return w
}

func intPtr(v int) *int { return &v }

// e2ePutJSON performs a CSRF-protected PUT with a JSON body, the same way a
// same-origin browser form submission would.
func e2ePutJSON(t *testing.T, client *http.Client, baseURL, path string, body []byte) *http.Response {
	t.Helper()
	token := e2eCSRFToken(t, client, baseURL)
	path = scopedPortfolioPath(t, client, http.MethodPut, path)
	req, err := http.NewRequest(http.MethodPut, baseURL+path, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	req.Header.Set("Referer", baseURL+"/")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PUT %s: %v", path, err)
	}
	return resp
}

// e2eGetJSON reads a JSON body and returns it both decoded and raw, so a
// test can assert on exact keys as well as values.
func e2eGetJSON(t *testing.T, client *http.Client, baseURL, path string) (*http.Response, string) {
	t.Helper()
	path = scopedPortfolioPath(t, client, http.MethodGet, path)
	resp, err := client.Get(baseURL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp, readAndClose(t, resp)
}

// e2eDecodeOffers reads a Character's ledger, which must name a Character.
func e2eDecodeOffers(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var body struct {
		CharacterID string           `json:"character_id"`
		Offers      []map[string]any `json:"offers"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil || body.CharacterID == "" || body.Offers == nil {
		t.Fatalf("decode offers: %v: %s", err, raw)
	}
	return body.Offers
}

func e2eOfferByUUID(rows []map[string]any, uuid string) map[string]any {
	for _, row := range rows {
		if row["uuid"] == uuid {
			return row
		}
	}
	return nil
}

func e2eSortedKeys(row map[string]any) []string {
	keys := make([]string, 0, len(row))
	for key := range row {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// TestWebOfferLedgerServesOnlyTheAuthenticatedAccount is the read half: the
// exact wire shape, the exact values, and the fact that two simultaneously
// signed-in browsers never see each other's rows.
func TestWebOfferLedgerServesOnlyTheAuthenticatedAccount(t *testing.T) {
	t.Parallel()
	w := seedLedgerWorkdir(t)
	proc := w.StartWeb(t, nil)

	clientA, clientB := independentWebClient(t), independentWebClient(t)
	for _, fixture := range []struct {
		client *http.Client
		email  string
	}{{clientA, ledgerEmailA}, {clientB, ledgerEmailB}} {
		resp := e2eLoginClient(t, fixture.client, proc.BaseURL, fixture.email, loginFixturePassword)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", fixture.email, resp.StatusCode, body)
		}
	}

	for _, tc := range []struct {
		name      string
		client    *http.Client
		owner     string
		wantUUIDs []string
		wantPrice map[string]float64
		wantSpent map[string]any
		wantOver  map[string]any
	}{
		{
			"account A", clientA, ledgerUserA,
			[]string{"a-only", "shared-1", "shared-2"},
			map[string]float64{"a-only": 111, "shared-1": 100, "shared-2": 300},
			map[string]any{"a-only": nil, "shared-1": float64(950), "shared-2": float64(0)},
			// B's not_flip on shared-1 is B's judgment alone.
			map[string]any{"a-only": nil, "shared-1": nil, "shared-2": nil},
		},
		{
			"account B", clientB, ledgerUserB,
			[]string{"b-item-3", "shared-1", "shared-2"},
			map[string]float64{"b-item-3": 777, "shared-1": 9_000, "shared-2": 4_000},
			map[string]any{"b-item-3": nil, "shared-1": float64(90_000), "shared-2": float64(16_000)},
			map[string]any{"b-item-3": nil, "shared-1": "not_flip", "shared-2": nil},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, raw := e2eGetJSON(t, tc.client, proc.BaseURL, harness.CharacterPath(tc.owner, "/offers"))
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /api/offers = %d: %s", resp.StatusCode, raw)
			}
			if resp.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
			}
			if resp.Header.Get("Vary") != "Cookie, Authorization" {
				t.Errorf("Vary = %q, want %q", resp.Header.Get("Vary"), "Cookie, Authorization")
			}
			rows := e2eDecodeOffers(t, raw)
			gotUUIDs := make([]string, 0, len(rows))
			for _, row := range rows {
				gotUUIDs = append(gotUUIDs, row["uuid"].(string))
			}
			sort.Strings(gotUUIDs)
			if strings.Join(gotUUIDs, ",") != strings.Join(tc.wantUUIDs, ",") {
				t.Fatalf("uuids = %v, want exactly %v", gotUUIDs, tc.wantUUIDs)
			}
			for _, row := range rows {
				uuid := row["uuid"].(string)
				if got := e2eSortedKeys(row); strings.Join(got, ",") != strings.Join(wantOfferKeys, ",") {
					t.Errorf("%s keys = %v, want exactly %v", uuid, got, wantOfferKeys)
				}
				if row["price"] != tc.wantPrice[uuid] {
					t.Errorf("%s price = %v, want its own %v", uuid, row["price"], tc.wantPrice[uuid])
				}
				if row["spent"] != tc.wantSpent[uuid] {
					t.Errorf("%s spent = %#v, want the stored %#v (never derived from price*qty_filled)",
						uuid, row["spent"], tc.wantSpent[uuid])
				}
				if row["override"] != tc.wantOver[uuid] {
					t.Errorf("%s override = %#v, want %#v", uuid, row["override"], tc.wantOver[uuid])
				}
				for _, key := range wantOfferKeys {
					if _, present := row[key]; !present {
						t.Errorf("%s omits %s; a null field must still be present", uuid, key)
					}
				}
			}
		})
	}

	// Millisecond magnitudes, at A's own values: a seconds-granularity
	// column (or one divided down on the way out) is three orders of
	// magnitude smaller and fails this.
	_, raw := e2eGetJSON(t, clientA, proc.BaseURL, harness.CharacterPath(ledgerUserA, "/offers"))
	shared1 := e2eOfferByUUID(e2eDecodeOffers(t, raw), "shared-1")
	for key, want := range map[string]float64{
		"completed_at_ms": 1_700_000_002_000,
		"posted_at_ms":    1_700_000_001_000,
		"imported_at_ms":  1_700_000_100_000,
	} {
		if shared1[key] != want {
			t.Errorf("shared-1 %s = %v, want %v (Unix milliseconds)", key, shared1[key], want)
		}
	}
	if shared1["slot"] != float64(3) || shared1["qty_filled"] != float64(10) || shared1["state"] != "BOUGHT" {
		t.Errorf("shared-1 = %#v, want A's slot 3 / qty_filled 10 / BOUGHT", shared1)
	}

	// Last buy price: each Account's own number, and null -- not the other
	// Account's 777 -- for an item this one never bought.
	for _, tc := range []struct {
		name   string
		client *http.Client
		path   string
		want   any
	}{
		{"A item 1", clientA, harness.CharacterPath(ledgerUserA, "/last-buy/1"), float64(100)},
		{"B item 1", clientB, harness.CharacterPath(ledgerUserB, "/last-buy/1"), float64(9_000)},
		{"A item 2 (only ever sold)", clientA, harness.CharacterPath(ledgerUserA, "/last-buy/2"), nil},
		{"A item 3 (B's alone)", clientA, harness.CharacterPath(ledgerUserA, "/last-buy/3"), nil},
		{"B item 3", clientB, harness.CharacterPath(ledgerUserB, "/last-buy/3"), float64(777)},
		{"A unknown item", clientA, harness.CharacterPath(ledgerUserA, "/last-buy/999999"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := e2eGetJSON(t, tc.client, proc.BaseURL, tc.path)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s = %d: %s", tc.path, resp.StatusCode, body)
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatalf("decode: %v: %s", err, body)
			}
			if keys := e2eSortedKeys(got); strings.Join(keys, ",") != "character_id,item_id,last_buy_price" {
				t.Errorf("keys = %v, want exactly [character_id item_id last_buy_price]", keys)
			}
			if got["last_buy_price"] != tc.want {
				t.Errorf("last_buy_price = %#v, want %#v", got["last_buy_price"], tc.want)
			}
		})
	}
}

// TestWebOfferLedgerRejectsInvalidAndUnauthenticatedInput covers the
// refusals: no session, a pending Account, unsupported query parameters,
// and invalid path values -- all at the compiled-process boundary.
func TestWebOfferLedgerRejectsInvalidAndUnauthenticatedInput(t *testing.T) {
	t.Parallel()
	w := seedLedgerWorkdir(t)
	seedLoginFixture(t, w, "f0000000-0000-4000-8000-0000000000c3", "ledger-pending@example.com", "pending", false)
	proc := w.StartWeb(t, nil)

	// No credentials at all: every route, read or write, is 401 -- and says
	// nothing about whether the named item or offer exists.
	anonymous := independentWebClient(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, harness.CharacterPath(ledgerUserA, "/offers")},
		{http.MethodGet, harness.CharacterPath(ledgerUserA, "/last-buy/1")},
		{http.MethodGet, harness.CharacterPath(ledgerUserA, "/last-buy/999999")},
		{http.MethodPut, harness.CharacterPath(ledgerUserA, "/overrides/shared-1")},
		{http.MethodPut, harness.CharacterPath(ledgerUserA, "/overrides/never-existed")},
	} {
		t.Run("anonymous "+tc.method+" "+tc.path, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, proc.BaseURL+tc.path, strings.NewReader(`{"override":null}`))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := anonymous.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body := readAndClose(t, resp)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401: %s", resp.StatusCode, body)
			}
			if !contains(body, `"code":"authentication_required"`) {
				t.Errorf("body does not carry authentication_required: %s", body)
			}
			if resp.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
			}
		})
	}

	// A pending Account holds a valid, live session -- it can reach /api/me
	// -- but personal trading APIs require verification.
	pending := independentWebClient(t)
	if resp := e2eLoginClient(t, pending, proc.BaseURL, "ledger-pending@example.com", loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("pending login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	for _, path := range []string{harness.CharacterPath(ledgerUserA, "/offers"), harness.CharacterPath(ledgerUserA, "/last-buy/1")} {
		resp, body := e2eGetJSON(t, pending, proc.BaseURL, path)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("pending GET %s = %d, want 403: %s", path, resp.StatusCode, body)
		}
		if !contains(body, `"code":"email_verification_required"`) {
			t.Errorf("pending GET %s body = %s, want email_verification_required", path, body)
		}
	}
	pendingPut := e2ePutJSON(t, pending, proc.BaseURL, harness.CharacterPath(ledgerUserA, "/overrides/shared-1"), []byte(`{"override":"not_flip"}`))
	if body := readAndClose(t, pendingPut); pendingPut.StatusCode != http.StatusForbidden ||
		!contains(body, `"code":"email_verification_required"`) {
		t.Errorf("pending PUT override = %d %s, want 403 email_verification_required", pendingPut.StatusCode, body)
	}

	// A verified caller: unsupported query parameters and invalid path
	// values are 422, and a `user_id` query never selects an owner.
	clientA := independentWebClient(t)
	if resp := e2eLoginClient(t, clientA, proc.BaseURL, ledgerEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login A = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	for _, path := range []string{
		harness.CharacterPath(ledgerUserA, "/offers?user_id=") + ledgerUserB,
		harness.CharacterPath(ledgerUserA, "/offers?item=1"),
		harness.CharacterPath(ledgerUserA, "/last-buy/1?user_id=") + ledgerUserB,
		harness.CharacterPath(ledgerUserA, "/last-buy/abc"),
		harness.CharacterPath(ledgerUserA, "/last-buy/0"),
		harness.CharacterPath(ledgerUserA, "/last-buy/-1"),
	} {
		t.Run("invalid "+path, func(t *testing.T) {
			resp, body := e2eGetJSON(t, clientA, proc.BaseURL, path)
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("GET %s = %d, want 422: %s", path, resp.StatusCode, body)
			}
		})
	}
	// The rejected `user_id` query really did not select an owner: A's own
	// ledger is unchanged and still has no shared-1 override.
	_, raw := e2eGetJSON(t, clientA, proc.BaseURL, harness.CharacterPath(ledgerUserA, "/offers"))
	if row := e2eOfferByUUID(e2eDecodeOffers(t, raw), "shared-1"); row["price"] != float64(100) || row["override"] != nil {
		t.Errorf("A's shared-1 = %#v, want her own price 100 and no override", row)
	}
}

// TestWebOverrideMutationStaysWithinItsAccount is the write half: the same
// uuid mutated from both sessions, a foreign-only uuid that must stay
// indistinguishable from a missing one, the body grammar, CSRF, and
// durability across a process restart.
func TestWebOverrideMutationStaysWithinItsAccount(t *testing.T) {
	t.Parallel()
	w := seedLedgerWorkdir(t)
	proc := w.StartWeb(t, nil)

	clientA, clientB := independentWebClient(t), independentWebClient(t)
	for _, fixture := range []struct {
		client *http.Client
		email  string
	}{{clientA, ledgerEmailA}, {clientB, ledgerEmailB}} {
		resp := e2eLoginClient(t, fixture.client, proc.BaseURL, fixture.email, loginFixturePassword)
		if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
			t.Fatalf("login %s = %d: %s", fixture.email, resp.StatusCode, body)
		}
	}

	// A sets force_flip on the uuid B already marked not_flip.
	resp := e2ePutJSON(t, clientA, proc.BaseURL, harness.CharacterPath(ledgerUserA, "/overrides/shared-1"), []byte(`{"override":"force_flip"}`))
	body := readAndClose(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("A set override = %d: %s", resp.StatusCode, body)
	}
	var setResult map[string]any
	if err := json.Unmarshal([]byte(body), &setResult); err != nil {
		t.Fatalf("decode override result: %v: %s", err, body)
	}
	if keys := e2eSortedKeys(setResult); strings.Join(keys, ",") != "character_id,override,uuid" {
		t.Errorf("override response keys = %v, want exactly [character_id override uuid]", keys)
	}
	if setResult["character_id"] != harness.CharacterOf(ledgerUserA) || setResult["uuid"] != "shared-1" || setResult["override"] != "force_flip" {
		t.Errorf("override response = %#v, want the target uuid and accepted value", setResult)
	}

	assertOverride := func(label string, client *http.Client, owner, uuid string, want any) {
		t.Helper()
		_, raw := e2eGetJSON(t, client, proc.BaseURL, harness.CharacterPath(owner, "/offers"))
		row := e2eOfferByUUID(e2eDecodeOffers(t, raw), uuid)
		if row == nil {
			t.Fatalf("%s: %s absent from the ledger", label, uuid)
		}
		if row["override"] != want {
			t.Errorf("%s: %s override = %#v, want %#v", label, uuid, row["override"], want)
		}
	}
	assertOverride("A after her own write", clientA, ledgerUserA, "shared-1", "force_flip")
	assertOverride("B after A's write", clientB, ledgerUserB, "shared-1", "not_flip")

	// B clears its own. A's is untouched.
	if resp := e2ePutJSON(t, clientB, proc.BaseURL, harness.CharacterPath(ledgerUserB, "/overrides/shared-1"), []byte(`{"override":null}`)); resp.StatusCode != http.StatusOK {
		t.Fatalf("B clear override = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	assertOverride("B after clearing", clientB, ledgerUserB, "shared-1", nil)
	assertOverride("A after B cleared", clientA, ledgerUserA, "shared-1", "force_flip")

	// A foreign-only uuid and a nonexistent one answer identically, for
	// every probe -- including ones whose body is malformed, oversized, or
	// semantically invalid. Anything else is a membership oracle for
	// another operator's ledger.
	oversized := `{"override":"not_flip","pad":"` + strings.Repeat("x", 8*1024) + `"}`
	for _, probe := range []struct{ name, body string }{
		{"valid body", `{"override":"not_flip"}`},
		{"clearing body", `{"override":null}`},
		{"malformed JSON", `{"override":`},
		{"unknown field", `{"user_id":"whoever"}`},
		{"invalid value", `{"override":"bogus"}`},
		{"oversized body", oversized},
	} {
		t.Run("foreign vs missing: "+probe.name, func(t *testing.T) {
			foreign := e2ePutJSON(t, clientB, proc.BaseURL, harness.CharacterPath(ledgerUserB, "/overrides/a-only"), []byte(probe.body))
			foreignBody := readAndClose(t, foreign)
			missing := e2ePutJSON(t, clientB, proc.BaseURL, harness.CharacterPath(ledgerUserB, "/overrides/never-existed"), []byte(probe.body))
			missingBody := readAndClose(t, missing)
			if foreign.StatusCode != http.StatusNotFound || missing.StatusCode != http.StatusNotFound {
				t.Fatalf("foreign = %d %s; missing = %d %s; want 404 for both",
					foreign.StatusCode, foreignBody, missing.StatusCode, missingBody)
			}
			if foreignBody != missingBody {
				t.Errorf("foreign body %q differs from missing body %q", foreignBody, missingBody)
			}
			if contains(foreignBody, "a-only") {
				t.Errorf("404 body echoes the probed uuid: %s", foreignBody)
			}
		})
	}
	// A's own a-only row is still exactly as seeded.
	assertOverride("A after B's probes", clientA, ledgerUserA, "a-only", nil)

	// Body grammar, against a target A genuinely owns. Only then does
	// validation run at all, and every wrong shape is 422 with no write.
	for _, tc := range []struct{ name, body string }{
		{"absent field", `{}`},
		{"unknown field", `{"flip":"not_flip"}`},
		{"authority field alongside", `{"override":"not_flip","user_id":"` + ledgerUserB + `"}`},
		{"duplicate override field", `{"override":"not_flip","override":"force_flip"}`},
		{"invalid value", `{"override":"bogus"}`},
		{"numeric value", `{"override":1}`},
		{"array body", `[{"override":"not_flip"}]`},
		{"trailing JSON value", `{"override":"not_flip"}{"override":null}`},
		{"malformed JSON", `{"override":`},
	} {
		t.Run("invalid body: "+tc.name, func(t *testing.T) {
			resp := e2ePutJSON(t, clientA, proc.BaseURL, harness.CharacterPath(ledgerUserA, "/overrides/shared-2"), []byte(tc.body))
			body := readAndClose(t, resp)
			if resp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422: %s", resp.StatusCode, body)
			}
			if !contains(body, `"code":"invalid_fields"`) {
				t.Errorf("body does not carry invalid_fields: %s", body)
			}
		})
	}
	assertOverride("A after invalid bodies", clientA, ledgerUserA, "shared-2", nil)

	// An oversized body against an OWNED target is 413 -- the cap, not the
	// grammar, and not the 404 an unowned target would have produced first.
	tooLarge := e2ePutJSON(t, clientA, proc.BaseURL, harness.CharacterPath(ledgerUserA, "/overrides/shared-2"), []byte(oversized))
	if body := readAndClose(t, tooLarge); tooLarge.StatusCode != http.StatusRequestEntityTooLarge ||
		!contains(body, `"code":"payload_too_large"`) {
		t.Errorf("oversized body on an owned target = %d %s, want 413 payload_too_large", tooLarge.StatusCode, body)
	}
	assertOverride("A after an oversized body", clientA, ledgerUserA, "shared-2", nil)

	// CSRF: no token, and a genuine token minted in an independent cookie
	// jar (an attacker's own visit to /api/auth/csrf), both refused.
	noToken, err := http.NewRequest(http.MethodPut, proc.BaseURL+harness.CharacterPath(ledgerUserA, "/overrides/shared-2"),
		strings.NewReader(`{"override":"not_flip"}`))
	if err != nil {
		t.Fatal(err)
	}
	noToken.Header.Set("Content-Type", "application/json")
	noTokenResp, err := clientA.Do(noToken)
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, noTokenResp); noTokenResp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT without a CSRF token = %d, want 403: %s", noTokenResp.StatusCode, body)
	}

	attacker := independentWebClient(t)
	stolen := e2eCSRFToken(t, attacker, proc.BaseURL)
	crossJar, err := http.NewRequest(http.MethodPut, proc.BaseURL+harness.CharacterPath(ledgerUserA, "/overrides/shared-2"),
		strings.NewReader(`{"override":"not_flip"}`))
	if err != nil {
		t.Fatal(err)
	}
	crossJar.Header.Set("Content-Type", "application/json")
	crossJar.Header.Set("X-CSRF-Token", stolen)
	crossJar.Header.Set("Referer", proc.BaseURL+"/")
	crossResp, err := clientA.Do(crossJar)
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, crossResp); crossResp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT with a token from an independent CSRF cookie jar = %d, want 403: %s",
			crossResp.StatusCode, body)
	}

	// A hostile origin cannot mutate even with an otherwise valid token.
	hostile, err := http.NewRequest(http.MethodPut, proc.BaseURL+harness.CharacterPath(ledgerUserA, "/overrides/shared-2"),
		strings.NewReader(`{"override":"not_flip"}`))
	if err != nil {
		t.Fatal(err)
	}
	hostile.Header.Set("Content-Type", "application/json")
	hostile.Header.Set("X-CSRF-Token", e2eCSRFToken(t, clientA, proc.BaseURL))
	hostile.Header.Set("Origin", "https://attacker.example.net")
	hostileResp, err := clientA.Do(hostile)
	if err != nil {
		t.Fatal(err)
	}
	if body := readAndClose(t, hostileResp); hostileResp.StatusCode != http.StatusForbidden {
		t.Errorf("PUT from a hostile origin = %d, want 403: %s", hostileResp.StatusCode, body)
	}
	assertOverride("A after every CSRF refusal", clientA, ledgerUserA, "shared-2", nil)

	// Durability: a NEW process over the SAME journal.db still reports A's
	// force_flip and B's cleared row.
	proc.Stop()
	proc2 := w.StartWeb(t, nil)
	restarted := independentWebClient(t)
	if resp := e2eLoginClient(t, restarted, proc2.BaseURL, ledgerEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login after restart = %d: %s", resp.StatusCode, readAndClose(t, resp))
	}
	_, raw := e2eGetJSON(t, restarted, proc2.BaseURL, harness.CharacterPath(ledgerUserA, "/offers"))
	if row := e2eOfferByUUID(e2eDecodeOffers(t, raw), "shared-1"); row["override"] != "force_flip" {
		t.Errorf("A's override after restart = %#v, want the persisted force_flip", row["override"])
	}
}
