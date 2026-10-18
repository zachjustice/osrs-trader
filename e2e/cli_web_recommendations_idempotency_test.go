package e2e

// Recommendation idempotency at the compiled HTTPS boundary. These tests use
// the real journal, production scheduler, Browser and Plugin credentials, and
// restart.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zachjustice/osrs-trader/e2e/harness"
)

func TestWebRecommendationKeyReplaysAcrossPortfolioTickTimeAndRestart(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	const body = `{"active_offers":[],"gold":1000000,"slots":4,"skip":[557,555],"holding":[892]}`
	waitForSnapshot(t, a, proc.BaseURL, body)
	key := newIdempotencyKey(t)
	call := recommendationsCall{client: a, baseURL: proc.BaseURL, body: body, key: key}
	status, first, _ := call.send(t)
	got := decodeRecommendation(t, status, first)
	before, suggestions := countRecommendationRows(t, w)
	if suggestions == 0 {
		t.Fatal("fixture returned no Suggestions to verify across replay")
	}
	assertReplay := func(when string) {
		t.Helper()
		status, raw, headers := call.send(t)
		if status != http.StatusOK || raw != first || headers.Get("Cache-Control") != "no-store" {
			t.Errorf("%s replay = %d %s, want byte-identical 200 %s", when, status, raw, first)
		}
		if recs, sugs := countRecommendationRows(t, w); recs != before || sugs != suggestions {
			t.Errorf("%s replay saved rows: Recommendations %d, Suggestions %d; want %d, %d", when, recs, sugs, before, suggestions)
		}
	}
	assertReplay("immediate")

	// The Portfolio is durable and changes while the first answer is saved.
	db := harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`INSERT INTO ge_offers
		(user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled, qty_total, state, imported_at_ms)
		VALUES (?, ?, ?, 555, 'Water rune', 1, 5, 10, 100, 'OPEN', ?)`, recUserA, harness.CharacterOf(recUserA), newIdempotencyKey(t), recScoreMs); err != nil {
		t.Fatal(err)
	}
	db.Close()
	assertReplay("after a Portfolio change")

	// A new process runs another production scheduler tick under an advanced
	// clock. The first response must still win over its new snapshot and time.
	proc.Stop()
	proc = w.StartWeb(t, map[string]string{
		"FLIP_API_BASE": fw.BaseURL(),
		"FLIP_NOW":      strconv.FormatFloat(marketFixtureNow+30, 'f', -1, 64),
	})
	a = loginFollowing(t, proc, recEmailA)
	call.client, call.baseURL = a, proc.BaseURL
	deadline := time.Now().Add(20 * time.Second)
	for {
		status, raw, _ := (recommendationsCall{client: a, baseURL: proc.BaseURL,
			body: `{"active_offers":[],"gold":1,"slots":1}`, key: newIdempotencyKey(t)}).send(t)
		if status == http.StatusOK {
			if fresh := decodeRecommendation(t, status, raw); fresh.RequestedAtMs <= got.RequestedAtMs {
				t.Errorf("advanced process answered at %d, first request was at %d", fresh.RequestedAtMs, got.RequestedAtMs)
			}
			before, suggestions = countRecommendationRows(t, w)
			break
		}
		if status != http.StatusServiceUnavailable {
			t.Fatalf("new process before its scheduler tick = %d %s", status, raw)
		}
		if time.Now().After(deadline) {
			t.Fatal("restart did not run another scheduler tick")
		}
		time.Sleep(50 * time.Millisecond)
	}
	assertReplay("after a scheduler tick, time advance and restart")
	if decoded := decodeRecommendation(t, http.StatusOK, first); decoded.RecommendationID != got.RecommendationID || decoded.RequestedAtMs != got.RequestedAtMs {
		t.Fatal("stored response identity changed")
	}

	// A semantically identical encoding uses the same hash; each changed
	// input and a changed Personal preferences version conflicts with the key.
	call.body = ` { "active_offers":[], "slots":4, "holding":[892], "skip":[555,557], "gold":1000000, "horizon_minutes":480 } `
	assertReplay("normalized encoding")
	for name, changed := range map[string]string{
		"gold":    `{"active_offers":[],"gold":999999,"slots":4,"skip":[557,555],"holding":[892]}`,
		"slots":   `{"active_offers":[],"gold":1000000,"slots":3,"skip":[557,555],"holding":[892]}`,
		"skip":    `{"active_offers":[],"gold":1000000,"slots":4,"skip":[557],"holding":[892]}`,
		"holding": `{"active_offers":[],"gold":1000000,"slots":4,"skip":[557,555]}`,
		"horizon": `{"active_offers":[],"gold":1000000,"slots":4,"skip":[557,555],"holding":[892],"horizon_minutes":240}`,
	} {
		call.body = changed
		status, raw, _ := call.send(t)
		if status != http.StatusConflict || !strings.Contains(raw, `"code":"idempotency_key_reused"`) {
			t.Errorf("changed %s = %d %s, want 409", name, status, raw)
		}
	}
	put := `{"default_horizon_minutes":480,"blacklist_ids":[],"min_profit_per_slot":0,"min_net_margin":0,` +
		`"display":{"theme":"system","timezone":"UTC"},"notifications":{"fills":true,"sound":false},"version":3}`
	if resp, raw := putPreferences(t, a, proc.BaseURL, put, "", "application/json"); resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT preferences = %d: %s", resp.StatusCode, raw)
	}
	call.body = body
	if status, raw, _ := call.send(t); status != http.StatusConflict {
		t.Errorf("changed preferences version = %d %s, want 409", status, raw)
	}
	b := loggedInClient(t, proc, recEmailB)
	other := recommendationsCall{client: b, baseURL: proc.BaseURL, body: strings.Replace(body, `"slots":4`, `"slots":3`, 1), key: key}
	status, raw, _ := other.send(t)
	if status != http.StatusOK || decodeRecommendation(t, status, raw).UserID != recUserB || raw == first {
		t.Errorf("B's independent use = %d %s", status, raw)
	}
}

