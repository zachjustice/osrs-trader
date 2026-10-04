package web

// quote_api_test.go covers issue #161's GET /api/quote/{item_id} through
// SecureHandler with real cookie-backed sessions, real minted Plugin bearer
// credentials and a real journal: who may call it, the strict input, the
// exact response shape and its null-versus-zero semantics, the personal
// checks and Portfolio per Account, snapshot freshness, and that a Quote
// neither writes anything nor changes what a Recommendation can draw from.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

// quoteKeys is the exact member set of a 200 body.
var quoteKeys = []string{
	"user_id", "score_generated_at_ms", "item_id", "name", "buy", "sell", "qty", "net_unit", "e_profit",
	"score", "full_qty", "live_capped", "rejected", "insta_buy", "insta_sell", "last_buy_price",
	"last_sell_price", "remaining_gold", "remaining_slots", "open_offers", "remaining_buy_limit",
}

func quotePath(item int64, query string) string {
	return fmt.Sprintf("/api/quote/%d?%s", item, query)
}

func getQuote(c *authClient, item int64, query string) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.do(http.MethodGet, quotePath(item, query), nil, nil)
}

func getQuoteAsPlugin(s *Server, token string, item int64, query string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, quotePath(item, query), nil, token))
	return rr
}

// decodeQuote strictly decodes a 200 and checks it carries exactly the
// documented members, every one present (null included).
func decodeQuote(t *testing.T, rr *httptest.ResponseRecorder) quoteResponse {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/quote = %d: %s", rr.Code, rr.Body.String())
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(rr.Body.Bytes(), &members); err != nil {
		t.Fatalf("decode members: %v: %s", err, rr.Body.String())
	}
	var keys []string
	for k := range members {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := slices.Clone(quoteKeys)
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Fatalf("members = %v, want exactly %v", keys, want)
	}
	var got quoteResponse
	dec := json.NewDecoder(bytes.NewReader(rr.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("decode quote: %v: %s", err, rr.Body.String())
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rr.Header().Get("Cache-Control"))
	}
	return got
}

func quoteNullPlan(q quoteResponse) bool {
	return q.Buy == nil && q.Sell == nil && q.Qty == nil && q.NetUnit == nil &&
		q.EProfit == nil && q.Score == nil && q.FullQty == nil
}

func TestQuoteOnDemandBudgetIsSharedByAccountSessions(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	plugin := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	const query = "horizon=30&gold=1&slots=1"
	for i := range quoteLimiterConfig.Burst {
		item := int64(2000 + i) // distinct, listed nowhere in the snapshot
		var rr *httptest.ResponseRecorder
		if i%2 == 0 {
			rr = getQuote(f.a, item, query)
		} else {
			rr = getQuoteAsPlugin(f.s, plugin, item, query)
		}
		if rr.Code != http.StatusNotFound {
			t.Fatalf("on-demand quote %d = %d, want 404: %s", i, rr.Code, rr.Body.String())
		}
	}
	if got := f.market.itemCalls.Load(); got != int64(quoteLimiterConfig.Burst) {
		t.Fatalf("evaluations = %d, want %d", got, quoteLimiterConfig.Burst)
	}
	if rr := getQuote(f.a, 9999, query); rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") == "" {
		t.Errorf("exhausted Account = %d, Retry-After %q, want 429 with header", rr.Code, rr.Header().Get("Retry-After"))
	}
	if got := f.market.itemCalls.Load(); got != int64(quoteLimiterConfig.Burst) {
		t.Errorf("limited request evaluated item: calls = %d", got)
	}
	if rr := getQuote(f.b, 9999, query); rr.Code != http.StatusNotFound {
		t.Errorf("other Account = %d, want its own allowance: %s", rr.Code, rr.Body.String())
	}
	decodeQuote(t, getQuote(f.a, recFree, query)) // snapshot hit spends no on-demand allowance
}

type blockedQuoteMarket struct {
	*recMarket
	entered chan struct{}
	release chan struct{}
}

