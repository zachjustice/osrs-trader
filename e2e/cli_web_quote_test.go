package e2e

// GET /api/quote/{item_id}, driven against the compiled
// `flip web` binary over real HTTPS. The production scheduler publishes one
// shared Market Snapshot per tier from the frozen testdata/wiki market; a
// Quote reads an item from it when it holds the item, evaluates it on demand
// with the same fetch and model pass when it does not (Nature rune is outside
// the global Prefilter), and then applies the caller's own Personal
// preferences and Portfolio. It never creates a Recommendation and never
// changes what a later Recommendation can draw from.
//
// The mutable FLIP_NOW file lets the compiled-server test advance past the
// Snapshot freshness limit before the next scheduler tick. A partial tick is
// covered by internal/tradelog/web's controlled-handler test.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

const (
	// quoteNature is outside the global Prefilter: the Snapshot does not hold it.
	quoteNature = 561
	// quoteFeather is in the Snapshot and fails a fixed check.
	quoteFeather = 314
	// quoteDragonArrow is outside the Prefilter and has no market plan at all.
	quoteDragonArrow = 11212

	quoteOpen = "active_offers=[]&horizon=480&gold=1000000&slots=8"
)

// e2eQuote mirrors the documented 200 body; decoding refuses any other
// member, and every nullable one is a pointer so null is distinguishable.
type e2eQuote struct {
	AccessDecision     map[string]any   `json:"access_decision"`
	BillingNotice      any              `json:"billing_notice"`
	Allowance          any              `json:"allowance"`
	CharacterID        string           `json:"character_id"`
	UserID             string           `json:"user_id"`
	ScoreGeneratedAtMs int64            `json:"score_generated_at_ms"`
	ItemID             int64            `json:"item_id"`
	Name               string           `json:"name"`
	Buy                *int64           `json:"buy"`
	Sell               *int64           `json:"sell"`
	Qty                *int64           `json:"qty"`
	NetUnit            *float64         `json:"net_unit"`
	EProfit            *float64         `json:"e_profit"`
	Score              *float64         `json:"score"`
	FullQty            *int64           `json:"full_qty"`
	LiveCapped         bool             `json:"live_capped"`
	CapacityReasons    []string         `json:"capacity_reasons"`
	Rejected           *string          `json:"rejected"`
	InstaBuy           *int64           `json:"insta_buy"`
	InstaSell          *int64           `json:"insta_sell"`
	LastBuyPrice       *int64           `json:"last_buy_price"`
	LastSellPrice      *int64           `json:"last_sell_price"`
	RemainingGold      int64            `json:"remaining_gold"`
	RemainingSlots     int              `json:"remaining_slots"`
	OpenOffers         int              `json:"open_offers"`
	RemainingBuyLimit  int64            `json:"remaining_buy_limit"`
	SellGuidance       *e2eSellGuidance `json:"sell_guidance"`
}

var e2eQuoteKeys = []string{
	"access_decision",
	"billing_notice",
	"allowance",
	"character_id",
	"user_id", "score_generated_at_ms", "item_id", "name", "buy", "sell", "qty", "net_unit", "e_profit",
	"score", "full_qty", "live_capped", "rejected", "insta_buy", "insta_sell", "last_buy_price",
	"last_sell_price", "remaining_gold", "remaining_slots", "open_offers", "remaining_buy_limit", "capacity_reasons", "sell_guidance",
}

func (q e2eQuote) planIsNull() bool {
	return q.Buy == nil && q.Sell == nil && q.Qty == nil && q.NetUnit == nil &&
		q.EProfit == nil && q.Score == nil && q.FullQty == nil
}

func (q e2eQuote) rejection() string {
	if q.Rejected == nil {
		return "<none>"
	}
	return *q.Rejected
}

// getQuoteAs quotes item for the Character of the Account client is signed in to.
func getQuoteAs(t *testing.T, client *http.Client, baseURL string, item int64, query string) (int, string, http.Header) {
	t.Helper()
	return getQuotePath(t, client, baseURL, ownCharacterPath(t, client, fmt.Sprintf("/quote/%d?%s", item, query)), "")
}

