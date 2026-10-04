package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
)

type marketOnlyHooks struct{ liveCalls atomic.Int64 }

func (h *marketOnlyHooks) RunPipelineTiers(ctx context.Context, tiers []int) (map[int]*snapshot.Snapshot, error) {
	return (tierHooks{}).RunPipelineTiers(ctx, tiers)
}
func (h *marketOnlyHooks) LiveRemaining(ctx context.Context, u *journal.UserJournal) (int64, int, LiveRemainingSummary, error) {
	h.liveCalls.Add(1)
	return (tierHooks{}).LiveRemaining(ctx, u)
}
func (h *marketOnlyHooks) EvaluateItem(ctx context.Context, query string, tier int) (*evaluate.Evaluation, error) {
	return (tierHooks{}).EvaluateItem(ctx, query, tier)
}

func TestOfferUploadDoesNotRecomputeMarketSnapshot(t *testing.T) {
	cfg := config.Default()
	hooks := &marketOnlyHooks{}
	s := newTestServer(t, hooks, &cfg)
	if err := s.RunPipelineTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := s.snapshots.View().Generation()
	payload := `[{"id":561,"name":"Nature rune","offer":{"uuid":"uploaded","b":true,"p":145,"cQIT":0,"tQIT":100,"st":"BUYING","t":1000000}}]`
	rr := httptest.NewRecorder()
	s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/offers", strings.NewReader(payload)))
	if rr.Code != 200 {
		t.Fatalf("offer upload = %d: %s", rr.Code, rr.Body.String())
	}
	if calls := hooks.liveCalls.Load(); calls != 0 {
		t.Fatalf("upload or tick recomputed budget %d times", calls)
	}
	if got := s.snapshots.View().Generation(); got != before {
		t.Fatalf("upload changed snapshot generation %d to %d", before, got)
	}
}

func TestInsecureLocalHandlerRestoresLegacyRecommendations(t *testing.T) {
	s, cfg := tieredServer(t)
	seedLocalPreferences(t, s)
	rr := httptest.NewRecorder()
	path := "/api/recommendations?gold=50000000&horizon=" + strconv.Itoa(cfg.DefaultTradeHorizonMinutes)
	s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))

	if rr.Code != http.StatusOK {
		t.Fatalf("GET legacy recommendations = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	response := decode[liveShortlistState](t, rr.Body.Bytes())
	if len(response.Items) != 1 {
		t.Fatalf("legacy recommendations returned %d items, want 1: %+v", len(response.Items), response.Items)
	}
	if got, want := response.Items[0].ItemID, tierItems[cfg.DefaultTradeHorizonMinutes]; got != want {
		t.Errorf("legacy recommendation item = %d, want %d", got, want)
	}
}

func TestConcurrentLocalRequestsShareOneRunPerGenerationAndTier(t *testing.T) {
	s, cfg := tieredServer(t)
	seedLocalPreferences(t, s)
	path := "/api/recommendations?gold=50000000&horizon=" + strconv.Itoa(cfg.DefaultTradeHorizonMinutes)
	const callers = 12
	ids := make(chan int64, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rr := httptest.NewRecorder()
			s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
			if rr.Code != 200 {
				t.Errorf("request = %d: %s", rr.Code, rr.Body.String())
				return
			}
			ids <- *decode[liveShortlistState](t, rr.Body.Bytes()).RecommendationID
		}()
	}
	wg.Wait()
	close(ids)
	var first int64
	for id := range ids {
		if first == 0 {
			first = id
		}
		if id != first {
			t.Errorf("one generation returned run ids %d and %d", first, id)
		}
	}
	runs, err := ownerOf(t, s.journalPath).AllRecommendations()
	if err != nil || len(runs) != 1 {
		t.Fatalf("Recommendations = %d (%v), want one", len(runs), err)
	}
	if err := s.RunPipelineTick(context.Background()); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	if rr.Code != 200 {
		t.Fatalf("new generation = %d: %s", rr.Code, rr.Body.String())
	}
	if id := *decode[liveShortlistState](t, rr.Body.Bytes()).RecommendationID; id == first {
		t.Fatalf("new generation reused run id %d", id)
	}
}

func TestLocalRecommendationsUseStoredPersonalPreferences(t *testing.T) {
	s, cfg := tieredServer(t)
	seedLocalPreferences(t, s)
	itemID := tierItems[cfg.DefaultTradeHorizonMinutes]
	db := openJournalFile(t, s.journalPath)
	if _, err := db.Exec(`UPDATE user_preferences SET blacklist_ids_json = ? WHERE user_id = ?`,
		"["+strconv.FormatInt(itemID, 10)+"]", string(testOwnerID)); err != nil {
		t.Fatal(err)
	}
	path := "/api/recommendations?gold=50000000&horizon=" + strconv.Itoa(cfg.DefaultTradeHorizonMinutes)
	rr := httptest.NewRecorder()
	s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	if rr.Code != 200 {
		t.Fatalf("local Recommendation = %d: %s", rr.Code, rr.Body.String())
	}
	response := decode[liveShortlistState](t, rr.Body.Bytes())
	if len(response.Items) != 0 {
		t.Fatalf("blacklisted item in local Recommendation: %+v", response.Items)
	}
	if response.RecommendationID == nil {
		t.Fatal("request did not save its empty Recommendation")
	}
}

