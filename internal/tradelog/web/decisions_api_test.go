package web

// decisions_api_test.go covers POST /api/decisions through
// SecureHandler with real cookie sessions, real minted Plugin credentials and
// a real journal: who may call it, the strict body, Recommendation and
// Suggestion ownership, the on-screen compatibility rule, idempotency and the
// per-Account allowance.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/time/rate"

	"github.com/zachjustice/quality-flipping-algorithm/internal/ratelimit"
)

// decisionFixture is a recFixture whose Account A already holds one served
// Recommendation, and Account B one of its own.
type decisionFixture struct {
	*recFixture
	recA, recB recommendationResponse
	// shown is the first item of recA; absent is an item recA did not return.
	shown  recommendationItem
	absent int64
}

func newDecisionFixture(t *testing.T) *decisionFixture {
	t.Helper()
	f := newRecFixture(t)
	f.tick(t)
	df := &decisionFixture{recFixture: f}
	df.recA = decodeRecs(t, postRecs(f.a, `{"active_offers":[],"gold":5000000,"slots":3}`))
	df.recB = decodeRecs(t, postRecs(f.b, `{"active_offers":[],"gold":5000000,"slots":3}`))
	if len(df.recA.Items) == 0 {
		t.Fatal("fixture Recommendation returned no items")
	}
	df.shown = df.recA.Items[0]
	returned := map[int64]bool{}
	for _, it := range df.recA.Items {
		returned[it.ItemID] = true
	}
	for _, id := range []int64{recFree, recMembers, recBlacklisted, recThin, recPricey} {
		if !returned[id] {
			df.absent = id
			break
		}
	}
	if df.absent == 0 {
		t.Fatal("fixture Recommendation returned every market item")
	}
	return df
}

// decisionJSON is a valid decision body for it, with the given decision id.
func decisionJSON(id string, recID int64, it recommendationItem, action string) string {
	return fmt.Sprintf(`{"decision_id":%q,"recommendation_id":%d,"item_id":%d,"action":%q,"buy":%d,"sell":%d,"qty":%d,"net_unit":%s}`,
		id, recID, it.ItemID, action, it.Buy, it.Sell, it.Qty, jsonFloat(it.NetUnit))
}

func jsonFloat(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}

func postDecision(c *authClient, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.do(http.MethodPost, c.char("/decisions"), []byte(body),
		map[string]string{"X-CSRF-Token": csrfFor(c.t, c), "Content-Type": "application/json"})
}

func postDecisionAsPlugin(s *Server, token, body string) *httptest.ResponseRecorder {
	req := pluginRequest(http.MethodPost, bearerChar(token, "/decisions"), []byte(body), token)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	return rr
}

func wantRecorded(t *testing.T, rr *httptest.ResponseRecorder, want bool) {
	t.Helper()
	var got struct {
		Recorded *bool `json:"recorded"`
	}
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &got) != nil || got.Recorded == nil || *got.Recorded != want {
		t.Fatalf("response = %d %s, want 200 recorded=%t", rr.Code, rr.Body.String(), want)
	}
}

type decisionRow struct {
	userID, action, decisionID string
	deviceID                   *string
	recID, itemID, buy, sell   int64
	qty                        int64
	netUnit                    float64
	decidedAtMs                int64
	offerUUID                  *string
}

