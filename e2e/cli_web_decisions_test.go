package e2e

// POST /api/decisions, driven against the compiled `flip web` binary over real
// HTTPS. Every Decision here names a Recommendation the same process served
// from POST /api/recommendations, so what is under test is the whole owned
// path: Principal -> allowance -> strict body -> the Account's saved Suggestion
// -> the on-screen compatibility rule -> idempotent insert.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

const (
	decisionBodyA = `{"active_offers":[],"gold":1000000000,"slots":8}`
	// decisionBodyB buys one Slot's worth: only Water clears B's floors.
	decisionBodyB = `{"active_offers":[],"gold":100000,"slots":1}`
)

type decisionsFixture struct {
	w      *harness.Workdir
	proc   *harness.WebProcess
	a, b   *http.Client
	recA   e2eRecommendation
	recB   e2eRecommendation
	nextID int
}

func newDecisionsFixture(t *testing.T) *decisionsFixture {
	t.Helper()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	f := &decisionsFixture{w: w, proc: proc, a: loginFollowing(t, proc, recEmailA), b: loggedInClient(t, proc, recEmailB)}
	f.recA = waitForSnapshot(t, f.a, proc.BaseURL, decisionBodyA)
	f.recB = mustRecommend(t, f.b, proc.BaseURL, decisionBodyB)
	if len(f.recA.Items) < 2 || len(f.recB.Items) != 1 {
		t.Fatalf("fixture Recommendations = %+v / %+v", f.recA.Items, f.recB.Items)
	}
	return f
}

// decisionPayload is the exact body for one on-screen item.
func decisionPayload(id string, recommendationID int64, it e2eRecommendationItem, action string) string {
	net, _ := json.Marshal(it.NetUnit)
	return fmt.Sprintf(`{"decision_id":%q,"recommendation_id":%d,"item_id":%d,"action":%q,"buy":%d,"sell":%d,"qty":%d,"net_unit":%s}`,
		id, recommendationID, it.ItemID, action, it.Buy, it.Sell, it.Qty, net)
}

// postDecisionBrowser sends a Browser POST; csrf "" fetches a fresh token and
// "-" sends none.
func postDecisionBrowser(t *testing.T, f *decisionsFixture, client *http.Client, body, csrf string) (int, string, http.Header) {
	t.Helper()
	return recommendationsCall{client: client, baseURL: f.proc.BaseURL, path: "/api/decisions", body: body, csrf: csrf}.send(t)
}

// postDecisionPlugin sends the Plugin's own request shape: bearer, no cookie, no CSRF.
func postDecisionPlugin(t *testing.T, f *decisionsFixture, token, body string) (int, string, http.Header) {
	t.Helper()
	return recommendationsCall{baseURL: f.proc.BaseURL, path: "/api/decisions", body: body, bearer: token}.send(t)
}

