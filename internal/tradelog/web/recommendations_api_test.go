package web

// recommendations_api_test.go covers POST /api/recommendations
// through SecureHandler with real cookie-backed sessions, real minted Plugin
// bearer credentials and a real journal: who may call it, the strict body,
// snapshot freshness, the personal overlay per Account, and the save that
// must commit before anything is sent.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/estimators"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/journal/journaltest"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

const (
	recOwnerA = auth.UserID("a5a5a5a5-a5a5-4a5a-8a5a-a5a5a5a5a5a5")
	recOwnerB = auth.UserID("b6b6b6b6-b6b6-4b6b-8b6b-b6b6b6b6b6b6")
	recOwnerP = auth.UserID("c7c7c7c7-c7c7-4c7c-8c7c-c7c7c7c7c7c7")
	recEmailA = "rec-a@example.com"
	recEmailB = "rec-b@example.com"
	recEmailP = "rec-pending@example.com"

	recFree        int64 = 101
	recMembers     int64 = 102
	recBlacklisted int64 = 103
	recThin        int64 = 104
	recPricey      int64 = 105
	// recOutside is listed by the market but absent from every Snapshot: an
	// item outside the Prefilter, scored only by Market.EvaluateItem.
	recOutside int64 = 106
	// recFixedFail and recNoPlan are on-demand items too: one fails the fixed
	// liquidity check but is still priced, the other has no Quote at all.
	recFixedFail int64 = 107
	recNoPlan    int64 = 108
	recZeroLimit int64 = 109

	recScoreMs int64 = 1_700_000_000_000
)

// recMarket is a counting Market: every ScoreTiers call is one market fetch
// and model pass, and it publishes the same fixed market at every tier.
type recMarket struct {
	calls atomic.Int64
	fail  atomic.Pointer[error]
	// skip is a tier this market produces no Snapshot for; 0 for none.
	skip atomic.Int64
	// itemCalls counts EvaluateItem calls; itemFail, when set, is what they
	// return instead of a score.
	itemCalls atomic.Int64
	itemFail  atomic.Pointer[error]
	// unmeasured is a listed item the generations leave out of their
	// Prefilter measurements; 0 for none.
	unmeasured atomic.Int64
}

func (m *recMarket) Cycle(_ context.Context, number uint64, tiers []int) snapshot.Generation {
	m.calls.Add(1)
	if err := m.fail.Load(); err != nil {
		return cycleOf(number, nil, nil, *err)
	}
	out := make([]*snapshot.Snapshot, 0, len(tiers))
	for _, tier := range tiers {
		if int64(tier) == m.skip.Load() {
			out = append(out, nil)
			continue
		}
		out = append(out, snapshot.New(tier, recScoreMs, recMeasurements(), recEvaluations(tier)))
	}
	unmeasured := m.unmeasured.Load()
	listed := slices.DeleteFunc(recListed(), func(measured evaluate.PrefilterMeasurement) bool { return measured.ID == unmeasured })
	return cycleOf(number, out, listed, nil)
}

// EvaluateItem scores the items outside every Snapshot (recOutside,
// recFixedFail, recNoPlan) on demand at tier, as a real market would, and
// reports every other id as unlisted.
func (m *recMarket) EvaluateItem(_ context.Context, itemID int64, tier int) (*ItemScore, error) {
	m.itemCalls.Add(1)
	if err := m.itemFail.Load(); err != nil {
		return nil, *err
	}
	score := func(ev evaluate.Evaluation) *ItemScore {
		return &ItemScore{Evaluation: ev, ScoredAtMs: recScoreMs + 1}
	}
	switch itemID {
	case recOutside:
		return score(recEvaluation(recOutside, false, 2000, 300, tier)), nil
	case recFixedFail:
		ev := recEvaluation(recFixedFail, false, 2000, 300, tier)
		ev.Checks = append([]evaluate.Check{{Name: "liquidity", Passed: false, Detail: "thin"}}, ev.Checks...)
		return score(ev), nil
	case recNoPlan:
		ev := recEvaluation(recNoPlan, false, 2000, 300, tier)
		ev.Best = nil
		ev.Checks = []evaluate.Check{{Name: "positive_net", Passed: false, Detail: "no plan"}}
		return score(ev), nil
	case recZeroLimit:
		ev := recEvaluation(recZeroLimit, true, 2000, 300, tier)
		ev.Item.Limit = 0
		return score(ev), nil
	}
	return nil, nil
}

func recMeasurement(id int64, members bool, low, high float64) evaluate.PrefilterMeasurement {
	return evaluate.PrefilterMeasurement{
		ID: id, Name: fmt.Sprintf("item-%d", id), Limit: 10_000, Members: members, PrefilterPath: "1h",
		Hours: []evaluate.HourMeasurement{evaluate.MeasureHour(&high, &low, 100_000)},
	}
}