func TestWebConcurrentRecommendationKeyCommitsOneAnswer(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	waitForSnapshot(t, a, proc.BaseURL, `{"active_offers":[],"gold":1,"slots":1}`)
	token := issuePluginBearerFrom(t, proc, a, pluginBearerRequest{email: recEmailA, scope: "recommendations:read"})
	key := newIdempotencyKey(t)
	const callers = 10
	type answer struct {
		status int
		raw    string
	}
	answers := make([]answer, callers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range answers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			body := `{"active_offers":[],"gold":1000000,"slots":4}`
			if i == callers-1 {
				body = `{"active_offers":[],"gold":5,"slots":4}`
			}
			<-start
			answers[i].status, answers[i].raw, _ = (recommendationsCall{
				baseURL: proc.BaseURL, bearer: token, body: body, key: key,
			}).send(t)
		}(i)
	}
	close(start)
	wg.Wait()

	db := harness.OpenJournalDB(t, w.JournalPath())
	defer db.Close()
	var saved string
	if err := db.QueryRow(`SELECT response_json FROM recommendations WHERE user_id = ? AND request_key = ?`, recUserA, key).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	var committed e2eRecommendation
	if err := json.Unmarshal([]byte(saved), &committed); err != nil {
		t.Fatal(err)
	}
	if recs, _ := countRecommendationRows(t, w); recs != 2 { // one snapshot wait, one concurrent commit
		t.Errorf("Recommendations = %d, want exactly two", recs)
	}
	assertSavedAsSent(t, db, committed, saved, recUserA)
	conflictWon := committed.RemainingGold == 5
	for i, ans := range answers {
		shouldConflict := (i == callers-1) != conflictWon
		if shouldConflict {
			if ans.status != http.StatusConflict {
				t.Errorf("caller %d = %d %s, want 409", i, ans.status, ans.raw)
			}
		} else if ans.status != http.StatusOK || ans.raw != saved {
			t.Errorf("caller %d = %d %s, want stored %s", i, ans.status, ans.raw, saved)
		}
	}
}

func TestWebRecommendationAllowanceSharedByAccountAndRetriesBypassIt(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	b := loggedInClient(t, proc, recEmailB)
	waitForSnapshot(t, b, proc.BaseURL, `{"active_offers":[],"gold":1,"slots":1}`)
	otherBrowser := loggedInClient(t, proc, recEmailA)
	token := issuePluginBearerFrom(t, proc, a, pluginBearerRequest{email: recEmailA, scope: "recommendations:read"})
	var first string
	var firstKey string
	for i := 0; i < 24; i++ {
		key := newIdempotencyKey(t)
		call := recommendationsCall{client: a, baseURL: proc.BaseURL, body: fmt.Sprintf(`{"active_offers":[],"gold":%d,"slots":1}`, i+1), key: key}
		if i%3 == 1 {
			call.client = otherBrowser
		} else if i%3 == 2 {
			call.client, call.bearer = nil, token
		}
		status, raw, _ := call.send(t)
		if status != http.StatusOK {
			t.Fatalf("request %d = %d %s, want burst of 24", i+1, status, raw)
		}
		if i == 0 {
			first, firstKey = raw, key
		}
	}
	before, suggestions := countRecommendationRows(t, w)
	limited := recommendationsCall{client: otherBrowser, baseURL: proc.BaseURL, body: `{"active_offers":[],"gold":100,"slots":1}`, key: newIdempotencyKey(t)}
	status, raw, headers := limited.send(t)
	if status != http.StatusTooManyRequests || !strings.Contains(raw, `"code":"rate_limited"`) || headers.Get("Cache-Control") != "no-store" {
		t.Fatalf("A past burst = %d %s, headers %v; want 429", status, raw, headers)
	}
	seconds, err := strconv.Atoi(headers.Get("Retry-After"))
	if err != nil || seconds < 1 {
		t.Fatalf("429 Retry-After = %q, want whole seconds to wait", headers.Get("Retry-After"))
	}
	if recs, sugs := countRecommendationRows(t, w); recs != before || sugs != suggestions {
		t.Errorf("429 saved rows: %d Recommendations, %d Suggestions", recs-before, sugs-suggestions)
	}
	retry := recommendationsCall{baseURL: proc.BaseURL, bearer: token, body: `{"active_offers":[],"gold":1,"slots":1}`, key: firstKey}
	if status, raw, _ := retry.send(t); status != http.StatusOK || raw != first {
		t.Errorf("saved retry while limited = %d %s, want %s", status, raw, first)
	}
	if status, raw, _ := (recommendationsCall{client: b, baseURL: proc.BaseURL, body: `{"active_offers":[],"gold":2,"slots":1}`, key: newIdempotencyKey(t)}).send(t); status != http.StatusOK {
		t.Errorf("B while A limited = %d %s", status, raw)
	}
	time.Sleep(time.Duration(seconds) * time.Second)
	if status, raw, _ := limited.send(t); status != http.StatusOK {
		t.Errorf("A after Retry-After = %d %s, want the unused key to be admitted", status, raw)
	}
}
