package e2e

// GET /health against the compiled HTTPS server: the public body for
// anyone, administrator detail for an administrator Browser only, 503 while
// the scheduler cannot publish usable Market Snapshots, and no market fetch
// caused by probing.

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness"
)

type e2eHealth struct {
	status int
	body   map[string]any
}

func getHealth(t *testing.T, client *http.Client, baseURL, query string, header map[string]string) e2eHealth {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/health"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	raw := readAndClose(t, resp)
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("GET /health%s Cache-Control = %q, want no-store", query, got)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("GET /health%s = %d, not JSON: %s", query, resp.StatusCode, raw)
	}
	return e2eHealth{status: resp.StatusCode, body: body}
}

func (h e2eHealth) isPublic() bool {
	return slices.Equal(e2eSortedKeys(h.body), []string{"db", "http"}) && h.body["http"] == "ok" && h.body["db"] == "ok"
}

func waitForHealth(t *testing.T, client *http.Client, baseURL string, status int) e2eHealth {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		h := getHealth(t, client, baseURL, "", nil)
		if h.status == status {
			return h
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET /health stayed %d %v, want %d", h.status, h.body, status)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestWebHealthReportsPublicAndAdministratorBodies(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	fw := harness.NewFakeWiki(t, "testdata/wiki")
	proc := startRecommendationsWeb(t, w, fw.BaseURL())

	anon := independentWebClient(t)
	if h := waitForHealth(t, anon, proc.BaseURL, http.StatusOK); !h.isPublic() {
		t.Errorf("anonymous GET /health = %v, want exactly http and db ok", h.body)
	}
	fetched := fw.Requests()

	user := loggedInClient(t, proc, recEmailA)
	pending := loggedInClient(t, proc, recEmailP)
	admin := loggedInClient(t, proc, recEmailAdm)
	for name, probe := range map[string]e2eHealth{
		"non-administrator":          getHealth(t, user, proc.BaseURL, "", nil),
		"pending":                    getHealth(t, pending, proc.BaseURL, "", nil),
		"bearer":                     getHealth(t, anon, proc.BaseURL, "", map[string]string{"Authorization": "Bearer not-a-token"}),
		"bearer beside admin cookie": getHealth(t, admin, proc.BaseURL, "", map[string]string{"Authorization": "Bearer not-a-token"}),
	} {
		if probe.status != http.StatusOK || !probe.isPublic() {
			t.Errorf("%s: GET /health = %d %v, want 200 with the public body", name, probe.status, probe.body)
		}
	}

	h := getHealth(t, admin, proc.BaseURL, "", nil)
	detail, _ := h.body["admin"].(map[string]any)
	if h.status != http.StatusOK || h.body["http"] != "ok" || h.body["db"] != "ok" || detail == nil {
		t.Fatalf("administrator GET /health = %d %v, want 200 with admin detail", h.status, h.body)
	}
	if detail["scheduler"] != "ok" || detail["market"] != "ok" || detail["mail_configured"] != false {
		t.Errorf("administrator detail = %v, want scheduler and market ok, mail unconfigured", detail)
	}
	if got := detail["last_scored_at_ms"]; got != float64(int64(marketFixtureNow*1000)) {
		t.Errorf("last_scored_at_ms = %v, want the fixture clock %d", got, int64(marketFixtureNow*1000))
	}
	started, startedOK := detail["tick_started_at_ms"].(float64)
	completed, completedOK := detail["tick_completed_at_ms"].(float64)
	if !startedOK || !completedOK || started <= 0 || completed < started {
		t.Errorf("administrator tick timing = %v, want completed wall time after start", detail)
	}
	if observed, ok := detail["latest_market_at_ms"].(float64); !ok || observed <= 0 || observed > marketFixtureNow*1000 {
		t.Errorf("latest_market_at_ms = %v, want a market trade time no later than the fixture clock", detail["latest_market_at_ms"])
	}

	if q := getHealth(t, anon, proc.BaseURL, "?verbose=1", nil); q.status != http.StatusUnprocessableEntity {
		t.Errorf("GET /health?verbose=1 = %d %v, want 422", q.status, q.body)
	}
	if got := fw.Requests(); got != fetched {
		t.Errorf("market API requests = %d after the tick's %d; probing must fetch nothing", got, fetched)
	}
}

// With the market unreachable no tick publishes, so health is unavailable
// to everyone, and only the administrator learns which component failed.
func TestWebHealthIsUnavailableWhileTheSchedulerFails(t *testing.T) {
	t.Parallel()
	w := seedRecommendationsWorkdir(t)
	proc := w.StartWeb(t, nil)
	anon := independentWebClient(t)
	admin := loggedInClient(t, proc, recEmailAdm)

	deadline := time.Now().Add(20 * time.Second)
	for {
		h := getHealth(t, admin, proc.BaseURL, "", nil)
		detail, _ := h.body["admin"].(map[string]any)
		if detail != nil && detail["scheduler"] == "failing" {
			if h.status != http.StatusServiceUnavailable || h.body["db"] != "ok" ||
				!strings.HasPrefix(detail["market"].(string), "scheduler_error") || detail["last_scored_at_ms"] != nil {
				t.Errorf("administrator GET /health = %d %v, want 503 naming the failing scheduler", h.status, h.body)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the scheduler never reported its failed tick: %d %v", h.status, h.body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if h := getHealth(t, anon, proc.BaseURL, "", nil); h.status != http.StatusServiceUnavailable || !h.isPublic() {
		t.Errorf("anonymous GET /health = %d %v, want 503 with only the public body", h.status, h.body)
	}
}
