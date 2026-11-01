package web

// quote_api_test.go covers GET /api/quote/{item_id} through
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
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

// quoteKeys is the exact member set of a 200 body.
var quoteKeys = []string{
	"access_decision", "allowance", "billing_notice", "character_id", "user_id", "score_generated_at_ms", "item_id", "name", "buy", "sell", "qty", "net_unit", "e_profit",
	"score", "full_qty", "live_capped", "rejected", "insta_buy", "insta_sell", "last_buy_price",
	"last_sell_price", "remaining_gold", "remaining_slots", "open_offers", "remaining_buy_limit", "capacity_reasons", "sell_guidance",
}

// quotePath is the Quote route of item under owner's Character.
func quotePath(owner auth.UserID, item int64, query string) string {
	return charPath(owner, fmt.Sprintf("/quote/%d?%s", item, query))
}

func getQuote(c *authClient, item int64, query string) *httptest.ResponseRecorder {
	c.t.Helper()
	query = adviceTestQuery(c.owner, query)
	return c.do(http.MethodGet, quotePath(c.owner, item, query), nil, nil)
}

func getQuoteAsPlugin(s *Server, token string, item int64, query string) *httptest.ResponseRecorder {
	query = adviceTestQuery(recOwnerA, query)
	rr := httptest.NewRecorder()
	s.SecureHandler().ServeHTTP(rr, pluginRequest(http.MethodGet, bearerChar(token, fmt.Sprintf("/quote/%d?%s", item, query)), nil, token))
	return rr
}