// recListed is what every generation of recMarket measures: each Snapshot
// item, each on-demand item, and the runs of further listed items
// (7000-7099, 8000-8099) the on-demand cache tests quote.
func recListed() []evaluate.PrefilterMeasurement {
	listed := recMeasurements()
	for _, id := range []int64{recOutside, recFixedFail, recNoPlan} {
		listed = append(listed, recMeasurement(id, false, 2000, 2400))
	}
	zeroLimit := recMeasurement(recZeroLimit, true, 2000, 2400)
	zeroLimit.Limit = 0
	zeroLimit.Hours = []evaluate.HourMeasurement{evaluate.MeasureHour(nil, nil, 0)}
	listed = append(listed, zeroLimit)
	for _, first := range []int64{7000, 8000} {
		for id := first; id < first+100; id++ {
			listed = append(listed, recMeasurement(id, false, 2000, 2400))
		}
	}
	return listed
}

func recMeasurements() []evaluate.PrefilterMeasurement {
	return []evaluate.PrefilterMeasurement{
		recMeasurement(recFree, false, 1000, 1200),
		recMeasurement(recMembers, true, 1000, 1300),
		recMeasurement(recBlacklisted, false, 1000, 1250),
		recMeasurement(recThin, false, 10_000, 10_250),
		recMeasurement(recPricey, false, 100_000, 120_000),
	}
}

// recEvaluation is a passing global-profile Evaluation whose Quote carries
// every fact a saved Suggestion records. The tier sets its windows -- half
// of it for each leg, as config.TierConfig splits it -- so two tiers'
// answers differ.
func recEvaluation(id int64, members bool, buy int, netUnit float64, tier int) evaluate.Evaluation {
	hours := float64(tier) / 120
	fill, hold, wait := hours/2, hours/3, hours/10
	high, low := int64(buy+int(netUnit)), int64(buy)
	best := &evaluate.Quote{
		Q: 0.3, Buy: buy, Sell: buy + int(netUnit), NetUnit: netUnit, Qty: 500,
		PBuy:        estimators.Estimate{P: 0.9, NEff: 80},
		BuyWaitH:    &wait,
		RT:          estimators.RoundTripResult{Est: estimators.Estimate{P: 0.8, NEff: 70}, HoldH: &hold},
		HorizonH:    hours,
		SellWindowH: hours,
		Fill:        estimators.FillLadder{Captured: []float64{100, 300, 500, 700}},
		FillH:       &fill,
		FullFlow:    2000,
		SellFill:    estimators.FillLadder{Captured: []float64{200, 400, 600}},
	}
	ev := evaluate.Evaluation{
		Item:       evaluate.ItemMeta{ID: id, Name: fmt.Sprintf("item-%d", id), Limit: 10_000, Members: members},
		Best:       best,
		LatestHigh: &high,
		LatestLow:  &low,
	}
	ev.Checks = []evaluate.Check{evaluate.MinProfitCheck(*best, ev.Item.Limit, evaluate.GlobalAdmissionProfile())}
	return ev
}

func recEvaluations(tier int) []evaluate.Evaluation {
	return []evaluate.Evaluation{
		recEvaluation(recFree, false, 1000, 150, tier),
		recEvaluation(recMembers, true, 1000, 250, tier),
		recEvaluation(recBlacklisted, false, 1000, 200, tier),
		recEvaluation(recThin, false, 10_000, 200, tier),
		recEvaluation(recPricey, false, 100_000, 5000, tier),
	}
}

type recFixture struct {
	s      *Server
	market *recMarket
	nowMs  *atomic.Int64
	logs   *bytes.Buffer
	a, b   *authClient
}

