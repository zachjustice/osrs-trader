package e2e

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

// The compiled HTTPS server applies the current owned Character decision to
// both advice paths, even when an answer already exists, while linked history
// and queued game evidence remain usable after a release.
func TestWebAdvicePolicyRechecksReplayAndQuoteAfterRelease(t *testing.T) {
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())
	a := loginFollowing(t, proc, recEmailA)
	b := loginFollowing(t, proc, recEmailB)
	const body = `{"active_offers":[],"gold":1000000,"slots":4}`
	waitForSnapshot(t, a, proc.BaseURL, body)
	character := harness.CharacterOf(recUserA)
	path := "/api/characters/" + character
	key := newIdempotencyKey(t)
	call := recommendationsCall{client: a, baseURL: proc.BaseURL, body: body, key: key}
	status, first, _ := call.send(t)
	if status != http.StatusOK || !strings.Contains(first, `"state":"free"`) {
		t.Fatalf("initial advice = %d %s", status, first)
	}
	served := decodeRecommendation(t, status, first)
	explained := w.MustRun(t, fw.BaseURL(), marketFixtureNow, "explain", "554", "--json",
		"--user", recUserA, "--character", character, "--recommendation-id", strconv.FormatInt(served.RecommendationID, 10),
		"--gold", "1000000", "--slots", "4", "--members", "--f2p-world=false")
	var report explainJSON
	if err := json.Unmarshal([]byte(explained.Stdout), &report); err != nil {
		t.Fatal(err)
	}
	if report.Context.Saved == nil || report.Context.Saved.AccessDecision["state"] != "free" {
		t.Fatalf("explain saved access decision = %+v", report.Context.Saved)
	}
	const quoteQuery = "horizon=480&gold=1000000&slots=4&active_offers=[]"
	status, quoted, _ := getQuotePath(t, a, proc.BaseURL, path+"/quote/561?"+quoteQuery, "")
	if status != http.StatusOK || !strings.Contains(quoted, `"state":"free"`) {
		t.Fatalf("initial Quote = %d %s", status, quoted)
	}

	unknown := "/api/characters/00000000-0000-4000-8000-000000000000"
	foreignRec := recommendationsCall{client: b, baseURL: proc.BaseURL, path: path + "/recommendations", body: body, key: newIdempotencyKey(t)}
	status, foreign, _ := foreignRec.send(t)
	foreignRec.path = unknown + "/recommendations"
	unknownStatus, absent, _ := foreignRec.send(t)
	if status != http.StatusNotFound || unknownStatus != status || foreign != absent {
		t.Errorf("foreign/unknown Recommendation = %d %s / %d %s", status, foreign, unknownStatus, absent)
	}
	status, foreign, _ = getQuotePath(t, b, proc.BaseURL, path+"/quote/561?"+quoteQuery, "")
	unknownStatus, absent, _ = getQuotePath(t, b, proc.BaseURL, unknown+"/quote/561?"+quoteQuery, "")
	if status != http.StatusNotFound || unknownStatus != status || foreign != absent {
		t.Errorf("foreign/unknown Quote = %d %s / %d %s", status, foreign, unknownStatus, absent)
	}

	req, err := http.NewRequest(http.MethodDelete, proc.BaseURL+path+"/assignment", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-CSRF-Token", e2eCSRFToken(t, a, proc.BaseURL))
	req.Header.Set("Referer", proc.BaseURL+"/account")
	resp, err := a.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if raw := readAndClose(t, resp); resp.StatusCode != http.StatusOK {
		t.Fatalf("release = %d %s", resp.StatusCode, raw)
	}

	status, replay, _ := call.send(t)
	if status != http.StatusForbidden || !strings.Contains(replay, `"code":"character_inactive"`) || replay == first {
		t.Errorf("replay after release = %d %s", status, replay)
	}
	status, cached, _ := getQuotePath(t, a, proc.BaseURL, path+"/quote/561?"+quoteQuery, "")
	if status != http.StatusForbidden || !strings.Contains(cached, `"code":"character_inactive"`) {
		t.Errorf("cached Quote after release = %d %s", status, cached)
	}

	token := issuePluginBearerFrom(t, proc, a, pluginBearerRequest{email: recEmailA})
	parent := e2eParent("late-buy", "BUYING", 0, map[string]any{"posted_at_ms": 100, "slot": 1})
	status, evidence := pluginCall(t, proc.BaseURL, token, http.MethodPost, path+"/offer-observations",
		e2eObservationBatch("late-batch", []map[string]any{parent}, e2eObservation("late-event", "late-buy", 0, 100, 0, "BUYING", "posted")))
	if status != http.StatusOK || !strings.Contains(evidence, `"late-event"`) {
		t.Errorf("queued evidence after release = %d %s", status, evidence)
	}
	historyResponse, err := a.Get(proc.BaseURL + path + "/offers")
	if err != nil {
		t.Fatal(err)
	}
	history := readAndClose(t, historyResponse)
	if historyResponse.StatusCode != http.StatusOK || !strings.Contains(history, `"late-buy"`) {
		t.Errorf("linked Portfolio after release = %d %s", historyResponse.StatusCode, history)
	}
}
