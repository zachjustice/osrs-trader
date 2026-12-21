package grade

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

const eps = 1e-9

func almostEqual(a, b, e float64) bool {
	if math.IsNaN(a) && math.IsNaN(b) {
		return true
	}
	if a == b {
		return true
	}
	diff := math.Abs(a - b)
	if diff < e {
		return true
	}
	scale := math.Max(math.Abs(a), math.Abs(b))
	return diff <= e*scale
}

func mustReadJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
}

// -- fixture shapes mirroring testdata/*.json --

type fixtureSug struct {
	RunTS           int64    `json:"run_ts"`
	ItemID          int64    `json:"item_id"`
	Name            string   `json:"name"`
	BuyPrice        int64    `json:"buy_price"`
	SellPrice       int64    `json:"sell_price"`
	Qty             int64    `json:"qty"`
	NetUnit         float64  `json:"net_unit"`
	EProfit         float64  `json:"e_profit"`
	PBuy            float64  `json:"p_buy"`
	PSell           float64  `json:"p_sell"`
	Q               float64  `json:"q"`
	HorizonHours    float64  `json:"horizon_hours"`
	SellWindowHours *float64 `json:"sell_window_hours"`
	ExpectedHoldH   *float64 `json:"expected_hold_h"`
}

// fixtureRecommendationID is the opaque identity these in-memory fixture suggestions
// carry. It is deliberately NOT derived from RunTS: the legacy run_ts fixture field is the Recommendation's
// event time and reaches GradeSuggestion as its own explicit
// recommendationCreatedAtMs argument, and deriving one from the other here would
// rebuild, in the tests that pin the separation, exactly the conflation the
// owned schema removed.
const fixtureRecommendationID int64 = 7

func (s fixtureSug) toSuggestion() journal.Suggestion {
	return journal.Suggestion{
		RecommendationID: fixtureRecommendationID, ItemID: s.ItemID, Name: s.Name,
		BuyPrice: s.BuyPrice, SellPrice: s.SellPrice, Qty: s.Qty,
		NetUnit: s.NetUnit, EProfit: s.EProfit, PBuy: s.PBuy, PSell: s.PSell,
		Q: s.Q, HorizonHours: s.HorizonHours,
		SellWindowHours: s.SellWindowHours, ExpectedHoldH: s.ExpectedHoldH,
	}
}

type fixtureRow struct {
	Timestamp       int64    `json:"timestamp"`
	AvgLowPrice     *float64 `json:"avgLowPrice"`
	AvgHighPrice    *float64 `json:"avgHighPrice"`
	LowPriceVolume  float64  `json:"lowPriceVolume"`
	HighPriceVolume float64  `json:"highPriceVolume"`
}

func (r fixtureRow) toSeriesPoint() store.SeriesPoint {
	p := store.SeriesPoint{
		Timestamp:       r.Timestamp,
		HighPriceVolume: int64(r.HighPriceVolume),
		LowPriceVolume:  int64(r.LowPriceVolume),
	}
	if r.AvgLowPrice != nil {
		v := int64(*r.AvgLowPrice)
		p.AvgLowPrice = &v
	}
	if r.AvgHighPrice != nil {
		v := int64(*r.AvgHighPrice)
		p.AvgHighPrice = &v
	}
	return p
}

type gradedWant struct {
	Status             string  `json:"status"`
	BuyTouchTS         *int64  `json:"buy_touch_ts"`
	SellTouchTS        *int64  `json:"sell_touch_ts"`
	TouchImputedProfit float64 `json:"touch_imputed_profit"`
	Coverage           float64 `json:"coverage"`
}

func assertOptInt64Eq(t *testing.T, label string, got, want *int64) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Errorf("%s: nil-ness mismatch: got %v want %v", label, got, want)
		return
	}
	if got != nil && *got != *want {
		t.Errorf("%s: got %d want %d", label, *got, *want)
	}
}

// -- 1. grade_suggestion ------------------------------------------

func TestGradeSuggestion(t *testing.T) {
	var fixture struct {
		BucketSeconds int64 `json:"bucket_seconds"`
		Cases         []struct {
			Name       string       `json:"name"`
			Sug        fixtureSug   `json:"sug"`
			SeriesRows []fixtureRow `json:"series_rows"`
			Want       gradedWant   `json:"want"`
		} `json:"cases"`
	}
	mustReadJSON(t, filepath.Join("testdata", "grade_suggestion.json"), &fixture)
	if fixture.BucketSeconds != store.BucketSeconds {
		t.Fatalf("fixture bucket_seconds=%d != store.BucketSeconds=%d", fixture.BucketSeconds, store.BucketSeconds)
	}

	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			rows := make([]store.SeriesPoint, len(c.SeriesRows))
			for i, r := range c.SeriesRows {
				rows[i] = r.toSeriesPoint()
			}
			// The legacy run_ts fixture field is the Recommendation's creation time in unix
			// SECONDS, the unit the market series is in; the repository
			// stores and this function takes milliseconds.
			got := GradeSuggestion(c.Sug.toSuggestion(), c.Sug.RunTS*1000, rows)
			if string(got.Status) != c.Want.Status {
				t.Errorf("status: got %q want %q", got.Status, c.Want.Status)
			}
			assertOptInt64Eq(t, "buy_touch_ts", got.BuyTouchTS, c.Want.BuyTouchTS)
			assertOptInt64Eq(t, "sell_touch_ts", got.SellTouchTS, c.Want.SellTouchTS)
			if !almostEqual(got.TouchImputedProfit, c.Want.TouchImputedProfit, eps) {
				t.Errorf("touch_imputed_profit: got %v want %v", got.TouchImputedProfit, c.Want.TouchImputedProfit)
			}
			if !almostEqual(got.Coverage, c.Want.Coverage, 1e-6) {
				t.Errorf("coverage: got %v want %v", got.Coverage, c.Want.Coverage)
			}
		})
	}
}

// -- 2. calibration_summary ----------------------------------------