func seedLocalPreferences(t *testing.T, s *Server) {
	t.Helper()
	blacklist, err := json.Marshal(s.cfg.BlacklistIDs)
	if err != nil {
		t.Fatal(err)
	}
	if string(blacklist) == "null" {
		blacklist = []byte("[]")
	}
	member := 0
	if s.cfg.Members {
		member = 1
	}
	db := openJournalFile(t, s.journalPath)
	_, err = db.Exec(`INSERT INTO user_preferences
	 (user_id, version, default_horizon_minutes, members, blacklist_ids_json,
	 min_profit_per_slot, min_net_margin, display_json, notifications_json, updated_at_ms)
	 VALUES (?, 1, ?, ?, ?, ?, ?, '{"theme":"system","timezone":"UTC"}', '{"fills":false,"sound":false}', 1)`,
		string(testOwnerID), s.cfg.DefaultTradeHorizonMinutes, member, string(blacklist), s.cfg.MinProfitPerSlot, s.cfg.MinNetMargin)
	if err != nil {
		t.Fatal(err)
	}
}

func TestInsecureLocalHandlerInjectsConfiguredPrincipal(t *testing.T) {
	s := newTestServer(t, nil, nil)
	rr := httptest.NewRecorder()
	s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/last-buy/561", nil))

	if rr.Code != http.StatusOK {
		t.Fatalf("GET last buy through local handler = %d, want 200: %s", rr.Code, rr.Body.String())
	}
}

func TestInsecureLocalHandlerServesItsOwnQuote(t *testing.T) {
	ev := makeEval(561, "Nature rune", 18000, 145, 149, 11929)
	hooks := &fakeHooks{
		evals:          map[string]*evaluate.Evaluation{"561": &ev},
		remainingGold:  100_000,
		remainingSlots: 8,
		summary:        LiveRemainingSummary{RecentBuys: map[int64]int64{}},
	}
	cfg := config.Default()
	cfg.MinProfitPerSlot = 0
	s := newTestServer(t, hooks, &cfg)
	seedLocalPreferences(t, s)
	rr := httptest.NewRecorder()
	path := "/api/quote/561?horizon=" + strconv.Itoa(cfg.DefaultTradeHorizonMinutes)
	s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET local quote = %d, want 200: %s", rr.Code, rr.Body.String())
	}
	for _, key := range []string{"item_id", "live_capped", "remaining_gold", "remaining_slots", "open_offers", "remaining_buy_limit"} {
		if _, ok := decode[map[string]any](t, rr.Body.Bytes())[key]; !ok {
			t.Errorf("local quote is missing %q: %s", key, rr.Body.String())
		}
	}

	rr = httptest.NewRecorder()
	s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/quote/561", nil))
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("local quote without horizon = %d, want 422: %s", rr.Code, rr.Body.String())
	}
}

// decisionBody builds a well-formed local-mode POST /api/decisions payload.
func decisionBody(runID, itemID int64, action string, buy, sell, qty int64, netUnit float64) map[string]any {
	return map[string]any{
		"run_id": runID, "item_id": itemID, "action": action,
		"buy": buy, "sell": sell, "qty": qty, "net_unit": netUnit,
	}
}

func TestInsecureLocalHandlerServesItsOwnDecisions(t *testing.T) {
	s := newTestServer(t, nil, nil)
	runID := seedRun(t, s)
	owner := ownerOf(t, s.journalPath)

	body := decisionBody(runID, 561, "accept", 145, 149, 1000, 3.5)
	body["decision_id"] = "plugin-1"
	raw, _ := json.Marshal(body)
	for i, want := range []string{`{"recorded":true}`, `{"recorded":false}`} {
		rr := httptest.NewRecorder()
		s.InsecureLocalHandler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/decisions", newBodyReader(raw)))
		if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != want {
			t.Fatalf("attempt %d = %d: %s, want 200 %s", i+1, rr.Code, rr.Body.String(), want)
		}
	}
	decisions, err := owner.AllDecisions()
	if err != nil || len(decisions) != 1 || decisions[0].DecidedAtMs <= 0 {
		t.Fatalf("decisions = %+v (%v), want one server-stamped row", decisions, err)
	}
}

// The production route registry never routes to a local-mode handler: neither
// the policy-free Handler() nor SecureHandler() serves the shortlist.
func TestLocalModeRecommendationsAreNotInTheProductionRegistry(t *testing.T) {
	s, cfg := tieredServer(t)
	path := "/api/recommendations?gold=50000000&horizon=" + strconv.Itoa(cfg.DefaultTradeHorizonMinutes)
	for name, h := range map[string]http.Handler{"Handler": s.Handler(), "SecureHandler": s.SecureHandler()} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		if rr.Code == http.StatusOK || strings.Contains(rr.Body.String(), `"items"`) {
			t.Errorf("%s served GET /api/recommendations = %d: %s", name, rr.Code, rr.Body.String())
		}
	}
}