func getQuotePath(t *testing.T, client *http.Client, baseURL, path, bearer string) (int, string, http.Header) {
	t.Helper()
	if bearer != "" {
		path = scopedPortfolioPath(t, bearer, http.MethodGet, path)
	} else {
		path = scopedPortfolioPath(t, client, http.MethodGet, path)
	}
	path = e2eAdviceQuery(path)
	req, err := http.NewRequest(http.MethodGet, baseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
		client = independentWebClient(t)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp.StatusCode, readAndClose(t, resp), resp.Header
}

func e2eAdviceQuery(path string) string {
	if !strings.Contains(path, "active_offers=") || strings.Contains(path, "membership=") {
		return path
	}
	membership := "member"
	if strings.Contains(path, harness.CharacterOf(recUserB)) {
		membership = "f2p"
		path = strings.Replace(path, "slots=8", "slots=3", 1)
	}
	return path + "&membership=" + membership + "&f2p_world=false"
}

func decodeQuote(t *testing.T, status int, raw string, header http.Header) e2eQuote {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("GET /api/quote = %d: %s", status, raw)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &members); err != nil {
		t.Fatalf("decode members: %v: %s", err, raw)
	}
	keys := make([]string, 0, len(members))
	for k := range members {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := slices.Clone(e2eQuoteKeys)
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Fatalf("members = %v, want exactly %v", keys, want)
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var got e2eQuote
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("decode quote: %v: %s", err, raw)
	}
	if header.Get("Cache-Control") != "no-store" || header.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v, want no-store JSON", header)
	}
	return got
}

func mustQuote(t *testing.T, client *http.Client, baseURL string, item int64, query string) e2eQuote {
	t.Helper()
	status, raw, header := getQuoteAs(t, client, baseURL, item, query)
	return decodeQuote(t, status, raw, header)
}