func wantRecordedE2E(t *testing.T, status int, raw string, want bool) {
	t.Helper()
	var got struct {
		Recorded *bool `json:"recorded"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(raw), &got) != nil || got.Recorded == nil || *got.Recorded != want {
		t.Fatalf("POST /api/decisions = %d %s, want 200 recorded=%t", status, raw, want)
	}
}

type persistedDecision struct {
	userID, decisionID, action string
	deviceID                   sql.NullString
	recommendationID, itemID   int64
	buy, sell, qty             int64
	netUnit                    float64
	decidedAtMs                int64
}

func persistedDecisions(t *testing.T, w *harness.Workdir) []persistedDecision {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	rows, err := db.Query(`SELECT user_id, decision_id, action, device_id, recommendation_id, item_id, buy, sell, qty, net_unit, decided_at_ms
		FROM decisions ORDER BY row_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []persistedDecision
	for rows.Next() {
		var d persistedDecision
		if err := rows.Scan(&d.userID, &d.decisionID, &d.action, &d.deviceID, &d.recommendationID, &d.itemID,
			&d.buy, &d.sell, &d.qty, &d.netUnit, &d.decidedAtMs); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func TestWebDecisionsRecordAcceptAndSkipWithTheExactOnScreenFields(t *testing.T) {
	t.Parallel()
	f := newDecisionsFixture(t)
	accept, skip := f.recA.Items[0], f.recA.Items[1]
	// A smaller order than the Suggestion's stays within the compatibility rule.
	placed := accept
	placed.Qty = accept.Qty / 2

	status, raw, header := postDecisionBrowser(t, f, f.a, decisionPayload("e2e-accept", f.recA.RecommendationID, placed, "accept"), "")
	wantRecordedE2E(t, status, raw, true)
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	status, raw, _ = postDecisionBrowser(t, f, f.a, decisionPayload("e2e-skip", f.recA.RecommendationID, skip, "skip"), "")
	wantRecordedE2E(t, status, raw, true)

	rows := persistedDecisions(t, f.w)
	if len(rows) != 2 {
		t.Fatalf("persisted %d decisions, want 2: %+v", len(rows), rows)
	}
	want := []persistedDecision{
		{userID: recUserA, decisionID: "e2e-accept", action: "accept", recommendationID: f.recA.RecommendationID,
			itemID: accept.ItemID, buy: accept.Buy, sell: accept.Sell, qty: placed.Qty, netUnit: accept.NetUnit},
		{userID: recUserA, decisionID: "e2e-skip", action: "skip", recommendationID: f.recA.RecommendationID,
			itemID: skip.ItemID, buy: skip.Buy, sell: skip.Sell, qty: skip.Qty, netUnit: skip.NetUnit},
	}
	for i, r := range rows {
		got := r
		if got.decidedAtMs <= 0 || got.deviceID.Valid {
			t.Errorf("row %d provenance = device %v at %d, want a Browser decision stamped by the server", i, got.deviceID, got.decidedAtMs)
		}
		got.decidedAtMs, got.deviceID = 0, sql.NullString{}
		if got != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got, want[i])
		}
	}
}

func TestWebDecisionsAreIdempotentPerAccount(t *testing.T) {
	t.Parallel()
	f := newDecisionsFixture(t)
	item := f.recA.Items[0]
	body := decisionPayload("e2e-same", f.recA.RecommendationID, item, "accept")

	status, raw, _ := postDecisionBrowser(t, f, f.a, body, "")
	wantRecordedE2E(t, status, raw, true)
	status, raw, _ = postDecisionBrowser(t, f, f.a, body, "")
	wantRecordedE2E(t, status, raw, false)

	for name, changed := range map[string]string{
		"action": decisionPayload("e2e-same", f.recA.RecommendationID, item, "skip"),
		"item":   decisionPayload("e2e-same", f.recA.RecommendationID, f.recA.Items[1], "accept"),
		"qty":    decisionPayload("e2e-same", f.recA.RecommendationID, e2eRecommendationItem{ItemID: item.ItemID, Buy: item.Buy, Sell: item.Sell, Qty: item.Qty - 1, NetUnit: item.NetUnit}, "accept"),
	} {
		status, raw, _ = postDecisionBrowser(t, f, f.a, changed, "")
		if status != http.StatusConflict || !strings.Contains(raw, "decision_id_reused") {
			t.Errorf("reuse with a changed %s = %d %s, want 409", name, status, raw)
		}
	}
	if rows := persistedDecisions(t, f.w); len(rows) != 1 || rows[0].action != "accept" || rows[0].itemID != item.ItemID {
		t.Fatalf("rows = %+v, want exactly the first decision, unchanged", rows)
	}

	// B's use of the same id is independent of A's.
	status, raw, _ = postDecisionBrowser(t, f, f.b, decisionPayload("e2e-same", f.recB.RecommendationID, f.recB.Items[0], "skip"), "")
	wantRecordedE2E(t, status, raw, true)
	rows := persistedDecisions(t, f.w)
	if len(rows) != 2 || rows[1].userID != recUserB || rows[1].decisionID != "e2e-same" {
		t.Fatalf("rows = %+v, want A's then B's", rows)
	}
}

func TestWebDecisionsUnownedUnknownAndUnsuggestedAre404Alike(t *testing.T) {
	t.Parallel()
	f := newDecisionsFixture(t)
	water := f.recB.Items[0]
	// Earth rune appears in A's Recommendation. B can get a Quote for it
	// without having received it as a Suggestion.
	var earth e2eRecommendationItem
	for _, it := range f.recA.Items {
		if it.ItemID == recEarth {
			earth = it
		}
	}
	if earth.ItemID == 0 {
		t.Fatalf("A's Recommendation has no Earth rune: %+v", f.recA.Items)
	}
	cases := map[string]string{
		"foreign Recommendation": decisionPayload("e2e-n1", f.recA.RecommendationID, f.recA.Items[0], "accept"), // posted by B below
		"unknown Recommendation": decisionPayload("e2e-n2", 987654321, water, "accept"),
		"absent Suggestion":      decisionPayload("e2e-n3", f.recB.RecommendationID, earth, "accept"),
		"item never in a run":    decisionPayload("e2e-n4", f.recB.RecommendationID, e2eRecommendationItem{ItemID: 4151, Buy: 1, Sell: 2, Qty: 1}, "skip"),
	}
	var first string
	for name, body := range cases {
		status, raw, _ := postDecisionBrowser(t, f, f.b, body, "")
		if status != http.StatusNotFound {
			t.Errorf("%s = %d %s, want 404", name, status, raw)
			continue
		}
		if first == "" {
			first = raw
		} else if raw != first {
			t.Errorf("%s body = %s, differs from %s", name, raw, first)
		}
	}
	if rows := persistedDecisions(t, f.w); len(rows) != 0 {
		t.Errorf("refused requests persisted %+v", rows)
	}
}

func TestWebDecisionsRejectValuesOutsideTheCompatibilityRule(t *testing.T) {
	t.Parallel()
	f := newDecisionsFixture(t)
	for name, mutate := range map[string]func(*e2eRecommendationItem){
		"buy":      func(it *e2eRecommendationItem) { it.Buy++ },
		"sell":     func(it *e2eRecommendationItem) { it.Sell-- },
		"qty":      func(it *e2eRecommendationItem) { it.Qty++ },
		"net_unit": func(it *e2eRecommendationItem) { it.NetUnit += 0.5 },
	} {
		it := f.recA.Items[0]
		mutate(&it)
		status, raw, _ := postDecisionBrowser(t, f, f.a, decisionPayload("e2e-c-"+name, f.recA.RecommendationID, it, "accept"), "")
		if status != http.StatusUnprocessableEntity {
			t.Errorf("a changed %s = %d %s, want 422", name, status, raw)
		}
	}
	good := decisionPayload("e2e-m", f.recA.RecommendationID, f.recA.Items[0], "accept")
	for name, body := range map[string]string{
		"unknown field": strings.Replace(good, `"buy"`, `"device_id":"x","buy"`, 1),
		"legacy run_id": strings.Replace(good, `"recommendation_id"`, `"run_id"`, 1),
		"fractional":    strings.Replace(good, `"qty":`, `"qty":0.5,"x":`, 1),
		"trailing":      good + good,
		"non-finite":    strings.Replace(good, `"net_unit":`, `"net_unit":1e999,"x":`, 1),
		"bad action":    strings.Replace(good, `"accept"`, `"maybe"`, 1),
		"blank id":      strings.Replace(good, `"e2e-m"`, `" "`, 1),
		"long id":       strings.Replace(good, `"e2e-m"`, `"`+strings.Repeat("a", 129)+`"`, 1),
	} {
		if status, raw, _ := postDecisionBrowser(t, f, f.a, body, ""); status != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d %s, want 422", name, status, raw)
		}
	}
	if rows := persistedDecisions(t, f.w); len(rows) != 0 {
		t.Errorf("refused requests persisted %+v", rows)
	}
}

