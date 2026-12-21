package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zachjustice/quality-flipping-algorithm/internal/access"
)

func billingOf(t *testing.T, c *authClient) billingResponse {
	t.Helper()
	rr := c.do(http.MethodGet, "/api/billing", nil, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/billing = %d: %s", rr.Code, rr.Body.String())
	}
	return decode[billingResponse](t, rr.Body.Bytes())
}

func wantAllowance(t *testing.T, where string, got *access.Allowance, uses int, windowEndMs *int64) {
	t.Helper()
	if got == nil || got.Uses != uses || got.Limit != access.FreeAllowanceLimit ||
		(got.WindowEndMs == nil) != (windowEndMs == nil) || (windowEndMs != nil && *got.WindowEndMs != *windowEndMs) {
		t.Errorf("%s allowance = %s, want %d uses of %d ending at %v", where, allowanceString(got), uses, access.FreeAllowanceLimit, ptrString(windowEndMs))
	}
}

func allowanceString(a *access.Allowance) string {
	if a == nil {
		return "null"
	}
	return fmt.Sprintf("{uses %d limit %d window_end %s}", a.Uses, a.Limit, ptrString(a.WindowEndMs))
}

func ptrString(v *int64) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprint(*v)
}

func buyParent(uuid string, item, slot int64, filled int64, state string) map[string]any {
	return parentJSON(uuid, state, filled, map[string]any{"item_id": item, "slot": slot, "price": 4})
}

func mustUploadAs(t *testing.T, s *Server, token string, parents ...map[string]any) {
	t.Helper()
	if rr := uploadAsPlugin(s, token, parentUploadBody(parents...)); rr.Code != http.StatusOK {
		t.Fatalf("upload = %d: %s", rr.Code, rr.Body.String())
	}
}

// One idea is one use whatever accompanies its buy: Skips, polls, replays and
// Decisions without a buy spend nothing; a Decision before, after or without
// the evidence gives the same use; fills, repeats, a second device and a
// paired duplicate never count again; and the window resets after seven days.
func TestFreeAllowanceCountsEachActedOnIdeaOnce(t *testing.T) {
	// Keep the second login within the session store's wall-clock lifetime.
	start := time.Now().Add(-7 * 24 * time.Hour).UnixMilli()
	setNowMs(t, start)
	f := newRecFixture(t)
	f.tick(t)
	before := billingOf(t, f.a)
	if before.Plan != "free" || before.BillingNotice != nil {
		t.Fatalf("billing before advice = %+v", before)
	}
	wantAllowance(t, "unopened billing", before.Allowance, 0, nil)

	token := issuePluginBearer(t, f.s, f.a, "")
	key := uuid.NewString()
	rec := decodeRecs(t, postRecsAsPluginKeyed(f.s, token, key, adviceBody))
	end := start + access.UsageWindowMs
	wantAllowance(t, "first Recommendation", rec.Allowance, 0, &end)
	if len(rec.Items) < 2 {
		t.Fatalf("Recommendation has %d items, want 2 ideas", len(rec.Items))
	}
	precedes, follows := rec.Items[0], rec.Items[1]
	alone := decodeQuote(t, getQuoteAsPlugin(f.s, token, recOutside, adviceQuery))
	wantAllowance(t, "Quote in the window", alone.Allowance, 0, &end)

	setNowMs(t, start+1_000)
	for _, d := range []string{
		decisionJSON("skip", rec.RecommendationID, follows, "skip"),
		decisionJSON("accept-before", rec.RecommendationID, precedes, "accept"),
	} {
		wantRecorded(t, postDecisionAsPlugin(f.s, token, d), true)
	}
	poll := decodeRecs(t, postRecsAsPlugin(f.s, token, adviceBody))
	wantAllowance(t, "poll", poll.Allowance, 0, &end)
	if replay := postRecsAsPluginKeyed(f.s, token, key, adviceBody); replay.Body.String() == "" || decodeRecs(t, replay).RecommendationID != rec.RecommendationID {
		t.Fatalf("replay = %s", replay.Body.String())
	}
	wantAllowance(t, "after Skip, accept without a buy, Quote, poll and replay", billingOf(t, f.a).Allowance, 0, &end)

	setNowMs(t, start+2_000)
	mustUploadAs(t, f.s, token,
		buyParent("precedes", precedes.ItemID, 0, 0, "BUYING"),
		buyParent("follows", follows.ItemID, 1, 0, "BUYING"),
		buyParent("alone", alone.ItemID, 2, 0, "BUYING"))
	wantRecorded(t, postDecisionAsPlugin(f.s, token, decisionJSON("accept-after", rec.RecommendationID, follows, "accept")), true)
	wantAllowance(t, "three acted-on ideas", billingOf(t, f.a).Allowance, 3, &end)

	other := issuePluginBearer(t, f.s, f.a, "")
	resetUploadBudgets(f.s)
	mustUploadAs(t, f.s, token, buyParent("precedes", precedes.ItemID, 0, 5, "BUYING"))
	mustUploadAs(t, f.s, other, buyParent("precedes", precedes.ItemID, 0, 9, "CANCELLED_BUY"))
	adopted := buyParent("adopted-dup", follows.ItemID, 1, 0, "BUYING")
	adopted["origin"] = "adopted"
	if rr := postObservationsAsPlugin(f.s, other, observationBatchBody("dup", []map[string]any{adopted},
		observationJSON("dup-1", "adopted-dup", 0, 0, "BUYING", "snapshot"))); rr.Code != http.StatusOK {
		t.Fatalf("duplicate batch = %d: %s", rr.Code, rr.Body.String())
	}
	mustUploadAs(t, f.s, other, buyParent("second-buy", alone.ItemID, 3, 0, "BUYING"))
	wantAllowance(t, "after fills, cancel, another device, a duplicate and a second buy", billingOf(t, f.a).Allowance, 3, &end)
	if got := countRows(t, f.s.journalPath, "usage_allocated_buys"); got != 4 {
		t.Errorf("allocated buys = %d, want the three first buys and the second buy", got)
	}
	resetUploadBudgets(f.s)
	next := decodeRecs(t, postRecsAsPlugin(f.s, token, adviceBody))
	wantAllowance(t, "next Recommendation", next.Allowance, 3, &end)

	setNowMs(t, end)
	f.a = loginAs(t, f.s, recEmailA) // the earlier Browser session has idled out
	expired := billingOf(t, f.a)
	wantAllowance(t, "billing at reset", expired.Allowance, 0, nil)
	token = issuePluginBearer(t, f.s, f.a, "")
	fresh := decodeRecs(t, postRecsAsPlugin(f.s, token, adviceBody))
	nextEnd := end + access.UsageWindowMs
	wantAllowance(t, "first Recommendation after reset", fresh.Allowance, 0, &nextEnd)
}