func (m *blockedQuoteMarket) EvaluateItem(ctx context.Context, _ int64, _ int) (*ItemScore, error) {
	m.entered <- struct{}{}
	select {
	case <-m.release:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestQuoteOnDemandConcurrencyIsProcessWideAndContextAware(t *testing.T) {
	f, other := newRecFixture(t), newRecFixture(t)
	f.tick(t)
	other.tick(t)
	market := &blockedQuoteMarket{recMarket: &recMarket{}, entered: make(chan struct{}, quoteEvaluationConcurrency*2), release: make(chan struct{})}
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(market.release) }) }
	t.Cleanup(release)
	f.s.market, other.s.market = market, market
	first := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	second := issuePluginBearer(t, other.s, other.b, "recommendations:read")
	const query = "horizon=30&gold=1&slots=1"
	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, quoteEvaluationConcurrency*2)
	for i := range quoteEvaluationConcurrency * 2 {
		server, token := f.s, first
		if i%2 == 1 {
			server, token = other.s, second
		}
		wg.Add(1)
		go func(i int, server *Server, token string) {
			defer wg.Done()
			results <- getQuoteAsPlugin(server, token, int64(3000+i), query)
		}(i, server, token)
	}
	for range quoteEvaluationConcurrency {
		select {
		case <-market.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("concurrent evaluations did not fill the shared cap")
		}
	}
	select {
	case <-market.entered:
		t.Error("an additional evaluation entered while the shared cap was full")
	case <-time.After(100 * time.Millisecond):
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	canceled := make(chan struct{})
	go func() {
		req := pluginRequest(http.MethodGet, quotePath(9999, query), nil, first).WithContext(ctx)
		f.s.SecureHandler().ServeHTTP(httptest.NewRecorder(), req)
		close(canceled)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("canceled quote did not stop waiting for the shared slot")
	}
	select {
	case <-market.entered:
		t.Error("canceled quote reached the market")
	default:
	}
	release()
	wg.Wait()
	close(results)
	for rr := range results {
		if rr.Code != http.StatusNotFound {
			t.Errorf("released quote = %d, want 404: %s", rr.Code, rr.Body.String())
		}
	}
	if got := len(market.entered); got != quoteEvaluationConcurrency {
		t.Errorf("evaluations admitted after release = %d, want %d", got, quoteEvaluationConcurrency)
	}
}