// newRecFixture serves tiers 30 and 120 with a controlled snapshot clock and
// two verified Accounts whose Personal preferences disagree on every check:
// A takes members items, blacklists nothing and has no floors, defaulting to
// 30 minutes; B excludes members items, blacklists recBlacklisted, keeps a
// margin floor only recThin fails, and defaults to 120 minutes.
func newRecFixture(t *testing.T) *recFixture {
	t.Helper()
	cfg := config.Default()
	cfg.TradeHorizonMinutes = []int{30, 120}
	cfg.DefaultTradeHorizonMinutes = 30
	market := &recMarket{}
	var logs bytes.Buffer
	s := mustNewServer(t, Config{
		JournalPath: journaltest.Fresh(t, createFreshJournal),
		Cfg:         &cfg,
		Market:      market,
		Logger:      log.New(&logs, "", 0),
		GitSHA:      "test-sha",
	})
	s.security = SecurityConfig{Origin: "https://example.com", scheme: "https", host: "example.com"}
	nowMs := &atomic.Int64{}
	nowMs.Store(recScoreMs)
	s.snapshots = snapshot.NewStore(cfg.TradeHorizonMinutes, MarketSnapshotIntervalSeconds*time.Second, nowMs.Load)

	seedCredential(t, s.journalPath, recOwnerA, recEmailA, authTestPassword, "active", true)
	seedCredential(t, s.journalPath, recOwnerB, recEmailB, authTestPassword, "active", true)
	seedCredential(t, s.journalPath, recOwnerP, recEmailP, authTestPassword, "pending", false)
	seedRecPreferences(t, s.journalPath, recOwnerA, 2, 30, true, `[]`, 0, 0)
	seedRecPreferences(t, s.journalPath, recOwnerB, 5, 120, false, fmt.Sprintf("[%d]", recBlacklisted), 0, 0.05)
	seedRecPreferences(t, s.journalPath, recOwnerP, 1, 30, true, `[]`, 0, 0)
	for _, owner := range []auth.UserID{recOwnerA, recOwnerB, recOwnerP} {
		seedCharacter(t, s.journalPath, owner)
	}
	return &recFixture{s: s, market: market, nowMs: nowMs, logs: &logs,
		a: loginAs(t, s, recEmailA), b: loginAs(t, s, recEmailB)}
}

func seedRecPreferences(t *testing.T, journalPath string, owner auth.UserID, version int64, horizon int,
	members bool, blacklistJSON string, minProfit int64, minMargin float64) {
	t.Helper()
	db := openJournalFile(t, journalPath)
	if _, err := db.Exec(`INSERT INTO user_preferences
		(user_id, version, default_horizon_minutes, members, blacklist_ids_json,
		 min_profit_per_slot, min_net_margin, display_json, notifications_json, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, '{"theme":"system","timezone":"UTC"}', '{"fills":true,"sound":false}', 1700000000000)`,
		string(owner), version, horizon, members, blacklistJSON, minProfit, minMargin); err != nil {
		t.Fatalf("seed user_preferences: %v", err)
	}
}

func (f *recFixture) tick(t *testing.T) {
	t.Helper()
	if err := f.s.RunMarketTick(context.Background()); err != nil {
		t.Fatalf("RunMarketTick: %v", err)
	}
}

// postRecs sends a Browser POST with a fresh CSRF token under a fresh
// Idempotency-Key: a new logical request.
func postRecs(c *authClient, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	return postRecsKeyed(c, uuid.NewString(), body)
}

// postRecsKeyed is postRecs under key; "" sends no Idempotency-Key.
func postRecsKeyed(c *authClient, key, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	body = adviceTestBody(c.owner, body)
	headers := map[string]string{"X-CSRF-Token": csrfFor(c.t, c), "Content-Type": "application/json"}
	if key != "" {
		headers[idempotencyKeyHeader] = key
	}
	return c.do(http.MethodPost, c.char("/recommendations"), []byte(body), headers)
}

func postRecsAsPlugin(s *Server, token, body string) *httptest.ResponseRecorder {
	return postRecsAsPluginKeyed(s, token, uuid.NewString(), body)
}

func postRecsAsPluginKeyed(s *Server, token, key, body string) *httptest.ResponseRecorder {
	body = adviceTestBody(recOwnerA, body)
	req := pluginRequest(http.MethodPost, bearerChar(token, "/recommendations"), []byte(body), token)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set(idempotencyKeyHeader, key)
	}
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, req)
	return rr
}

func adviceTestBody(owner auth.UserID, body string) string {
	if !strings.Contains(body, `"active_offers"`) || strings.Contains(body, `"membership"`) || !strings.HasSuffix(strings.TrimSpace(body), "}") {
		return body
	}
	membership := "member"
	if owner == recOwnerB {
		membership = "f2p"
		body = strings.Replace(body, `"slots":8`, `"slots":3`, 1)
		i := strings.LastIndex(body, "}")
		return body[:i] + `,"membership":"` + membership + `","f2p_world":false` + body[i:]
	}
	i := strings.LastIndex(body, "}")
	return body[:i] + `,"membership":"` + membership + `","f2p_world":false` + body[i:]
}

func decodeRecs(t *testing.T, rr *httptest.ResponseRecorder) recommendationResponse {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("POST /api/recommendations = %d: %s", rr.Code, rr.Body.String())
	}
	var got recommendationResponse
	dec := json.NewDecoder(bytes.NewReader(rr.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("decode response: %v: %s", err, rr.Body.String())
	}
	return got
}

