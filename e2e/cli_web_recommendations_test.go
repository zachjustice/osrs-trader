package e2e

// Issue #158: POST /api/recommendations, driven against the compiled
// `flip web` binary over real HTTPS. The production scheduler's first tick
// fetches the frozen testdata/wiki market once and publishes a shared Market
// Snapshot per tier; every Account's Recommendations are then derived from
// that one tick by its own Personal preferences and live inputs, saved, and
// only then sent.
//
// Two snapshot-unavailable reasons are not reachable from outside the
// process: a partial tick (the production scorer either scores every tier or
// fails the tick) and a stale snapshot (FLIP_NOW freezes the clock the score
// time and the freshness check share). internal/tradelog/web's
// recommendations_api_test.go drives both through the same handler with a
// controlled clock, including the exact two-interval boundary.

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

// The frozen 480-minute, 1,000,000-gold shortlist rows the pre-split pipeline
// produced for the testdata/wiki market. The shared snapshot plus the personal
// overlay must change no number.
const (
	frozenWater  = `{"item_id":555,"name":"Water rune","buy":5,"sell":6,"qty":49355,"net_unit":1,"e_profit":33334.0904053988,"score":16948.53307723388,"insta_buy":6,"insta_sell":6,"last_buy_price":null,"last_sell_price":null,"full_qty":49355,"remaining_buy_limit":50000}`
	frozenEarth  = `{"item_id":557,"name":"Earth rune","buy":5,"sell":6,"qty":49355,"net_unit":1,"e_profit":33334.0904053988,"score":14408.38769160311,"insta_buy":6,"insta_sell":5,"last_buy_price":null,"last_sell_price":null,"full_qty":49355,"remaining_buy_limit":50000}`
	frozenArrow  = `{"item_id":892,"name":"Rune arrow","buy":42,"sell":45,"qty":11000,"net_unit":3,"e_profit":21271.746100053795,"score":11210.785106785108,"insta_buy":41,"insta_sell":42,"last_buy_price":null,"last_sell_price":null,"full_qty":11000,"remaining_buy_limit":11000}`
	frozenScales = `{"item_id":12934,"name":"Zulrah's scales","buy":160,"sell":165,"qty":277,"net_unit":2,"e_profit":230.38062444597674,"score":96.49465166407124,"insta_buy":160,"insta_sell":160,"last_buy_price":null,"last_sell_price":null,"full_qty":30000,"remaining_buy_limit":30000}`
)

