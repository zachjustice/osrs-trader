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
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/e2e/harness"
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

func TestWebBillingShowsTheFreeAllowanceAcrossBothAdvicePaths(t *testing.T) {
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	live := newPageFixtures("billing-responses.json", nil)
	a := loginFollowing(t, proc, recEmailA)
	billing := func(name string) e2eBilling {
		t.Helper()
		resp, err := a.Get(proc.BaseURL + "/api/billing")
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

	unopened := billing("unopened")
	if unopened.Plan != "free" || unopened.Allowance == nil || unopened.Allowance.Uses != 0 ||
		unopened.Allowance.Limit != 10 || unopened.Allowance.WindowEndMs != nil {
		t.Fatalf("billing before advice = %+v", unopened)
	}

	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	rec := waitForSnapshot(t, a, proc.BaseURL, body)
	end := recScoreMs + 24*60*60*1000
	wantEnd := fmt.Sprintf(`{"limit":10,"uses":0,"window_end_ms":%d}`, end)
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
	used := billing("one_use")
	if used.Allowance == nil || used.Allowance.Uses != 1 || used.Allowance.WindowEndMs == nil || *used.Allowance.WindowEndMs != end {
		t.Fatalf("billing after one acted-on idea = %+v", used)
	}
	next := waitForSnapshot(t, a, proc.BaseURL, fmt.Sprintf(`{"active_offers":[],"gold":1000000,"slots":4,"skip":[%d]}`, item))
	if got, _ := json.Marshal(next.Allowance); string(got) != fmt.Sprintf(`{"limit":10,"uses":1,"window_end_ms":%d}`, end) {
		t.Errorf("next Recommendation allowance = %s", got)
	}

	b := loginFollowing(t, proc, recEmailB)
	resp, err := b.Get(proc.BaseURL + "/api/billing")
	if err != nil {
		t.Fatal(err)
	}
	if raw := readAndClose(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(raw, `"window_end_ms":null`) {
		t.Errorf("another Account's billing = %d %s, want its own unopened window", resp.StatusCode, raw)
	}
	live.require(t)
}