func recItemIDs(r recommendationResponse) []int64 {
	out := make([]int64, len(r.Items))
	for i, it := range r.Items {
		out[i] = it.ItemID
	}
	return out
}

func countRows(t *testing.T, journalPath, table string) int {
	t.Helper()
	var n int
	if err := openJournalFile(t, journalPath).QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// personalPart is a response without its identity, for comparing two
// answers to the same inputs.
func personalPart(r recommendationResponse) recommendationResponse {
	r.RecommendationID = 0
	r.RequestedAtMs = 0
	return r
}

func TestRecommendationsServeEachAccountOnlyItsOwnInputs(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const bodyA = `{"active_offers":[],"gold":1000000000,"slots":8}`
	const bodyB = `{"active_offers":[],"gold":700000,"slots":2}`

	a := decodeRecs(t, postRecs(f.a, bodyA))
	b := decodeRecs(t, postRecs(f.b, bodyB))

	if a.UserID != recOwnerA || b.UserID != recOwnerB {
		t.Fatalf("user ids = %s, %s", a.UserID, b.UserID)
	}
	if a.HorizonMinutes != 30 || b.HorizonMinutes != 120 || a.PreferencesVersion != 2 || b.PreferencesVersion != 5 {
		t.Errorf("A horizon/version = %d/%d, B = %d/%d; want each Account's own saved values",
			a.HorizonMinutes, a.PreferencesVersion, b.HorizonMinutes, b.PreferencesVersion)
	}
	if got := recItemIDs(a); len(got) != 5 {
		t.Errorf("A items = %v, want every item: A blacklists nothing and takes members items", got)
	}
	for _, id := range recItemIDs(b) {
		if id == recMembers || id == recBlacklisted || id == recThin {
			t.Errorf("B was suggested item %d, which its own preferences exclude", id)
		}
	}
	if len(b.Items) > 2 || b.RemainingGold != 700_000 || b.RemainingSlots != 2 {
		t.Errorf("B = %d items, remaining %d/%d; want B's own gold and Slots", len(b.Items), b.RemainingGold, b.RemainingSlots)
	}
	var spent int64
	for _, it := range b.Items {
		spent += it.Buy * it.Qty
		if it.Qty > it.FullQty {
			t.Errorf("B item %d qty %d exceeds its full order %d", it.ItemID, it.Qty, it.FullQty)
		}
	}
	if spent > 700_000 {
		t.Errorf("B's Suggestions cost %d, more than its 700000 gold", spent)
	}

	// Neither order nor concurrency changes either answer. Eight new
	// requests each keep both Accounts within their burst of ten.
	var wg sync.WaitGroup
	results := make([]recommendationResponse, 16)
	codes := make([]*httptest.ResponseRecorder, 16)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c, body := f.a, bodyA
			if i%2 == 1 {
				c, body = f.b, bodyB
			}
			codes[i] = postRecsKeyed(c, uuid.NewString(), body)
		}(i)
	}
	wg.Wait()
	for i := range results {
		results[i] = decodeRecs(t, codes[i])
		want := a
		if i%2 == 1 {
			want = b
		}
		if !reflect.DeepEqual(personalPart(results[i]), personalPart(want)) {
			t.Errorf("concurrent request %d =\n%+v\nwant\n%+v", i, personalPart(results[i]), personalPart(want))
		}
	}
	if again := decodeRecs(t, postRecs(f.b, bodyB)); !reflect.DeepEqual(personalPart(again), personalPart(b)) {
		t.Errorf("B after A's traffic = %+v, want %+v", personalPart(again), personalPart(b))
	}
}

// csrfFor fetches a CSRF token for c. authClient's cookie map is not safe
// for concurrent use, so concurrent callers serialize here.
var csrfMu sync.Mutex

func csrfFor(t *testing.T, c *authClient) string {
	t.Helper()
	csrfMu.Lock()
	defer csrfMu.Unlock()
	return c.csrfToken()
}