func assertFrozenShortlist(t *testing.T, got, want string) {
	t.Helper()
	var gotDoc, wantDoc map[string]any
	if err := json.Unmarshal([]byte(got), &gotDoc); err != nil {
		t.Fatalf("parse actual shortlist: %v\n%s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &wantDoc); err != nil {
		t.Fatalf("parse frozen shortlist: %v\n%s", err, want)
	}
	gotItems, gotOK := gotDoc["items"].([]any)
	wantItems, wantOK := wantDoc["items"].([]any)
	if !gotOK || !wantOK || len(gotItems) != len(wantItems) {
		t.Fatalf("shortlist items differ:\n got  %s\n want %s", got, want)
	}
	for i := range wantItems {
		gotItem, gotOK := gotItems[i].(map[string]any)
		wantItem, wantOK := wantItems[i].(map[string]any)
		if !gotOK || !wantOK {
			t.Fatalf("shortlist item %d has wrong shape:\n got  %s\n want %s", i, got, want)
		}
		for _, field := range []string{"e_profit", "score"} {
			gotFloat, gotOK := gotItem[field].(float64)
			wantFloat, wantOK := wantItem[field].(float64)
			if !gotOK || !wantOK {
				t.Fatalf("shortlist item %d %s is missing or nonnumeric:\n got  %s\n want %s", i, field, got, want)
			}
			harness.ApproxEqual(t, gotFloat, wantFloat, 1e-8, "shortlist item", strconv.Itoa(i), field)
			delete(gotItem, field)
			delete(wantItem, field)
		}
	}
	if !reflect.DeepEqual(gotDoc, wantDoc) {
		t.Errorf("shortlist fields differ:\n got  %s\n want %s", got, want)
	}
}

const (
	recUserA     = "f0000000-0000-4000-8000-0000000158a1"
	recUserB     = "f0000000-0000-4000-8000-0000000158b2"
	recUserP     = "f0000000-0000-4000-8000-0000000158c3"
	recUserD     = "f0000000-0000-4000-8000-0000000158d4"
	recUserM     = "f0000000-0000-4000-8000-0000000158e5"
	recUserAdmin = "f0000000-0000-4000-8000-0000000158f6"
	recEmailA    = "rec-a@example.com"
	recEmailB    = "rec-b@example.com"
	recEmailP    = "rec-pending@example.com"
	recEmailD    = "rec-deactivated@example.com"
	recEmailM    = "rec-missing-tier@example.com"
	recEmailAdm  = "rec-admin@example.com"

	recWater  = 555   // free
	recEarth  = 557   // free
	recArrow  = 892   // members
	recScales = 12934 // members

	// recScoreMs is the frozen fixture time every tick scores at.
	recScoreMs = int64(marketFixtureNow * 1000)
)

// e2eRecommendation mirrors the documented 200 body; decoding refuses any
// other member.
type e2eRecommendation struct {
	AccessDecision     map[string]any          `json:"access_decision"`
	BillingNotice      any                     `json:"billing_notice"`
	Allowance          any                     `json:"allowance"`
	CharacterID        string                  `json:"character_id"`
	UserID             string                  `json:"user_id"`
	RecommendationID   int64                   `json:"recommendation_id"`
	ScoreGeneratedAtMs int64                   `json:"score_generated_at_ms"`
	RequestedAtMs      int64                   `json:"requested_at_ms"`
	HorizonMinutes     int                     `json:"horizon_minutes"`
	PreferencesVersion int64                   `json:"preferences_version"`
	Items              []e2eRecommendationItem `json:"items"`
	SellGuidance       []e2eSellGuidance       `json:"sell_guidance"`
	RemainingGold      int64                   `json:"remaining_gold"`
	RemainingSlots     int                     `json:"remaining_slots"`
	OpenOffers         int                     `json:"open_offers"`
}

// e2eSellGuidance is one free_exhausted sell-guidance entry; it has no buy
// member to decode.
type e2eSellGuidance struct {
	ItemID          int64  `json:"item_id"`
	Name            string `json:"name"`
	Units           int64  `json:"units"`
	ActiveBuyOffers int    `json:"active_buy_offers"`
	Sell            *int64 `json:"sell"`
}

type e2eRecommendationItem struct {
	ItemID            int64   `json:"item_id"`
	Name              string  `json:"name"`
	Buy               int64   `json:"buy"`
	Sell              int64   `json:"sell"`
	Qty               int64   `json:"qty"`
	NetUnit           float64 `json:"net_unit"`
	EProfit           float64 `json:"e_profit"`
	Score             float64 `json:"score"`
	InstaBuy          *int64  `json:"insta_buy"`
	InstaSell         *int64  `json:"insta_sell"`
	LastBuyPrice      *int64  `json:"last_buy_price"`
	LastSellPrice     *int64  `json:"last_sell_price"`
	FullQty           int64   `json:"full_qty"`
	RemainingBuyLimit int64   `json:"remaining_buy_limit"`
}

func (r e2eRecommendation) ids() []int64 {
	out := make([]int64, len(r.Items))
	for i, it := range r.Items {
		out[i] = it.ItemID
	}
	return out
}

func (r e2eRecommendation) spend() int64 {
	var total int64
	for _, it := range r.Items {
		total += it.Buy * it.Qty
	}
	return total
}

// withoutIdentity is r minus what differs between two answers to the same
// inputs: its own database identity.
func (r e2eRecommendation) withoutIdentity() e2eRecommendation {
	r.RecommendationID = 0
	return r
}

// seedRecommendationsWorkdir serves tiers 240 and 480 and seeds Accounts
// whose Personal preferences disagree on every check. A takes members
// items, blacklists nothing, has no floors and defaults to 480 minutes; B
// excludes members items, blacklists Earth rune, holds a 0.05 margin floor
// and a 30,000 profit floor, and defaults to 240 minutes. M's saved default
// is a tier the configuration no longer offers.
func seedRecommendationsWorkdir(t *testing.T) *harness.Workdir {
	t.Helper()
	w := harness.NewWorkdir(t)
	def := 480
	w.WriteConfig(t, harness.Config{TradeHorizonMinutes: []int{240, 480}, DefaultTradeHorizonMinutes: &def})
	for _, u := range []struct{ id, email, status string }{
		{recUserA, recEmailA, "active"}, {recUserB, recEmailB, "active"}, {recUserD, recEmailD, "active"},
		{recUserM, recEmailM, "active"}, {recUserAdmin, recEmailAdm, "active"}, {recUserP, recEmailP, "pending"},
	} {
		seedLoginFixture(t, w, u.id, u.email, u.status, u.status == "active")
		w.SeedCharacter(t, u.id)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`UPDATE users SET role = 'admin' WHERE user_id = ?`, recUserAdmin); err != nil {
		t.Fatal(err)
	}
	db.Close()
	pref := func(id string, version int64, horizon int, members bool, blacklist string, profit int64, margin float64) harness.Preferences {
		return harness.Preferences{
			UserID: id, Version: version, DefaultHorizonMinutes: horizon, Members: members,
			BlacklistIDsJSON: blacklist, MinProfitPerSlot: profit, MinNetMargin: margin,
			DisplayJSON: `{"theme":"system","timezone":"UTC"}`, NotificationsJSON: `{"fills":true,"sound":false}`,
			UpdatedAtMs: 1_700_000_000_000,
		}
	}
	w.SeedPreferences(t, []harness.Preferences{
		pref(recUserA, 3, 480, true, `[]`, 0, 0),
		pref(recUserB, 7, 240, false, fmt.Sprintf(`[%d]`, recEarth), 30_000, 0.05),
		pref(recUserD, 1, 480, true, `[]`, 0, 0),
		pref(recUserM, 1, 60, true, `[]`, 0, 0),
		pref(recUserAdmin, 1, 480, true, `[]`, 0, 0),
		pref(recUserP, 1, 480, true, `[]`, 0, 0),
	})
	return w
}

// startRecommendationsWeb starts the production server against apiBase at
// the fixture's frozen time.
func startRecommendationsWeb(t *testing.T, w *harness.Workdir, apiBase string) *harness.WebProcess {
	t.Helper()
	return w.StartWeb(t, map[string]string{
		"FLIP_API_BASE": apiBase,
		"FLIP_NOW":      strconv.FormatFloat(marketFixtureNow, 'f', -1, 64),
	})
}

// recommendationsCall is one POST of Recommendations: a Browser call when
// bearer is "", otherwise a cookie-free Plugin call. path "" is the
// recommendations route of the caller's own Character. csrf "" fetches a
// fresh token, "-" sends none; key "" sends no Idempotency-Key.
type recommendationsCall struct {
	client             *http.Client
	baseURL, path      string
	body, csrf, bearer string
	key                string
}

func (c recommendationsCall) send(t *testing.T) (int, string, http.Header) {
	t.Helper()
	path := c.path
	if path == "" && c.bearer != "" {
		path = ownCharacterPath(t, c.bearer, "/recommendations")
	} else if path == "" {
		path = ownCharacterPath(t, c.client, "/recommendations")
	}
	if c.bearer != "" {
		path = scopedPortfolioPath(t, c.bearer, http.MethodPost, path)
	} else {
		path = scopedPortfolioPath(t, c.client, http.MethodPost, path)
	}
	body := e2eAdviceBody(path, c.body)
	req, err := http.NewRequest(http.MethodPost, c.baseURL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Idempotency-Key", c.key)
	}
	client := c.client
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
		client = independentWebClient(t)
	} else {
		req.Header.Set("Referer", c.baseURL+"/")
		switch c.csrf {
		case "-":
		case "":
			req.Header.Set("X-CSRF-Token", e2eCSRFToken(t, c.client, c.baseURL))
		default:
			req.Header.Set("X-CSRF-Token", c.csrf)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	raw := readAndClose(t, resp)
	return resp.StatusCode, raw, resp.Header
}

func e2eAdviceBody(path, body string) string {
	if !strings.Contains(body, `"active_offers"`) || strings.Contains(body, `"membership"`) || !strings.HasSuffix(strings.TrimSpace(body), "}") {
		return body
	}
	membership := "member"
	if strings.Contains(path, harness.CharacterOf(recUserB)) {
		membership = "f2p"
		body = strings.Replace(body, `"slots":8`, `"slots":3`, 1)
	}
	i := strings.LastIndex(body, "}")
	return body[:i] + `,"membership":"` + membership + `","f2p_world":false` + body[i:]
}

// sendHonoringRetryAfter sends c, and while the Account's allowance is
// spent waits out Retry-After and resends it under the same key -- a 429
// saved nothing, so the key is still unused. It is what a well-behaved
// client does, and lets tests that make many requests stay within the
// route's 60/min, burst 24.
func (c recommendationsCall) sendHonoringRetryAfter(t *testing.T) (int, string) {
	t.Helper()
	for attempt := 0; ; attempt++ {
		status, raw, header := c.send(t)
		if status != http.StatusTooManyRequests {
			return status, raw
		}
		seconds, err := strconv.Atoi(header.Get("Retry-After"))
		if err != nil || seconds < 1 || attempt > 30 {
			t.Fatalf("429 with Retry-After %q after %d attempts: %s", header.Get("Retry-After"), attempt, raw)
		}
		time.Sleep(time.Duration(seconds) * time.Second)
	}
}

// postRecommendationsAs sends a Browser POST under a fresh Idempotency-Key
// with a fresh CSRF token (csrf "" fetches one, "-" sends none).
func postRecommendationsAs(t *testing.T, client *http.Client, baseURL, path, body, csrf string) (int, string) {
	t.Helper()
	status, raw, _ := recommendationsCall{client: client, baseURL: baseURL, path: path, body: body, csrf: csrf, key: newIdempotencyKey(t)}.send(t)
	return status, raw
}

func postRecommendations(t *testing.T, client *http.Client, baseURL, body string) (int, string) {
	t.Helper()
	return postRecommendationsAs(t, client, baseURL, ownCharacterPath(t, client, "/recommendations"), body, "")
}

// postRecommendationsAsPlugin sends a cookie-free bearer POST under a fresh
// Idempotency-Key, exactly the Plugin's own request shape: no CSRF token.
func postRecommendationsAsPlugin(t *testing.T, baseURL, token, body string) (int, string) {
	t.Helper()
	status, raw, _ := recommendationsCall{baseURL: baseURL, body: body, bearer: token, key: newIdempotencyKey(t)}.send(t)
	return status, raw
}

// newIdempotencyKey is a fresh random UUID: a new logical request.
func newIdempotencyKey(t *testing.T) string {
	t.Helper()
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func decodeRecommendation(t *testing.T, status int, raw string) e2eRecommendation {
	t.Helper()
	if status != http.StatusOK {
		t.Fatalf("POST /api/recommendations = %d: %s", status, raw)
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var got e2eRecommendation
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("decode recommendation: %v: %s", err, raw)
	}
	return got
}

// mustRecommend makes one new request as a Browser, waiting out the
// Account's allowance when it is spent.
func mustRecommend(t *testing.T, client *http.Client, baseURL, body string) e2eRecommendation {
	t.Helper()
	status, raw := recommendationsCall{client: client, baseURL: baseURL, body: body, key: newIdempotencyKey(t)}.sendHonoringRetryAfter(t)
	return decodeRecommendation(t, status, raw)
}

// waitForSnapshot polls as client until the scheduler's first tick has
// published, and returns that first successful answer to body.
func waitForSnapshot(t *testing.T, client *http.Client, baseURL, body string) e2eRecommendation {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		// An unusable snapshot is not charged against the allowance, so
		// polling for one spends nothing.
		status, raw := recommendationsCall{client: client, baseURL: baseURL, body: body, key: newIdempotencyKey(t)}.sendHonoringRetryAfter(t)
		if status != http.StatusServiceUnavailable {
			return decodeRecommendation(t, status, raw)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no Market Snapshot was published: %s", raw)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func countRecommendationRows(t *testing.T, w *harness.Workdir) (recommendations, suggestions int) {
	t.Helper()
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if err := db.QueryRow(`SELECT count(*) FROM recommendations`).Scan(&recommendations); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM suggestions`).Scan(&suggestions); err != nil {
		t.Fatal(err)
	}
	return recommendations, suggestions
}

func loginFollowing(t *testing.T, proc *harness.WebProcess, email string) *http.Client {
	t.Helper()
	browser := followingWebClient(t)
	resp := e2eLoginClient(t, browser, proc.BaseURL, email, loginFixturePassword)
	if body := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
		t.Fatalf("login %s = %d: %s", email, resp.StatusCode, body)
	}
	return browser
}

// A failed per-item history request must fail the whole shared market pass;
// otherwise the API could save Recommendations from a partial Snapshot.
func TestWebRecommendationsRejectIncompleteMarketPass(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	fw.FailTimeseries(recWater, "5m") // Water is admitted by the global prefilter.
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	const body = `{"active_offers":[],"gold":1000000000,"slots":8}`
	deadline := time.Now().Add(20 * time.Second)
	for {
		status, raw := postRecommendations(t, a, proc.BaseURL, body)
		if status == http.StatusServiceUnavailable && strings.Contains(raw, "(scheduler_error)") {
			break
		}
		if status != http.StatusServiceUnavailable || !strings.Contains(raw, "(not_ready)") {
			t.Fatalf("incomplete market pass answered %d %s, want 503 after failed tick", status, raw)
		}
		if time.Now().After(deadline) {
			t.Fatalf("failed market tick did not finish: %s", raw)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if recs, suggestions := countRecommendationRows(t, w); recs != 0 || suggestions != 0 {
		t.Fatalf("incomplete market pass saved %d Recommendations and %d Suggestions", recs, suggestions)
	}
}

// TestWebRecommendationsTwoAccountsSeeOnlyTheirOwnInputsAfterOneSharedTick
// is the multi-Account proof: after one shared tick, A and B -- with
// conflicting gold, Slots, membership, blacklist, floors and Horizons --
// each get exactly the answer their own inputs produce, unchanged by the
// other's order or concurrency, and neither the requests nor a preference
// write cause any market fetch.
func TestWebRecommendationsTwoAccountsSeeOnlyTheirOwnInputsAfterOneSharedTick(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	b := loggedInClient(t, proc, recEmailB)
	const bodyA = `{"active_offers":[],"gold":1000000000,"slots":8}`
	const bodyB = `{"active_offers":[],"gold":100000,"slots":1}`

	gotA := waitForSnapshot(t, a, proc.BaseURL, bodyA)
	fetched := fw.Requests()
	gotB := mustRecommend(t, b, proc.BaseURL, bodyB)

	if gotA.UserID != recUserA || gotA.HorizonMinutes != 480 || gotA.PreferencesVersion != 3 ||
		gotA.RemainingGold != 1_000_000_000 || gotA.RemainingSlots != 8 {
		t.Errorf("A context = %+v", gotA.withoutIdentity())
	}
	if want := []int64{recWater, recEarth, recArrow, recScales}; !slices.Equal(gotA.ids(), want) {
		t.Errorf("A items = %v, want %v: A takes members items and blacklists nothing", gotA.ids(), want)
	}
	if gotB.UserID != recUserB || gotB.HorizonMinutes != 240 || gotB.PreferencesVersion != 7 ||
		gotB.RemainingGold != 100_000 || gotB.RemainingSlots != 1 {
		t.Errorf("B context = %+v", gotB.withoutIdentity())
	}
	// B: no members items, Earth blacklisted, and only Water clears its
	// 30,000 profit floor at 240 minutes; one Slot, and 100,000 gold buys
	// 20,000 runes at 5 gp.
	if len(gotB.Items) != 1 || gotB.Items[0].ItemID != recWater || gotB.Items[0].Qty != 20_000 || gotB.spend() > 100_000 {
		t.Errorf("B items = %+v, want only Water, capped to its own gold", gotB.Items)
	}
	if gotB.Items[0].Score == gotA.Items[0].Score {
		t.Error("B's Water scored like A's: the 240- and 480-minute snapshots are not distinct")
	}

	// Order: B first, then A, gives the same answers.
	if again := mustRecommend(t, b, proc.BaseURL, bodyB); !reflect.DeepEqual(again.withoutIdentity(), gotB.withoutIdentity()) {
		t.Errorf("B again = %+v, want %+v", again.withoutIdentity(), gotB.withoutIdentity())
	}
	if again := mustRecommend(t, a, proc.BaseURL, bodyA); !reflect.DeepEqual(again.withoutIdentity(), gotA.withoutIdentity()) {
		t.Errorf("A after B = %+v, want %+v", again.withoutIdentity(), gotA.withoutIdentity())
	}

	// Concurrency: A's Browser and B's Plugin interleaved, six new requests
	// each, within both Accounts' burst of ten.
	token := issuePluginBearerFrom(t, proc, a, pluginBearerRequest{email: recEmailA, scope: "recommendations:read"})
	bToken := issuePluginBearer(t, proc, recEmailB, "recommendations:read")
	var wg sync.WaitGroup
	got := make([]e2eRecommendation, 12)
	statuses := make([]int, 12)
	raws := make([]string, 12)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				statuses[i], raws[i] = postRecommendationsAsPlugin(t, proc.BaseURL, token, bodyA)
			} else {
				statuses[i], raws[i] = postRecommendationsAsPlugin(t, proc.BaseURL, bToken, bodyB)
			}
		}(i)
	}
	wg.Wait()
	ids := map[int64]bool{}
	for i := range got {
		got[i] = decodeRecommendation(t, statuses[i], raws[i])
		want := gotA
		if i%2 == 1 {
			want = gotB
		}
		if !reflect.DeepEqual(got[i].withoutIdentity(), want.withoutIdentity()) {
			t.Errorf("concurrent request %d = %+v, want %+v", i, got[i].withoutIdentity(), want.withoutIdentity())
		}
		if ids[got[i].RecommendationID] {
			t.Errorf("concurrent requests share Recommendation id %d", got[i].RecommendationID)
		}
		ids[got[i].RecommendationID] = true
	}

	// The 480-minute answer at 1,000,000 gold is the shortlist the
	// pre-split pipeline froze for the same market: the shared snapshot plus
	// the personal overlay changes no number.
	parity := mustRecommend(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000,"slots":8}`)
	items, err := json.Marshal(parity.Items)
	if err != nil {
		t.Fatal(err)
	}
	assertFrozenShortlist(t, `{"items":`+string(items)+`}`,
		`{"items":[`+strings.Join([]string{frozenWater, frozenEarth, frozenArrow, frozenScales}, ",")+`]}`)

	// A preference change reaches A's next answer, and B's not at all.
	put := `{"default_horizon_minutes":240,"blacklist_ids":[],"min_profit_per_slot":0,"min_net_margin":0,` +
		`"display":{"theme":"system","timezone":"UTC"},"notifications":{"fills":true,"sound":false},"version":3}`
	if resp, raw := putPreferences(t, a, proc.BaseURL, put, "", "application/json"); resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/preferences = %d: %s", resp.StatusCode, raw)
	}
	changed := mustRecommend(t, a, proc.BaseURL, bodyA)
	if changed.PreferencesVersion != 4 || changed.HorizonMinutes != 240 || !slices.Equal(changed.ids(), []int64{recWater, recArrow, recScales, recEarth}) {
		t.Errorf("A after its PUT = version %d horizon %d items %v, want version 4, 240 minutes with its live membership intact",
			changed.PreferencesVersion, changed.HorizonMinutes, changed.ids())
	}
	if again := mustRecommend(t, b, proc.BaseURL, bodyB); !reflect.DeepEqual(again.withoutIdentity(), gotB.withoutIdentity()) {
		t.Errorf("B after A's PUT = %+v, want %+v", again.withoutIdentity(), gotB.withoutIdentity())
	}

	if got := fw.Requests(); got != fetched {
		t.Errorf("market API requests = %d after the tick's %d; Recommendations and a preference write must fetch nothing", got, fetched)
	}
}

// TestWebRecommendationsContract pins who may call the route, the strict
// body, the exact response shape, and its parity with the published Swagger
// document.
func TestWebRecommendationsContract(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	const body = `{"active_offers":[],"gold":5000000,"slots":3,"horizon_minutes":480}`
	waitForSnapshot(t, a, proc.BaseURL, body)
	baseRecs, _ := countRecommendationRows(t, w)
	answered := 0
	refused := func(name string, status int, raw string, wantStatus int, wantCode string) {
		t.Helper()
		if status != wantStatus || (wantCode != "" && !strings.Contains(raw, `"code":"`+wantCode+`"`)) {
			t.Errorf("%s = %d %s, want %d %s", name, status, raw, wantStatus, wantCode)
		}
	}

	// POST only: every other method is an unregistered route.
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req, _ := http.NewRequest(method, proc.BaseURL+"/api/recommendations", nil)
		resp, err := a.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw := readAndClose(t, resp)
		refused(method, resp.StatusCode, raw, http.StatusUnauthorized, "authentication_required")
	}

	status, raw := postRecommendationsAs(t, independentWebClient(t), proc.BaseURL, "/api/recommendations", body, "-")
	refused("anonymous", status, raw, http.StatusUnauthorized, "authentication_required")
	status, raw = postRecommendationsAs(t, a, proc.BaseURL, "/api/recommendations", body, "-")
	refused("Browser without CSRF", status, raw, http.StatusForbidden, "csrf_invalid")
	status, raw = postRecommendationsAs(t, a, proc.BaseURL, "/api/recommendations", body, "not-a-token")
	refused("Browser with a forged CSRF token", status, raw, http.StatusForbidden, "csrf_invalid")

	pending := loggedInClient(t, proc, recEmailP)
	status, raw = postRecommendations(t, pending, proc.BaseURL, body)
	refused("unverified", status, raw, http.StatusForbidden, "email_verification_required")

	deactivated := loggedInClient(t, proc, recEmailD)
	mustRecommend(t, deactivated, proc.BaseURL, body)
	answered++
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	if _, err := db.Exec(`UPDATE users SET status = 'deactivated' WHERE user_id = ?`, recUserD); err != nil {
		t.Fatal(err)
	}
	status, raw = postRecommendations(t, deactivated, proc.BaseURL, body)
	refused("deactivated", status, raw, http.StatusUnauthorized, "")

	// Plugin: recommendations:read suffices and needs no CSRF; any other scope
	// is 403; a revoked session is 401; a cookie with it is 400.
	read := issuePluginBearerFrom(t, proc, a, pluginBearerRequest{email: recEmailA, scope: "recommendations:read"})
	status, raw = postRecommendationsAsPlugin(t, proc.BaseURL, read, body)
	plugin := decodeRecommendation(t, status, raw)
	answered++
	if plugin.UserID != recUserA {
		t.Errorf("Plugin answer user_id = %s, want its own Account", plugin.UserID)
	}
	other := issuePluginBearerFrom(t, proc, a, pluginBearerRequest{email: recEmailA, scope: "trades:read offers:write decisions:write"})
	status, raw = postRecommendationsAsPlugin(t, proc.BaseURL, other, body)
	refused("Plugin without recommendations:read", status, raw, http.StatusForbidden, "insufficient_scope")
	req, _ := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/recommendations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+read)
	resp, err := a.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw = readAndClose(t, resp)
	refused("cookie and bearer", resp.StatusCode, raw, http.StatusBadRequest, "ambiguous_credentials")
	_, sessions, _ := e2eListSessions(t, a, proc.BaseURL)
	for _, s := range sessions.Sessions {
		if s.Kind == "plugin" {
			if r := e2eDeleteSession(t, a, proc.BaseURL, s.ID); r.StatusCode != http.StatusNoContent {
				t.Fatalf("revoke Plugin session = %d", r.StatusCode)
			} else {
				readAndClose(t, r)
			}
		}
	}
	status, raw = postRecommendationsAsPlugin(t, proc.BaseURL, read, body)
	refused("revoked Plugin session", status, raw, http.StatusUnauthorized, "authentication_required")

	// Every malformed body, and every attempt to name an owner, is a 422.
	long := make([]string, 1001)
	for i := range long {
		long[i] = strconv.Itoa(i + 1)
	}
	for name, bad := range map[string]string{
		"empty body":               ``,
		"array body":               `[]`,
		"missing gold":             `{"active_offers":[],"slots":1}`,
		"missing slots":            `{"active_offers":[],"gold":1}`,
		"unknown member":           `{"active_offers":[],"gold":1,"slots":1,"note":"x"}`,
		"user_id":                  `{"active_offers":[],"gold":1,"slots":1,"user_id":"` + recUserB + `"}`,
		"device_id":                `{"active_offers":[],"gold":1,"slots":1,"device_id":"x"}`,
		"recommendation_id":        `{"active_offers":[],"gold":1,"slots":1,"recommendation_id":1}`,
		"duplicate gold":           `{"active_offers":[],"gold":1,"gold":1,"slots":1}`,
		"null gold":                `{"active_offers":[],"gold":null,"slots":1}`,
		"string gold":              `{"active_offers":[],"gold":"1","slots":1}`,
		"fractional gold":          `{"active_offers":[],"gold":0.5,"slots":1}`,
		"exponent gold":            `{"active_offers":[],"gold":1e6,"slots":1}`,
		"negative gold":            `{"active_offers":[],"gold":-1,"slots":1}`,
		"unsafe gold":              `{"active_offers":[],"gold":9007199254740992,"slots":1}`,
		"negative slots":           `{"active_offers":[],"gold":1,"slots":-1}`,
		"nine slots":               `{"active_offers":[],"gold":1,"slots":9}`,
		"fractional slots":         `{"active_offers":[],"gold":1,"slots":1.5}`,
		"skip object":              `{"active_offers":[],"gold":1,"slots":1,"skip":{}}`,
		"null skip":                `{"active_offers":[],"gold":1,"slots":1,"skip":null}`,
		"repeated skip id":         `{"active_offers":[],"gold":1,"slots":1,"skip":[555,555]}`,
		"zero holding id":          `{"active_offers":[],"gold":1,"slots":1,"holding":[0]}`,
		"unsafe holding id":        `{"active_offers":[],"gold":1,"slots":1,"holding":[9007199254740992]}`,
		"1001 skip ids":            `{"active_offers":[],"gold":1,"slots":1,"skip":[` + strings.Join(long, ",") + `]}`,
		"1001 holding ids":         `{"active_offers":[],"gold":1,"slots":1,"holding":[` + strings.Join(long, ",") + `]}`,
		"unconfigured horizon":     `{"active_offers":[],"gold":1,"slots":1,"horizon_minutes":60}`,
		"string horizon":           `{"active_offers":[],"gold":1,"slots":1,"horizon_minutes":"480"}`,
		"trailing JSON":            `{"active_offers":[],"gold":1,"slots":1}{"active_offers":[],"gold":2,"slots":2}`,
		"truncated":                `{"active_offers":[],"gold":1,`,
		"repeated horizon_minutes": `{"active_offers":[],"gold":1,"slots":1,"horizon_minutes":480,"horizon_minutes":240}`,
	} {
		status, raw := postRecommendations(t, a, proc.BaseURL, bad)
		refused(name, status, raw, http.StatusUnprocessableEntity, "")
	}
	status, raw = postRecommendationsAs(t, a, proc.BaseURL, "/api/recommendations?user_id="+recUserB, body, "")
	refused("owner in the query", status, raw, http.StatusUnprocessableEntity, "")

	// A header naming another Account selects nothing.
	path := ownCharacterPath(t, a, "/recommendations")
	req, _ = http.NewRequest(http.MethodPost, proc.BaseURL+path, strings.NewReader(e2eAdviceBody(path, body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", newIdempotencyKey(t))
	req.Header.Set("Referer", proc.BaseURL+"/")
	req.Header.Set("X-CSRF-Token", e2eCSRFToken(t, a, proc.BaseURL))
	req.Header.Set("X-User-Id", recUserB)
	resp, err = a.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw = readAndClose(t, resp)
	if got := decodeRecommendation(t, resp.StatusCode, raw); got.UserID != recUserA {
		t.Errorf("X-User-Id selected %s", got.UserID)
	}
	answered++
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v, want no-store JSON", resp.Header)
	}
	assertRecommendationShape(t, raw)

	if recs, _ := countRecommendationRows(t, w); recs != baseRecs+answered {
		t.Errorf("Recommendations saved = %d, want exactly the %d answered", recs-baseRecs, answered)
	}

	// Swagger parity: the administrator's document describes exactly the
	// served shape, field for field, type for type, with the same nulls.
	admin := loggedInClient(t, proc, recEmailAdm)
	docResp, docRaw := e2eGetJSON(t, admin, proc.BaseURL, "/swagger/doc.json")
	if docResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /swagger/doc.json = %d: %s", docResp.StatusCode, docRaw)
	}
	assertRecommendationSwaggerParity(t, docRaw, raw)
}

// assertRecommendationShape checks the exact member set and JSON type of a
// 200 body, independent of its values.
func assertRecommendationShape(t *testing.T, raw string) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	want := []string{"access_decision", "allowance", "billing_notice", "character_id", "horizon_minutes", "items", "open_offers", "preferences_version", "recommendation_id",
		"remaining_gold", "remaining_slots", "requested_at_ms", "score_generated_at_ms", "sell_guidance", "user_id"}
	if got := e2eSortedKeys(doc); !slices.Equal(got, want) {
		t.Fatalf("response members = %v, want exactly %v", got, want)
	}
	if _, ok := doc["character_id"].(string); !ok {
		t.Errorf("character_id = %#v, want a string", doc["character_id"])
	}
	if _, ok := doc["user_id"].(string); !ok {
		t.Errorf("user_id = %#v, want a string", doc["user_id"])
	}
	if decision, ok := doc["access_decision"].(map[string]any); !ok || decision["state"] != "free" {
		t.Errorf("access_decision = %#v, want free", doc["access_decision"])
	}
	if guidance, ok := doc["sell_guidance"].([]any); !ok || len(guidance) != 0 {
		t.Errorf("sell_guidance = %#v, want [] while buy advice is served", doc["sell_guidance"])
	}
	for _, k := range want {
		if k == "access_decision" || k == "allowance" || k == "billing_notice" || k == "character_id" || k == "user_id" || k == "items" || k == "sell_guidance" {
			continue
		}
		n, ok := doc[k].(float64)
		if !ok || n != float64(int64(n)) || n < 0 {
			t.Errorf("%s = %#v, want a nonnegative integer", k, doc[k])
		}
	}
	items, ok := doc["items"].([]any)
	if !ok || len(items) == 0 {
		t.Fatalf("items = %#v, want a non-empty array here", doc["items"])
	}
	wantItem := []string{"buy", "e_profit", "full_qty", "insta_buy", "insta_sell", "item_id", "last_buy_price",
		"last_sell_price", "name", "net_unit", "qty", "remaining_buy_limit", "score", "sell"}
	for _, entry := range items {
		item := entry.(map[string]any)
		if got := e2eSortedKeys(item); !slices.Equal(got, wantItem) {
			t.Fatalf("item members = %v, want exactly %v", got, wantItem)
		}
		if _, ok := item["name"].(string); !ok {
			t.Errorf("name = %#v, want a string", item["name"])
		}
		for _, k := range []string{"item_id", "buy", "sell", "qty", "full_qty", "remaining_buy_limit"} {
			if n, ok := item[k].(float64); !ok || n != float64(int64(n)) {
				t.Errorf("%s = %#v, want an integer", k, item[k])
			}
		}
		for _, k := range []string{"net_unit", "e_profit", "score"} {
			if _, ok := item[k].(float64); !ok {
				t.Errorf("%s = %#v, want a number", k, item[k])
			}
		}
		for _, k := range []string{"insta_buy", "insta_sell"} {
			if v := item[k]; v != nil {
				if _, ok := v.(float64); !ok {
					t.Errorf("%s = %#v, want an integer or null", k, v)
				}
			}
		}
		// The Account's own last prices are not applied yet: null, present.
		if item["last_buy_price"] != nil || item["last_sell_price"] != nil {
			t.Errorf("last prices = %v/%v, want null until the Portfolio is applied", item["last_buy_price"], item["last_sell_price"])
		}
	}
}