type summaryWant struct {
	N                  int      `json:"n"`
	NoData             *int     `json:"no_data"`
	PredPBuy           *float64 `json:"pred_p_buy"`
	RealPBuy           *float64 `json:"real_p_buy"`
	PredPSell          *float64 `json:"pred_p_sell"`
	RealPSell          *float64 `json:"real_p_sell"`
	ExpectedProfit     *float64 `json:"expected_profit"`
	TouchImputedProfit *float64 `json:"touch_imputed_profit"`
	PredHoldH          *float64 `json:"pred_hold_h"`
	RealHoldH          *float64 `json:"real_hold_h"`
	PredBuyWaitH       *float64 `json:"pred_buy_wait_h"`
	RealBuyWaitH       *float64 `json:"real_buy_wait_h"`
}

func assertOptFloatEq(t *testing.T, label string, got *float64, want *float64) {
	t.Helper()
	if (got == nil) != (want == nil) {
		t.Errorf("%s: nil-ness mismatch: got %v want %v", label, got, want)
		return
	}
	if got != nil && !almostEqual(*got, *want, 1e-6) {
		t.Errorf("%s: got %v want %v", label, *got, *want)
	}
}

func TestCalibrationSummarize(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name string      `json:"name"`
			Want summaryWant `json:"want"`
		} `json:"cases"`
	}
	mustReadJSON(t, filepath.Join("testdata", "calibration_summary.json"), &fixture)

	buildMixed := func() []GradedSuggestion {
		fh1, fh2 := 1.0, 2.0
		return []GradedSuggestion{
			mkGraded(1, 0.9, 0.8, 100.0, &fh1, StatusFilled, ptr(int64(0)), ptr(int64(600)), 50.0, 1.0),
			mkGraded(2, 0.7, 0.6, 200.0, &fh2, StatusFilled, ptr(int64(0)), ptr(int64(1800)), 80.0, 1.0),
			mkGraded(3, 0.5, 0.5, 300.0, nil, StatusBuyOnly, ptr(int64(0)), nil, -20.0, 0.9),
			mkGraded(4, 0.3, 0.3, 10.0, nil, StatusNoFill, nil, nil, 0.0, 0.95),
			mkGraded(5, 0.6, 0.6, 999.0, nil, StatusNoData, nil, nil, 0.0, 0.1),
		}
	}
	buildAllNoData := func() []GradedSuggestion {
		return []GradedSuggestion{mkGraded(9, 0, 0, 0, nil, StatusNoData, nil, nil, 0.0, 0.2)}
	}
	buildNoBuyFills := func() []GradedSuggestion {
		return []GradedSuggestion{mkGraded(10, 0.5, 0.5, 5.0, nil, StatusNoFill, nil, nil, 0.0, 1.0)}
	}
	// buildBuyWaits exercises the buy-leg calibration specifically: every
	// row's Recommendation was created at unix second 1000, so the realized wait is
	// just (buy_touch-1000) in hours. It pins the population rule -- a buy_only row DOES count
	// (its buy was dated), a no_fill row does NOT (there is no wait to
	// measure), so row 4's journaled 0.5h prediction must never reach the
	// median -- and the pre-v4 NULL on row 3, which drops out of the
	// predicted median while its realized wait still counts.
	buildBuyWaits := func() []GradedSuggestion {
		hA, hB := 0.25, 0.5
		wA, wB, wD := 0.0833, 0.25, 0.5
		mk := func(itemID int64, pBuy, pSell, eProfit float64, holdH *float64, status Status,
			buyTS, sellTS *int64, realized, coverage float64, wait *float64) GradedSuggestion {
			return GradedSuggestion{
				Sug: journal.Suggestion{
					RecommendationID: 1, ItemID: itemID, PBuy: pBuy, PSell: pSell, EProfit: eProfit,
					ExpectedHoldH: holdH, ExpectedBuyWaitH: wait,
				},
				RecommendationCreatedAtMs: 1_000_000,
				Status:                    status, BuyTouchTS: buyTS, SellTouchTS: sellTS,
				TouchImputedProfit: realized, Coverage: coverage,
			}
		}
		return []GradedSuggestion{
			mk(1, 0.8, 0.8, 100.0, &hA, StatusFilled, ptr(int64(1300)), ptr(int64(2200)), 60.0, 1.0, &wA),
			mk(2, 0.6, 0.6, 200.0, &hB, StatusFilled, ptr(int64(2800)), ptr(int64(4600)), 100.0, 1.0, &wB),
			mk(3, 0.4, 0.4, 300.0, nil, StatusBuyOnly, ptr(int64(4600)), nil, -50.0, 0.9, nil),
			mk(4, 0.2, 0.2, 10.0, nil, StatusNoFill, nil, nil, 0.0, 0.95, &wD),
		}
	}

	for _, c := range fixture.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var rows []GradedSuggestion
			switch c.Name {
			case "empty":
				rows = nil
			case "mixed_statuses":
				rows = buildMixed()
			case "all_no_data":
				rows = buildAllNoData()
			case "no_buy_fills":
				rows = buildNoBuyFills()
			case "buy_wait_calibration":
				rows = buildBuyWaits()
			default:
				t.Fatalf("unknown fixture case %q", c.Name)
			}
			got := CalibrationSummarize(rows)
			if got.N != c.Want.N {
				t.Errorf("n: got %d want %d", got.N, c.Want.N)
			}
			if c.Want.NoData != nil && got.NoData != *c.Want.NoData {
				t.Errorf("no_data: got %d want %d", got.NoData, *c.Want.NoData)
			}
			if c.Want.PredPBuy != nil {
				assertOptFloatEq(t, "pred_p_buy", &got.PredPBuy, c.Want.PredPBuy)
			}
			if c.Want.RealPBuy != nil {
				assertOptFloatEq(t, "real_p_buy", &got.RealPBuy, c.Want.RealPBuy)
			}
			if c.Want.PredPSell != nil {
				assertOptFloatEq(t, "pred_p_sell", &got.PredPSell, c.Want.PredPSell)
			}
			if c.Want.RealPSell != nil {
				assertOptFloatEq(t, "real_p_sell", &got.RealPSell, c.Want.RealPSell)
			}
			if c.Want.ExpectedProfit != nil {
				assertOptFloatEq(t, "expected_profit", &got.ExpectedProfit, c.Want.ExpectedProfit)
			}
			if c.Want.TouchImputedProfit != nil {
				assertOptFloatEq(t, "touch_imputed_profit", &got.TouchImputedProfit, c.Want.TouchImputedProfit)
			}
			assertOptFloatEq(t, "pred_hold_h", got.PredHoldH, c.Want.PredHoldH)
			assertOptFloatEq(t, "real_hold_h", got.RealHoldH, c.Want.RealHoldH)
			assertOptFloatEq(t, "pred_buy_wait_h", got.PredBuyWaitH, c.Want.PredBuyWaitH)
			assertOptFloatEq(t, "real_buy_wait_h", got.RealBuyWaitH, c.Want.RealBuyWaitH)
		})
	}
}