func TestRecommendationsAdmitAVerifiedBrowserWithCSRFOrAScopedPlugin(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const body = `{"active_offers":[],"gold":5000000,"slots":3}`
	before := countRows(t, f.s.journalPath, "recommendations")

	anon := newAuthClient(t, f.s)
	if rr := anon.do(http.MethodPost, charPath(recOwnerA, "/recommendations"), []byte(body), map[string]string{"Content-Type": "application/json"}); rr.Code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401: %s", rr.Code, rr.Body.String())
	}
	pending := loginAs(t, f.s, recEmailP)
	if rr := postRecs(pending, body); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "email_verification_required") {
		t.Errorf("pending = %d, want 403 email_verification_required: %s", rr.Code, rr.Body.String())
	}
	if rr := f.a.do(http.MethodPost, f.a.char("/recommendations"), []byte(body), map[string]string{"Content-Type": "application/json"}); rr.Code != http.StatusForbidden {
		t.Errorf("Browser without CSRF = %d, want 403: %s", rr.Code, rr.Body.String())
	}
	if rr := f.a.do(http.MethodGet, f.a.char("/recommendations"), nil, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("GET = %d, want the unregistered-route 401: %s", rr.Code, rr.Body.String())
	}
	if got := countRows(t, f.s.journalPath, "recommendations"); got != before {
		t.Fatalf("refused requests saved %d Recommendations", got-before)
	}

	browser := decodeRecs(t, postRecs(f.a, body))
	read := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	plugin := decodeRecs(t, postRecsAsPlugin(f.s, read, body))
	if plugin.UserID != recOwnerA || !reflect.DeepEqual(personalPart(plugin), personalPart(browser)) {
		t.Errorf("Plugin answer = %+v, want the Browser's %+v", personalPart(plugin), personalPart(browser))
	}
	if plugin.RecommendationID == browser.RecommendationID {
		t.Error("two requests share one Recommendation id")
	}

	noScope := issuePluginBearer(t, f.s, f.a, "trades:read offers:write decisions:write")
	if rr := postRecsAsPlugin(f.s, noScope, body); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "insufficient_scope") {
		t.Errorf("Plugin without recommendations:read = %d, want 403 insufficient_scope: %s", rr.Code, rr.Body.String())
	}
	both := f.a.do(http.MethodPost, f.a.char("/recommendations"), []byte(body), map[string]string{
		"Content-Type": "application/json", "Authorization": "Bearer " + read,
	})
	if both.Code != http.StatusBadRequest {
		t.Errorf("cookie + bearer = %d, want 400: %s", both.Code, both.Body.String())
	}

	// An identity smuggled into the body is a 422, never an owner.
	if rr := postRecsAsPlugin(f.s, read, `{"active_offers":[],"gold":1,"slots":1,"user_id":"`+string(recOwnerB)+`"}`); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("body naming an owner = %d, want 422: %s", rr.Code, rr.Body.String())
	}
	if got := countRows(t, f.s.journalPath, "recommendations"); got != before+2 {
		t.Errorf("saved %d Recommendations, want exactly the two answered ones", got-before)
	}
}

func TestRecommendationsRejectEveryInvalidBodyBeforeAnyWrite(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	long := make([]string, 1001)
	for i := range long {
		long[i] = fmt.Sprint(i + 1)
	}
	for name, body := range map[string]string{
		"empty":                   ``,
		"not an object":           `[]`,
		"null":                    `null`,
		"missing gold":            `{"active_offers":[],"slots":1}`,
		"missing slots":           `{"active_offers":[],"gold":1}`,
		"unknown field":           `{"active_offers":[],"gold":1,"slots":1,"extra":1}`,
		"authority field":         `{"active_offers":[],"gold":1,"slots":1,"recommendation_id":5}`,
		"duplicate gold":          `{"active_offers":[],"gold":1,"gold":2,"slots":1}`,
		"null gold":               `{"active_offers":[],"gold":null,"slots":1}`,
		"string gold":             `{"active_offers":[],"gold":"1","slots":1}`,
		"fractional gold":         `{"active_offers":[],"gold":1.5,"slots":1}`,
		"exponent gold":           `{"active_offers":[],"gold":1e3,"slots":1}`,
		"negative gold":           `{"active_offers":[],"gold":-1,"slots":1}`,
		"unsafe gold":             `{"active_offers":[],"gold":9007199254740992,"slots":1}`,
		"overflowing gold":        `{"active_offers":[],"gold":99999999999999999999,"slots":1}`,
		"negative slots":          `{"active_offers":[],"gold":1,"slots":-1}`,
		"nine slots":              `{"active_offers":[],"gold":1,"slots":9}`,
		"boolean slots":           `{"active_offers":[],"gold":1,"slots":true}`,
		"skip not an array":       `{"active_offers":[],"gold":1,"slots":1,"skip":5}`,
		"null skip":               `{"active_offers":[],"gold":1,"slots":1,"skip":null}`,
		"duplicate skip id":       `{"active_offers":[],"gold":1,"slots":1,"skip":[5,5]}`,
		"zero holding id":         `{"active_offers":[],"gold":1,"slots":1,"holding":[0]}`,
		"negative holding id":     `{"active_offers":[],"gold":1,"slots":1,"holding":[-3]}`,
		"string holding id":       `{"active_offers":[],"gold":1,"slots":1,"holding":["4"]}`,
		"unsafe holding id":       `{"active_offers":[],"gold":1,"slots":1,"holding":[9007199254740992]}`,
		"1001 skip ids":           `{"active_offers":[],"gold":1,"slots":1,"skip":[` + strings.Join(long, ",") + `]}`,
		"unconfigured horizon":    `{"active_offers":[],"gold":1,"slots":1,"horizon_minutes":60}`,
		"null horizon":            `{"active_offers":[],"gold":1,"slots":1,"horizon_minutes":null}`,
		"string horizon":          `{"active_offers":[],"gold":1,"slots":1,"horizon_minutes":"30"}`,
		"trailing JSON":           `{"active_offers":[],"gold":1,"slots":1} {}`,
		"trailing garbage":        `{"active_offers":[],"gold":1,"slots":1}x`,
		"truncated":               `{"active_offers":[],"gold":1,"slots":`,
		"duplicate horizon field": `{"active_offers":[],"gold":1,"slots":1,"horizon_minutes":30,"horizon_minutes":30}`,
	} {
		t.Run(name, func(t *testing.T) {
			if rr := postRecs(f.a, body); rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("POST %s = %d, want 422: %s", body, rr.Code, rr.Body.String())
			}
		})
	}
	query := f.a.do(http.MethodPost, f.a.char("/recommendations?gold=1"), []byte(`{"active_offers":[],"gold":1,"slots":1}`), map[string]string{
		"X-CSRF-Token": f.a.csrfToken(), "Content-Type": "application/json", idempotencyKeyHeader: uuid.NewString(),
	})
	if query.Code != http.StatusUnprocessableEntity {
		t.Errorf("query string = %d, want 422", query.Code)
	}
	form := f.a.do(http.MethodPost, f.a.char("/recommendations"), []byte(`{"active_offers":[],"gold":1,"slots":1}`), map[string]string{
		"X-CSRF-Token": f.a.csrfToken(), "Content-Type": "text/plain", idempotencyKeyHeader: uuid.NewString(),
	})
	if form.Code != http.StatusUnprocessableEntity {
		t.Errorf("text/plain = %d, want 422", form.Code)
	}
	huge := postRecs(f.a, `{"active_offers":[],"gold":1,"slots":1,"skip":[`+strings.Repeat("1,", 40_000)+`1]}`)
	if huge.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body = %d, want 413", huge.Code)
	}
	if got := countRows(t, f.s.journalPath, "recommendations"); got != 0 {
		t.Errorf("invalid requests saved %d Recommendations", got)
	}
}