func assertRecommendationSwaggerParity(t *testing.T, docRaw, responseRaw string) {
	t.Helper()
	var doc struct {
		Paths       map[string]map[string]json.RawMessage `json:"paths"`
		Definitions map[string]struct {
			Required   []string `json:"required"`
			Properties map[string]struct {
				Type     string `json:"type"`
				Nullable bool   `json:"x-nullable"`
			} `json:"properties"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal([]byte(docRaw), &doc); err != nil {
		t.Fatalf("decode Swagger document: %v", err)
	}
	if _, ok := doc.Paths["/api/characters/{character_id}/recommendations"]["post"]; !ok {
		t.Fatal("Swagger document has no POST /api/characters/{character_id}/recommendations")
	}
	for method := range doc.Paths["/api/characters/{character_id}/recommendations"] {
		if method != "post" {
			t.Errorf("Swagger documents %s /api/characters/{character_id}/recommendations", method)
		}
	}
	var response map[string]any
	if err := json.Unmarshal([]byte(responseRaw), &response); err != nil {
		t.Fatal(err)
	}
	check := func(definition string, served map[string]any) {
		t.Helper()
		def, ok := doc.Definitions[definition]
		if !ok {
			t.Fatalf("Swagger document has no %s", definition)
		}
		documented := make([]string, 0, len(def.Properties))
		for name := range def.Properties {
			documented = append(documented, name)
		}
		slices.Sort(documented)
		required := slices.Clone(def.Required)
		slices.Sort(required)
		if got := e2eSortedKeys(served); !slices.Equal(documented, got) || !slices.Equal(required, got) {
			t.Errorf("%s documents %v (required %v), the server sends %v", definition, documented, required, got)
		}
		for name, value := range served {
			prop := def.Properties[name]
			switch v := value.(type) {
			case nil:
				if !prop.Nullable {
					t.Errorf("%s.%s is null but not documented nullable", definition, name)
				}
			case string:
				if prop.Type != "string" {
					t.Errorf("%s.%s is a string, documented %q", definition, name, prop.Type)
				}
			case []any:
				if prop.Type != "array" {
					t.Errorf("%s.%s is an array, documented %q", definition, name, prop.Type)
				}
			case float64:
				if prop.Type != "number" && !(prop.Type == "integer" && v == float64(int64(v))) {
					t.Errorf("%s.%s = %v, documented %q", definition, name, v, prop.Type)
				}
			}
		}
	}
	check("web.recommendationResponse", response)
	check("web.recommendationItem", response["items"].([]any)[0].(map[string]any))
}

// These requests pin that the compiled server passes the caller's budget,
// Slots, and exclusions into allocation over the frozen market. Allocation's
// full boundary table lives in internal/evaluate.
func TestWebRecommendationsAllocation(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loggedInClient(t, proc, recEmailA)
	full := waitForSnapshot(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000,"slots":8,"horizon_minutes":480}`)
	if len(full.Items) != 4 {
		t.Fatalf("480-minute answer = %v, want the fixture's four candidates", full.ids())
	}
	recBefore, sugBefore := countRecommendationRows(t, w)

	empty := mustRecommend(t, a, proc.BaseURL, `{"active_offers":[],"gold":0,"slots":8}`)
	if empty.Items == nil || len(empty.Items) != 0 {
		t.Errorf("zero gold = %v, want an empty items array", empty.ids())
	}
	if recs, sugs := countRecommendationRows(t, w); recs != recBefore+1 || sugs != sugBefore {
		t.Errorf("empty answer saved %d Recommendations and %d Suggestions, want 1 and 0", recs-recBefore, sugs-sugBefore)
	}

	small := mustRecommend(t, a, proc.BaseURL, `{"active_offers":[],"gold":100,"slots":8,"horizon_minutes":240}`)
	if len(small.Items) != 1 || small.Items[0].ItemID != recWater || small.Items[0].Qty != 20 || small.spend() != 100 {
		t.Errorf("100 gold = %+v, want 20 Water runes and nothing else", small.Items)
	}

	// One constrained request checks that the HTTP input reaches allocation.
	twoSlots := mustRecommend(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000,"slots":2,"horizon_minutes":480}`)
	if !reflect.DeepEqual(twoSlots.Items, full.Items[:2]) || twoSlots.RemainingSlots != 2 {
		t.Errorf("two Slots = %v with remaining_slots %d, want the first two of %v", twoSlots.ids(), twoSlots.RemainingSlots, full.ids())
	}

	if capped := mustRecommend(t, a, proc.BaseURL, `{"active_offers":[],"gold":246775,"slots":8,"horizon_minutes":240}`); capped.spend() > 246775 || capped.RemainingGold != 246775 {
		t.Errorf("capped Suggestions cost %d with remaining_gold %d", capped.spend(), capped.RemainingGold)
	}

	// Ranking after caps: with ample gold Zulrah's scales out-rank Earth runes
	// at 240 minutes; at 1,000,000 gold the scales are capped to what is
	// left, their score recomputed, and Earth runes move ahead.
	rich := mustRecommend(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000000,"slots":8,"horizon_minutes":240}`)
	capped := mustRecommend(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000,"slots":8,"horizon_minutes":240}`)
	if !slices.Equal(rich.ids(), []int64{recWater, recArrow, recScales, recEarth}) {
		t.Errorf("uncapped 240-minute ranking = %v", rich.ids())
	}
	if !slices.Equal(capped.ids(), []int64{recWater, recArrow, recEarth, recScales}) {
		t.Errorf("capped 240-minute ranking = %v, want Earth runes ahead of the capped scales", capped.ids())
	} else if scales := capped.Items[3]; scales.Qty >= scales.FullQty || scales.Score >= rich.Items[2].Score {
		t.Errorf("capped scales = qty %d of %d scoring %v (uncapped %v), want a smaller, recomputed order",
			scales.Qty, scales.FullQty, scales.Score, rich.Items[2].Score)
	}

	// Duplicate exclusions across skip and holding are harmless, and an
	// excluded item never comes back.
	excluded := mustRecommend(t, a, proc.BaseURL, fmt.Sprintf(`{"active_offers":[],"gold":1000000000,"slots":8,"horizon_minutes":480,"skip":[%d],"holding":[%d,%d,4151]}`,
		recArrow, recArrow, recScales))
	if !slices.Equal(excluded.ids(), []int64{recWater, recEarth}) {
		t.Errorf("skip/holding answer = %v, want only the runes", excluded.ids())
	}
	recBefore, sugBefore = countRecommendationRows(t, w)
	none := mustRecommend(t, a, proc.BaseURL, fmt.Sprintf(`{"active_offers":[],"gold":1000000000,"slots":8,"horizon_minutes":480,"skip":[%d,%d],"holding":[%d,%d]}`,
		recWater, recEarth, recArrow, recScales))
	if none.Items == nil || len(none.Items) != 0 {
		t.Errorf("everything excluded = %v, want an empty array and no fallback", none.ids())
	}
	if recs, sugs := countRecommendationRows(t, w); recs != recBefore+1 || sugs != sugBefore {
		t.Errorf("everything excluded saved %d Recommendations and %d Suggestions, want 1 and 0", recs-recBefore, sugs-sugBefore)
	}
}

// gatedWiki serves fw only once open is closed, so a test can observe the
// server before its first tick has published anything.
func gatedWiki(t *testing.T, fw *harness.FakeWiki, open <-chan struct{}) *httptest.Server {
	t.Helper()
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-open:
		case <-r.Context().Done():
			return
		}
		fw.Server.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(gate.Close)
	return gate
}

// TestWebRecommendationsAre503UntilAUsableSnapshotExists covers the
// unavailable cases the compiled process can reach -- before the first
// tick, a tier the Account's saved default names but the configuration no
// longer offers, and a failed tick -- each saving nothing, and success
// reporting the snapshot's own score time.
func TestWebRecommendationsAre503UntilAUsableSnapshotExists(t *testing.T) {
	t.Parallel()
	t.Run("before the first tick and a missing tier", func(t *testing.T) {
		w := seedRecommendationsWorkdir(t)
		open := make(chan struct{})
		gate := gatedWiki(t, harness.NewFakeWiki(t, "testdata/wiki"), open)
		proc := startRecommendationsWeb(t, w, gate.URL)
		a := loggedInClient(t, proc, recEmailA)
		m := loggedInClient(t, proc, recEmailM)

		status, raw := postRecommendations(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000,"slots":8}`)
		if status != http.StatusServiceUnavailable || !strings.Contains(raw, "not_ready") {
			t.Errorf("before the first tick = %d %s, want 503 not_ready", status, raw)
		}
		if recs, _ := countRecommendationRows(t, w); recs != 0 {
			t.Fatalf("an unavailable answer saved %d Recommendations", recs)
		}

		close(open)
		got := waitForSnapshot(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000,"slots":8}`)
		if got.ScoreGeneratedAtMs != recScoreMs || got.RequestedAtMs != recScoreMs {
			t.Errorf("score/request time = %d/%d, want the tick's frozen %d for both", got.ScoreGeneratedAtMs, got.RequestedAtMs, recScoreMs)
		}

		status, raw = postRecommendations(t, m, proc.BaseURL, `{"active_offers":[],"gold":1000000,"slots":8}`)
		if status != http.StatusServiceUnavailable || !strings.Contains(raw, "missing_tier") {
			t.Errorf("saved default 60 = %d %s, want 503 missing_tier", status, raw)
		}
		mustRecommend(t, m, proc.BaseURL, `{"active_offers":[],"gold":1000000,"slots":8,"horizon_minutes":480}`)
		if recs, _ := countRecommendationRows(t, w); recs != 2 {
			t.Errorf("Recommendations = %d, want only the two answered", recs)
		}
	})

	t.Run("a failed tick", func(t *testing.T) {
		w := seedRecommendationsWorkdir(t)
		failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "down", http.StatusInternalServerError)
		}))
		t.Cleanup(failing.Close)
		proc := startRecommendationsWeb(t, w, failing.URL)
		a := loggedInClient(t, proc, recEmailA)
		deadline := time.Now().Add(30 * time.Second)
		for {
			status, raw := postRecommendations(t, a, proc.BaseURL, `{"active_offers":[],"gold":1000000,"slots":8}`)
			if status != http.StatusServiceUnavailable {
				t.Fatalf("with the market API down = %d %s, want 503", status, raw)
			}
			if strings.Contains(raw, "scheduler_error") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the failed tick never surfaced: %s", raw)
			}
			time.Sleep(200 * time.Millisecond)
		}
		if recs, sugs := countRecommendationRows(t, w); recs != 0 || sugs != 0 {
			t.Errorf("a failed tick's 503s saved %d Recommendations and %d Suggestions", recs, sugs)
		}
	})
}

// TestWebRecommendationsArePersistedExactlyAsSent compares every returned
// field with the committed rows, saves empty answers, gives same-millisecond
// requests distinct identities, and proves a forced journal failure sends
// nothing and leaves nothing.
func TestWebRecommendationsArePersistedExactlyAsSent(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	b := loggedInClient(t, proc, recEmailB)
	waitForSnapshot(t, b, proc.BaseURL, `{"active_offers":[],"gold":0,"slots":8}`)
	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()

	status, raw := postRecommendations(t, b, proc.BaseURL, `{"active_offers":[],"gold":250000000,"slots":8,"skip":[4151],"holding":[2]}`)
	got := decodeRecommendation(t, status, raw)
	if len(got.Items) == 0 {
		t.Fatal("B got no Suggestion; the fixture no longer exercises a saved row")
	}
	assertSavedAsSent(t, db, got, raw, recUserB)

	empty := mustRecommend(t, b, proc.BaseURL, `{"active_offers":[],"gold":0,"slots":8}`)
	var emptyResponse string
	if err := db.QueryRow(`SELECT response_json FROM recommendations WHERE recommendation_id = ?`, empty.RecommendationID).Scan(&emptyResponse); err != nil ||
		!strings.Contains(emptyResponse, `"items":[]`) {
		t.Errorf("empty Recommendation saved as %q (%v)", emptyResponse, err)
	}

	// FLIP_NOW freezes the clock: these requests share one millisecond.
	seen := map[int64]bool{got.RecommendationID: true, empty.RecommendationID: true}
	for i := 0; i < 3; i++ {
		again := mustRecommend(t, b, proc.BaseURL, `{"active_offers":[],"gold":250000000,"slots":8}`)
		if again.RequestedAtMs != got.RequestedAtMs {
			t.Fatalf("requested_at_ms %d differs from %d; the clock is not frozen", again.RequestedAtMs, got.RequestedAtMs)
		}
		if seen[again.RecommendationID] {
			t.Errorf("same-millisecond request reused Recommendation id %d", again.RecommendationID)
		}
		seen[again.RecommendationID] = true
	}

	recs, sugs := countRecommendationRows(t, w)
	for _, trigger := range []string{
		`CREATE TRIGGER e2e_fail BEFORE INSERT ON recommendations BEGIN SELECT RAISE(ABORT, 'forced failure'); END`,
		`CREATE TRIGGER e2e_fail BEFORE INSERT ON suggestions BEGIN SELECT RAISE(ABORT, 'forced failure'); END`,
		`CREATE TRIGGER e2e_fail BEFORE UPDATE ON recommendations BEGIN SELECT RAISE(ABORT, 'forced failure'); END`,
	} {
		if _, err := db.Exec(trigger); err != nil {
			t.Fatal(err)
		}
		status, raw := postRecommendations(t, b, proc.BaseURL, `{"active_offers":[],"gold":250000000,"slots":8}`)
		if status != http.StatusInternalServerError || strings.Contains(raw, "forced") || strings.Contains(raw, "items") {
			t.Errorf("forced failure (%s) = %d %s, want a generic 500", trigger, status, raw)
		}
		if _, err := db.Exec(`DROP TRIGGER e2e_fail`); err != nil {
			t.Fatal(err)
		}
		if r, s := countRecommendationRows(t, w); r != recs || s != sugs {
			t.Fatalf("forced failure (%s) left %d Recommendations and %d Suggestions behind", trigger, r-recs, s-sugs)
		}
	}
	after := mustRecommend(t, b, proc.BaseURL, `{"active_offers":[],"gold":250000000,"slots":8}`)
	if seen[after.RecommendationID] {
		t.Errorf("Recommendation id %d reused after the failures", after.RecommendationID)
	}
}

// assertSavedAsSent compares a 200 body with the committed Recommendation
// and its Suggestions.
func assertSavedAsSent(t *testing.T, db *sql.DB, got e2eRecommendation, raw, owner string) {
	t.Helper()
	var userID, source, gitSHA, response, configJSON string
	var createdAtMs, scoreMs, version, semantics int64
	if err := db.QueryRow(`SELECT user_id, source, git_sha, response_json, created_at_ms, score_generated_at_ms,
		preferences_version, semantics, config_json FROM recommendations WHERE recommendation_id = ?`, got.RecommendationID).Scan(
		&userID, &source, &gitSHA, &response, &createdAtMs, &scoreMs, &version, &semantics, &configJSON); err != nil {
		t.Fatalf("read Recommendation %d: %v", got.RecommendationID, err)
	}
	if response != raw {
		t.Errorf("response_json =\n%s\nsent =\n%s", response, raw)
	}
	if userID != owner || got.UserID != owner || source != "recommendation" || createdAtMs != got.RequestedAtMs ||
		scoreMs != got.ScoreGeneratedAtMs || version != got.PreferencesVersion || gitSHA == "" || semantics != servedSemantics {
		t.Errorf("saved %s/%s/%s created %d score %d version %d semantics %d; sent %+v",
			userID, source, gitSHA, createdAtMs, scoreMs, version, semantics, got.withoutIdentity())
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["available_gold"] != float64(got.RemainingGold) || cfg["n_slots"] != float64(got.RemainingSlots) ||
		cfg["horizon_hours"] != float64(got.HorizonMinutes)/120 {
		t.Errorf("saved config = %v, want this request's gold, Slots and tier windows", cfg)
	}

	rows, err := db.Query(`SELECT item_id, name, buy_price, sell_price, qty, net_unit, e_profit, horizon_hours,
		p_buy, p_sell FROM suggestions WHERE recommendation_id = ? AND user_id = ?`, got.RecommendationID, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	saved := map[int64]e2eRecommendationItem{}
	for rows.Next() {
		var it e2eRecommendationItem
		var horizonH, pBuy, pSell float64
		if err := rows.Scan(&it.ItemID, &it.Name, &it.Buy, &it.Sell, &it.Qty, &it.NetUnit, &it.EProfit, &horizonH, &pBuy, &pSell); err != nil {
			t.Fatal(err)
		}
		if horizonH != float64(got.HorizonMinutes)/120 || pBuy <= 0 || pBuy > 1 || pSell <= 0 || pSell > 1 {
			t.Errorf("saved Suggestion %d windows/probabilities = %v/%v/%v", it.ItemID, horizonH, pBuy, pSell)
		}
		saved[it.ItemID] = it
	}
	if len(saved) != len(got.Items) {
		t.Errorf("saved %d Suggestions, sent %d", len(saved), len(got.Items))
	}
	for _, sent := range got.Items {
		row, ok := saved[sent.ItemID]
		if !ok {
			t.Errorf("sent item %d has no saved Suggestion", sent.ItemID)
			continue
		}
		if row.Name != sent.Name || row.Buy != sent.Buy || row.Sell != sent.Sell || row.Qty != sent.Qty ||
			row.NetUnit != sent.NetUnit || row.EProfit != sent.EProfit {
			t.Errorf("saved %+v, sent %+v", row, sent)
		}
	}
	if !bytes.Contains([]byte(raw), []byte(`"recommendation_id":`+strconv.FormatInt(got.RecommendationID, 10))) {
		t.Errorf("sent body does not name its own Recommendation id: %s", raw)
	}
}