func ptr(v int64) *int64 { return &v }

func mkGraded(itemID int64, pBuy, pSell, eProfit float64, expectedHoldH *float64,
	status Status, buyTouchTS, sellTouchTS *int64, realizedProfit, coverage float64) GradedSuggestion {
	return GradedSuggestion{
		Sug: journal.Suggestion{
			ItemID: itemID, PBuy: pBuy, PSell: pSell, EProfit: eProfit,
			ExpectedHoldH: expectedHoldH,
		},
		Status:             status,
		BuyTouchTS:         buyTouchTS,
		SellTouchTS:        sellTouchTS,
		TouchImputedProfit: realizedProfit,
		Coverage:           coverage,
	}
}

// -- 3. grade_all / calibration strata end-to-end -----------

// The fixture journal carries a single window (4h/4h... in fact 4h buy /
// 36h sell), so every row derives the SAME tier and the semantics strata
// keep exactly the aggregate values the frozen fixture pins. That is the
// point: adding the tier axis must not move a single number for a journal
// that only ever ran one tier.
func TestGradeAllAndCalibrationByStratum(t *testing.T) {
	var want struct {
		Now          int64 `json:"now"`
		PendingCount int   `json:"pending_count"`
		Graded       []struct {
			RunTS  int64  `json:"run_ts"`
			ItemID int64  `json:"item_id"`
			Name   string `json:"name"`
			gradedWant
		} `json:"graded"`
		Calibration map[string]summaryWant `json:"calibration"`
	}
	mustReadJSON(t, filepath.Join("testdata", "grade_all.json"), &want)

	// Work on copies, never on the committed fixtures. journal.Open sets
	// _journal_mode=WAL, and WAL is recorded in the SQLite file header — so
	// merely opening a fixture rewrites it and leaves the tree dirty after a
	// test run. Copying keeps `go test` idempotent and keeps a stray fixture
	// edit out of the next commit.
	journalPath := copyFixture(t, filepath.Join("testdata", "journal_fixture.db"))
	marketPath := copyFixture(t, filepath.Join("testdata", "market_fixture.db"))

	cfg := pathsConfig(journalPath, marketPath)
	// See journalFixtureNote for what this fixture holds and how it was
	// produced; the legacy run_ts field in the expectations is each Recommendation's created_at_ms in
	// seconds, never its opaque id.
	owner := fixtureOwner(t, journalPath, cfg)
	graded, pending, err := GradeAll(cfg, owner, nil, float64(want.Now))
	if err != nil {
		t.Fatalf("GradeAll: %v", err)
	}
	if len(pending) != want.PendingCount {
		t.Errorf("pending count: got %d want %d", len(pending), want.PendingCount)
	}
	if len(graded) != len(want.Graded) {
		t.Fatalf("graded count: got %d want %d", len(graded), len(want.Graded))
	}

	// Sort both sides by (run_ts, item_id) for a stable comparison —
	// GradeAll's order follows LoadSuggestions (run_id ASC, e_profit DESC)
	// composed with map iteration over items, which Go does not guarantee;
	// compare as sets keyed by (run_ts, item_id) rather than by position.
	type key struct {
		runTS  int64
		itemID int64
	}
	gotByKey := map[key]GradedSuggestion{}
	for _, g := range graded {
		gotByKey[key{g.RecommendationCreatedAtMs / 1000, g.Sug.ItemID}] = g
	}
	var wantKeys []key
	for _, w := range want.Graded {
		wantKeys = append(wantKeys, key{w.RunTS, w.ItemID})
	}
	sort.Slice(wantKeys, func(i, j int) bool {
		if wantKeys[i].runTS != wantKeys[j].runTS {
			return wantKeys[i].runTS < wantKeys[j].runTS
		}
		return wantKeys[i].itemID < wantKeys[j].itemID
	})

	for _, w := range want.Graded {
		g, ok := gotByKey[key{w.RunTS, w.ItemID}]
		if !ok {
			t.Errorf("missing graded row for run_ts=%d item_id=%d (%s)", w.RunTS, w.ItemID, w.Name)
			continue
		}
		if string(g.Status) != w.Status {
			t.Errorf("item %d: status got %q want %q", w.ItemID, g.Status, w.Status)
		}
		assertOptInt64Eq(t, "buy_touch_ts", g.BuyTouchTS, w.BuyTouchTS)
		assertOptInt64Eq(t, "sell_touch_ts", g.SellTouchTS, w.SellTouchTS)
		if !almostEqual(g.TouchImputedProfit, w.TouchImputedProfit, eps) {
			t.Errorf("item %d: touch_imputed_profit got %v want %v", w.ItemID, g.TouchImputedProfit, w.TouchImputedProfit)
		}
		if !almostEqual(g.Coverage, w.Coverage, 1e-6) {
			t.Errorf("item %d: coverage got %v want %v", w.ItemID, g.Coverage, w.Coverage)
		}
	}

	byStratum, err := CalibrationByStratum(cfg, owner, graded)
	if err != nil {
		t.Fatalf("CalibrationByStratum: %v", err)
	}
	if len(byStratum) != len(want.Calibration) {
		t.Fatalf("calibration strata: got %d want %d", len(byStratum), len(want.Calibration))
	}
	for semStr, w := range want.Calibration {
		sem, err := strconv.ParseInt(semStr, 10, 64)
		if err != nil {
			t.Fatalf("parse semantics key %q: %v", semStr, err)
		}
		// horizon_hours = 4 on every fixture row -> tier 480.
		summ, ok := byStratum[CalibrationKey{Semantics: sem, TierMinutes: 480}]
		if !ok {
			t.Fatalf("missing calibration stratum for semantics=%d tier=480 (have %v)", sem, byStratum)
		}
		if summ.N != w.N {
			t.Errorf("semantics %d: n got %d want %d", sem, summ.N, w.N)
		}
		if w.NoData != nil && summ.NoData != *w.NoData {
			t.Errorf("semantics %d: no_data got %d want %d", sem, summ.NoData, *w.NoData)
		}
		if w.PredPBuy != nil && !almostEqual(summ.PredPBuy, *w.PredPBuy, 1e-6) {
			t.Errorf("semantics %d: pred_p_buy got %v want %v", sem, summ.PredPBuy, *w.PredPBuy)
		}
		if w.RealPBuy != nil && !almostEqual(summ.RealPBuy, *w.RealPBuy, 1e-6) {
			t.Errorf("semantics %d: real_p_buy got %v want %v", sem, summ.RealPBuy, *w.RealPBuy)
		}
		if w.PredPSell != nil && !almostEqual(summ.PredPSell, *w.PredPSell, 1e-6) {
			t.Errorf("semantics %d: pred_p_sell got %v want %v", sem, summ.PredPSell, *w.PredPSell)
		}
		if w.RealPSell != nil && !almostEqual(summ.RealPSell, *w.RealPSell, 1e-6) {
			t.Errorf("semantics %d: real_p_sell got %v want %v", sem, summ.RealPSell, *w.RealPSell)
		}
		if w.ExpectedProfit != nil && !almostEqual(summ.ExpectedProfit, *w.ExpectedProfit, eps) {
			t.Errorf("semantics %d: expected_profit got %v want %v", sem, summ.ExpectedProfit, *w.ExpectedProfit)
		}
		if w.TouchImputedProfit != nil && !almostEqual(summ.TouchImputedProfit, *w.TouchImputedProfit, eps) {
			t.Errorf("semantics %d: touch_imputed_profit got %v want %v", sem, summ.TouchImputedProfit, *w.TouchImputedProfit)
		}
		assertOptFloatEq(t, "pred_hold_h", summ.PredHoldH, w.PredHoldH)
		assertOptFloatEq(t, "real_hold_h", summ.RealHoldH, w.RealHoldH)
		assertOptFloatEq(t, "pred_buy_wait_h", summ.PredBuyWaitH, w.PredBuyWaitH)
		assertOptFloatEq(t, "real_buy_wait_h", summ.RealBuyWaitH, w.RealBuyWaitH)
	}
}