func TestQuoteShapeAndNullSemantics(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const open = "horizon=30&gold=1000000000&slots=8"

	// A passing item held by the Snapshot: a full plan, nothing capped, no
	// rejection, no personal history.
	pass := decodeQuote(t, getQuote(f.a, recFree, open))
	if pass.UserID != recOwnerA || pass.ItemID != recFree || pass.Name != fmt.Sprintf("item-%d", recFree) ||
		pass.ScoreGeneratedAtMs != recScoreMs {
		t.Errorf("identity = %+v", pass)
	}
	if pass.Buy == nil || *pass.Buy != 1000 || *pass.Sell != 1150 || *pass.NetUnit != 150 || *pass.FullQty != 500 ||
		*pass.Qty != 500 || *pass.EProfit <= 0 || *pass.Score <= 0 || pass.LiveCapped || pass.Rejected != nil {
		t.Errorf("passing item = %+v, want the full uncapped plan and no rejection", pass)
	}
	if pass.InstaBuy == nil || *pass.InstaBuy != 1150 || pass.InstaSell == nil || *pass.InstaSell != 1000 {
		t.Errorf("insta prices = %v/%v, want the market's latest 1150/1000", pass.InstaBuy, pass.InstaSell)
	}
	if pass.LastBuyPrice != nil || pass.LastSellPrice != nil || pass.OpenOffers != 0 ||
		pass.RemainingGold != 1_000_000_000 || pass.RemainingSlots != 8 || pass.RemainingBuyLimit != 10_000 {
		t.Errorf("live context = %+v, want an empty Portfolio's", pass)
	}
	if got := f.market.itemCalls.Load(); got != 0 {
		t.Errorf("EvaluateItem calls = %d for a Snapshot item, want 0", got)
	}

	// Rejected by a fixed check: still priced, the check named.
	fixed := decodeQuote(t, getQuote(f.a, recFixedFail, open))
	if fixed.Rejected == nil || *fixed.Rejected != "liquidity" || fixed.Buy == nil || fixed.Qty == nil || *fixed.Qty != 500 {
		t.Errorf("fixed-check item = %+v, want rejected liquidity and still priced", fixed)
	}

	// Outside the Prefilter: scored on demand, at its own score time.
	outside := decodeQuote(t, getQuote(f.a, recOutside, open))
	if outside.Rejected != nil || outside.Buy == nil || *outside.Buy != 2000 || outside.ScoreGeneratedAtMs != recScoreMs+1 {
		t.Errorf("outside-Prefilter item = %+v, want an on-demand plan scored at its own time", outside)
	}
	if got := f.market.itemCalls.Load(); got != 2 {
		t.Errorf("EvaluateItem calls = %d, want one per item outside the Snapshot", got)
	}

	// No market proposal at all: every plan field is null, nothing is capped.
	none := decodeQuote(t, getQuote(f.a, recNoPlan, open))
	if !quoteNullPlan(none) || none.LiveCapped || none.Rejected == nil || *none.Rejected != "positive_net" {
		t.Errorf("no-plan item = %+v, want every plan field null, not capped, rejected positive_net", none)
	}
	// ...even with no gold or Slots to size it against.
	if q := decodeQuote(t, getQuote(f.a, recNoPlan, "horizon=30&gold=0&slots=0")); !quoteNullPlan(q) || q.LiveCapped {
		t.Errorf("no-plan item with no capacity = %+v, want still null and not capped", q)
	}

	// Zero gold and zero Slots: a plan exists, so full_qty is real and qty,
	// e_profit and score are zero -- "no capacity", not "no Quote".
	for name, query := range map[string]string{
		"zero gold":  "horizon=30&gold=0&slots=8",
		"zero Slots": "horizon=30&gold=1000000000&slots=0",
	} {
		q := decodeQuote(t, getQuote(f.a, recFree, query))
		if q.Buy == nil || *q.Buy != 1000 || *q.FullQty != 500 || *q.Qty != 0 || *q.EProfit != 0 || *q.Score != 0 || !q.LiveCapped {
			t.Errorf("%s = %+v, want the plan with zero qty, e_profit and score, live_capped", name, q)
		}
	}
	if q := decodeQuote(t, getQuote(f.a, recFree, "horizon=30&gold=1000000000&slots=0")); q.RemainingSlots != 0 {
		t.Errorf("remaining_slots = %d, want 0", q.RemainingSlots)
	}

	// Gold that buys only part of the order caps it.
	partial := decodeQuote(t, getQuote(f.a, recFree, "horizon=30&gold=250000&slots=1"))
	if *partial.Qty != 250 || *partial.FullQty != 500 || !partial.LiveCapped || *partial.Buy**partial.Qty > 250_000 {
		t.Errorf("gold-capped = qty %d of %d, want 250 of 500", *partial.Qty, *partial.FullQty)
	}

	// The Horizon is the caller's explicit one: the tiers price differently.
	if other := decodeQuote(t, getQuote(f.a, recFree, "horizon=120&gold=1000000000&slots=8")); *other.Score == *pass.Score {
		t.Error("30- and 120-minute Quotes scored alike; the Horizon is not the one asked for")
	}
}

