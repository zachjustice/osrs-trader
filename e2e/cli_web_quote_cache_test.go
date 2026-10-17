package e2e

// Issue #162: on-demand Quote evaluation, driven against the compiled
// `flip web` binary over real HTTPS. An item the tier's Market Snapshot does
// not hold is evaluated at most once per market generation however many
// Accounts ask (the result is a market fact, personalized per request), at
// most two evaluations run at once, a scheduler tick starts a fresh
// generation, and each Account has its own Quote allowance.
//
// The fake wiki observes evaluations: each one fetches its item's two
// timeseries, which SetTimeseriesDelay holds open long enough for concurrent
// fetches to overlap. Repeat fetches of one item can also be answered by the
// client's own disk cache, so a repeated evaluation is observed through
// score_generated_at_ms under a mutable FLIP_NOW instead -- an evaluation is
// stamped with the clock's time when it runs, a cached answer keeps its own.
// FLIP_MARKET_TICK_SECONDS shortens the scheduler's cadence so a real tick
// happens within a test.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// startQuoteCacheWeb starts the production server against fw under a
// mutable clock, with any extra environment.
func startQuoteCacheWeb(t *testing.T, w *harness.Workdir, fw *harness.FakeWiki, clock *harness.MutableClock, env map[string]string) *harness.WebProcess {
	t.Helper()
	full := map[string]string{"FLIP_API_BASE": fw.BaseURL(), "FLIP_NOW": clock.EnvValue()}
	for k, v := range env {
		full[k] = v
	}
	return w.StartWeb(t, full)
}

// coldQuoteItems is every listed item, other than Nature rune, whose history
// the scheduler's tick did not fetch: the Snapshot does not hold it and
// nothing has cached it, so a Quote for it is a cold on-demand evaluation.
func coldQuoteItems(t *testing.T, fw *harness.FakeWiki) []int64 {
	t.Helper()
	raw, err := os.ReadFile("testdata/wiki/mapping.json")
	if err != nil {
		t.Fatal(err)
	}
	var mapping []struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &mapping); err != nil {
		t.Fatal(err)
	}
	var cold []int64
	for _, item := range mapping {
		if item.ID != quoteNature && fw.TimeseriesRequests(int(item.ID), "5m") == 0 {
			cold = append(cold, item.ID)
		}
	}
	return cold
}

type quoteReply struct {
	status int
	raw    string
	header http.Header
}

// quoteAllAtOnce sends one Quote per item from client, all at once.
func quoteAllAtOnce(t *testing.T, client *http.Client, baseURL string, items []int64, query string) []quoteReply {
	t.Helper()
	path := ownCharacterPath(t, client, "/quote/")
	replies := make([]quoteReply, len(items))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, item := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s%s%d?%s", baseURL, path, item, query), nil)
			if err != nil {
				replies[i] = quoteReply{raw: err.Error()}
				return
			}
			resp, err := client.Do(req)
			if err != nil {
				replies[i] = quoteReply{raw: err.Error()}
				return
			}
			replies[i] = quoteReply{resp.StatusCode, readAndClose(t, resp), resp.Header}
		}()
	}
	close(start)
	wg.Wait()
	return replies
}

// Eight cold Slots quoted at once all succeed within one Account's burst, and
// no more than two of their evaluations ever run at the same time.
func TestWebQuoteEightColdItemsAtOnce(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc := startQuoteCacheWeb(t, w, fw, clock, nil)
	a := loginFollowing(t, proc, recEmailA)
	waitForQuoteSnapshot(t, a, proc.BaseURL)

	cold := coldQuoteItems(t, fw)
	if len(cold) < 8 {
		t.Fatalf("only %d cold items in the fixture market, want 8", len(cold))
	}
	cold = cold[:8]
	fw.SetTimeseriesDelay(300 * time.Millisecond)
	fw.ResetTimeseriesPeak()

	for i, reply := range quoteAllAtOnce(t, a, proc.BaseURL, cold, quoteOpen) {
		q := decodeQuote(t, reply.status, reply.raw, reply.header)
		if q.ItemID != cold[i] || q.UserID != recUserA {
			t.Errorf("cold item %d = %+v", cold[i], q)
		}
		if got := fw.TimeseriesRequests(int(cold[i]), "5m"); got != 1 {
			t.Errorf("item %d history fetched %d times, want once", cold[i], got)
		}
	}
	if peak := fw.PeakTimeseriesItems(); peak < 1 || peak > 2 {
		t.Errorf("at most %d items' evaluations ran at once, want 1 or 2", peak)
	}
}

