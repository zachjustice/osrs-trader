package e2e

// The guard that compares what the server really serves with the
// RuneLite Plugin's DTOs, restored for the authenticated routes now that they
// serve that JSON to an authenticated caller.
//
// A Go process cannot load the Plugin's Java classes, so the two sides meet at
// the golden bodies in runelite-plugin/src/test/resources/contract. The Plugin's
// PluginDtoContractTest holds each DTO to exactly those bodies (the same
// members, a Java type that holds every value they show, @Nullable wherever
// one is null), and this test holds the compiled `flip web`'s live recommendation,
// Quote, Decision and error responses to the same bodies: the same member set,
// the same JSON type per member, null only where a fixture shows null. A member
// the server adds, drops, retypes or newly nulls therefore fails here, and the
// matching DTO change fails there. It drives the Plugin's own request shape
// -- bearer, no cookie, no CSRF, a fresh Idempotency-Key per poll -- using the
// fixture request bodies unchanged where they are not tied to a live row.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const pluginContractDir = "../runelite-plugin/src/test/resources/contract"

func pluginContractBody(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(pluginContractDir, name))
	if err != nil {
		t.Fatalf("read the Plugin's contract fixture: %v", err)
	}
	return raw
}

// decodeContractObject reads one JSON object keeping numbers as spelled.
func decodeContractObject(t *testing.T, what string, raw []byte) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		t.Fatalf("%s is not one JSON object: %v: %s", what, err, raw)
	}
	return obj
}

// contractKind names a decoded value's JSON type; a number is "integer" when
// spelled without a fraction or exponent.
func contractKind(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case json.Number:
		if _, err := x.Int64(); err == nil {
			return "integer"
		}
		return "number"
	}
	return fmt.Sprintf("%T", v)
}

// requireShapeOfFixtures compares one live object with the fixtures that
// describe it (several when the response has variants, such as a Quote with and
// without a plan): exactly their members; per member the fixture's JSON type
// (an integer spelling for a whole-number member, any number for a fractional
// one), and null only if some fixture shows null there.
func requireShapeOfFixtures(t *testing.T, what string, live map[string]any, fixtures ...map[string]any) {
	t.Helper()
	want := map[string]struct {
		kind     string
		nullable bool
	}{}
	for _, fixture := range fixtures {
		if len(want) != 0 && len(want) != len(fixture) {
			t.Fatalf("%s: the fixtures of one response must share a member set", what)
		}
		for member, value := range fixture {
			entry := want[member]
			switch kind := contractKind(value); {
			case kind == "null":
				entry.nullable = true
			case entry.kind == "" || (entry.kind == "integer" && kind == "number"):
				entry.kind = kind
			case entry.kind != kind && !(entry.kind == "number" && kind == "integer"):
				t.Fatalf("%s.%s: fixtures disagree on its type (%s vs %s)", what, member, entry.kind, kind)
			}
			want[member] = entry
		}
	}
	var liveKeys, wantKeys []string
	for member := range live {
		liveKeys = append(liveKeys, member)
	}
	for member := range want {
		wantKeys = append(wantKeys, member)
	}
	slices.Sort(liveKeys)
	slices.Sort(wantKeys)
	if !slices.Equal(liveKeys, wantKeys) {
		t.Errorf("%s members = %v, want exactly the Plugin DTO's %v", what, liveKeys, wantKeys)
	}
	for member, entry := range want {
		value, present := live[member]
		if !present {
			continue
		}
		kind := contractKind(value)
		switch {
		case kind == "null":
			if !entry.nullable {
				t.Errorf("%s.%s is null, but the Plugin DTO holds it as non-nullable (a primitive would read it as zero)", what, member)
			}
		case kind == entry.kind, entry.kind == "number" && kind == "integer":
		default:
			t.Errorf("%s.%s is a JSON %s, but the Plugin DTO expects %s", what, member, kind, entry.kind)
		}
	}
}

func requireNoRetiredAliases(t *testing.T, what string, live map[string]any) {
	t.Helper()
	for _, alias := range []string{"run_id", "generated_at"} {
		if _, present := live[alias]; present {
			t.Errorf("%s carries the retired member %q", what, alias)
		}
	}
}

func fixtureItems(t *testing.T, response map[string]any) []map[string]any {
	t.Helper()
	var items []map[string]any
	for _, raw := range response["items"].([]any) {
		items = append(items, raw.(map[string]any))
	}
	return items
}