func TestQuoteAppliesTheCallersOwnPreferences(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const query = "horizon=120&gold=1000000000&slots=8"

	// B excludes members items, blacklists recBlacklisted and holds a margin
	// floor only recThin fails; A takes them all.
	for _, tc := range []struct {
		item int64
		want string
	}{{recMembers, "members"}, {recBlacklisted, "blacklist"}, {recThin, "min_net_margin"}} {
		b := decodeQuote(t, getQuote(f.b, tc.item, query))
		if b.Rejected == nil || *b.Rejected != tc.want {
			t.Errorf("B item %d rejected = %v, want %s", tc.item, b.Rejected, tc.want)
		}
		if b.Buy == nil || b.Qty == nil {
			t.Errorf("B item %d = %+v, want a rejected item still priced", tc.item, b)
		}
		if a := decodeQuote(t, getQuote(f.a, tc.item, query)); a.Rejected != nil {
			t.Errorf("A item %d rejected = %q, want none: A's own preferences admit it", tc.item, *a.Rejected)
		}
	}

	// A profit floor is the Account's own, re-checked on its own Quote.
	db := openJournalFile(t, f.s.journalPath)
	if _, err := db.Exec(`UPDATE user_preferences SET min_profit_per_slot = 2000000000 WHERE user_id = ?`, string(recOwnerB)); err != nil {
		t.Fatal(err)
	}
	if b := decodeQuote(t, getQuote(f.b, recFree, query)); b.Rejected == nil || *b.Rejected != "min_profit" {
		t.Errorf("B item with an unreachable profit floor rejected = %v, want min_profit", b.Rejected)
	}
	if a := decodeQuote(t, getQuote(f.a, recFree, query)); a.Rejected != nil {
		t.Errorf("A rejected = %q; B's floor must not reach A", *a.Rejected)
	}

	// Personal checks apply to an item scored on demand too.
	if b := decodeQuote(t, getQuote(f.b, recOutside, query)); b.Rejected == nil || *b.Rejected != "min_profit" {
		t.Errorf("B on-demand item rejected = %v, want min_profit", b.Rejected)
	}
}

func TestQuoteZeroLimitPrecedesMembersAndHourlyGate(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	q := decodeQuote(t, getQuote(f.b, recZeroLimit, "horizon=30&gold=1000000&slots=1"))
	if q.Rejected == nil || *q.Rejected != "limit" {
		t.Errorf("zero-limit members item with failing hourly gate rejected = %v, want limit", q.Rejected)
	}
}

func TestQuoteReflectsOnlyTheCallersPortfolio(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	now := time.Now().UnixMilli()
	slot := int64(3)
	seedOffersFor(t, f.s, recOwnerA,
		// 9,990 of the 10,000 limit bought in the trailing window, then sold.
		offerRecord("a-buy", true, 990, 9_990, "BOUGHT", i64(now-60_000), recFree, "Free"),
		offerRecord("a-sell", false, 1_160, 9_990, "SOLD", i64(now-30_000), recFree, "Free"))
	open := offerRecord("a-open", true, 500, 0, "BUYING", nil, recThin, "Thin")
	open.QtyTotal, open.Slot = 100, &slot
	seedOffersFor(t, f.s, recOwnerA, open)
	const query = "horizon=30&gold=1000000000&slots=8"

	a := decodeQuote(t, getQuote(f.a, recFree, query))
	if a.LastBuyPrice == nil || *a.LastBuyPrice != 990 || a.LastSellPrice == nil || *a.LastSellPrice != 1_160 {
		t.Errorf("A last prices = %v/%v, want its own 990/1160", a.LastBuyPrice, a.LastSellPrice)
	}
	if a.RemainingBuyLimit != 10 || *a.Qty != 10 || *a.FullQty != 500 || !a.LiveCapped {
		t.Errorf("A = limit %d qty %d of %d capped %v, want its own 10 remaining and a capped Quote",
			a.RemainingBuyLimit, *a.Qty, *a.FullQty, a.LiveCapped)
	}
	if a.OpenOffers != 1 || a.RemainingSlots != 7 {
		t.Errorf("A open offers/slots = %d/%d, want 1 open Offer in a physical Slot and 7 free", a.OpenOffers, a.RemainingSlots)
	}

	// Account B holds nothing, and sees none of it.
	b := decodeQuote(t, getQuote(f.b, recFree, "horizon=120&gold=1000000000&slots=8"))
	if b.LastBuyPrice != nil || b.LastSellPrice != nil || b.RemainingBuyLimit != 10_000 || *b.Qty != 500 ||
		b.LiveCapped || b.OpenOffers != 0 || b.RemainingSlots != 8 {
		t.Errorf("B = %+v, want an empty Portfolio's answer: A's history must not reach it", b)
	}

	// An exhausted limit is zero capacity, not a missing plan.
	seedOffersFor(t, f.s, recOwnerA, offerRecord("a-more", true, 990, 10, "BOUGHT", i64(now-10_000), recFree, "Free"))
	full := decodeQuote(t, getQuote(f.a, recFree, query))
	if full.RemainingBuyLimit != 0 || *full.Qty != 0 || *full.FullQty != 500 || !full.LiveCapped {
		t.Errorf("exhausted limit = %+v, want remaining 0, qty 0, full_qty kept, live_capped", full)
	}
}