// Many identical Quotes in flight together, from two Accounts, share one
// evaluation; the cached market fact then answers each Account with its own
// Portfolio and preferences, A's never reaching B.
func TestWebQuoteSharesOneEvaluationAndPersonalizesIt(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc := startQuoteCacheWeb(t, w, fw, clock, nil)
	a := loginFollowing(t, proc, recEmailA)
	b := loggedInClient(t, proc, recEmailB)
	waitForQuoteSnapshot(t, a, proc.BaseURL)

	recent := recScoreMs - 60*1000
	completed := recScoreMs - 30*1000
	w.SeedOffers(t, []harness.GEOffer{
		{Owner: recUserA, UUID: "a-open-nature", ItemID: quoteNature, ItemName: "Nature rune", IsBuy: true,
			Price: 137, QtyTotal: 10, State: "BUYING", Slot: intPtr(3), PostedAtMs: &recent, ImportedAtMs: recent},
		{Owner: recUserA, UUID: "a-sold-nature", ItemID: quoteNature, ItemName: "Nature rune",
			Price: 163, QtyFilled: 25, QtyTotal: 25, State: "SOLD", Slot: intPtr(5),
			PostedAtMs: &recent, CompletedAtMs: &completed, ImportedAtMs: recent},
	})
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE ge_offers SET departed=1 WHERE uuid='a-sold-nature'`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	fw.SetTimeseriesDelay(500 * time.Millisecond)
	var wg sync.WaitGroup
	var fromA, fromB []quoteReply
	nature := []int64{quoteNature, quoteNature, quoteNature, quoteNature, quoteNature}
	wg.Add(2)
	// One active Offer beside seven free Slots: one complete read.
	liveA := strings.NewReplacer("active_offers=[]", "active_offers="+url.QueryEscape(`[{"slot":3,"item_id":561,"is_buy":true}]`),
		"slots=8", "slots=7").Replace(quoteOpen)
	go func() { defer wg.Done(); fromA = quoteAllAtOnce(t, a, proc.BaseURL, nature, liveA) }()
	go func() { defer wg.Done(); fromB = quoteAllAtOnce(t, b, proc.BaseURL, nature, quoteOpen) }()
	wg.Wait()
	if got := fw.TimeseriesRequests(quoteNature, "5m"); got != 1 {
		t.Errorf("ten identical concurrent Quotes fetched Nature rune's history %d times, want one evaluation", got)
	}

	assertA := func(label string, q e2eQuote) {
		t.Helper()
		if q.UserID != recUserA || q.OpenOffers != 1 || q.RemainingSlots != 7 || q.LastSellPrice == nil ||
			*q.LastSellPrice != 163 || q.Qty == nil || *q.Qty != 0 || !q.LiveCapped {
			t.Errorf("%s: A = %+v, want its own open Offer, sale and no capacity for an item it is buying", label, q)
		}
	}
	assertB := func(label string, raw string, q e2eQuote) {
		t.Helper()
		if q.UserID != recUserB || q.OpenOffers != 0 || q.RemainingSlots != 8 || q.LastSellPrice != nil ||
			q.LastBuyPrice != nil || q.Qty == nil {
			t.Errorf("%s: B = %+v, want an empty Portfolio's answer", label, q)
		}
		if strings.Contains(raw, recUserA) {
			t.Errorf("%s: B's Quote names A: %s", label, raw)
		}
	}
	var market *e2eQuote
	sameMarket := func(label string, q e2eQuote) {
		t.Helper()
		if market == nil {
			market = &q
			return
		}
		if q.ScoreGeneratedAtMs != market.ScoreGeneratedAtMs || *q.Buy != *market.Buy || *q.Sell != *market.Sell ||
			*q.FullQty != *market.FullQty || *q.NetUnit != *market.NetUnit {
			t.Errorf("%s: market half = %+v, want the shared evaluation's %+v", label, q, *market)
		}
	}
	for i := range nature {
		qa := decodeQuote(t, fromA[i].status, fromA[i].raw, fromA[i].header)
		qb := decodeQuote(t, fromB[i].status, fromB[i].raw, fromB[i].header)
		assertA("concurrent", qa)
		assertB("concurrent", fromB[i].raw, qb)
		sameMarket("A concurrent", qa)
		sameMarket("B concurrent", qb)
	}

	// Later in the same generation the cached fact answers A, then B: the
	// clock has moved on, and an evaluation would carry the new time.
	clock.Set(t, marketFixtureNow+1)
	qa := mustQuote(t, a, proc.BaseURL, quoteNature, liveA)
	status, raw, header := getQuoteAs(t, b, proc.BaseURL, quoteNature, quoteOpen)
	qb := decodeQuote(t, status, raw, header)
	assertA("cached", qa)
	assertB("cached", raw, qb)
	sameMarket("A cached", qa)
	sameMarket("B cached", qb)
	if market.ScoreGeneratedAtMs != recScoreMs {
		t.Errorf("shared evaluation scored at %d, want %d", market.ScoreGeneratedAtMs, recScoreMs)
	}
}

// A scheduler tick rotates the cache: the next Quote for an item evaluated
// in the previous generation is evaluated again.
func TestWebQuoteCacheRotatesOnSchedulerTick(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc := startQuoteCacheWeb(t, w, fw, clock, map[string]string{"FLIP_MARKET_TICK_SECONDS": "1"})
	a := loginFollowing(t, proc, recEmailA)
	waitForQuoteSnapshot(t, a, proc.BaseURL)

	if q := mustQuote(t, a, proc.BaseURL, quoteNature, quoteOpen); q.ScoreGeneratedAtMs != recScoreMs {
		t.Fatalf("first evaluation scored at %d, want %d", q.ScoreGeneratedAtMs, recScoreMs)
	}
	next := marketFixtureNow + 1
	clock.Set(t, next)
	// Wait for a tick scored at the new time: the generation the first
	// evaluation was cached in is gone.
	deadline := time.Now().Add(20 * time.Second)
	for {
		status, raw, header := getQuoteAs(t, a, proc.BaseURL, recWater, quoteOpen)
		if status == http.StatusOK && decodeQuote(t, status, raw, header).ScoreGeneratedAtMs == int64(next*1000) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no scheduler tick at the new time: %d %s", status, raw)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if q := mustQuote(t, a, proc.BaseURL, quoteNature, quoteOpen); q.ScoreGeneratedAtMs != int64(next*1000) {
		t.Errorf("Quote after a tick scored at %d, want a fresh evaluation at %d", q.ScoreGeneratedAtMs, int64(next*1000))
	}
}

// One Account's sustained Quotes past 30 a minute are refused with retry
// guidance, while another Account is still served the cached fact from its
// own allowance; Snapshot hits are never limited.
func TestWebQuoteRateLimitIsPerAccount(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc := startQuoteCacheWeb(t, w, fw, clock, nil)
	a := loginFollowing(t, proc, recEmailA)
	b := loggedInClient(t, proc, recEmailB)
	waitForQuoteSnapshot(t, a, proc.BaseURL)

	const burst = 10
	for i := range burst {
		if status, raw, _ := getQuoteAs(t, a, proc.BaseURL, quoteNature, quoteOpen); status != http.StatusOK {
			t.Fatalf("A's Quote %d within its burst = %d: %s", i+1, status, raw)
		}
	}
	limited := func(label string, client *http.Client, item int64) {
		t.Helper()
		status, raw, header := getQuoteAs(t, client, proc.BaseURL, item, quoteOpen)
		if status != http.StatusTooManyRequests {
			t.Fatalf("%s = %d, want 429: %s", label, status, raw)
		}
		if after, err := strconv.Atoi(header.Get("Retry-After")); err != nil || after < 1 {
			t.Errorf("%s Retry-After = %q, want whole seconds", label, header.Get("Retry-After"))
		}
	}
	for range 5 {
		limited("A past its burst", a, quoteNature)
	}
	if q := mustQuote(t, a, proc.BaseURL, recWater, quoteOpen); q.UserID != recUserA {
		t.Errorf("A's Snapshot hit while limited = %+v", q)
	}
	// Sustained: the allowance refills at 30 a minute, one every two seconds.
	time.Sleep(2100 * time.Millisecond)
	mustQuote(t, a, proc.BaseURL, quoteNature, quoteOpen)
	limited("A past its refill", a, quoteNature)

	// B is served the fact A's first Quote cached -- scored before the clock
	// moved -- from B's own allowance.
	clock.Set(t, marketFixtureNow+1)
	for i := range burst {
		q := mustQuote(t, b, proc.BaseURL, quoteNature, quoteOpen)
		if q.UserID != recUserB || q.ScoreGeneratedAtMs != recScoreMs {
			t.Fatalf("B's Quote %d = %+v, want B's own answer from the cached evaluation", i+1, q)
		}
	}
	if got := fw.TimeseriesRequests(quoteNature, "5m"); got != 1 {
		t.Errorf("Nature rune's history fetched %d times, want once", got)
	}
	limited("B past its own burst", b, quoteNature)
}