func decisionRows(t *testing.T, f *decisionFixture) []decisionRow {
	t.Helper()
	rows, err := openJournalFile(t, f.s.journalPath).Query(
		`SELECT user_id, action, decision_id, device_id, recommendation_id, item_id, buy, sell, qty, net_unit, decided_at_ms, offer_uuid
		 FROM decisions ORDER BY row_id`)
	if err != nil {
		t.Fatalf("query decisions: %v", err)
	}
	defer rows.Close()
	var out []decisionRow
	for rows.Next() {
		var r decisionRow
		if err := rows.Scan(&r.userID, &r.action, &r.decisionID, &r.deviceID, &r.recID, &r.itemID,
			&r.buy, &r.sell, &r.qty, &r.netUnit, &r.decidedAtMs, &r.offerUUID); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestDecisionsRecordAcceptAndSkipExactlyAsSubmitted(t *testing.T) {
	f := newDecisionFixture(t)
	f.nowMs.Store(recScoreMs) // snapshot clock only; decision time is the server clock.

	accept := f.shown
	smaller := accept
	smaller.Qty = accept.Qty - 1 // a smaller order than the Suggestion's is allowed.
	wantRecorded(t, postDecision(f.a, decisionJSON("click-accept", f.recA.RecommendationID, smaller, "accept")), true)
	skipItem := f.recA.Items[len(f.recA.Items)-1]
	wantRecorded(t, postDecision(f.a, decisionJSON("click-skip", f.recA.RecommendationID, skipItem, "skip")), true)

	rows := decisionRows(t, f)
	if len(rows) != 2 {
		t.Fatalf("stored %d decisions, want 2: %+v", len(rows), rows)
	}
	a := rows[0]
	if a.userID != string(recOwnerA) || a.action != "accept" || a.decisionID != "click-accept" ||
		a.recID != f.recA.RecommendationID || a.itemID != accept.ItemID ||
		a.buy != accept.Buy || a.sell != accept.Sell || a.qty != smaller.Qty || a.netUnit != accept.NetUnit {
		t.Errorf("accept row = %+v, want the submitted on-screen fields", a)
	}
	if a.deviceID != nil || a.offerUUID != nil || a.decidedAtMs <= 0 {
		t.Errorf("accept provenance = device %v offer %v at %d, want a Browser decision stamped by the server", a.deviceID, a.offerUUID, a.decidedAtMs)
	}
	if s := rows[1]; s.action != "skip" || s.itemID != skipItem.ItemID || s.qty != skipItem.Qty {
		t.Errorf("skip row = %+v", s)
	}
}

func TestDecisionsAreIdempotentAndScopedPerAccount(t *testing.T) {
	f := newDecisionFixture(t)
	first := decisionJSON("same-id", f.recA.RecommendationID, f.shown, "accept")
	wantRecorded(t, postDecision(f.a, first), true)
	wantRecorded(t, postDecision(f.a, first), false)
	if n := len(decisionRows(t, f)); n != 1 {
		t.Fatalf("%d rows after an identical retry, want 1", n)
	}

	changed := decisionJSON("same-id", f.recA.RecommendationID, f.shown, "skip")
	rr := postDecision(f.a, changed)
	if rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), "decision_id_reused") {
		t.Errorf("conflicting reuse = %d %s, want 409 decision_id_reused", rr.Code, rr.Body.String())
	}
	smaller := f.shown
	smaller.Qty--
	if rr := postDecision(f.a, decisionJSON("same-id", f.recA.RecommendationID, smaller, "accept")); rr.Code != http.StatusConflict {
		t.Errorf("reuse with another qty = %d, want 409", rr.Code)
	}
	if rows := decisionRows(t, f); len(rows) != 1 || rows[0].action != "accept" {
		t.Fatalf("rows after conflicts = %+v, want the first untouched", rows)
	}

	// The same id is Account B's own, independent of A's.
	wantRecorded(t, postDecision(f.b, decisionJSON("same-id", f.recB.RecommendationID, f.recB.Items[0], "skip")), true)
	if rows := decisionRows(t, f); len(rows) != 2 || rows[1].userID != string(recOwnerB) {
		t.Fatalf("rows = %+v, want A's and B's", rows)
	}
}

func TestDecisionsUnknownForeignAndAbsentSuggestionsAreOneIndistinguishable404(t *testing.T) {
	f := newDecisionFixture(t)
	absent := f.shown
	absent.ItemID = f.absent

	var first *httptest.ResponseRecorder
	for name, body := range map[string]string{
		"foreign Recommendation":      decisionJSON("n1", f.recB.RecommendationID, f.shown, "accept"),
		"unknown Recommendation":      decisionJSON("n2", 987_654, f.shown, "accept"),
		"item the run did not return": decisionJSON("n3", f.recA.RecommendationID, absent, "accept"),
		"item never in any run":       decisionJSON("n4", f.recA.RecommendationID, recommendationItem{ItemID: 424242, Buy: 1, Sell: 2, Qty: 1, NetUnit: 1}, "skip"),
	} {
		rr := postDecision(f.a, body)
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s = %d %s, want 404", name, rr.Code, rr.Body.String())
			continue
		}
		if first == nil {
			first = rr
		} else if rr.Body.String() != first.Body.String() {
			t.Errorf("%s body = %s, differs from %s", name, rr.Body.String(), first.Body.String())
		}
	}
	if n := len(decisionRows(t, f)); n != 0 {
		t.Errorf("%d decisions stored by refused requests", n)
	}
}

func TestDecisionsRejectValuesOutsideTheCompatibilityRule(t *testing.T) {
	f := newDecisionFixture(t)
	for name, mutate := range map[string]func(*recommendationItem){
		"buy differs":      func(it *recommendationItem) { it.Buy++ },
		"sell differs":     func(it *recommendationItem) { it.Sell-- },
		"qty above saved":  func(it *recommendationItem) { it.Qty++ },
		"net_unit differs": func(it *recommendationItem) { it.NetUnit += 0.25 },
	} {
		it := f.shown
		mutate(&it)
		rr := postDecision(f.a, decisionJSON("c-"+name, f.recA.RecommendationID, it, "accept"))
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d %s, want 422", name, rr.Code, rr.Body.String())
		}
	}
	zero := f.shown
	zero.Qty = 0
	wantRecorded(t, postDecision(f.a, decisionJSON("zero-qty", f.recA.RecommendationID, zero, "skip")), true)
	if rows := decisionRows(t, f); len(rows) != 1 || rows[0].qty != 0 {
		t.Errorf("rows = %+v, want only the qty 0 skip", rows)
	}
}