func TestQuoteAdmitsABrowserOrAScopedPluginOnly(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const query = "horizon=30&gold=1000000&slots=2"

	anon := newAuthClient(t, f.s)
	if rr := getQuote(anon, recFree, query); rr.Code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401: %s", rr.Code, rr.Body.String())
	}
	pending := loginAs(t, f.s, recEmailP)
	if rr := getQuote(pending, recFree, query); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "email_verification_required") {
		t.Errorf("unverified = %d, want 403 email_verification_required: %s", rr.Code, rr.Body.String())
	}

	browserRR := getQuote(f.a, recFree, query)
	decodeQuote(t, browserRR)
	read := issuePluginBearer(t, f.s, f.a, "recommendations:read")
	pluginRR := getQuoteAsPlugin(f.s, read, recFree, query)
	plugin := decodeQuote(t, pluginRR)
	if pluginRR.Body.String() != browserRR.Body.String() {
		t.Errorf("Plugin Quote = %s, want the Browser's %s", pluginRR.Body.String(), browserRR.Body.String())
	}
	if plugin.UserID != recOwnerA {
		t.Errorf("Plugin Quote user_id = %s, want its own Account", plugin.UserID)
	}

	noScope := issuePluginBearer(t, f.s, f.a, "trades:read offers:write decisions:write")
	if rr := getQuoteAsPlugin(f.s, noScope, recFree, query); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "insufficient_scope") {
		t.Errorf("Plugin without recommendations:read = %d, want 403 insufficient_scope: %s", rr.Code, rr.Body.String())
	}
	if rr := getQuoteAsPlugin(f.s, "not-a-token", recFree, query); rr.Code != http.StatusUnauthorized {
		t.Errorf("malformed bearer = %d, want 401", rr.Code)
	}
	if rr := f.a.do(http.MethodGet, quotePath(recFree, query), nil, map[string]string{"Authorization": "Bearer " + read}); rr.Code != http.StatusBadRequest {
		t.Errorf("cookie and bearer = %d, want 400", rr.Code)
	}

	// The owner is the credential's, never the request's.
	b := decodeQuote(t, f.b.do(http.MethodGet, quotePath(recFree, "horizon=120&gold=1&slots=1"), nil,
		map[string]string{"X-User-Id": string(recOwnerA)}))
	if b.UserID != recOwnerB {
		t.Errorf("X-User-Id selected %s", b.UserID)
	}
}