func TestRecommendationsAnswer503WhenNoSnapshotIsUsable(t *testing.T) {
	f := newRecFixture(t)
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	unavailable := func(name, reason string) {
		t.Helper()
		rr := postRecs(f.a, body)
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), reason) {
			t.Errorf("%s = %d, want 503 naming %s: %s", name, rr.Code, reason, rr.Body.String())
		}
		if got := countRows(t, f.s.journalPath, "recommendations"); got != 0 {
			t.Fatalf("%s saved %d Recommendations", name, got)
		}
	}

	unavailable("before the first tick", string(snapshot.ReasonNotReady))

	boom := errors.New("wiki unreachable")
	f.market.fail.Store(&boom)
	if err := f.s.RunMarketTick(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("failing tick = %v", err)
	}
	unavailable("after a failed tick", string(snapshot.ReasonSchedulerError))

	f.market.fail.Store(nil)
	f.market.skip.Store(120)
	f.tick(t)
	unavailable("after a partial tick", string(snapshot.ReasonPartialTick))

	f.market.skip.Store(0)
	f.tick(t)
	maxAge := int64(snapshot.MaxAgeIntervals * MarketSnapshotIntervalSeconds * 1000)
	f.nowMs.Store(recScoreMs + maxAge + 1)
	unavailable("one millisecond past twice the interval", string(snapshot.ReasonStale))

	f.nowMs.Store(recScoreMs + maxAge)
	at := decodeRecs(t, postRecs(f.a, body))
	if at.ScoreGeneratedAtMs != recScoreMs {
		t.Errorf("score_generated_at_ms = %d, want the snapshot's own %d", at.ScoreGeneratedAtMs, recScoreMs)
	}
	if at.RequestedAtMs == at.ScoreGeneratedAtMs {
		t.Error("requested_at_ms equals the score time; the request time must be the server's own clock")
	}

	// A saved default the configuration no longer offers is a missing tier.
	db := openJournalFile(t, f.s.journalPath)
	if _, err := db.Exec(`UPDATE user_preferences SET default_horizon_minutes = 45 WHERE user_id = ?`, string(recOwnerA)); err != nil {
		t.Fatal(err)
	}
	rr := postRecs(f.a, body)
	if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), string(snapshot.ReasonMissingTier)) {
		t.Errorf("unconfigured saved default = %d, want 503 missing_tier: %s", rr.Code, rr.Body.String())
	}
	if got := countRows(t, f.s.journalPath, "recommendations"); got != 1 {
		t.Errorf("Recommendations = %d, want only the one answered at the boundary", got)
	}
}