// A Quote's buy plan is an idea like a Suggestion; a Quote for an item already
// in an active Offer of its game read records none, so that Offer never
// follows it.
func TestQuotesRecordIdeasButNotForOffersAlreadyActive(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	start := time.Now().UnixMilli()
	setNowMs(t, start)
	token := issuePluginBearer(t, f.s, f.a, "")
	quoted := decodeQuote(t, getQuoteAsPlugin(f.s, token, recOutside, adviceQuery))
	end := start + access.UsageWindowMs
	wantAllowance(t, "first Quote", quoted.Allowance, 0, &end)
	if quoted.Qty == nil || *quoted.Qty == 0 {
		t.Fatalf("Quote has no buy plan: %+v", quoted)
	}
	again := decodeQuote(t, getQuoteAsPlugin(f.s, token, recOutside, adviceQuery))
	wantAllowance(t, "repeated Quote", again.Allowance, 0, &end)

	active := "active_offers=" + url.QueryEscape(fmt.Sprintf(`[{"slot":5,"item_id":%d,"is_buy":true}]`, recFree)) +
		"&horizon=30&gold=1000000&slots=3&membership=member&f2p_world=false"
	held := decodeQuote(t, getQuoteAsPlugin(f.s, token, recFree, active))
	if held.Qty == nil || *held.Qty != 0 {
		t.Fatalf("Quote for an item in an active Offer sized %v, want 0", held.Qty)
	}
	setNowMs(t, start+1_000)
	mustUploadAs(t, f.s, token, buyParent("already-active", recFree, 5, 0, "BUYING"))
	wantAllowance(t, "after the already-active buy", billingOf(t, f.a).Allowance, 0, &end)
	mustUploadAs(t, f.s, token, buyParent("quoted", recOutside, 0, 0, "BUYING"))
	wantAllowance(t, "after the quoted buy", billingOf(t, f.a).Allowance, 1, &end)
}

