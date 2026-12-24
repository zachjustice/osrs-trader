package e2e

// A Plugin holding trades:read reads its own last-buy price and
// realized Flips through GET .../last-buy/{item_id} and GET .../flips under
// its Character, authenticated through the real token exchange against the
// compiled `flip web`. Two Accounts hold the same item ids at different
// prices, so a bearer read that lost its Account, or served the wrong one,
// returns the wrong numbers, and one Account's Plugin cannot reach the other's
// Character. The live bodies are also held to the Plugin's golden fixtures,
// like the other authenticated Plugin responses, and name the Character the
// Plugin asked under.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	ledgerPluginUserA  = "19519519-5195-4195-8195-0000000195a1"
	ledgerPluginEmailA = "ledger-plugin-a@example.com"
	ledgerPluginUserB  = "19519519-5195-4195-8195-0000000195b1"
	ledgerPluginEmailB = "ledger-plugin-b@example.com"
)

func getLedgerWithBearer(t *testing.T, client *http.Client, baseURL, path, token string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s (bearer): %v", path, err)
	}
	return resp, readAndClose(t, resp)
}

func TestWebPluginReadsItsOwnLastBuyAndFlips(t *testing.T) {
	t.Parallel()
	w := harness.NewWorkdir(t)
	w.WriteConfig(t, harness.Config{})
	seedLoginFixture(t, w, ledgerPluginUserA, ledgerPluginEmailA, "active", true)
	seedLoginFixture(t, w, ledgerPluginUserB, ledgerPluginEmailB, "active", true)
	w.SeedCharacter(t, ledgerPluginUserA)
	w.SeedCharacter(t, ledgerPluginUserB)
	pathA := func(suffix string) string { return harness.CharacterPath(ledgerPluginUserA, suffix) }
	pathB := func(suffix string) string { return harness.CharacterPath(ledgerPluginUserB, suffix) }

	const imported = int64(1_787_000_000_123)
	offer := func(owner, uuid string, item int, name string, buy bool, price, qty int64, completed, posted *int64) harness.GEOffer {
		state := "SOLD"
		if buy {
			state = "BOUGHT"
		}
		return harness.GEOffer{
			Owner: owner, UUID: uuid, ItemID: item, ItemName: name, IsBuy: buy,
			Price: price, Spent: msPtr(price * qty), QtyFilled: qty, QtyTotal: qty, State: state,
			CompletedAtMs: completed, PostedAtMs: posted, ImportedAtMs: imported,
		}
	}
	w.SeedOffers(t, []harness.GEOffer{
		// A: a Fire rune flip with every time known, and a Nature rune flip
		// whose buy has no posted time (null standing_ms).
		offer(ledgerPluginUserA, "a-fire-buy", 554, "Fire rune", true, 4, 1600, msPtr(1_787_273_100_000), msPtr(1_787_273_000_000)),
		offer(ledgerPluginUserA, "a-fire-sell", 554, "Fire rune", false, 7, 1000, msPtr(1_787_276_600_000), nil),
		offer(ledgerPluginUserA, "a-nat-buy", 561, "Nature rune", true, 100, 10, msPtr(1_787_276_000_000), nil),
		offer(ledgerPluginUserA, "a-nat-sell", 561, "Nature rune", false, 110, 10, msPtr(1_787_276_700_000), nil),
		// B: the same Fire rune id at another price, never sold, and no Nature rune.
		offer(ledgerPluginUserB, "b-fire-buy", 554, "Fire rune", true, 50, 10, msPtr(1_787_273_200_000), msPtr(1_787_273_150_000)),
	})
	proc := w.StartWeb(t, nil)
	tokenA := issuePluginBearer(t, proc, ledgerPluginEmailA, "trades:read")
	tokenB := issuePluginBearer(t, proc, ledgerPluginEmailB, "trades:read")
	client := independentWebClient(t)

	read := func(path, token string) map[string]any {
		t.Helper()
		resp, raw := getLedgerWithBearer(t, client, proc.BaseURL, path, token)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, resp.StatusCode, raw)
		}
		body := decodeContractObject(t, path, []byte(raw))
		if want := strings.Split(path, "/")[3]; body["character_id"] != want {
			t.Errorf("GET %s character_id = %v, want the requested %s", path, body["character_id"], want)
		}
		return body
	}
	fixture := func(name string) map[string]any {
		return decodeContractObject(t, name, pluginContractBody(t, name))
	}

	// -- GET .../last-buy/{item_id} ---------------------------------------------
	bought := read(pathA("/last-buy/554"), tokenA)
	requireShapeOfFixtures(t, "last-buy 554", bought, fixture("last-buy-response.json"), fixture("last-buy-response-never-bought.json"))
	if bought["last_buy_price"].(json.Number).String() != "4" {
		t.Errorf("A last-buy 554 = %v, want its own 4", bought)
	}
	if got := read(pathB("/last-buy/554"), tokenB)["last_buy_price"].(json.Number).String(); got != "50" {
		t.Errorf("B last-buy 554 = %s, want its own 50", got)
	}
	never := read(pathB("/last-buy/561"), tokenB)
	requireShapeOfFixtures(t, "last-buy 561", never, fixture("last-buy-response.json"), fixture("last-buy-response-never-bought.json"))
	if never["last_buy_price"] != nil {
		t.Errorf("B last-buy 561 = %v, want null: 100 is A's number", never)
	}

	// -- GET .../flips ----------------------------------------------------------
	flipsFixture := fixture("flips-response.json")
	flipItems := fixtureItems(t, flipsFixture)
	var fixtureLots []map[string]any
	for _, item := range flipItems {
		for _, lot := range item["lots"].([]any) {
			fixtureLots = append(fixtureLots, lot.(map[string]any))
		}
	}
	flipsA := read(pathA("/flips"), tokenA)
	requireShapeOfFixtures(t, "flips response", flipsA, flipsFixture)
	requireShapeOfFixtures(t, "flips totals", flipsA["totals"].(map[string]any), flipsFixture["totals"].(map[string]any))
	liveItems := fixtureItems(t, flipsA)
	if len(liveItems) != 2 {
		t.Fatalf("A flips = %v, want its Fire rune and Nature rune items", flipsA)
	}
	for _, item := range liveItems {
		requireShapeOfFixtures(t, "flips item", item, flipItems...)
		for _, lot := range item["lots"].([]any) {
			requireShapeOfFixtures(t, "flips lot", lot.(map[string]any), fixtureLots...)
		}
	}
	if got := flipsA["totals"].(map[string]any)["profit"].(json.Number).String(); got != "3080" {
		t.Errorf("A flips profit = %s, want 3080 (net of tax) from its own two lots", got)
	}
	flipsB := read(pathB("/flips"), tokenB)
	for _, tc := range []struct {
		response  map[string]any
		qty, cost string
	}{{flipsA, "600", "2400"}, {flipsB, "10", "500"}} {
		rows := tc.response["held_buys"].([]any)
		if len(rows) != 1 {
			t.Fatalf("held buys = %v", rows)
		}
		row := rows[0].(map[string]any)
		requireShapeOfFixtures(t, "held purchase", row, flipsFixture["held_buys"].([]any)[0].(map[string]any))
		if row["remaining"] != json.Number(tc.qty) || row["cost"] != json.Number(tc.cost) {
			t.Errorf("unexpected held purchase %v", row)
		}
	}
	if got := flipsB["totals"].(map[string]any)["lot_count"].(json.Number).String(); got != "0" || len(fixtureItems(t, flipsB)) != 0 {
		t.Errorf("B flips = %v, want none: it never sold", flipsB)
	}

	// -- another Account's Character is not found ------------------------------
	for _, path := range []string{pathB("/last-buy/554"), pathB("/flips")} {
		resp, raw := getLedgerWithBearer(t, client, proc.BaseURL, path, tokenA)
		if resp.StatusCode != http.StatusNotFound || strings.Contains(raw, "last_buy_price") || strings.Contains(raw, "totals") {
			t.Errorf("A's GET %s = %d: %s, want 404 without B's data", path, resp.StatusCode, raw)
		}
	}

	// -- a Browser cookie beside a bearer is refused -----------------------------
	browser := followingWebClient(t)
	if resp := e2eLoginClient(t, browser, proc.BaseURL, ledgerPluginEmailA, loginFixturePassword); resp.StatusCode != http.StatusOK {
		t.Fatalf("login = %d: %s", resp.StatusCode, readAndClose(t, resp))
	} else {
		readAndClose(t, resp)
	}
	for _, path := range []string{pathA("/last-buy/554"), pathA("/flips")} {
		resp, raw := getLedgerWithBearer(t, browser, proc.BaseURL, path, tokenA)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(raw, "ambiguous_credentials") {
			t.Errorf("GET %s with cookie and bearer = %d: %s, want 400 ambiguous_credentials", path, resp.StatusCode, raw)
		}
	}

	// -- the 401 and 403 boundaries --------------------------------------------
	noScope := issuePluginBearer(t, proc, ledgerPluginEmailA, "recommendations:read")
	for _, path := range []string{pathA("/last-buy/554"), pathA("/flips")} {
		resp, raw := getLedgerWithBearer(t, client, proc.BaseURL, path, noScope)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(raw, "insufficient_scope") {
			t.Errorf("GET %s without trades:read = %d: %s, want 403 insufficient_scope", path, resp.StatusCode, raw)
		}
		if strings.Contains(raw, "last_buy_price") || strings.Contains(raw, "totals") {
			t.Errorf("GET %s refused request carried data: %s", path, raw)
		}
		for name, bearer := range map[string]string{"no credential": "", "unknown token": strings.Repeat("A", 43), "short token": "short"} {
			resp, raw := getLedgerWithBearer(t, client, proc.BaseURL, path, bearer)
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("GET %s with %s = %d: %s, want 401", path, name, resp.StatusCode, raw)
			}
			if !strings.Contains(raw, "authentication_required") {
				t.Errorf("GET %s with %s: body = %s, want code authentication_required", path, name, raw)
			}
		}
	}
}