func TestDecisionsRejectEveryMalformedBodyBeforeAnyWrite(t *testing.T) {
	f := newDecisionFixture(t)
	good := fmt.Sprintf(`"recommendation_id":%d,"item_id":%d,"action":"accept","buy":%d,"sell":%d,"qty":%d,"net_unit":%s`,
		f.recA.RecommendationID, f.shown.ItemID, f.shown.Buy, f.shown.Sell, f.shown.Qty, jsonFloat(f.shown.NetUnit))
	field := func(name, value string) string { // good with one field replaced
		out := []string{}
		for _, part := range strings.Split(good, ",\"") {
			part = strings.TrimPrefix(part, `"`)
			if strings.HasPrefix(part, name+`"`) {
				part = name + `":` + value
			}
			out = append(out, `"`+part)
		}
		return `{"decision_id":"d",` + strings.Join(out, ",") + `}`
	}
	without := func(name string) string {
		return strings.Replace(field(name, "0"), `"`+name+`":0`, `"x_`+name+`":0`, 1)
	}
	long := strings.Repeat("a", 129)
	for name, body := range map[string]string{
		"empty body":                ``,
		"not an object":             `[]`,
		"trailing value":            `{"decision_id":"d",` + good + `} {}`,
		"unknown field":             strings.Replace(`{"decision_id":"d",`+good+`}`, `"buy"`, `"user_id":"x","buy"`, 1),
		"duplicate field":           strings.Replace(`{"decision_id":"d",`+good+`}`, `"buy"`, `"buy":1,"buy"`, 1),
		"legacy run_id":             strings.Replace(`{"decision_id":"d",`+good+`}`, `"recommendation_id"`, `"run_id"`, 1),
		"missing decision_id":       `{` + good + `}`,
		"blank decision_id":         strings.Replace(`{"decision_id":"d",`+good+`}`, `"d"`, `"  "`, 1),
		"129-byte decision_id":      strings.Replace(`{"decision_id":"d",`+good+`}`, `"d"`, `"`+long+`"`, 1),
		"null decision_id":          strings.Replace(`{"decision_id":"d",`+good+`}`, `"d"`, `null`, 1),
		"numeric decision_id":       strings.Replace(`{"decision_id":"d",`+good+`}`, `"d"`, `7`, 1),
		"invalid UTF-8 decision_id": "{\"decision_id\":\"\xff\"," + good + "}",
		"missing recommendation_id": without("recommendation_id"),
		"missing net_unit":          without("net_unit"),
		"zero recommendation_id":    field("recommendation_id", "0"),
		"negative item_id":          field("item_id", "-5"),
		"fractional buy":            field("buy", "1.5"),
		"exponent sell":             field("sell", "1e2"),
		"negative qty":              field("qty", "-1"),
		"overflowing qty":           field("qty", "99999999999999999999"),
		"unsafe integer buy":        field("buy", "9007199254740992"),
		"string buy":                field("buy", `"100"`),
		"null qty":                  field("qty", "null"),
		"bool item_id":              field("item_id", "true"),
		"bad action":                field("action", `"maybe"`),
		"numeric action":            field("action", "1"),
		"string net_unit":           field("net_unit", `"1.5"`),
		"non-finite net_unit":       field("net_unit", "1e999"),
		"null net_unit":             field("net_unit", "null"),
	} {
		if rr := postDecision(f.a, body); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d %s, want 422", name, rr.Code, rr.Body.String())
		}
	}
	if rr := f.a.do(http.MethodPost, f.a.char("/decisions?x=1"), []byte(`{}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, f.a), "Content-Type": "application/json"}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("query parameter = %d, want 422", rr.Code)
	}
	if rr := f.a.do(http.MethodPost, f.a.char("/decisions"), []byte(`{}`),
		map[string]string{"X-CSRF-Token": csrfFor(t, f.a), "Content-Type": "text/plain"}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("non-JSON content type = %d, want 422", rr.Code)
	}
	huge := `{"decision_id":"` + strings.Repeat("a", maxDecisionsBodyBytes) + `"}`
	if rr := postDecision(f.a, huge); rr.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body = %d, want 413", rr.Code)
	}
	if n := len(decisionRows(t, f)); n != 0 {
		t.Errorf("%d decisions stored by malformed requests", n)
	}
}

func TestDecisionsAuthorizationBrowserCSRFAndPluginScopes(t *testing.T) {
	f := newDecisionFixture(t)
	body := decisionJSON("auth-1", f.recA.RecommendationID, f.shown, "accept")

	anon := newAuthClient(t, f.s)
	if rr := anon.do(http.MethodPost, charPath(recOwnerA, "/decisions"), []byte(body), map[string]string{"Content-Type": "application/json"}); rr.Code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", rr.Code)
	}
	if rr := postDecision(loginAs(t, f.s, recEmailP), body); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "email_verification_required") {
		t.Errorf("pending = %d %s, want 403 email_verification_required", rr.Code, rr.Body.String())
	}
	if rr := f.a.do(http.MethodPost, f.a.char("/decisions"), []byte(body), map[string]string{"Content-Type": "application/json"}); rr.Code != http.StatusForbidden {
		t.Errorf("Browser without CSRF = %d, want 403: %s", rr.Code, rr.Body.String())
	}
	readOnly := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	// Scopes are canonicalized to the whole fixed set only when requested in
	// full, so a recommendations:read-only credential must be refused by name.
	if rr := postDecisionAsPlugin(f.s, readOnly, body); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "insufficient_scope") {
		t.Errorf("Plugin with only recommendations:read = %d %s, want 403 insufficient_scope", rr.Code, rr.Body.String())
	}
	if n := len(decisionRows(t, f)); n != 0 {
		t.Fatalf("%d decisions stored by refused requests", n)
	}

	write := issuePluginBearer(t, f.s, f.a, "decisions:write")
	wantRecorded(t, postDecisionAsPlugin(f.s, write, body), true)

	me := httptest.NewRecorder()
	f.s.SecureHandler().ServeHTTP(me, pluginRequest(http.MethodGet, "/api/me", nil, write))
	deviceID := decode[meResponse](t, me.Body.Bytes()).DeviceID
	rows := decisionRows(t, f)
	if deviceID == nil || len(rows) != 1 || rows[0].deviceID == nil || *rows[0].deviceID != *deviceID || rows[0].userID != string(recOwnerA) {
		t.Fatalf("rows = %+v, device %v; want A's decision stamped with the Plugin's Linked device", rows, deviceID)
	}

	// Provenance in the body is an unknown field, never an authority.
	smuggled := strings.Replace(body, `"decision_id":"auth-1"`, `"decision_id":"auth-2","device_id":"x"`, 1)
	if rr := postDecisionAsPlugin(f.s, write, smuggled); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("body naming a device = %d, want 422", rr.Code)
	}
	// Another Account's Plugin cannot decide on A's Recommendation.
	bToken := issuePluginBearer(t, f.s, f.b, "decisions:write")
	if rr := postDecisionAsPlugin(f.s, bToken, strings.Replace(body, "auth-1", "auth-b", 1)); rr.Code != http.StatusNotFound {
		t.Errorf("B's Plugin on A's Recommendation = %d, want 404", rr.Code)
	}
}

func TestDecisionsAreLimitedTo60PerMinutePerAccount(t *testing.T) {
	f := newDecisionFixture(t)
	// The bucket refills a token a second, so a slow runner could earn a 61st
	// mid-test; the test is about the shared burst, not the rate.
	slowRefill := decisionLimiterConfig
	slowRefill.Rate = rate.Every(time.Hour)
	f.s.limits.decisions = ratelimit.NewRegistry(slowRefill)
	write := issuePluginBearer(t, f.s, f.a, "decisions:write")
	for i := 0; i < 60; i++ {
		// Alternate credentials: the allowance is the Account's, not a session's.
		body := decisionJSON(uuid.NewString(), f.recA.RecommendationID, f.shown, "skip")
		var rr *httptest.ResponseRecorder
		if i%2 == 0 {
			rr = postDecision(f.a, body)
		} else {
			rr = postDecisionAsPlugin(f.s, write, body)
		}
		wantRecorded(t, rr, true)
	}
	over := decisionJSON(uuid.NewString(), f.recA.RecommendationID, f.shown, "skip")
	for name, rr := range map[string]*httptest.ResponseRecorder{
		"Browser": postDecision(f.a, over), "Plugin": postDecisionAsPlugin(f.s, write, over),
	} {
		if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
			t.Errorf("%s request 61 = %d, Retry-After %q, want 429 with guidance", name, rr.Code, rr.Header().Get("Retry-After"))
		}
	}
	if n := len(decisionRows(t, f)); n != 60 {
		t.Errorf("%d decisions stored, want exactly the 60 admitted", n)
	}
	// Account B is unaffected.
	wantRecorded(t, postDecision(f.b, decisionJSON("b-1", f.recB.RecommendationID, f.recB.Items[0], "accept")), true)
}