type savedRecommendation struct {
	userID, source, gitSHA, response string
	createdAtMs, scoreMs, version    int64
	semantics                        int64
	configJSON                       string
}

func readSaved(t *testing.T, db *sql.DB, id int64) savedRecommendation {
	t.Helper()
	var r savedRecommendation
	var response sql.NullString
	if err := db.QueryRow(`SELECT user_id, source, git_sha, response_json, created_at_ms, score_generated_at_ms,
		preferences_version, semantics, config_json FROM recommendations WHERE recommendation_id = ?`, id).Scan(
		&r.userID, &r.source, &r.gitSHA, &response, &r.createdAtMs, &r.scoreMs, &r.version, &r.semantics, &r.configJSON); err != nil {
		t.Fatalf("read recommendation %d: %v", id, err)
	}
	r.response = response.String
	return r
}

func TestRecommendationsAreSavedExactlyAsSentBeforeSuccess(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	rr := postRecs(f.b, `{"active_offers":[],"gold":3000000,"slots":8,"horizon_minutes":30,"skip":[`+fmt.Sprint(recPricey)+`]}`)
	got := decodeRecs(t, rr)
	if len(got.Items) == 0 {
		t.Fatal("no items; the fixture no longer exercises a saved Suggestion")
	}
	db := openJournalFile(t, f.s.journalPath)
	saved := readSaved(t, db, got.RecommendationID)
	if saved.response != rr.Body.String() {
		t.Errorf("stored response_json =\n%s\nsent =\n%s", saved.response, rr.Body.String())
	}
	if saved.userID != string(recOwnerB) || saved.source != "recommendation" || saved.createdAtMs != got.RequestedAtMs ||
		saved.scoreMs != got.ScoreGeneratedAtMs || saved.version != 5 || saved.gitSHA != "test-sha" || saved.semantics != journal.SemanticsServedRecommendation {
		t.Errorf("saved Recommendation = %+v, response = %+v", saved, got)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(saved.configJSON), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["horizon_hours"] != 0.25 || cfg["members"] != false || cfg["min_net_margin"] != 0.05 || cfg["available_gold"] != float64(3_000_000) {
		t.Errorf("saved config = %v, want the tier's windows and the values this request applied", cfg)
	}

	rows, err := db.Query(`SELECT item_id, name, buy_price, sell_price, qty, net_unit, e_profit, horizon_hours
		FROM suggestions WHERE recommendation_id = ? ORDER BY e_profit DESC`, got.RecommendationID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	byID := map[int64]recommendationItem{}
	for _, it := range got.Items {
		byID[it.ItemID] = it
	}
	n := 0
	for rows.Next() {
		var it recommendationItem
		var horizonH float64
		if err := rows.Scan(&it.ItemID, &it.Name, &it.Buy, &it.Sell, &it.Qty, &it.NetUnit, &it.EProfit, &horizonH); err != nil {
			t.Fatal(err)
		}
		n++
		want, ok := byID[it.ItemID]
		if !ok {
			t.Errorf("saved Suggestion %d was not returned", it.ItemID)
			continue
		}
		if it.Name != want.Name || it.Buy != want.Buy || it.Sell != want.Sell || it.Qty != want.Qty ||
			it.NetUnit != want.NetUnit || it.EProfit != want.EProfit || horizonH != 0.25 {
			t.Errorf("saved Suggestion %+v (horizon %v), returned %+v", it, horizonH, want)
		}
	}
	if n != len(got.Items) {
		t.Errorf("saved %d Suggestions, returned %d", n, len(got.Items))
	}

	// An empty answer is saved too, with no Suggestions.
	empty := decodeRecs(t, postRecs(f.b, `{"active_offers":[],"gold":0,"slots":8}`))
	if len(empty.Items) != 0 || empty.Items == nil {
		t.Errorf("zero gold items = %#v, want an empty array", empty.Items)
	}
	if saved := readSaved(t, db, empty.RecommendationID); saved.response == "" || !strings.Contains(saved.response, `"items":[]`) {
		t.Errorf("empty Recommendation response_json = %q", saved.response)
	}
	var emptyRows int
	if err := db.QueryRow(`SELECT count(*) FROM suggestions WHERE recommendation_id = ?`, empty.RecommendationID).Scan(&emptyRows); err != nil || emptyRows != 0 {
		t.Errorf("empty Recommendation has %d Suggestions (%v)", emptyRows, err)
	}
}

func TestRecommendationsForcedJournalFailureSendsNothingAndSavesNothing(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	db := openJournalFile(t, f.s.journalPath)
	for _, trigger := range []string{
		`CREATE TRIGGER fail BEFORE INSERT ON recommendations BEGIN SELECT RAISE(ABORT, 'forced'); END`,
		`CREATE TRIGGER fail BEFORE INSERT ON suggestions BEGIN SELECT RAISE(ABORT, 'forced'); END`,
		`CREATE TRIGGER fail BEFORE UPDATE ON recommendations BEGIN SELECT RAISE(ABORT, 'forced'); END`,
	} {
		if _, err := db.Exec(trigger); err != nil {
			t.Fatal(err)
		}
		rr := postRecs(f.a, `{"active_offers":[],"gold":1000000000,"slots":8}`)
		if rr.Code != http.StatusInternalServerError || strings.Contains(rr.Body.String(), "forced") || strings.Contains(rr.Body.String(), "item_id") {
			t.Errorf("%s: %d %s, want a generic 500", trigger, rr.Code, rr.Body.String())
		}
		if _, err := db.Exec(`DROP TRIGGER fail`); err != nil {
			t.Fatal(err)
		}
		if r, s := countRows(t, f.s.journalPath, "recommendations"), countRows(t, f.s.journalPath, "suggestions"); r != 0 || s != 0 {
			t.Fatalf("%s left %d Recommendations and %d Suggestions", trigger, r, s)
		}
	}
	decodeRecs(t, postRecs(f.a, `{"active_offers":[],"gold":1000000000,"slots":8}`))
}

// TestRecommendationRequestsDoNoMarketWork: one tick is the only market
// fetch and model pass; any number of Recommendation requests and
// preference writes, from either credential, add none.
func TestRecommendationRequestsDoNoMarketWork(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	if got := f.market.calls.Load(); got != 1 {
		t.Fatalf("market passes after one tick = %d", got)
	}
	token := issuePluginBearer(t, f.s, f.b, "recommendations:read")
	for i := 0; i < 5; i++ {
		decodeRecs(t, postRecs(f.a, fmt.Sprintf(`{"active_offers":[],"gold":%d,"slots":%d}`, 100_000*(i+1), i)))
		decodeRecs(t, postRecsAsPlugin(f.s, token, fmt.Sprintf(`{"active_offers":[],"gold":%d,"slots":8,"horizon_minutes":120}`, 1_000_000*(i+1))))
	}
	if rr := putPrefs(f.a, "/api/preferences", putRecPrefsBody(2)); rr.Code != http.StatusOK {
		t.Fatalf("PUT /api/preferences = %d: %s", rr.Code, rr.Body.String())
	}
	after := decodeRecs(t, postRecs(f.a, `{"active_offers":[],"gold":1000000000,"slots":8}`))
	if after.PreferencesVersion != 3 || after.HorizonMinutes != 120 {
		t.Errorf("after the PUT: version %d horizon %d, want the new version 3 and its default 120", after.PreferencesVersion, after.HorizonMinutes)
	}
	if !slices.Contains(recItemIDs(after), recMembers) {
		t.Error("a preferences write changed the Character's live membership")
	}
	if got := f.market.calls.Load(); got != 1 {
		t.Errorf("market passes = %d after requests and a preference write, want still 1", got)
	}
}

func putRecPrefsBody(version int) string {
	return fmt.Sprintf(`{"default_horizon_minutes":120,"blacklist_ids":[],"min_profit_per_slot":0,`+
		`"min_net_margin":0,"display":{"theme":"system","timezone":"UTC"},"notifications":{"fills":true,"sound":false},"version":%d}`, version)
}

func TestRecommendationExclusionsNeverComeBack(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	partial := decodeRecs(t, postRecs(f.a, fmt.Sprintf(`{"active_offers":[],"gold":1000000000,"slots":8,"skip":[%d,%d],"holding":[%d,999]}`,
		recFree, recMembers, recFree)))
	for _, id := range recItemIDs(partial) {
		if id == recFree || id == recMembers {
			t.Errorf("excluded item %d was suggested", id)
		}
	}
	if len(partial.Items) != 3 {
		t.Errorf("items = %v, want the three nobody excluded", recItemIDs(partial))
	}
	all := decodeRecs(t, postRecs(f.a, fmt.Sprintf(`{"active_offers":[],"gold":1000000000,"slots":8,"skip":[%d,%d,%d],"holding":[%d,%d]}`,
		recFree, recMembers, recBlacklisted, recThin, recPricey)))
	if all.Items == nil || len(all.Items) != 0 {
		t.Errorf("everything excluded = %v, want an empty array and no fallback", recItemIDs(all))
	}
}