func TestDecisionCalibrationDedupCoverageAndConditionalTouches(t *testing.T) {
	jPath := filepath.Join(t.TempDir(), "journal.db")
	dbPath := filepath.Join(t.TempDir(), "market.db")
	_, u := newOwnedJournal(t, jPath)
	pBuy, pSell := 0.8, 0.6
	runID := recordRun(t, u, 1000, 7, map[string]any{"horizon_hours": 10.0 / 60, "sell_window_hours": 10.0 / 60},
		[]journal.Suggestion{{ItemID: 42, Name: "test", BuyPrice: 100, SellPrice: 110, PBuy: .9, PSell: .7, PBuyLCB: &pBuy, PSellLCB: &pSell, HorizonHours: 10.0 / 60}})
	offer := "offer-1"
	seedOffer(t, jPath, offer)
	decisionID := "skip-1"
	for _, d := range []journal.Decision{
		{DecidedAtMs: 1000000, RecommendationID: runID, ItemID: 42, Action: "accept", Buy: 100, Sell: 110, OfferUUID: &offer},
		{DecidedAtMs: 1000001, RecommendationID: runID, ItemID: 42, Action: "accept", Buy: 100, Sell: 110, OfferUUID: &offer},
		{DecidedAtMs: 1000002, RecommendationID: runID, ItemID: 42, Action: "skip", Buy: 100, Sell: 110, DecisionID: &decisionID},
		{DecidedAtMs: 1000003, RecommendationID: runID, ItemID: 42, Action: "skip", Buy: 100, Sell: 110, DecisionID: &decisionID},
	} {
		if err := mustTestPortfolio(t, u).InsertDecision(d); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	low, high := int64(100), int64(110)
	if _, err := st.InsertWindow(1200, map[int64]store.Row{42: {AvgLowPrice: &low, LowPriceVolume: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertWindow(1500, map[int64]store.Row{42: {}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertWindow(1800, map[int64]store.Row{42: {AvgHighPrice: &high, HighPriceVolume: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertWindow(2100, map[int64]store.Row{42: {}}); err != nil {
		t.Fatal(err)
	}
	// The decision is at t=1000, so the expected grid is 1200,1500 for buy
	// and 1800,2100 for sell. The 1200 buy and 1500 sell touches are real.
	got, err := DecisionCalibration(pathsConfig(jPath, dbPath), testPortfolioOwner(auth.UserID(testOwnerID)))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("cohorts = %d, want 2", len(got))
	}
	for _, action := range []string{"accept", "skip"} {
		// The Recommendation's config_json carries horizon_hours = 10/60 -> a 20-minute
		// tier, which is not a configured tier anywhere: a decision cohort
		// is keyed by the window it was actually taken under, never snapped.
		s := got[DecisionCalibrationKey{Semantics: 7, TierMinutes: 20, Action: action}]
		if s.N != 1 || s.NoData != 0 || s.BuyN != 1 || s.SellN != 1 {
			t.Errorf("%s summary = %+v", action, s)
		}
		if !almostEqual(s.BuyRealized, 1, eps) || !almostEqual(s.SellRealized, 1, eps) {
			t.Errorf("%s rates = %+v", action, s)
		}
	}
}

func TestDecisionCalibrationPeriodCoverageAndLinkedPopulations(t *testing.T) {
	jPath := filepath.Join(t.TempDir(), "journal.db")
	dbPath := filepath.Join(t.TempDir(), "market.db")
	_, u := newOwnedJournal(t, jPath)
	windowH := 10.0 / 60.0
	tierCfg := map[string]any{"horizon_hours": windowH, "sell_window_hours": windowH}
	oldRun := recordRun(t, u, 1000, 7, tierCfg, nil)
	pBuy, pSell := 0.8, 0.6
	currentRun := recordRun(t, u, 2000, 7, tierCfg, []journal.Suggestion{{
		ItemID: 42, Name: "linked", BuyPrice: 100, SellPrice: 110,
		Qty: 10, NetUnit: 8, PBuy: .9, PSell: .7, PBuyLCB: &pBuy, PSellLCB: &pSell,
		HorizonHours: windowH,
	}})
	offer := "unlinked-offer"
	seedOffer(t, jPath, offer)
	skipID := "one-skip"
	decisions := []journal.Decision{
		// This old row must be removed by the explicit period window.
		{DecidedAtMs: 1_000_000, RecommendationID: oldRun, ItemID: 43, Action: "skip", Buy: 100, Sell: 110},
		{DecidedAtMs: 2_000_000, RecommendationID: currentRun, ItemID: 42, Action: "accept", Buy: 100, Sell: 110},
		// No suggestion exists for item 43, so this is an unlinked market
		// observation. The repeated decision ID must still count once.
		{DecidedAtMs: 2_000_001, RecommendationID: currentRun, ItemID: 43, Action: "skip", Buy: 100, Sell: 110, DecisionID: &skipID},
		{DecidedAtMs: 2_000_002, RecommendationID: currentRun, ItemID: 43, Action: "skip", Buy: 100, Sell: 110, DecisionID: &skipID},
		// This accept is unlinked and deliberately has incomplete market
		// coverage: its first buy bucket exists, but the next expected
		// bucket is absent.
		{DecidedAtMs: 2_000_003, RecommendationID: currentRun, ItemID: 44, Action: "accept", Buy: 100, Sell: 110, OfferUUID: &offer},
	}
	for _, d := range decisions {
		if err := mustTestPortfolio(t, u).InsertDecision(d); err != nil {
			t.Fatal(err)
		}
	}

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	low, high := int64(100), int64(110)
	completeRow := func() store.Row {
		return store.Row{AvgLowPrice: &low, AvgHighPrice: &high, LowPriceVolume: 1, HighPriceVolume: 1}
	}
	for _, ts := range []int64{2100, 2400, 2700} {
		if _, err := st.InsertWindow(ts, map[int64]store.Row{42: completeRow(), 43: completeRow()}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.InsertWindow(2100, map[int64]store.Row{44: completeRow()}); err != nil {
		t.Fatal(err)
	}

	// now=2000 and since=0.25h gives a cutoff of 1100s, excluding the
	// 1000s decision while retaining all three current decisions.
	got, err := DecisionCalibration(pathsConfig(jPath, dbPath), testPortfolioOwner(auth.UserID(testOwnerID)), 0.25, 2000)
	if err != nil {
		t.Fatal(err)
	}

	accept := got[DecisionCalibrationKey{Semantics: 7, TierMinutes: 20, Action: "accept"}]
	if accept.N != 2 || accept.Linked != 1 || accept.Unlinked != 1 || accept.NoData != 1 {
		t.Errorf("accept population = %+v, want 2 total/1 linked/1 unlinked/1 incomplete", accept)
	}
	if accept.BuyN != 1 || accept.SellN != 1 || accept.BuyPredN() != 1 || accept.SellPredN() != 1 {
		t.Errorf("accept denominators = %+v, want one complete linked prediction on each leg", accept)
	}
	if !almostEqual(accept.BuyPredLCB, pBuy, eps) || !almostEqual(accept.SellPredLCB, pSell, eps) {
		t.Errorf("accept predictions = %+v, want buy %.2f/sell %.2f from linked row", accept, pBuy, pSell)
	}

	skip := got[DecisionCalibrationKey{Semantics: 7, TierMinutes: 20, Action: "skip"}]
	if skip.N != 1 || skip.Linked != 0 || skip.Unlinked != 1 || skip.NoData != 0 {
		t.Errorf("skip population = %+v, want one deduplicated unlinked complete decision", skip)
	}
	if skip.BuyN != 1 || skip.SellN != 1 || skip.BuyPredN() != 0 || skip.SellPredN() != 0 {
		t.Errorf("skip prediction/sample counts = %+v, want realized-only rates", skip)
	}
	if skip.BuyRealized != 1 || skip.SellRealized != 1 || skip.BuyGap != 0 || skip.SellGap != 0 {
		t.Errorf("skip realized-only calibration = %+v, want no prediction/gap", skip)
	}
	wantLow, wantHigh := WilsonInterval(1, 1, CalibrationWilsonZ)
	if skip.BuyWilsonLow != wantLow || skip.BuyWilsonHigh != wantHigh || skip.SellWilsonLow != wantLow || skip.SellWilsonHigh != wantHigh {
		t.Errorf("skip Wilson intervals = buy %.12f-%.12f sell %.12f-%.12f, want %.12f-%.12f", skip.BuyWilsonLow, skip.BuyWilsonHigh, skip.SellWilsonLow, skip.SellWilsonHigh, wantLow, wantHigh)
	}
}

func TestWilsonIntervalEmptyAndBounds(t *testing.T) {
	lo, hi := WilsonInterval(0, 0, CalibrationWilsonZ)
	if lo != 0 || hi != 0 {
		t.Fatalf("empty interval = %v,%v", lo, hi)
	}
	lo, hi = WilsonInterval(1, 1, CalibrationWilsonZ)
	if lo <= 0 || hi != 1 {
		t.Fatalf("one-success interval = %v,%v", lo, hi)
	}
}

// copyFixture copies a committed testdata database into the test's temp dir
// and returns the copy's path. See the note at its call site: opening a
// journal.db applies WAL mode, which SQLite records in the file header, so a
// test that opens a fixture in place mutates a tracked file.
func copyFixture(t *testing.T, src string) string {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("missing fixture %s: %v", src, err)
	}
	dst := filepath.Join(t.TempDir(), filepath.Base(src))
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatalf("copy fixture %s: %v", src, err)
	}
	return dst
}

// journalFixtureNote records what testdata/journal_fixture.db is, because a
// committed binary database is the one kind of fixture a reader cannot check
// by reading it, and AGENTS.md treats a frozen fixture as a contract that may
// only be regenerated from deliberately validated behavior.
//
// It is a v14 (SchemaVersion) owned journal holding exactly ONE account --
// 33333333-3333-4333-8333-333333333333, "Fixture operator" -- and three of
// its Recommendations, with 1, 4 and 1 suggestions under them respectively. No
// decisions, offers, observations or overrides: this fixture exists to pin
// GradeAll and CalibrationByStratum, and every other table would only be
// state those two never read.
//
// Two properties are load-bearing and must survive any regeneration:
//
//   - The legacy `run_id` field is an opaque Recommendation identity. The ids happen to be 1, 2, 3 (AUTOINCREMENT from a
//     fresh file) and mean nothing. grade_all.json's `run_ts` is each Recommendation's
//     created_at_ms in SECONDS -- 1699996200, 1699999800, 1700356200 -- and
//     the tests key expectations by that, never by an id.
//   - source is 'import', which is the honest value: these rows were
//     converted from the pre-ownership fixture this file replaced, so their
//     times were recovered rather than observed, and
//     score_generated_at_ms is NULL for all three because that conversion
//     genuinely did not know it.
//
// To regenerate: open a fresh journal with journal.Open, insert one `users`
// row, and RecordRecommendation each Recommendation with those created_at_ms values, semantics
// (3, 6, 6) and git_sha "deadbeef"; then checkpoint (the tests copy only the
// .db, so nothing may be left in a -wal) before committing. Regenerating
// also means re-validating grade_all.json and calibration_summary.json
// against it -- they are the contract, not the database.

// fixtureOwner reads the one account the committed journal fixture was
// converted under, rather than hard-coding its id in two places: the fixture
// is regenerated from time to time, and a stale constant here would fail as
// "no suggestions" rather than as "wrong owner".
func fixtureOwner(t *testing.T, journalPath string, cfg *config.Config) journal.PortfolioOwner {
	t.Helper()
	j, err := journal.Open(journalPath)
	if err != nil {
		t.Fatalf("open fixture journal: %v", err)
	}
	defer j.Close()
	users, err := j.Accounts().AllUsers()
	if err != nil {
		t.Fatalf("read fixture accounts: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("fixture journal has %d accounts, want exactly one", len(users))
	}
	u, err := j.ForUser(users[0].UserID)
	if err != nil {
		t.Fatal(err)
	}
	return mustTestPortfolio(t, u).Owner()
}

// testOwnerID is the Account these journal-backed tests record under. Every
// personal row needs an owner now, and grading is deliberately per Account:
// blending two operators' suggestions would report a calibration true of
// neither.
const testOwnerID = "44444444-4444-4444-8444-444444444444"

// newOwnedJournal opens a journal at path and seeds testOwnerID, returning
// the pool owner and that Account's repository.
func newOwnedJournal(t *testing.T, path string) (*journal.Journal, *journal.UserJournal) {
	t.Helper()
	j, err := journal.Open(path)
	if err != nil {
		t.Fatalf("journal.Open: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	if _, err := openJournalFile(t, path).Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		 VALUES (?, 'owner@example.com', 'owner@example.com', 'Owner', 'active', 'user', 1, 1, 1)`, testOwnerID,
	); err != nil {
		t.Fatalf("seed account: %v", err)
	}
	seedGradeCharacter(t, path, auth.UserID(testOwnerID))
	u, err := j.ForUser(auth.UserID(testOwnerID))
	if err != nil {
		t.Fatalf("ForUser: %v", err)
	}
	return j, u
}

func seedGradeCharacter(t *testing.T, path string, owner auth.UserID) {
	t.Helper()
	_, err := openJournalFile(t, path).Exec(`INSERT INTO characters
		(character_id, user_id, account_hash, display_name, membership, linked_at_ms)
		VALUES (?, ?, 1, 'Fixture', 'unknown', 1)`, string(owner)+"-main", string(owner))
	if err != nil {
		t.Fatal(err)
	}
}

func mustTestPortfolio(t *testing.T, u *journal.UserJournal) *journal.Portfolio {
	t.Helper()
	pf, err := u.SelectCharacter(context.Background(), "--character", "")
	if err != nil {
		t.Fatal(err)
	}
	return pf
}

func testPortfolioOwner(owner auth.UserID) journal.PortfolioOwner {
	return journal.PortfolioOwner{UserID: owner, CharacterID: string(owner) + "-main"}
}

// recordRun records one Recommendation at createdAtSec (unix SECONDS, the unit the
// market series and these fixtures speak) and returns its allocated id.
func recordRun(t *testing.T, u *journal.UserJournal, createdAtSec int64, semantics int64,
	cfg map[string]any, rows []journal.Suggestion) int64 {
	t.Helper()
	id, err := mustTestPortfolio(t, u).RecordRecommendation(journal.RecommendationRecord{
		CreatedAtMs: createdAtSec * 1000, Source: journal.SourceCLI,
		GitSHA: "sha", Semantics: semantics, Config: cfg,
	}, rows)
	if err != nil {
		t.Fatalf("RecordRecommendation: %v", err)
	}
	return id
}

func seedOffer(t *testing.T, journalPath, uuid string) {
	t.Helper()
	if _, err := openJournalFile(t, journalPath).Exec(
		`INSERT INTO ge_offers (user_id, character_id, uuid, item_id, item_name, is_buy, price, qty_filled,
		                        qty_total, state, imported_at_ms)
		 VALUES (?, ?, ?, 42, 'Test item', 1, 100, 0, 10, 'BUYING', 1)`, testOwnerID, testOwnerID+"-main", uuid,
	); err != nil {
		t.Fatalf("seed offer %s: %v", uuid, err)
	}
}

// openJournalFile opens a test-owned connection to an already-created
// journal file, for the seeding these tests do outside internal/journal's
// repositories. internal/journal owns the pool the code under test uses and
// hands out no raw handle, so a test that wants one opens its own.
//
// _foreign_keys=on is not optional: SQLite defaults the pragma OFF per
// connection, so an offer seeded through a bare connection would be accepted
// even when it names an owner that does not exist -- and grading would then
// be measured against a row the real import path could never have written.
func openJournalFile(t *testing.T, journalPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", journalPath+"?_foreign_keys=on&_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open journal file: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// -- 4. trade-horizon tiers ----------------------------------------

// TestTierMinutesOf pins the tier arithmetic: a tier is a round-trip
// deadline in minutes split 50/50 across the legs, so the tier is the
// stored buy window * 120. Historical windows that match no configured
// tier (1.5h -> 180) must still name a tier of their own, and float noise
// in the stored hours must not invent one.
func TestTierMinutesOf(t *testing.T) {
	cases := []struct {
		horizonH float64
		want     int
	}{
		{0.25, 30},
		{0.5, 60},
		{2.0, 240},
		{4.0, 480},
		{1.5, 180},          // the pre-tier operating point: its own stratum
		{2.0000000001, 240}, // float noise absorbed, not a new tier
		{10.0 / 60.0, 20},   // an arbitrary window still names a tier
		{0, 0},              // unknown, never negative
		{-1, 0},
	}
	for _, c := range cases {
		got := TierMinutesOf(journal.Suggestion{HorizonHours: c.horizonH})
		if got != c.want {
			t.Errorf("TierMinutesOf(horizon=%v) = %d, want %d", c.horizonH, got, c.want)
		}
	}
}

// TestCalibrationByStratumSplitsTiers is the whole point of the tier axis:
// rows sharing a semantics AND a Recommendation must still land in separate strata
// when they were scored under different deadlines. Pooling them would
// report a fill rate that describes neither tier. The 180-minute row
// (today's pre-tier 1.5h window) proves a tier matching nothing in config
// is reported under its own derived tier rather than dropped or snapped to
// a neighbour.
func TestCalibrationByStratumSplitsTiers(t *testing.T) {
	jPath := filepath.Join(t.TempDir(), "journal.db")
	_, u := newOwnedJournal(t, jPath)
	runA := recordRun(t, u, 1000, 7, map[string]any{}, nil)
	runB := recordRun(t, u, 2000, 9, map[string]any{}, nil)

	mk := func(runID int64, createdAtSec int64, itemID int64, horizonH float64, status Status) GradedSuggestion {
		buy, sell := createdAtSec+300, createdAtSec+600
		g := GradedSuggestion{
			Sug: journal.Suggestion{
				RecommendationID: runID, ItemID: itemID, BuyPrice: 100, SellPrice: 110,
				Qty: 10, NetUnit: 8, EProfit: 80, PBuy: 0.9, PSell: 0.9,
				HorizonHours: horizonH,
			},
			RecommendationCreatedAtMs: createdAtSec * 1000,
			Status:                    status, Coverage: 1,
		}
		if status == StatusFilled || status == StatusBuyOnly {
			g.BuyTouchTS = &buy
		}
		if status == StatusFilled {
			g.SellTouchTS = &sell
			g.TouchImputedProfit = 80
		}
		return g
	}

	graded := []GradedSuggestion{
		mk(runA, 1000, 41, 0.25, StatusFilled), // tier 30
		mk(runA, 1000, 42, 0.25, StatusNoFill), // tier 30, same Recommendation
		mk(runA, 1000, 43, 4.0, StatusFilled),  // tier 480, same Recommendation and semantics
		mk(runA, 1000, 44, 1.5, StatusFilled),  // tier 180: configured nowhere
		mk(runB, 2000, 45, 0.25, StatusFilled), // tier 30 under a DIFFERENT semantics
	}

	cfg := pathsConfig(jPath, "")
	got, err := CalibrationByStratum(cfg, testPortfolioOwner(auth.UserID(testOwnerID)), graded)
	if err != nil {
		t.Fatalf("CalibrationByStratum: %v", err)
	}
	want := map[CalibrationKey]int{
		{Semantics: 7, TierMinutes: 30}:  2,
		{Semantics: 7, TierMinutes: 480}: 1,
		{Semantics: 7, TierMinutes: 180}: 1,
		{Semantics: 9, TierMinutes: 30}:  1,
	}
	if len(got) != len(want) {
		t.Fatalf("strata: got %d (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for k, n := range want {
		summ, ok := got[k]
		if !ok {
			t.Fatalf("missing stratum %+v; have %v", k, got)
		}
		if summ.N != n {
			t.Errorf("stratum %+v: N = %d, want %d", k, summ.N, n)
		}
	}
	// The 30-minute stratum holds one fill and one miss: a realized P(buy)
	// of 0.5. Blended with the 480 and 180 strata (both filled) it would
	// read 0.75 -- a number true of no tier.
	if s := got[CalibrationKey{Semantics: 7, TierMinutes: 30}]; !almostEqual(s.RealPBuy, 0.5, eps) {
		t.Errorf("30m stratum RealPBuy = %v, want 0.5 (not pooled with the longer tiers)", s.RealPBuy)
	}
}

// TestDecisionCalibrationSplitsTiers is the decision-side twin: two Recommendations at
// the same semantics but different windows must produce separate accept
// cohorts, keyed by the tier recorded in each Recommendation's own config_json.
func TestDecisionCalibrationSplitsTiers(t *testing.T) {
	jPath := filepath.Join(t.TempDir(), "journal.db")
	dbPath := filepath.Join(t.TempDir(), "market.db")
	_, u := newOwnedJournal(t, jPath)
	// The first Recommendation is a 20-minute tier, the second a 40-minute one.
	shortRun := recordRun(t, u, 1000, 7, map[string]any{"horizon_hours": 10.0 / 60, "sell_window_hours": 10.0 / 60}, nil)
	longRun := recordRun(t, u, 2000, 7, map[string]any{"horizon_hours": 20.0 / 60, "sell_window_hours": 20.0 / 60}, nil)
	for _, d := range []journal.Decision{
		{DecidedAtMs: 1_000_000, RecommendationID: shortRun, ItemID: 42, Action: "accept", Buy: 100, Sell: 110},
		{DecidedAtMs: 2_000_000, RecommendationID: longRun, ItemID: 42, Action: "accept", Buy: 100, Sell: 110},
	} {
		if err := mustTestPortfolio(t, u).InsertDecision(d); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	got, err := DecisionCalibration(pathsConfig(jPath, dbPath), testPortfolioOwner(auth.UserID(testOwnerID)))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("cohorts = %d (%v), want 2 -- one per tier, never pooled by semantics alone", len(got), got)
	}
	for _, tier := range []int{20, 40} {
		s, ok := got[DecisionCalibrationKey{Semantics: 7, TierMinutes: tier, Action: "accept"}]
		if !ok {
			t.Fatalf("missing accept cohort for tier %d; have %v", tier, got)
		}
		if s.N != 1 {
			t.Errorf("tier %d: N = %d, want 1", tier, s.N)
		}
	}
}

// TestGradeAllIsolatesOverlappingAccounts proves that GradeAll,
// CalibrationByStratum and DecisionCalibration for one Account never read
// another Account's rows, even when both journaled the exact same item at
// the exact same moment and reused the exact same client-supplied decision
// id. The legacy run_id field is a global AUTOINCREMENT and cannot collide across
// Accounts, so the identifiers worth colliding on purpose are the ones
// that genuinely can: item id and decision id.
func TestGradeAllIsolatesOverlappingAccounts(t *testing.T) {
	const otherAccount = auth.UserID("77777777-7777-4777-8777-777777777777")

	jPath := filepath.Join(t.TempDir(), "journal.db")
	dbPath := filepath.Join(t.TempDir(), "market.db")
	j, u := newOwnedJournal(t, jPath)

	if _, err := openJournalFile(t, jPath).Exec(
		`INSERT INTO users (user_id, email, email_key, display_name, status, role, email_verified_at_ms, created_at_ms, updated_at_ms)
		 VALUES (?, 'other@example.com', 'other@example.com', 'Other', 'active', 'user', 1, 1, 1)`, string(otherAccount),
	); err != nil {
		t.Fatalf("seed other account: %v", err)
	}
	seedGradeCharacter(t, jPath, otherAccount)
	u2, err := j.ForUser(otherAccount)
	if err != nil {
		t.Fatalf("ForUser(other): %v", err)
	}

	cfg := map[string]any{"horizon_hours": 10.0 / 60, "sell_window_hours": 10.0 / 60}
	ourRun := recordRun(t, u, 1000, 7, cfg, []journal.Suggestion{{
		ItemID: 42, Name: "ours", BuyPrice: 50, SellPrice: 60, Qty: 10, NetUnit: 8, EProfit: 80,
		PBuy: .9, PSell: .7, HorizonHours: 10.0 / 60,
	}})
	theirRun := recordRun(t, u2, 1000, 7, cfg, []journal.Suggestion{{
		ItemID: 42, Name: "theirs", BuyPrice: 50, SellPrice: 60, Qty: 999, NetUnit: 800, EProfit: 8000,
		PBuy: .9, PSell: .7, HorizonHours: 10.0 / 60,
	}})
	// Same client-supplied decision id, reused across two Accounts on
	// purpose: decision_id is unique per-Account (decisions_user_decision),
	// not globally, so this is a legitimate coincidence a leak would blend.
	skipID := "shared-skip"
	if err := mustTestPortfolio(t, u).InsertDecision(journal.Decision{
		DecidedAtMs: 1_000_000, RecommendationID: ourRun, ItemID: 42, Action: "skip", Buy: 50, Sell: 60, DecisionID: &skipID,
	}); err != nil {
		t.Fatalf("insert our decision: %v", err)
	}
	if err := mustTestPortfolio(t, u2).InsertDecision(journal.Decision{
		DecidedAtMs: 1_000_000, RecommendationID: theirRun, ItemID: 42, Action: "skip", Buy: 50, Sell: 60, DecisionID: &skipID,
	}); err != nil {
		t.Fatalf("insert their decision: %v", err)
	}
	if err := j.Close(); err != nil {
		t.Fatalf("close journal: %v", err)
	}

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// The item structurally never fills (avg_low pinned at 100, always
	// above the 50 buy price on every suggestion above), with dense
	// coverage across the whole searched span -- so a leaked row is
	// distinguishable purely by COUNT and by its own carried fields, not by
	// a touch-timing coincidence.
	low := int64(100)
	for ts := int64(900); ts <= 2400; ts += 300 {
		if _, err := st.InsertWindow(ts, map[int64]store.Row{42: {AvgLowPrice: &low, LowPriceVolume: 1}}); err != nil {
			t.Fatalf("insert market window %d: %v", ts, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	cfgPaths := pathsConfig(jPath, dbPath)
	graded, pending, err := GradeAll(cfgPaths, testPortfolioOwner(auth.UserID(testOwnerID)), nil, 100000)
	if err != nil {
		t.Fatalf("GradeAll: %v", err)
	}
	if len(graded)+len(pending) != 1 {
		t.Fatalf("graded+pending = %d, want exactly 1 (our own suggestion for item 42, not the other Account's)", len(graded)+len(pending))
	}
	if len(graded) == 1 && (graded[0].Sug.Name != "ours" || graded[0].Sug.Qty != 10) {
		t.Errorf("graded row = %+v, want our own suggestion (name=ours qty=10)", graded[0].Sug)
	}

	byStratum, err := CalibrationByStratum(cfgPaths, testPortfolioOwner(auth.UserID(testOwnerID)), graded)
	if err != nil {
		t.Fatalf("CalibrationByStratum: %v", err)
	}
	key := CalibrationKey{Semantics: 7, TierMinutes: tierMinutesFromHours(10.0 / 60)}
	if summ := byStratum[key]; summ.N+summ.NoData != 1 {
		t.Errorf("calibration stratum %+v: N+NoData = %d, want 1 (never blended with the other Account's row)", key, summ.N+summ.NoData)
	}

	decisionByGroup, err := DecisionCalibration(cfgPaths, testPortfolioOwner(auth.UserID(testOwnerID)))
	if err != nil {
		t.Fatalf("DecisionCalibration: %v", err)
	}
	dKey := DecisionCalibrationKey{Semantics: 7, TierMinutes: 20, Action: "skip"}
	s, ok := decisionByGroup[dKey]
	if !ok {
		t.Fatalf("missing our skip cohort %+v; have %v", dKey, decisionByGroup)
	}
	if s.N != 1 {
		t.Errorf("skip cohort N = %d, want 1 (the other Account's decision under the same decision_id must not be counted)", s.N)
	}
}

// pathsConfig is a resolved default configuration pointing at the test's own
// journal and market cache. Opening the journal takes the whole operator
// configuration, so a test cannot
// hand over a bare struct with only its paths set.
func pathsConfig(journalPath, dbPath string) *config.Config {
	cfg := config.Default()
	cfg.JournalPath, cfg.DBPath = journalPath, dbPath
	return &cfg
}