func TestWebDecisionsAuthorization(t *testing.T) {
	t.Parallel()
	f := newDecisionsFixture(t)
	item := f.recA.Items[0]

	if status, raw, _ := postDecisionBrowser(t, f, f.a, decisionPayload("e2e-nocsrf", f.recA.RecommendationID, item, "accept"), "-"); status != http.StatusForbidden {
		t.Errorf("Browser without CSRF = %d %s, want 403", status, raw)
	}
	anon := independentWebClient(t)
	if status, raw, _ := postDecisionBrowser(t, f, anon, decisionPayload("e2e-anon", f.recA.RecommendationID, item, "accept"), "-"); status != http.StatusUnauthorized {
		t.Errorf("anonymous = %d %s, want 401", status, raw)
	}
	readOnly := issuePluginBearer(t, f.proc, recEmailA, "recommendations:read")
	status, raw, _ := postDecisionPlugin(t, f, readOnly, decisionPayload("e2e-ro", f.recA.RecommendationID, item, "accept"))
	if status != http.StatusForbidden || !strings.Contains(raw, "insufficient_scope") {
		t.Errorf("Plugin with only recommendations:read = %d %s, want 403 insufficient_scope", status, raw)
	}
	if rows := persistedDecisions(t, f.w); len(rows) != 0 {
		t.Fatalf("refused requests persisted %+v", rows)
	}

	token := issuePluginBearer(t, f.proc, recEmailA, "decisions:write")
	status, raw, _ = postDecisionPlugin(t, f, token, decisionPayload("e2e-plugin", f.recA.RecommendationID, item, "accept"))
	wantRecordedE2E(t, status, raw, true)

	req, err := http.NewRequest(http.MethodGet, f.proc.BaseURL+"/api/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := independentWebClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		DeviceID *string `json:"device_id"`
	}
	if err := json.Unmarshal([]byte(readAndClose(t, resp)), &me); err != nil || me.DeviceID == nil {
		t.Fatalf("GET /api/me: device %v, %v", me.DeviceID, err)
	}
	rows := persistedDecisions(t, f.w)
	if len(rows) != 1 || rows[0].userID != recUserA || !rows[0].deviceID.Valid || rows[0].deviceID.String != *me.DeviceID {
		t.Fatalf("rows = %+v, want A's decision recording Linked device %s", rows, *me.DeviceID)
	}
}