func TestQuoteRejectsEveryInvalidRequestBeforeAnyRead(t *testing.T) {
	f := newRecFixture(t)
	// No tick: a 422 is decided before the snapshot is ever consulted.
	for name, target := range map[string]string{
		"zero item":          "/api/quote/0?horizon=30&gold=1&slots=1",
		"negative item":      "/api/quote/-5?horizon=30&gold=1&slots=1",
		"text item":          "/api/quote/nature?horizon=30&gold=1&slots=1",
		"padded item":        "/api/quote/0561?horizon=30&gold=1&slots=1",
		"fractional item":    "/api/quote/1.5?horizon=30&gold=1&slots=1",
		"no query":           "/api/quote/101",
		"missing horizon":    "/api/quote/101?gold=1&slots=1",
		"missing gold":       "/api/quote/101?horizon=30&slots=1",
		"missing slots":      "/api/quote/101?horizon=30&gold=1",
		"repeated horizon":   "/api/quote/101?horizon=30&horizon=30&gold=1&slots=1",
		"repeated gold":      "/api/quote/101?horizon=30&gold=1&gold=1&slots=1",
		"repeated slots":     "/api/quote/101?horizon=30&gold=1&slots=1&slots=1",
		"unknown member":     "/api/quote/101?horizon=30&gold=1&slots=1&user_id=" + string(recOwnerB),
		"device member":      "/api/quote/101?horizon=30&gold=1&slots=1&device_id=x",
		"malformed escape":   "/api/quote/101?horizon=30&gold=1&slots=%zz",
		"empty horizon":      "/api/quote/101?horizon=&gold=1&slots=1",
		"unconfigured tier":  "/api/quote/101?horizon=60&gold=1&slots=1",
		"text horizon":       "/api/quote/101?horizon=thirty&gold=1&slots=1",
		"plus gold":          "/api/quote/101?horizon=30&gold=%2B1&slots=1",
		"padded gold":        "/api/quote/101?horizon=30&gold=01&slots=1",
		"spaced gold":        "/api/quote/101?horizon=30&gold=%201&slots=1",
		"exponent gold":      "/api/quote/101?horizon=30&gold=1e6&slots=1",
		"fractional gold":    "/api/quote/101?horizon=30&gold=0.5&slots=1",
		"negative gold":      "/api/quote/101?horizon=30&gold=-1&slots=1",
		"unsafe gold":        "/api/quote/101?horizon=30&gold=9007199254740992&slots=1",
		"overflow gold":      "/api/quote/101?horizon=30&gold=99999999999999999999&slots=1",
		"negative slots":     "/api/quote/101?horizon=30&gold=1&slots=-1",
		"nine slots":         "/api/quote/101?horizon=30&gold=1&slots=9",
		"fractional slots":   "/api/quote/101?horizon=30&gold=1&slots=1.5",
		"empty slots":        "/api/quote/101?horizon=30&gold=1&slots=",
		"semicolon separate": "/api/quote/101?horizon=30;gold=1&slots=1",
	} {
		if rr := f.a.do(http.MethodGet, target, nil, nil); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: GET %s = %d, want 422: %s", name, target, rr.Code, rr.Body.String())
		}
	}

	// A request body is refused too, on a GET that otherwise validates.
	if rr := f.a.do(http.MethodGet, quotePath(recFree, "horizon=30&gold=1&slots=1"), []byte(`{"gold":1}`),
		map[string]string{"Content-Type": "application/json"}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("GET with a body = %d, want 422: %s", rr.Code, rr.Body.String())
	}
	if got := f.market.itemCalls.Load(); got != 0 {
		t.Errorf("EvaluateItem calls = %d after only invalid requests, want 0", got)
	}
}