func TestWebPluginResponsesMatchThePluginDTOs(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	token := issuePluginBearer(t, proc, recEmailA, "")

	// -- the Plugin detects its Character, then asks under it -------------------
	status, raw := detectAsPlugin(t, proc, token, e2eDetectionBody("1", "Seeded", "unknown"))
	detected, _ := decodeContractObject(t, "detection", []byte(raw))["character"].(map[string]any)
	if status != http.StatusOK || detected == nil || detected["character_id"] != harness.CharacterOf(recUserA) {
		t.Fatalf("detecting the seeded Character = %d: %s", status, raw)
	}
	characterID := detected["character_id"].(string)
	scope := "/api/characters/" + characterID
	requireCharacter := func(what string, live map[string]any) {
		t.Helper()
		if live["character_id"] != characterID {
			t.Errorf("%s character_id = %v, want the requested %s", what, live["character_id"], characterID)
		}
	}

	// -- POST .../recommendations, with the fixture request unchanged -----------
	request := pluginContractBody(t, "recommendation-request.json")
	requestMembers := decodeContractObject(t, "recommendation-request.json", request)
	deadline := time.Now().Add(20 * time.Second)
	for {
		var status int
		status, raw, _ = recommendationsCall{baseURL: proc.BaseURL, path: scope + "/recommendations", body: string(request), bearer: token, key: newIdempotencyKey(t)}.send(t)
		if status == http.StatusOK {
			break
		}
		if status != http.StatusServiceUnavailable || time.Now().After(deadline) {
			t.Fatalf("POST /api/recommendations with the Plugin's fixture body = %d: %s", status, raw)
		}
		time.Sleep(50 * time.Millisecond)
	}
	live := decodeContractObject(t, "recommendation response", []byte(raw))
	fixture := decodeContractObject(t, "recommendation-response.json", pluginContractBody(t, "recommendation-response.json"))
	exhaustedFixture := decodeContractObject(t, "recommendation-response-exhausted.json", pluginContractBody(t, "recommendation-response-exhausted.json"))
	requireShapeOfFixtures(t, "recommendation response", live, fixture, exhaustedFixture)
	requireCharacter("recommendation response", live)
	requireNoRetiredAliases(t, "recommendation response", live)
	liveItems := fixtureItems(t, live)
	if len(liveItems) == 0 {
		t.Fatalf("the contract request produced no items to compare: %s", raw)
	}
	for i, item := range liveItems {
		requireShapeOfFixtures(t, fmt.Sprintf("recommendation item %d", i), item, fixtureItems(t, fixture)...)
	}
	// The request asked for tier 240 with the fixture's exclusions.
	if horizon, _ := live["horizon_minutes"].(json.Number); horizon.String() != requestMembers["horizon_minutes"].(json.Number).String() {
		t.Errorf("horizon_minutes = %v, want the requested %v", live["horizon_minutes"], requestMembers["horizon_minutes"])
	}
	recommendation := decodeRecommendation(t, http.StatusOK, raw)

	// A single free Slot still offers alternatives. The comparison mode changes
	// request identity, even when the game inputs are unchanged.
	requestMembers["slots"] = 1
	requestMembers["gold"] = 250000
	compareBody, err := json.Marshal(requestMembers)
	if err != nil {
		t.Fatal(err)
	}
	compareCall := recommendationsCall{baseURL: proc.BaseURL, path: scope + "/recommendations", body: string(compareBody), bearer: token, key: newIdempotencyKey(t)}
	compareStatus, compareRaw, _ := compareCall.send(t)
	options := decodeRecommendation(t, compareStatus, compareRaw)
	var combined int64
	for _, option := range options.Items {
		cost := option.Buy * option.Qty
		if cost > 250000 || option.SlotHours <= 0 || option.ExpectedBought <= 0 || option.ExpectedSold > option.ExpectedBought {
			t.Fatalf("bad alternative %+v", option)
		}
		combined += cost
	}
	if len(options.Items) < 2 || combined <= 250000 {
		t.Fatalf("expected independently funded alternatives: %+v", options.Items)
	}
	delete(requestMembers, "compare")
	jointBody, err := json.Marshal(requestMembers)
	if err != nil {
		t.Fatal(err)
	}
	compareCall.body = string(jointBody)
	if code, _, _ := compareCall.send(t); code != http.StatusConflict {
		t.Errorf("reused comparison key for joint allocation: %d", code)
	}

	// -- GET .../quote/{item_id}: with a plan, and with none --------------------
	quotePlan := decodeContractObject(t, "quote-response.json", pluginContractBody(t, "quote-response.json"))
	quoteNone := decodeContractObject(t, "quote-response-no-plan.json", pluginContractBody(t, "quote-response-no-plan.json"))
	quoteExhausted := decodeContractObject(t, "quote-response-exhausted.json", pluginContractBody(t, "quote-response-exhausted.json"))
	quoteCappedZero := decodeContractObject(t, "quote-response-capped-zero.json", pluginContractBody(t, "quote-response-capped-zero.json"))
	quoteFull := decodeContractObject(t, "quote-response-full.json", pluginContractBody(t, "quote-response-full.json"))
	// The plan members are all null or all present; each live Quote must be the
	// variant its item was chosen for, and the items together must cover both.
	// With no free Slot a proposal stays priced at zero quantity.
	planMembers := []string{"buy", "sell", "qty", "net_unit", "e_profit", "score", "full_qty"}
	quotes := []struct {
		item    int64
		slots   int
		variant map[string]any
	}{
		{recWater, 3, quotePlan},
		{quoteDragonArrow, 3, quoteNone},
		{quoteFeather, 3, quotePlan},
		{recWater, 0, quoteCappedZero},
	}
	var sawPlan, sawNoPlan bool
	for _, tc := range quotes {
		what := fmt.Sprintf("quote %d with %d free Slots", tc.item, tc.slots)
		path := scope + fmt.Sprintf("/quote/%d?active_offers=[]&horizon=240&gold=1000000&slots=%d", tc.item, tc.slots)
		status, body, _ := getQuotePath(t, nil, proc.BaseURL, path, token)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, status, body)
		}
		quote := decodeContractObject(t, what, []byte(body))
		requireShapeOfFixtures(t, what, quote, quotePlan, quoteNone, quoteExhausted, quoteCappedZero, quoteFull)
		requireCharacter(what, quote)
		requireNoRetiredAliases(t, what, quote)
		for _, member := range planMembers {
			if live, want := quote[member] == nil, tc.variant[member] == nil; live != want {
				t.Errorf("%s.%s null = %t, want %t as in its fixture variant", what, member, live, want)
			}
		}
		if tc.slots == 0 && (quote["qty"] != json.Number("0") || quote["live_capped"] != true) {
			t.Errorf("%s: qty = %v, live_capped = %v; want a proposal capped to zero", what, quote["qty"], quote["live_capped"])
		}
		hasPlan := quote["buy"] != nil
		sawPlan, sawNoPlan = sawPlan || hasPlan, sawNoPlan || !hasPlan
	}
	if !sawPlan || !sawNoPlan {
		t.Errorf("the selected Quotes produced a plan = %t and no plan = %t; want both variants", sawPlan, sawNoPlan)
	}

	// -- POST .../decisions: the fixture's members, filled from the live row ----
	decisionFixture := decodeContractObject(t, "decision-request.json", pluginContractBody(t, "decision-request.json"))
	item := recommendation.Items[0]
	decision := map[string]any{}
	for member := range decisionFixture {
		decision[member] = nil
	}
	decision["decision_id"] = newIdempotencyKey(t)
	decision["recommendation_id"] = recommendation.RecommendationID
	decision["item_id"] = item.ItemID
	decision["action"] = "accept"
	decision["buy"], decision["sell"], decision["qty"], decision["net_unit"] = item.Buy, item.Sell, item.Qty, item.NetUnit
	for member, value := range decision {
		if value == nil {
			t.Fatalf("the live Decision has no value for the fixture member %q", member)
		}
	}
	body, err := json.Marshal(decision)
	if err != nil {
		t.Fatal(err)
	}
	status, raw, _ = recommendationsCall{baseURL: proc.BaseURL, path: scope + "/decisions", body: string(body), bearer: token}.send(t)
	if status != http.StatusOK {
		t.Fatalf("POST .../decisions with the Plugin's body shape = %d: %s", status, raw)
	}
	ack := decodeContractObject(t, "decision response", []byte(raw))
	requireShapeOfFixtures(t, "decision response", ack, decodeContractObject(t, "decision-response.json", pluginContractBody(t, "decision-response.json")))
	requireCharacter("decision response", ack)
	if ack["recorded"] != true {
		t.Errorf("first Decision = %s, want recorded:true", raw)
	}
	// The Plugin's retry of the same decision id is acknowledged, not stored twice.
	status, raw, _ = recommendationsCall{baseURL: proc.BaseURL, path: scope + "/decisions", body: string(body), bearer: token}.send(t)
	if status != http.StatusOK || decodeContractObject(t, "retry response", []byte(raw))["recorded"] != false {
		t.Errorf("identical retry = %d %s, want 200 recorded:false", status, raw)
	}

	// -- the shared error body --------------------------------------------------
	// One idempotency key answering different inputs is the 409 the Plugin
	// must tell apart from a transport failure.
	reused := recommendationsCall{baseURL: proc.BaseURL, bearer: token, key: newIdempotencyKey(t)}
	reused.body = `{"active_offers":[],"gold":1000,"slots":1}`
	if status, raw, _ := reused.send(t); status != http.StatusOK {
		t.Fatalf("first use of the key = %d: %s", status, raw)
	}
	reused.body = `{"active_offers":[],"gold":2000,"slots":1}`
	status, raw, _ = reused.send(t)
	if status != http.StatusConflict {
		t.Fatalf("the same key with other inputs = %d: %s, want 409", status, raw)
	}
	errorBody := decodeContractObject(t, "409 body", []byte(raw))
	requireShapeOfFixtures(t, "409 body", errorBody, decodeContractObject(t, "error-response.json", pluginContractBody(t, "error-response.json")))
	if errorBody["code"] != "idempotency_key_reused" {
		t.Errorf("409 code = %v, want idempotency_key_reused", errorBody["code"])
	}
}