func adviceTestQuery(owner auth.UserID, query string) string {
	if !strings.Contains(query, "active_offers=") || strings.Contains(query, "membership=") {
		return query
	}
	membership := "member"
	if owner == recOwnerB {
		membership = "f2p"
		query = strings.Replace(query, "slots=8", "slots=3", 1)
	}
	return query + "&membership=" + membership + "&f2p_world=false"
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

func TestQuoteShapeAndNullSemantics(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const open = "active_offers=[]&horizon=30&gold=1000000000&slots=8"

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
	if q := decodeQuote(t, getQuote(f.a, recNoPlan, "active_offers=[]&horizon=30&gold=0&slots=0")); !quoteNullPlan(q) || q.LiveCapped {
		t.Errorf("no-plan item with no capacity = %+v, want still null and not capped", q)
	}

	// Zero gold and zero Slots: a plan exists, so full_qty is real and qty,
	// e_profit and score are zero -- "no capacity", not "no Quote".
	for name, query := range map[string]string{
		"zero gold":  "active_offers=[]&horizon=30&gold=0&slots=8",
		"zero Slots": "active_offers=[]&horizon=30&gold=1000000000&slots=0",
	} {
		q := decodeQuote(t, getQuote(f.a, recFree, query))
		reason := map[string]capacityReason{"zero gold": reasonGold, "zero Slots": reasonSlots}[name]
		if !slices.Equal(q.CapacityReasons, []capacityReason{reason}) || q.Rejected != nil {
			t.Errorf("%s capacity/rejection = %v/%v", name, q.CapacityReasons, q.Rejected)
		}
		if q.Buy == nil || *q.Buy != 1000 || *q.FullQty != 500 || *q.Qty != 0 || *q.EProfit != 0 || *q.Score != 0 || !q.LiveCapped {
			t.Errorf("%s = %+v, want the plan with zero qty, e_profit and score, live_capped", name, q)
		}
	}
	if q := decodeQuote(t, getQuote(f.a, recFree, "active_offers=[]&horizon=30&gold=1000000000&slots=0")); q.RemainingSlots != 0 {
		t.Errorf("remaining_slots = %d, want 0", q.RemainingSlots)
	}

	// Gold that buys only part of the order caps it.
	partial := decodeQuote(t, getQuote(f.a, recFree, "active_offers=[]&horizon=30&gold=250000&slots=1"))
	if *partial.Qty != 250 || *partial.FullQty != 500 || !partial.LiveCapped || *partial.Buy**partial.Qty > 250_000 {
		t.Errorf("gold-capped = qty %d of %d, want 250 of 500", *partial.Qty, *partial.FullQty)
	}

	// The Horizon is the caller's explicit one: the tiers price differently.
	if other := decodeQuote(t, getQuote(f.a, recFree, "active_offers=[]&horizon=120&gold=1000000000&slots=8")); *other.Score == *pass.Score {
		t.Error("30- and 120-minute Quotes scored alike; the Horizon is not the one asked for")
	}
}

func TestQuoteAppliesTheCallersOwnPreferences(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const query = "active_offers=[]&horizon=120&gold=1000000000&slots=8"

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
	q := decodeQuote(t, getQuote(f.b, recZeroLimit, "active_offers=[]&horizon=30&gold=1000000&slots=1"))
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
	const query = "active_offers=[]&horizon=30&gold=1000000000&slots=8"

	a := decodeQuote(t, getQuote(f.a, recFree, query))
	if a.LastBuyPrice == nil || *a.LastBuyPrice != 990 || a.LastSellPrice == nil || *a.LastSellPrice != 1_160 {
		t.Errorf("A last prices = %v/%v, want its own 990/1160", a.LastBuyPrice, a.LastSellPrice)
	}
	if a.RemainingBuyLimit != 10 || *a.Qty != 10 || *a.FullQty != 500 || !a.LiveCapped {
		t.Errorf("A = limit %d qty %d of %d capped %v, want its own 10 remaining and a capped Quote",
			a.RemainingBuyLimit, *a.Qty, *a.FullQty, a.LiveCapped)
	}
	if !slices.Contains(a.CapacityReasons, "buy_limit_estimate") || a.Rejected != nil {
		t.Errorf("estimated limit capacity/rejection = %v/%v", a.CapacityReasons, a.Rejected)
	}
	if a.OpenOffers != 0 || a.RemainingSlots != 8 {
		t.Errorf("A open offers/slots = %d/%d, want the client snapshot’s 0 active Offers and 8 free Slots", a.OpenOffers, a.RemainingSlots)
	}

	// Account B holds nothing, and sees none of it.
	b := decodeQuote(t, getQuote(f.b, recFree, "active_offers=[]&horizon=120&gold=1000000000&slots=8"))
	if b.LastBuyPrice != nil || b.LastSellPrice != nil || b.RemainingBuyLimit != 10_000 || *b.Qty != 500 ||
		b.LiveCapped || b.OpenOffers != 0 || b.RemainingSlots != 3 {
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
	const query = "active_offers=[]&horizon=30&gold=1000000&slots=2"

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
	if rr := f.a.do(http.MethodGet, quotePath(recOwnerA, recFree, query), nil, map[string]string{"Authorization": "Bearer " + read}); rr.Code != http.StatusBadRequest {
		t.Errorf("cookie and bearer = %d, want 400", rr.Code)
	}

	// The owner is the credential's, never the request's.
	b := decodeQuote(t, f.b.do(http.MethodGet, quotePath(recOwnerB, recFree, "active_offers=[]&horizon=120&gold=1&slots=1&membership=f2p&f2p_world=true"), nil,
		map[string]string{"X-User-Id": string(recOwnerA)}))
	if b.UserID != recOwnerB {
		t.Errorf("X-User-Id selected %s", b.UserID)
	}
}

func TestQuoteRejectsEveryInvalidRequestBeforeAnyRead(t *testing.T) {
	f := newRecFixture(t)
	// No tick: a 422 is decided before the snapshot is ever consulted.
	for name, target := range map[string]string{
		"zero item":          charPath(recOwnerA, "/quote/0?active_offers=[]&horizon=30&gold=1&slots=1"),
		"negative item":      charPath(recOwnerA, "/quote/-5?active_offers=[]&horizon=30&gold=1&slots=1"),
		"text item":          charPath(recOwnerA, "/quote/nature?active_offers=[]&horizon=30&gold=1&slots=1"),
		"padded item":        charPath(recOwnerA, "/quote/0561?active_offers=[]&horizon=30&gold=1&slots=1"),
		"fractional item":    charPath(recOwnerA, "/quote/1.5?active_offers=[]&horizon=30&gold=1&slots=1"),
		"no query":           charPath(recOwnerA, "/quote/101"),
		"missing horizon":    charPath(recOwnerA, "/quote/101?gold=1&slots=1"),
		"missing gold":       charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&slots=1"),
		"missing slots":      charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1"),
		"repeated horizon":   charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&active_offers=[]&horizon=30&gold=1&slots=1"),
		"repeated gold":      charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1&gold=1&slots=1"),
		"repeated slots":     charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1&slots=1&slots=1"),
		"unknown member":     charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1&slots=1&user_id=") + string(recOwnerB),
		"device member":      charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1&slots=1&device_id=x"),
		"malformed escape":   charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1&slots=%zz"),
		"empty horizon":      charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=&gold=1&slots=1"),
		"unconfigured tier":  charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=60&gold=1&slots=1"),
		"text horizon":       charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=thirty&gold=1&slots=1"),
		"plus gold":          charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=%2B1&slots=1"),
		"padded gold":        charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=01&slots=1"),
		"spaced gold":        charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=%201&slots=1"),
		"exponent gold":      charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1e6&slots=1"),
		"fractional gold":    charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=0.5&slots=1"),
		"negative gold":      charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=-1&slots=1"),
		"unsafe gold":        charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=9007199254740992&slots=1"),
		"overflow gold":      charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=99999999999999999999&slots=1"),
		"negative slots":     charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1&slots=-1"),
		"nine slots":         charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1&slots=9"),
		"fractional slots":   charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1&slots=1.5"),
		"empty slots":        charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30&gold=1&slots="),
		"semicolon separate": charPath(recOwnerA, "/quote/101?active_offers=[]&horizon=30;gold=1&slots=1"),
	} {
		if rr := f.a.do(http.MethodGet, target, nil, nil); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: GET %s = %d, want 422: %s", name, target, rr.Code, rr.Body.String())
		}
	}

	// A request body is refused too, on a GET that otherwise validates.
	if rr := f.a.do(http.MethodGet, quotePath(recOwnerA, recFree, "active_offers=[]&horizon=30&gold=1&slots=1"), []byte(`{"active_offers":[],"gold":1}`),
		map[string]string{"Content-Type": "application/json"}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("GET with a body = %d, want 422: %s", rr.Code, rr.Body.String())
	}
	if got := f.market.itemCalls.Load(); got != 0 {
		t.Errorf("EvaluateItem calls = %d after only invalid requests, want 0", got)
	}
}

func TestQuoteAnswers404ForAnUnknownItemAnd503WhenNoSnapshotIsUsable(t *testing.T) {
	f := newRecFixture(t)
	const query = "active_offers=[]&horizon=30&gold=1000000&slots=2"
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
	maxAge := int64(snapshot.MaxAgeIntervals * MarketSnapshotIntervalSeconds * 1000)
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

// An on-demand Quote takes the item's Prefilter evidence from the generation
// it is priced against, not from market.db. A listed item that generation
// did not measure answers exactly as a failed fetch does: it exists, but it
// cannot be priced until a generation measures it.
func TestQuoteOfAListedItemTheGenerationDoesNotMeasureAnswersAsAFailedFetch(t *testing.T) {
	f := newRecFixture(t)
	const query = "active_offers=[]&horizon=30&gold=1000000&slots=2"
	f.tick(t)
	upstream := errors.New("timeseries unreachable")
	f.market.itemFail.Store(&upstream)
	failed := getQuote(f.a, recOutside, query)
	f.market.itemFail.Store(nil)
	if failed.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed fetch = %d: %s", failed.Code, failed.Body.String())
	}

	f.market.unmeasured.Store(recOutside)
	f.tick(t)
	rr := getQuote(f.a, recOutside, query)
	if rr.Code != failed.Code || rr.Body.String() != failed.Body.String() {
		t.Errorf("unmeasured listed item = %d %s, want the failed fetch's %d %s",
			rr.Code, rr.Body.String(), failed.Code, failed.Body.String())
	}
	if rr := getQuote(f.a, 999_999, query); rr.Code != http.StatusNotFound {
		t.Errorf("unlisted item = %d, want 404 still: %s", rr.Code, rr.Body.String())
	}

	// The next generation that measures it prices it from that measurement.
	f.market.unmeasured.Store(0)
	f.tick(t)
	if q := decodeQuote(t, getQuote(f.a, recOutside, query)); q.ItemID != recOutside || q.Rejected != nil || q.Buy == nil {
		t.Errorf("measured again = %+v, want a priced Quote", q)
	}
}

func TestQuoteCreatesNoRecommendationAndDoesNotChangeTheSnapshot(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const body = `{"active_offers":[],"gold":1000000000,"slots":8}`
	before := recItemIDs(decodeRecs(t, postRecs(f.a, body)))
	recs, suggestions := countRows(t, f.s.journalPath, "recommendations"), countRows(t, f.s.journalPath, "suggestions")
	offers := countRows(t, f.s.journalPath, "ge_offers")
	snap, err := f.s.snapshots.Lookup(30)
	if err != nil {
		t.Fatal(err)
	}
	held := snap.Len()

	for _, item := range []int64{recFree, recOutside, recFixedFail, recNoPlan} {
		decodeQuote(t, getQuote(f.a, item, "active_offers=[]&horizon=30&gold=1000000000&slots=8"))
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

// A cap that drops the plan below the Account's profit floor leaves no
// quantity, explained by the constraint that capped it: min_profit is a
// rejection of the proposal itself, never a capacity reason.
func TestQuoteCappedBelowTheProfitFloorNamesOnlyTheCap(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	const query = "active_offers=[]&horizon=30&gold=1000000000&slots=8"
	full := decodeQuote(t, getQuote(f.a, recFree, query))
	if full.Rejected != nil || full.EProfit == nil || *full.Qty != *full.FullQty {
		t.Fatalf("uncapped Quote = %+v, want an admitted full plan", full)
	}
	db := openJournalFile(t, f.s.journalPath)
	floor := int64(*full.EProfit / 2)
	if _, err := db.Exec(`UPDATE user_preferences SET min_profit_per_slot = ? WHERE user_id = ?`, floor, string(recOwnerA)); err != nil {
		t.Fatal(err)
	}
	// 9,990 of the 10,000 limit bought in the trailing window leaves 10.
	seedOffersFor(t, f.s, recOwnerA, offerRecord("a-buy", true, 990, 9_990, "BOUGHT", i64(time.Now().UnixMilli()-60_000), recFree, "Free"),
		offerRecord("a-sell", false, 1_160, 9_990, "SOLD", i64(time.Now().UnixMilli()-30_000), recFree, "Free"))
	q := decodeQuote(t, getQuote(f.a, recFree, query))
	if q.Rejected != nil || q.Qty == nil || *q.Qty != 0 || !slices.Equal(q.CapacityReasons, []capacityReason{reasonBuyLimitEstimate}) {
		t.Errorf("capped below the floor = rejected %v qty %v reasons %v, want admitted, zero qty and only buy_limit_estimate",
			q.Rejected, *q.Qty, q.CapacityReasons)
	}
}
