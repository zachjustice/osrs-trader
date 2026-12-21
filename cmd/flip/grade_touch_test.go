package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/backtest"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/grade"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

const touchBase = int64(1700 * 3600)

// seedThinAfterDecision writes 48h of dense 5m buckets for one item whose
// spread the strategy trades, at full volume up to decisionTS and at two
// units a bucket after it: every later bucket still touches both prices, but
// the fill walker can only take a fraction of an order sized on the history.
func seedThinAfterDecision(t *testing.T, decisionTS int64) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "market.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for b := int64(0); b < 48*12; b++ {
		ts := touchBase + b*300
		low := 1000 + int64(25*math.Sin(2*math.Pi*float64(b)/5))
		high := low + 90
		volume := int64(300)
		if ts > decisionTS {
			volume = 2
		}
		if _, err := st.InsertWindow(ts, map[int64]store.Row{1: {AvgHighPrice: &high, AvgLowPrice: &low,
			HighPriceVolume: volume, LowPriceVolume: volume}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `[{"id":1,"name":"one","limit":5000,"members":false}]`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("FLIP_API_BASE", server.URL)
	return path
}

// TestGradeTouchDiagnosticIsNotReplaySoldProfit grades the trade a replay
// made, at the replay's own prices, quantity and decision time, over the same
// buckets. Both prices touch, but the market after the decision is too thin
// to fill the order, so grade's touch diagnostic -- the whole quantity at the
// quoted margin -- is not the replay's sold profit, and each output names its
// figure for what it is.
func TestGradeTouchDiagnosticIsNotReplaySoldProfit(t *testing.T) {
	decisionTS := touchBase + 26*3600
	cfg := config.Default()
	cfg.DBPath = seedThinAfterDecision(t, decisionTS)
	cfg.CacheDir = t.TempDir()
	cfg.HorizonHours, cfg.SellWindowHours = 1, 1
	cfg.MinProfitPerSlot, cfg.MinNetMargin = 100, 0

	res, err := backtest.Run(context.Background(), &cfg, backtest.Options{
		Source: backtest.SourceDB, ItemIDs: []int64{1}, RankByScore: true, Trace: true,
		Schedule: &backtest.Schedule{Decisions: []int64{decisionTS}, CutoffTS: decisionTS + 3*3600},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Trace) != 1 || len(res.Items) != 1 {
		t.Fatalf("want the replay's one trade, got trace %+v items %+v", res.Trace, res.Items)
	}
	trade, item := res.Trace[0], res.Items[0]
	if trade.Bought == 0 || trade.Sold == 0 || trade.Sold >= item.Ordered {
		t.Fatalf("fixture must fill part of the order and sell part of it: ordered %d bought %d sold %d",
			item.Ordered, trade.Bought, trade.Sold)
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.LoadItemSeries(1, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sellWindowH := cfg.SellWindowHours
	g := grade.GradeSuggestion(journal.Suggestion{
		ItemID: 1, Name: trade.ItemName, BuyPrice: int64(trade.Buy), SellPrice: int64(trade.Sell),
		Qty: int64(item.Ordered), NetUnit: trade.NetUnit, HorizonHours: cfg.HorizonHours, SellWindowHours: &sellWindowH,
	}, decisionTS*1000, rows)
	if g.Status != grade.StatusFilled {
		t.Fatalf("both prices touch, so grade must call it filled; got %s", g.Status)
	}

	sold := res.Economics.SoldProfitGP
	if want := trade.NetUnit * float64(item.Ordered); g.TouchImputedProfit != want {
		t.Fatalf("touch diagnostic = %v, want the whole quantity at the quoted margin %v", g.TouchImputedProfit, want)
	}
	if sold != trade.PnL || g.TouchImputedProfit <= sold {
		t.Fatalf("replay sold %d of %d units for %v; the touch diagnostic %v must exceed it",
			trade.Sold, item.Ordered, sold, g.TouchImputedProfit)
	}

	gradeJSON := marshalKeys(t, gradedRowToJSON(g))
	if gradeJSON["touch_imputed_profit"] != math.Round(g.TouchImputedProfit) {
		t.Errorf("grade row touch_imputed_profit = %v, want %v", gradeJSON["touch_imputed_profit"], g.TouchImputedProfit)
	}
	for key := range gradeJSON {
		if strings.Contains(key, "realized_profit") || strings.Contains(key, "sold") {
			t.Errorf("grade row names a profit %q, but grade reports only a touch diagnostic", key)
		}
	}
	econ := marshalKeys(t, res.Economics)
	if econ["sold_profit_gp"] != sold {
		t.Errorf("replay economics sold_profit_gp = %v, want %v", econ["sold_profit_gp"], sold)
	}
	for key := range econ {
		if strings.Contains(key, "touch") {
			t.Errorf("replay economics names %q, but it reports sold units, not touches", key)
		}
	}
}

func marshalKeys(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