// waitForQuoteSnapshot polls until the scheduler's first tick has published.
func waitForQuoteSnapshot(t *testing.T, client *http.Client, baseURL string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		status, raw, _ := getQuoteAs(t, client, baseURL, recWater, quoteOpen)
		if status != http.StatusServiceUnavailable {
			if status != http.StatusOK {
				t.Fatalf("first Quote = %d: %s", status, raw)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no Market Snapshot was published: %s", raw)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestWebQuotePinsShapeAndNullSemantics is the contract's centre: the exact
// response for a passing item, a fixed-check rejection, personal-check
// rejections, an item outside the Prefilter, and zero gold and Slots.
func TestWebQuotePinsShapeAndNullSemantics(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	b := loggedInClient(t, proc, recEmailB)
	waitForQuoteSnapshot(t, a, proc.BaseURL)
	recsBefore, suggestionsBefore := countRecommendationRows(t, w)

	// A passing item held by the Snapshot: a full, uncapped plan.
	pass := mustQuote(t, a, proc.BaseURL, recWater, quoteOpen)
	if pass.UserID != recUserA || pass.ScoreGeneratedAtMs != recScoreMs || pass.ItemID != recWater || pass.Name != "Water rune" {
		t.Errorf("identity = %+v", pass)
	}
	if pass.Rejected != nil || pass.LiveCapped || pass.Buy == nil || *pass.Buy != 5 || *pass.Sell != 6 || *pass.NetUnit != 1 ||
		*pass.FullQty != 49_355 || *pass.Qty != 49_355 || *pass.EProfit <= 0 || *pass.Score <= 0 {
		t.Errorf("passing item = %+v, want the full uncapped plan and no rejection", pass)
	}
	if pass.InstaBuy == nil || *pass.InstaBuy != 6 || pass.InstaSell == nil || *pass.InstaSell != 6 {
		t.Errorf("insta prices = %v/%v", pass.InstaBuy, pass.InstaSell)
	}
	if pass.LastBuyPrice != nil || pass.LastSellPrice != nil || pass.RemainingGold != 1_000_000 || pass.RemainingSlots != 8 ||
		pass.OpenOffers != 0 || pass.RemainingBuyLimit != 50_000 {
		t.Errorf("live context = %+v, want an empty Portfolio's", pass)
	}

	// Rejected by a fixed check: still priced, the check named.
	fixed := mustQuote(t, a, proc.BaseURL, quoteFeather, quoteOpen)
	if fixed.rejection() != "mean_reversion" || fixed.Buy == nil || *fixed.Buy != 2 || fixed.Qty == nil || *fixed.Qty != 25_269 {
		t.Errorf("fixed-check item = %+v, want rejected mean_reversion and still priced", fixed)
	}

	// Rejected by a personal check. Each Account's own preferences decide: B
	// excludes members items and blacklists Earth rune, holds a 0.05 margin
	// floor and a 30,000 profit floor; A holds none of them.
	const q240 = "active_offers=[]&horizon=240&gold=1000000&slots=8"
	check := func(name string, client *http.Client, item int64, want string) {
		t.Helper()
		q := mustQuote(t, client, proc.BaseURL, item, q240)
		if q.rejection() != want {
			t.Errorf("%s: item %d rejected = %s, want %s", name, item, q.rejection(), want)
		}
		if want != "<none>" && (q.Buy == nil || q.Qty == nil) {
			t.Errorf("%s: a rejected item must still be priced: %+v", name, q)
		}
	}
	check("members", b, recScales, "members")
	check("blacklist", b, recEarth, "blacklist")
	check("A's members item", a, recScales, "<none>")
	check("A's blacklist-free item", a, recEarth, "<none>")
	// A preferences write changes B's blacklist and floors, while B's game
	// signal still excludes members items.
	put := `{"default_horizon_minutes":240,"blacklist_ids":[],"min_profit_per_slot":30000,"min_net_margin":0.05,` +
		`"display":{"theme":"system","timezone":"UTC"},"notifications":{"fills":true,"sound":false},"version":7}`
	if resp, raw := putPreferences(t, b, proc.BaseURL, put, "", "application/json"); resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/preferences = %d: %s", resp.StatusCode, raw)
	}
	check("profit floor", b, recEarth, "min_profit")
	check("membership survives PUT", b, recArrow, "members")
	check("B's passing item", b, recWater, "<none>")
	check("A's margin-floor item", a, recArrow, "<none>")

	// Outside the Prefilter: evaluated on demand, priced, and capped by gold
	// (1,000,000 / 144) rather than by the buy limit. The Prefilter's fixed
	// gate is the reason it would not be recommended.
	outside := mustQuote(t, a, proc.BaseURL, quoteNature, quoteOpen)
	if outside.Name != "Nature rune" || outside.rejection() != "prefilter" || outside.Buy == nil || *outside.Buy != 144 ||
		*outside.Sell != 150 || *outside.FullQty != 18_000 || *outside.Qty != 6_944 || !outside.LiveCapped ||
		outside.RemainingBuyLimit != 18_000 || outside.ScoreGeneratedAtMs == 0 {
		t.Errorf("outside-Prefilter item = %+v", outside)
	}
	// No market proposal at all: every plan field is null and nothing is capped.
	none := mustQuote(t, a, proc.BaseURL, quoteDragonArrow, quoteOpen)
	if !none.planIsNull() || none.LiveCapped || none.rejection() != "prefilter" || none.InstaBuy == nil || *none.InstaBuy != 1888 ||
		none.RemainingBuyLimit != 11_000 {
		t.Errorf("no-plan item = %+v, want a null plan, not capped, with the market's own prices", none)
	}
	if q := mustQuote(t, a, proc.BaseURL, quoteDragonArrow, "active_offers=[]&horizon=480&gold=0&slots=0"); !q.planIsNull() || q.LiveCapped {
		t.Errorf("no-plan item with no capacity = %+v, want still null and not capped: zero is not null", q)
	}

	// Zero gold and zero Slots: a plan exists, so the market's buy, sell,
	// net_unit and full_qty are reported and qty, e_profit and score are zero.
	for name, query := range map[string]string{
		"zero gold":  "active_offers=[]&horizon=480&gold=0&slots=8",
		"zero Slots": "active_offers=[]&horizon=480&gold=1000000&slots=0",
	} {
		for _, item := range []int64{recWater, quoteNature} {
			q := mustQuote(t, a, proc.BaseURL, item, query)
			if q.Buy == nil || q.Sell == nil || q.NetUnit == nil || q.FullQty == nil || *q.FullQty == 0 ||
				q.Qty == nil || *q.Qty != 0 || *q.EProfit != 0 || *q.Score != 0 || !q.LiveCapped {
				t.Errorf("%s, item %d = %+v, want the plan with zero qty, e_profit and score, live_capped", name, item, q)
			}
		}
	}
	if q := mustQuote(t, a, proc.BaseURL, recWater, "active_offers=[]&horizon=480&gold=1000000&slots=0"); q.RemainingSlots != 0 || q.RemainingGold != 1_000_000 {
		t.Errorf("zero Slots echoes = %+v", q)
	}

	// The Horizon is the caller's explicit one: the two tiers price differently.
	if other := mustQuote(t, a, proc.BaseURL, recWater, "active_offers=[]&horizon=240&gold=1000000&slots=8"); *other.Score == *pass.Score {
		t.Error("240- and 480-minute Quotes scored alike; the Horizon is not the one asked for")
	}

	// A Quote creates no Recommendation, and quoting an item outside the
	// Prefilter does not add it to a later one.
	if recs, suggestions := countRecommendationRows(t, w); recs != recsBefore || suggestions != suggestionsBefore {
		t.Errorf("Quotes created %d Recommendations and %d Suggestions", recs-recsBefore, suggestions-suggestionsBefore)
	}
	recs := mustRecommend(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000000,"slots":8}`)
	if want := []int64{recWater, recEarth, recArrow, recScales}; !slices.Equal(recs.ids(), want) {
		t.Errorf("Recommendation items = %v after quoting items outside the Prefilter, want %v", recs.ids(), want)
	}
}

// An on-demand Quote opens no market.db: once a generation is installed, an
// item outside the Snapshot takes its Prefilter evidence from that
// generation, so removing market.db changes neither whether nor how it is
// priced, and nothing recreates the file.
func TestWebQuoteOnDemandNeedsNoMarketDB(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	waitForQuoteSnapshot(t, a, proc.BaseURL)

	if _, err := os.Stat(w.DBPath()); err != nil {
		t.Fatalf("the first tick left no market.db to remove: %v", err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(w.DBPath() + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if got := fw.TimeseriesRequests(quoteNature, "5m"); got != 0 {
		t.Fatalf("Nature rune's history was fetched %d times before market.db was removed, want an evaluation after", got)
	}

	outside := mustQuote(t, a, proc.BaseURL, quoteNature, quoteOpen)
	if outside.Name != "Nature rune" || outside.rejection() != "prefilter" || outside.Buy == nil || *outside.Buy != 144 ||
		*outside.Sell != 150 || *outside.FullQty != 18_000 || *outside.Qty != 6_944 || !outside.LiveCapped ||
		outside.RemainingBuyLimit != 18_000 {
		t.Errorf("outside-Prefilter item without market.db = %+v, want the same Quote as with it", outside)
	}
	if got := fw.TimeseriesRequests(quoteNature, "5m"); got != 1 {
		t.Errorf("Nature rune's history fetched %d times, want one on-demand evaluation", got)
	}
	if _, err := os.Stat(w.DBPath()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("market.db exists again after an on-demand Quote (stat err %v)", err)
	}
}

func TestWebQuoteZeroLimitPrecedesMembersAndHourlyGate(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	raw, err := os.ReadFile("testdata/wiki/mapping.json")
	if err != nil {
		t.Fatal(err)
	}
	var mapping []map[string]any
	if err := json.Unmarshal(raw, &mapping); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range mapping {
		if item["id"] == float64(quoteDragonArrow) {
			if item["members"] != true {
				t.Fatal("Dragon arrow fixture is not a members item")
			}
			item["limit"] = 0
			found = true
			break
		}
	}
	if !found {
		t.Fatal("Dragon arrow missing from mapping fixture")
	}
	modified, err := json.Marshal(mapping)
	if err != nil {
		t.Fatal(err)
	}
	fw.SetMapping(modified)
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	b := loggedInClient(t, proc, recEmailB) // excludes members items
	waitForQuoteSnapshot(t, b, proc.BaseURL)
	q := mustQuote(t, b, proc.BaseURL, quoteDragonArrow, quoteOpen)
	if q.rejection() != "limit" {
		t.Errorf("zero-limit members item outside the hourly gate rejected = %s, want limit", q.rejection())
	}
}

// TestWebQuoteServesOnlyTheCallersPortfolio gives two Accounts opposite
// histories over one Snapshot and shows each Quote reflects only its own.
func TestWebQuoteServesOnlyTheCallersPortfolio(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE user_preferences SET members=1, blacklist_ids_json='[]', min_profit_per_slot=0,
		min_net_margin=0 WHERE user_id=?`, recUserB); err != nil {
		t.Fatal(err)
	}
	db.Close()
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	b := loggedInClient(t, proc, recEmailB)
	waitForQuoteSnapshot(t, a, proc.BaseURL)

	recent := recScoreMs - 60*1000
	completed := recScoreMs - 30*1000
	w.SeedOffers(t, []harness.GEOffer{
		{Owner: recUserA, UUID: "a-water-buy", ItemID: recWater, ItemName: "Water rune", IsBuy: true,
			Price: 71, QtyFilled: 49_995, QtyTotal: 49_995, State: "BOUGHT", Slot: intPtr(0),
			PostedAtMs: &recent, CompletedAtMs: &completed, ImportedAtMs: recent},
		{Owner: recUserA, UUID: "a-water-sell", ItemID: recWater, ItemName: "Water rune",
			Price: 91, QtyFilled: 49_995, QtyTotal: 49_995, State: "SOLD", Slot: intPtr(0),
			PostedAtMs: &recent, CompletedAtMs: &completed, ImportedAtMs: recent},
		{Owner: recUserA, UUID: "a-open-nature", ItemID: quoteNature, ItemName: "Nature rune", IsBuy: true,
			Price: 100, QtyTotal: 10, State: "BUYING", Slot: intPtr(3), PostedAtMs: &recent, ImportedAtMs: recent},
		{Owner: recUserB, UUID: "b-water-buy", ItemID: recWater, ItemName: "Water rune", IsBuy: true,
			Price: 171, QtyFilled: 49_990, QtyTotal: 49_990, State: "BOUGHT", Slot: intPtr(0),
			PostedAtMs: &recent, CompletedAtMs: &completed, ImportedAtMs: recent},
		{Owner: recUserB, UUID: "b-water-sell", ItemID: recWater, ItemName: "Water rune",
			Price: 191, QtyFilled: 49_990, QtyTotal: 49_990, State: "SOLD", Slot: intPtr(0),
			PostedAtMs: &recent, CompletedAtMs: &completed, ImportedAtMs: recent},
	})

	// Departed Offers keep their fills and prices but occupy no Slot.
	db = harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE ge_offers SET departed=1 WHERE uuid IN
		('a-water-buy','a-water-sell','b-water-buy','b-water-sell')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// One active Offer beside seven free Slots: one complete read.
	liveA := strings.NewReplacer("active_offers=[]", "active_offers="+url.QueryEscape(`[{"slot":3,"item_id":561,"is_buy":true}]`),
		"slots=8", "slots=7").Replace(quoteOpen)
	gotA := mustQuote(t, a, proc.BaseURL, recWater, liveA)
	gotB := mustQuote(t, b, proc.BaseURL, recWater, quoteOpen)
	if gotA.LastBuyPrice == nil || *gotA.LastBuyPrice != 71 || gotA.LastSellPrice == nil || *gotA.LastSellPrice != 91 ||
		gotA.RemainingBuyLimit != 5 || *gotA.Qty != 5 || *gotA.FullQty != 49_355 || !gotA.LiveCapped ||
		gotA.OpenOffers != 1 || gotA.RemainingSlots != 7 {
		t.Errorf("A = %+v, want its own 71/91 history, 5 units of limit left and one open Offer", gotA)
	}
	if gotB.LastBuyPrice == nil || *gotB.LastBuyPrice != 171 || gotB.LastSellPrice == nil || *gotB.LastSellPrice != 191 ||
		gotB.RemainingBuyLimit != 10 || *gotB.Qty != 10 || gotB.OpenOffers != 0 || gotB.RemainingSlots != 3 {
		t.Errorf("B = %+v, want its own 171/191 history, 10 units of limit left and no open Offer", gotB)
	}

	// An item neither holds is untouched by the other's history.
	for name, got := range map[string]e2eQuote{
		"A": mustQuote(t, a, proc.BaseURL, recEarth, quoteOpen),
		"B": mustQuote(t, b, proc.BaseURL, recEarth, quoteOpen),
	} {
		if got.LastBuyPrice != nil || got.LastSellPrice != nil || got.RemainingBuyLimit != 50_000 {
			t.Errorf("%s Earth rune = %+v, want no history and the full limit", name, got)
		}
	}
	// A's open Offer is on an on-demand item and still reaches its own Quote.
	if n := mustQuote(t, a, proc.BaseURL, quoteNature, liveA); n.OpenOffers != 1 || n.RemainingSlots != 7 {
		t.Errorf("A Nature rune = %+v, want its open Offer counted", n)
	}
	if n := mustQuote(t, b, proc.BaseURL, quoteNature, quoteOpen); n.OpenOffers != 0 || n.RemainingSlots != 3 {
		t.Errorf("B Nature rune = %+v, want none of A's Portfolio", n)
	}
}

func TestWebQuoteCapsHeldAndOpenItemsPerAccount(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	b := loggedInClient(t, proc, recEmailB)
	waitForQuoteSnapshot(t, a, proc.BaseURL)

	old := recScoreMs - 5*60*60*1000
	recent := recScoreMs - 60*1000
	w.SeedOffers(t, []harness.GEOffer{
		{Owner: recUserA, UUID: "a-held-earth", ItemID: recEarth, ItemName: "Earth rune", IsBuy: true,
			Price: 13, QtyFilled: 10, QtyTotal: 10, State: "BOUGHT", Slot: intPtr(1),
			PostedAtMs: &old, CompletedAtMs: &old, ImportedAtMs: old},
		{Owner: recUserB, UUID: "b-open-arrow", ItemID: recArrow, ItemName: "Rune arrow", IsBuy: true,
			Price: 100, QtyTotal: 10, State: "BUYING", Slot: intPtr(3), PostedAtMs: &recent, ImportedAtMs: recent},
		{Owner: recUserB, UUID: "b-departed-earth", ItemID: recEarth, ItemName: "Earth rune", IsBuy: true,
			Price: 13, QtyTotal: 10, State: "BUYING", Slot: intPtr(4), PostedAtMs: &old, ImportedAtMs: old},
	})
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE ge_offers SET departed=1 WHERE uuid IN ('a-held-earth','b-departed-earth')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	assertCapped := func(label string, q e2eQuote) {
		t.Helper()
		if q.Buy == nil || q.Sell == nil || q.NetUnit == nil || q.FullQty == nil || *q.FullQty <= 0 ||
			q.Qty == nil || *q.Qty != 0 || q.EProfit == nil || *q.EProfit != 0 ||
			q.Score == nil || *q.Score != 0 || !q.LiveCapped {
			t.Errorf("%s = %+v, want priced plan and full_qty with zero live capacity", label, q)
		}
	}
	assertAvailable := func(label string, q e2eQuote) {
		t.Helper()
		if q.Qty == nil || *q.Qty <= 0 || q.FullQty == nil || *q.FullQty <= 0 {
			t.Errorf("%s = %+v, want positive capacity", label, q)
		}
	}

	assertCapped("A holds Earth", mustQuote(t, a, proc.BaseURL, recEarth, quoteOpen))
	assertAvailable("B departed Earth", mustQuote(t, b, proc.BaseURL, recEarth, quoteOpen))
	assertCapped("B has open Earth", mustQuote(t, b, proc.BaseURL, recEarth, strings.NewReplacer("active_offers=[]", "active_offers="+url.QueryEscape(`[{"slot":1,"item_id":557,"is_buy":true}]`), "slots=8", "slots=2").Replace(quoteOpen)))
	assertAvailable("A has no Arrow", mustQuote(t, a, proc.BaseURL, recArrow, quoteOpen))
}

// TestWebQuoteStatuses pins 404, every 422, and the 503 for a snapshot that
// never becomes usable, which also gates an item that would be evaluated on
// demand, and for an on-demand evaluation that cannot be made.
func TestWebQuoteStatuses(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	waitForQuoteSnapshot(t, a, proc.BaseURL)

	refused := func(name, path string, wantStatus int) {
		t.Helper()
		status, raw, _ := getQuotePath(t, a, proc.BaseURL, path, "")
		if status != wantStatus {
			t.Errorf("%s: GET %s = %d, want %d: %s", name, path, status, wantStatus, raw)
		}
	}
	refused("unknown item", "/api/quote/999999?"+quoteOpen, http.StatusNotFound)
	refused("unknown item, no capacity", "/api/quote/999999?active_offers=[]&horizon=480&gold=0&slots=0", http.StatusNotFound)
	refused("unknown unsafe item", "/api/quote/9007199254740992?"+quoteOpen, http.StatusNotFound)
	for name, path := range map[string]string{
		"zero item":          "/api/quote/0?" + quoteOpen,
		"negative item":      "/api/quote/-5?" + quoteOpen,
		"text item":          "/api/quote/nature?" + quoteOpen,
		"padded item":        "/api/quote/0561?" + quoteOpen,
		"no query":           "/api/quote/561",
		"missing horizon":    "/api/quote/561?gold=1&slots=1",
		"missing gold":       "/api/quote/561?active_offers=[]&horizon=480&slots=1",
		"missing slots":      "/api/quote/561?active_offers=[]&horizon=480&gold=1",
		"repeated horizon":   "/api/quote/561?active_offers=[]&horizon=480&active_offers=[]&horizon=480&gold=1&slots=1",
		"repeated gold":      "/api/quote/561?active_offers=[]&horizon=480&gold=1&gold=1&slots=1",
		"repeated slots":     "/api/quote/561?active_offers=[]&horizon=480&gold=1&slots=1&slots=1",
		"unknown member":     "/api/quote/561?" + quoteOpen + "&user_id=" + recUserB,
		"unconfigured tier":  "/api/quote/561?active_offers=[]&horizon=60&gold=1&slots=1",
		"text horizon":       "/api/quote/561?active_offers=[]&horizon=long&gold=1&slots=1",
		"fractional gold":    "/api/quote/561?active_offers=[]&horizon=480&gold=0.5&slots=1",
		"exponent gold":      "/api/quote/561?active_offers=[]&horizon=480&gold=1e6&slots=1",
		"negative gold":      "/api/quote/561?active_offers=[]&horizon=480&gold=-1&slots=1",
		"unsafe gold":        "/api/quote/561?active_offers=[]&horizon=480&gold=9007199254740992&slots=1",
		"negative slots":     "/api/quote/561?active_offers=[]&horizon=480&gold=1&slots=-1",
		"nine slots":         "/api/quote/561?active_offers=[]&horizon=480&gold=1&slots=9",
		"fractional slots":   "/api/quote/561?active_offers=[]&horizon=480&gold=1&slots=1.5",
		"malformed escape":   "/api/quote/561?active_offers=[]&horizon=480&gold=1&slots=%zz",
		"empty slots":        "/api/quote/561?active_offers=[]&horizon=480&gold=1&slots=",
		"unknown and padded": "/api/quote/999999?active_offers=[]&horizon=480&gold=01&slots=1",
	} {
		refused(name, path, http.StatusUnprocessableEntity)
	}
	req, _ := http.NewRequest(http.MethodGet, proc.BaseURL+ownCharacterPath(t, a, "/quote/561?"+quoteOpen), strings.NewReader(`{"active_offers":[],"gold":1}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if raw := readAndClose(t, resp); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("GET with a body = %d, want 422: %s", resp.StatusCode, raw)
	}

	// An item the Snapshot does not hold, whose own history cannot be fetched
	// right now, is a 503 -- not a 404, the item exists -- while every item
	// that does not need the fetch still answers. The retries make this ~5s.
	fw.FailTimeseries(quoteNature, "5m")
	status, raw, _ := getQuoteAs(t, a, proc.BaseURL, quoteNature, quoteOpen)
	if status != http.StatusServiceUnavailable || strings.Contains(raw, "timeseries") {
		t.Errorf("unreachable on-demand evaluation = %d, want a generic 503: %s", status, raw)
	}
	mustQuote(t, a, proc.BaseURL, recWater, quoteOpen)
	fw.ResetFailTimeseries(quoteNature, "5m")
	mustQuote(t, a, proc.BaseURL, quoteNature, quoteOpen)
}

// A failed shared market pass leaves no usable Snapshot; a Quote is then 503
// whether or not it would have needed the Snapshot, and it fetches nothing of
// its own.
func TestWebQuoteIs503WithoutAUsableSnapshot(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	fw.FailTimeseries(recWater, "5m") // Water is admitted by the global prefilter.
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)

	deadline := time.Now().Add(30 * time.Second)
	for {
		status, raw, _ := getQuoteAs(t, a, proc.BaseURL, recEarth, quoteOpen)
		if status == http.StatusServiceUnavailable && strings.Contains(raw, "(scheduler_error)") {
			break
		}
		if status != http.StatusServiceUnavailable || !strings.Contains(raw, "(not_ready)") {
			t.Fatalf("Quote with an incomplete market pass = %d %s, want 503", status, raw)
		}
		if time.Now().After(deadline) {
			t.Fatalf("failed market tick did not finish: %s", raw)
		}
		time.Sleep(50 * time.Millisecond)
	}
	fetched := fw.Requests()
	for _, item := range []int64{recEarth, quoteNature, 999999} {
		status, raw, _ := getQuoteAs(t, a, proc.BaseURL, item, quoteOpen)
		if status != http.StatusServiceUnavailable || !strings.Contains(raw, "(scheduler_error)") {
			t.Errorf("item %d with no Snapshot = %d %s, want 503 naming scheduler_error", item, status, raw)
		}
	}
	if got := fw.Requests(); got != fetched {
		t.Errorf("market API requests = %d after %d; a Quote with no usable Snapshot must fetch nothing", got, fetched)
	}
}

// A published Snapshot expires before the next real scheduler tick when the
// harness advances the process clock. Both lookup paths must stop at the same
// freshness gate; an on-demand item must not fetch fresh data around it.
func TestWebQuoteIs503AfterSnapshotBecomesStale(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	clock := harness.NewMutableClock(t, w, marketFixtureNow)
	proc := w.StartWeb(t, map[string]string{
		"FLIP_API_BASE": fw.BaseURL(),
		"FLIP_NOW":      clock.EnvValue(),
	})
	a := loginFollowing(t, proc, recEmailA)
	waitForQuoteSnapshot(t, a, proc.BaseURL)
	if q := mustQuote(t, a, proc.BaseURL, recWater, quoteOpen); q.ScoreGeneratedAtMs != recScoreMs {
		t.Fatalf("Snapshot score time = %d, want %d", q.ScoreGeneratedAtMs, recScoreMs)
	}
	clock.Set(t, marketFixtureNow+601) // two 300-second intervals, plus one second.
	fetched := fw.Requests()
	for _, item := range []int64{recWater, quoteNature} {
		status, raw, _ := getQuoteAs(t, a, proc.BaseURL, item, quoteOpen)
		if status != http.StatusServiceUnavailable || !strings.Contains(raw, "(stale)") {
			t.Errorf("stale Quote for item %d = %d %s, want 503 naming stale", item, status, raw)
		}
	}
	if got := fw.Requests(); got != fetched {
		t.Errorf("stale Quotes fetched market data: requests %d before, %d after", fetched, got)
	}
}

// TestWebQuoteAuthorization pins who may call the route: a verified Browser
// or a Plugin holding recommendations:read, and nobody else.
func TestWebQuoteAuthorization(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	waitForQuoteSnapshot(t, a, proc.BaseURL)
	path := e2eAdviceQuery(ownCharacterPath(t, a, "/quote/555?"+quoteOpen))
	refused := func(name string, status int, raw string, wantStatus int, wantCode string) {
		t.Helper()
		if status != wantStatus || (wantCode != "" && !strings.Contains(raw, `"code":"`+wantCode+`"`)) {
			t.Errorf("%s = %d %s, want %d %s", name, status, raw, wantStatus, wantCode)
		}
	}

	status, raw, _ := getQuotePath(t, independentWebClient(t), proc.BaseURL, path, "")
	refused("anonymous", status, raw, http.StatusUnauthorized, "authentication_required")
	pending := loggedInClient(t, proc, recEmailP)
	status, raw, _ = getQuotePath(t, pending, proc.BaseURL, path, "")
	refused("unverified", status, raw, http.StatusForbidden, "email_verification_required")
	// Invalid input from an anonymous caller is still only a 401.
	status, raw, _ = getQuotePath(t, independentWebClient(t), proc.BaseURL, "/api/quote/0", "")
	refused("anonymous with invalid input", status, raw, http.StatusUnauthorized, "authentication_required")
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req, _ := http.NewRequest(method, proc.BaseURL+path, nil)
		resp, err := a.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readAndClose(t, resp)
		if resp.StatusCode == http.StatusOK {
			t.Errorf("%s %s = 200: %s, want the route to be GET only", method, path, body)
		}
	}

	browserStatus, browserRaw, browserHeader := getQuotePath(t, a, proc.BaseURL, path, "")
	browser := decodeQuote(t, browserStatus, browserRaw, browserHeader)
	read := issuePluginBearerFrom(t, proc, a, pluginBearerRequest{email: recEmailA, scope: "recommendations:read"})
	pluginStatus, pluginRaw, pluginHeader := getQuotePath(t, nil, proc.BaseURL, path, read)
	plugin := decodeQuote(t, pluginStatus, pluginRaw, pluginHeader)
	if plugin.UserID != recUserA || !bytes.Equal([]byte(pluginRaw), []byte(browserRaw)) {
		t.Errorf("Plugin Quote = %s, want the Browser's %s", pluginRaw, browserRaw)
	}
	if browser.UserID != recUserA {
		t.Errorf("Browser Quote user_id = %s", browser.UserID)
	}

	other := issuePluginBearerFrom(t, proc, a, pluginBearerRequest{email: recEmailA, scope: "trades:read offers:write decisions:write"})
	status, raw, _ = getQuotePath(t, nil, proc.BaseURL, path, other)
	refused("Plugin without recommendations:read", status, raw, http.StatusForbidden, "insufficient_scope")
	status, raw, _ = getQuotePath(t, nil, proc.BaseURL, path, "not-a-token")
	refused("malformed bearer", status, raw, http.StatusUnauthorized, "authentication_required")

	req, _ := http.NewRequest(http.MethodGet, proc.BaseURL+path, nil)
	req.Header.Set("Authorization", "Bearer "+read)
	resp, err := a.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	refused("cookie and bearer", resp.StatusCode, readAndClose(t, resp), http.StatusBadRequest, "ambiguous_credentials")

	// The owner is the credential's: a header naming another Account selects nothing.
	req, _ = http.NewRequest(http.MethodGet, proc.BaseURL+path, nil)
	req.Header.Set("X-User-Id", recUserB)
	resp, err = a.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeQuote(t, resp.StatusCode, readAndClose(t, resp), resp.Header); got.UserID != recUserA {
		t.Errorf("X-User-Id selected %s", got.UserID)
	}

	// A revoked Plugin session is refused on the next request.
	_, sessions, _ := e2eListSessions(t, a, proc.BaseURL)
	for _, s := range sessions.Sessions {
		if s.Kind == "plugin" {
			r := e2eDeleteSession(t, a, proc.BaseURL, s.ID)
			readAndClose(t, r)
		}
	}
	status, raw, _ = getQuotePath(t, nil, proc.BaseURL, path, read)
	refused("revoked Plugin session", status, raw, http.StatusUnauthorized, "authentication_required")
}