func TestConcurrentFirstAdviceOpensOneAccountWindow(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	token := issuePluginBearer(t, f.s, f.a, "")
	responses := make([]*httptest.ResponseRecorder, 6)
	var wg sync.WaitGroup
	for i := range responses {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				responses[i] = postRecsAsPlugin(f.s, token, adviceBody)
			} else {
				responses[i] = getQuoteAsPlugin(f.s, token, recOutside, adviceQuery)
			}
		}()
	}
	wg.Wait()
	if got := countRows(t, f.s.journalPath, "usage_windows"); got != 1 {
		t.Fatalf("concurrent first requests opened %d windows", got)
	}
	ends := map[int64]bool{}
	for i, rr := range responses {
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d = %d: %s", i, rr.Code, rr.Body.String())
		}
		got := decode[struct {
			Allowance *access.Allowance `json:"allowance"`
		}](t, rr.Body.Bytes())
		if got.Allowance == nil || got.Allowance.WindowEndMs == nil {
			t.Fatalf("request %d allowance = %s", i, rr.Body.String())
		}
		ends[*got.Allowance.WindowEndMs] = true
	}
	if len(ends) != 1 {
		t.Errorf("responses name %d window ends, want one", len(ends))
	}
}

// A Character on a purchased slot is unmetered: it opens no window and its
// buys use nothing. Replacing the free Character keeps the Account's window
// and count.
func TestPaidRequestsOpenNoWindowAndReplacementKeepsTheCount(t *testing.T) {
	f := newRecFixture(t)
	f.tick(t)
	paid := uuid.NewString()
	assignExtraCharacter(t, f, paid, "7", "slot:paid")
	token := issuePluginBearer(t, f.s, f.a, "")
	rr := pluginGetCharacter(f.s, token, paid, fmt.Sprintf("/quote/%d?%s", recOutside, adviceQuery))
	if rr.Code != http.StatusOK || decodeQuote(t, rr).Allowance != nil {
		t.Fatalf("paid Quote = %d %s, want no allowance", rr.Code, rr.Body.String())
	}
	if got := countRows(t, f.s.journalPath, "usage_windows"); got != 0 {
		t.Fatalf("paid advice opened %d windows", got)
	}
	if billing := billingOf(t, f.a); billing.Plan != "paid" {
		t.Errorf("billing with a purchased slot = %+v", billing)
	} else {
		wantAllowance(t, "paid plan before free advice", billing.Allowance, 0, nil)
	}

	start := time.Now().UnixMilli()
	setNowMs(t, start)
	token = issuePluginBearer(t, f.s, f.a, "")
	rec := decodeRecs(t, postRecsAsPlugin(f.s, token, adviceBody))
	setNowMs(t, start+1_000)
	mustUploadAs(t, f.s, token, buyParent("main-buy", rec.Items[0].ItemID, 0, 0, "BUYING"))
	end := start + access.UsageWindowMs
	if billing := billingOf(t, f.a); billing.Plan != "paid" {
		t.Errorf("billing after free Character's use = %+v", billing)
	} else {
		wantAllowance(t, "paid plan after free Character's use", billing.Allowance, 1, &end)
	}

	alt := seedAlternateCharacter(t, f.s.journalPath, recOwnerA)
	db := openJournalFile(t, f.s.journalPath)
	for _, stmt := range []string{
		`UPDATE character_assignments SET ended_at_ms = ?3 WHERE user_id = ?1 AND character_id = ?2 AND ended_at_ms IS NULL`,
		`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms) VALUES ('replacement', ?1, 'free:' || ?1, ?4, ?3)`,
	} {
		if _, err := db.Exec(stmt, string(recOwnerA), characterOf(recOwnerA), start+2_000, alt); err != nil {
			t.Fatal(err)
		}
	}
	setNowMs(t, start+3_000)
	rr = pluginGetCharacter(f.s, token, alt, fmt.Sprintf("/quote/%d?%s", recOutside, adviceQuery))
	if rr.Code != http.StatusOK {
		t.Fatalf("replacement Quote = %d: %s", rr.Code, rr.Body.String())
	}
	wantAllowance(t, "replacement Character's Quote", decodeQuote(t, rr).Allowance, 1, &end)
	if got := countRows(t, f.s.journalPath, "usage_windows"); got != 1 {
		t.Errorf("windows after replacement = %d, want the one window", got)
	}

	// Evidence the replaced Character's device queued before the switch keeps
	// that Character and still follows its idea.
	if len(rec.Items) < 2 {
		t.Fatal("the Recommendation has no second idea")
	}
	setNowMs(t, start+4_000)
	mustUploadAs(t, f.s, token, buyParent("queued-buy", rec.Items[1].ItemID, 1, 0, "BUYING"))
	if got := countRows(t, f.s.journalPath, "usage_uses"); got != 2 {
		t.Errorf("uses after queued evidence = %d, want 2", got)
	}
	var owner string
	if err := db.QueryRow(`SELECT character_id FROM usage_allocated_buys WHERE offer_uuid = 'queued-buy'`).Scan(&owner); err != nil || owner != characterOf(recOwnerA) {
		t.Errorf("queued buy allocated to %q, %v; want the replaced Character", owner, err)
	}
}