func TestWebDecisionsAreLimitedTo60PerMinutePerAccount(t *testing.T) {
	t.Parallel()
	const burst = 60
	f := newDecisionsFixture(t)
	token := issuePluginBearer(t, f.proc, recEmailA, "decisions:write")
	csrf := e2eCSRFToken(t, f.a, f.proc.BaseURL)
	item := f.recA.Items[0]
	started := time.Now()
	for i := 0; i < burst; i++ {
		status, raw, _ := postDecisionPlugin(t, f, token, decisionPayload(fmt.Sprintf("e2e-rate-%d", i), f.recA.RecommendationID, item, "skip"))
		wantRecordedE2E(t, status, raw, true)
	}
	// Each elapsed second can refill a token, so the Account may admit more
	// than the burst. Each credential stops short of a burst of its own, so a
	// separate Browser bucket could not run out.
	const attempts = burst - 1
	admitted := burst
	credentials := []struct {
		name    string
		post    func(body string) (int, string, http.Header)
		limited bool
	}{
		{name: "Plugin", post: func(body string) (int, string, http.Header) { return postDecisionPlugin(t, f, token, body) }},
		{name: "Browser", post: func(body string) (int, string, http.Header) { return postDecisionBrowser(t, f, f.a, body, csrf) }},
	}
	for i := 0; i < attempts; i++ {
		for j := range credentials {
			c := &credentials[j]
			if c.limited {
				continue
			}
			status, raw, header := c.post(decisionPayload(fmt.Sprintf("e2e-rate-%s-%d", c.name, i), f.recA.RecommendationID, item, "skip"))
			if status != http.StatusTooManyRequests {
				wantRecordedE2E(t, status, raw, true)
				admitted++
				continue
			}
			if after, err := strconv.Atoi(header.Get("Retry-After")); err != nil || after < 1 {
				t.Errorf("%s Retry-After = %q, want whole seconds", c.name, header.Get("Retry-After"))
			}
			c.limited = true
		}
	}
	elapsed := time.Since(started)
	for _, c := range credentials {
		if !c.limited {
			t.Fatalf("%s was never refused; the Account admitted %d decisions in %s", c.name, admitted, elapsed)
		}
	}
	if maximum := burst + int(elapsed/time.Second); admitted > maximum {
		t.Errorf("admitted %d decisions in %s, want at most %d", admitted, elapsed, maximum)
	}
	// Another Account has its own allowance.
	status, raw, _ := postDecisionBrowser(t, f, f.b, decisionPayload("e2e-rate-b", f.recB.RecommendationID, f.recB.Items[0], "skip"), "")
	wantRecordedE2E(t, status, raw, true)
	if rows := persistedDecisions(t, f.w); len(rows) != admitted+1 {
		t.Errorf("persisted %d decisions, want %d of A's and 1 of B's", len(rows), admitted)
	}
}