func TestQuoteAnswers404ForAnUnknownItemAnd503WhenNoSnapshotIsUsable(t *testing.T) {
	f := newRecFixture(t)
	const query = "horizon=30&gold=1000000&slots=2"
	unavailable := func(name string, item int64, reason string) {
		t.Helper()
		rr := getQuote(f.a, item, query)
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), reason) {
			t.Errorf("%s = %d, want 503 naming %s: %s", name, rr.Code, reason, rr.Body.String())
		}
	}

	// A Snapshot item and an on-demand item are both gated on a usable
	// Snapshot for the Horizon.
	unavailable("before the first tick", recFree, string(snapshot.ReasonNotReady))
	unavailable("on-demand before the first tick", recOutside, string(snapshot.ReasonNotReady))
	boom := errors.New("wiki unreachable")
	f.market.fail.Store(&boom)
	if err := f.s.RunMarketTick(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("failing tick = %v", err)
	}
	unavailable("after a failed tick", recFree, string(snapshot.ReasonSchedulerError))
	f.market.fail.Store(nil)
	f.market.skip.Store(120)
	f.tick(t)
	unavailable("after a partial tick", recFree, string(snapshot.ReasonPartialTick))
	f.market.skip.Store(0)
	f.tick(t)
	maxAge := int64(snapshot.MaxAgeIntervals * LiveShortlistIntervalSeconds * 1000)
	f.nowMs.Store(recScoreMs + maxAge + 1)
	unavailable("past twice the interval", recFree, string(snapshot.ReasonStale))
	unavailable("on-demand past twice the interval", recOutside, string(snapshot.ReasonStale))
	if got := f.market.itemCalls.Load(); got != 0 {
		t.Errorf("EvaluateItem calls = %d while the Snapshot was unusable, want 0", got)
	}
	f.nowMs.Store(recScoreMs + maxAge)
	decodeQuote(t, getQuote(f.a, recFree, query))

	// An unknown positive id is a 404, and nothing about it is a 5xx.
	for _, id := range []int64{999_999, 1, 9_007_199_254_740_992} {
		if rr := getQuote(f.a, id, query); rr.Code != http.StatusNotFound {
			t.Errorf("unknown item %d = %d, want 404: %s", id, rr.Code, rr.Body.String())
		}
	}
	// An evaluation that cannot be made right now is a 503, with no upstream
	// detail in the body.
	upstream := errors.New("dial tcp 10.0.0.1: i/o timeout")
	f.market.itemFail.Store(&upstream)
	rr := getQuote(f.a, recOutside, query)
	if rr.Code != http.StatusServiceUnavailable || strings.Contains(rr.Body.String(), "10.0.0.1") {
		t.Errorf("failed on-demand evaluation = %d, want a generic 503: %s", rr.Code, rr.Body.String())
	}
	// The Snapshot's own items never reach the market.
	f.market.itemFail.Store(nil)
	before := f.market.itemCalls.Load()
	decodeQuote(t, getQuote(f.a, recFree, query))
	if f.market.itemCalls.Load() != before {
		t.Error("a Snapshot item was evaluated on demand")
	}
}

func TestQuoteCreatesNoRecommendationAndDoesNotChangeTheSnapshot(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const body = `{"gold":1000000000,"slots":8}`
	before := recItemIDs(decodeRecs(t, postRecs(f.a, body)))
	recs, suggestions := countRows(t, f.s.journalPath, "recommendations"), countRows(t, f.s.journalPath, "suggestions")
	offers := countRows(t, f.s.journalPath, "ge_offers")
	snap, err := f.s.snapshots.Lookup(30)
	if err != nil {
		t.Fatal(err)
	}
	held := snap.Len()

	for _, item := range []int64{recFree, recOutside, recFixedFail, recNoPlan} {
		decodeQuote(t, getQuote(f.a, item, "horizon=30&gold=1000000000&slots=8"))
	}

	if got := countRows(t, f.s.journalPath, "recommendations"); got != recs {
		t.Errorf("Recommendations = %d after Quotes, want the %d before", got, recs)
	}
	if got := countRows(t, f.s.journalPath, "suggestions"); got != suggestions {
		t.Errorf("Suggestions = %d after Quotes, want the %d before", got, suggestions)
	}
	if got := countRows(t, f.s.journalPath, "ge_offers"); got != offers {
		t.Errorf("Offers = %d after Quotes, want the %d before", got, offers)
	}
	after, err := f.s.snapshots.Lookup(30)
	if err != nil {
		t.Fatal(err)
	}
	if after != snap || after.Len() != held {
		t.Errorf("Snapshot changed by on-demand Quotes: %d items, want the %d it held", after.Len(), held)
	}
	if _, _, in := after.Item(recOutside); in {
		t.Error("an item quoted on demand entered the Snapshot")
	}
	if got := recItemIDs(decodeRecs(t, postRecs(f.a, body))); !slices.Equal(got, before) {
		t.Errorf("Recommendation items = %v after quoting an item outside the Prefilter, want %v", got, before)
	}
}