// TestWebPluginInactiveRefusalCarriesTheCharacterTheDTOReads: an advice
// request for a linked Character without a slot is the 403 the Plugin reads
// as an access change rather than a lost scope, carrying the Character in the
// shape of character-inactive-response.json, with the Account's capacity.
func TestWebPluginInactiveRefusalCarriesTheCharacterTheDTOReads(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	token := issuePluginBearer(t, proc, recEmailA, "")
	if status, raw := detectAsPlugin(t, proc, token, e2eDetectionBody("1", "Seeded", "unknown")); status != http.StatusOK {
		t.Fatalf("detecting the seeded Character = %d: %s", status, raw)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
		VALUES (?, ?, 1002, 'unknown', 2)`, e2eAltCharacterID, recUserA); err != nil {
		t.Fatal(err)
	}
	db.Close()
	status, raw := detectAsPlugin(t, proc, token, e2eDetectionBody("1002", "Alt", "member"))
	if status != http.StatusOK || !strings.Contains(raw, `"outcome":"inactive"`) {
		t.Fatalf("detecting the unassigned Character = %d: %s", status, raw)
	}

	request := pluginContractBody(t, "recommendation-request.json")
	status, raw, _ = recommendationsCall{baseURL: proc.BaseURL, path: "/api/characters/" + e2eAltCharacterID + "/recommendations",
		body: string(request), bearer: token, key: newIdempotencyKey(t)}.send(t)
	if status != http.StatusForbidden {
		t.Fatalf("Recommendation for the inactive Character = %d: %s, want 403", status, raw)
	}
	live := decodeContractObject(t, "403 body", []byte(raw))
	fixture := decodeContractObject(t, "character-inactive-response.json", pluginContractBody(t, "character-inactive-response.json"))
	requireShapeOfFixtures(t, "403 body", live, fixture)
	character, _ := live["character"].(map[string]any)
	detection := decodeContractObject(t, "character-detection-response-inactive.json", pluginContractBody(t, "character-detection-response-inactive.json"))
	requireShapeOfFixtures(t, "403 character", character, fixture["character"].(map[string]any), detection["character"].(map[string]any))
	decision, _ := character["access_decision"].(map[string]any)
	if live["code"] != "character_inactive" || character["character_id"] != e2eAltCharacterID ||
		decision["state"] != "inactive" || decision["reason"] != "no_capacity" || fmt.Sprint(character["slot_capacity"]) != "1" {
		t.Errorf("403 = %s, want this Character inactive for want of its one slot", raw)
	}
}

// TestWebPluginScopeFailuresCarryTheErrorBodyTheDTOReads: a credential whose
// scope does not cover a route is a 403 with the {detail, code} body, and the
// Plugin's Decision route needs decisions:write, which recommendations:read
// alone does not give it.
func TestWebPluginScopeFailuresCarryTheErrorBodyTheDTOReads(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	readOnly := issuePluginBearer(t, proc, recEmailA, "recommendations:read")
	errorFixture := decodeContractObject(t, "error-response.json", pluginContractBody(t, "error-response.json"))

	decision := `{"decision_id":"d-1","recommendation_id":1,"item_id":555,"action":"skip","buy":1,"sell":2,"qty":0,"net_unit":1.5}`
	status, raw, _ := recommendationsCall{baseURL: proc.BaseURL, path: "/api/decisions", body: decision, bearer: readOnly}.send(t)
	if status != http.StatusForbidden {
		t.Fatalf("Decision with recommendations:read only = %d: %s, want 403", status, raw)
	}
	body := decodeContractObject(t, "403 body", []byte(raw))
	requireShapeOfFixtures(t, "403 body", body, errorFixture)
	if body["code"] != "insufficient_scope" {
		t.Errorf("403 code = %v, want insufficient_scope", body["code"])
	}

	// And the converse: decisions:write alone cannot read a Recommendation or a Quote.
	writeOnly := issuePluginBearer(t, proc, recEmailB, "decisions:write")
	status, raw, _ = recommendationsCall{baseURL: proc.BaseURL, body: `{"active_offers":[],"gold":1,"slots":1}`, bearer: writeOnly, key: newIdempotencyKey(t)}.send(t)
	if status != http.StatusForbidden || !strings.Contains(raw, "insufficient_scope") {
		t.Errorf("Recommendation with decisions:write only = %d: %s, want 403 insufficient_scope", status, raw)
	}
	status, raw, _ = getQuotePath(t, nil, proc.BaseURL, "/api/quote/"+strconv.Itoa(recWater)+"?active_offers=[]&horizon=240&gold=1&slots=1", writeOnly)
	if status != http.StatusForbidden || !strings.Contains(raw, "insufficient_scope") {
		t.Errorf("Quote with decisions:write only = %d: %s, want 403 insufficient_scope", status, raw)
	}
}

// TestWebPluginRefusesTheLegacyShapes: with a valid Plugin credential the
// authenticated server still serves none of the shipped Plugin's old
// contracts -- no GET recommendation route, no comma-separated exclusion, no
// Decision without its id, no run_id for the recommendation id. Local mode,
// the only server that ever served them, is gone.
func TestWebPluginRefusesTheLegacyShapes(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	token := issuePluginBearer(t, proc, recEmailA, "")

	status, never, _ := getQuotePath(t, nil, proc.BaseURL, "/api/never-registered?gold=1000000&active_offers=[]&horizon=480", token)
	status2, legacy, _ := getQuotePath(t, nil, proc.BaseURL, "/api/recommendations?gold=1000000&active_offers=[]&horizon=480&skip=1,2", token)
	if status2 != status || legacy != never || strings.Contains(legacy, `"items"`) {
		t.Errorf("GET /api/recommendations = %d: %s, want it answered like an unregistered path (%d: %s)", status2, legacy, status, never)
	}

	for name, call := range map[string]recommendationsCall{
		"comma-separated skip string": {body: `{"active_offers":[],"gold":1000,"slots":1,"skip":"1,2"}`},
		"comma-separated holding":     {body: `{"active_offers":[],"gold":1000,"slots":1,"holding":"3,4"}`},
		"skip in the query":           {path: "/api/recommendations?skip=1,2", body: `{"active_offers":[],"gold":1000,"slots":1}`},
		"gold in the query":           {path: "/api/recommendations?gold=1000", body: `{"active_offers":[],"gold":1000,"slots":1}`},
		"seconds-based timestamp":     {body: `{"active_offers":[],"gold":1000,"slots":1,"generated_at":1787273002}`},
		"slots omitted":               {body: `{"active_offers":[],"gold":1000}`},
	} {
		call.baseURL, call.bearer, call.key = proc.BaseURL, token, newIdempotencyKey(t)
		if got, raw, _ := call.send(t); got != http.StatusUnprocessableEntity {
			t.Errorf("%s: POST /api/recommendations = %d: %s, want 422", name, got, raw)
		}
	}
	// No Idempotency-Key is a 422 too: the Plugin cannot poll unkeyed.
	if got, raw, _ := (recommendationsCall{baseURL: proc.BaseURL, bearer: token, body: `{"active_offers":[],"gold":1000,"slots":1}`}).send(t); got != http.StatusUnprocessableEntity {
		t.Errorf("unkeyed POST /api/recommendations = %d: %s, want 422", got, raw)
	}

	const fields = `"item_id":555,"action":"skip","buy":1,"sell":2,"qty":0,"net_unit":1.5`
	for name, body := range map[string]string{
		"no decision_id":                  `{"recommendation_id":1,` + fields + `}`,
		"null decision_id":                `{"decision_id":null,"recommendation_id":1,` + fields + `}`,
		"run_id for recommendation_id":    `{"decision_id":"d-1","run_id":1,` + fields + `}`,
		"run_id beside recommendation_id": `{"decision_id":"d-1","recommendation_id":1,"run_id":1,` + fields + `}`,
	} {
		if got, raw, _ := (recommendationsCall{baseURL: proc.BaseURL, path: "/api/decisions", bearer: token, body: body}).send(t); got != http.StatusUnprocessableEntity {
			t.Errorf("%s: POST /api/decisions = %d: %s, want 422", name, got, raw)
		}
	}
}
