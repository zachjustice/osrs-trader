package e2e

// GET /api/billing against the compiled `flip web` over HTTPS, and the
// producer of web/tests/fixtures/billing-responses.json. Regenerate it with
//
//	cd e2e && go test . -run TestWebBillingShowsTheFreeAllowance -update
//
// A Free tier Account has no Usage window until its first advice request.
// A Recommendation opens the Account's window at the frozen server time, a
// Quote in it shares that window, and a buy following an idea is one use
// whichever path served it, shown alike by billing and the next advice.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

type e2eAllowance struct {
	Uses        int    `json:"uses"`
	Limit       int    `json:"limit"`
	WindowEndMs *int64 `json:"window_end_ms"`
}

type e2eBilling struct {
	Plan          string        `json:"plan"`
	BillingNotice any           `json:"billing_notice"`
	Allowance     *e2eAllowance `json:"allowance"`
}

func TestWebBillingContextThrottle(t *testing.T) {
	stripe := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(stripe.Close)
	w := harness.NewWorkdir(t)
	proc := w.StartWeb(t, map[string]string{
		"FLIP_NOW":                   "1700000000",
		"FLIP_WEB_TRUSTED_PROXIES":   "127.0.0.1",
		"FLIP_STRIPE_SECRET_KEY":     "sk_test_flip",
		"FLIP_STRIPE_WEBHOOK_SECRET": "whsec_test_flip",
		"FLIP_STRIPE_PRODUCT_ID":     "prod_test_flip",
		"FLIP_STRIPE_PRICE_MONTHLY":  "price_test_monthly",
		"FLIP_STRIPE_PRICE_ANNUAL":   "price_test_annual",
		"FLIP_STRIPE_API_BASE":       stripe.URL,
	})
	token := e2eCSRFToken(t, proc.Client, proc.BaseURL)
	post := func(addr string, status int, code, retry string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, proc.BaseURL+"/api/billing/contexts", strings.NewReader(`{"characters":3,"interval":"annual"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Forwarded-For", addr)
		req.Header.Set("X-CSRF-Token", token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", proc.BaseURL)
		resp, err := proc.Client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw := readAndClose(t, resp)
		var got struct{ Code, Context string }
		if err := json.Unmarshal([]byte(raw), &got); err != nil || resp.StatusCode != status || got.Code != code ||
			(got.Context != "") != (status == http.StatusOK) || resp.Header.Get("Retry-After") != retry {
			t.Fatalf("billing context response = %d, Retry-After %q: %s", resp.StatusCode, resp.Header.Get("Retry-After"), raw)
		}
	}
	post("invalid", http.StatusBadRequest, "invalid_forwarding", "")
	for range 10 {
		post("192.0.2.1", http.StatusOK, "", "")
	}
	post("192.0.2.1", http.StatusTooManyRequests, "rate_limited", "6")
	post("192.0.2.2", http.StatusOK, "", "")
}

func TestWebBillingShowsTheFreeAllowanceAcrossBothAdvicePaths(t *testing.T) {
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	live := newPageFixtures("billing-responses.json", nil)
	a := loginFollowing(t, proc, recEmailA)
	billing := func(client *http.Client, name string) e2eBilling {
		t.Helper()
		resp, err := client.Get(proc.BaseURL + "/api/billing")
		if err != nil {
			t.Fatal(err)
		}
		raw := readAndClose(t, resp)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("GET /api/billing = %d %q: %s", resp.StatusCode, resp.Header.Get("Cache-Control"), raw)
		}
		live.record(t, name, resp.StatusCode, raw)
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		var got e2eBilling
		if err := dec.Decode(&got); err != nil {
			t.Fatalf("decode billing: %v: %s", err, raw)
		}
		return got
	}

	unopened := billing(a, "unopened")
	if unopened.Plan != "free" || unopened.Allowance == nil || unopened.Allowance.Uses != 0 ||
		unopened.Allowance.Limit != 100 || unopened.Allowance.WindowEndMs != nil {
		t.Fatalf("billing before advice = %+v", unopened)
	}
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	rec := waitForSnapshot(t, a, proc.BaseURL, body)
	end := recScoreMs + 168*60*60*1000
	wantEnd := fmt.Sprintf(`{"limit":100,"uses":0,"window_end_ms":%d}`, end)
	if got, _ := json.Marshal(rec.Allowance); string(got) != wantEnd {
		t.Fatalf("first Recommendation allowance = %s, want %s", got, wantEnd)
	}
	const quoteQuery = "horizon=480&gold=1000000&slots=4&active_offers=[]"
	status, quoted, _ := getQuotePath(t, a, proc.BaseURL, fmt.Sprintf("/api/quote/%d?%s", recWater, quoteQuery), "")
	if status != http.StatusOK || !strings.Contains(quoted, fmt.Sprintf(`"window_end_ms":%d`, end)) {
		t.Fatalf("Quote in the window = %d %s", status, quoted)
	}
	if len(rec.Items) == 0 {
		t.Fatal("the Recommendation has no idea to act on")
	}

	token := issuePluginBearer(t, proc, recEmailA, "")
	item := rec.Items[0].ItemID
	mustUploadParents(t, proc, token, e2eParent("acted-on", "BUYING", 0, map[string]any{"item_id": item, "slot": 0}))
	mustUploadParents(t, proc, token, e2eParent("acted-on", "BOUGHT", 100, map[string]any{"item_id": item, "slot": 0}))
	used := billing(a, "one_use")
	if used.Allowance == nil || used.Allowance.Uses != 1 || used.Allowance.WindowEndMs == nil || *used.Allowance.WindowEndMs != end {
		t.Fatalf("billing after one acted-on idea = %+v", used)
	}
	db := harness.OpenJournalDB(t, w.JournalPath())
	const paidCharacter = "ca87e5aa-d4eb-42e7-bf03-eafc3f501851"
	if _, err := db.Exec(`INSERT INTO characters (character_id, user_id, account_hash, membership, linked_at_ms)
		VALUES (?, ?, '7', 'unknown', 2)`, paidCharacter, recUserA); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms)
		VALUES ('paid-slot', ?, 'purchased', 2)`, recUserA); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO character_assignments (assignment_id, user_id, slot_id, character_id, assigned_at_ms)
		VALUES ('paid-assignment', ?, 'paid-slot', ?, 2)`, recUserA, paidCharacter); err != nil {
		t.Fatal(err)
	}
	db.Close()
	paid := billing(a, "paid_one_use")
	if paid.Plan != "paid" || paid.Allowance == nil || paid.Allowance.Uses != 1 || paid.Allowance.WindowEndMs == nil || *paid.Allowance.WindowEndMs != end {
		t.Fatalf("billing after assigning purchased Character = %+v", paid)
	}
	next := waitForSnapshot(t, a, proc.BaseURL, fmt.Sprintf(`{"active_offers":[],"gold":1000000,"slots":4,"skip":[%d]}`, item))
	if got, _ := json.Marshal(next.Allowance); string(got) != fmt.Sprintf(`{"limit":100,"uses":1,"window_end_ms":%d}`, end) {
		t.Errorf("next Recommendation allowance = %s", got)
	}
	if len(next.Items) == 0 {
		t.Fatal("the next Recommendation has no idea to act on")
	}
	mustUploadParents(t, proc, token, e2eParent("acted-on-with-paid-slot", "BUYING", 0, map[string]any{"item_id": next.Items[0].ItemID, "slot": 1}))
	paid = billing(a, "paid_two_uses")
	if paid.Plan != "paid" || paid.Allowance == nil || paid.Allowance.Uses != 2 || paid.Allowance.WindowEndMs == nil || *paid.Allowance.WindowEndMs != end {
		t.Fatalf("billing after free Character's use with purchased slot assigned = %+v", paid)
	}

	b := loginFollowing(t, proc, recEmailB)
	db = harness.OpenJournalDB(t, w.JournalPath())
	if _, err := db.Exec(`INSERT INTO character_slots (slot_id, user_id, kind, created_at_ms)
		VALUES ('paid-slot-b', ?, 'purchased', 2)`, recUserB); err != nil {
		t.Fatal(err)
	}
	db.Close()
	paidUnopened := billing(b, "paid_unopened")
	if paidUnopened.Plan != "paid" || paidUnopened.Allowance == nil || paidUnopened.Allowance.Uses != 0 ||
		paidUnopened.Allowance.Limit != 100 || paidUnopened.Allowance.WindowEndMs != nil {
		t.Fatalf("paid billing before free advice = %+v", paidUnopened)
	}
	live.require(t)
}
